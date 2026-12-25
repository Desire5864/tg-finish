package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testConfig() Config {
	cfg := defaultConfig()
	cfg.Finish.IncludeCategories = nil
	return cfg
}

func TestParser(t *testing.T) {
	base := "[剧集]：某剧 (2026)\n{EP}\n4K WEB-DL\n文件：8 个 ｜ 大小：10 GB\n\n📂 分类：国产剧\n🎭 类型：剧情\n🍿 TMDB ID：123456\n📝 简介：{DESC}"
	p := parseMessage(strings.ReplaceAll(strings.ReplaceAll(base, "{EP}", "S01E01-E08"), "{DESC}", "本剧讲述主角在完结篇之后的故事"))
	if p == nil || asStr(p.State) != "热更" {
		t.Fatalf("简介含完结应判热更，得 %+v", p)
	}
	p = parseMessage(strings.ReplaceAll(strings.ReplaceAll(base, "{EP}", "S01E01-E08 · 完结"), "{DESC}", "普通简介"))
	if asStr(p.State) != "完结" {
		t.Fatalf("明确 · 完结应判完结，得 %v", p.State)
	}
	if asInt(p.EpisodeEnd) != 8 || asInt(p.Season) != 1 || asInt(p.Episode) != 1 || asInt(p.TmdbID) != 123456 {
		t.Fatalf("字段解析错误: %+v", p)
	}
	p = parseMessage(strings.ReplaceAll(strings.ReplaceAll(base, "{EP}", "S01E08-E12"), "{DESC}", "完结"))
	if asInt(p.EpisodeEnd) != 12 {
		t.Fatalf("S01E08-E12 episode_end=%v", p.EpisodeEnd)
	}
	// 纪录片不被兜底成电影
	p = parseMessage("[纪录片]：一部片 (2026)\n4K WEB-DL\n文件：1 个 ｜ 大小：5 GB\n\n🍿 TMDB ID：999")
	if p == nil || asStr(p.Category) != "纪录片" {
		t.Fatalf("纪录片分类保留失败: %+v", p)
	}
	// 经典格式
	p = parseMessage("🎥 国产剧: 狂徒 (2026) {tmdb-331281}\n完结 S01 2160p WEB-DL H265 DDP.2.0 国语 中字\n📦 体 积: 11.57G\n⭐ 评 分: 0")
	if p == nil || asStr(p.State) != "完结" || asInt(p.TmdbID) != 331281 || asStr(p.SizeText) != "11.57G" {
		t.Fatalf("经典格式解析失败: %+v", p)
	}
}

func TestUTF16Slice(t *testing.T) {
	text := "🔗 疾风劲草 (2026) {tmdb-300451} 完结 8.79G"
	full := u16Slice(text, 0, 9999)
	if !strings.Contains(full, "tmdb-300451") {
		t.Fatalf("整行切片失败: %q", full)
	}
	if got := u16Slice(text, 2, 4); got != " 疾风劲" {
		t.Fatalf("emoji 后偏移错误: %q", got)
	}
}

func TestLinkRegex(t *testing.T) {
	got := reChainURL.FindString("115视频分享（永久有效）\nhttps://115cdn.com/s/swllx8r33xj?password=emcx")
	if got != "https://115cdn.com/s/swllx8r33xj?password=emcx" {
		t.Fatalf("链接解析错误: %q", got)
	}
	got = reChainURL.FindString("链接https://115cdn.com/s/abc，请勿转发")
	if got != "https://115cdn.com/s/abc" {
		t.Fatalf("吞了中文标点: %q", got)
	}
}

func TestShareParse(t *testing.T) {
	c, p := parseShare("https://115cdn.com/s/swlqzfn33xj?password=m078")
	if c != "swlqzfn33xj" || p != "m078" {
		t.Fatalf("parseShare: %q %q", c, p)
	}
	c, p = parseShare("https://115cdn.com/s/abc")
	if c != "abc" || p != "" {
		t.Fatalf("无密码: %q %q", c, p)
	}
	if c, _ := parseShare("not a url"); c != "" {
		t.Fatalf("非法链接应返回空: %q", c)
	}
}

