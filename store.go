package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS messages(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id INTEGER NOT NULL,
  msg_id INTEGER NOT NULL,
  msg_date TEXT,
  category TEXT,
  title TEXT,
  year INTEGER,
  tmdb_id INTEGER,
  season INTEGER,
  episode INTEGER,
  episode_end INTEGER,
  files INTEGER,
  genres TEXT,
  state TEXT,
  spec TEXT,
  size_text TEXT,
  score TEXT,
  link TEXT,
  password TEXT,
  bot_ref TEXT,
  channel_bot TEXT,
  raw TEXT,
  created_at TEXT DEFAULT CURRENT_TIMESTAMP,
  UNIQUE(channel_id, msg_id)
);
CREATE TABLE IF NOT EXISTS items(
  tmdb_id INTEGER PRIMARY KEY,
  title TEXT,
  year INTEGER,
  category TEXT,
  state TEXT DEFAULT 'watching',
  local_path TEXT,
  local_hot INTEGER DEFAULT 0,
  finished_at TEXT,
  archived_at TEXT,
  cleaned_at TEXT,
  note TEXT,
  share_url TEXT,
  share_state TEXT,
  share_checked TEXT,
  share_detail TEXT,
  share_expire TEXT,
  share_vio INTEGER DEFAULT 0,
  pause_state TEXT DEFAULT '',
  pause_reason TEXT,
  paused_at TEXT,
  updated_at TEXT DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS actions(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts TEXT DEFAULT CURRENT_TIMESTAMP,
  kind TEXT,
  tmdb_id INTEGER,
  target TEXT,
  detail TEXT,
  result TEXT
);
CREATE TABLE IF NOT EXISTS library_cache(
  path TEXT PRIMARY KEY,
  tmdb_id INTEGER,
  title TEXT,
  year INTEGER,
  category TEXT,
  is_hot INTEGER DEFAULT 0,
  mtime REAL,
  scanned_at TEXT DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS kv(
  key TEXT PRIMARY KEY,
  value TEXT,
  updated_at TEXT DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS tmdb_art(
  tmdb_id INTEGER PRIMARY KEY,
  backdrop TEXT NOT NULL DEFAULT '',
  poster TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_lib_tmdb ON library_cache(tmdb_id);
CREATE INDEX IF NOT EXISTS idx_msg_tmdb ON messages(tmdb_id);
`

type Store struct {
	mu   sync.Mutex
	db   *sql.DB
	path string
}

func OpenStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path}
	if _, err := db.Exec(schemaSQL); err != nil {
		return nil, fmt.Errorf("init schema: %w", err)
	}
	// 轻量迁移：老库补列（失败忽略）
	for _, col := range []string{"bot_ref", "channel_bot", "episode_end", "genres", "files"} {
		db.Exec("ALTER TABLE messages ADD COLUMN " + col + " TEXT")
	}
	for _, col := range []string{"share_url", "share_state", "share_checked", "share_detail", "share_expire", "share_vio"} {
		db.Exec("ALTER TABLE items ADD COLUMN " + col + " TEXT")
	}
	for _, col := range []string{"pause_state", "pause_reason", "paused_at"} {
		db.Exec("ALTER TABLE items ADD COLUMN " + col + " TEXT")
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) exec(sqlStr string, args ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(sqlStr, args...)
	return err
}

func convertVal(v any) any {
	switch t := v.(type) {
	case []byte:
		return string(t)
	case nil:
		return nil
	default:
		return t
	}
}

func (s *Store) query(sqlStr string, args ...any) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(sqlStr, args...)
	if err != nil {
		log.Printf("WARN store | query 失败: %v | %s", err, sqlStr)
		return nil
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			log.Printf("WARN store | scan 失败: %v", err)
			continue
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			m[c] = convertVal(vals[i])
		}
		out = append(out, m)
	}
	return out
}

func asStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case []byte:
		return string(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

func asInt(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	case []byte:
		n, _ := strconv.ParseInt(strings.TrimSpace(string(t)), 10, 64)
		return n
	}
	return 0
}

func asFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int64:
		return float64(t)
	case string:
		f, _ := strconv.ParseFloat(t, 64)
		return f
	}
	return 0
}

// ---------- 分享链接 ----------
func (s *Store) SetShare(tmdbID int64, url, state, detail, expire *string, vio *int) {
	if tmdbID == 0 {
		return
	}
	if len(s.query("SELECT 1 FROM items WHERE tmdb_id=?", tmdbID)) == 0 {
		s.exec("INSERT INTO items(tmdb_id,updated_at) VALUES(?,datetime('now'))", tmdbID)
	}
	var parts []string
	var args []any
	if url != nil {
		parts = append(parts, "share_url=?")
		args = append(args, *url)
	}
	if state != nil {
		parts = append(parts, "share_state=?", "share_checked=datetime('now')")
		args = append(args, *state)
	}
	if detail != nil {
		d := truncate(*detail, 200)
		parts = append(parts, "share_detail=?")
		args = append(args, d)
	}
	if expire != nil {
		e := truncate(*expire, 20)
		parts = append(parts, "share_expire=?")
		args = append(args, e)
	}
	if vio != nil {
		parts = append(parts, "share_vio=?")
		args = append(args, *vio)
	}
	if len(parts) == 0 {
		return
	}
	args = append(args, tmdbID)
	s.exec("UPDATE items SET "+strings.Join(parts, ", ")+" WHERE tmdb_id=?", args...)
}

func (s *Store) SharesDue(hours, limit int) []map[string]any {
	return s.query(`SELECT tmdb_id, title, share_url, share_state, share_checked FROM items
		WHERE share_url IS NOT NULL AND share_url<>''
		  AND (share_checked IS NULL OR share_checked <= datetime('now', ?))
		ORDER BY share_checked IS NOT NULL, share_checked LIMIT ?`,
		fmt.Sprintf("-%d hours", hours), limit)
}

type ParsedMsg struct {
	ChannelID  int64
	MsgID      int64
	MsgDate    string
	Category   any
	Title      any
	Year       any
	TmdbID     any
	Season     any
	Episode    any
	EpisodeEnd any
	Files      any
	Genres     []string
	State      any
	Spec       any
	SizeText   any
	Score      any
	Link       any
	Password   any
	BotRef     any
	ChannelBot string
	Raw        string
}

func (s *Store) UpsertMessage(m ParsedMsg) {
	genres, _ := json.Marshal(m.Genres)
	if m.Genres == nil {
		genres = []byte("[]")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// SQLite 的 INTEGER 列对 nil/字符串的处理与 Python 类似：nil 写入 NULL
	_, err := s.db.Exec(`INSERT INTO messages(channel_id,msg_id,msg_date,category,title,year,tmdb_id,
		season,episode,episode_end,files,genres,state,spec,size_text,score,link,password,bot_ref,channel_bot,raw)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(channel_id,msg_id) DO UPDATE SET
		  msg_date=excluded.msg_date, category=excluded.category, title=excluded.title,
		  year=excluded.year, tmdb_id=excluded.tmdb_id, season=excluded.season,
		  episode=excluded.episode, episode_end=excluded.episode_end, files=excluded.files,
		  genres=excluded.genres, state=excluded.state, link=excluded.link,
		  password=excluded.password, bot_ref=excluded.bot_ref, channel_bot=excluded.channel_bot,
		  spec=excluded.spec, size_text=excluded.size_text, score=excluded.score, raw=excluded.raw`,
		m.ChannelID, m.MsgID, m.MsgDate, m.Category, m.Title, m.Year, m.TmdbID,
		m.Season, m.Episode, m.EpisodeEnd, m.Files, string(genres), m.State,
		m.Spec, m.SizeText, m.Score, m.Link, m.Password, m.BotRef, m.ChannelBot, m.Raw)
	if err != nil {
		log.Printf("WARN store | upsert_message 失败: %v", err)
	}
}

func (s *Store) GetMessage(channelID, msgID int64) map[string]any {
	rows := s.query("SELECT * FROM messages WHERE channel_id=? AND msg_id=?", channelID, msgID)
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

func (s *Store) LatestFinishedMessage(tmdbID int64) map[string]any {
	rows := s.query("SELECT * FROM messages WHERE tmdb_id=? AND state LIKE '%完结%' ORDER BY id DESC LIMIT 1", tmdbID)
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

func (s *Store) MaxMsgID(channelID int64) int64 {
	rows := s.query("SELECT COALESCE(MAX(msg_id),0) AS m FROM messages WHERE channel_id=?", channelID)
	if len(rows) == 0 {
		return 0
	}
	return asInt(rows[0]["m"])
}

// TouchItem 更新条目。字段值为 "now" 时写成 datetime('now')。
func (s *Store) TouchItem(tmdbID int64, fields map[string]any) {
	if tmdbID == 0 {
		return
	}
	if len(s.query("SELECT 1 FROM items WHERE tmdb_id=?", tmdbID)) == 0 {
		s.exec("INSERT INTO items(tmdb_id,updated_at) VALUES(?,datetime('now'))", tmdbID)
	}
	if len(fields) == 0 {
		return
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	// 固定顺序保证日志可复现
	sort.Strings(keys)
	var parts []string
	var args []any
	for _, k := range keys {
		v := fields[k]
		if str, ok := v.(string); ok && str == "now" {
			parts = append(parts, k+"=datetime('now')")
		} else {
			parts = append(parts, k+"=?")
			args = append(args, v)
		}
	}
	args = append(args, tmdbID)
	s.exec("UPDATE items SET "+strings.Join(parts, ", ")+", updated_at=datetime('now') WHERE tmdb_id=?", args...)
}

const autoRetryCooldownMinutes = 15

func (s *Store) ArchivedBefore(minutes int) []map[string]any {
	// auto_failed 冷却 15 分钟后允许重试（瞬时 CD2/网络抖动不应永久放弃）；
	// no_source 仍在库索引重新出现该 tmdb 目录后重试。
	return s.query(`SELECT * FROM items WHERE state='archived' AND archived_at IS NOT NULL
		AND archived_at <= datetime('now', ?)
		AND (note IS NULL OR ((note NOT LIKE 'auto_failed:%' OR updated_at <= datetime('now', ?))
		  AND (note NOT LIKE '%no_source%'
		       OR EXISTS(SELECT 1 FROM library_cache lc WHERE lc.tmdb_id=items.tmdb_id))))
		ORDER BY archived_at`, fmt.Sprintf("-%d minutes", minutes), fmt.Sprintf("-%d minutes", autoRetryCooldownMinutes))
}

// FinishedForRetry 返回卡在 finished（上次转存/再分享失败）超过指定分钟数的条目。
// 暂停转存的条目（pause_state='paused'）不参与自动重试，避免恢复前误触发转存/分享。
func (s *Store) FinishedForRetry(minutes int) []map[string]any {
	return s.query(`SELECT * FROM items WHERE state='finished' AND IFNULL(pause_state,'')<>'paused' AND updated_at <= datetime('now', ?)
		ORDER BY updated_at LIMIT 50`, fmt.Sprintf("-%d minutes", minutes))
}

// PausedCount 返回当前处于转存暂停状态的条目数。
func (s *Store) PausedCount() int {
	rows := s.query("SELECT COUNT(*) AS n FROM items WHERE pause_state='paused'")
	if len(rows) == 0 {
		return 0
	}
	return int(asInt(rows[0]["n"]))
}

// PausedItems 返回全部暂停中的条目（按暂停时间、tmdb_id 升序，恢复处理时逐条重放）。
func (s *Store) PausedItems() []map[string]any {
	return s.query("SELECT tmdb_id, title, category, paused_at FROM items WHERE pause_state='paused' ORDER BY IFNULL(paused_at,'') ASC, tmdb_id ASC")
}

// PauseAllFinished 把当前 state='finished' 且未暂停的条目全部标记为暂停，
// 返回本次新暂停的 tmdb_id 列表（已归档/已清理/追更中/已暂停的条目不受影响）。
func (s *Store) PauseAllFinished(reason string) []int64 {
	reason = truncate(reason, 200)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT tmdb_id FROM items WHERE state='finished' AND IFNULL(pause_state,'')<>'paused' ORDER BY updated_at DESC, tmdb_id`)
	if err != nil {
		return nil
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if len(ids) == 0 {
		return nil
	}
	_, _ = s.db.Exec(`UPDATE items SET pause_state='paused', pause_reason=?, paused_at=datetime('now')
		WHERE state='finished' AND IFNULL(pause_state,'')<>'paused'`, reason)
	return ids
}

// ClearAllPaused 清空所有条目的暂停标记（恢复处理时调用，动作记录保留在 actions 审计表）。
func (s *Store) ClearAllPaused() {
	s.exec("UPDATE items SET pause_state='', pause_reason='', paused_at='' WHERE pause_state='paused'")
}

// HasSuccessfulTransfer 判断条目是否已有成功的转存/分享记录（防重复分享的幂等依据）。
func (s *Store) HasSuccessfulTransfer(tmdbID int64) bool {
	return len(s.query(`SELECT 1 FROM actions WHERE tmdb_id=? AND kind IN ('reshare','transfer') AND result='True' LIMIT 1`, tmdbID)) > 0
}

func (s *Store) GetItem(tmdbID int64) map[string]any {
	rows := s.query("SELECT * FROM items WHERE tmdb_id=?", tmdbID)
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

// ListItems 条目 + 转存/分享/清盘聚合字段。
func (s *Store) ListItems(limit int) []map[string]any {
	rows := s.query(`SELECT i.*,
		 (SELECT COUNT(*) FROM actions a WHERE a.tmdb_id=i.tmdb_id
		    AND a.kind IN ('reshare','transfer') AND a.result='True')  AS persist_n,
		 (SELECT COUNT(*) FROM actions a WHERE a.tmdb_id=i.tmdb_id
		    AND a.kind='reshare' AND a.result='True')                  AS share_n,
		 (SELECT a.detail FROM actions a WHERE a.tmdb_id=i.tmdb_id
		    AND a.kind='reshare' AND a.result='True' ORDER BY a.id DESC LIMIT 1) AS share_detail,
		 (SELECT COUNT(*) FROM library_cache lc WHERE lc.tmdb_id=i.tmdb_id) AS lib_n,
		 (SELECT lc.path FROM library_cache lc WHERE lc.tmdb_id=i.tmdb_id
		    ORDER BY lc.is_hot DESC LIMIT 1) AS lib_path,
		 (SELECT a.result FROM actions a WHERE a.tmdb_id=i.tmdb_id
		    AND a.kind IN ('reshare','transfer') ORDER BY a.id DESC LIMIT 1) AS rs_result,
		 (SELECT a.detail FROM actions a WHERE a.tmdb_id=i.tmdb_id
		    AND a.kind IN ('reshare','transfer') ORDER BY a.id DESC LIMIT 1) AS rs_detail,
		 (SELECT IFNULL(m.season,'') || '|' || IFNULL(m.episode,'') || '|' || IFNULL(m.episode_end,'')
		         || '|' || IFNULL(m.state,'') || '|' || IFNULL(m.spec,'')
		         || '|' || IFNULL(m.size_text,'') || '|' || IFNULL(m.files,'')
		         || '|' || IFNULL(m.msg_date,'')
		    FROM messages m WHERE m.tmdb_id=i.tmdb_id ORDER BY m.id DESC LIMIT 1) AS msg_meta
		   FROM items i ORDER BY i.updated_at DESC LIMIT ?`, limit)
	out := make([]map[string]any, 0, len(rows))
	pad2 := func(v string) string {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return ""
		}
		return fmt.Sprintf("%02d", n)
	}
	for _, d := range rows {
		d["persisted"] = asInt(d["persist_n"]) > 0
		d["shared"] = asInt(d["share_n"]) > 0
		d["purged"] = asStr(d["cleaned_at"]) != "" || asStr(d["state"]) == "cleaned"
		note := asStr(d["note"])
		d["no_source"] = strings.Contains(note, "no_source")
		d["incomplete"] = strings.Contains(note, "incomplete")
		raw := strings.Split(asStr(d["msg_meta"]), "|")
		for len(raw) < 8 {
			raw = append(raw, "")
		}
		season, ep, epEnd := raw[0], raw[1], raw[2]
		d["m_season"] = ""
		if season != "" && season != "<nil>" {
			d["m_season"] = "S" + pad2(season)
		}
		d["m_epts"] = ""
		if ep != "" && ep != "<nil>" {
			e := "E" + pad2(ep)
			if epEnd != "" && epEnd != "<nil>" {
				e += "-E" + pad2(epEnd)
			}
			d["m_epts"] = e
		}
		d["m_state"] = raw[3]
		d["m_spec"] = raw[4]
		d["m_size"] = raw[5]
		d["m_files"] = raw[6]
		d["m_time"] = raw[7]
		d["has_source"] = asInt(d["lib_n"]) > 0
		st := asStr(d["share_state"])
		hasShare := asStr(d["share_url"]) != ""
		d["has_share"] = hasShare
		d["share_ok"] = st == "ok"
		d["share_gone"] = st == "gone"
		d["share_wait"] = hasShare && st != "ok" && st != "gone"
		// share_detail 列已被上面子查询覆盖，与 Python 行为一致（share_err 取它）
		d["share_err"] = asStr(d["share_detail"])
		d["share_expire"] = asStr(d["share_expire"])
		d["share_vio"] = asInt(d["share_vio"])
		rs := asStr(d["rs_result"])
		d["share_failed"] = !hasShare && rs != "" && rs != "True" && rs != "true" && rs != "ok"
		d["rs_detail"] = asStr(d["rs_detail"])
		d["share_done"] = hasShare
		sp := asStr(d["lib_path"])
		if sp == "" {
			sp = asStr(d["local_path"])
		}
		d["src_path"] = sp
		out = append(out, d)
	}
	return out
}

func (s *Store) ListMessages(limit int) []map[string]any {
	return s.query("SELECT * FROM messages ORDER BY id DESC LIMIT ?", limit)
}

func (s *Store) LogAction(kind string, tmdbID any, target, detail, result string) {
	if err := s.exec("INSERT INTO actions(kind,tmdb_id,target,detail,result) VALUES(?,?,?,?,?)",
		kind, tmdbID, target, detail, result); err != nil {
		log.Printf("WARN store | log_action 失败: %v", err)
	}
}

func (s *Store) ListActions(limit int) []map[string]any {
	return s.query(`SELECT id, datetime(ts,'localtime') AS ts, kind, tmdb_id, target, detail, result
		FROM actions ORDER BY id DESC LIMIT ?`, limit)
}

func (s *Store) ReplaceLibrary(rows []LibraryRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		log.Printf("WARN store | replace_library begin 失败: %v", err)
		return
	}
	if _, err := tx.Exec("DELETE FROM library_cache"); err != nil {
		tx.Rollback()
		log.Printf("WARN store | replace_library 失败: %v", err)
		return
	}
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO library_cache
		(path,tmdb_id,title,year,category,is_hot,mtime) VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		log.Printf("WARN store | replace_library prepare 失败: %v", err)
		return
	}
	for _, r := range rows {
		if _, err := stmt.Exec(r.Path, r.TmdbID, r.Title, r.Year, r.Category, r.IsHot, r.Mtime); err != nil {
			stmt.Close()
			tx.Rollback()
			log.Printf("WARN store | replace_library 写入失败: %v", err)
			return
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		log.Printf("WARN store | replace_library commit 失败: %v", err)
	}
}

func (s *Store) FindLibrary(tmdbID int64) []map[string]any {
	return s.query("SELECT * FROM library_cache WHERE tmdb_id=? ORDER BY is_hot DESC", tmdbID)
}

func (s *Store) GetKV(key string, def any) any {
	rows := s.query("SELECT value FROM kv WHERE key=?", key)
	if len(rows) == 0 {
		return def
	}
	return rows[0]["value"]
}

func (s *Store) SetKV(key, value string) {
	s.exec(`INSERT INTO kv(key,value,updated_at) VALUES(?,?,datetime('now'))
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=datetime('now')`, key, value)
}

func (s *Store) DailyRecords(day string) []map[string]any {
	return s.query(`SELECT a.id, datetime(a.ts,'localtime') AS ts, a.kind, a.result, a.target, a.detail, a.tmdb_id,
		  (SELECT title FROM messages WHERE tmdb_id=a.tmdb_id ORDER BY id DESC LIMIT 1) AS title,
		  (SELECT category FROM messages WHERE tmdb_id=a.tmdb_id ORDER BY id DESC LIMIT 1) AS category,
		  (SELECT year FROM messages WHERE tmdb_id=a.tmdb_id ORDER BY id DESC LIMIT 1) AS year
	   FROM actions a
	   WHERE a.kind IN ('reshare','transfer')
	     AND date(a.ts,'localtime')=?
	     AND a.id = (SELECT MAX(b.id) FROM actions b
	                 WHERE b.tmdb_id=a.tmdb_id AND b.kind IN ('reshare','transfer')
	                   AND date(b.ts,'localtime')=?)
	   ORDER BY a.id DESC`, day, day)
}

func (s *Store) CategoryStats() []map[string]any {
	rows := s.query("SELECT category, COUNT(*) AS c FROM messages GROUP BY category ORDER BY COUNT(*) DESC")
	out := []map[string]any{}
	for _, r := range rows {
		c := asStr(r["category"])
		if c == "" || r["category"] == nil {
			c = "(未知)"
		}
		out = append(out, map[string]any{"category": c, "count": asInt(r["c"])})
	}
	return out
}

func (s *Store) Stats() map[string]any {
	g := func(sqlStr string) int64 {
		rows := s.query(sqlStr)
		if len(rows) == 0 {
			return 0
		}
		for _, v := range rows[0] {
			return asInt(v)
		}
		return 0
	}
	return map[string]any{
		"messages":   g("SELECT COUNT(*) AS n FROM messages"),
		"items":      g("SELECT COUNT(*) AS n FROM items"),
		"library":    g("SELECT COUNT(*) AS n FROM library_cache"),
		"finished":   g("SELECT COUNT(*) AS n FROM items WHERE state IN ('finished','archived','cleaned')"),
		"updated_at": time.Now().Format("2006-01-02 15:04:05"),
	}
}
