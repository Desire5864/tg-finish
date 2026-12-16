"""SQLite 状态库：消息、条目、动作日志、本地库索引。"""
import json
import os
import sqlite3
import threading
import time

SCHEMA = """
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
  state TEXT DEFAULT 'watching',   -- watching | finished | archived | cleaned | skipped
  local_path TEXT,
  local_hot INTEGER DEFAULT 0,
  finished_at TEXT,
  archived_at TEXT,
  cleaned_at TEXT,
  note TEXT,
  share_url TEXT,                  -- 转存再分享得到的 115 链接（含密码）
  share_state TEXT,                -- ok | gone | unknown（后台校验写入）
  share_checked TEXT,              -- 最近一次校验时间
  share_detail TEXT,               -- 失效原因原文 / 分享标题
  share_expire TEXT,               -- 到期时间（「长期」或日期）
  share_vio INTEGER DEFAULT 0,     -- 该分享是否含违规文件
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
CREATE INDEX IF NOT EXISTS idx_lib_tmdb ON library_cache(tmdb_id);
CREATE INDEX IF NOT EXISTS idx_msg_tmdb ON messages(tmdb_id);
"""


class Store:
    def __init__(self, path):
        os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
        self._path = path
        self._lock = threading.Lock()
        self._conn = sqlite3.connect(path, check_same_thread=False, timeout=30)
        self._conn.row_factory = sqlite3.Row
        # WAL：读写不互相阻塞；busy_timeout 由上面的 timeout=30 提供
        try:
            self._conn.execute("PRAGMA journal_mode=WAL")
            self._conn.execute("PRAGMA synchronous=NORMAL")
        except sqlite3.DatabaseError:
            pass
        self._conn.executescript(SCHEMA)
        # 轻量迁移：老库补列
        for col in ("bot_ref", "channel_bot", "episode_end", "genres", "files"):
            try:
                self._conn.execute("ALTER TABLE messages ADD COLUMN %s TEXT" % col)
            except sqlite3.OperationalError:
                pass
        for col in ("share_url", "share_state", "share_checked", "share_detail",
                    "share_expire", "share_vio"):
            try:
                self._conn.execute("ALTER TABLE items ADD COLUMN %s TEXT" % col)
            except sqlite3.OperationalError:
                pass
        self._conn.commit()

    # ---------- 分享链接 ----------
    def set_share(self, tmdb_id, url=None, state=None, detail=None, expire=None, vio=None):
        """写分享链接 / 校验结果。state: ok | gone | unknown"""
        if tmdb_id is None:
            return
        if not self._q("SELECT 1 FROM items WHERE tmdb_id=?", (tmdb_id,)):
            self._q("INSERT INTO items(tmdb_id,updated_at) VALUES(?,datetime('now'))", (tmdb_id,))
        parts, args = [], []
        if url is not None:
            parts.append("share_url=?")
            args.append(url)
        if state is not None:
            parts += ["share_state=?", "share_checked=datetime('now')"]
            args.append(state)
        if detail is not None:
            parts.append("share_detail=?")
            args.append(str(detail)[:200])
        if expire is not None:
            parts.append("share_expire=?")
            args.append(str(expire)[:20])
        if vio is not None:
            parts.append("share_vio=?")
            args.append(int(vio))
        if not parts:
            return
        self._q("UPDATE items SET %s WHERE tmdb_id=?" % ", ".join(parts),
                tuple(args) + (tmdb_id,))

    def shares_due(self, hours=6, limit=20):
        """需要重新校验的分享：有链接，且从未校验或已超过 N 小时。"""
        return [dict(r) for r in self._q(
            """SELECT tmdb_id, title, share_url, share_state, share_checked FROM items
               WHERE share_url IS NOT NULL AND share_url<>''
                 AND (share_checked IS NULL OR share_checked <= datetime('now', ?))
               ORDER BY share_checked IS NOT NULL, share_checked LIMIT ?""",
            ("-%d hours" % int(hours), int(limit)))]

    def _q(self, sql, args=()):
        with self._lock:
            cur = self._conn.execute(sql, args)
            rows = cur.fetchall()
            self._conn.commit()
            return rows

    def upsert_message(self, m):
        self._q(
            """INSERT INTO messages(channel_id,msg_id,msg_date,category,title,year,tmdb_id,
               season,episode,episode_end,files,genres,state,spec,size_text,score,link,password,bot_ref,channel_bot,raw)
               VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
               ON CONFLICT(channel_id,msg_id) DO UPDATE SET
                 state=excluded.state, link=excluded.link, password=excluded.password,
                 bot_ref=excluded.bot_ref, channel_bot=excluded.channel_bot,
                 spec=excluded.spec, size_text=excluded.size_text""",
            (m["channel_id"], m["msg_id"], m.get("msg_date"), m.get("category"), m.get("title"),
             m.get("year"), m.get("tmdb_id"), m.get("season"), m.get("episode"),
             m.get("episode_end"), m.get("files"),
             json.dumps(m.get("genres") or [], ensure_ascii=False), m.get("state"),
             m.get("spec"), m.get("size_text"), m.get("score"), m.get("link"), m.get("password"),
             m.get("bot_ref"), m.get("channel_bot"), m.get("raw")),
        )

    def get_message(self, channel_id, msg_id):
        rows = self._q("SELECT * FROM messages WHERE channel_id=? AND msg_id=?", (channel_id, msg_id))
        return dict(rows[0]) if rows else None

    def latest_finished_message(self, tmdb_id):
        rows = self._q(
            "SELECT * FROM messages WHERE tmdb_id=? AND state LIKE '%完结%' "
            "ORDER BY id DESC LIMIT 1", (tmdb_id,))
        return dict(rows[0]) if rows else None

    def max_msg_id(self, channel_id):
        rows = self._q("SELECT COALESCE(MAX(msg_id),0) FROM messages WHERE channel_id=?", (channel_id,))
        return int(rows[0][0] or 0)

    def touch_item(self, tmdb_id, **fields):
        """更新条目。值为 "now" 时写成真实时间戳（datetime('now')），不是字面量。"""
        exists = self._q("SELECT 1 FROM items WHERE tmdb_id=?", (tmdb_id,))
        if not exists:
            self._q("INSERT INTO items(tmdb_id,updated_at) VALUES(?,datetime('now'))", (tmdb_id,))
        if not fields:
            return
        parts, args = [], []
        for k, v in fields.items():
            if v == "now":
                parts.append("%s=datetime('now')" % k)
            else:
                parts.append("%s=?" % k)
                args.append(v)
        self._q("UPDATE items SET %s, updated_at=datetime('now') WHERE tmdb_id=?" % ", ".join(parts),
                tuple(args) + (tmdb_id,))

    def archived_before(self, minutes):
        """已转存、且转存时间早于 N 分钟前的条目（用于自动清理）。"""
        return [dict(r) for r in self._q(
            "SELECT * FROM items WHERE state='archived' AND archived_at IS NOT NULL "
            "AND archived_at <= datetime('now', ?) "
            "AND (note IS NULL OR (note NOT LIKE '%auto_failed%' "
            # no_source 是「当时库索引还没扫到」写的，等索引出现后必须允许重试；
            # 否则《苏东坡》《此刻的生活》这类会被永久跳过
            "  AND (note NOT LIKE '%no_source%' "
            "       OR EXISTS(SELECT 1 FROM library_cache lc WHERE lc.tmdb_id=items.tmdb_id)))) "
            "ORDER BY archived_at", ("-%d minutes" % int(minutes),))]

    def get_item(self, tmdb_id):
        rows = self._q("SELECT * FROM items WHERE tmdb_id=?", (tmdb_id,))
        return dict(rows[0]) if rows else None

    def list_items(self, limit=300):
        """条目 + 三个动作维度：是否已转存 / 是否已分享 / 网盘是否已清除。

        state 只有单值，看不出「转存了但还没清盘」，所以按 actions 聚合出三个独立标记。
        """
        rows = self._q(
            """SELECT i.*,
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
                 (SELECT m.season || '|' || IFNULL(m.episode,'') || '|' || IFNULL(m.episode_end,'')
                         || '|' || IFNULL(m.state,'') || '|' || IFNULL(m.spec,'')
                         || '|' || IFNULL(m.size_text,'') || '|' || IFNULL(m.files,'')
                         || '|' || IFNULL(m.msg_date,'')
                    FROM messages m WHERE m.tmdb_id=i.tmdb_id ORDER BY m.id DESC LIMIT 1) AS msg_meta
               FROM items i ORDER BY i.updated_at DESC LIMIT ?""", (limit,))
        out = []
        for r in rows:
            d = dict(r)
            d["persisted"] = int(d.get("persist_n") or 0) > 0
            d["shared"] = int(d.get("share_n") or 0) > 0
            d["purged"] = bool(d.get("cleaned_at")) or d.get("state") == "cleaned"
            d["no_source"] = "no_source" in str(d.get("note") or "")
            d["incomplete"] = "incomplete" in str(d.get("note") or "")
            # 最近一条消息的 集数/规格/大小/文件数（拆成前端可直接用的字段）
            raw = str(d.get("msg_meta") or "").split("|")
            raw += [""] * (8 - len(raw))
            season, ep, ep_end = raw[0], raw[1], raw[2]
            def _n(v):
                try:
                    return "%02d" % int(v)
                except (TypeError, ValueError):
                    return ""
            # 季、集分开给，前端各自成字段（用户要求「季 S01」「集 E01-E21」独立展示）
            d["m_season"] = ("S" + _n(season)) if season else ""
            d["m_epts"] = ""
            if ep:
                d["m_epts"] = "E" + _n(ep)
                if ep_end:
                    d["m_epts"] += "-E" + _n(ep_end)
            d["m_state"] = raw[3]
            d["m_spec"] = raw[4]
            d["m_size"] = raw[5]
            d["m_files"] = raw[6]
            d["m_time"] = raw[7]
            d["has_source"] = int(d.get("lib_n") or 0) > 0
            st = str(d.get("share_state") or "")
            d["has_share"] = bool(d.get("share_url"))
            d["share_ok"] = st == "ok"
            d["share_gone"] = st == "gone"
            d["share_wait"] = d["has_share"] and st not in ("ok", "gone")
            d["share_err"] = d.get("share_detail") or ""
            d["share_expire"] = d.get("share_expire") or ""
            d["share_vio"] = int(d.get("share_vio") or 0)
            # 转存再分享这个动作本身的状态：最近一次 reshare/transfer 是否成功
            rs = str(d.get("rs_result") or "")
            d["share_failed"] = (not d["has_share"]) and rs not in ("", "True", "true", "ok")
            d["rs_detail"] = d.get("rs_detail") or ""
            d["share_done"] = d["has_share"]
            # 本地副本路径不再展示：/Emby 是 CD2 挂载的网盘目录，不是本地磁盘；
            # 本地 strm 由 CD2 通知 Symedia 同步删除。has_source 仅供按钮判断。
            d["src_path"] = d.get("lib_path") or d.get("local_path") or ""
            out.append(d)
        return out

    def list_messages(self, limit=100):
        return [dict(r) for r in self._q(
            "SELECT * FROM messages ORDER BY id DESC LIMIT ?", (limit,))]

    def log_action(self, kind, tmdb_id=None, target="", detail="", result="ok"):
        self._q("INSERT INTO actions(kind,tmdb_id,target,detail,result) VALUES(?,?,?,?,?)",
                (kind, tmdb_id, target, detail, result))

    def list_actions(self, limit=100):
        # ts 默认是 CURRENT_TIMESTAMP（UTC），读出来转本地时区
        return [dict(r) for r in self._q(
            "SELECT id, datetime(ts,'localtime') AS ts, kind, tmdb_id, target, detail, result "
            "FROM actions ORDER BY id DESC LIMIT ?", (limit,))]

    def replace_library(self, rows):
        with self._lock:
            try:
                self._conn.execute("DELETE FROM library_cache")
                self._conn.executemany(
                    "INSERT OR REPLACE INTO library_cache(path,tmdb_id,title,year,category,is_hot,mtime) "
                    "VALUES(?,?,?,?,?,?,?)",
                    [(r["path"], r["tmdb_id"], r["title"], r["year"], r["category"], r["is_hot"], r["mtime"])
                     for r in rows])
                self._conn.commit()
            except Exception:
                self._conn.rollback()     # 扫描结果写一半失败时保留旧索引
                raise

    def find_library(self, tmdb_id):
        return [dict(r) for r in self._q(
            "SELECT * FROM library_cache WHERE tmdb_id=? ORDER BY is_hot DESC", (tmdb_id,))]

    def get_kv(self, key, default=None):
        rows = self._q("SELECT value FROM kv WHERE key=?", (key,))
        return rows[0][0] if rows else default

    def set_kv(self, key, value):
        self._q("INSERT INTO kv(key,value,updated_at) VALUES(?,?,datetime('now')) "
                "ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=datetime('now')",
                (key, value))

    def daily_records(self, day):
        """某天的转存/再分享记录（按 tmdb 去重，取最后一次）。"""
        # 取每个 tmdb 当天最后一条记录；不能直接 GROUP BY 后选非聚合列
        # （SQLite 会返回组内任意一行的 kind/result/target，和 MAX(id) 那行不保证一致）
        rows = self._q(
            """SELECT a.id, datetime(a.ts,'localtime') AS ts, a.kind, a.result, a.target, a.detail, a.tmdb_id,
                      (SELECT title FROM messages WHERE tmdb_id=a.tmdb_id ORDER BY id DESC LIMIT 1) AS title,
                      (SELECT category FROM messages WHERE tmdb_id=a.tmdb_id ORDER BY id DESC LIMIT 1) AS category,
                      (SELECT year FROM messages WHERE tmdb_id=a.tmdb_id ORDER BY id DESC LIMIT 1) AS year
               FROM actions a
               WHERE a.kind IN ('reshare','transfer')
                 AND date(a.ts,'localtime')=?
                 AND a.id = (SELECT MAX(b.id) FROM actions b
                             WHERE b.tmdb_id=a.tmdb_id AND b.kind IN ('reshare','transfer')
                               AND date(b.ts,'localtime')=?)
               ORDER BY a.id DESC""", (day, day))
        return [dict(r) for r in rows]

    def category_stats(self):
        return [{"category": r[0] or "(未知)", "count": r[1]} for r in self._q(
            "SELECT category, COUNT(*) FROM messages GROUP BY category ORDER BY COUNT(*) DESC")]

    def stats(self):
        g = lambda sql: self._q(sql)[0][0]
        return {
            "messages": g("SELECT COUNT(*) FROM messages"),
            "items": g("SELECT COUNT(*) FROM items"),
            "library": g("SELECT COUNT(*) FROM library_cache"),
            "finished": g("SELECT COUNT(*) FROM items WHERE state IN ('finished','archived','cleaned')"),
            "updated_at": time.strftime("%Y-%m-%d %H:%M:%S"),
        }
