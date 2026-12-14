package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"daed-next/internal/compiler"
	"daed-next/internal/daemon"
	"daed-next/internal/model"
	"daed-next/internal/ruleset"
)

type ruleSetFetcher func(context.Context, model.RuleSet) (ruleset.Result, error)

const ruleSetRetryDelay = 30 * time.Minute

var tagPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type ruleSetRequest struct {
	model.RuleSet
	UpdateNow bool `json:"updateNow"`
}

func (s *Server) registerRuleSets(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/rulesets", s.withAuth(func(w http.ResponseWriter, r *http.Request) { s.ruleSetResponse(w, false) }))
	for _, action := range []string{"save", "update", "delete"} {
		mux.HandleFunc("POST /api/v1/rulesets/"+action, s.withAuth(s.withChange(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-Match") == "" {
				writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": "缺少配置版本，请刷新页面后重试"})
				return
			}
			var req ruleSetRequest
			if err := decodeJSONBody(w, r, 16<<10, &req); err != nil {
				writeJSON(w, 400, map[string]string{"error": "无效规则集请求"})
				return
			}
			err := s.changeRuleSet(r.Context(), action, req, false)
			if err != nil {
				writeJSON(w, 422, map[string]string{"error": err.Error()})
				return
			}
			s.ruleSetResponse(w, true)
		})))
	}
}
func (s *Server) ruleSetResponse(w http.ResponseWriter, changed bool) {
	s.mu.RLock()
	list := append([]model.RuleSet{}, s.state.RuleSets...)
	rev := s.state.Revision
	s.mu.RUnlock()
	reply := map[string]any{"ok": true, "ruleSets": list, "files": s.mgr.RuleAssetStatus()}
	if changed {
		reply["revision"] = rev
	}
	writeJSON(w, 200, reply)
}
func ruleSetReference(st model.AppState, tag string, files string) bool {
	pattern := regexp.MustCompile(`(?i)\bext\s*:\s*["']?(?:` + files + `)\.dat:` + regexp.QuoteMeta(tag) + `(?:["'\s,)]|$)`)
	if st.Routing.Mode == "dsl" && strings.TrimSpace(st.Routing.RawDSL) != "" {
		if pattern.MatchString(st.Routing.RawDSL) {
			return true
		}
	} else {
		for _, r := range st.Routing.Rules {
			if pattern.MatchString(compiler.RenderRoutingRuleExpr(r)) {
				return true
			}
		}
	}
	if st.DNS.Mode == "dsl" && strings.TrimSpace(st.DNS.RawDSL) != "" {
		return pattern.MatchString(st.DNS.RawDSL)
	}
	for _, rules := range [][]model.DNSRule{st.DNS.RequestRules, st.DNS.ResponseRules} {
		for _, r := range rules {
			if pattern.MatchString(r.Expr) {
				return true
			}
		}
	}
	return false
}

func validateRuleSet(r model.RuleSet) error {
	if !tagPattern.MatchString(r.Tag) {
		return errors.New("标签须以小写字母开头，仅限小写英文、数字、下划线和短横线，最多 32 字符")
	}
	if utf8.RuneCountInString(r.Name) > 80 || strings.IndexFunc(r.Name, unicode.IsControl) >= 0 {
		return errors.New("备注名无效（最多 80 字符）")
	}
	if !ruleset.ValidFormat(r.Format) {
		return errors.New("未知规则集格式")
	}
	if !slices.Contains([]int{0, 6, 12, 24, 168}, r.AutoUpdateHours) {
		return errors.New("更新周期必须为 0、6、12、24 或 168 小时")
	}
	return daemon.ValidateRuleSetURL(r.URL)
}

