import os
import sys

sys.path.insert(0, "/app")
from app import settings  # noqa: E402
from app.transfer import build  # noqa: E402

cfg = settings.load()
a = build(cfg["transfer"])
print("adapter:", a.name, "| base:", a.base, "| pan:", a.pan_config)
print("login:", a.login())

targets = [
    "Emby/电视剧/国产剧/疾风劲草 (2026) {tmdb-300451}",
    "Emby/综艺/现在就出发 (2023) {tmdb-231620}",
]
for rel in targets:
    segs = [s for s in rel.split("/") if s]
    cid = "0"
    chain = []
    for seg in segs:
        hit = None
        try:
            for f in a.list_folders(cid):
                if (f.get("name") or "") == seg:
                    hit = f
                    break
        except Exception as e:
            chain.append("%s:ERR(%r)" % (seg, e))
            break
        if hit:
            cid = str(hit["cid"])
            chain.append("%s=OK(%s)" % (seg, cid))
        else:
            chain.append("%s=MISSING(需创建)" % seg)
            break
    print(rel)
    print("   ", " -> ".join(chain))
