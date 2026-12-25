package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type TransferResult struct {
	OK     bool
	Code   string
	Detail string
	Raw    map[string]any
}

type Adapter interface {
	Name() string
	TransferShare(link, password, targetRel string) TransferResult
	ResolveShareIndex(category string) (int, string)
	ShareFolders() []map[string]any
	SubmitShareStrm(link string, reshare bool, pathIndex int) TransferResult
}

type NullAdapter struct{}

func (NullAdapter) Name() string { return "none" }
func (NullAdapter) TransferShare(link, password, targetRel string) TransferResult {
	return TransferResult{false, "not_configured", "转存适配器未配置", nil}
}
func (NullAdapter) ResolveShareIndex(category string) (int, string) {
	return -1, fmt.Sprintf("分类 %s 未配置分享目录映射", category)
}
func (NullAdapter) ShareFolders() []map[string]any { return nil }
func (NullAdapter) SubmitShareStrm(link string, reshare bool, pathIndex int) TransferResult {
	return TransferResult{false, "not_configured", "转存适配器未配置", nil}
}

type NanShareAdapter struct {
	Base       string
	User       string
	Password   string
	PanConfig  string
	Strategy   string
	FolderMap  map[string]string
	Timeout    int
	mu         sync.Mutex
	token      string
	folders    []map[string]any
	foldersSet bool
	client     *http.Client
}

func (n *NanShareAdapter) getToken() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.token
}

func (n *NanShareAdapter) setToken(t string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.token = t
}

func NewNanShareAdapter(cfg TransferConfig) *NanShareAdapter {
	base := strings.TrimRight(cfg.NanShareBase, "/")
	if base == "" {
		base = "http://127.0.0.1:8115"
	}
	panConfig := cfg.NanSharePanConfig
	if panConfig == "" {
		panConfig = "115"
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30
	}
	return &NanShareAdapter{
		Base: base, User: cfg.NanShareUser, Password: cfg.NanSharePass,
		PanConfig: panConfig, Strategy: strings.ToLower(cfg.Strategy),
		FolderMap: cfg.ShareFolderMap, Timeout: timeout,
		client: &http.Client{Timeout: time.Duration(timeout) * time.Second, Transport: &http.Transport{Proxy: nil}},
	}
}

func (n *NanShareAdapter) Name() string { return "nanshare" }

func (n *NanShareAdapter) request(method, path string, body any, params map[string]string) (map[string]any, error) {
	return n.requestDepth(method, path, body, params, true)
}

func (n *NanShareAdapter) requestDepth(method, path string, body any, params map[string]string, canRelogin bool) (map[string]any, error) {
	u := n.Base + path
	if len(params) > 0 {
		q := url.Values{}
		for k, v := range params {
			q.Set(k, v)
		}
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := n.getToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		if (resp.StatusCode == 401 || resp.StatusCode == 403) && canRelogin && n.User != "" {
			if n.Login() {
				return n.requestDepth(method, path, body, params, false)
			}
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(raw), 160))
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("bad json: %w", err)
	}
	return d, nil
}

func (n *NanShareAdapter) Login() bool {
	if n.User == "" || n.Password == "" {
		return false
	}
	d, err := n.request("POST", "/api/session/login", map[string]any{"username": n.User, "password": n.Password}, nil)
	if err != nil {
		log.Printf("WARN transfer | NanShare 登录失败: %v", err)
		return false
	}
	data, _ := d["data"].(map[string]any)
	tok := asStr(data["token"])
	if tok != "" {
		n.setToken(tok)
		return true
	}
	log.Printf("WARN transfer | NanShare 登录无 token: %s", truncate(fmt.Sprint(d), 200))
	return false
}

