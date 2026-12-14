"""第二轮逐句审查后的回归断言：解析误判、entity 偏移、CD2 防御。"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from app import parser  # noqa: E402
from app.cd2 import Cd2Client  # noqa: E402
from app.linkbot import _u16_slice  # noqa: E402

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

print("\n结果：通过 %d，失败 %d" % (len(ok), len(fail)))
if fail:
    print("失败项：", fail)
    sys.exit(1)
