"""针对审查中修掉的几处风险做回归断言：不联网、不碰 NAS。"""
import os
import sys
import tempfile
import threading
import time

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from app import library, settings  # noqa: E402
from app.cleanup import Cleaner  # noqa: E402
from app.pipeline import Pipeline  # noqa: E402
from app.store import Store  # noqa: E402

ok, fail = [], []


def check(name, cond, extra=""):
    (ok if cond else fail).append(name)
    print(("  PASS " if cond else "  FAIL ") + name + ((" | " + str(extra)) if extra and not cond else ""))


tmp = tempfile.mkdtemp()
CFG = settings.load(os.path.join(os.path.dirname(__file__), "..", "config.example.yaml"))
CFG["cleanup"]["allow_prefix"] = os.path.join(tmp, "Emby")
CFG["cleanup"]["enabled"] = True
CFG["cleanup"]["dry_run"] = False
CFG["cleanup"]["max_per_run"] = 5
CFG["cleanup"]["require_complete"] = False
CFG["library"]["root"] = os.path.join(tmp, "Emby")

print("=== 1. allow_prefix 为空时一律拒绝 ===")
c = Cleaner({"allow_prefix": "", "enabled": True, "dry_run": False},
            lambda p: library.parse_dir_name(os.path.basename(p)) is not None)
good, why = c.allowed(os.path.join(tmp, "Emby", "剧 (2026) {tmdb-1}"))
check("空前缀拒绝删除", not good and why == "no_allow_prefix", why)

print("=== 2. 未转存（finished）的条目不能进清理计划 ===")
store = Store(os.path.join(tmp, "state.db"))
media = os.path.join(tmp, "Emby", "纪录片", "片 (2026) {tmdb-9}")
os.makedirs(media)
store.replace_library([{"path": media, "tmdb_id": 9, "title": "片", "year": 2026,
                        "category": "纪录片", "is_hot": 0, "mtime": time.time()}])


class FakeTmdb:
    def tv(self, tid):
        return {"status": "Ended", "number_of_episodes": 1}


pipe = Pipeline(CFG, store, FakeTmdb(), None, c)
store.touch_item(9, state="finished", title="片", category="纪录片")
plan = pipe.cleanup_plan([9])
check("finished 不列入可删", len(plan["accepted"]) == 0 and
      any(x["reason"] == "not_archived" for x in plan["rejected"]), plan)

store.touch_item(9, state="archived")
CFG["cleanup"]["allow_prefix"] = os.path.join(tmp, "Emby")
pipe2 = Pipeline(CFG, store, FakeTmdb(), None,
                 Cleaner(CFG["cleanup"], lambda p: library.parse_dir_name(os.path.basename(p)) is not None))
plan2 = pipe2.cleanup_plan([9])
check("archived 可列入", len(plan2["accepted"]) == 1, plan2)

print("=== 3. 路径越界拒绝 ===")
outside = os.path.join(tmp, "别处", "剧 (2026) {tmdb-2}")
os.makedirs(outside)
g, why = pipe2.cleaner.allowed(outside)
check("前缀外拒绝", not g and why == "out_of_prefix", why)

print("=== 4. 标题含 / 不会多建目录 ===")
p = library.target_path(os.path.join(tmp, "Emby"), "国产剧", {"国产剧": "电视剧/国产剧"},
                        "上/下", 2026, 3)
check("标题中的 / 被替换", p is not None and "/" not in os.path.basename(p)
      and "上／下" in os.path.basename(p), p)

print("=== 5. daily_records 取当天最新一条 ===")
store.log_action("reshare", 9, target="旧目录", detail="old", result="True")
time.sleep(1.05)
store.log_action("reshare", 9, target="新目录", detail="new", result="False")
rows = store.daily_records(time.strftime("%Y-%m-%d"))
hit = [r for r in rows if r["tmdb_id"] == 9]
check("取到最新记录", len(hit) == 1 and hit[0]["target"] == "新目录", hit)

print("=== 6. SQLite 处于 WAL 模式 ===")
mode = store._q("PRAGMA journal_mode")[0][0]
check("journal_mode=wal", str(mode).lower() == "wal", mode)

print("=== 7. 并发写不报 database is locked ===")
errs = []


def writer(n):
    try:
        for i in range(20):
            store.log_action("test", n, detail=str(i))
    except Exception as e:
        errs.append(repr(e))


