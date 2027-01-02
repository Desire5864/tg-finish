package main

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

var knownCategories = []string{
	"国产剧", "欧美剧", "日剧", "韩剧", "泰印剧", "日漫", "国漫", "纪录片",
	"综艺", "国产短剧", "儿童",
	"外语电影", "华语电影", "日韩泰电影", "动画电影", "特摄电影", "未分类",
}

type WebServer struct {
	cfg         *Config
	pipeline    *Pipeline
	store       *Store
	artLocks    sync.Mutex
	artInflight map[int64]chan struct{}
	imgInflight map[string]chan struct{}
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	if body == nil {
		body = map[string]any{}
	}
	b, err := json.Marshal(body)
	if err != nil {
		http.Error(w, `{"error":"encode failed"}`, 500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func (s *WebServer) authorized(r *http.Request) bool {
	token := s.cfg.App.AuthToken
	if token == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		ip := net.ParseIP(host)
		return ip != nil && (ip.IsPrivate() || ip.IsLoopback())
	}
	given := r.Header.Get("X-Token")
	if given == "" {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			given = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		}
	}
	if given == "" {
		given = r.URL.Query().Get("token")
	}
	return subtle.ConstantTimeCompare([]byte(given), []byte(token)) == 1
}

// checkPostCSRF 拦截跨站表单/跨源脚本调用：要求同源 Sec-Fetch-Site/Origin + JSON Content-Type。
// 即使 auth_token 留空（局域网模式），浏览器跨站网页也无法用简单表单直接触发删除。
func checkPostCSRF(r *http.Request) (int, string) {
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return http.StatusForbidden, "cross-site request forbidden"
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return http.StatusForbidden, "origin mismatch"
		}
	}
	if ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))); !strings.HasPrefix(ct, "application/json") {
		return http.StatusUnsupportedMediaType, "Content-Type must be application/json"
	}
	return 0, ""
}

func intParam(q url.Values, name string, def int64) int64 {
	raw := q.Get(name)
	if raw == "" {
		return def
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return def
	}
	return n
}

