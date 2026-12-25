package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"google.golang.org/grpc/encoding"
)

func r3Pipeline(t *testing.T, cfg *Config, st *Store, ad Adapter, cl *Cleaner) *Pipeline {
	t.Helper()
	if ad == nil {
		ad = NullAdapter{}
	}
	if cl == nil {
		cl = NewCleaner(cfg.Cleanup, func(p string) bool { return parseDirName(filepath.Base(p)) != nil })
	}
	return NewPipeline(cfg, st, NewTMDB(TMDBConfig{APIKey: "x"}), ad, cl)
}

func TestR3NanShareLogin401NoRecursion(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n >= 20 {
			<-release
		}
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"detail":"bad credentials"}`))
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	n := NewNanShareAdapter(TransferConfig{NanShareBase: srv.URL, NanShareUser: "u", NanSharePass: "wrong"})
	done := make(chan bool, 1)
	go func() { done <- n.Login() }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("401 登录不应成功")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Login 卡死未返回，累计请求=%d", calls.Load())
	}
	time.Sleep(100 * time.Millisecond)
	if got := calls.Load(); got > 2 {
		t.Fatalf("401 登录发生重入递归，请求数=%d", got)
	}
}

func TestR3JsonBoolNumericOne(t *testing.T) {
	d := map[string]any{}
	_ = json.Unmarshal([]byte(`{"success":1}`), &d)
	if !jsonBool(d, "success", "ok") {
		t.Fatal("JSON 数字 1 应判定为 true")
	}
}

func TestR3Ed2kDoesNotDowngradeArchivedOrCleaned(t *testing.T) {
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	cfg := testConfig()
	pipe := r3Pipeline(t, &cfg, st, nil, nil)

	st.TouchItem(314054, map[string]any{"title": "甲剧", "year": int64(2026), "category": "日漫", "state": "archived"})
	st.exec("UPDATE items SET archived_at=datetime('now','-3 hours') WHERE tmdb_id=314054")
	pipe.planTransfer(314054, st.GetItem(314054), map[string]any{"link": "https://telegra.ph/某剧-abc"})
	if got := asStr(st.GetItem(314054)["state"]); got != "archived" {
		t.Fatalf("archived 被 ed2k 覆盖为 %s", got)
	}
	if due := st.ArchivedBefore(120); len(due) != 1 {
		t.Fatalf("过期 archived 条目应仍在自动清理队列，实际 %d", len(due))
	}

	st.TouchItem(314055, map[string]any{"title": "乙剧", "category": "日漫", "state": "cleaned"})
	pipe.planTransfer(314055, st.GetItem(314055), map[string]any{"link": "https://example.com/not115"})
	if got := asStr(st.GetItem(314055)["state"]); got != "cleaned" {
		t.Fatalf("cleaned 被非 115 链接覆盖为 %s", got)
	}
}

func TestR3WebCSRFAndToken(t *testing.T) {
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	cfg := testConfig()
	pipe := r3Pipeline(t, &cfg, st, nil, nil)
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}

	// 跨站简单表单 POST（Content-Type 非 JSON）必须被拒绝
	req := httptest.NewRequest("POST", "/api/cleanup/execute?tmdb=123", strings.NewReader("a=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "192.168.3.50:12345"
	rec := httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code == 200 {
		t.Fatalf("跨站表单 POST 未被拦截: %d", rec.Code)
	}

	// Origin 跨源 / Sec-Fetch-Site: cross-site 必须 403
	req = httptest.NewRequest("POST", "/api/categories", strings.NewReader(`{"include":["国产剧"],"exclude":[]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example.com")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Host = "192.168.3.36:8897"
	req.RemoteAddr = "192.168.3.50:12345"
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("跨源 Origin 应返回 403，得到 %d", rec.Code)
	}

	// 同源 JSON POST 正常放行
	req = httptest.NewRequest("POST", "/api/categories", strings.NewReader(`{"include":["国产剧"],"exclude":[]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://192.168.3.36:8897")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Host = "192.168.3.36:8897"
	req.RemoteAddr = "192.168.3.50:12345"
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("同源 JSON POST 应放行，得到 %d (%s)", rec.Code, rec.Body.String())
	}

	// 设置 auth_token 后 /healthz 仍可无 token 健康检查，API 用 X-Token 头鉴权
	cfg.App.AuthToken = "tok-abc"
	req = httptest.NewRequest("GET", "/healthz", nil)
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("healthz 不应要求 token: %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/api/stats", nil)
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("无 token 访问 stats 应 403: %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/api/stats", nil)
	req.Header.Set("X-Token", "tok-abc")
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("X-Token 头鉴权失败: %d", rec.Code)
	}
}

func TestR3ShareFoldersFailureNotCached(t *testing.T) {
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session/login" {
			_, _ = w.Write([]byte(`{"data":{"token":"t"}}`))
			return
		}
		if mode.Load() == 0 {
			w.WriteHeader(502)
			_, _ = w.Write([]byte("bad gateway"))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"strm_folders":[{"name":"国产剧1","path":"/a"},{"name":"日番","path":"/b"}]}}`))
	}))
	defer srv.Close()
	n := NewNanShareAdapter(TransferConfig{NanShareBase: srv.URL, NanShareUser: "u", NanSharePass: "p", ShareFolderMap: map[string]string{"国产剧": "国产剧1"}})
	if got := n.ShareFolders(); len(got) != 0 {
		t.Fatalf("502 时不应返回目录: %v", got)
	}
	mode.Store(1)
	if got := n.ShareFolders(); len(got) != 2 {
		t.Fatalf("瞬时失败被永久缓存，恢复后仍无目录: %v", got)
	}
}

