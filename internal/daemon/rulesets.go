package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"daed-next/internal/model"
	"daed-next/internal/ruleset"
)

const SiteAsset = "daestudio-site.dat"
const IPAsset = "daestudio-ip.dat"

var ruleAssets = []string{SiteAsset, IPAsset}
var reservedRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2001:2::/48"), netip.MustParsePrefix("3fff::/20"),
}

func isReservedRuleAddr(ip netip.Addr) bool {
	if ip.Is6() && ip.As16()[0]>>5 != 1 {
		return true
	} // Only globally allocated unicast space (2000::/3).
	for _, p := range reservedRanges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
func ValidateRuleSetURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 4096 || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Contains(u.Hostname(), "%") {
		return errors.New("请填写公网 HTTP 或 HTTPS 地址")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errors.New("禁止本机地址")
	}
	if ip, err := netip.ParseAddr(host); err == nil && isDisallowedGeoAddr(ip) {
		return errors.New("禁止内网或保留地址")
	}
	if port := u.Port(); port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 {
			return errors.New("无效端口")
		}
	}
	return nil
}
func FetchRuleSet(ctx context.Context, set model.RuleSet) (ruleset.Result, error) {
	var empty ruleset.Result
	if err := ValidateRuleSetURL(set.URL); err != nil {
		return empty, err
	}
	client, transport := newSafeGeoClient(45 * time.Second)
	defer transport.CloseIdleConnections()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("重定向超过 5 次")
		}
		return ValidateRuleSetURL(req.URL.String())
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, set.URL, nil)
	if err != nil {
		return empty, err
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return empty, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return empty, fmt.Errorf("规则源返回 HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > ruleset.MaxBytes {
		return empty, errors.New("规则集超过 10 MiB")
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return empty, errors.New("规则源返回了 HTML 网页")
	}
	reader := newStallWatchReader(resp.Body, cancel, 10*time.Second, 1024)
	defer reader.Close()
	return ruleset.Parse(reader, set.Format)
}

func (m *Manager) SetPreviewAssetDir(dir string) {
	if m.mockMode {
		m.previewAssetDir = dir
	}
}
func (m *Manager) RuleAssetStatus() []GeoFileStatus {
	return []GeoFileStatus{inspectSingleGeoFile(m.GeoDataDir(), SiteAsset), inspectSingleGeoFile(m.GeoDataDir(), IPAsset)}
}

// Called under opMu. Both kinds of geodata updates validate with the unchanged
// siblings from the same live generation.
func stageAssetSiblings(dir, stage string) error {
	for _, name := range []string{"geosite.dat", "geoip.dat", SiteAsset, IPAsset} {
		dst := filepath.Join(stage, name)
		if _, err := os.Stat(dst); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		src := filepath.Join(dir, name)
		if _, err := os.Stat(src); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.Link(src, dst); err != nil {
			abs, e := filepath.Abs(src)
			if e != nil {
				return e
			}
			if e = os.Symlink(abs, dst); e != nil {
				return e
			}
		}
	}
	return nil
}

var cacheKeyPattern = regexp.MustCompile(`^gen-[0-9]+$`)

