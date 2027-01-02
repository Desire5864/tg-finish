package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type MsgRec struct {
	ChannelID int64
	MsgID     int64
	MsgDate   string
	Text      string
	Buttons   [][]Button
	Bot       string
}

type Pipeline struct {
	Cfg         *Config // 与 WebServer 共享同一份配置，分类保存后才能立即生效
	Store       *Store
	TMDB        *TMDB
	Adapter     Adapter
	Cleaner     *Cleaner
	Emby        *EmbyClient
	Notifier    func(string)
	LinkResolve func(botRef string, tmdbID int64, title string) (string, string)
	lock        sync.Mutex
	cleanupMu   sync.Mutex
	catMu       sync.RWMutex
	resumeMu    sync.Mutex
	resuming    bool
}

const kvTransferPause = "transfer_pause"

// resumeReplayDelay 恢复处理时两条暂停条目之间的间隔，避免恢复瞬间集中请求触发再次限流。
var resumeReplayDelay = 2 * time.Second

// TransferPauseState 全局转存暂停状态，持久化在 kv(transfer_pause)。
type TransferPauseState struct {
	Active     bool   `json:"active"`
	Reason     string `json:"reason,omitempty"`
	Since      string `json:"since,omitempty"`
	ResumedAt  string `json:"resumed_at,omitempty"`
	ResumeNote string `json:"resume_note,omitempty"`
}

// TransferPause 读取当前转存暂停状态（每次从 SQLite kv 读，多实例/重启保持一致）。
func (p *Pipeline) TransferPause() TransferPauseState {
	raw := asStr(p.Store.GetKV(kvTransferPause, ""))
	if raw == "" {
		return TransferPauseState{}
	}
	var st TransferPauseState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return TransferPauseState{}
	}
	return st
}

// transferPaused 返回 (是否暂停中, 暂停原因)。
func (p *Pipeline) transferPaused() (bool, string) {
	st := p.TransferPause()
	if !st.Active {
		return false, ""
	}
	r := strings.TrimSpace(st.Reason)
	if r == "" {
		r = "115 账号分享受限"
	}
	return true, r
}

// PauseInfo 返回暂停状态与统计（GET /api/pause、SetTransferPause 的响应体）。
func (p *Pipeline) PauseInfo() map[string]any {
	st := p.TransferPause()
	return map[string]any{
		"active":       st.Active,
		"reason":       st.Reason,
		"since":        st.Since,
		"resumed_at":   st.ResumedAt,
		"resume_note":  st.ResumeNote,
		"paused_items": p.Store.PausedCount(),
	}
}

// SetTransferPause 开启/解除转存暂停（持久化到 SQLite，重启不丢）。
//   - 开启：把当前 state='finished' 的未归档条目批量标记 pause_state='paused' 并记录原因，
//     逐条写 transfer_pause 日志；之后任何转存/分享入口都会被拦截。
//   - 解除：清空条目暂停标记，记录 transfer_resume 日志，并把暂停条目按顺序串行重放到正常判定流程。
func (p *Pipeline) SetTransferPause(active bool, reason, note string) map[string]any {
	p.lock.Lock()
	defer p.lock.Unlock()
	now := time.Now().Format(time.RFC3339)
	st := p.TransferPause()
	extra := map[string]any{}
	if active {
		reason = strings.TrimSpace(reason)
		if reason == "" {
			reason = "115 账号分享受限"
		}
		reason = truncate(reason, 200)
		newly := p.Store.PauseAllFinished(reason)
		st.Active = true
		st.Reason = reason
		st.Since = now
		st.ResumedAt = ""
		st.ResumeNote = ""
		raw, _ := json.Marshal(st)
		p.Store.SetKV(kvTransferPause, string(raw))
		for _, tid := range newly {
			p.logAction("transfer_pause", tid, "", fmt.Sprintf("暂停转存与再分享 | 原因：%s", reason), "paused")
		}
		p.logAction("transfer_pause", nil, "", fmt.Sprintf("转存暂停已开启（本批暂停 %d 条，累计 %d 条） | 原因：%s", len(newly), p.Store.PausedCount(), reason), "paused")
		extra["newly_paused"] = len(newly)
	} else {
		note = strings.TrimSpace(note)
		ids := p.Store.PausedItems()
		p.Store.ClearAllPaused()
		st.Active = false
		st.Reason = ""
		st.Since = ""
		st.ResumedAt = now
		st.ResumeNote = note
		raw, _ := json.Marshal(st)
		p.Store.SetKV(kvTransferPause, string(raw))
		p.logAction("transfer_resume", nil, "", fmt.Sprintf("转存暂停已解除（待恢复处理 %d 条） | 备注：%s", len(ids), note), "resumed")
		tids := make([]int64, 0, len(ids))
		for _, r := range ids {
			tids = append(tids, asInt(r["tmdb_id"]))
		}
		p.startResumeReplay(tids)
		extra["replayed"] = len(tids)
	}
	out := p.PauseInfo()
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// startResumeReplay 在解除暂停后按顺序逐条重放暂停条目；期间若再次暂停会立即中止剩余条目。
func (p *Pipeline) startResumeReplay(ids []int64) {
	if len(ids) == 0 {
		return
	}
	p.resumeMu.Lock()
	if p.resuming {
		p.resumeMu.Unlock()
		p.logAction("transfer_resume", nil, "", fmt.Sprintf("已有恢复处理在执行，本批 %d 条交给常规巡检重试", len(ids)), "queued")
		return
	}
	p.resuming = true
	p.resumeMu.Unlock()
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("WARN pipeline | 恢复处理异常: %v", rec)
			}
			p.resumeMu.Lock()
			p.resuming = false
			p.resumeMu.Unlock()
		}()
		for i, tid := range ids {
			if active, _ := p.transferPaused(); active {
				log.Printf("INFO pipeline | 恢复处理中止：期间已重新暂停，剩余 %d 条保持 finished 待下次恢复", len(ids)-i)
				return
			}
			p.Judge(tid, "resume", nil)
			if i < len(ids)-1 && resumeReplayDelay > 0 {
				time.Sleep(resumeReplayDelay)
			}
		}
	}()
}