func TestR3ArchivedBeforeRetryAndMultiDirGuard(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "Emby")
	dirA := filepath.Join(root, "国产剧", "剧 (2026) {tmdb-500}")
	dirB := filepath.Join(root, "正在热更", "国产剧", "剧 (2026) {tmdb-500}")
	os.MkdirAll(dirA, 0o755)
	os.MkdirAll(dirB, 0o755)
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	cfg := testConfig()
	cfg.Library.Root = root
	cfg.Cleanup.AllowPrefix = root
	cfg.Cleanup.Enabled = true
	cfg.Cleanup.DryRun = false
	cfg.Cleanup.RequireComplete = false
	cfg.Cleanup.QuietMinutes = 20
	cfg.Cleanup.PendingDirs = []string{filepath.Join(tmp, "empty_pending")}
	cl := NewCleaner(cfg.Cleanup, func(p string) bool { return parseDirName(filepath.Base(p)) != nil })
	pipe := r3Pipeline(t, &cfg, st, nil, cl)
	st.ReplaceLibrary([]LibraryRow{
		{Path: dirA, TmdbID: 500, Title: "剧", Category: "国产剧"},
		{Path: dirB, TmdbID: 500, Title: "剧", Category: "正在热更", IsHot: 1},
	})
	st.TouchItem(500, map[string]any{"state": "archived", "title": "剧", "category": "国产剧"})
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(dirA, old, old)
	now := time.Now()
	os.Chtimes(dirB, now, now)
	plan := pipe.cleanupPlan([]int64{500})
	acc := plan["accepted"].([]map[string]any)
	if len(acc) != 1 || asStr(acc[0]["path"]) != dirA {
		t.Fatalf("多目录守卫应只放行安静的目录，accepted=%v rejected=%v", acc, plan["rejected"])
	}

	// pendingArchive 的 tmdb 匹配不能把 tmdb-999 匹配到 tmdb-9999
	pendRoot := filepath.Join(tmp, "pend")
	pendOther := filepath.Join(pendRoot, "别剧 (2026) {tmdb-9999}")
	os.MkdirAll(pendOther, 0o755)
	os.WriteFile(filepath.Join(pendOther, "e1.mkv"), []byte("x"), 0o644)
	cfg.Cleanup.PendingDirs = []string{pendRoot}
	if got := pipe.pendingArchive(999); got != "" {
		t.Fatalf("tmdb-999 误匹配到目录 %s", got)
	}

	// auto_failed 冷却后允许自动重试；刚失败的不立即重试
	st.TouchItem(501, map[string]any{"state": "archived", "title": "旧失败", "note": "auto_failed:timeout"})
	st.exec("UPDATE items SET archived_at=datetime('now','-3 hours'), updated_at=datetime('now','-20 minutes') WHERE tmdb_id=501")
	st.TouchItem(502, map[string]any{"state": "archived", "title": "刚失败", "note": "auto_failed:timeout"})
	st.exec("UPDATE items SET archived_at=datetime('now','-3 hours'), updated_at=datetime('now') WHERE tmdb_id=502")
	due := st.ArchivedBefore(120)
	found501, found502 := false, false
	for _, r := range due {
		switch asInt(r["tmdb_id"]) {
		case 501:
			found501 = true
		case 502:
			found502 = true
		}
	}
	if !found501 || found502 {
		t.Fatalf("auto_failed 冷却重试不符合预期: due501=%v due502=%v", found501, found502)
	}
}