func CacheRuleSet(cache string, result ruleset.Result) (string, error) {
	if err := os.MkdirAll(cache, 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(cache, "gen-")
	if err != nil {
		return "", err
	}
	write := func() error {
		site, err := os.Create(filepath.Join(tmp, SiteAsset))
		if err != nil {
			return err
		}
		ip, err := os.Create(filepath.Join(tmp, IPAsset))
		if err != nil {
			site.Close()
			return err
		}
		return errors.Join(ruleset.WriteBodies(result, site, ip), site.Sync(), ip.Sync(), site.Close(), ip.Close())
	}
	if err = write(); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return filepath.Base(tmp), nil
}
func RemoveRuleCache(cache, key string) error {
	if !cacheKeyPattern.MatchString(key) {
		return errors.New("无效规则缓存标识")
	}
	return os.RemoveAll(filepath.Join(cache, key))
}
func compileAsset(stage, cache, name string, sets []model.RuleSet) error {
	f, err := os.Create(filepath.Join(stage, name))
	if err != nil {
		return err
	}
	write := func() error {
		if err := f.Chmod(0o644); err != nil {
			return err
		}
		var total int64
		for _, s := range sets {
			if !s.Enabled || s.CacheKey == "" {
				continue
			}
			if !cacheKeyPattern.MatchString(s.CacheKey) {
				return errors.New("无效规则缓存标识")
			}
			body, e := os.Open(filepath.Join(cache, s.CacheKey, name))
			if e != nil {
				return fmt.Errorf("%s 的本地缓存不可读: %w", s.Tag, e)
			}
			st, e := body.Stat()
			if e == nil && st.Size() > 0 {
				total += st.Size() + int64(len(s.Tag)) + 16
				if total > geoMaxSize {
					e = errors.New("合并数据库超过 96 MiB")
				} else {
					e = ruleset.WriteEntry(f, s.Tag, body, st.Size())
				}
			}
			body.Close()
			if e != nil {
				return e
			}
		}
		return f.Sync()
	}
	return errors.Join(write(), f.Close())
}

// Compare both compiled databases, including their tags. A missing or
// unreadable asset must go through the normal validation and repair path.
func sameRuleAssets(dir, stage string) bool {
	for _, name := range ruleAssets {
		live := filepath.Join(dir, name)
		info, err := os.Lstat(live)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0644 {
			return false
		}
		next, size, err := fileSHA256Hex(filepath.Join(stage, name))
		if err != nil || size != info.Size() {
			return false
		}
		current, _, err := fileSHA256Hex(live)
		if err != nil || current != next {
			return false
		}
	}
	return true
}

// Commit state only after both databases and the running kernel accepted the
// change. Keep opMu through rollback so other service actions see a consistent pair.
func (m *Manager) InstallRuleSets(ctx context.Context, cache string, sets []model.RuleSet, commit func() error) error {
	return m.installRuleSets(ctx, cache, sets, commit, false)
}

func (m *Manager) RefreshRuleSets(ctx context.Context, cache string, sets []model.RuleSet, commit func() error) error {
	return m.installRuleSets(ctx, cache, sets, commit, true)
}

func (m *Manager) installRuleSets(ctx context.Context, cache string, sets []model.RuleSet, commit func() error, background bool) error {
	dir := m.GeoDataDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".rulesets-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	sorted := slices.Clone(sets)
	slices.SortFunc(sorted, func(a, b model.RuleSet) int { return strings.Compare(a.Tag, b.Tag) })
	for _, name := range ruleAssets {
		if err := compileAsset(stage, cache, name, sorted); err != nil {
			return err
		}
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if background && sameRuleAssets(dir, stage) {
		return commit()
	}
	if err := stageAssetSiblings(dir, stage); err != nil {
		return err
	}
	pid := 0
	if !m.mockMode {
		bin, ok := m.resolveDaeBin()
		if !ok {
			return errors.New("缺少 dae 内核，无法校验本地规则库")
		}
		testCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(testCtx, bin, "validate", "-c", m.configPath)
		cmd.Env = append(os.Environ(), "DAE_LOCATION_ASSET="+stage)
		cmd.WaitDelay = 2 * time.Second
		if out, e := cmd.CombinedOutput(); e != nil {
			return fmt.Errorf("规则集校验失败: %w %s", e, strings.TrimSpace(string(out)))
		}
		pid = detectDaePID()
	}
	hadOld := map[string]bool{}
	for _, name := range ruleAssets {
		dest := filepath.Join(dir, name)
		bak := filepath.Join(stage, name+".bak")
		if err := os.Link(dest, bak); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.Rename(bak, dest+".previous"); err != nil {
			return err
		}
		hadOld[name] = true
	}
	var swapped []string
	rollback := func(cause error, reload bool) error {
		for _, name := range swapped {
			dest := filepath.Join(dir, name)
			var err error
			if hadOld[name] {
				err = os.Rename(dest+".previous", dest)
			} else {
				err = os.Remove(dest)
			}
			cause = errors.Join(cause, err)
		}
		if reload && pid != 0 {
			if live := detectDaePID(); live != 0 {
				cause = errors.Join(cause, m.reloadCurrentConfig(live, false))
			} else {
				cause = errors.Join(cause, m.startCurrentConfig())
			}
		}
		return cause
	}
	for _, name := range ruleAssets {
		if err := os.Rename(filepath.Join(stage, name), filepath.Join(dir, name)); err != nil {
			return rollback(err, false)
		}
		swapped = append(swapped, name)
	}
	if pid != 0 {
		if err := m.reloadCurrentConfig(pid, false); err != nil {
			return rollback(fmt.Errorf("规则库热重载失败: %w", err), true)
		}
	}
	if err := commit(); err != nil {
		return rollback(err, true)
	}
	return nil
}
