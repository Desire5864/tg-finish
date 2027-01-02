package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCinemaUIEmbeddedAndServed(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	cfg := testConfig()
	pipe := r3Pipeline(t, &cfg, st, nil, nil)
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "192.168.3.50:12345"
	rec := httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET / code = %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	html := rec.Body.String()
	mustHave := []string{
		`data-d-theme-btn="light"`, `data-d-theme-btn="dark"`, `tgf-d-theme`,
		`sizeText(`, `m_size`, `localTodayStr()`, `itemQuery()`,
		`/api/cleanup/plan?tmdb=`, `/api/cleanup/execute?tmdb=`, `/api/judge?tmdb=`, `/api/scan`,
		`/api/categories`, `/api/records?date=`, `/api/items?date=`,
		`X-Token`, `application/json`, `Content-Type`,
		`data-save-cats`, `data-reset-cats`, `openCleanupModal`, `js-item-date`,
		`/api/pause`, `data-resume-pause`, `pause_state`, `transfer_pause`,
	}
	for _, m := range mustHave {
		if !strings.Contains(html, m) {
			t.Fatalf("嵌入页面缺少关键实现标记: %s", m)
		}
	}
	mustNotHave := []string{
		`alert(`, `confirm(`,
		`<script src="http`, `<link rel="stylesheet" href="http`,
		`示意封面`, `预览模式`, `快照精简`, `预览未发送`,
		`sizeNum(`, `大小仅显示数字`, `大小（去单位）`, `大小（纯数字）`,
	}
	for _, m := range mustNotHave {
		if strings.Contains(html, m) {
			t.Fatalf("正式页面不应包含原生弹窗/外部资源/原型残留文案: %s", m)
		}
	}
}

func TestCinemaUIItemDateQueryContract(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	cfg := testConfig()
	pipe := r3Pipeline(t, &cfg, st, nil, nil)
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}

	now := time.Now()
	d0 := time.Date(now.Year(), now.Month(), now.Day(), 10, 0, 0, 0, time.Local)
	d1 := d0.AddDate(0, 0, -1)
	d5 := d0.AddDate(0, 0, -5)
	for i, tc := range []struct {
		d   time.Time
		tid int64
	}{{d0, 2001}, {d1, 2002}, {d5, 2003}} {
		st.UpsertMessage(ParsedMsg{ChannelID: -1, MsgID: int64(i + 1), MsgDate: tc.d.UTC().Format(time.RFC3339), TmdbID: tc.tid, Title: "剧", State: "完结"})
		st.TouchItem(tc.tid, map[string]any{"title": "剧", "state": "archived"})
	}

	queryIDs := func(rawQuery string) map[int64]bool {
		req := httptest.NewRequest("GET", "/api/items"+rawQuery, nil)
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		ws.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("GET %s code=%d", rawQuery, rec.Code)
		}
		var body struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		out := map[int64]bool{}
		for _, it := range body.Items {
			out[asInt(it["tmdb_id"])] = true
		}
		return out
	}

	gotDate := queryIDs("?date=" + d1.Format("2006-01-02"))
	if len(gotDate) != 1 || !gotDate[2002] {
		t.Fatalf("?date=昨天 应只返回 2002，得到 %v", gotDate)
	}
	got3 := queryIDs("?days=3")
	if !got3[2001] || !got3[2002] || got3[2003] {
		t.Fatalf("?days=3 应返回最近三天两条而非 5 天前的 2003，得到 %v", got3)
	}
	gotAll := queryIDs("?days=0")
	if len(gotAll) != 3 {
		t.Fatalf("?days=0 应返回全部 3 条，得到 %v", gotAll)
	}
}
