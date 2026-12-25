package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	artFreshTTL    = 7 * 24 * time.Hour // 有图元数据缓存 7 天
	artNegativeTTL = 24 * time.Hour     // 无图/失败负缓存 24 小时
)

var (
	artImageNameRe = regexp.MustCompile(`^/[A-Za-z0-9_-]{10,80}\.(jpg|png|webp)$`)
	artImageSizes  = map[string]bool{"w300": true, "w500": true, "w780": true}
	tmdbImageBase  = "https://image.tmdb.org/t/p"
)

type ArtInfo struct {
	Backdrop string `json:"backdrop"`
	Poster   string `json:"poster"`
}

func (s *Store) GetArtFresh(id int64) (ArtInfo, time.Time, bool) {
	rows := s.query("SELECT backdrop, poster, updated_at FROM tmdb_art WHERE tmdb_id=?", id)
	if len(rows) == 0 {
		return ArtInfo{}, time.Time{}, false
	}
	r := rows[0]
	ts, err := time.ParseInLocation("2006-01-02 15:04:05", asStr(r["updated_at"]), time.Local)
	if err != nil {
		ts, _ = time.Parse("2006-01-02T15:04:05Z07:00", asStr(r["updated_at"]))
	}
	return ArtInfo{Backdrop: asStr(r["backdrop"]), Poster: asStr(r["poster"])}, ts, true
}

func (s *Store) SaveArt(id int64, backdrop, poster string) {
	_ = s.exec(`INSERT INTO tmdb_art(tmdb_id, backdrop, poster, updated_at)
		VALUES(?,?,?,datetime('now','localtime'))
		ON CONFLICT(tmdb_id) DO UPDATE SET backdrop=excluded.backdrop, poster=excluded.poster, updated_at=excluded.updated_at`,
		id, backdrop, poster)
}

