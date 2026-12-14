"""源目录清理（默认只出清单，不删除）。

安全约束：
1. 真实路径必须位于 allow_prefix 之下，且不等于 allow_prefix；
2. 目录名必须是「名称 (年份) {tmdb-ID}」形态；
3. 单次最多 max_per_run 个；
4. dry_run=true 时只统计并返回清单，不做任何写操作。
"""
import logging
import os
import shutil

log = logging.getLogger("cleanup")


def _dir_size(path, limit_files=20000):
    total, files = 0, 0
    try:
        for dirpath, _d, fs in os.walk(path):
            for f in fs:
                files += 1
                if files > limit_files:
                    return total, files
                try:
                    total += os.path.getsize(os.path.join(dirpath, f))
                except OSError:
                    pass
    except OSError as e:
        log.warning("统计失败 %s: %s", path, e)
    return total, files


def human(n):
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if n < 1024:
            return "%.2f%s" % (n, unit)
        n /= 1024.0
    return "%.2fPB" % n


class Cleaner:
    def __init__(self, cfg, is_media_dir):
        self.cfg = cfg
        self.is_media_dir = is_media_dir
        raw_prefix = (cfg.get("allow_prefix") or "").strip()
        # 注意：realpath("") 会返回当前工作目录，若直接用会让前缀校验失效。
        # 所以先保留原始值，为空时整条清理链直接拒绝。
        self.prefix = os.path.realpath(raw_prefix) if raw_prefix else ""
        self.prefix_ok = bool(raw_prefix)
        self.dry_run = bool(cfg.get("dry_run", True))
        self.enabled = bool(cfg.get("enabled", False))
        self.max_per_run = int(cfg.get("max_per_run", 10))
        self.strm_roots = [os.path.realpath(x) for x in (cfg.get("strm_roots") or [])]
        self.backend = (cfg.get("backend") or "fuse").lower()
        self.cd2_prefix = cfg.get("cd2_path_prefix") or ""
        self.cd2 = None
        if self.backend == "cd2":
            from .cd2 import Cd2Client
            self.cd2 = Cd2Client()

    def allowed(self, path):
        if not self.prefix_ok:
            return False, "no_allow_prefix"      # 配置缺失：一律不删
        rp = os.path.realpath(path)
        if not rp.startswith(self.prefix + os.sep):
            return False, "out_of_prefix"
        if not self.is_media_dir(rp):
            return False, "not_media_dir"
        if not os.path.isdir(rp):
            return False, "not_dir"
        return True, "ok"

    def strm_targets(self, media_path):
        """实体目录 -> 对应的 strm 目录（按相对 allow_prefix 的路径映射到 strm_roots）。"""
        if not self.prefix_ok:
            return []
        rel = os.path.relpath(os.path.realpath(media_path), self.prefix)
        if rel.startswith(".."):
            return []
        out = []
        for root in self.strm_roots:
            p = os.path.join(root, rel)
            if os.path.isdir(p):
                out.append(p)
        return out

    def plan(self, paths):
        """返回 (可删清单, 拒绝清单)。dry_run 下只统计不删。"""
        accepted, rejected = [], []
        for p in paths[: self.max_per_run * 3]:
            ok, why = self.allowed(p)
            if not ok:
                rejected.append({"path": p, "reason": why})
                continue
            size, files = _dir_size(p)
            item = {"path": p, "bytes": size, "size": human(size), "files": files}
            st = self.strm_targets(p)
            if st:
                ssize = sum(_dir_size(x)[0] for x in st)
                item["strm_paths"] = st
                item["strm_bytes"] = ssize
                item["strm_size"] = human(ssize)
            accepted.append(item)
            if len(accepted) >= self.max_per_run:
                break
        return accepted, rejected

    def execute(self, plan_items):
        if not self.enabled:
            return [dict(item, result="disabled") for item in plan_items]
        if self.dry_run:
            return [dict(item, result="dry_run") for item in plan_items]
        out = []
        for item in plan_items:
            ok, why = self.allowed(item["path"])
            if not ok:
                out.append(dict(item, result="rejected:" + why))
                continue
            try:
                if self.backend == "cd2":
                    if self.cd2 is None or not self.cd2.ready:
                        # 不允许悄悄退回 shutil：FUSE 删除是永久删，与「进回收站可恢复」冲突
                        out.append(dict(item, result="failed:cd2_not_ready"))
                        log.warning("CD2 未就绪，跳过删除（不退回永久删除）: %s", item["path"])
                        continue
                    cpath = item["path"]
                    if self.cd2_prefix and cpath.startswith(self.cd2_prefix):
                        cpath = cpath[len(self.cd2_prefix):] or "/"
                    okc, detail = self.cd2.delete([cpath])
                    if not okc:
                        # 同样不回退：失败就留着，等下次或人工处理
                        out.append(dict(item, result="failed:cd2:" + str(detail)[:80]))
                        log.warning("CD2 删除失败，保留源文件 %s: %s", cpath, detail)
                        continue
                    removed = ["entity:cd2"]
                else:
                    shutil.rmtree(item["path"])
                    removed = ["entity"]
                for sp in item.get("strm_paths") or []:
                    try:
                        shutil.rmtree(sp)
                        removed.append("strm:" + sp)
                    except OSError as e:
                        removed.append("strm_failed:" + str(e)[:60])
                out.append(dict(item, result="deleted", removed=removed))
                log.info("已删除 %s (%s) 连带 %s", item["path"], item["size"], removed)
            except OSError as e:
                out.append(dict(item, result="failed:" + str(e)[:120]))
        return out
