package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const shareAPI = "https://webapi.115.com/share/snap?share_code=%s&offset=0&limit=1&receive_code=%s"
const shareUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"

var reSharePath = regexp.MustCompile(`/s/([A-Za-z0-9_-]+)`)

var shareHTTP = &http.Client{
	Timeout: 12 * time.Second,
	Transport: &http.Transport{
		Proxy:           nil,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	},
}

type ShareMeta struct {
	Expire string
	Vio    int
}

func parseShare(u string) (string, string) {
	m := reSharePath.FindStringSubmatch(u)
	if m == nil {
		return "", ""
	}
	pw := ""
	if pm := rePassword.FindStringSubmatch(u); pm != nil {
		pw = pm[1]
	}
	return m[1], pw
}

func expireText(v any) string {
	if v == nil {
		return ""
	}
	var n int64
	switch t := v.(type) {
	case float64:
		n = int64(t)
	case int64:
		n = t
	case string:
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n); err != nil {
			return ""
		}
	default:
		return ""
	}
	if n < 0 {
		return "长期"
	}
	if n == 0 {
		return ""
	}
	return time.Unix(n, 0).Format("2006-01-02")
}

// checkShare 返回 (state, detail, meta)。state: ok | gone | unknown
func checkShare(link string) (string, string, ShareMeta) {
	meta := ShareMeta{}
	code, pwd := parseShare(link)
	if code == "" {
		return "unknown", "链接无法解析", meta
	}
	req, err := http.NewRequest("GET", fmt.Sprintf(shareAPI, url.QueryEscape(code), url.QueryEscape(pwd)), nil)
	if err != nil {
		return "unknown", truncate(err.Error(), 120), meta
	}
	req.Header.Set("User-Agent", shareUA)
	req.Header.Set("Referer", "https://115.com/")
	resp, err := shareHTTP.Do(req)
	if err != nil {
		return "unknown", truncate(err.Error(), 120), meta
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return "unknown", fmt.Sprintf("HTTP %d", resp.StatusCode), meta
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return "unknown", "返回非 JSON", meta
	}
	stateOK, _ := data["state"].(bool)
	errno := asInt(data["errno"])
	_, hasErrno := data["errno"]
	if stateOK && (!hasErrno || errno == 0) {
		info := map[string]any{}
		if d, ok := data["data"].(map[string]any); ok {
			if si, ok := d["shareinfo"].(map[string]any); ok {
				info = si
			}
		}
		meta.Expire = expireText(info["expire_time"])
		if asInt(info["have_vio_file"]) != 0 {
			meta.Vio = 1
		}
		return "ok", truncate(asStr(info["share_title"]), 60), meta
	}
	e := strings.TrimSpace(asStr(data["error"]))
	if e == "" {
		e = fmt.Sprintf("errno=%v", data["errno"])
	}
	return "gone", truncate(e, 120), meta
}