func TestCleanerGuards(t *testing.T) {
	tmp := t.TempDir()
	c := NewCleaner(CleanupConfig{AllowPrefix: "", Enabled: true, DryRun: false}, func(p string) bool {
		return parseDirName(filepath.Base(p)) != nil
	})
	if ok, why := c.allowed(filepath.Join(tmp, "Emby", "剧 (2026) {tmdb-1}")); ok || why != "no_allow_prefix" {
		t.Fatalf("空前缀应拒绝: %v %v", ok, why)
	}
	// 标题含 / 不产生多余目录
	p := targetPath(filepath.Join(tmp, "Emby"), "国产剧", map[string]string{"国产剧": "电视剧/国产剧"}, "上/下", 2026, 3)
	if p == "" || strings.Contains(filepath.Base(p), "/") || !strings.Contains(filepath.Base(p), "上／下") {
		t.Fatalf("标题替换失败: %q", p)
	}
	// 越界
	root := filepath.Join(tmp, "Emby")
	c2 := NewCleaner(CleanupConfig{AllowPrefix: root, Enabled: true, DryRun: false}, func(p string) bool {
		return parseDirName(filepath.Base(p)) != nil
	})
	outside := filepath.Join(tmp, "别处", "剧 (2026) {tmdb-2}")
	os.MkdirAll(outside, 0o755)
	if ok, why := c2.allowed(outside); ok || why != "out_of_prefix" {
		t.Fatalf("越界应拒绝: %v %v", ok, why)
	}
}

func TestStore(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mode := st.query("PRAGMA journal_mode")[0]["journal_mode"]
	if strings.ToLower(asStr(mode)) != "wal" {
		t.Fatalf("journal_mode=%v", mode)
	}
	tid := int64(9)
	st.LogAction("reshare", tid, "旧目录", "old", "True")
	time.Sleep(1100 * time.Millisecond)
	st.LogAction("reshare", tid, "新目录", "new", "False")
	rows := st.DailyRecords(time.Now().Format("2006-01-02"))
	found := false
	for _, r := range rows {
		if asInt(r["tmdb_id"]) == tid {
			found = true
			if asStr(r["target"]) != "新目录" {
				t.Fatalf("daily_records 未取最新: %v", r)
			}
		}
	}
	if !found {
		t.Fatal("daily_records 没找到记录")
	}
	// archived_before：只返回 archived 且过期
	st.TouchItem(11, map[string]any{"state": "archived", "title": "旧片", "category": "纪录片"})
	st.exec("UPDATE items SET archived_at=datetime('now','-2 hours') WHERE tmdb_id=11")
	st.TouchItem(12, map[string]any{"state": "finished", "title": "未转存"})
	rows2 := st.ArchivedBefore(120)
	if len(rows2) != 1 || asInt(rows2[0]["tmdb_id"]) != 11 {
		t.Fatalf("archived_before=%v", rows2)
	}
}

func TestCleanupPlanAndAuto(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "Emby")
	media := filepath.Join(root, "纪录片", "片 (2026) {tmdb-9}")
	os.MkdirAll(media, 0o755)
	cfg := testConfig()
	cfg.Library.Root = root
	cfg.Cleanup.AllowPrefix = root
	cfg.Cleanup.Enabled = true
	cfg.Cleanup.DryRun = false
	cfg.Cleanup.RequireComplete = false
	cfg.Cleanup.Auto = true
	cfg.Cleanup.AutoDelayMinutes = 120
	cfg.Cleanup.Backend = "fuse"
	cfg.Cleanup.QuietMinutes = 0
	cleaner := NewCleaner(cfg.Cleanup, func(p string) bool { return parseDirName(filepath.Base(p)) != nil })
	st, _ := OpenStore(filepath.Join(tmp, "state.db"))
	defer st.Close()
	st.ReplaceLibrary([]LibraryRow{{Path: media, TmdbID: 9, Title: "片", Year: 2026, Category: "纪录片"}})
	tm := NewTMDB(TMDBConfig{APIKey: "x"})
	pipe := NewPipeline(&cfg, st, tm, NullAdapter{}, cleaner)
	st.TouchItem(9, map[string]any{"state": "finished", "title": "片", "category": "纪录片"})
	plan := pipe.cleanupPlan([]int64{9})
	if len(plan["accepted"].([]map[string]any)) != 0 {
		t.Fatalf("finished 不应列入可删: %v", plan)
	}
	if !hasReason(plan["rejected"], "not_archived") {
		t.Fatalf("应给出 not_archived: %v", plan["rejected"])
	}
	st.TouchItem(9, map[string]any{"state": "archived"})
	plan = pipe.cleanupPlan([]int64{9})
	if len(plan["accepted"].([]map[string]any)) != 1 {
		t.Fatalf("archived 应可清理: %v", plan)
	}
	// 未过期不删
	pipe.AutoCleanup()
	if _, err := os.Stat(media); err != nil {
		t.Fatal("未过缓冲期被删了")
	}
	st.exec("UPDATE items SET archived_at=datetime('now','-3 hours') WHERE tmdb_id=9")
	pipe.AutoCleanup()
	if _, err := os.Stat(media); !os.IsNotExist(err) {
		t.Fatal("过期后应被自动删除")
	}
	if asStr(st.GetItem(9)["state"]) != "cleaned" {
		t.Fatalf("state=%v", st.GetItem(9)["state"])
	}
}