func (t *TMDB) artImageClient() *http.Client {
	tr := http.DefaultTransport
	if t.Client != nil && t.Client.Transport != nil {
		tr = t.Client.Transport
	}
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

func (t *TMDB) fetchOneArt(ctx context.Context, kind string, id int64) (string, string, int, error) {
	vals := url.Values{"api_key": {t.Key}, "language": {t.Lang}}
	reqURL := fmt.Sprintf("%s/%s/%d?%s", t.Base, kind, id, vals.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", "", 0, err
	}
	resp, err := t.artImageClient().Do(req)
	if err != nil {
		return "", "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return "", "", resp.StatusCode, fmt.Errorf("tmdb %s/%d HTTP %d", kind, id, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", "", resp.StatusCode, err
	}
	var d map[string]any
	if err := json.Unmarshal(body, &d); err != nil {
		return "", "", resp.StatusCode, err
	}
	bd, _ := d["backdrop_path"].(string)
	ps, _ := d["poster_path"].(string)
	return bd, ps, 200, nil
}

func (t *TMDB) Artwork(ctx context.Context, id int64) (ArtInfo, error) {
	if !t.Ready() {
		return ArtInfo{}, fmt.Errorf("TMDB_API_KEY 未配置")
	}
	bd, ps, code, err := t.fetchOneArt(ctx, "tv", id)
	if err == nil {
		return ArtInfo{Backdrop: bd, Poster: ps}, nil
	}
	// 剧集查不到（常见于电影条目）：404 时回退 /movie/
	if code == 404 || code == 0 {
		bd2, ps2, _, err2 := t.fetchOneArt(ctx, "movie", id)
		if err2 == nil {
			return ArtInfo{Backdrop: bd2, Poster: ps2}, nil
		}
	}
	return ArtInfo{}, err
}

func (s *WebServer) handleArtBatch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rawIDs := parseTIDs(q.Get("tmdb"))
	// 去重、限正数、单次最多 60 个
	seen := map[int64]bool{}
	ids := make([]int64, 0, len(rawIDs))
	for _, id := range rawIDs {
		if id > 0 && !seen[id] && len(ids) < 60 {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	out := map[int64]ArtInfo{}
	var need []int64
	now := time.Now()
	for _, id := range ids {
		art, ts, ok := s.store.GetArtFresh(id)
		fresh := false
		if ok {
			ttl := artNegativeTTL
			if art.Backdrop != "" || art.Poster != "" {
				ttl = artFreshTTL
			}
			fresh = now.Sub(ts) < ttl
		}
		if fresh {
			out[id] = art
		} else {
			need = append(need, id)
		}
	}

	if len(need) > 0 && s.pipeline != nil && s.pipeline.TMDB != nil && s.pipeline.TMDB.Ready() {
		sem := make(chan struct{}, 4)
		var mu sync.Mutex
		var wg sync.WaitGroup
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		for _, id := range need {
			wg.Add(1)
			sem <- struct{}{}
			go func(tid int64) {
				defer wg.Done()
				defer func() { <-sem }()
				// 防止不同请求并发重复拉同一 tmdb_id
				s.artLocks.Lock()
				if s.artInflight == nil {
					s.artInflight = map[int64]chan struct{}{}
				}
				ch, loading := s.artInflight[tid]
				if !loading {
					ch = make(chan struct{})
					s.artInflight[tid] = ch
				}
				s.artLocks.Unlock()
				if loading {
					select {
					case <-ch:
					case <-ctx.Done():
						return
					}
					return
				}
				defer func() {
					s.artLocks.Lock()
					delete(s.artInflight, tid)
					s.artLocks.Unlock()
					close(ch)
				}()

				art, err := s.pipeline.TMDB.Artwork(ctx, tid)
				mu.Lock()
				if err == nil {
					s.store.SaveArt(tid, art.Backdrop, art.Poster)
					out[tid] = art
				} else {
					// 失败不覆盖已有旧图；无旧图时也不写空缓存，避免临时网络抖动把无图缓存 24h
					if _, _, ok := s.store.GetArtFresh(tid); !ok {
						out[tid] = ArtInfo{}
					}
				}
				mu.Unlock()
			}(id)
		}
		wg.Wait()
	}
	writeJSON(w, 200, map[string]any{"art": out, "ready": s.pipeline != nil && s.pipeline.TMDB != nil && s.pipeline.TMDB.Ready()})
}

// handleTMDBImage 公开的非敏感影视公开海报/背景图代理（供 <img> 直接引用，无需携带 Token）。
// 严格限制尺寸与文件名格式、固定上游域名，不可用作任意 URL 代理。
func (s *WebServer) handleTMDBImage(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/tmdb-img/")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || !artImageSizes[parts[0]] {
		writeJSON(w, 400, map[string]any{"error": "invalid image path"})
		return
	}
	size := parts[0]
	file := strings.TrimLeft(parts[1], "/")
	if file == "" || strings.Contains(file, "/") || strings.Contains(file, "\\") || !artImageNameRe.MatchString("/"+file) {
		writeJSON(w, 400, map[string]any{"error": "invalid image path"})
		return
	}
	if file != filepath.Base(file) || strings.Contains(file, "..") {
		writeJSON(w, 400, map[string]any{"error": "invalid image file"})
		return
	}
	cacheDir := filepath.Join(filepath.Dir(s.store.path), "tmdb_img_cache")
	cacheFile := filepath.Join(cacheDir, size+"_"+file)
	ctype := "image/jpeg"
	if strings.HasSuffix(file, ".png") {
		ctype = "image/png"
	} else if strings.HasSuffix(file, ".webp") {
		ctype = "image/webp"
	}

	if st, err := os.Stat(cacheFile); err == nil && st.Size() > 0 {
		serveArtFile(w, cacheFile, ctype)
		return
	}
	if s.pipeline == nil || s.pipeline.TMDB == nil {
		writeJSON(w, 404, map[string]any{"error": "image unavailable"})
		return
	}
	// 同一图片并发下载合并
	key := size + "_" + file
	s.artLocks.Lock()
	if s.imgInflight == nil {
		s.imgInflight = map[string]chan struct{}{}
	}
	ch, loading := s.imgInflight[key]
	if !loading {
		ch = make(chan struct{})
		s.imgInflight[key] = ch
	}
	s.artLocks.Unlock()
	if loading {
		select {
		case <-ch:
			if st, err := os.Stat(cacheFile); err == nil && st.Size() > 0 {
				serveArtFile(w, cacheFile, ctype)
				return
			}
		case <-r.Context().Done():
			return
		}
		writeJSON(w, 404, map[string]any{"error": "image unavailable"})
		return
	}
	defer func() {
		s.artLocks.Lock()
		delete(s.imgInflight, key)
		s.artLocks.Unlock()
		close(ch)
	}()

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	upURL := strings.TrimRight(tmdbImageBase, "/") + "/" + size + "/" + file
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upURL, nil)
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": "upstream request failed"})
		return
	}
	resp, err := s.pipeline.TMDB.artImageClient().Do(req)
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": "image fetch failed"})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		w.Header().Set("Cache-Control", "public, max-age=300")
		writeJSON(w, 404, map[string]any{"error": "image not found"})
		return
	}
	upType := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.HasPrefix(upType, "image/") {
		writeJSON(w, 502, map[string]any{"error": "unexpected upstream content-type"})
		return
	}
	if ct := strings.TrimSpace(strings.SplitN(upType, ";", 2)[0]); ct != "" {
		ctype = ct
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil || len(data) == 0 {
		writeJSON(w, 502, map[string]any{"error": "image read failed"})
		return
	}
	_ = os.MkdirAll(cacheDir, 0o755)
	tmp := cacheFile + "." + strconv.FormatInt(time.Now().UnixNano(), 36) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err == nil {
		if err := os.Rename(tmp, cacheFile); err != nil {
			_ = os.Remove(tmp)
		}
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

func serveArtFile(w http.ResponseWriter, path, ctype string) {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		writeJSON(w, 404, map[string]any{"error": "cache read failed"})
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(200)
	_, _ = w.Write(b)
}
