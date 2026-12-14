"""115 分享链接有效性校验。

只做一件事：请求 115 的公开分享快照接口，判断分享是否还在。

接口：``https://webapi.115.com/share/snap?share_code=<code>&receive_code=<pwd>``
- 正常：``{"state": true, "errno": 0, "data": {"shareinfo": {...}}}``
- 失效/取消/违规：``{"state": false, "error": "…", "errno": …}``

页面本身是 SPA，服务端永远返回 200 + 空壳，无法用 HTML 判断，所以走这个接口。
"""
import logging
import re
import ssl
import urllib.error
import urllib.request

log = logging.getLogger("sharecheck")

API = "https://webapi.115.com/share/snap?share_code=%s&offset=0&limit=1&receive_code=%s"
UA = ("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
      "(KHTML, like Gecko) Chrome/120.0 Safari/537.36")

_CTX = ssl.create_default_context()
_CTX.check_hostname = False
_CTX.verify_mode = ssl.CERT_NONE


def parse_share(url):
    """从分享链接里取 (share_code, password)。取不到返回 (None, None)。"""
    m = re.search(r"/s/([A-Za-z0-9_-]+)", url or "")
    if not m:
        return None, None
    pm = re.search(r"[?&]password=([A-Za-z0-9]+)", url or "")
    return m.group(1), (pm.group(1) if pm else "")


def _expire_text(ts):
    """115 的 expire_time：-1 = 长期，其余是秒级时间戳。"""
    try:
        v = int(ts)
    except (TypeError, ValueError):
        return ""
    if v < 0:
        return "长期"
    if v == 0:
        return ""
    try:
        import datetime
        return datetime.datetime.fromtimestamp(v).strftime("%Y-%m-%d")
    except Exception:
        return ""


def check(url, timeout=12):
    """返回 (state, detail, meta)。

    state: ok=有效 / gone=已失效（取消、违规、文件删除等） / unknown=网络或接口异常
    detail: 失败时的原始错误文本，成功时为分享标题
    meta: {"expire": "长期"/"2026-12-31", "vio": 0/1}   # 到期时间、是否含违规文件
    """
    meta = {"expire": "", "vio": 0}
    code, pwd = parse_share(url)
    if not code:
        return "unknown", "链接无法解析", meta
    req = urllib.request.Request(API % (code, pwd or ""),
                                 headers={"User-Agent": UA, "Referer": "https://115.com/"})
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=_CTX) as r:
            body = r.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        return "unknown", "HTTP %s" % e.code, meta
    except Exception as e:
        return "unknown", repr(e)[:120], meta

    try:
        import json
        data = json.loads(body)
    except Exception:
        return "unknown", "返回非 JSON", meta

    if data.get("state") and (data.get("errno") in (0, None)):
        info = ((data.get("data") or {}).get("shareinfo") or {})
        meta["expire"] = _expire_text(info.get("expire_time"))
        try:
            meta["vio"] = 1 if int(info.get("have_vio_file") or 0) else 0
        except (TypeError, ValueError):
            meta["vio"] = 0
        return "ok", str(info.get("share_title") or "")[:60], meta
    err = str(data.get("error") or "").strip() or ("errno=%s" % data.get("errno"))
    return "gone", err[:120], meta
