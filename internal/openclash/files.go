// Package openclash serves the two read-only rpcd methods. YAML stays opaque.
package openclash

import (
	"daed-next/internal/daemon"
	"daed-next/internal/subfetch"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

const Directory = "/etc/openclash/config"
const Limit = 4 << 20

var filename = regexp.MustCompile(`^[\pL\pN_][\pL\pN_ .()-]*\.(?i:ya?ml)$`)

func valid(s string) bool {
	return len(s) <= 255 && !strings.Contains(s, "..") && filename.MatchString(s)
}

type File struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified int64  `json:"mtime"`
}

func Call(dir, method, name string) (any, error) {
	if method != "list_openclash_configs" && method != "read_openclash_config" {
		return nil, errors.New("未知方法")
	}
	if method == "read_openclash_config" && !valid(name) {
		return nil, errors.New("无效的 YAML 文件名")
	}
	// Pin the permitted directory and reject symlink components.
	canonical, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) && method == "list_openclash_configs" {
		return map[string]any{"files": []File{}}, nil
	}
	if err != nil || canonical != dir {
		return nil, errors.New("配置目录不可用")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if method == "list_openclash_configs" {
		files := []File{}
		list, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return nil, err
		}
		for _, d := range list {
			if valid(d.Name()) && d.Type().IsRegular() {
				if st, e := root.Lstat(d.Name()); e == nil && st.Mode().IsRegular() {
					files = append(files, File{d.Name(), st.Size(), st.ModTime().Unix()})
				}
			}
		}
		return map[string]any{"files": files}, nil
	}
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("只允许读取普通 YAML 文件")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("文件已变更，请重试")
	}
	data, err := io.ReadAll(io.LimitReader(f, Limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > Limit || !utf8.Valid(data) {
		return nil, errors.New("文件必须是 4 MiB 以内的 UTF-8 文本")
	}
	return map[string]string{"content": string(data)}, nil
}

// luciStatusMethod and luciServiceMethod expose a small, read-mostly bridge for
// the LuCI overview page. They live in this package because openclash.RPC is
// already the rpcd entry point used by luci.daestudio.
const (
	luciStatusMethod  = "status"
	luciServiceMethod = "service"
)

func RPC(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 1 && args[0] == "list" {
		return json.NewEncoder(out).Encode(map[string]any{
			subfetch.Method:        map[string]string{"job": "string"},
			"core_logs":            map[string]string{},
			"list_openclash_configs": map[string]string{},
			"read_openclash_config":  map[string]string{"filename": "string"},
			luciStatusMethod:         map[string]string{},
			luciServiceMethod:        map[string]string{"target": "string", "action": "string"},
		})
	}
	if len(args) != 2 || args[0] != "call" {
		return fmt.Errorf("无效的 rpcd 调用")
	}
	var p struct {
		Job      string `json:"job"`
		Filename string `json:"filename"`
		Target   string `json:"target"`
		Action   string `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(in, 4096)).Decode(&p); err != nil && err != io.EOF {
		return err
	}
	if args[1] == subfetch.Method {
		return json.NewEncoder(out).Encode(subfetch.RunJob(p.Job))
	}
	if args[1] == "core_logs" {
		return json.NewEncoder(out).Encode(map[string]any{"logs": daemon.CoreLogTail()})
	}
	if args[1] == luciStatusMethod {
		return json.NewEncoder(out).Encode(daemon.LuCIStatusForRPC(""))
	}
	if args[1] == luciServiceMethod {
		return json.NewEncoder(out).Encode(luciService(p.Target, p.Action))
	}
	result, err := Call(Directory, args[1], p.Filename)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

// luciService runs a fixed set of init-script commands. Commands and targets
// are strictly allow-listed; no caller-supplied string ever reaches a shell.
func luciService(target, action string) map[string]any {
	scripts := map[string]string{
		"panel": "/etc/init.d/daed-next",
		"core":  "/etc/init.d/dae",
	}
	script, ok := scripts[target]
	if !ok {
		return map[string]any{"ok": false, "error": "无效的服务目标"}
	}
	actions := map[string]bool{"start": true, "stop": true, "restart": true, "reload": true}
	if !actions[action] {
		return map[string]any{"ok": false, "error": "无效的操作"}
	}
	if _, err := os.Stat(script); err != nil {
		return map[string]any{"ok": false, "error": "服务脚本不存在: " + script}
	}
	cmd := exec.Command(script, action)
	cmd.Env = append(os.Environ(), "PATH=/usr/sbin:/usr/bin:/sbin:/bin")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return map[string]any{"ok": false, "error": fmt.Sprintf("执行失败: %v: %s", err, strings.TrimSpace(string(out)))}
	}
	return map[string]any{"ok": true, "message": target + " " + action + " 已完成"}
}
