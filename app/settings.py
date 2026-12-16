"""配置加载：YAML + 环境变量，敏感值只从 env 读。"""
import logging
import os

import yaml

DEFAULTS = {
    "app": {
        "host": "0.0.0.0",
        "port": 8897,
        "auth_token": "",            # 非空时所有请求需带 token；空=仅允许局域网/本机
        "timezone": "Asia/Shanghai",
        "data_dir": "/data",
    },
    "tg": {
        "session_file": "/data/tg.session",
        "session_seed": "",
        "proxy": "",
        "channels": [],
        "channel_bots": {},          # 频道 id -> 领取机器人 username
        "poll_interval": 600,       # 补偿扫描间隔（秒）
        "history_limit": 80,        # 每次补偿扫描拉取条数
        "listen": False,
        "start_from": "",            # 只处理此时间之后的消息，留空=不限
    },
    "tmdb": {
        "api_key_env": "TMDB_API_KEY",
        "language": "zh-CN",
        "timeout": 20,
    },
    "library": {
        "root": "/CloudNAS/CloudDrive/115open/Emby",
        # Emby：按 TMDB id 查该剧实际集数（判断「集数是否齐」比数目录文件准）
        "url": "http://192.168.3.36:8096",
        "timeout": 8,
        # Emby 容器内路径前缀 -> 本容器路径前缀
        "strm_map": [["/movie_strm/share_strm", "/strm"]],
        "hot_dir": "正在热更",
        "scan_interval": 3600,
        "category_map": {
            "国产剧": "电视剧/国产剧",
            "欧美剧": "电视剧/欧美剧",
            "日韩剧": "电视剧/日韩剧",
            "港台剧": "电视剧/港台剧",
            "国漫": "动漫/国漫",
            "日漫": "动漫/日漫",
            "欧美漫": "动漫/欧美漫",
            "纪录片": "纪录片",
            "综艺": "综艺",
            "日番": "日番",
            "电影": "电影",
            "儿童": "少儿",
            "少儿": "少儿",
        },
    },
    "finish": {
        "include_categories": [],     # 白名单：非空时只处理这些分类
        "exclude_categories": [],     # 黑名单：始终跳过
        "exclude_genres": ["同性"],   # 类型黑名单：消息的「类型」命中即跳过
        "require_keyword": True,      # 消息必须带“完结”
        "require_tmdb_ended": True,   # TMDB 状态必须 Ended/Canceled
        "allow_episode_complete": True,  # 或 TMDB 集数与本地一致
        "trust_message_state": True,     # 消息标完结且集数一致即认完结（TMDB 状态常滞后）
        "always_reshare": True,          # 本地已有副本也照样转存再分享（否则只剩一条归档计划）
        "recheck_hours": 6,
    },
    "transfer": {
        "enabled": False,
        "dry_run": True,
        "mode": "nanshare",           # nanshare | none
        "nanshare_base": "http://127.0.0.1:8115",
    },
    "cleanup": {
        "enabled": False,
        "dry_run": True,
        "allow_prefix": "/CloudNAS/CloudDrive/115open/Emby",
        "max_per_run": 10,
        "only_finished": True,
        "require_archived": True,
        # 自动清理：转存成功、过了缓冲期就删源文件（只处理 archived 条目）
        "auto": True,
        "auto_delay_minutes": 120,
        "wait_archive": True,         # 推送/整理目录里还有该剧文件时先不删
        "quiet_minutes": 20,          # 源目录最近 N 分钟有变动先不删
        "pending_dirs": [
            "/CloudNAS/CloudDrive/115open/归档/自动推送",
            "/CloudNAS/CloudDrive/115open/归档/整理",
        ],
        "require_complete": True,
        # 删除通道：cd2=走 CD2 gRPC DeleteFile（115 侧进回收站，可恢复）；
        # fuse=挂载点 shutil.rmtree（永久删除，慎用）
        "backend": "cd2",
        "cd2_path_prefix": "/CloudNAS/CloudDrive",
        "strm_roots": ["/media"],   # 仅用于清理计划提示 SA 同步删除的目录，本程序不删
    },
    "notify": {
        "enabled": False,
        "tg_chat": "",
        "on_finish": True,
        "on_error": True,
    },
}

_ENV_MAP = {
    "TG_API_ID": ("tg", "api_id"),
    "TG_API_HASH": ("tg", "api_hash"),
    "TG_PROXY": ("tg", "proxy"),
    "TG_SESSION": ("tg", "session_file"),
    "TG_SESSION_SEED": ("tg", "session_seed"),
    "TMDB_API_KEY": ("tmdb", "api_key"),
    "NS_USER": ("transfer", "nanshare_user"),
    "NS_PASS": ("transfer", "nanshare_pass"),
}


def _deep_merge(base, override):
    out = dict(base)
    for k, v in (override or {}).items():
        if isinstance(v, dict) and isinstance(out.get(k), dict):
            out[k] = _deep_merge(out[k], v)
        else:
            out[k] = v
    return out


def _clean(obj):
    """去掉 Windows 换行/首尾空白带来的脏字符。"""
    if isinstance(obj, str):
        return obj.replace("\r", "").strip()
    if isinstance(obj, dict):
        return {k: _clean(v) for k, v in obj.items()}
    if isinstance(obj, list):
        return [_clean(v) for v in obj]
    return obj


def load(path=None):
    path = path or os.environ.get("CONFIG_PATH", "/data/config.yaml")
    user_cfg = {}
    if path and os.path.exists(path):
        with open(path, "r", encoding="utf-8") as f:
            user_cfg = yaml.safe_load(f) or {}
    else:
        logging.getLogger("settings").warning("配置文件不存在：%s，使用内置默认值", path)
    cfg = _clean(_deep_merge(DEFAULTS, user_cfg))
    for env, (sec, key) in _ENV_MAP.items():
        v = os.environ.get(env)
        if v:
            cfg.setdefault(sec, {})[key] = v.replace("\r", "").strip()
    # TMDB 未单独配代理时，复用 TG 的代理
    if not cfg["tmdb"].get("proxy"):
        cfg["tmdb"]["proxy"] = cfg["tg"].get("proxy") or ""
    # 数字型环境变量
    if os.environ.get("PORT"):
        cfg["app"]["port"] = int(os.environ["PORT"])
    return cfg