// pauseTransfer 暂停期间的替代路径：不调用任何转存/分享适配器，把条目标记为暂停并记录原因。
// 只在首次进入暂停时写 transfer_pause 日志，重复判定/重试不刷屏；已归档/已清理条目不回退状态。
func (p *Pipeline) pauseTransfer(tmdbID int64, item map[string]any, reason, trigger string) map[string]any {
	if item == nil {
		item = p.Store.GetItem(tmdbID)
	}
	if item != nil {
		if st := asStr(item["state"]); st == "archived" || st == "cleaned" {
			return map[string]any{"kind": "transfer", "ok": false, "reason": "already_archived", "duplicate": true}
		}
	}
	if reason == "" {
		reason = "115 账号分享受限"
	}
	already := item != nil && asStr(item["pause_state"]) == "paused"
	fields := map[string]any{"pause_state": "paused", "pause_reason": truncate(reason, 200)}
	if !already {
		fields["paused_at"] = "now"
		if item == nil || asStr(item["state"]) == "" || asStr(item["state"]) == "watching" {
			fields["state"] = "finished"
		}
	}
	p.anyTouch(tmdbID, fields)
	if !already {
		p.logAction("transfer_pause", tmdbID, "", fmt.Sprintf("暂停转存与再分享 | 触发=%s | 原因：%s", trigger, reason), "paused")
	}
	return map[string]any{"kind": "transfer_pause", "ok": false, "paused": true, "reason": "paused:" + reason}
}

func NewPipeline(cfg *Config, store *Store, tmdb *TMDB, adapter Adapter, cleaner *Cleaner) *Pipeline {
	return &Pipeline{
		Cfg: cfg, Store: store, TMDB: tmdb, Adapter: adapter, Cleaner: cleaner,
		Emby: NewEmbyClient(cfg.Library),
	}
}

func (p *Pipeline) Categories() (inc, exc []string) {
	p.catMu.RLock()
	defer p.catMu.RUnlock()
	inc = append([]string(nil), p.Cfg.Finish.IncludeCategories...)
	exc = append([]string(nil), p.Cfg.Finish.ExcludeCategories...)
	return inc, exc
}

func (p *Pipeline) SetCategories(inc, exc []string) {
	p.catMu.Lock()
	defer p.catMu.Unlock()
	p.Cfg.Finish.IncludeCategories = append([]string{}, inc...)
	p.Cfg.Finish.ExcludeCategories = append([]string{}, exc...)
}

