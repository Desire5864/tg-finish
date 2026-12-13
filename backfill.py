"""一次性回填：搜索频道里的「完结」消息，跑完整判定链路（不改配置、不真删）。"""
import asyncio
import logging
import os
import shutil
import sys

sys.path.insert(0, "/app")
from telethon import TelegramClient  # noqa: E402
from python_socks import ProxyType  # noqa: E402

from app import settings  # noqa: E402
from app.cleanup import Cleaner  # noqa: E402
from app.linkbot import LinkBot  # noqa: E402
from app.parser import extract_link, parse  # noqa: E402
from app.pipeline import Pipeline  # noqa: E402
from app.store import Store  # noqa: E402
from app.tmdb import TMDB  # noqa: E402
from app.transfer import build as build_transfer  # noqa: E402
from app import library  # noqa: E402

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s | %(message)s")
log = logging.getLogger("backfill")

cfg = settings.load()
store = Store(os.path.join(cfg["app"]["data_dir"], "state.db"))
tmdb = TMDB(cfg["tmdb"])
tmdb.proxy = cfg["tg"].get("proxy")
tmdb.session.proxies = {"http": tmdb.proxy, "https": tmdb.proxy} if tmdb.proxy else {}
cleaner = Cleaner(cfg["cleanup"], lambda p: library.parse_dir_name(os.path.basename(p)) is not None)
pipe = Pipeline(cfg, store, tmdb, build_transfer(cfg["transfer"]), cleaner)

proxy = (ProxyType.HTTP, "192.168.3.36", 7890, True, None, None)
CH = int(os.environ.get("CH", "-1002769844611"))
KW = os.environ.get("KW", "完结")
LIMIT = int(os.environ.get("LIMIT", "15"))


async def main():
    shutil.copy2(cfg["tg"]["session_file"], "/tmp/bf.session")
    c = TelegramClient("/tmp/bf.session", int(cfg["tg"]["api_id"]),
                       cfg["tg"]["api_hash"], proxy=proxy, timeout=30)
    await c.connect()
    ent = await c.get_entity(CH)
    found = []
    async for m in c.iter_messages(ent, limit=800, search=KW):
        found.append(m)
        if len(found) >= LIMIT:
            break
    sf = cfg["tg"].get("start_from")
    if sf:
        from datetime import datetime, timedelta, timezone
        dt = datetime.fromisoformat(str(sf).replace("Z", "+00:00"))
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=timezone(timedelta(hours=8)))
        before = len(found)
        found = [m for m in found if (m.date or dt) >= dt]
        print("起始时间 %s：过滤掉 %d 条历史消息" % (sf, before - len(found)))
    print("=== 命中 %d 条含「%s」的消息 ===" % (len(found), KW))
    bot = LinkBot(c, os.path.join(cfg["app"]["data_dir"], "link_cache.json"))
    for m in found:
        rec = {
            "channel_id": CH, "msg_id": m.id,
            "msg_date": m.date.isoformat() if m.date else None,
            "text": m.message or "", "buttons": m.buttons,
        }
        # 完结包：按钮指向配套 bot，先用 TG 账号换 115 链接（带缓存，只对完结消息取）
        p = parse(rec["text"]) or {}
        inc = cfg["finish"].get("include_categories") or []
        exc = cfg["finish"].get("exclude_categories") or []
        cat = p.get("category") or ""
        if (inc and cat not in inc) or (cat in exc):
            pipe.handle_message(rec)          # 只入库并记录 category_skip，不领取
            print("---", m.id, "分类跳过:", cat)
            continue
        kind, val = extract_link(m.buttons)
        if kind == "bot" and p.get("state") == "完结":
            b, _, start = val.partition("|")
            url, pw = await bot.fetch(b, start, expect_tmdb=p.get("tmdb_id"),
                                      expect_title=p.get("title"))
            if url:
                rec["link"], rec["password"] = url, pw
                print("   取到链接:", url[:60])
        pipe.handle_message(rec)
        print("---", m.id, (m.message or "").splitlines()[0][:60])
    await c.disconnect()

    print("=== 条目状态 ===")
    for it in store.list_items(30):
        print(it["state"], "|", it["title"], it["year"], "tmdb", it["tmdb_id"],
              "|", it["category"], "|", it["note"])
    print("=== 动作 ===")
    for a in store.list_actions(30):
        print(a["kind"], a["tmdb_id"], a["result"], (a["detail"] or "")[:120])

    print("=== 清理计划（dry-run） ===")
    ids = [it["tmdb_id"] for it in store.list_items(50) if it["state"] in ("finished", "archived")]
    plan = pipe.cleanup_plan(ids)
    for x in plan["accepted"]:
        print("可删:", x["path"], x["size"])
    for x in plan["rejected"]:
        print("拒绝:", x["path"], x["reason"])


asyncio.run(main())