func TestPendingArchiveAndQuiet(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "Emby")
	media := filepath.Join(root, "正在热更", "国产剧", "测试剧 (2026) {tmdb-999}")
	os.MkdirAll(media, 0o755)
	os.WriteFile(filepath.Join(media, "ep1.mkv"), []byte("x"), 0o644)
	pendingDir := filepath.Join(tmp, "自动推送")
	pendingShow := filepath.Join(pendingDir, "测试剧 (2026) {tmdb-999} (DoVi)")
	os.MkdirAll(pendingShow, 0o755)
	// 空目录不算待处理
	os.WriteFile(pendingShow+"/x.tmp", []byte("x"), 0o644)
	cfg := testConfig()
	cfg.Library.Root = root
	cfg.Cleanup.AllowPrefix = root
	cfg.Cleanup.Enabled = true
	cfg.Cleanup.DryRun = false
	cfg.Cleanup.RequireComplete = false
	cfg.Cleanup.Backend = "fuse"
	cfg.Cleanup.MaxPerRun = 5
	cfg.Cleanup.PendingDirs = []string{pendingDir}
	cfg.Cleanup.QuietMinutes = 20
	cleaner := NewCleaner(cfg.Cleanup, func(p string) bool { return parseDirName(filepath.Base(p)) != nil })
	st, _ := OpenStore(filepath.Join(tmp, "s.db"))
	defer st.Close()
	st.ReplaceLibrary([]LibraryRow{{Path: media, TmdbID: 999, Title: "测试剧", Year: 2026, Category: "国产剧", IsHot: 1}})
	st.TouchItem(999, map[string]any{"state": "archived", "title": "测试剧", "category": "国产剧"})
	pipe := NewPipeline(&cfg, st, NewTMDB(TMDBConfig{APIKey: "x"}), NullAdapter{}, cleaner)
	plan := pipe.cleanupPlan([]int64{999})
	if len(plan["accepted"].([]map[string]any)) != 0 || !hasReason(plan["rejected"], "pending_archive") {
		t.Fatalf("pending 未拦: %v", plan)
	}
	// 清掉空壳目录后仍被「近期变动」拦
	os.RemoveAll(pendingShow)
	plan = pipe.cleanupPlan([]int64{999})
	if len(plan["accepted"].([]map[string]any)) != 0 || !hasReason(plan["rejected"], "recent_change") {
		t.Fatalf("recent_change 未拦: %v", plan)
	}
	// 文件改老后通过
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(media, "ep1.mkv"), old, old)
	os.Chtimes(media, old, old)
	plan = pipe.cleanupPlan([]int64{999})
	if len(plan["accepted"].([]map[string]any)) != 1 {
		t.Fatalf("应通过: %v", plan)
	}
	// CD2 未就绪时不删除
	cfg2 := cfg
	cfg2.Cleanup.Backend = "cd2"
	cleaner2 := NewCleaner(cfg2.Cleanup, func(p string) bool { return parseDirName(filepath.Base(p)) != nil })
	pipe2 := NewPipeline(&cfg2, st, NewTMDB(TMDBConfig{APIKey: "x"}), NullAdapter{}, cleaner2)
	res := pipe2.CleanupExecute([]int64{999})
	results := res["results"].([]map[string]any)
	if len(results) == 0 || !strings.HasPrefix(asStr(results[0]["result"]), "failed:cd2") {
		t.Fatalf("CD2 未就绪返回异常: %v", results)
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatal("CD2 未就绪时源文件不能删")
	}
}

func hasReason(v any, want string) bool {
	arr, _ := v.([]map[string]any)
	for _, x := range arr {
		if asStr(x["reason"]) == want {
			return true
		}
	}
	return false
}