func jsonStr(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func (p *Pipeline) logAction(kind string, tmdbID any, target, detail, result string) {
	p.Store.LogAction(kind, tmdbID, target, detail, result)
}

func (p *Pipeline) anyTouch(tmdbID int64, fields map[string]any) {
	p.Store.TouchItem(tmdbID, fields)
}

// handleMessage rec: channel_id, msg_id, msg_date, text, buttons
func (p *Pipeline) HandleMessage(rec MsgRec, skipJudge bool) *Parsed {
	parsed := parseMessage(rec.Text)
	if parsed == nil {
		return nil
	}
	kind, val := extractLink(rec.Buttons)
	var link, pw, botRef string
	if kind == "url" {
		link, pw = splitPassword(normalizeLink(val))
	} else if kind == "bot" {
		botRef = val
	}
	// 正文自带 telegra.ph 链接（ed2k 资源页）：直接记成链接，后面按 ed2k 跳过转存
	if link == "" {
		if tl := telegraphLink(rec.Text); tl != "" {
			link = tl
		}
	}
	var botRefAny any
	if botRef != "" {
		botRefAny = botRef
	}
	linkAny := any(nil)
	pwAny := any(nil)
	if link != "" {
		linkAny = link
	}
	if pw != "" {
		pwAny = pw
	}
	p.Store.UpsertMessage(ParsedMsg{
		ChannelID: rec.ChannelID, MsgID: rec.MsgID, MsgDate: rec.MsgDate,
		Category: parsed.Category, Title: parsed.Title, Year: parsed.Year, TmdbID: parsed.TmdbID,
		Season: parsed.Season, Episode: parsed.Episode, EpisodeEnd: parsed.EpisodeEnd,
		Files: parsed.Files, Genres: parsed.Genres, State: parsed.State, Spec: parsed.Spec,
		SizeText: parsed.SizeText, Score: parsed.Score, Link: linkAny, Password: pwAny,
		BotRef: botRefAny, ChannelBot: rec.Bot, Raw: parsed.Raw,
	})
	if asInt(parsed.TmdbID) == 0 {
		return parsed
	}
	tmdbID := asInt(parsed.TmdbID)
	cat := asStr(parsed.Category)
	// 纪录片只收剧集：频道里 [电影]（或 TMDB 指向 /movie/）即使分类标了「纪录片」也不要
	if cat == "纪录片" && parsed.IsMovie {
		p.logAction("category_skip", tmdbID, "", "分类=纪录片 但消息是电影（纪录片只要剧集）", "skipped")
		return parsed
	}
	inc, exc := p.Categories()
	var bad []string
	for _, g := range parsed.Genres {
		for _, gx := range p.Cfg.Finish.ExcludeGenres {
			if g == gx {
				bad = append(bad, g)
			}
		}
	}
	if len(bad) > 0 {
		p.logAction("genre_skip", tmdbID, "", fmt.Sprintf("分类=%s 类型=%v（命中黑名单 %v）", cat, parsed.Genres, bad), "skipped")
		return parsed
	}
	if (len(inc) > 0 && !containsStr(inc, cat)) || containsStr(exc, cat) {
		p.logAction("category_skip", tmdbID, "", fmt.Sprintf("分类=%s（白名单=%v 黑名单=%v）", cat, inc, exc), "skipped")
		return parsed
	}
	lib := p.Store.FindLibrary(tmdbID)
	localPath := ""
	if len(lib) > 0 {
		localPath = asStr(lib[0]["path"])
	}
	p.anyTouch(tmdbID, map[string]any{
		"title": parsed.Title, "year": parsed.Year, "category": parsed.Category, "local_path": localPath,
	})
	if !skipJudge && parsed.State != nil && strings.Contains(asStr(parsed.State), "完结") {
		p.Judge(tmdbID, "message", nil)
	}
	return parsed
}

func containsStr(arr []string, s string) bool {
	for _, x := range arr {
		if x == s {
			return true
		}
	}
	return false
}

func msgGenres(msg map[string]any) []string {
	if msg == nil {
		return nil
	}
	switch g := msg["genres"].(type) {
	case []string:
		return g
	case []any:
		out := []string{}
		for _, x := range g {
			out = append(out, asStr(x))
		}
		return out
	case string:
		var out []string
		_ = json.Unmarshal([]byte(g), &out)
		return out
	}
	return nil
}

// allowedCategory 分类/类型闸。
func (p *Pipeline) allowedCategory(msg map[string]any) (bool, string) {
	if msg == nil {
		return false, "no_message"
	}
	cat := asStr(msg["category"])
	inc, exc := p.Categories()
	var bad []string
	for _, g := range msgGenres(msg) {
		if containsStr(p.Cfg.Finish.ExcludeGenres, g) {
			bad = append(bad, g)
		}
	}
	if len(bad) > 0 {
		return false, "genre:" + strings.Join(bad, ",")
	}
	if len(inc) > 0 && !containsStr(inc, cat) {
		return false, "category:" + cat
	}
	if containsStr(exc, cat) {
		return false, "category_blocked:" + cat
	}
	if cat == "纪录片" && rawLooksMovie(asStr(msg["raw"])) {
		return false, "documentary_movie"
	}
	return true, "ok"
}

func rowToMsg(row map[string]any) map[string]any {
	return map[string]any{
		"state": row["state"], "episode_end": row["episode_end"], "category": row["category"],
		"genres": row["genres"], "link": row["link"], "password": row["password"],
		"bot_ref": row["bot_ref"], "channel_bot": row["channel_bot"], "raw": row["raw"],
	}
}

// rawLooksMovie 从消息原文判断是不是电影（gimy 格式首行 [电影]，或 TMDB 链接带 /movie/）。
func rawLooksMovie(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		if strings.HasPrefix(l, "[电影]") {
			return true
		}
		break
	}
	return reMovieURL.MatchString(raw)
}

func (p *Pipeline) Judge(tmdbID int64, trigger string, msg map[string]any) map[string]any {
	p.lock.Lock()
	defer p.lock.Unlock()
	if msg == nil {
		row := p.Store.LatestFinishedMessage(tmdbID)
		if row != nil {
			msg = rowToMsg(row)
		}
	}
	ok, why := p.allowedCategory(msg)
	if !ok {
		p.logAction("judge_skip", tmdbID, "", fmt.Sprintf("分类=%s | %s", asStr(msg["category"]), why), "skipped")
		return map[string]any{"tmdb_id": tmdbID, "finished": false, "reason": "filtered:" + why, "actions": []any{}}
	}
	return p.judgeLocked(tmdbID, trigger, msg)
}