func (n *NanShareAdapter) listFolders(cid string) []map[string]any {
	d, err := n.request("GET", "/api/netdisks/115/folders", nil, map[string]string{
		"config_name": n.PanConfig, "cid": cid,
	})
	if err != nil {
		log.Printf("WARN transfer | 列出目录失败 cid=%s: %v", cid, err)
		return nil
	}
	data, _ := d["data"].(map[string]any)
	arr, _ := data["folders"].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, x := range arr {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (n *NanShareAdapter) ensurePath(segments []string) (string, error) {
	cid := "0"
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		hit := ""
		for _, f := range n.listFolders(cid) {
			if asStr(f["name"]) == seg && (f["is_dir"] == nil || f["is_dir"] == true || asInt(f["is_dir"]) != 0) {
				hit = asStr(f["cid"])
				break
			}
		}
		if hit != "" {
			cid = hit
			continue
		}
		d, err := n.request("POST", "/api/netdisks/115/folders/create", map[string]any{
			"config_name": n.PanConfig, "parent_cid": cid, "folder_name": seg,
		}, nil)
		if err != nil {
			return "", fmt.Errorf("创建目录失败 %s: %v", seg, err)
		}
		data, _ := d["data"].(map[string]any)
		newCID := asStr(data["cid"])
		if newCID == "" {
			return "", fmt.Errorf("创建目录失败 %s: %s", seg, truncate(fmt.Sprint(d), 200))
		}
		cid = newCID
		log.Printf("INFO transfer | 已创建目录 %s (cid=%s)", seg, cid)
	}
	return cid, nil
}

func (n *NanShareAdapter) TransferShare(link, password, targetRel string) TransferResult {
	if n.getToken() == "" && !n.Login() {
		return TransferResult{false, "auth_failed", "NanShare 登录失败", nil}
	}
	rel := strings.ReplaceAll(targetRel, "\\", "/")
	segs := []string{}
	for _, s := range strings.Split(rel, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	cid, err := n.ensurePath(segs)
	if err != nil {
		return TransferResult{false, "folder_error", err.Error(), nil}
	}
	d, err := n.request("POST", "/api/discover/tg/transfer", map[string]any{"share_link": link, "target_cid": cid}, nil)
	if err != nil {
		return TransferResult{false, "http_error", err.Error(), nil}
	}
	ok := jsonBool(d, "success", "ok")
	code := "rejected"
	if ok {
		code = "ok"
	}
	return TransferResult{ok, code, truncate(asStr(d["message"]), 300), d}
}

func jsonBool(d map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := d[k]; ok {
			if b, ok := v.(bool); ok {
				return b
			}
			switch v {
			case 1, "1", "true":
				return true
			}
		}
	}
	return false
}

func (n *NanShareAdapter) ShareFolders() []map[string]any {
	n.mu.Lock()
	if n.foldersSet {
		out := n.folders
		n.mu.Unlock()
		return out
	}
	n.mu.Unlock()
	if n.getToken() == "" && !n.Login() {
		n.mu.Lock()
		n.folders, n.foldersSet = nil, true
		out := n.folders
		n.mu.Unlock()
		return out
	}
	d, err := n.request("GET", "/api/strm/share/config", nil, nil)
	if err != nil {
		log.Printf("WARN transfer | 读取分享 STRM 目录失败: %v", err)
		n.mu.Lock()
		n.folders, n.foldersSet = nil, true
		out := n.folders
		n.mu.Unlock()
		return out
	}
	data, _ := d["data"].(map[string]any)
	arr, _ := data["strm_folders"].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, x := range arr {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	n.mu.Lock()
	n.folders, n.foldersSet = out, true
	n.mu.Unlock()
	return out
}

func (n *NanShareAdapter) ResolveShareIndex(category string) (int, string) {
	targetName := n.FolderMap[category]
	if targetName == "" {
		return -1, fmt.Sprintf("分类 %s 未配置分享目录映射", category)
	}
	for i, f := range n.ShareFolders() {
		if strings.TrimSpace(asStr(f["name"])) == targetName {
			p := asStr(f["path"])
			if p == "" {
				p = targetName
			}
			return i, category + " -> " + p
		}
	}
	return -1, fmt.Sprintf("NanShare 分享目录里找不到「%s」", targetName)
}

func (n *NanShareAdapter) SubmitShareStrm(link string, reshare bool, pathIndex int) TransferResult {
	if n.getToken() == "" && !n.Login() {
		return TransferResult{false, "auth_failed", "NanShare 登录失败", nil}
	}
	d, err := n.request("POST", "/api/strm/share/submit", map[string]any{
		"content": link, "enable_reshare": reshare, "path_index": pathIndex,
	}, nil)
	if err != nil {
		return TransferResult{false, "http_error", err.Error(), nil}
	}
	ok := jsonBool(d, "success", "ok")
	code := "rejected"
	if ok {
		code = "ok"
	}
	return TransferResult{ok, code, truncate(asStr(d["message"]), 300), d}
}

func buildTransfer(cfg TransferConfig) Adapter {
	if strings.ToLower(cfg.Mode) == "nanshare" {
		return NewNanShareAdapter(cfg)
	}
	return NullAdapter{}
}
