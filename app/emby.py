"""Emby 查询：按 TMDB id 找剧，统计「真实存在」的集数。

为什么不用目录文件数：
非网盘目录只覆盖其中一季（例如本地只有 S02 的 10 个文件，S01 的 10 集在另一个
strm 目录里），数文件会得出「集数不全」的错误结论。Emby 里该剧的剧集条目才是
这部剧在媒体库里实际有多少集。

但 Emby 条目可能在文件被清理后残留，所以同时校验 Path（映射回本容器路径）是否存在。
"""
import json
import logging
import os
import urllib.parse
import urllib.request

log = logging.getLogger("emby")


class EmbyClient:
    def __init__(self, cfg=None):
        c = cfg or {}
        self.base = (os.environ.get("EMBY_URL") or c.get("url")
                     or "http://192.168.3.36:8096").rstrip("/")
        self.key = os.environ.get("EMBY_KEY") or c.get("api_key") or ""
        self.timeout = int(c.get("timeout", 8))
        # Emby 容器视角路径 -> 本容器路径（默认 strm 根）
        self.strm_map = c.get("strm_map") or [["/movie_strm/share_strm", "/strm"]]
        self.ready = bool(self.key)

    # ---------- HTTP ----------
    def _get(self, path, **params):
        params["api_key"] = self.key
        url = self.base + path + "?" + urllib.parse.urlencode(params)
        # 局域网直连，绕开系统代理
        op = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with op.open(url, timeout=self.timeout) as r:
            return json.loads(r.read().decode("utf-8", "replace"))

    def _to_local(self, path):
        for pair in self.strm_map:
            try:
                src, dst = pair
            except (TypeError, ValueError):
                continue
            if path.startswith(src):
                return dst + path[len(src):]
        return path

    # ---------- 查询 ----------
    def series_id(self, tmdb_id, title=""):
        """按 TMDB id 精确匹配剧集；匹配不到返回 None（不做标题兜底，避免串剧）。"""
        if not self.ready:
            return None
        try:
            d = self._get("/emby/Items", SearchTerm=title or str(tmdb_id),
                          IncludeItemTypes="Series", Recursive="true", Limit="20")
        except Exception as e:
            log.debug("Emby 搜索失败 tmdb=%s: %r", tmdb_id, e)
            return None
        for it in d.get("Items") or []:
            pid = (it.get("ProviderIds") or {}).get("Tmdb")
            if pid and str(pid) == str(tmdb_id):
                return it.get("Id")
        return None

    def episode_stat(self, tmdb_id, title=""):
        """返回 {"total": Emby 里的集数, "valid": 文件真实存在的集数}；查不到返回 None。"""
        sid = self.series_id(tmdb_id, title)
        if not sid:
            return None
        try:
            d = self._get("/emby/Shows/%s/Episodes" % sid, Fields="Path")
        except Exception as e:
            log.debug("Emby 取剧集失败 series=%s: %r", sid, e)
            return None
        items = d.get("Items") or []
        valid = 0
        for e in items:
            p = self._to_local(e.get("Path") or "")
            if p and os.path.exists(p):
                valid += 1
        return {"total": len(items), "valid": valid}
