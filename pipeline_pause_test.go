package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type pauseTestAdapter struct {
	NullAdapter
	mu            sync.Mutex
	reshareCalls  int
	transferCalls int
	ok            bool
}

func (a *pauseTestAdapter) Name() string { return "pause-test" }
func (a *pauseTestAdapter) ResolveShareIndex(category string) (int, string) {
	return 2, "测试分享目录"
}
func (a *pauseTestAdapter) SubmitShareStrm(link string, reshare bool, pathIndex int) TransferResult {
	a.mu.Lock()
	a.reshareCalls++
	a.mu.Unlock()
	if a.ok {
		return TransferResult{OK: true, Code: "0", Detail: "share ok"}
	}
	return TransferResult{OK: false, Code: "restricted", Detail: "账号分享受限"}
}
func (a *pauseTestAdapter) TransferShare(link, password, targetRel string) TransferResult {
	a.mu.Lock()
	a.transferCalls++
	a.mu.Unlock()
	return TransferResult{OK: a.ok, Code: "0", Detail: "transfer ok"}
}
func (a *pauseTestAdapter) calls() (int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reshareCalls, a.transferCalls
}

func pauseTestPipe(t *testing.T, cfg *Config, st *Store, ad Adapter) *Pipeline {
	t.Helper()
	t.Setenv("EMBY_KEY", "")
	t.Setenv("EMBY_URL", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":7001,"name":"测试剧","status":"Ended","number_of_episodes":12,"in_production":false}`))
	}))
	t.Cleanup(srv.Close)
	pipe := r3Pipeline(t, cfg, st, ad, nil)
	tm := NewTMDB(TMDBConfig{APIKey: "test", Language: "zh-CN", Timeout: 3})
	tm.Base = srv.URL
	pipe.TMDB = tm
	return pipe
}

func pauseTestCfg() Config {
	cfg := testConfig()
	cfg.Transfer.Enabled = true
	cfg.Transfer.DryRun = false
	cfg.Transfer.Strategy = "reshare"
	cfg.Finish.AlwaysReshare = true
	cfg.Notify.OnFinish = false
	return cfg
}

func seedPauseItem(t *testing.T, st *Store, tid int64, state, title string) {
	t.Helper()
	st.TouchItem(tid, map[string]any{"title": title, "year": int64(2026), "category": "国产剧", "state": state})
	st.UpsertMessage(ParsedMsg{
		ChannelID: -100, MsgID: tid, TmdbID: tid, Title: title, Category: "国产剧",
		Year: 2026, State: "完结", Link: "https://115cdn.com/s/swtest" + itoa64(tid), Password: "abcd",
	})
}

func countActions(st *Store, tmdbID int64, kind, result string) int {
	rows := st.query("SELECT COUNT(*) AS n FROM actions WHERE tmdb_id=? AND kind=? AND result=?", tmdbID, kind, result)
	if len(rows) == 0 {
		return 0
	}
	return int(asInt(rows[0]["n"]))
}

