"""频道消息解析。

实测样本（爱影热更频道，2026-12）：

    🎥 国产剧: 狂徒 (2026) {tmdb-331281}
    完结 S01 2160p WEB-DL H265 DDP.2.0 国语 中字
    📦 体 积: 11.57G
    ⭐ 评 分: 0

    🎥 综艺: 现在就出发 (2023) {tmdb-231620} S04E20
    热更 2160p WEB-DL H265 DDP.2.0
    📦 体 积: 4.44G
    ⭐ 评 分: 6.7
"""
import re

RE_TITLE = re.compile(
    r"^(?P<cat>[^\s:：]+)\s*[:：]\s*(?P<title>.+?)\s*\((?P<year>\d{4})\)\s*\{tmdb-(?P<tmdb>\d+)\}"
    r"(?:\s*S(?P<season>\d{1,3})(?:E(?P<episode>\d{1,4}))?)?"
)
RE_STATE = re.compile(r"^(?P<state>完结|热更|全集|全\d+集|更新至)\s*(?P<spec>.*)$")
RE_SIZE = re.compile(r"体\s*积\**\s*[:：]\s*(?P<size>[\d.]+\s*[KMGT]B?)", re.I)
RE_SCORE = re.compile(r"评\s*分\**\s*[:：]\s*(?P<score>\d+(?:\.\d+)?)")

# ---- 剧迷 Gimy 格式 ----
#  [剧集]：一支叫西班牙的球队：世界冠军 (2026)
#  S01E01-E04 · 完结
#  4K Amazon WEB-DL EAC3 5.1
#  文件：4 个 ｜ 大小：17.61 GB
#  ...
#  📂 分类：纪录片
#  🍿 TMDB ID：345397
RE_GIMY_TITLE = re.compile(
    r"^\[(?P<kind>[^\]]{1,6})\]\s*[:：]\s*(?P<title>.+?)\s*\((?P<year>\d{4})\)\s*$"
)
RE_GIMY_EP = re.compile(r"^S(?P<season>\d{1,3})(?:E(?P<ep>\d{1,4})(?:-E?(?P<ep2>\d{1,4}))?).*$")
RE_GIMY_CAT = re.compile(r"分\s*类\s*[:：]\s*(?P<v>.+)$", re.M)
RE_GIMY_TMDB = re.compile(r"TMDB\s*ID\s*[:：]\s*(?P<v>\d+)", re.I)
RE_GIMY_GENRE = re.compile(r"类\s*型\s*[:：]\s*(?P<v>.+)$", re.M)
RE_GIMY_SIZE = re.compile(r"大\s*小\s*[:：]\s*(?P<v>[\d.]+\s*[KMGT]B)", re.I | re.M)
RE_GIMY_FILES = re.compile(r"文\s*件\s*[:：]\s*(?P<v>\d+)\s*个")
RE_GIMY_SCORE = re.compile(r"评\s*分\s*[:：]\s*(?P<v>\d+(?:\.\d+)?)", re.M)

EMOJI_PREFIX = "🎥📺🎬🎞️🍿 "


# 规格串拆分（实测样本：4K WEB-DL HQ HDR10 60fps / 1080P CR WEB-DL / 4K MAX WEB-DL DV.HDR10 …）
_RE_RES = re.compile(r"^(4K|2160P|1080P|720P|480P)$", re.I)
_RE_FPS = re.compile(r"^(\d{2,3})FPS$", re.I)
_RE_HDR = re.compile(r"^(HDR10\+?|HDR|DV|DOVI|SDR|HLG)$", re.I)
_RE_SRC = re.compile(r"^(WEB-?DL|WEBRIP|BLU-?RAY|REMUX|HDTV|BDRIP|BD)$", re.I)
RE_HQ = {"HQ", "CR", "高码"}
RE_PLATFORM = {"netflix", "max", "itunes", "disney+", "friday", "amazon", "appletv",
               "hulu", "prime", "bilibili", "youku", "iqiyi"}


def split_spec(spec):
    """把规格串拆成 分辨率/来源/高码率/画质/帧率/平台/其它。

    只做确定性规则匹配，识别不了的原样进 other，不丢信息。
    """
    out = {"res": "", "src": "", "hq": "", "hdr": "", "fps": "",
           "platform": "", "other": []}
    hdrs = []
    for tok in re.split(r"\s+", (spec or "").strip()):
        if not tok:
            continue
        # 只有 DV.HDR10 这种「字母词.字母词」才拆；5.1 之类不能拆
        parts = (tok.split(".") if re.match(r"^[A-Za-z][A-Za-z0-9+]*(\.[A-Za-z][A-Za-z0-9+]*)+$", tok)
                 else [tok])
        for piece in parts:
            if not piece:
                continue
            if not out["res"] and _RE_RES.match(piece):
                out["res"] = piece.upper().replace("2160P", "4K")
            elif not out["fps"] and _RE_FPS.match(piece):
                out["fps"] = piece.lower()
            elif _RE_HDR.match(piece) and piece.upper() not in hdrs:
                hdrs.append(piece.upper())
            elif not out["src"] and _RE_SRC.match(piece):
                out["src"] = piece.upper().replace("WEBRIP", "WEBRip")
            elif not out["hq"] and piece.upper() in RE_HQ:
                out["hq"] = piece.upper()
            elif not out["platform"] and piece.lower() in RE_PLATFORM:
                out["platform"] = piece
            else:
                out["other"].append(piece)
    out["hdr"] = "+".join(hdrs)
    return out


def _clean(s):
    return (s or "").strip().strip("*").strip()


