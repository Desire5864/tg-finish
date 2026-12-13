"""本地自测：解析、库解析、判定、清理白名单。不连 TG、不动 NAS。"""
import os
import sys
import tempfile

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from app import library, parser, settings  # noqa: E402
from app.cleanup import Cleaner  # noqa: E402
from app.store import Store  # noqa: E402
from app.tmdb import TMDB  # noqa: E402

SAMPLES = [
    """🎥 国产剧: 狂徒 (2026) {tmdb-331281}
完结 S01 2160p WEB-DL H265 DDP.2.0 国语 中字
📦 体 积: 11.57G
⭐ 评 分: 0""",
    """🎥 综艺: 现在就出发 (2023) {tmdb-231620} S04E20
热更 2160p WEB-DL H265 DDP.2.0
📦 体 积: 4.44G
⭐ 评 分: 6.7""",
    """🎥 欧美剧: 予你远方 (2026) {tmdb-332131}
完结 S01 2160p WEB-DL HDR H265 DDP.5.1 国语 中字
📦 体 积: 21.62G""",
]

print("=== parser ===")
for s in SAMPLES:
    p = parser.parse(s)
    print({k: p[k] for k in ("category", "title", "year", "tmdb_id", "season", "episode", "state", "size_text", "score")})

print("=== 目录名 ===")
for n in ["狂徒 (2026) {tmdb-331281}", "正在热更", "电影 (2020) {tmdb-1}", "随意目录"]:
    print(n, "->", library.parse_dir_name(n))

print("=== TMDB ===")
cfg = settings.load(os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "config.example.yaml"))
env_path = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "secret.env")
if os.path.exists(env_path):
    for line in open(env_path, encoding="utf-8"):
        if "=" in line and not line.strip().startswith("#"):
            k, v = line.strip().split("=", 1)
            os.environ.setdefault(k, v)
cfg["tmdb"]["api_key"] = os.environ.get("TMDB_API_KEY", "")
cfg["tmdb"]["proxy"] = "http://127.0.0.1:7897"
t = TMDB(cfg["tmdb"])
if t.ready:
    info = t.tv(331281)
    print({k: info[k] for k in ("title", "status", "number_of_episodes", "first_air_date")})
    print("判定(无本地):", t.judge_finished(info, None, cfg["finish"])[:2])
else:
    print("skip: no key")

print("=== cleanup 白名单 ===")
tmp = tempfile.mkdtemp()
os.makedirs(os.path.join(tmp, "Emby", "电视剧", "狂徒 (2026) {tmdb-331281}"))
os.makedirs(os.path.join(tmp, "Emby", "不是媒体目录"))
clean = Cleaner({"allow_prefix": os.path.join(tmp, "Emby"), "dry_run": True, "enabled": False,
                 "max_per_run": 5}, lambda p: library.parse_dir_name(os.path.basename(p)) is not None)
acc, rej = clean.plan([os.path.join(tmp, "Emby", "电视剧", "狂徒 (2026) {tmdb-331281}"),
                       os.path.join(tmp, "Emby", "不是媒体目录")])
print("accepted:", acc)
print("rejected:", rej)

print("=== store 冒烟 ===")
s = Store(os.path.join(tmp, "state.db"))
s.upsert_message({"channel_id": 1, "msg_id": 2, "title": "狂徒", "year": 2026, "tmdb_id": 331281,
                  "category": "国产剧", "state": "完结"})
print(s.stats())
