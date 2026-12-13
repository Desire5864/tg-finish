"""Telethon 监听封装。"""
import asyncio
import logging
import os
import shutil
import time
from datetime import datetime, timedelta, timezone

from telethon import TelegramClient, events
from telethon.tl.custom import Message

log = logging.getLogger("tg")


def _parse_proxy(p):
    if not p:
        return None
    try:
        from python_socks import ProxyType
    except ImportError:
        log.warning("python-socks 未安装，忽略代理 %s", p)
        return None
    scheme, rest = p.split("://", 1)
    hostport, _, _auth = rest.partition("@")
    host, _, port = hostport.partition(":")
    ptype = ProxyType.SOCKS5 if scheme.startswith("socks") else ProxyType.HTTP
    return (ptype, host, int(port or 1080), True, None, None)


def _buttons(m):
    if not isinstance(m, Message):
        return None
    try:
        return m.buttons
    except Exception:
        return None


class TGListener:
    def __init__(self, cfg, pipeline):
        self.cfg = cfg
        self.pipeline = pipeline
        self.client = None
        self._stop = False
        self._last_seen = {}
        self._start_from = self._parse_start(cfg["tg"].get("start_from"))

    @staticmethod
    def _parse_start(s):
        if not s:
            return None
        s = str(s).replace("Z", "+00:00").strip()
        try:
            dt = datetime.fromisoformat(s)
        except ValueError:
            log.warning("start_from 格式无法解析：%s（例 2026-12-13T16:30:00+08:00）", s)
            return None
        if dt.tzinfo is None:            # 按北京时间解释
            dt = dt.replace(tzinfo=timezone(timedelta(hours=8)))
        return dt

    def _prepare_session(self):
        sess = self.cfg["tg"]["session_file"]
        seed = self.cfg["tg"].get("session_seed")
        os.makedirs(os.path.dirname(sess) or ".", exist_ok=True)
        if seed and os.path.exists(seed) and not os.path.exists(sess):
            shutil.copy2(seed, sess)
            log.info("已从 seed 复制 TG session -> %s", sess)
        return sess

    async def _dispatch(self, m, channel_id):
        if self._start_from and m.date and m.date < self._start_from:
            return
        bots = self.cfg["tg"].get("channel_bots") or {}
        bot = bots.get(str(channel_id)) or bots.get(channel_id) or ""
        rec = {
            "channel_id": channel_id,
            "msg_id": m.id,
            "msg_date": m.date.isoformat() if m.date else None,
            "text": m.message or "",
            "buttons": _buttons(m),
            "bot": bot,
        }
        try:
            await asyncio.to_thread(self.pipeline.handle_message, rec)
        except Exception as e:
            log.exception("处理消息失败 ch=%s msg=%s: %r", channel_id, m.id, e)

    async def run(self):
        cfg_tg = self.cfg["tg"]
        sess = self._prepare_session()
        self.client = TelegramClient(
            sess, int(cfg_tg["api_id"]), cfg_tg["api_hash"],
            proxy=_parse_proxy(cfg_tg.get("proxy")), timeout=30,
        )
        await self.client.connect()
        if not await self.client.is_user_authorized():
            log.error("TG session 未授权，请先用该账号登录一次")
            return
        me = await self.client.get_me()
        log.info("TG 已连接：%s (id=%s)", getattr(me, "first_name", "?"), me.id)

        channels = cfg_tg.get("channels") or []
        for ch in channels:
            try:
                self._last_seen[ch] = self.pipeline.store.max_msg_id(ch)
            except Exception:
                self._last_seen[ch] = 0
        log.info("频道列表: %s | 上次进度: %s | 起始时间: %s", channels, self._last_seen,
                 self._start_from.isoformat() if self._start_from else "不限")
        if cfg_tg.get("listen", False) and channels:
            try:
                async def _on_new(event):
                    await self._dispatch(event.message, event.chat_id)
                self.client.add_event_handler(_on_new, events.NewMessage(chats=channels))
                log.info("已注册实时监听：%s", channels)
            except Exception as e:
                log.warning("注册实时监听失败（改用轮询）: %r", e)

        await self._catch_up(channels)
        while not self._stop:
            await asyncio.sleep(int(cfg_tg.get("poll_interval", 180)))
            try:
                await self._catch_up(channels)
            except Exception as e:
                log.warning("补偿扫描失败: %r", e)

    async def _catch_up(self, channels):
        limit = int(self.cfg["tg"].get("history_limit", 80))
        for ch in channels:
            try:
                ent = await self.client.get_entity(ch)
                last = self._last_seen.get(ch, 0)
                pending = []
                async for m in self.client.iter_messages(ent, limit=limit):
                    if last and m.id and m.id <= last:
                        break
                    pending.append(m)
                for m in reversed(pending):          # 旧 -> 新
                    await self._dispatch(m, ch)
                if pending:
                    self._last_seen[ch] = max(m.id or 0 for m in pending)
                log.info("补偿扫描完成 ch=%s 新增=%d 最新=%s", ch, len(pending),
                         self._last_seen.get(ch))
            except Exception as e:
                log.warning("拉取频道失败 %s: %r", ch, e)

    async def send(self, chat, text):
        try:
            await self.client.send_message(chat, text)
            return True
        except Exception as e:
            log.warning("TG 通知失败: %r", e)
            return False

    def stop(self):
        self._stop = True