func (s *WebServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("ERROR web | %s %s 处理失败: %v", r.Method, r.URL.Path, rec)
			writeJSON(w, 500, map[string]any{"error": truncate(fmt.Sprint(rec), 200)})
		}
	}()
	// /healthz 不返回任何敏感数据，允许 Docker 健康检查在启用 auth_token 后仍正常探测
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		writeJSON(w, 200, map[string]any{"ok": true, "version": version})
		return
	}
	// TMDB 公开影视背景/海报图代理：供 <img> 标签直接加载（不带自定义 Token 头），非敏感数据。
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/tmdb-img/") {
		s.handleTMDBImage(w, r)
		return
	}
	if !s.authorized(r) {
		writeJSON(w, 403, map[string]any{"error": "forbidden"})
		return
	}
	p := r.URL.Path
	q := r.URL.Query()
	if r.Method == http.MethodGet {
		switch {
		case p == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(200)
			_, _ = w.Write(indexHTML)
			return
		case p == "/healthz":
			writeJSON(w, 200, map[string]any{"ok": true})
			return
		case p == "/api/stats":
			writeJSON(w, 200, s.store.Stats())
			return
		case p == "/api/items":
			days := intParam(q, "days", 0)
			day := strings.TrimSpace(q.Get("date"))
			if _, hasDays := q["days"]; !hasDays && day == "" {
				days = 1 // 默认只返回当天完结判定；显式 ?days=0 才查全部
			}
			items := s.store.ListItems(300)
			if days != 0 || day != "" {
				items = filterItemsByTime(items, int(days), day)
			}
			writeJSON(w, 200, map[string]any{"items": items})
			return
		case p == "/api/messages":
			writeJSON(w, 200, map[string]any{"messages": s.store.ListMessages(100)})
			return
		case p == "/api/categories":
			s.handleCategoriesGet(w)
			return
		case p == "/api/records":
			day := q.Get("date")
			if day == "" {
				day = time.Now().Format("2006-01-02")
			}
			writeJSON(w, 200, map[string]any{"date": day, "records": s.store.DailyRecords(day)})
			return
		case p == "/api/actions":
			writeJSON(w, 200, map[string]any{"actions": s.store.ListActions(100)})
			return
		case p == "/api/tmdb/art":
			s.handleArtBatch(w, r)
			return
		case p == "/api/pause":
			writeJSON(w, 200, s.pipeline.PauseInfo())
			return
		case p == "/api/cleanup/plan" || p == "/api/library":
			tids := parseTIDs(q.Get("tmdb"))
			writeJSON(w, 200, s.pipeline.cleanupPlan(tids))
			return
		}
		writeJSON(w, 404, map[string]any{"error": "not found"})
		return
	}
	if r.Method == http.MethodPost {
		if code, msg := checkPostCSRF(r); code != 0 {
			writeJSON(w, code, map[string]any{"error": msg})
			return
		}
		switch p {
		case "/api/scan":
			n := s.pipeline.RescanLibrary()
			if n < 0 {
				writeJSON(w, 500, map[string]any{"ok": false, "error": "库根目录不可读，已保留旧索引"})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "library": n})
			return
		case "/api/judge":
			tid := intParam(q, "tmdb", 0)
			if tid == 0 {
				writeJSON(w, 400, map[string]any{"error": "missing or invalid tmdb"})
				return
			}
			go func() {
				defer func() {
					if rec := recover(); rec != nil {
						log.Printf("WARN web | 后台判定失败 tmdb=%d: %v", tid, rec)
					}
				}()
				s.pipeline.Judge(tid, "manual", nil)
			}()
			writeJSON(w, 202, map[string]any{"ok": true, "accepted": true, "tmdb": tid, "hint": "判定在后台执行，稍后刷新列表查看结果"})
			return
		case "/api/categories":
			s.handleCategoriesPost(w, r)
			return
		case "/api/pause":
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
			var b struct {
				Action string `json:"action"`
				Reason string `json:"reason"`
				Note   string `json:"note"`
			}
			if err := json.Unmarshal(body, &b); err != nil {
				writeJSON(w, 400, map[string]any{"error": "bad json"})
				return
			}
			switch b.Action {
			case "pause":
				writeJSON(w, 200, s.pipeline.SetTransferPause(true, b.Reason, b.Note))
			case "resume":
				writeJSON(w, 200, s.pipeline.SetTransferPause(false, b.Reason, b.Note))
			default:
				writeJSON(w, 400, map[string]any{"error": "action must be pause or resume"})
			}
			return
		case "/api/cleanup/execute":
			tid := intParam(q, "tmdb", 0)
			if tid == 0 && r.Body != nil {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
				var b struct {
					Tmdb int64 `json:"tmdb"`
				}
				if json.Unmarshal(body, &b) == nil {
					tid = b.Tmdb
				}
			}
			if tid == 0 {
				writeJSON(w, 400, map[string]any{"error": "missing or invalid tmdb"})
				return
			}
			writeJSON(w, 200, s.pipeline.CleanupExecute([]int64{tid}))
			return
		case "/api/cleanup/plan":
			tids := parseTIDs(q.Get("tmdb"))
			writeJSON(w, 200, s.pipeline.cleanupPlan(tids))
			return
		}
		writeJSON(w, 404, map[string]any{"error": "not found"})
		return
	}
	writeJSON(w, 405, map[string]any{"error": "method not allowed"})
}