func TestJudgeFinished(t *testing.T) {
	info := &TVInfo{Status: "Returning Series", NumberOfEpisodes: 30}
	ev := int64(24)
	tid := int64(21)
	fin, reason, _ := judgeFinished(info, &ev, testConfig().Finish, true, &tid)
	if !fin || reason != "message_ended" {
		t.Fatalf("TG 标完结应认完结: %v %s", fin, reason)
	}
	fin, reason, _ = judgeFinished(info, &ev, testConfig().Finish, false, nil)
	if fin {
		t.Fatalf("TMDB 未完结且无消息标记不应完结: %s", reason)
	}
}

func TestDocumentaryOnlySeries(t *testing.T) {
	sample := "[电影]：5 - 名为“岚”的时间 (2026)\n4K Amazon WEB-DL HDR10 EAC3 2.0\n文件：1 个 ｜ 大小：11.66 GiB\n备注：内封简｜繁\n\n📂 分类：纪录片\n🎭 类型：纪录,音乐\n🍿 TMDB ID：1761050 (https://www.themoviedb.org/movie/1761050)\n⭐️ 评分：10.0"
	p := parseMessage(sample)
	if p == nil {
		t.Fatal("样例未解析")
	}
	if !p.IsMovie || asStr(p.Category) != "纪录片" || asInt(p.TmdbID) != 1761050 {
		t.Fatalf("电影标记/分类/ID 错误: %+v", p)
	}
	tmp := t.TempDir()
	st, _ := OpenStore(filepath.Join(tmp, "state.db"))
	defer st.Close()
	cfg := testConfig()
	cfg.Finish.IncludeCategories = []string{"纪录片"}
	pipe := NewPipeline(&cfg, st, NewTMDB(TMDBConfig{APIKey: "x"}), NullAdapter{},
		NewCleaner(cfg.Cleanup, func(s string) bool { return parseDirName(filepath.Base(s)) != nil }))
	pipe.HandleMessage(MsgRec{ChannelID: -1001, MsgID: 1, Text: sample, Bot: "gimy115_user_bot"}, false)
	if len(st.ListItems(10)) != 0 {
		t.Fatalf("纪录片电影不应生成条目: %v", st.ListItems(10))
	}
	// 判定闸同样拦住纪录片电影（即使消息标了完结）
	if ok, why := pipe.allowedCategory(map[string]any{"category": "纪录片", "raw": sample + "\nS01E01 · 完结"}); ok || why != "documentary_movie" {
		t.Fatalf("判定闸未拦住: %v %v", ok, why)
	}
	if ok, why := pipe.allowedCategory(map[string]any{"category": "纪录片", "raw": "[纪录片]：某纪录剧集 (2026)\nS01E01-E06 · 完结\n📂 分类：纪录片"}); !ok || why != "ok" {
		t.Fatalf("纪录片剧集被误拦: %v %v", ok, why)
	}
	// 真正的纪录片剧集仍然通过
	tvMsg := "[纪录片]：某纪录剧集 (2026)\nS01E01-E06 · 完结\n4K WEB-DL\n📂 分类：纪录片\n🍿 TMDB ID：123456"
	p2 := parseMessage(tvMsg)
	if p2 == nil || p2.IsMovie || asStr(p2.State) != "完结" {
		t.Fatalf("纪录片剧集解析错误: %+v", p2)
	}
}

func TestScanFailureKeepsLibrary(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "Emby")
	dir := filepath.Join(root, "纪录片", "片 (2026) {tmdb-9}")
	os.MkdirAll(dir, 0o755)
	cfg := testConfig()
	cfg.Library.Root = root
	st, _ := OpenStore(filepath.Join(tmp, "state.db"))
	defer st.Close()
	pipe := NewPipeline(&cfg, st, NewTMDB(TMDBConfig{APIKey: "x"}), NullAdapter{},
		NewCleaner(cfg.Cleanup, func(s string) bool { return parseDirName(filepath.Base(s)) != nil }))
	if n := pipe.RescanLibrary(); n != 1 {
		t.Fatalf("首次扫描应 1 条，得到 %d", n)
	}
	os.RemoveAll(root) // 模拟 CD2 重新挂载导致根目录不可见
	if n := pipe.RescanLibrary(); n != -1 {
		t.Fatalf("根目录缺失应返回 -1，得到 %d", n)
	}
	rs := st.query("SELECT COUNT(*) AS n FROM library_cache")
	if len(rs) == 0 || asInt(rs[0]["n"]) != 1 {
		t.Fatalf("扫描失败不应清空旧索引: %v", rs)
	}
}