func (p *Pipeline) judgeLocked(tmdbID int64, trigger string, msg map[string]any) map[string]any {
	item := p.Store.GetItem(tmdbID)
	if item == nil {
		item = map[string]any{}
	}
	lib := p.Store.FindLibrary(tmdbID)
	localPath := ""
	localHot := int64(0)
	var localEps *int64
	if len(lib) > 0 {
		top := []map[string]any{}
		for _, r := range lib {
			if asInt(r["is_hot"]) != 0 {
				top = append(top, r)
			}
		}
		if len(top) == 0 {
			top = lib
		}
		localPath = asStr(top[0]["path"])
		localHot = asInt(top[0]["is_hot"])
		cnt := countEpisodes(localPath)["episodes"]
		v := int64(cnt)
		localEps = &v
	}
	if es := p.Emby.episodeStat(tmdbID, asStr(item["title"])); es != nil && es.Valid > 0 {
		v := int64(es.Valid)
		localEps = &v
	}
	info, err := p.TMDB.TV(tmdbID)
	if err != nil {
		log.Printf("WARN pipeline | TMDB 查询失败 tmdb=%d: %v", tmdbID, err)
		info = nil
	}
	stateStr := asStr(msg["state"])
	msgEnded := msg != nil && stateStr != "" && strings.Contains(stateStr, "完结")
	var msgEps *int64
	if msg != nil && msg["episode_end"] != nil {
		v := asInt(msg["episode_end"])
		if v != 0 {
			msgEps = &v
		}
	}
	finished, reason, evidence := judgeFinished(info, localEps, p.Cfg.Finish, msgEnded, msgEps)
	evidence["trigger"] = trigger
	var lp any
	if localPath != "" {
		lp = localPath
	}
	evidence["local_path"] = lp
	evidence["local_hot"] = localHot != 0
	if localEps != nil {
		evidence["local_episodes"] = *localEps
	} else {
		evidence["local_episodes"] = nil
	}
	title := asStr(item["title"])
	if info != nil && info.Title != "" {
		title = info.Title
	}
	result := map[string]any{
		"tmdb_id": tmdbID, "title": title, "category": item["category"],
		"finished": finished, "reason": reason, "evidence": evidence, "actions": []any{},
	}
	detail := reason + " | " + jsonStr(evidence)
	if !finished {
		p.logAction("judge", tmdbID, "", detail, "not_finished")
		return result
	}
	// 已转存/已清理的条目重复判完结时不倒退 state（避免丢失自动清理资格）
	curState := asStr(item["state"])
	finFields := map[string]any{"finished_at": "now", "note": reason, "local_path": localPath}
	if curState != "archived" && curState != "cleaned" {
		finFields["state"] = "finished"
	}
	p.anyTouch(tmdbID, finFields)
	p.logAction("judge", tmdbID, "", detail, "finished")

	if curState == "archived" || curState == "cleaned" {
		// 已归档/已清理：不再重复执行转存与分享
		result["actions"] = append(result["actions"].([]any), map[string]any{"kind": "transfer", "ok": false, "reason": "already_archived", "duplicate": true})
	} else if paused, pReason := p.transferPaused(); paused {
		// 暂停转存期间：判定/监测照常，仅跳过转存与再分享并记录暂停状态
		tr := p.pauseTransfer(tmdbID, item, pReason, trigger)
		result["actions"] = append(result["actions"].([]any), tr)
		result["paused"] = true
		result["pause_reason"] = pReason
	} else if p.Cfg.Finish.AlwaysReshare || localPath == "" {
		tr := p.planTransfer(tmdbID, item, msg)
		result["actions"] = append(result["actions"].([]any), tr)
		if ok, _ := tr["ok"].(bool); ok && tr["dry_run"] != true && curState != "cleaned" {
			p.anyTouch(tmdbID, map[string]any{"state": "archived", "archived_at": "now", "pause_state": "", "pause_reason": "", "paused_at": ""})
		}
	}
	if p.Notifier != nil && p.Cfg.Notify.OnFinish {
		p.Notifier(p.finishText(result))
	}
	return result
}

func (p *Pipeline) targetFor(item map[string]any) string {
	return targetPath(p.Cfg.Library.Root, asStr(item["category"]), p.Cfg.Library.CategoryMap,
		asStr(item["title"]), asInt(item["year"]), asInt(item["tmdb_id"]))
}

