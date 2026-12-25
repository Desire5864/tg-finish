package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var reDirName = regexp.MustCompile(`^(.+?)\s*\((\d{4})\)\s*\{tmdb-(\d+)\}$`)

var videoExt = map[string]bool{
	".mkv": true, ".mp4": true, ".ts": true, ".m2ts": true, ".avi": true,
	".rmvb": true, ".mov": true, ".iso": true, ".wmv": true,
}

const maxDepth = 4

type DirInfo struct {
	Title  string
	Year   int64
	TmdbID int64
}

func parseDirName(name string) *DirInfo {
	m := reDirName.FindStringSubmatch(name)
	if m == nil {
		return nil
	}
	y, _ := strconv.ParseInt(m[2], 10, 64)
	id, _ := strconv.ParseInt(m[3], 10, 64)
	return &DirInfo{Title: strings.TrimSpace(m[1]), Year: y, TmdbID: id}
}

type LibraryRow struct {
	Path     string  `json:"path"`
	TmdbID   int64   `json:"tmdb_id"`
	Title    string  `json:"title"`
	Year     int64   `json:"year"`
	Category string  `json:"category"`
	IsHot    int     `json:"is_hot"`
	Mtime    float64 `json:"mtime"`
}

func scanLibrary(root, hotDir string) ([]LibraryRow, error) {
	rows := []LibraryRow{}
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		// 根目录不可见（CD2 重挂载/挂载失效）绝不能当成「库为空」返回，否则会清空旧索引
		return nil, fmt.Errorf("库根目录不存在: %s (%v)", abs, err)
	}
	if _, err := os.ReadDir(abs); err != nil {
		return nil, fmt.Errorf("库根目录不可读: %s (%v)", abs, err)
	}
	var walkErr error
	var walk func(path string, depth int)
	walk = func(path string, depth int) {
		if depth > maxDepth {
			return
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			walkErr = fmt.Errorf("读取失败 %s: %w", path, err)
			log.Printf("WARN library | %v", walkErr)
			return
		}
		for _, e := range entries {
			// 不跟随符号链接（与 Python is_dir(follow_symlinks=False) 一致）
			if e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
				continue
			}
			full := filepath.Join(path, e.Name())
			if info := parseDirName(e.Name()); info != nil {
				rel, _ := filepath.Rel(abs, full)
				rel = strings.ReplaceAll(rel, "\\", "/")
				top := strings.Split(rel, "/")[0]
				isHot := 0
				for _, seg := range strings.Split(rel, "/") {
					if seg == hotDir {
						isHot = 1
						break
					}
				}
				mt := 0.0
				if fi, err := e.Info(); err == nil {
					mt = float64(fi.ModTime().UnixNano()) / 1e9
				}
				rows = append(rows, LibraryRow{
					Path: full, TmdbID: info.TmdbID, Title: info.Title,
					Year: info.Year, Category: top, IsHot: isHot, Mtime: mt,
				})
			} else {
				walk(full, depth+1)
			}
		}
	}
	walk(abs, 0)
	if walkErr != nil {
		// 子目录读取失败时返回错误，禁止用不完整扫描结果覆盖旧索引
		return nil, walkErr
	}
	return rows, nil
}

var reEpFile = regexp.MustCompile(`[Ss](\d{1,2})[Ee](\d{1,4})`)

// countEpisodes 统计目录下视频文件与 SxxExx 去重集数。
func countEpisodes(folder string) map[string]int {
	nFiles := 0
	eps := map[string]bool{}
	err := filepath.WalkDir(folder, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if !videoExt[ext] {
			return nil
		}
		nFiles++
		if m := reEpFile.FindStringSubmatch(d.Name()); m != nil {
			eps[m[1]+"x"+m[2]] = true
		}
		return nil
	})
	if err != nil {
		log.Printf("WARN library | 统计集数失败 %s: %v", folder, err)
	}
	n := nFiles
	if len(eps) > 0 {
		n = len(eps)
	}
	return map[string]int{"files": nFiles, "episodes": n}
}

// targetPath 频道分类 -> 目标子目录。category_map 未映射分类返回 ""。
func targetPath(root, category string, categoryMap map[string]string, title string, year int64, tmdbID int64) string {
	sub, ok := categoryMap[category]
	if !ok || sub == "" {
		return ""
	}
	safeTitle := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(title, "/", "／"), "\\", "＼"))
	if safeTitle == "" {
		safeTitle = "unknown"
	}
	name := safeTitle + " (" + strconv.FormatInt(year, 10) + ") {tmdb-" + strconv.FormatInt(tmdbID, 10) + "}"
	return filepath.Join(root, filepath.FromSlash(sub), name)
}