func TestR3UpsertMessageUpdatesAllFields(t *testing.T) {
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	st.UpsertMessage(ParsedMsg{ChannelID: -1, MsgID: 10, MsgDate: "2026-12-25T01:00:00Z", TmdbID: 77, Episode: 1, EpisodeEnd: 8, Files: 8, Genres: []string{"剧情"}, State: "热更", Raw: "v1"})
	st.UpsertMessage(ParsedMsg{ChannelID: -1, MsgID: 10, MsgDate: "2026-12-25T01:00:00Z", TmdbID: 77, Episode: 8, EpisodeEnd: 12, Files: 12, Genres: []string{"悬疑"}, State: "完结", Raw: "v2"})
	m := st.GetMessage(-1, 10)
	if asInt(m["episode_end"]) != 12 || asInt(m["files"]) != 12 || asInt(m["episode"]) != 8 || asStr(m["raw"]) != "v2" || asStr(m["state"]) != "完结" {
		t.Fatalf("UpsertMessage 冲突时漏更新字段: %v", m)
	}
}

func TestR3PickLinkRelevanceAnd115Domain(t *testing.T) {
	if is115Share("https://evil.example.com/115/share/s/abc") || is115Share("https://example.com/?next=115/s/abc") {
		t.Fatal("非 115 域名不应判为 115 分享")
	}
	if !is115Share("https://115cdn.com/s/swlqo3l33xj?password=i069") || !is115Share("https://115.com/s/abc") {
		t.Fatal("正常 115 分享域名被误拒")
	}
	kind, _ := extractLink([][]Button{{Button{URL: "https://evil.example.com/s/115abc?x=share"}}})
	if kind == "url" {
		t.Fatal("extractLink 接受了非 115 域名按钮")
	}
	// bot 回复明确带另一个 tmdb 编号时，裸 URL 实体不能张冠李戴
	text := "另一部剧 tmdb-22222 的链接：\nhttps://115cdn.com/s/other123"
	start := strings.Index(text, "https://")
	m := &tg.Message{Message: text, Entities: []tg.MessageEntityClass{&tg.MessageEntityURL{Offset: 0, Length: len([]rune(text[:start])) + len("https://115cdn.com/s/other123")}}}
	// 精确计算 UTF-16 offset/length
	prefixUTF16 := len([]rune(text[:start]))
	_ = prefixUTF16
	off := 0
	for _, r := range text[:start] {
		if r > 0xffff {
			off += 2
		} else {
			off++
		}
	}
	m.Entities = []tg.MessageEntityClass{&tg.MessageEntityURL{Offset: off, Length: len("https://115cdn.com/s/other123")}}
	if u, _, ok := pickLink(m, 11111, "本剧标题"); ok {
		t.Fatalf("回复明确是其它 tmdb 条目却返回了链接: %s", u)
	}
}

