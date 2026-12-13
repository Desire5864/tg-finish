"""转存适配层：调用 NanShare 面板 API。

接口来源：面板前端 chunk（2026-12-13 从 /assets/discover-*.js 提取，非猜测）
  POST /api/session/login            {username,password}            -> data.token
  GET  /api/netdisks/115/folders     ?config_name=115&cid=<cid>     -> data.folders[{cid,name,is_dir}]
  POST /api/netdisks/115/folders/create {config_name,parent_cid,folder_name}
  POST /api/discover/tg/transfer     {share_link,target_cid}       -> 把 115 分享转存到指定目录
  POST /api/strm/share/submit        {content,enable_reshare,path_index}  -> 分享 STRM（再分享）

安全：默认 dry_run，只有 transfer.enabled=true 且 dry_run=false 才会真正写入网盘。
"""
import json
import logging
import os
import urllib.error
import urllib.parse
import urllib.request

log = logging.getLogger("transfer")


class TransferResult:
    def __init__(self, ok, code, detail="", raw=None):
        self.ok = ok
        self.code = code
        self.detail = detail
        self.raw = raw

    def __repr__(self):
        return "TransferResult(ok=%s, code=%s, detail=%s)" % (self.ok, self.code, self.detail)


class NullAdapter:
    name = "none"

    def transfer_share(self, link, password, target_rel):
        return TransferResult(False, "not_configured", "转存适配器未配置")


class NanShareAdapter:
    name = "nanshare"

    def __init__(self, cfg):
        self.base = (cfg.get("nanshare_base") or "http://127.0.0.1:8115").rstrip("/")
        self.user = cfg.get("nanshare_user") or os.environ.get("NS_USER", "")
        self.password = cfg.get("nanshare_pass") or os.environ.get("NS_PASS", "")
        self.pan_config = cfg.get("nanshare_pan_config") or "115"
        self.strategy = (cfg.get("strategy") or "reshare").lower()
        self.folder_map = cfg.get("share_folder_map") or {}
        self._folders = None
        self.timeout = int(cfg.get("timeout", 30))
        self.token = None

    # ---------- HTTP ----------
    def _request(self, method, path, body=None, params=None):
        url = self.base + path
        if params:
            url += "?" + urllib.parse.urlencode(params)
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(url, data=data, method=method,
                                     headers={"Content-Type": "application/json"})
        if self.token:
            req.add_header("Authorization", "Bearer " + self.token)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as r:
                return json.loads(r.read().decode("utf-8", "replace"))
        except urllib.error.HTTPError as e:
            # token 过期（面板重启/换密码）时自动重登一次，否则之后所有转存都会 401
            if e.code in (401, 403) and getattr(self, "_can_relogin", True) and self.user:
                self._can_relogin = False
                try:
                    if self.login():
                        return self._request(method, path, body, params)
                finally:
                    self._can_relogin = True
            raise

    def login(self):
        if not (self.user and self.password):
            return False
        try:
            d = self._request("POST", "/api/session/login",
                              {"username": self.user, "password": self.password})
            tok = (d.get("data") or {}).get("token")
            if tok:
                self.token = tok
                return True
            log.warning("NanShare 登录无 token: %s", str(d)[:200])
        except Exception as e:
            log.warning("NanShare 登录失败: %r", e)
        return False

    # ---------- 目录 ----------
    def list_folders(self, cid="0"):
        d = self._request("GET", "/api/netdisks/115/folders",
                          params={"config_name": self.pan_config, "cid": cid})
        data = d.get("data") or {}
        folders = data.get("folders") if isinstance(data, dict) else data
        return folders or []

    def ensure_path(self, segments):
        """逐级查找目录，不存在则创建；返回 cid。"""
        cid = "0"
        for seg in segments:
            seg = (seg or "").strip()
            if not seg:
                continue
            hit = None
            for f in self.list_folders(cid):
                if (f.get("name") or "") == seg and f.get("is_dir", True):
                    hit = f
                    break
            if hit:
                cid = str(hit["cid"])
                continue
            d = self._request("POST", "/api/netdisks/115/folders/create",
                              {"config_name": self.pan_config, "parent_cid": cid, "folder_name": seg})
            new_cid = ((d.get("data") or {}) if isinstance(d.get("data"), dict) else {}).get("cid")
            if not new_cid:
                raise RuntimeError("创建目录失败 %s: %s" % (seg, str(d)[:200]))
            cid = str(new_cid)
            log.info("已创建目录 %s (cid=%s)", seg, cid)
        return cid

    # ---------- 转存 ----------
    def transfer_share(self, link, password, target_rel):
        if not self.token and not self.login():
            return TransferResult(False, "auth_failed", "NanShare 登录失败")
        segments = [s for s in str(target_rel).replace("\\", "/").split("/") if s]
        try:
            cid = self.ensure_path(segments)
        except Exception as e:
            return TransferResult(False, "folder_error", repr(e))
        try:
            d = self._request("POST", "/api/discover/tg/transfer",
                              {"share_link": link, "target_cid": cid})
        except Exception as e:
            return TransferResult(False, "http_error", repr(e))
        ok = bool(d.get("success", d.get("ok", False)))
        return TransferResult(ok, "ok" if ok else "rejected",
                              str(d.get("message") or "")[:300], d)

    def share_folders(self):
        """缓存 /api/strm/share/config 里的输出目录列表（索引即 path_index）。"""
        if self._folders is not None:
            return self._folders
        if not self.token and not self.login():
            self._folders = []
            return self._folders
        try:
            d = self._request("GET", "/api/strm/share/config")
            data = d.get("data") or d
            self._folders = data.get("strm_folders") or []
        except Exception as e:
            log.warning("读取分享 STRM 目录失败: %r", e)
            self._folders = []
        return self._folders

    def resolve_share_index(self, category):
        """分类 -> path_index（按目录名匹配，索引随面板配置变化也安全）。"""
        target_name = self.folder_map.get(category)
        if not target_name:
            return None, "分类 %s 未配置分享目录映射" % category
        for i, f in enumerate(self.share_folders()):
            if (f.get("name") or "").strip() == target_name:
                return i, "%s -> %s" % (category, f.get("path") or target_name)
        return None, "NanShare 分享目录里找不到「%s」" % target_name

    def submit_share_strm(self, link, reshare=True, path_index=0):
        """分享 STRM（enable_reshare=True 时由 NanShare 完成「转存再分享」）。参数语义未实测。"""
        if not self.token and not self.login():
            return TransferResult(False, "auth_failed", "NanShare 登录失败")
        try:
            d = self._request("POST", "/api/strm/share/submit",
                              {"content": link, "enable_reshare": bool(reshare),
                               "path_index": int(path_index)})
        except Exception as e:
            return TransferResult(False, "http_error", repr(e))
        ok = bool(d.get("success", d.get("ok", False)))
        return TransferResult(ok, "ok" if ok else "rejected", str(d.get("message") or "")[:300], d)


def build(cfg):
    mode = (cfg.get("mode") or "none").lower()
    if mode == "nanshare":
        return NanShareAdapter(cfg)
    return NullAdapter()