func parseTIDs(raw string) []int64 {
	out := []int64{}
	for _, x := range strings.Split(raw, ",") {
		x = strings.TrimSpace(x)
		if x == "" {
			continue
		}
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func (s *WebServer) handleCategoriesGet(w http.ResponseWriter) {
	counts := map[string]int64{}
	order := []string{}
	for _, r := range s.store.CategoryStats() {
		c := asStr(r["category"])
		counts[c] = asInt(r["count"])
		order = append(order, c)
	}
	inc, exc := s.pipeline.Categories()
	add := func(c string) {
		if _, ok := counts[c]; !ok {
			counts[c] = 0
			order = append(order, c)
		}
	}
	for _, c := range inc {
		add(c)
	}
	for _, c := range exc {
		add(c)
	}
	for _, c := range knownCategories {
		add(c)
	}
	var maps map[string]map[string]string
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				maps = map[string]map[string]string{}
			}
		}()
		maps = s.pipeline.CategoryMapInfo()
	}()
	sort.SliceStable(order, func(i, j int) bool { return counts[order[i]] > counts[order[j]] })
	items := make([]map[string]any, 0, len(order))
	for _, k := range order {
		mp := maps[k]
		shareDir, sharePath, localDir := "", "", ""
		if mp != nil {
			shareDir, sharePath, localDir = mp["share_dir"], mp["share_path"], mp["local_dir"]
		}
		items = append(items, map[string]any{
			"name": k, "count": counts[k], "inc": containsStr(inc, k), "exc": containsStr(exc, k),
			"share_dir": shareDir, "share_path": sharePath, "local_dir": localDir,
		})
	}
	if inc == nil {
		inc = []string{}
	}
	if exc == nil {
		exc = []string{}
	}
	writeJSON(w, 200, map[string]any{"items": items, "include": inc, "exclude": exc})
}

func (s *WebServer) handleCategoriesPost(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var d struct {
		Include []string `json:"include"`
		Exclude []string `json:"exclude"`
	}
	if err := json.Unmarshal(body, &d); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	inc := []string{}
	exc := []string{}
	for _, x := range d.Include {
		if x != "" {
			inc = append(inc, x)
		}
	}
	for _, x := range d.Exclude {
		if x != "" {
			exc = append(exc, x)
		}
	}
	s.pipeline.SetCategories(inc, exc)
	ib, _ := json.Marshal(inc)
	eb, _ := json.Marshal(exc)
	s.store.SetKV("include_categories", string(ib))
	s.store.SetKV("exclude_categories", string(eb))
	s.store.LogAction("category_filter", nil, "", fmt.Sprintf("收录=%v 排除=%v", inc, exc), "ok")
	writeJSON(w, 200, map[string]any{"ok": true, "include": inc, "exclude": exc})
}

func parseItemTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	raw = strings.Replace(raw, "Z", "+00:00", 1)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999999-07:00", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			if layout == "2006-01-02T15:04:05" || layout == "2006-01-02 15:04:05" {
				return t.UTC(), true
			}
			return t, true
		}
	}
	return time.Time{}, false
}

func filterItemsByTime(items []map[string]any, days int, day string) []map[string]any {
	now := time.Now()
	localToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	out := []map[string]any{}
	for _, it := range items {
		t, ok := parseItemTime(asStr(it["m_time"]))
		if !ok {
			continue
		}
		if days > 0 {
			startDay := localToday.AddDate(0, 0, -(days - 1))
			if !t.Before(startDay) {
				out = append(out, it)
			}
		} else if day != "" {
			if t.Local().Format("2006-01-02") == day {
				out = append(out, it)
			}
		}
	}
	return out
}

func ServeWeb(cfg *Config, pipeline *Pipeline, store *Store) *http.Server {
	ws := &WebServer{
		cfg: cfg, pipeline: pipeline, store: store,
		artInflight: map[int64]chan struct{}{}, imgInflight: map[string]chan struct{}{},
	}
	addr := fmt.Sprintf("%s:%d", cfg.App.Host, cfg.App.Port)
	srv := &http.Server{Addr: addr, Handler: ws}
	log.Printf("INFO web | 状态页: http://0.0.0.0:%d/", cfg.App.Port)
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("ERROR web | 监听失败: %v", err)
		}
	}()
	return srv
}