func (p *Pipeline) planTransfer(tmdbID int64, item map[string]any, msg map[string]any) map[string]any {
	if fresh := p.Store.GetItem(tmdbID); fresh != nil {
		item = fresh
	}
	if item == nil {
		item = map[string]any{}
	}
	// 幂等防重复：已归档/已清理，或已有成功转存/分享记录 → 绝不重复执行转存/分享
	curState := asStr(item["state"])
	if curState == "archived" || curState == "cleaned" || p.Store.HasSuccessfulTransfer(tmdbID) {
		if curState != "archived" && curState != "cleaned" {
			p.anyTouch(tmdbID, map[string]any{"state": "archived", "archived_at": "now", "pause_state": "", "pause_reason": "", "paused_at": ""})
		}
		p.logAction("transfer_plan", tmdbID, "", "已转存或已有成功分享记录，跳过重复转存/分享", "already_archived")
		return map[string]any{"kind": "transfer", "ok": false, "reason": "already_archived", "duplicate": true}
	}
	// 暂停转存期间：在取链/解析目录/任何转存分享调用之前直接拦截
	if paused, pReason := p.transferPaused(); paused {
		return p.pauseTransfer(tmdbID, item, pReason, "planTransfer")
	}
	if msg == nil {
		row := p.Store.LatestFinishedMessage(tmdbID)
		if row != nil {
			msg = rowToMsg(row)
		}
	}
	var link, pw string
	if msg != nil {
		link = asStr(msg["link"])
		pw = asStr(msg["password"])
	}
	botRef := ""
	if msg != nil {
		botRef = asStr(msg["bot_ref"])
	}
	if link == "" && msg != nil && botRef != "" && p.LinkResolve != nil {
		forced := asStr(msg["channel_bot"])
		if forced != "" {
			parts := strings.SplitN(botRef, "|", 2)
			start := ""
			if len(parts) > 1 {
				start = parts[1]
			}
			botRef = forced + "|" + start
		}
		l, pp := p.LinkResolve(botRef, tmdbID, asStr(item["title"]))
		link, pw = l, pp
	}
	if msg == nil || link == "" {
		p.logAction("transfer_plan", tmdbID, "", "无 115 链接", "missing_link")
		return map[string]any{"kind": "transfer", "ok": false, "reason": "missing_link"}
	}
	// ed2k 类资源（telegra.ph 页面 / ed2k://）不是 115 分享，直接跳过转存并标 skipped。
	if !is115Share(link) {
		reason := "not_115_share"
		if isEd2kLink(link) {
			reason = "ed2k_skip"
		}
		p.logAction("transfer_plan", tmdbID, "", fmt.Sprintf("%s | %s", link, reason), reason)
		st := asStr(item["state"])
		if fresh := p.Store.GetItem(tmdbID); fresh != nil {
			st = asStr(fresh["state"])
		}
		// 已转存(archived)或已清理(cleaned)的条目不能被后来的 ed2k/非 115 消息覆盖主状态
		if st != "archived" && st != "cleaned" {
			p.anyTouch(tmdbID, map[string]any{"state": "skipped", "note": reason})
		}
		return map[string]any{"kind": "transfer", "ok": false, "reason": reason, "link": link}
	}
	target := p.targetFor(item)
	rel := ""
	if target != "" {
		if r, err := filepath.Rel(p.Cfg.Library.Root, target); err == nil {
			rel = strings.ReplaceAll(r, "\\", "/")
		}
	}
	strategy := strings.ToLower(p.Cfg.Transfer.Strategy)
	if strategy == "" {
		strategy = "reshare"
	}
	shareIndex := -1
	shareNote := ""
	if strategy == "reshare" {
		idx, note := p.Adapter.ResolveShareIndex(asStr(item["category"]))
		shareIndex, shareNote = idx, note
	}
	if p.Cfg.Transfer.DryRun || !p.Cfg.Transfer.Enabled {
		tgt := rel
		if tgt == "" {
			tgt = target
		}
		p.logAction("transfer_plan", tmdbID, tgt, fmt.Sprintf("%s | strategy=%s | %s", link, strategy, shareNote), "dry_run")
		return map[string]any{
			"kind": "transfer", "ok": true, "dry_run": true, "strategy": strategy,
			"link": link, "password": pw, "target": target, "target_rel": rel,
			"share_index": shareIndex, "share_note": shareNote,
		}
	}
	if strategy == "reshare" {
		if shareIndex < 0 {
			p.logAction("transfer", tmdbID, "", shareNote, "no_share_folder")
			return map[string]any{"kind": "transfer", "ok": false, "reason": "no_share_folder", "detail": shareNote}
		}
		if paused, pReason := p.transferPaused(); paused {
			return p.pauseTransfer(tmdbID, item, pReason, "before_reshare")
		}
		r := p.Adapter.SubmitShareStrm(link, true, shareIndex)
		p.logAction("reshare", tmdbID, shareNote, fmt.Sprintf("%s -> %s", link, r.Code), boolStr(r.OK))
		if r.OK {
			u := link
			p.Store.SetShare(tmdbID, &u, nil, nil, nil, nil)
		}
		return map[string]any{
			"kind": "reshare", "ok": r.OK, "code": r.Code, "detail": r.Detail,
			"target": target, "target_rel": rel, "share_index": shareIndex, "share_note": shareNote,
		}
	}
	if rel == "" {
		p.logAction("transfer", tmdbID, "", "无法推导目标目录（分类未映射）", "no_target")
		return map[string]any{"kind": "transfer", "ok": false, "reason": "no_target"}
	}
	if paused, pReason := p.transferPaused(); paused {
		return p.pauseTransfer(tmdbID, item, pReason, "before_transfer")
	}
	r := p.Adapter.TransferShare(link, pw, rel)
	p.logAction("transfer", tmdbID, rel, fmt.Sprintf("%s -> %s", link, r.Code), boolStr(r.OK))
	return map[string]any{
		"kind": "transfer", "ok": r.OK, "code": r.Code, "detail": r.Detail,
		"target": target, "target_rel": rel,
	}
}

