package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var tmdbEndedStates = map[string]bool{"Ended": true, "Canceled": true, "Cancelled": true}

type TMDB struct {
	Base    string
	Key     string
	Lang    string
	Timeout int
	Client  *http.Client
}

func NewTMDB(cfg TMDBConfig) *TMDB {
	tr := &http.Transport{Proxy: nil}
	if cfg.Proxy != "" {
		if pu, err := url.Parse(cfg.Proxy); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	return &TMDB{
		Base:    "https://api.themoviedb.org/3",
		Key:     cfg.APIKey,
		Lang:    cfg.Language,
		Timeout: cfg.Timeout,
		Client:  &http.Client{Transport: tr, Timeout: time.Duration(cfg.Timeout) * time.Second},
	}
}

func (t *TMDB) Ready() bool { return t.Key != "" }

func (t *TMDB) get(path string, params map[string]string) (map[string]any, error) {
	if !t.Ready() {
		return nil, fmt.Errorf("TMDB_API_KEY 未配置")
	}
	if params == nil {
		params = map[string]string{}
	}
	if _, ok := params["api_key"]; !ok {
		params["api_key"] = t.Key
	}
	if _, ok := params["language"]; !ok {
		params["language"] = t.Lang
	}
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	full := t.Base + path + "?" + q.Encode()
	var last error
	for attempt := 1; attempt <= 2; attempt++ {
		resp, err := t.Client.Get(full)
		if err != nil {
			last = err
			if attempt == 1 {
				time.Sleep(time.Second)
			}
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 429 {
			last = fmt.Errorf("429 Too Many Requests")
			time.Sleep(1500 * time.Millisecond)
			continue
		}
		if resp.StatusCode >= 400 {
			last = fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(body), 160))
			if attempt == 1 {
				time.Sleep(time.Second)
			}
			continue
		}
		var d map[string]any
		if err := json.Unmarshal(body, &d); err != nil {
			last = err
			if attempt == 1 {
				time.Sleep(time.Second)
			}
			continue
		}
		return d, nil
	}
	if last == nil {
		last = fmt.Errorf("tmdb 请求失败")
	}
	return nil, last
}

type TVInfo struct {
	TmdbID           int64
	Title            string
	Status           string
	FirstAirDate     string
	LastAirDate      string
	NumberOfSeasons  int64
	NumberOfEpisodes int64
	InProduction     any
	Seasons          []map[string]any
	RawStatus        string
	Raw              map[string]any
}

func (t *TMDB) TV(tmdbID int64) (*TVInfo, error) {
	d, err := t.get(fmt.Sprintf("/tv/%d", tmdbID), nil)
	if err != nil {
		return nil, err
	}
	seasons := []map[string]any{}
	if arr, ok := d["seasons"].([]any); ok {
		for _, x := range arr {
			if s, ok := x.(map[string]any); ok {
				seasons = append(seasons, map[string]any{
					"season": s["season_number"], "episodes": s["episode_count"], "air_date": s["air_date"],
				})
			}
		}
	}
	title := asStr(d["name"])
	if title == "" {
		title = asStr(d["original_name"])
	}
	info := &TVInfo{
		TmdbID:           asInt(d["id"]),
		Title:            title,
		Status:           asStr(d["status"]),
		FirstAirDate:     asStr(d["first_air_date"]),
		LastAirDate:      asStr(d["last_air_date"]),
		NumberOfSeasons:  asInt(d["number_of_seasons"]),
		NumberOfEpisodes: asInt(d["number_of_episodes"]),
		InProduction:     d["in_production"],
		Seasons:          seasons,
		RawStatus:        asStr(d["status"]),
		Raw:              d,
	}
	return info, nil
}

// judgeFinished 返回 (是否完结, 原因, 证据)。
func judgeFinished(info *TVInfo, localEpisodes *int64, cfg FinishConfig, msgEnded bool, msgEpisodes *int64) (bool, string, map[string]any) {
	if info == nil {
		return false, "tmdb_missing", map[string]any{}
	}
	status := info.Status
	total := info.NumberOfEpisodes
	ended := tmdbEndedStates[status]
	if v, ok := info.InProduction.(bool); ok && !v {
		ended = true
	}
	ev := map[string]any{
		"status": status, "tmdb_episodes": total, "local_episodes": localEpisodes,
		"msg_ended": msgEnded, "msg_episodes": msgEpisodes,
	}
	if cfg.TrustMessageState && msgEnded {
		ev["episodes_match"] = msgEpisodes != nil && total > 0 && *msgEpisodes >= total
		return true, "message_ended", ev
	}
	if cfg.RequireTMDBEnded && !ended {
		if !(cfg.AllowEpisodeComplete && localEpisodes != nil && *localEpisodes > 0 && total > 0 && *localEpisodes >= total) {
			return false, "tmdb_not_ended", ev
		}
	}
	if cfg.AllowEpisodeComplete && localEpisodes != nil && *localEpisodes > 0 && total > 0 {
		if *localEpisodes >= total {
			return true, "episodes_complete", ev
		}
	}
	if ended {
		return true, "tmdb_status_ended", ev
	}
	return false, "not_finished", ev
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

var _ = log.Printf
var _ = strconv.Itoa
var _ = strings.TrimSpace
