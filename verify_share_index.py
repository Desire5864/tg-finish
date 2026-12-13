import sys

sys.path.insert(0, "/app")
from app import settings  # noqa: E402
from app.transfer import build  # noqa: E402

cfg = settings.load()
a = build(cfg["transfer"])
print("strategy:", getattr(a, "strategy", "-"), "| login:", a.login())
cats = ["国产剧", "纪录片", "日漫", "日番", "国漫", "欧美漫", "儿童", "少儿", "综艺"]
for c in cats:
    idx, note = a.resolve_share_index(c)
    print("%-8s -> index=%-4s %s" % (c, idx, note))
