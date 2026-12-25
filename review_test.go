package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestGiBSizeAndRawUTF8(t *testing.T) {
	msg := "[电影]：5 - 名为“岚”的时间 (2026)\n4K Amazon WEB-DL HDR10\n文件：1 个 ｜ 大小：11.66 GiB\n📂 分类：纪录片\n🍿 TMDB ID：1761050"
	p := parseMessage(msg)
	if p == nil || asStr(p.SizeText) != "11.66GiB" {
		t.Fatalf("GiB 体积未解析: %+v", p)
	}
	classic := "🎥 国产剧: 狂徒 (2026) {tmdb-331281}\n完结 S01 2160p\n📦 体 积: 11.57GiB"
	p2 := parseMessage(classic)
	if p2 == nil || asStr(p2.SizeText) != "11.57GiB" {
		t.Fatalf("经典格式 GiB 未解析: %+v", p2)
	}
	long := "[剧集]：" + strings.Repeat("剧", 2100) + " (2026)\nS01E01 · 完结\n📂 分类：国产剧\n🍿 TMDB ID：1"
	p3 := parseMessage(long)
	if p3 == nil || len([]rune(p3.Raw)) != 2000 || !utf8.ValidString(p3.Raw) {
		t.Fatalf("Raw 截断异常: runes=%d valid=%v", len([]rune(p3.Raw)), utf8.ValidString(p3.Raw))
	}
}

func TestCategoriesImmediateEffect(t *testing.T) {
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "state.db"))
	defer st.Close()
	cfg := defaultConfig()
	cfg.Finish.IncludeCategories = []string{"国产剧"}
	pipe := NewPipeline(&cfg, st, NewTMDB(TMDBConfig{APIKey: "x"}), NullAdapter{},
		NewCleaner(cfg.Cleanup, func(s string) bool { return parseDirName(filepath.Base(s)) != nil }))
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}
	req := httptest.NewRequest("POST", "/api/categories", strings.NewReader(`{"include":["日漫","国产剧"],"exclude":[]}`))
	rec := httptest.NewRecorder()
	ws.handleCategoriesPost(rec, req)
	if rec.Code != 200 {
		t.Fatalf("POST 分类失败: %d %s", rec.Code, rec.Body.String())
	}
	inc, _ := pipe.Categories()
	if !containsStr(inc, "日漫") || !containsStr(cfg.Finish.IncludeCategories, "日漫") {
		t.Fatalf("分类修改未即时生效: pipe=%v cfg=%v", inc, cfg.Finish.IncludeCategories)
	}
	ok, why := pipe.allowedCategory(map[string]any{"category": "日漫"})
	if !ok || why != "ok" {
		t.Fatalf("新分类未放行: %v %v", ok, why)
	}
}
