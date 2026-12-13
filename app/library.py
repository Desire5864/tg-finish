"""本地媒体库（115 CD2 挂载）扫描与集数统计。"""
import logging
import os
import re

log = logging.getLogger("library")

RE_DIR = re.compile(r"^(?P<title>.+?)\s*\((?P<year>\d{4})\)\s*\{tmdb-(?P<tmdb>\d+)\}$")
VIDEO_EXT = {".mkv", ".mp4", ".ts", ".m2ts", ".avi", ".rmvb", ".mov", ".iso", ".wmv"}
MAX_DEPTH = 4


def parse_dir_name(name):
    m = RE_DIR.match(name)
    if not m:
        return None
    return {"title": m.group("title").strip(), "year": int(m.group("year")),
            "tmdb_id": int(m.group("tmdb"))}


def scan(root, hot_dir="正在热更"):
    """返回 [{'path','tmdb_id','title','year','category','is_hot','mtime'}]。"""
    rows = []
    root = os.path.abspath(root)
    if not os.path.isdir(root):
        log.warning("库根目录不存在: %s", root)
        return rows

    def walk(path, depth):
        if depth > MAX_DEPTH:
            return
        try:
            entries = list(os.scandir(path))
        except OSError as e:
            log.warning("读取失败 %s: %s", path, e)
            return
        for e in entries:
            if not e.is_dir(follow_symlinks=False):
                continue
            info = parse_dir_name(e.name)
            if info:
                rel = os.path.relpath(e.path, root).replace("\\", "/")
                top = rel.split("/")[0]
                rows.append({
                    "path": e.path,
                    "tmdb_id": info["tmdb_id"],
                    "title": info["title"],
                    "year": info["year"],
                    "category": top,
                    "is_hot": 1 if hot_dir in rel.split("/") else 0,
                    "mtime": e.stat().st_mtime,
                })
            else:
                walk(e.path, depth + 1)

    walk(root, 0)
    return rows


def count_episodes(folder):
    """统计目录下视频文件与 SxxExx 去重集数。"""
    n_files, eps = 0, set()
    try:
        for dirpath, _dirs, files in os.walk(folder):
            for f in files:
                ext = os.path.splitext(f)[1].lower()
                if ext not in VIDEO_EXT:
                    continue
                n_files += 1
                m = re.search(r"[Ss](\d{1,2})[Ee](\d{1,4})", f)
                if m:
                    eps.add((int(m.group(1)), int(m.group(2))))
    except OSError as e:
        log.warning("统计集数失败 %s: %s", folder, e)
    return {"files": n_files, "episodes": len(eps) if eps else n_files}


def map_category(category, category_map, root):
    """频道分类 -> 目标子目录（相对 root）。"""
    if category in category_map:
        return category_map[category]
    return None


def target_path(root, category, category_map, title, year, tmdb_id):
    sub = map_category(category, category_map, root)
    if not sub:
        return None
    # 标题里若带 / 或 \ 会被当成路径分隔符，导致多建一层目录
    safe_title = str(title).replace("/", "／").replace("\\", "＼").strip() or "unknown"
    name = "%s (%d) {tmdb-%d}" % (safe_title, year, tmdb_id)
    return os.path.join(root, sub.replace("/", os.sep), name)
