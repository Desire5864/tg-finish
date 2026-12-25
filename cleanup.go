package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

func dirSize(path string, limitFiles int) (int64, int) {
	var total int64
	files := 0
	filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		files++
		if files > limitFiles {
			return filepath.SkipAll
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total, files
}

func humanSize(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "KB", "MB", "GB", "TB"} {
		if f < 1024 {
			return fmt.Sprintf("%.2f%s", f, u)
		}
		f /= 1024
	}
	return fmt.Sprintf("%.2fPB", f)
}

type Cleaner struct {
	cfg        CleanupConfig
	isMediaDir func(string) bool
	prefix     string
	prefixOK   bool
	dryRun     bool
	enabled    bool
	maxPerRun  int
	strmRoots  []string
	backend    string
	cd2Prefix  string
	cd2        *Cd2Client
}

func NewCleaner(cfg CleanupConfig, isMediaDir func(string) bool) *Cleaner {
	c := &Cleaner{
		cfg: cfg, isMediaDir: isMediaDir,
		dryRun: cfg.DryRun, enabled: cfg.Enabled, maxPerRun: cfg.MaxPerRun,
		backend: strings.ToLower(cfg.Backend), cd2Prefix: cfg.CD2PathPrefix,
	}
	if c.maxPerRun <= 0 {
		c.maxPerRun = 10
	}
	if strings.TrimSpace(cfg.AllowPrefix) != "" {
		c.prefixOK = true
		if rp, err := filepath.EvalSymlinks(cfg.AllowPrefix); err == nil {
			c.prefix = rp
		} else {
			c.prefix, _ = filepath.Abs(cfg.AllowPrefix)
		}
	}
	for _, r := range cfg.StrmRoots {
		if rp, err := filepath.EvalSymlinks(r); err == nil {
			c.strmRoots = append(c.strmRoots, rp)
		} else {
			abs, _ := filepath.Abs(r)
			c.strmRoots = append(c.strmRoots, abs)
		}
	}
	if c.backend == "" {
		c.backend = "cd2" // 空配置绝不回退到永久删除的 fuse
	}
	if c.backend == "cd2" {
		c.cd2 = NewCd2Client()
	}
	return c
}

func realPath(p string) string {
	if rp, err := filepath.EvalSymlinks(p); err == nil {
		return rp
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func (c *Cleaner) allowed(path string) (bool, string) {
	if !c.prefixOK {
		return false, "no_allow_prefix"
	}
	rp := realPath(path)
	sep := string(os.PathSeparator)
	if !strings.HasPrefix(rp, c.prefix+sep) {
		return false, "out_of_prefix"
	}
	if !c.isMediaDir(rp) {
		return false, "not_media_dir"
	}
	if fi, err := os.Stat(rp); err != nil || !fi.IsDir() {
		return false, "not_dir"
	}
	return true, "ok"
}

// strmTargets 实体目录 -> 对应的 strm 目录，仅用于清理计划提示。
func (c *Cleaner) strmTargets(mediaPath string) []string {
	if !c.prefixOK {
		return nil
	}
	rp := realPath(mediaPath)
	rel, err := filepath.Rel(c.prefix, rp)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil
	}
	out := []string{}
	for _, root := range c.strmRoots {
		p := filepath.Join(root, rel)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

func (c *Cleaner) Plan(paths []string) ([]map[string]any, []map[string]any) {
	accepted := []map[string]any{}
	rejected := []map[string]any{}
	limit := c.maxPerRun * 3
	if len(paths) > limit {
		paths = paths[:limit]
	}
	for _, p := range paths {
		ok, why := c.allowed(p)
		if !ok {
			rejected = append(rejected, map[string]any{"path": p, "reason": why})
			continue
		}
		size, files := dirSize(p, 20000)
		item := map[string]any{"path": p, "bytes": size, "size": humanSize(size), "files": files}
		if st := c.strmTargets(p); len(st) > 0 {
			var ssize int64
			for _, x := range st {
				s, _ := dirSize(x, 20000)
				ssize += s
			}
			item["strm_paths"] = st
			item["strm_bytes"] = ssize
			item["strm_size"] = humanSize(ssize)
		}
		accepted = append(accepted, item)
		if len(accepted) >= c.maxPerRun {
			break
		}
	}
	return accepted, rejected
}

func cloneItem(item map[string]any, k string, v any) map[string]any {
	out := make(map[string]any, len(item)+1)
	for kk, vv := range item {
		out[kk] = vv
	}
	out[k] = v
	return out
}

func (c *Cleaner) Execute(planItems []map[string]any) []map[string]any {
	if !c.enabled {
		out := make([]map[string]any, 0, len(planItems))
		for _, item := range planItems {
			out = append(out, cloneItem(item, "result", "disabled"))
		}
		return out
	}
	if c.dryRun {
		out := make([]map[string]any, 0, len(planItems))
		for _, item := range planItems {
			out = append(out, cloneItem(item, "result", "dry_run"))
		}
		return out
	}
	out := []map[string]any{}
	for _, item := range planItems {
		path := asStr(item["path"])
		ok, why := c.allowed(path)
		if !ok {
			out = append(out, cloneItem(item, "result", "rejected:"+why))
			continue
		}
		switch c.backend {
		case "cd2":
			if c.cd2 == nil || !c.cd2.Ready() {
				out = append(out, cloneItem(item, "result", "failed:cd2_not_ready"))
				log.Printf("WARN cleanup | CD2 未就绪，跳过删除（不退回永久删除）: %s", path)
				continue
			}
			cpath := path
			if prefix := strings.TrimRight(c.cd2Prefix, "/"); prefix != "" && (cpath == prefix || strings.HasPrefix(cpath, prefix+"/")) {
				cpath = strings.TrimPrefix(cpath, prefix)
				if cpath == "" {
					cpath = "/"
				}
			}
			okc, detail := c.cd2.Delete([]string{cpath})
			if !okc {
				out = append(out, cloneItem(item, "result", "failed:cd2:"+truncate(detail, 80)))
				log.Printf("WARN cleanup | CD2 删除失败，保留源文件 %s: %s", cpath, detail)
				continue
			}
			it := cloneItem(item, "result", "deleted")
			it["removed"] = []string{"entity:cd2"}
			out = append(out, it)
			log.Printf("INFO cleanup | 已删除 %s (%v) 连带 [entity:cd2]", path, item["size"])
		case "fuse":
			// 仅允许显式配置 backend: fuse 时才使用永久删除
			if err := os.RemoveAll(path); err != nil {
				out = append(out, cloneItem(item, "result", "failed:"+truncate(err.Error(), 120)))
				continue
			}
			it := cloneItem(item, "result", "deleted")
			it["removed"] = []string{"entity"}
			out = append(out, it)
			log.Printf("INFO cleanup | 已删除 %s (%v) 连带 [entity]", path, item["size"])
		default:
			out = append(out, cloneItem(item, "result", "failed:unsupported_backend"))
			log.Printf("WARN cleanup | 未知 backend=%q，拒绝删除 %s", c.backend, path)
		}
	}
	return out
}