func TestR3CleanerBackendFallbackAndProtoCodec(t *testing.T) {
	tmp := t.TempDir()
	media := filepath.Join(tmp, "剧 (2026) {tmdb-9}")
	os.MkdirAll(media, 0o755)
	os.WriteFile(filepath.Join(media, "a.mkv"), []byte("x"), 0o644)
	c := NewCleaner(CleanupConfig{Backend: "", AllowPrefix: tmp, Enabled: true, DryRun: false}, func(p string) bool { return parseDirName(filepath.Base(p)) != nil })
	if c.backend == "fuse" {
		t.Fatal("backend 为空不应回退到永久删除 fuse")
	}
	c2 := NewCleaner(CleanupConfig{Backend: "unknown_backend", AllowPrefix: tmp, Enabled: true, DryRun: false}, func(p string) bool { return parseDirName(filepath.Base(p)) != nil })
	out := c2.Execute([]map[string]any{{"path": media}})
	if len(out) != 1 || asStr(out[0]["result"]) == "deleted" {
		t.Fatalf("未知 backend 不应执行删除: %v", out)
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatal("未知 backend 删除了目录")
	}
	// cd2 不得全局覆盖 gRPC 内置 proto 编解码器
	if _, ok := encoding.GetCodec("proto").(rawCodec); ok {
		t.Fatal("rawCodec 全局覆盖了 gRPC 内置 proto codec")
	}
}

func TestR3ItemsDefaultTodayOnly(t *testing.T) {
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	cfg := testConfig()
	pipe := r3Pipeline(t, &cfg, st, nil, nil)
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}

	now := time.Now().UTC().Format(time.RFC3339)
	yesterday := time.Now().Add(-26 * time.Hour).UTC().Format(time.RFC3339)
	st.UpsertMessage(ParsedMsg{ChannelID: -1, MsgID: 1, MsgDate: now, TmdbID: 1001, Title: "今天的剧", State: "完结"})
	st.UpsertMessage(ParsedMsg{ChannelID: -1, MsgID: 2, MsgDate: yesterday, TmdbID: 1002, Title: "昨天的剧", State: "完结"})
	st.TouchItem(1001, map[string]any{"title": "今天的剧", "state": "archived"})
	st.TouchItem(1002, map[string]any{"title": "昨天的剧", "state": "archived"})

	req := httptest.NewRequest("GET", "/api/items", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("/api/items 默认应只展示当天 1 条，得到 %d: %s", len(items), rec.Body.String())
	}

	req = httptest.NewRequest("GET", "/api/items?days=0", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	items, _ = body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("/api/items?days=0 显式查全部应返回 2 条，得到 %d", len(items))
	}
}

func TestR3ShareCheckTLSVerifyEnabled(t *testing.T) {
	tr, ok := shareHTTP.Transport.(*http.Transport)
	if !ok || tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("分享检测不应跳过 TLS 证书校验")
	}
}

type r3Adapter struct {
	NullAdapter
	shareOK bool
}

func (r r3Adapter) ResolveShareIndex(category string) (int, string) { return 0, "ok" }
func (r r3Adapter) SubmitShareStrm(link string, reshare bool, pathIndex int) TransferResult {
	return TransferResult{OK: r.shareOK, Code: "mock"}
}

func TestR3ShareFoldersTTLRefresh(t *testing.T) {
	var version atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session/login" {
			_, _ = w.Write([]byte(`{"data":{"token":"t"}}`))
			return
		}
		if version.Load() == 1 {
			_, _ = w.Write([]byte(`{"data":{"strm_folders":[{"name":"新目录","path":"/new"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"strm_folders":[{"name":"旧目录","path":"/old"}]}}`))
	}))
	defer srv.Close()
	n := NewNanShareAdapter(TransferConfig{NanShareBase: srv.URL, NanShareUser: "u", NanSharePass: "p"})
	n.foldersTTL = 40 * time.Millisecond
	if got := n.ShareFolders(); len(got) != 1 || got[0]["name"] != "旧目录" {
		t.Fatalf("首次目录错误: %v", got)
	}
	version.Store(1)
	time.Sleep(60 * time.Millisecond)
	if got := n.ShareFolders(); len(got) != 1 || got[0]["name"] != "新目录" {
		t.Fatalf("TTL 过期后未刷新目录顺序: %v", got)
	}
}

