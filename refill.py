import asyncio
import os
import shutil
import sys

sys.path.insert(0, "/app")
from telethon import TelegramClient  # noqa: E402
from python_socks import ProxyType  # noqa: E402

from app import library, settings  # noqa: E402
from app.cleanup import Cleaner  # noqa: E402
from app.pipeline import Pipeline  # noqa: E402
from app.store import Store  # noqa: E402
from app.tmdb import TMDB  # noqa: E402
from app.transfer import build as build_transfer  # noqa: E402

PROXY = (ProxyType.HTTP, "192.168.3.36", 7890, True, None, None)
CH = -1004322674194
SCAN = int(os.environ.get("SCAN", "6"))
JUDGE = [int(x) for x in os.environ.get("JUDGE", "").split(",") if x.strip().isdigit()]

cfg = settings.load()
store = Store(os.path.join(cfg["app"]["data_dir"], "state.db"))
tmdb = TMDB(cfg["tmdb"])
cleaner = Cleaner(cfg["cleanup"], lambda p: library.parse_dir_name(os.path.basename(p)) is not None)
pipe = Pipeline(cfg, store, tmdb, build_transfer(cfg["transfer"]), cleaner)


async def main():
    shutil.copy2(cfg["tg"]["session_file"], "/tmp/rf.session")
    c = TelegramClient("/tmp/rf.session", int(cfg["tg"]["api_id"]),
                       cfg["tg"]["api_hash"], proxy=PROXY, timeout=30)
    await c.connect()
    ent = await c.get_entity(CH)
    n = 0
    async for m in c.iter_messages(ent, limit=SCAN):
        pipe.handle_message({"channel_id": CH, "msg_id": m.id,
                             "msg_date": m.date.isoformat() if m.date else None,
                             "text": m.message or "", "buttons": m.buttons,
                             "bot": cfg["tg"].get("channel_bots", {}).get(str(CH), "")},
                            skip_judge=True)
        n += 1
    print("回填消息:", n)
    for row in store.list_messages(SCAN):
        print("  msg", row["msg_id"], row["category"], row["title"],
              "| link:", bool(row.get("link")), "| bot_ref:", bool(row.get("bot_ref")))
    print("回填完成（判定交给主服务，带链接换取能力）")
    await c.disconnect()

asyncio.run(main())