ts = [threading.Thread(target=writer, args=(i,)) for i in range(4)]
[t.start() for t in ts]
[t.join() for t in ts]
check("4 线程并发写无异常", not errs, errs)

print("=== 8. 自动清理：只处理 archived 且过了缓冲期 ===")
tmp2 = tempfile.mkdtemp()
root2 = os.path.join(tmp2, "Emby")
old_dir = os.path.join(root2, "纪录片", "旧片 (2026) {tmdb-11}")
new_dir = os.path.join(root2, "纪录片", "新片 (2026) {tmdb-12}")
os.makedirs(old_dir)
os.makedirs(new_dir)
cfg2 = settings.load(os.path.join(os.path.dirname(__file__), "..", "config.example.yaml"))
cfg2["library"]["root"] = root2
cfg2["cleanup"].update({"allow_prefix": root2, "enabled": True, "dry_run": False,
                        "auto": True, "auto_delay_minutes": 3, "require_complete": False,
                        "backend": "fuse",     # 本测试只验「过期该删」，通道单列测
                        "max_per_run": 5})
st2 = Store(os.path.join(tmp2, "s.db"))
st2.replace_library([
    {"path": old_dir, "tmdb_id": 11, "title": "旧片", "year": 2026, "category": "纪录片",
     "is_hot": 0, "mtime": time.time()},
    {"path": new_dir, "tmdb_id": 12, "title": "新片", "year": 2026, "category": "纪录片",
     "is_hot": 0, "mtime": time.time()},
])
st2.touch_item(11, state="archived", title="旧片", category="纪录片")
st2.touch_item(12, state="archived", title="新片", category="纪录片")
st2._q("UPDATE items SET archived_at=datetime('now','-2 hours') WHERE tmdb_id=11")
cli2 = Cleaner(cfg2["cleanup"], lambda p: library.parse_dir_name(os.path.basename(p)) is not None)
pipe3 = Pipeline(cfg2, st2, FakeTmdb(), None, cli2)
res = pipe3.auto_cleanup()
check("2 小时前的被自动删掉", not os.path.exists(old_dir) and
      (st2.get_item(11) or {}).get("state") == "cleaned", res)
check("刚转存的不动", os.path.isdir(new_dir) and
      (st2.get_item(12) or {}).get("state") == "archived", st2.get_item(12))

print("=== 8b. backend=cd2 未就绪时必须保留源文件（禁止回退永久删） ===")
cfg2["cleanup"]["backend"] = "cd2"
cfg2["cleanup"]["auto"] = True
os.makedirs(old_dir, exist_ok=True)
st2.touch_item(11, state="archived", note=None)
st2._q("UPDATE items SET archived_at=datetime('now','-2 hours') WHERE tmdb_id=11")
# backend 在 Cleaner 构造时固定，必须重建实例（运行时改 cfg 不生效）
cli_cd2 = Cleaner(cfg2["cleanup"], lambda p: library.parse_dir_name(os.path.basename(p)) is not None)
pipe_cd2 = Pipeline(cfg2, st2, FakeTmdb(), None, cli_cd2)
res_cd2 = pipe_cd2.auto_cleanup()
reasons = [r.get("result") for item in res_cd2 for r in (item.get("results") or [])]
check("CD2 未就绪不删源文件", os.path.isdir(old_dir), reasons)
check("返回 failed:cd2_not_ready", any(str(r).startswith("failed:cd2") for r in reasons), reasons)
check("标记 auto_failed", "auto_failed" in str((st2.get_item(11) or {}).get("note")),
      (st2.get_item(11) or {}).get("note"))

print("=== 9. 关闭 auto 时完全不碰文件 ===")
cfg2["cleanup"]["backend"] = "fuse"
cfg2["cleanup"]["auto"] = False
os.makedirs(old_dir, exist_ok=True)
st2.touch_item(11, state="archived", note=None)
st2._q("UPDATE items SET archived_at=datetime('now','-2 hours') WHERE tmdb_id=11")
pipe3.auto_cleanup()
check("auto=false 不删除", os.path.isdir(old_dir))

print("\n结果：通过 %d，失败 %d" % (len(ok), len(fail)))
if fail:
    print("失败项：", fail)
    sys.exit(1)
