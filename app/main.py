"""入口：组装各模块并常驻运行。"""
import asyncio
import json
import logging
import os
import signal
import sys
import threading
import time

from . import library, settings, web
from .cleanup import Cleaner
from .linkbot import LinkBot
from .pipeline import Pipeline
from .store import Store
from .tglistener import TGListener
from .tmdb import TMDB
from .transfer import build as build_transfer

log = logging.getLogger("main")


def setup_logging():
    level = os.environ.get("LOG_LEVEL", "INFO").upper()
    logging.basicConfig(
        level=getattr(logging, level, logging.INFO),
        format="%(asctime)s %(levelname)s %(name)s | %(message)s",
        stream=sys.stdout,
    )


def main():
    setup_logging()
    cfg = settings.load()
    data_dir = cfg["app"]["data_dir"]
    os.makedirs(data_dir, exist_ok=True)
    store = Store(os.path.join(data_dir, "state.db"))
    tmdb = TMDB(cfg["tmdb"])
    if not tmdb.ready:
        log.warning("TMDB_API_KEY 未配置，完结判定将全部失败")

    # 分类筛选以页面保存的为准（DB 优先于 config.yaml）
    for key in ("include_categories", "exclude_categories"):
        saved = store.get_kv(key)
        if saved:
            try:
                cfg["finish"][key] = json.loads(saved)
                log.info("已载入页面保存的分类设置 %s=%s", key, cfg["finish"][key])
            except Exception:
                pass

    cleaner = Cleaner(cfg["cleanup"], lambda p: library.parse_dir_name(os.path.basename(p)) is not None)
    adapter = build_transfer(cfg["transfer"])
    log.info("转存适配器: %s (enabled=%s dry_run=%s)", adapter.name,
             cfg["transfer"].get("enabled"), cfg["transfer"].get("dry_run"))

    pipe = Pipeline(cfg, store, tmdb, adapter, cleaner, notifier=None)
    # listener 可能因断线重建，用 holder 让闭包始终拿到当前实例
    holder = {"listener": None}
    linkbot = LinkBot(None, os.path.join(data_dir, "link_cache.json"))

    def resolve_link(bot_ref, tmdb_id, title):
        """同步桥接：从 TG 主循环里向 bot 换 115 链接。"""
        cur = holder.get("listener")
        if loop is None or not loop.is_running() or cur is None or cur.client is None:
            return None, None
        bot, _, start = str(bot_ref).partition("|")
        linkbot.client = cur.client
        fut = asyncio.run_coroutine_threadsafe(
            linkbot.fetch(bot, start, expect_tmdb=tmdb_id, expect_title=title), loop)
        try:
            return fut.result(timeout=120)
        except Exception as e:
            log.warning("换取链接超时/失败: %r", e)
            return None, None

    pipe.link_resolver = resolve_link

    def notifier(text):
        cur = holder.get("listener")
        if not (cfg["notify"].get("enabled") and cfg["notify"].get("tg_chat")) or cur is None:
            return
        try:
            fut = asyncio.run_coroutine_threadsafe(
                cur.send(cfg["notify"]["tg_chat"], text), loop)
            fut.result(timeout=20)
        except Exception as e:
            log.warning("通知失败: %r", e)

    pipe.notifier = notifier

    # 启动即扫一次本地库
    try:
        pipe.rescan_library()
    except Exception as e:
        log.warning("启动扫描本地库失败: %r", e)

    web.serve(cfg, pipe, store)

    def periodic():
        scan_every = int(cfg["library"].get("scan_interval", 3600))
        check_every = int(cfg["finish"].get("recheck_hours", 6)) * 3600
        share_every = int(cfg["transfer"].get("share_check_minutes", 30)) * 60
        last_scan = last_check = last_share = time.time()
        while True:
            time.sleep(30)
            now = time.time()
            # 分享链接巡检：115 会因违规取消分享，每 30 分钟查一批到期的
            if now - last_share >= share_every:
                last_share = now
                try:
                    pipe.check_shares()
                except Exception as e:
                    log.warning("分享巡检失败: %r", e)
            if now - last_scan >= scan_every:
                last_scan = now
                try:
                    pipe.rescan_library()
                except Exception as e:
                    log.warning("定时扫描失败: %r", e)
            if now - last_check >= check_every:
                last_check = now
                try:
                    pipe.check_hot_items()
                except Exception as e:
                    log.warning("完结巡检失败: %r", e)
            # 自动清理：开关关闭时 auto_cleanup 内部直接返回，不会碰文件
            if cfg["cleanup"].get("auto"):
                try:
                    pipe.auto_cleanup()
                except Exception as e:
                    log.warning("自动清理失败: %r", e)

    threading.Thread(target=periodic, daemon=True).start()

    global loop
    loop = asyncio.new_event_loop()
    asyncio.set_event_loop(loop)

    stopped_by_user = {"v": False}

    def _on_signal(signum, _frame):
        log.info("收到信号 %s，准备退出", signum)
        stopped_by_user["v"] = True
        cur = holder.get("listener")
        if cur:
            cur.stop()

    for sig in (signal.SIGTERM, signal.SIGINT):
        try:
            signal.signal(sig, _on_signal)
        except Exception:
            pass

    # 断线自动重连：TG 掉线（网络抖动、账号被限）后不再需要手动重启容器
    while not stopped_by_user["v"]:
        listener = TGListener(cfg, pipe)
        holder["listener"] = listener
        try:
            loop.run_until_complete(listener.run())
        except KeyboardInterrupt:
            log.info("收到退出信号")
            stopped_by_user["v"] = True
        except Exception as e:
            log.exception("TG 监听异常退出: %r", e)
        finally:
            try:
                listener.stop()
            except Exception:
                pass
        if not stopped_by_user["v"]:
            log.warning("TG 监听已退出，300 秒后重连（状态页仍可用）")
            time.sleep(300)


loop = None

if __name__ == "__main__":
    main()