// 暂停期间：判定/监测继续（state=finished），但绝不调用转存/分享适配器，并记录暂停原因；重复判定不刷日志。
func TestPauseSkipsTransferAndMarksPaused(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := pauseTestCfg()
	ad := &pauseTestAdapter{ok: true}
	pipe := pauseTestPipe(t, &cfg, st, ad)
	seedPauseItem(t, st, 7001, "watching", "测试剧")

	info := pipe.SetTransferPause(true, "115 账号分享受限", "")
	if info["active"] != true {
		t.Fatalf("pause not active: %v", info)
	}
	res := pipe.Judge(7001, "message", nil)
	if res["paused"] != true {
		t.Fatalf("judge during pause should flag paused: %v", res)
	}
	if r, _ := ad.calls(); r != 0 {
		t.Fatalf("暂停期间不应调用适配器，reshare=%d", r)
	}
	it := st.GetItem(7001)
	if asStr(it["state"]) != "finished" || asStr(it["pause_state"]) != "paused" || asStr(it["pause_reason"]) != "115 账号分享受限" {
		t.Fatalf("暂停条目标记错误: state=%v pause_state=%v reason=%v", it["state"], it["pause_state"], it["pause_reason"])
	}
	if n := countActions(st, 7001, "transfer_pause", "paused"); n != 1 {
		t.Fatalf("应记录 1 条 transfer_pause 日志，实际 %d", n)
	}
	if n := countActions(st, 7001, "reshare", "True"); n != 0 {
		t.Fatalf("暂停期间不应有成功 reshare 记录，实际 %d", n)
	}
	// 重复判定（手动/巡检）不重复调用、不重复刷日志
	pipe.Judge(7001, "manual", nil)
	if r, _ := ad.calls(); r != 0 {
		t.Fatalf("重复判定仍不应调用适配器，reshare=%d", r)
	}
	if n := countActions(st, 7001, "transfer_pause", "paused"); n != 1 {
		t.Fatalf("重复判定不应重复记 transfer_pause 日志，实际 %d", n)
	}
	// 直接调用 planTransfer 也必须被拦截
	pr := pipe.planTransfer(7001, st.GetItem(7001), nil)
	if pr["paused"] != true {
		t.Fatalf("planTransfer 暂停拦截失效: %v", pr)
	}
	if r, _ := ad.calls(); r != 0 {
		t.Fatalf("planTransfer 不应调用适配器，reshare=%d", r)
	}
}

// 开启暂停会把当前 finished 条目批量标记 paused（archived/cleaned/watching 不受影响），状态持久化。
func TestPauseBatchMarksFinishedAndPersists(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := pauseTestCfg()
	pipe := pauseTestPipe(t, &cfg, st, &pauseTestAdapter{ok: true})
	seedPauseItem(t, st, 8001, "finished", "待转存甲")
	seedPauseItem(t, st, 8002, "finished", "待转存乙")
	st.TouchItem(8003, map[string]any{"title": "已归档", "state": "archived"})
	st.TouchItem(8004, map[string]any{"title": "追更中", "state": "watching"})
	st.TouchItem(8005, map[string]any{"title": "已清理", "state": "cleaned"})

	info := pipe.SetTransferPause(true, "账号限制分享", "")
	if asInt(info["paused_items"]) != 2 {
		t.Fatalf("应暂停 2 条，实际 %v", info["paused_items"])
	}
	for _, tid := range []int64{8001, 8002} {
		it := st.GetItem(tid)
		if asStr(it["pause_state"]) != "paused" || asStr(it["pause_reason"]) != "账号限制分享" || asStr(it["state"]) != "finished" {
			t.Fatalf("tid=%d 暂停标记错误: %v", tid, it)
		}
	}
	for tid, want := range map[int64]string{8003: "archived", 8004: "watching", 8005: "cleaned"} {
		it := st.GetItem(tid)
		if asStr(it["state"]) != want || asStr(it["pause_state"]) == "paused" {
			t.Fatalf("tid=%d 不应被暂停: state=%v pause_state=%v", tid, it["state"], it["pause_state"])
		}
	}
	// 自动重试列表应排除暂停条目
	if due := st.FinishedForRetry(-1); len(due) != 0 {
		t.Fatalf("FinishedForRetry 不应包含暂停条目: %v", due)
	}
	// 持久化：重新打开库/新建 Pipeline 依然为暂停态
	pipe2 := pauseTestPipe(t, &cfg, st, &pauseTestAdapter{ok: true})
	got := pipe2.TransferPause()
	if !got.Active || got.Reason != "账号限制分享" {
		t.Fatalf("暂停状态未持久化: %+v", got)
	}
}