def _parse_gimy(lines, out):
    m = RE_GIMY_TITLE.match(lines[0])
    if not m:
        return None
    out["category"] = None
    out["title"] = _clean(m.group("title"))
    out["year"] = int(m.group("year"))
    kind = m.group("kind")

    # 第 2 行可能是 SxxExx · 完结，也可能是规格；规格行取两者之外的第一个
    for line in lines[1:4]:
        s = _clean(line)
        me = RE_GIMY_EP.match(s)
        if me and me.group("season"):
            out["season"] = int(me.group("season"))
            if me.group("ep"):
                out["episode"] = int(me.group("ep"))
            if me.group("ep2"):          # S01E01-E12 的 12
                out["episode_end"] = int(me.group("ep2"))
            if "完结" in s:
                out["state"] = "完结"
            continue
        if s and not s.startswith(("文件", "备注")):
            out["spec"] = s
            break

    full = "\n".join(lines)
    mc = RE_GIMY_CAT.search(full)
    if mc:
        out["category"] = _clean(mc.group("v"))
    elif kind == "纪录片":
        out["category"] = "纪录片"
    elif kind == "电影":
        out["category"] = "电影"
    mg = RE_GIMY_GENRE.search(full)
    if mg:
        out["genres"] = [x.strip() for x in re.split(r"[,，/]", mg.group("v")) if x.strip()]
    mt = RE_GIMY_TMDB.search(full)
    if mt:
        out["tmdb_id"] = int(mt.group("v"))
    ms = RE_GIMY_SIZE.search(full)
    if ms:
        out["size_text"] = ms.group("v").replace(" ", "")
    mf = RE_GIMY_FILES.search(full)
    if mf:
        out["files"] = int(mf.group("v"))
    msc = RE_GIMY_SCORE.search(full)
    if msc:
        out["score"] = msc.group("v")

    if not out["state"]:
        # 只认前 4 行里的明确标记（"· 完结" 或独占一行的 "完结"），
        # 不能全文搜索：简介里出现“完结”会被误判成完结消息
        marked = any(re.search(r"[·・]\s*完结|^完结\s*$", l) for l in lines[:4])
        out["state"] = "完结" if marked else "热更"
    return out


def parse(text):
    """返回 dict；不是可识别的资源消息时返回 None。"""
    if not text:
        return None
    out = {"category": None, "title": None, "year": None, "tmdb_id": None,
           "season": None, "episode": None, "state": None, "spec": None,
           "size_text": None, "score": None, "genres": [], "episode_end": None, "files": None,
           "raw": text[:2000]}

    lines = [l.strip() for l in text.splitlines() if l.strip()]
    if not lines:
        return None

    # 剧迷 Gimy：[剧集]：标题 (年份)
    if lines[0].startswith("["):
        return _parse_gimy(lines, out)

    head = lines[0]
    # 去掉行首 emoji / 符号
    head = head.lstrip("".join(EMOJI_PREFIX)).strip()
    m = RE_TITLE.match(head)
    if not m:
        # 兼容 emoji 与文字之间没有空格、或多空格
        head2 = re.sub(r"^[^\w\u4e00-\u9fff]+\s*", "", head)
        m = RE_TITLE.match(head2)
    if not m:
        return None

    out["category"] = _clean(m.group("cat"))
    out["title"] = _clean(m.group("title"))
    out["year"] = int(m.group("year"))
    out["tmdb_id"] = int(m.group("tmdb"))
    if m.group("season"):
        out["season"] = int(m.group("season"))
    if m.group("episode"):
        out["episode"] = int(m.group("episode"))

    # 第二行：完结/热更 + 规格；也可能紧跟在标题行尾部
    for line in lines[1:4]:
        mm = RE_STATE.match(_clean(line))
        if mm and mm.group("state"):
            out["state"] = mm.group("state")
            out["spec"] = _clean(mm.group("spec")) or None
            break

    # 状态可能在标题行末尾（标题解析已吃掉 season/episode，但“完结”不一定）
    if not out["state"]:
        tail = head.split("}", 1)[1].strip() if "}" in head else ""
        mm = RE_STATE.match(tail)
        if mm:
            out["state"] = mm.group("state")
            out["spec"] = _clean(mm.group("spec")) or None

    ms = RE_SIZE.search(text)
    if ms:
        out["size_text"] = ms.group("size").replace(" ", "")
    mc = RE_SCORE.search(text)
    if mc:
        out["score"] = mc.group("score")

    return out


def extract_link(buttons):
    """从 inline keyboard 取链接。

    返回 (kind, value)：
      ("url", "https://115cdn.com/s/xxx?password=yyyy")  -> 直接的 115 分享
      ("bot", "ayclub_bot|84433")                        -> 需要用 TG 账号向 bot 换取
    """
    if not buttons:
        return None, None
    for row in buttons:
        for b in row:
            url = getattr(b, "url", None)
            if not url:
                continue
            if "115" in url and ("/s/" in url or "share" in url):
                return "url", url
            m = re.match(r"https?://t\.me/([A-Za-z0-9_]+)\?(?:.*&)?start=([A-Za-z0-9_\-]+)", url)
            if m:
                return "bot", "%s|%s" % (m.group(1), m.group(2))
    return None, None


def normalize_link(url):
    """统一成 115 的分享短链（保留 password）。"""
    if not url:
        return url
    return url.replace("115cdn.cn", "115cdn.com")


def split_password(url):
    if not url:
        return None, None
    m = re.search(r"[?&]password=([0-9A-Za-z]+)", url)
    if m:
        return url, m.group(1)
    return url, None
