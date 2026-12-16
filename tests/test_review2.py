"""第二轮逐句审查后的回归断言：解析误判、entity 偏移、CD2 防御。"""
import os
import sys
import tempfile
import time

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from app import parser  # noqa: E402
from app.cd2 import Cd2Client  # noqa: E402
from app.linkbot import _u16_slice  # noqa: E402
from app import settings  # noqa: E402
from app.store import Store  # noqa: E402

ok, fail = [], []


def check(name, cond, extra=""):
    (ok if cond else fail).append(name)
    print(("  PASS " if cond else "  FAIL ") + name + ((" | " + str(extra)) if extra and not cond else ""))


BASE = """[剧集]：某剧 (2026)
{EP}
4K WEB-DL
文件：8 个 ｜ 大小：10 GB

📂 分类：国产剧
🎭 类型：剧情
🍿 TMDB ID：123456
📝 简介：{DESC}"""

print("=== 1. 简介里出现「完结」不能判成完结消息 ===")
p = parser.parse(BASE.format(EP="S01E01-E08", DESC="本剧讲述主角在完结篇之后的故事"))
check("简介含完结 -> 热更", p and p["state"] == "热更", p and p["state"])

p = parser.parse(BASE.format(EP="S01E01-E08 · 完结", DESC="普通简介"))
check("明确 · 完结 -> 完结", p and p["state"] == "完结", p and p["state"])

p = parser.parse(BASE.format(EP="S01E01-E08", DESC="完结"))
check("简介只有完结二字也不误判", p and p["state"] == "热更", p and p["state"])

print("=== 2. 纪录片不会被兜底成电影 ===")
p = parser.parse("""[纪录片]：一部片 (2026)
4K WEB-DL
文件：1 个 ｜ 大小：5 GB

🍿 TMDB ID：999""")
check("纪录片分类保留", p and p["category"] == "纪录片", p and p["category"])

print("=== 3. UTF-16 偏移切片（emoji 占两位）===")
text = "🔗 疾风劲草 (2026) {tmdb-300451} 完结 8.79G"
full = _u16_slice(text, 0, len(text.encode("utf-16-le")) // 2)
check("整行切片含 tmdb", "tmdb-300451" in full, full)
check("emoji 后偏移正确", _u16_slice(text, 2, 4) == " 疾风劲", repr(_u16_slice(text, 2, 4)))
check("越过末尾不抛异常", _u16_slice(text, 0, 9999).startswith("🔗"))

print("=== 4. 兜底链接正则不吃中文标点 ===")
import re  # noqa: E402
URL_RE = re.compile(r"https?://[^\s\"'<>，。！？；：、（）【】「」]*115"
                    r"[^\s\"'<>，。！？；：、（）【】「」]*")
m = URL_RE.search("115视频分享（永久有效）\nhttps://115cdn.com/s/swllx8r33xj?password=emcx")
check("取到链接本身", m and m.group(0) == "https://115cdn.com/s/swllx8r33xj?password=emcx",
      m and m.group(0))
m2 = URL_RE.search("链接https://115cdn.com/s/abc，请勿转发")
check("不吞中文逗号", m2 and m2.group(0) == "https://115cdn.com/s/abc", m2 and m2.group(0))

print("=== 5. CD2 删除的防御 ===")
c = Cd2Client(addr="127.0.0.1:1", token="")
check("空列表不发起请求", c.delete([])[1] == "no paths", c.delete([]))
check("无 token 时不就绪", c.ready is False and "未就绪" in c.delete(["/x"])[1], c.delete(["/x"]))

print("=== 分享链接解析 ===")
from app.sharecheck import parse_share
c1, p1 = parse_share("https://115cdn.com/s/swlqzfn33xj?password=m078")
check("取到 share_code", c1 == "swlqzfn33xj", c1)
check("取到密码", p1 == "m078", p1)
c2, p2 = parse_share("https://115cdn.com/s/abc")
check("无密码链接", c2 == "abc" and p2 == "", (c2, p2))
c3, p3 = parse_share("not a url")
check("非法链接返回 None", c3 is None, c3)

print("=== 清理保护：推送未完成 / 源目录近期变动 ===")
import shutil as _sh
tmp3 = tempfile.mkdtemp()
root3 = os.path.join(tmp3, "Emby")
d3 = os.path.join(root3, "正在热更", "国产剧", "测试剧 (2026) {tmdb-999}")
os.makedirs(d3)
open(os.path.join(d3, "ep1.mkv"), "w").write("x")
cfg3 = settings.load(os.path.join(os.path.dirname(__file__), "..", "config.example.yaml"))
cfg3["library"]["root"] = root3
pending_dir = os.path.join(tmp3, "自动推送")
os.makedirs(os.path.join(pending_dir, "测试剧 (2026) {tmdb-999} (DoVi)"))
cfg3["cleanup"].update({"allow_prefix": root3, "enabled": True, "dry_run": False,
                        "auto": True, "require_complete": False, "backend": "fuse",
                        "pending_dirs": [pending_dir], "quiet_minutes": 20, "max_per_run": 5})
st3 = Store(os.path.join(tmp3, "s3.db"))
st3.replace_library([{"path": d3, "tmdb_id": 999, "title": "测试剧", "year": 2026,
                      "category": "国产剧", "is_hot": 1, "mtime": time.time()}])
st3.touch_item(999, state="archived", title="测试剧", category="国产剧")
from app.pipeline import Pipeline as _P
class _Fake:
    def tv(self, *a, **k): return {}
    def judge_finished(self, *a, **k): return False, "", {}
class _NoEmby:
    def episode_stat(self, *a, **k): return None
class _Cl:
    dry_run = False
    enabled = True
    def plan(self, paths):
        return [{"path": p, "size": "0B"} for p in paths], []
p3 = _P(cfg3, st3, _Fake(), None, _Cl())
p3.emby = _NoEmby()
plan = p3.cleanup_plan([999])
reasons = [x.get("reason") for x in plan["rejected"]]
check("上游未推完时拒绝删除", plan["accepted"] == [] and "pending_archive" in reasons, reasons)

# 清掉 pending 后，源目录刚变动仍应被拦
_sh.rmtree(os.path.join(pending_dir, "测试剧 (2026) {tmdb-999} (DoVi)"))
plan2 = p3.cleanup_plan([999])
reasons2 = [x.get("reason") for x in plan2["rejected"]]
check("源目录近期变动拒绝删除", plan2["accepted"] == [] and "recent_change" in reasons2, reasons2)

# 把文件时间调老，不再被拦（会进 accepted）
old = time.time() - 3600
os.utime(os.path.join(d3, "ep1.mkv"), (old, old))
os.utime(d3, (old, old))
plan3 = p3.cleanup_plan([999])
check("两项都满足后允许删除", len(plan3["accepted"]) == 1, plan3["rejected"])

print("\n结果：通过 %d，失败 %d" % (len(ok), len(fail)))
if fail:
    print("失败项：", fail)
    sys.exit(1)