// 恢复处理：按序逐条重放暂停条目（每条只分享一次），已归档条目再次判定/转存不重复分享。
func TestResumeReplaysOnceAndNoDuplicateShare(t *testing.T) {
	oldDelay := resumeReplayDelay
	resumeReplayDelay = 10 * time.Millisecond
	t.Cleanup(func() { resumeReplayDelay = oldDelay })

	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := pauseTestCfg()
	ad := &pauseTestAdapter{ok: true}
	pipe := pauseTestPipe(t, &cfg, st, ad)
	seedPauseItem(t, st, 7001, "finished", "恢复剧甲")
	seedPauseItem(t, st, 7002, "finished", "恢复剧乙")
	pipe.SetTransferPause(true, "账号限制分享", "")
	if r, _ := ad.calls(); r != 0 {
		t.Fatalf("暂停开启不应触发转存: %d", r)
	}

	info := pipe.SetTransferPause(false, "", "权限已恢复")
	if info["active"] != false || asInt(info["replayed"]) != 2 {
		t.Fatalf("恢复响应异常: %v", info)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a, b := st.GetItem(7001), st.GetItem(7002)
		if asStr(a["state"]) == "archived" && asStr(b["state"]) == "archived" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, tid := range []int64{7001, 7002} {
		it := st.GetItem(tid)
		if asStr(it["state"]) != "archived" || asStr(it["pause_state"]) == "paused" {
			t.Fatalf("tid=%d 恢复后应归档且清除暂停: %v", tid, it)
		}
	}
	r, _ := ad.calls()
	if r != 2 {
		t.Fatalf("恢复处理应每条只分享一次，实际 reshare=%d", r)
	}
	rows := st.query("SELECT COUNT(*) AS n FROM actions WHERE kind='transfer_resume' AND result='resumed'")
	if len(rows) == 0 || asInt(rows[0]["n"]) < 1 {
		t.Fatalf("缺少 transfer_resume 日志: %v", rows)
	}

	// 已归档条目不因再次判定/转存而重复分享
	pipe.Judge(7001, "manual", nil)
	pr := pipe.planTransfer(7001, st.GetItem(7001), nil)
	if pr["duplicate"] != true || pr["reason"] != "already_archived" {
		t.Fatalf("已归档条目应被防重复拦截: %v", pr)
	}
	r2, _ := ad.calls()
	if r2 != 2 {
		t.Fatalf("已归档条目不应重复分享，实际 reshare=%d", r2)
	}
}

// 历史已有成功转存记录但状态仍为 finished（异常遗留）时：不再重复分享，并纠正为 archived。
func TestDuplicateGuardRecoversArchivedFromSuccessAction(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := pauseTestCfg()
	ad := &pauseTestAdapter{ok: true}
	pipe := pauseTestPipe(t, &cfg, st, ad)
	seedPauseItem(t, st, 9001, "finished", "历史已分享")
	st.LogAction("reshare", int64(9001), "目录", "https://115cdn.com/s/old -> 0", "True")

	pr := pipe.planTransfer(9001, st.GetItem(9001), nil)
	if pr["duplicate"] != true {
		t.Fatalf("已有成功分享记录应跳过: %v", pr)
	}
	if r, _ := ad.calls(); r != 0 {
		t.Fatalf("不应重复调用适配器，实际 %d", r)
	}
	if it := st.GetItem(9001); asStr(it["state"]) != "archived" {
		t.Fatalf("应纠正为 archived，实际 %v", it["state"])
	}
}

// /api/pause 接口：GET 查询、POST 开启/恢复、非法 action 拒绝。
func TestPauseAPIEndpoints(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := pauseTestCfg()
	pipe := pauseTestPipe(t, &cfg, st, &pauseTestAdapter{ok: true})
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "192.168.3.50:12345"
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rec := httptest.NewRecorder()
		ws.ServeHTTP(rec, req)
		return rec
	}
	rec := do("GET", "/api/pause", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"active":false`) {
		t.Fatalf("GET /api/pause 应为未暂停: %d %s", rec.Code, rec.Body.String())
	}
	rec = do("POST", "/api/pause", `{"action":"pause","reason":"115账号分享受限"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"active":true`) {
		t.Fatalf("POST pause 失败: %d %s", rec.Code, rec.Body.String())
	}
	rec = do("POST", "/api/pause", `{"action":"resume","note":"已恢复"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"active":false`) {
		t.Fatalf("POST resume 失败: %d %s", rec.Code, rec.Body.String())
	}
	rec = do("POST", "/api/pause", `{"action":"bad"}`)
	if rec.Code != 400 {
		t.Fatalf("非法 action 应返回 400，实际 %d", rec.Code)
	}
}
