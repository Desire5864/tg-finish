"""向 TG 频道配套 bot 换取 115 分享链接。

实测（2026-12-13，@ayclub_bot）：
  发  /start 84433
  回  📁 资源列表：剩余次数：997
      🔗 疾风劲草 (2026) {tmdb-300451} 完结 ... 8.79G
      —— 链接是隐藏的 TextUrl 实体：https://115cdn.com/s/swlleoa3wt5?password=k333

注意：每次换取会扣 bot 的剩余次数，因此带本地缓存，成功一次就不再重复请求。
"""
import asyncio
import json
import logging
import os
import re
from datetime import datetime, timedelta, timezone

from telethon.tl.types import MessageEntityTextUrl, MessageEntityUrl

log = logging.getLogger("linkbot")


def _u16_slice(text, offset, length):
    """按 Telegram entity 的 UTF-16 偏移取子串（Python 字符串是码点，emoji 会占两位）。"""
    try:
        b = text.encode("utf-16-le")
        return b[offset * 2:(offset + length) * 2].decode("utf-16-le", "ignore")
    except Exception:
        return text[offset:offset + length]


class LinkBot:
    def __init__(self, client, cache_path):
        self.client = client
        self.cache_path = cache_path
        self._cache = self._load()

    def _load(self):
        try:
            with open(self.cache_path, "r", encoding="utf-8") as f:
                return json.load(f)
        except FileNotFoundError:
            return {}
        except Exception as e:
            log.warning("链接缓存读取失败（将重新领取）: %r", e)
            return {}

    def _save(self):
        try:
            os.makedirs(os.path.dirname(self.cache_path) or ".", exist_ok=True)
            tmp = self.cache_path + ".tmp"
            with open(tmp, "w", encoding="utf-8") as f:
                json.dump(self._cache, f, ensure_ascii=False, indent=1)
            os.replace(tmp, self.cache_path)
        except Exception as e:
            log.warning("缓存写入失败: %r", e)

    def cached(self, key):
        v = self._cache.get(key)
        return (v.get("url"), v.get("password")) if v else (None, None)

    async def fetch(self, bot_username, start_param, expect_tmdb=None, expect_title=None, wait=30):
        """返回 (url, password)；失败返回 (None, None)。"""
        key = "%s|%s" % (bot_username, start_param)
        url, pw = self.cached(key)
        if url:
            return url, pw
        try:
            ent = await self.client.get_entity(bot_username)
        except Exception as e:
            log.warning("找不到 bot %s: %r", bot_username, e)
            return None, None

        # 用「发送时间窗」而不是 msg_id 判断新消息：bot 可能在同一秒连发多条，
        # 且 id 比较在并发写入时不可靠。
        t_send = datetime.now(timezone.utc)

        def is_new(m):
            if m.out:
                return False
            if not m.date:
                return True
            return m.date >= t_send - timedelta(seconds=10)

        try:
            await self.client.send_message(ent, "/start " + start_param)
        except Exception as e:
            log.warning("发送 /start 失败: %r", e)
            return None, None

        for attempt in (1, 2):
            deadline = asyncio.get_event_loop().time() + wait
            while asyncio.get_event_loop().time() < deadline:
                await asyncio.sleep(2.0)
                try:
                    async for m in self.client.iter_messages(ent, limit=8):
                        if not is_new(m):
                            continue
                        hit = self._pick(m, expect_tmdb, expect_title)
                        if hit:
                            u, p = hit
                            self._cache[key] = {"url": u, "password": p, "msg_id": m.id}
                            self._save()
                            log.info("已从 %s 取到链接（key=%s）", bot_username, start_param)
                            return u, p
                except Exception as e:
                    log.warning("轮询 bot 回复异常: %r", e)
            if attempt == 1:
                log.info("bot %s 首轮未命中，重发一次 /start", bot_username)
                try:
                    await self.client.send_message(ent, "/start " + start_param)
                except Exception:
                    pass
        log.warning("bot %s 在 %ss 内未返回可用链接（key=%s）", bot_username, wait * 2, start_param)
        return None, None

    def _pick(self, m, expect_tmdb, expect_title):
        text = m.message or ""
        # 优先按 TextUrl 实体取，且其覆盖文本要匹配 tmdb/标题
        for e in (getattr(m, "entities", None) or []):
            if isinstance(e, MessageEntityTextUrl) and getattr(e, "url", None) and "115" in e.url:
                covered = _u16_slice(text, e.offset, e.length)
                if expect_tmdb and ("tmdb-%s" % expect_tmdb) not in covered:
                    continue
                if not expect_tmdb and expect_title and expect_title not in covered:
                    continue
                mm = re.search(r"[?&]password=([0-9A-Za-z]+)", e.url)
                return e.url, (mm.group(1) if mm else None)
            # MessageEntityUrl 没有 url 字段，URL 就是它覆盖的文本
            if isinstance(e, MessageEntityUrl):
                u = _u16_slice(text, e.offset, e.length)
                if "115" in u:
                    mm = re.search(r"[?&]password=([0-9A-Za-z]+)", u)
                    return u, (mm.group(1) if mm else None)
        # 兜底：正文里直接出现链接
        mm = re.search(r"https?://[^\s\"'<>，。！？；：、（）【】「」]*115"
                       r"[^\s\"'<>，。！？；：、（）【】「」]*", text)
        if mm:
            u = mm.group(0)
            p = re.search(r"[?&]password=([0-9A-Za-z]+)", u)
            return u, (p.group(1) if p else None)
        return None