// Caller holds changeMu. Network fetches and file validation take place outside
// the state mutex. Keep old immutable cache generations until persistence succeeds.
func (s *Server) changeRuleSet(ctx context.Context, action string, req ruleSetRequest, background bool) error {
	s.mu.RLock()
	st := s.state.Clone()
	s.mu.RUnlock()
	old := st.RuleSets
	next := slices.Clone(old)
	idx := slices.IndexFunc(old, func(r model.RuleSet) bool { return r.ID == req.ID })
	if req.ID != "" && idx < 0 {
		return errors.New("规则集不存在")
	}
	cache := filepath.Join(filepath.Dir(s.statePath), "rulesets-cache")
	rebuild := false
	sourceChanged := false
	update := map[string]bool{}
	switch action {
	case "save":
		req.Tag = strings.TrimSpace(req.Tag)
		req.URL = strings.TrimSpace(req.URL)
		req.Name = strings.TrimSpace(req.Name)
		if req.Format == "" {
			req.Format = "auto"
		}
		if err := validateRuleSet(req.RuleSet); err != nil {
			return err
		}
		for i, r := range old {
			if i != idx && r.Tag == req.Tag {
				return errors.New("规则集标签已存在")
			}
		}
		if idx < 0 {
			if len(next) >= 64 {
				return errors.New("最多支持 64 个规则集")
			}
			idx = len(next)
			next = append(next, model.RuleSet{ID: randomToken(), LastStatus: "pending"})
		}
		r := &next[idx]
		if (r.Tag != req.Tag || !req.Enabled) && r.Tag != "" && ruleSetReference(st, r.Tag, "daestudio-site|daestudio-ip") {
			return fmt.Errorf("规则集 %s 仍被分流或 DNS 规则引用，请先移除引用并保存应用", r.Tag)
		}
		rebuild = r.CacheKey != "" && (r.Tag != req.Tag || r.Enabled != req.Enabled)
		sourceChanged = r.URL != req.URL || r.Format != req.Format
		if sourceChanged {
			r.LastStatus = "pending"
			r.LastMessage = "等待更新规则源"
		}
		r.Name, r.Tag, r.URL = req.Name, req.Tag, req.URL
		r.Enabled, r.Format, r.AutoUpdateHours = req.Enabled, req.Format, req.AutoUpdateHours
		if req.UpdateNow && r.Enabled {
			update[r.ID] = true
		}
	case "delete":
		if idx < 0 {
			return errors.New("请选择要删除的规则集")
		}
		if ruleSetReference(st, old[idx].Tag, "daestudio-site|daestudio-ip") {
			return fmt.Errorf("规则集 %s 仍被分流或 DNS 规则引用，请先移除引用并保存应用", old[idx].Tag)
		}
		rebuild = old[idx].Enabled && old[idx].CacheKey != ""
		next = slices.Delete(next, idx, idx+1)
	case "update":
		for _, r := range next {
			if r.Enabled && (req.ID == "" || r.ID == req.ID) {
				update[r.ID] = true
			}
		}
		if len(update) == 0 {
			return errors.New("没有可更新的已启用规则集")
		}
	default:
		return errors.New("未知操作")
	}
	var fresh []string
	committed := false
	defer func() {
		obsolete := fresh
		if committed {
			obsolete = nil
			keep := map[string]bool{}
			for _, r := range next {
				keep[r.CacheKey] = true
			}
			for _, r := range old {
				if r.CacheKey != "" && !keep[r.CacheKey] {
					obsolete = append(obsolete, r.CacheKey)
				}
			}
		}
		for _, key := range obsolete {
			if e := daemon.RemoveRuleCache(cache, key); e != nil {
				log.Printf("清理规则集缓存: %v", e)
			}
		}
	}()
	failure := func(id string, err error) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		prior := s.state.RuleSets
		failed := slices.Clone(prior)
		changed := false
		message := err.Error()
		retryAt := time.Now().Add(ruleSetRetryDelay)
		for i := range failed {
			r := &failed[i]
			if (id != "" && r.ID != id) || !update[r.ID] {
				continue
			}
			// A failed edit of a different source leaves the live source intact.
			if !sourceChanged {
				if s.ruleRetryAfter == nil {
					s.ruleRetryAfter = make(map[string]time.Time)
				}
				s.ruleRetryAfter[r.ID] = retryAt
			}
			if r.LastStatus == "error" && r.LastMessage == message {
				continue
			}
			changed = true
			r.LastStatus = "error"
			r.LastMessage = message
		}
		if !changed {
			return err
		}
		s.state.RuleSets = failed
		if e := s.persistStatePreserveRevisionUnlocked(); e != nil {
			s.state.RuleSets = prior
			return errors.Join(err, e)
		}
		return err
	}
	fetch := s.ruleFetch
	if fetch == nil {
		fetch = daemon.FetchRuleSet
	}
	for i := range next {
		r := &next[i]
		if !update[r.ID] {
			continue
		}
		result, err := fetch(ctx, *r)
		if err == nil && len(result.Domains)+len(result.CIDRs) == 0 {
			err = errors.New("解析出 0 条有效规则，已保留原规则库")
		}
		if err == nil && (len(result.Domains) == 0 && ruleSetReference(st, r.Tag, "daestudio-site") || len(result.CIDRs) == 0 && ruleSetReference(st, r.Tag, "daestudio-ip")) {
			err = errors.New("更新会移除正在引用的域名或 IP 标签")
		}
		if err != nil {
			return failure(r.ID, fmt.Errorf("%s 更新失败: %w", r.Tag, err))
		}
		key, err := daemon.CacheRuleSet(cache, result)
		if err != nil {
			return failure(r.ID, err)
		}
		fresh = append(fresh, key)
		rebuild = true
		r.CacheKey = key
		r.DomainCount, r.IPCount, r.SkippedCount = len(result.Domains), len(result.CIDRs), result.Skipped
		r.LastStatus, r.LastUpdatedAt, r.LastMessage = "ok", time.Now().UTC().Format(time.RFC3339), "规则集已更新"
	}
	persist := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.state.RuleSets = next
		var err error
		if background {
			err = s.persistStatePreserveRevisionUnlocked()
		} else {
			err = s.persistStateUnlocked()
		}
		if err != nil {
			s.state.RuleSets = old
		}
		return err
	}
	if rebuild {
		install := s.mgr.InstallRuleSets
		if background {
			install = s.mgr.RefreshRuleSets
		}
		if err := install(ctx, cache, next, persist); err != nil {
			return failure("", err)
		}
	} else if err := persist(); err != nil {
		return err
	}
	committed = true
	for id := range update {
		delete(s.ruleRetryAfter, id)
	}
	if action == "delete" || sourceChanged {
		delete(s.ruleRetryAfter, req.ID)
	}
	return nil
}
func ruleSetDue(r model.RuleSet, now time.Time) bool {
	if !r.Enabled || r.AutoUpdateHours <= 0 {
		return false
	}
	last, _ := time.Parse(time.RFC3339, r.LastUpdatedAt)
	return now.Sub(last) >= time.Duration(r.AutoUpdateHours)*time.Hour
}

func (s *Server) runRuleSetScheduler() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for now := range ticker.C {
		s.updateDueRuleSets(now)
	}
}

func (s *Server) updateDueRuleSets(now time.Time) {
	s.mu.RLock()
	var due []string
	for _, r := range s.state.RuleSets {
		if ruleSetDue(r, now) {
			due = append(due, r.ID)
		}
	}
	s.mu.RUnlock()
	for _, id := range due {
		if !s.changeMu.TryLock() {
			break
		}
		s.mu.RLock()
		idx := slices.IndexFunc(s.state.RuleSets, func(r model.RuleSet) bool { return r.ID == id && ruleSetDue(r, now) })
		s.mu.RUnlock()
		if !s.panelRestartPending && idx >= 0 && !now.Before(s.ruleRetryAfter[id]) {
			if err := s.changeRuleSet(context.Background(), "update", ruleSetRequest{RuleSet: model.RuleSet{ID: id}}, true); err != nil {
				log.Printf("自动更新规则集: %v", err)
			}
		}
		s.changeMu.Unlock()
	}
}