func boolStr(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func (p *Pipeline) finishText(r map[string]any) string {
	ev, _ := r["evidence"].(map[string]any)
	lp := asStr(ev["local_path"])
	if lp == "" {
		lp = "无"
	}
	var kinds []string
	if arr, ok := r["actions"].([]any); ok {
		for _, a := range arr {
			if m, ok := a.(map[string]any); ok {
				kinds = append(kinds, asStr(m["kind"]))
			}
		}
	}
	act := strings.Join(kinds, "；")
	if act == "" {
		act = "无"
	}
	return fmt.Sprintf("完结：%s（tmdb-%v）\n分类：%s\n判定：%s | TMDB=%v 集数=%v 本地=%v\n本地路径：%s\n动作：%s",
		r["title"], r["tmdb_id"], asStr(r["category"]), r["reason"], ev["status"],
		ev["tmdb_episodes"], ev["local_episodes"], lp, act)
}

func (p *Pipeline) CategoryMapInfo() map[string]map[string]string {
	out := map[string]map[string]string{}
	seen := map[string]bool{}
	for cat := range p.Cfg.Transfer.ShareFolderMap {
		seen[cat] = true
	}
	for cat := range p.Cfg.Library.CategoryMap {
		seen[cat] = true
	}
	for cat := range seen {
		info := map[string]string{
			"share_dir":  p.Cfg.Transfer.ShareFolderMap[cat],
			"share_path": "",
			"local_dir":  p.Cfg.Library.CategoryMap[cat],
		}
		if info["share_dir"] != "" {
			if idx, _ := p.Adapter.ResolveShareIndex(cat); idx >= 0 {
				folders := p.Adapter.ShareFolders()
				if idx < len(folders) {
					info["share_path"] = asStr(folders[idx]["path"])
				}
			}
		}
		out[cat] = info
	}
	return out
}

// RescanLibrary 扫描本地库并替换索引；扫描失败（根目录不可见/不可读）时保留旧索引并返回 -1。
func (p *Pipeline) RescanLibrary() int {
	before := 0
	if rs := p.Store.query("SELECT COUNT(*) AS n FROM library_cache"); len(rs) > 0 {
		before = int(asInt(rs[0]["n"]))
	}
	rows, err := scanLibrary(p.Cfg.Library.Root, p.Cfg.Library.HotDir)
	if err != nil {
		log.Printf("WARN pipeline | 本地库扫描失败，保留旧索引（%d 条）: %v", before, err)
		return -1
	}
	p.Store.ReplaceLibrary(rows)
	if len(rows) != before {
		p.logAction("library_scan", nil, "", fmt.Sprintf("%d -> %d 个条目", before, len(rows)), "ok")
	}
	log.Printf("INFO pipeline | 本地库扫描完成：%d 条（上次 %d）", len(rows), before)
	return len(rows)
}

func (p *Pipeline) CheckHotItems(limit int) []map[string]any {
	items := p.Store.ListItems(limit)
	out := []map[string]any{}
	seen := map[int64]bool{}
	for _, it := range items {
		if asStr(it["state"]) == "watching" {
			tid := asInt(it["tmdb_id"])
			seen[tid] = true
			out = append(out, p.Judge(tid, "scheduled", nil))
		}
	}
	// 判完结后转存/再分享失败会停在 finished：冷却 15 分钟以上的条目在完结巡检时重试
	for _, it := range p.Store.FinishedForRetry(autoRetryCooldownMinutes) {
		tid := asInt(it["tmdb_id"])
		if seen[tid] || asStr(it["pause_state"]) == "paused" {
			continue
		}
		if p.Cfg.Finish.AlwaysReshare || asStr(it["local_path"]) == "" {
			out = append(out, p.Judge(tid, "transfer_retry", nil))
		}
	}
	return out
}

func (p *Pipeline) CleanupExecute(tmdbIDs []int64) map[string]any {
	// 串行化手动与自动清理，避免并发删同一目录或互相覆盖 note
	p.cleanupMu.Lock()
	defer p.cleanupMu.Unlock()
	plan := p.cleanupPlan(tmdbIDs)
	accepted, _ := plan["accepted"].([]map[string]any)
	rejected, _ := plan["rejected"].([]map[string]any)
	results := p.Cleaner.Execute(accepted)
	accN := map[int64]int{}
	delN := map[int64]int{}
	rejN := map[int64]int{}
	for _, a := range accepted {
		if tid := asInt(a["tmdb_id"]); tid != 0 {
			accN[tid]++
		}
	}
	for _, x := range rejected {
		if tid := asInt(x["tmdb_id"]); tid != 0 {
			rejN[tid]++
		}
	}
	for _, r := range results {
		tid := asInt(r["tmdb_id"])
		var tidAny any
		if tid != 0 {
			tidAny = tid
		}
		p.logAction("cleanup", tidAny, asStr(r["path"]), fmt.Sprintf("%s | %s", asStr(r["size"]), asStr(r["result"])), "ok")
		if asStr(r["result"]) == "deleted" && tid != 0 {
			delN[tid]++
		}
	}
	// 只有该条目本次计划内目录全部删除成功才标 cleaned（部分成功保持 archived 以便续删剩余目录）
	for tid := range accN {
		if accN[tid] > 0 && delN[tid] == accN[tid] && rejN[tid] == 0 {
			p.anyTouch(tid, map[string]any{"state": "cleaned", "cleaned_at": "now", "note": nil})
		}
	}
	return map[string]any{"plan": plan, "results": results}
}

func (p *Pipeline) AutoCleanup() []map[string]any {
	if !p.Cfg.Cleanup.Auto {
		return nil
	}
	minutes := p.Cfg.Cleanup.AutoDelayMinutes
	rows := p.Store.ArchivedBefore(minutes)
	if len(rows) == 0 {
		return nil
	}
	out := []map[string]any{}
	for _, r := range rows {
		tid := asInt(r["tmdb_id"])
		res := p.CleanupExecute([]int64{tid})
		results, _ := res["results"].([]map[string]any)
		out = append(out, map[string]any{"tmdb_id": tid, "title": r["title"], "results": results})
		if len(results) == 0 {
			plan, _ := res["plan"].(map[string]any)
			rej, _ := plan["rejected"].([]map[string]any)
			reasons := []string{}
			for _, x := range rej {
				reasons = append(reasons, asStr(x["reason"]))
			}
			if containsStr(reasons, "pending_archive") || containsStr(reasons, "recent_change") {
				log.Printf("INFO pipeline | 自动清理等待 tmdb=%d：%v", tid, reasons)
				continue
			}
			note := "no_source"
			if containsStr(reasons, "incomplete") {
				note = "incomplete"
			}
			p.anyTouch(tid, map[string]any{"note": note})
			log.Printf("INFO pipeline | 自动清理跳过 tmdb=%d：%s", tid, note)
			continue
		}
		if item := p.Store.GetItem(tid); item != nil && asStr(item["state"]) == "cleaned" {
			log.Printf("INFO pipeline | 自动清理完成 tmdb=%d %v", tid, r["title"])
			continue
		}
		vals := []string{}
		for _, x := range results {
			vals = append(vals, asStr(x["result"]))
		}
		p.anyTouch(tid, map[string]any{"note": "auto_failed:" + truncate(strings.Join(vals, ","), 80)})
		log.Printf("INFO pipeline | 自动清理未全部完成 tmdb=%d %v: %s", tid, r["title"], strings.Join(vals, ","))
	}
	return out
}

func (p *Pipeline) CheckShares(limit int) []map[string]any {
	hours := p.Cfg.Transfer.ShareCheckHours
	if hours <= 0 {
		hours = 6
	}
	rows := p.Store.SharesDue(hours, limit)
	out := []map[string]any{}
	gone := 0
	for _, r := range rows {
		tid := asInt(r["tmdb_id"])
		state, detail, meta := checkShare(asStr(r["share_url"]))
		switch state {
		case "ok":
			p.Store.SetShare(tid, nil, &state, &detail, &meta.Expire, &meta.Vio)
		case "gone":
			p.Store.SetShare(tid, nil, &state, &detail, nil, nil)
		default:
			// unknown（网络/限流等）：保留原状态与检查时间以便下轮尽快复查，只记错误说明
			p.Store.SetShare(tid, nil, nil, &detail, nil, nil)
		}
		out = append(out, map[string]any{
			"tmdb_id": tid, "state": state, "detail": detail, "expire": meta.Expire, "vio": meta.Vio,
		})
		if state == "gone" {
			gone++
			log.Printf("WARN pipeline | 分享失效 tmdb=%d %v：%s", tid, r["title"], detail)
		} else if meta.Vio != 0 {
			log.Printf("WARN pipeline | 分享含违规文件 tmdb=%d %v（到期 %s）", tid, r["title"], meta.Expire)
		}
		time.Sleep(1200 * time.Millisecond)
	}
	if len(out) > 0 {
		log.Printf("INFO pipeline | 分享巡检完成：%d 条，失效 %d", len(out), gone)
	}
	return out
}

// pendingArchive 推送/整理目录里是否还有这部剧的文件（上游还没归档完）。
func (p *Pipeline) pendingArchive(tmdbID int64) string {
	dirs := p.Cfg.Cleanup.PendingDirs
	if len(dirs) == 0 {
		dirs = []string{
			"/CloudNAS/CloudDrive/115open/归档/自动推送",
			"/CloudNAS/CloudDrive/115open/归档/整理",
		}
	}
	// 加数字边界：tmdb-999 不能匹配到 {tmdb-9999}
	tag := regexp.MustCompile(fmt.Sprintf(`(?i)tmdb-%d([^0-9]|$)`, tmdbID))
	for _, root := range dirs {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !tag.MatchString(name) {
				continue
			}
			pp := filepath.Join(root, name)
			fi, err := os.Stat(pp)
			if err != nil {
				continue
			}
			if fi.IsDir() {
				hasFile := false
				filepath.WalkDir(pp, func(x string, d os.DirEntry, err error) error {
					if err != nil {
						return nil
					}
					if !d.IsDir() {
						hasFile = true
						return filepath.SkipAll
					}
					return nil
				})
				if hasFile {
					return name
				}
			} else {
				return name
			}
		}
	}
	return ""
}

