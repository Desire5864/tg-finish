package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type EmbyClient struct {
	Base    string
	Key     string
	Timeout int
	StrmMap [][]string
	Ready   bool
	Client  *http.Client
}

func NewEmbyClient(cfg LibraryConfig) *EmbyClient {
	base := os.Getenv("EMBY_URL")
	if base == "" {
		base = cfg.URL
	}
	if base == "" {
		base = "http://192.168.3.36:8096"
	}
	base = strings.TrimRight(base, "/")
	key := os.Getenv("EMBY_KEY")
	if key == "" {
		key = cfg.APIKey
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 8
	}
	strmMap := cfg.StrmMap
	if len(strmMap) == 0 {
		strmMap = [][]string{{"/movie_strm/share_strm", "/strm"}}
	}
	return &EmbyClient{
		Base: base, Key: key, Timeout: timeout, StrmMap: strmMap,
		Ready: key != "", Client: &http.Client{Timeout: time.Duration(timeout) * time.Second, Transport: &http.Transport{Proxy: nil}},
	}
}

func (e *EmbyClient) get(path string, params map[string]string) (map[string]any, error) {
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("api_key", e.Key)
	full := e.Base + path + "?" + q.Encode()
	resp, err := e.Client.Get(full)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, &httpError{resp.StatusCode, full}
	}
	var d map[string]any
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, err
	}
	return d, nil
}

type httpError struct {
	Code int
	URL  string
}

func (e *httpError) Error() string { return "HTTP " + itoa(e.Code) }

func (e *EmbyClient) toLocal(path string) string {
	for _, pair := range e.StrmMap {
		if len(pair) < 2 {
			continue
		}
		if strings.HasPrefix(path, pair[0]) {
			return pair[1] + path[len(pair[0]):]
		}
	}
	return path
}

// seriesID 按 TMDB id 精确匹配剧集；匹配不到返回 ""。
func (e *EmbyClient) seriesID(tmdbID int64, title string) string {
	if !e.Ready {
		return ""
	}
	term := title
	if term == "" {
		term = itoa64(tmdbID)
	}
	d, err := e.get("/emby/Items", map[string]string{
		"SearchTerm": term, "IncludeItemTypes": "Series", "Recursive": "true", "Limit": "20",
	})
	if err != nil {
		log.Printf("DEBUG emby | 搜索失败 tmdb=%d: %v", tmdbID, err)
		return ""
	}
	items, _ := d["Items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		pid := ""
		if ids, ok := m["ProviderIds"].(map[string]any); ok {
			pid = asStr(ids["Tmdb"])
		}
		if pid != "" && pid == itoa64(tmdbID) {
			return asStr(m["Id"])
		}
	}
	return ""
}

type EmbyStat struct {
	Total int `json:"total"`
	Valid int `json:"valid"`
}

// episodeStat 返回 Emby 里的集数与文件真实存在的集数；查不到返回 nil。
func (e *EmbyClient) episodeStat(tmdbID int64, title string) *EmbyStat {
	sid := e.seriesID(tmdbID, title)
	if sid == "" {
		return nil
	}
	d, err := e.get("/emby/Shows/"+sid+"/Episodes", map[string]string{"Fields": "Path"})
	if err != nil {
		log.Printf("DEBUG emby | 取剧集失败 series=%s: %v", sid, err)
		return nil
	}
	items, _ := d["Items"].([]any)
	valid := 0
	for _, it := range items {
		m, _ := it.(map[string]any)
		p := e.toLocal(asStr(m["Path"]))
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				valid++
			}
		}
	}
	return &EmbyStat{Total: len(items), Valid: valid}
}