func TestR3LinkCacheTTLAndEditedMessage(t *testing.T) {
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	cfg := testConfig()
	cfg.App.DataDir = tmp
	tgSvc := NewTGService(&cfg, st, r3Pipeline(t, &cfg, st, nil, nil))
	key := "bot|start1"
	tgSvc.cache[key] = linkCacheEntry{URL: "https://115.com/s/legacy"} // 无 FetchedAt 的旧缓存
	if _, _, ok := tgSvc.cachedLink(key); ok {
		t.Fatal("无时间戳的旧缓存应视为过期")
	}
	tgSvc.cache[key] = linkCacheEntry{URL: "https://115.com/s/fresh", FetchedAt: time.Now().Unix()}
	if u, _, ok := tgSvc.cachedLink(key); !ok || u != "https://115.com/s/fresh" {
		t.Fatal("新鲜缓存未命中")
	}
	tgSvc.cache[key] = linkCacheEntry{URL: "https://115.com/s/stale", FetchedAt: time.Now().Add(-linkCacheTTL - time.Minute).Unix()}
	if _, _, ok := tgSvc.cachedLink(key); ok {
		t.Fatal("超过 TTL 的缓存不应命中")
	}

	m := &tg.Message{ID: 5, Message: "新正文 完结", EditDate: 123}
	if !isTGMessageEdited(m, map[string]any{"raw": "旧正文 热更"}) {
		t.Fatal("编辑后正文变化应判为需重处理")
	}
	if isTGMessageEdited(m, map[string]any{"raw": "新正文 完结"}) {
		t.Fatal("正文未变不应重复处理")
	}
	m.EditDate = 0
	if isTGMessageEdited(m, map[string]any{"raw": "旧正文 热更"}) {
		t.Fatal("EditDate=0 不应判为编辑消息")
	}
}

func TestR3JudgeKeepsArchivedAndCleanedState(t *testing.T) {
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":600,"name":"某剧","status":"Ended","number_of_episodes":8}`))
	}))
	defer tmdbSrv.Close()
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	cfg := testConfig()
	cfg.Transfer.Enabled = true
	cfg.Transfer.DryRun = false
	cfg.Transfer.Strategy = "reshare"
	tm := NewTMDB(TMDBConfig{APIKey: "x"})
	tm.Base = tmdbSrv.URL
	pipe := r3Pipeline(t, &cfg, st, r3Adapter{shareOK: false}, nil)
	pipe.TMDB = tm
	pipe.Emby.Ready = false

	st.TouchItem(600, map[string]any{"title": "某剧", "category": "国产剧", "state": "archived"})
	st.exec("UPDATE items SET archived_at=datetime('now','-3 hours') WHERE tmdb_id=600")
	pipe.judgeLocked(600, "test", map[string]any{"state": "完结", "link": "https://115.com/s/abc"})
	if got := asStr(st.GetItem(600)["state"]); got != "archived" {
		t.Fatalf("重复判完结且转存失败时 archived 不应丢失: %s", got)
	}

	// cleaned 即使重跑也保持 cleaned
	pipe.Adapter = r3Adapter{shareOK: true}
	st.TouchItem(601, map[string]any{"title": "某剧2", "category": "国产剧", "state": "cleaned"})
	pipe.judgeLocked(601, "test", map[string]any{"state": "完结", "link": "https://115.com/s/abc"})
	if got := asStr(st.GetItem(601)["state"]); got != "cleaned" {
		t.Fatalf("cleaned 不应被复活为其它状态: %s", got)
	}
}