func dirRecent(path string, minutes int) bool {
	cutoff := float64(time.Now().UnixNano())/1e9 - float64(minutes)*60
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	if float64(st.ModTime().UnixNano())/1e9 > cutoff {
		return true
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if fi, err := e.Info(); err == nil {
			if float64(fi.ModTime().UnixNano())/1e9 > cutoff {
				return true
			}
		}
	}
	return false
}

func (p *Pipeline) cleanupPlan(tmdbIDs []int64) map[string]any {
	ccfg := p.Cfg.Cleanup
	skipped := []map[string]any{}
	type pathTid struct {
		path string
		tid  int64
	}
	var entries []pathTid
	states := []string{"archived", "cleaned"}
	if !ccfg.RequireArchived {
		states = append([]string{"finished"}, states...)
	}
	for _, tid := range tmdbIDs {
		item := p.Store.GetItem(tid)
		if item == nil {
			item = map[string]any{}
		}
		st := asStr(item["state"])
		if !containsStr(states, st) {
			sk := item["local_path"]
			if sk == nil || asStr(sk) == "" {
				sk = "(无)"
			}
			skipped = append(skipped, map[string]any{"path": sk, "tmdb_id": tid, "reason": "not_archived", "state": item["state"]})
			continue
		}
		lib := p.Store.FindLibrary(tid)
		if len(lib) == 0 {
			continue
		}
		// pendingArchive 是网盘级保护，对同一 tmdb 的所有目录生效；dirRecent 逐目录独立判断
		if ccfg.WaitArchive {
			if pend := p.pendingArchive(tid); pend != "" {
				for _, r := range lib {
					skipped = append(skipped, map[string]any{"path": r["path"], "tmdb_id": tid, "reason": "pending_archive", "pending": pend})
				}
				continue
			}
		}
		archived := st == "archived" || st == "cleaned"
		if ccfg.RequireComplete && !archived {
			var cnt int64
			if es := p.Emby.episodeStat(tid, asStr(item["title"])); es != nil && es.Valid > 0 {
				cnt = int64(es.Valid)
			} else {
				for _, r := range lib {
					n := int64(countEpisodes(asStr(r["path"]))["episodes"])
					if n > cnt {
						cnt = n
					}
				}
			}
			var total int64
			if info, err := p.TMDB.TV(tid); err == nil && info != nil {
				total = info.NumberOfEpisodes
			}
			if total > 0 && cnt < total {
				for _, r := range lib {
					skipped = append(skipped, map[string]any{"path": r["path"], "tmdb_id": tid, "reason": "incomplete", "local": cnt, "tmdb": total})
				}
				continue
			}
		}
		for _, r := range lib {
			pth := asStr(r["path"])
			if pth == "" {
				continue
			}
			if ccfg.QuietMinutes > 0 && dirRecent(pth, ccfg.QuietMinutes) {
				skipped = append(skipped, map[string]any{"path": pth, "tmdb_id": tid, "reason": "recent_change", "minutes": ccfg.QuietMinutes})
				continue
			}
			entries = append(entries, pathTid{pth, tid})
		}
	}
	raw := make([]string, 0, len(entries))
	tidOf := map[string]int64{}
	for _, e := range entries {
		raw = append(raw, e.path)
		tidOf[e.path] = e.tid
	}
	accepted, rejected := p.Cleaner.Plan(raw)
	for _, item := range accepted {
		item["tmdb_id"] = tidOf[asStr(item["path"])]
	}
	for _, item := range rejected {
		item["tmdb_id"] = tidOf[asStr(item["path"])]
	}
	rejected = append(rejected, skipped...)
	return map[string]any{
		"accepted": accepted, "rejected": rejected,
		"dry_run": p.Cleaner.dryRun, "enabled": p.Cleaner.enabled,
	}
}
