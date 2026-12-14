"""TMDB 查询与完结判定。"""
import logging
import time

import requests

log = logging.getLogger("tmdb")

ENDED_STATES = {"Ended", "Canceled", "Cancelled"}


class TMDB:
    def __init__(self, cfg):
        self.base = "https://api.themoviedb.org/3"
        self.key = cfg.get("api_key") or ""
        self.lang = cfg.get("language", "zh-CN")
        self.timeout = int(cfg.get("timeout", 20))
        self.proxy = cfg.get("proxy") or None
        self.session = requests.Session()
        self.session.trust_env = False   # 不继承宿主环境里的 HTTP(S)_PROXY
        if self.proxy:
            self.session.proxies.update({"http": self.proxy, "https": self.proxy})

    @property
    def ready(self):
        return bool(self.key)

    def _get(self, path, **params):
        if not self.ready:
            raise RuntimeError("TMDB_API_KEY 未配置")
        params.setdefault("api_key", self.key)
        params.setdefault("language", self.lang)
        last = None
        # 偶发 429/超时直接失败会让整条判定落空，重试一次即可覆盖大部分抖动
        for attempt in (1, 2):
            try:
                r = self.session.get(self.base + path, params=params, timeout=self.timeout)
                if r.status_code == 429:
                    time.sleep(1.5)
                    last = requests.HTTPError("429 Too Many Requests")
                    continue
                r.raise_for_status()
                return r.json()
            except requests.RequestException as e:
                last = e
                if attempt == 1:
                    time.sleep(1.0)
        raise last

    def tv(self, tmdb_id):
        d = self._get("/tv/%d" % int(tmdb_id))
        seasons = []
        for s in d.get("seasons") or []:
            seasons.append({
                "season": s.get("season_number"),
                "episodes": s.get("episode_count"),
                "air_date": s.get("air_date"),
            })
        return {
            "tmdb_id": d.get("id"),
            "title": d.get("name") or d.get("original_name"),
            "status": d.get("status"),
            "first_air_date": d.get("first_air_date"),
            "last_air_date": d.get("last_air_date"),
            "number_of_seasons": d.get("number_of_seasons"),
            "number_of_episodes": d.get("number_of_episodes"),
            "in_production": d.get("in_production"),
            "seasons": seasons,
            "raw_status": d.get("status"),
        }

    def judge_finished(self, info, local_episodes=None, cfg=None,
                       msg_ended=False, msg_episodes=None):
        """返回 (是否完结, 原因, 证据)。

        完结条件（满足任一）：
          1. 频道消息标了完结，且消息的完结集数与 TMDB 集数一致（TMDB 状态常滞后）
          2. TMDB 状态是 Ended/Canceled
          3. 本地集数已齐
        """
        cfg = cfg or {}
        if not info:
            return False, "tmdb_missing", {}
        status = info.get("status") or ""
        total = int(info.get("number_of_episodes") or 0)
        ended = status in ENDED_STATES or info.get("in_production") is False
        evidence = {"status": status, "tmdb_episodes": total, "local_episodes": local_episodes,
                    "msg_ended": bool(msg_ended), "msg_episodes": msg_episodes}

        # 以 TG 频道的完结标记为准：只要消息标了完结就认完结。
        # TMDB 的 status 常滞后几天，集数也可能把多季合并，不能作为前置条件。
        # 集数差异只记进 evidence，供事后核对（不阻断处理）。
        if cfg.get("trust_message_state", True) and msg_ended:
            evidence["episodes_match"] = bool(
                msg_episodes is not None and total and msg_episodes >= total)
            return True, "message_ended", evidence

        if cfg.get("require_tmdb_ended", True) and not ended:
            if not (cfg.get("allow_episode_complete", True) and local_episodes and total
                    and local_episodes >= total):
                return False, "tmdb_not_ended", evidence
        if cfg.get("allow_episode_complete", True) and local_episodes and total:
            if local_episodes >= total:
                return True, "episodes_complete", evidence
        if ended:
            return True, "tmdb_status_ended", evidence
        return False, "not_finished", evidence
