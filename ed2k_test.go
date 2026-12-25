package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
)

func TestEd2kLinkDetect(t *testing.T) {
	u := telegraphLink("《天是红河岸》115分享链接\n请勿转发。\nhttps://telegra.ph/天是红河岸-FBNAYW-12-17-12-17")
	if u != "https://telegra.ph/天是红河岸-FBNAYW-12-17-12-17" {
		t.Fatalf("telegraph 提取错误: %q", u)
	}
	if !isEd2kLink(u) || !isEd2kLink("ed2k://|file|a.mkv|1|abc|/") || is115Share(u) {
		t.Fatal("ed2k 判定错误")
	}
	if !is115Share("https://115cdn.com/s/swlqo3l33xj?password=i069") || isEd2kLink("https://115cdn.com/s/abc") {
		t.Fatal("115 分享判定错误")
	}
	// 按钮直接给 telegra.ph 链接也能识别
	kind, val := extractLink([][]Button{{Button{URL: u}}})
	if kind != "url" || val != u {
		t.Fatalf("按钮链接识别失败: %q %q", kind, val)
	}
}

func TestPickLinkTelegraph(t *testing.T) {
	text := "《天是红河岸》115分享链接\n请勿转发。\nhttps://telegra.ph/天是红河岸-FBNAYW-12-17-12-17"
	m := &tg.Message{Message: text, Entities: []tg.MessageEntityClass{&tg.MessageEntityURL{
		Offset: 0, Length: 10, // 偏移随意：兜底走正文正则
	}}}
	u, _, ok := pickLink(m, 314054, "天是红河岸")
	if !ok || !strings.HasPrefix(u, "https://telegra.ph/") {
		t.Fatalf("pickLink 未识别 telegraph: %v %q", ok, u)
	}
	// 其他剧的 telegraph 回复不应被抢
	if _, _, ok := pickLink(m, 999999, "别的剧"); ok {
		t.Fatal("标题/ID 不匹配却命中")
	}
}

func TestPlanTransferSkipsEd2k(t *testing.T) {
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "state.db"))
	defer st.Close()
	cfg := testConfig()
	cfg.Transfer.Enabled = true
	cfg.Transfer.DryRun = false
	cfg.Transfer.Strategy = "reshare"
	pipe := NewPipeline(&cfg, st, NewTMDB(TMDBConfig{APIKey: "x"}), NullAdapter{},
		NewCleaner(cfg.Cleanup, func(s string) bool { return parseDirName(filepath.Base(s)) != nil }))
	link := "https://telegra.ph/天是红河岸-FBNAYW-12-17-12-17"
	st.TouchItem(314054, map[string]any{"title": "天是红河岸", "year": int64(2026), "category": "日漫", "state": "finished"})
	item := st.GetItem(314054)
	res := pipe.planTransfer(314054, item, map[string]any{"link": link})
	if asStr(res["reason"]) != "ed2k_skip" {
		t.Fatalf("应识别 ed2k 跳过: %v", res)
	}
	it := st.GetItem(314054)
	if asStr(it["state"]) != "skipped" || asStr(it["note"]) != "ed2k_skip" {
		t.Fatalf("条目未标 skipped/ed2k_skip: %v %v", it["state"], it["note"])
	}
	acts := st.ListActions(5)
	if len(acts) == 0 || asStr(acts[0]["result"]) != "ed2k_skip" {
		t.Fatalf("动作日志未记录 ed2k_skip: %v", acts)
	}
}
