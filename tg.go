package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"golang.org/x/net/proxy"
)

type TGService struct {
	cfg      *Config
	store    *Store
	pipeline *Pipeline

	mu       sync.Mutex
	api      *tg.Client
	channels map[int64]*tg.InputPeerChannel
	peers    map[string]*tg.InputPeerUser // username -> peer
	users    map[int64]*tg.InputPeerUser  // user id -> peer

	cacheMu   sync.Mutex
	cache     map[string]linkCacheEntry
	cachePath string
}

type linkCacheEntry struct {
	URL       string `json:"url"`
	Password  string `json:"password"`
	MsgID     int    `json:"msg_id,omitempty"`
	FetchedAt int64  `json:"fetched_at,omitempty"`
}

var (
	reChainURL   = regexp.MustCompile(`https?://[^\s"'<>，。！？；：、（）【】「」]*115[^\s"'<>，。！？；：、（）【】「」]*`)
	reTmdbRef    = regexp.MustCompile(`(?i)tmdb-(\d+)`)
	linkCacheTTL = 6 * time.Hour
)

func NewTGService(cfg *Config, store *Store, pipeline *Pipeline) *TGService {
	t := &TGService{
		cfg: cfg, store: store, pipeline: pipeline,
		channels:  map[int64]*tg.InputPeerChannel{},
		peers:     map[string]*tg.InputPeerUser{},
		users:     map[int64]*tg.InputPeerUser{},
		cache:     map[string]linkCacheEntry{},
		cachePath: filepath.Join(cfg.App.DataDir, "link_cache.json"),
	}
	if b, err := os.ReadFile(t.cachePath); err == nil {
		_ = json.Unmarshal(b, &t.cache)
	}
	// 回调只注册一次；断线重连时不再改写 pipeline 字段，避免与 HTTP 线程数据竞争
	pipeline.LinkResolve = func(botRef string, tmdbID int64, title string) (string, string) {
		bot, start, _ := strings.Cut(botRef, "|")
		return t.FetchLink(bot, start, tmdbID, title)
	}
	pipeline.Notifier = func(text string) {
		if !t.cfg.Notify.Enabled || t.cfg.Notify.TGChat == "" {
			return
		}
		wctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := t.SendTo(wctx, t.cfg.Notify.TGChat, text); err != nil {
			log.Printf("WARN tg | 通知失败: %v", err)
		}
	}
	return t
}

func (t *TGService) getAPI() *tg.Client {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.api
}

func (t *TGService) saveCache() {
	t.cacheMu.Lock()
	defer t.cacheMu.Unlock()
	_ = os.MkdirAll(filepath.Dir(t.cachePath), 0o755)
	b, _ := json.MarshalIndent(t.cache, "", " ")
	tmp := t.cachePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		_ = os.Rename(tmp, t.cachePath)
	}
}

// ---------- 代理拨号 ----------
func dialFuncFor(proxyURL string) dcs.DialFunc {
	direct := (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	if strings.TrimSpace(proxyURL) == "" {
		return direct
	}
	u, err := url.Parse(strings.TrimSpace(proxyURL))
	if err != nil || u.Host == "" {
		log.Printf("WARN tg | 代理地址无法解析，直连: %s", proxyURL)
		return direct
	}
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h", "socks":
		var pa *proxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			pa = &proxy.Auth{User: u.User.Username(), Password: pw}
		}
		d, err := proxy.SOCKS5("tcp", u.Host, pa, proxy.Direct)
		if err != nil {
			log.Printf("WARN tg | socks5 代理初始化失败，直连: %v", err)
			return direct
		}
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			type res struct {
				c   net.Conn
				err error
			}
			ch := make(chan res, 1)
			go func() {
				c, err := d.Dial(network, addr)
				ch <- res{c, err}
			}()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case r := <-ch:
				return r.c, r.err
			}
		}
	default: // http / https 代理：CONNECT 隧道
		proxyAddr := u.Host
		if _, _, err := net.SplitHostPort(proxyAddr); err != nil {
			proxyAddr = net.JoinHostPort(proxyAddr, "8080")
		}
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 30 * time.Second}
			c, err := d.DialContext(ctx, "tcp", proxyAddr)
			if err != nil {
				return nil, err
			}
			req := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", addr, addr)
			if u.User != nil {
				pw, _ := u.User.Password()
				cred := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + pw))
				req += "Proxy-Authorization: Basic " + cred + "\r\n"
			}
			req += "\r\n"
			if _, err := c.Write([]byte(req)); err != nil {
				c.Close()
				return nil, err
			}
			br := bufio.NewReader(c)
			line, err := br.ReadString('\n')
			if err != nil {
				c.Close()
				return nil, err
			}
			if !strings.Contains(line, " 200") {
				c.Close()
				return nil, fmt.Errorf("代理 CONNECT 失败: %s", strings.TrimSpace(line))
			}
			for {
				l, err := br.ReadString('\n')
				if err != nil {
					c.Close()
					return nil, err
				}
				if l == "\r\n" || l == "\n" {
					break
				}
			}
			return c, nil
		}
	}
}

// ---------- Telethon session 迁移 ----------
type sessionFile struct {
	Version int          `json:"Version"`
	Data    session.Data `json:"Data"`
}

// migrateTelethonSession 把 Telethon SQLite session 转成 gotd JSON session（同 auth_key 可直接复用）。
func migrateTelethonSession(sessPath string) error {
	st, err := os.Stat(sessPath)
	if err != nil || st.Size() == 0 {
		return nil
	}
	f, err := os.Open(sessPath)
	if err != nil {
		return err
	}
	head := make([]byte, 2)
	n, _ := f.Read(head)
	f.Close()
	if n > 0 && strings.HasPrefix(strings.TrimSpace(string(head[:n])), "{") {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+sessPath+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var dcID int64
	var key []byte
	var server string
	var port int
	if err := db.QueryRow("SELECT dc_id, server_address, port, auth_key FROM sessions ORDER BY dc_id LIMIT 1").Scan(&dcID, &server, &port, &key); err != nil {
		return fmt.Errorf("读取 Telethon session 失败: %w", err)
	}
	if dcID == 0 || len(key) != 256 {
		return fmt.Errorf("Telethon session auth_key 长度异常: %d", len(key))
	}
	// gotd 校验 AuthKeyID == sha1(auth_key)[12:20]（见 crypto.Key.ID）
	sum := sha1.Sum(key)
	keyID := make([]byte, 8)
	copy(keyID, sum[12:20])
	addr := ""
	if server != "" {
		addr = net.JoinHostPort(server, itoa(port))
	}
	data := session.Data{
		DC: int(dcID), Addr: addr, AuthKey: key, AuthKeyID: keyID,
		DCs: map[int]session.DCKey{int(dcID): {AuthKey: key, AuthKeyID: keyID, Authorized: true}},
	}
	b, err := json.Marshal(sessionFile{Version: 1, Data: data})
	if err != nil {
		return err
	}
	if err := os.WriteFile(sessPath+".telethon.bak", mustRead(sessPath), 0o600); err != nil {
		return fmt.Errorf("备份旧 session 失败（拒绝覆盖）: %w", err)
	}
	if err := os.WriteFile(sessPath, b, 0o600); err != nil {
		return err
	}
	log.Printf("INFO tg | 已把 Telethon session 迁移为 gotd 会话（DC=%d）", dcID)
	return nil
}

func mustRead(p string) []byte {
	b, _ := os.ReadFile(p)
	return b
}

func (c *Config) clientOptions() telegram.Options {
	return telegram.Options{
		SessionStorage: &session.FileStorage{Path: c.TG.SessionFile},
		Resolver:       dcs.Plain(dcs.PlainOptions{Dial: dialFuncFor(c.TG.Proxy)}),
	}
}

// ---------- 启动/轮询 ----------
func (t *TGService) Run(ctx context.Context) error {
	_ = os.MkdirAll(filepath.Dir(t.cfg.TG.SessionFile), 0o755)
	if seed := t.cfg.TG.SessionSeed; seed != "" {
		if _, err := os.Stat(t.cfg.TG.SessionFile); os.IsNotExist(err) {
			if _, err2 := os.Stat(seed); err2 == nil {
				if b, err3 := os.ReadFile(seed); err3 == nil {
					_ = os.WriteFile(t.cfg.TG.SessionFile, b, 0o600)
					log.Printf("INFO tg | 已从 seed 复制 TG session -> %s", t.cfg.TG.SessionFile)
				}
			}
		}
	}
	if err := migrateTelethonSession(t.cfg.TG.SessionFile); err != nil {
		log.Printf("WARN tg | session 迁移失败: %v", err)
	}
	client := telegram.NewClient(t.cfg.TG.APIID, t.cfg.TG.APIHash, t.cfg.clientOptions())
	return client.Run(ctx, func(ctx context.Context) error {
		t.mu.Lock()
		t.api = client.API()
		t.mu.Unlock()
		status, err := client.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if !status.Authorized {
			log.Printf("ERROR tg | TG session 未授权，请先执行：docker exec -it tg-finish /app/tg-finish login")
			return errors.New("tg session 未授权")
		}
		me, err := client.Self(ctx)
		if err == nil {
			log.Printf("INFO tg | TG 已连接：%s (id=%d)", me.FirstName, me.ID)
		}
		if err := t.loadDialogs(ctx); err != nil {
			log.Printf("WARN tg | 读取会话列表失败: %v", err)
		}
		startFrom := parseStartFrom(t.cfg.TG.StartFrom)
		channels := t.cfg.TG.Channels
		lastSeen := map[int64]int64{}
		for _, ch := range channels {
			lastSeen[ch] = t.store.MaxMsgID(ch)
		}
		if startFrom != nil {
			log.Printf("INFO tg | 频道列表: %v | 上次进度: %v | 起始时间: %s", channels, lastSeen, startFrom.Format(time.RFC3339))
		} else {
			log.Printf("INFO tg | 频道列表: %v | 上次进度: %v | 起始时间: 不限", channels, lastSeen)
		}
		t.catchUp(ctx, channels, lastSeen, startFrom)
		interval := t.cfg.TG.PollInterval
		if interval <= 0 {
			interval = 180
		}
		tk := time.NewTicker(time.Duration(interval) * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-tk.C:
				if err := t.loadDialogs(ctx); err != nil {
					log.Printf("WARN tg | 刷新会话列表失败: %v", err)
				}
				t.catchUp(ctx, channels, lastSeen, startFrom)
			}
		}
	})
}

func parseStartFrom(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	s = strings.Replace(s, "Z", "+00:00", 1)
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		log.Printf("WARN tg | start_from 格式无法解析：%s（例 2026-12-13T16:30:00+08:00）", s)
		return nil
	}
	return &tm
}

func channelPeerID(cfgCh int64) int64 {
	if cfgCh < 0 {
		abs := -cfgCh
		if abs > 1000000000000 {
			return abs - 1000000000000
		}
		return abs
	}
	return cfgCh
}

func (t *TGService) loadDialogs(ctx context.Context) error {
	api := t.getAPI()
	if api == nil {
		return errors.New("TG 客户端未就绪")
	}
	var offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	offsetDate, offsetID, prevOffsetID := 0, 0, 0
	for page := 0; page < 10; page++ {
		req := &tg.MessagesGetDialogsRequest{
			Limit: 100, OffsetPeer: offsetPeer, OffsetDate: offsetDate, OffsetID: offsetID,
		}
		resp, err := api.MessagesGetDialogs(ctx, req)
		if err != nil {
			return err
		}
		var dialogs []tg.DialogClass
		var chats []tg.ChatClass
		var users []tg.UserClass
		switch v := resp.(type) {
		case *tg.MessagesDialogs:
			dialogs, chats, users = v.Dialogs, v.Chats, v.Users
		case *tg.MessagesDialogsSlice:
			dialogs, chats, users = v.Dialogs, v.Chats, v.Users
		}
		t.mu.Lock()
		for _, c := range chats {
			switch ch := c.(type) {
			case *tg.Channel:
				t.channels[ch.ID] = &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}
			}
		}
		for _, u := range users {
			if usr, ok := u.(*tg.User); ok {
				t.users[usr.ID] = &tg.InputPeerUser{UserID: usr.ID, AccessHash: usr.AccessHash}
				if usr.Username != "" {
					t.peers[strings.ToLower(usr.Username)] = &tg.InputPeerUser{UserID: usr.ID, AccessHash: usr.AccessHash}
				}
			}
		}
		t.mu.Unlock()
		if len(dialogs) < 100 {
			break
		}
		last, ok := dialogs[len(dialogs)-1].(*tg.Dialog)
		if !ok || last.TopMessage == 0 || last.TopMessage == prevOffsetID {
			break
		}
		prevOffsetID = last.TopMessage
		offsetID = last.TopMessage
		offsetDate = 0
		switch p := last.Peer.(type) {
		case *tg.PeerChannel:
			t.mu.Lock()
			ch := t.channels[p.ChannelID]
			t.mu.Unlock()
			if ch == nil {
				return nil
			}
			offsetPeer = ch
		case *tg.PeerUser:
			t.mu.Lock()
			us := t.users[p.UserID]
			t.mu.Unlock()
			if us == nil {
				return nil
			}
			offsetPeer = us
		case *tg.PeerChat:
			offsetPeer = &tg.InputPeerChat{ChatID: p.ChatID}
		default:
			return nil
		}
	}
	return nil
}
func extractMessages(resp tg.MessagesMessagesClass) []*tg.Message {
	var list []tg.MessageClass
	switch v := resp.(type) {
	case *tg.MessagesChannelMessages:
		list = v.Messages
	case *tg.MessagesMessages:
		list = v.Messages
	case *tg.MessagesMessagesSlice:
		list = v.Messages
	}
	out := make([]*tg.Message, 0, len(list))
	for _, mc := range list {
		if m, ok := mc.(*tg.Message); ok {
			out = append(out, m)
		}
	}
	return out
}

func extractButtons(m *tg.Message) [][]Button {
	if m == nil || m.ReplyMarkup == nil {
		return nil
	}
	rm, ok := m.ReplyMarkup.(*tg.ReplyInlineMarkup)
	if !ok {
		return nil
	}
	rows := [][]Button{}
	for _, row := range rm.Rows {
		br := []Button{}
		for _, b := range row.Buttons {
			switch ty := b.Type.(type) {
			case *tg.InlineButtonTypeURL:
				br = append(br, Button{URL: ty.URL})
			case *tg.InlineButtonTypeWebView:
				br = append(br, Button{URL: ty.URL})
			}
		}
		rows = append(rows, br)
	}
	return rows
}

func (t *TGService) catchUp(ctx context.Context, channels []int64, lastSeen map[int64]int64, startFrom *time.Time) {
	limit := t.cfg.TG.HistoryLimit
	if limit <= 0 {
		limit = 80
	}
	for _, ch := range channels {
		peerID := channelPeerID(ch)
		t.mu.Lock()
		peer := t.channels[peerID]
		t.mu.Unlock()
		if peer == nil {
			log.Printf("WARN tg | 找不到频道 peer: %d", ch)
			continue
		}
		api := t.getAPI()
		if api == nil {
			log.Printf("WARN tg | TG 客户端未就绪: %d", ch)
			continue
		}
		resp, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: limit})
		if err != nil {
			log.Printf("WARN tg | 拉取频道失败 %d: %v", ch, err)
			continue
		}
		msgs := extractMessages(resp)
		last := lastSeen[ch]
		var pending, edited []*tg.Message
		for _, m := range msgs {
			if last == 0 || int64(m.ID) > last {
				pending = append(pending, m)
				continue
			}
			// 历史窗口内已抓过的消息若被编辑（如「热更」改「完结」、改链接），原文有变化才重处理
			if m.EditDate != 0 && isTGMessageEdited(m, t.store.GetMessage(ch, int64(m.ID))) {
				edited = append(edited, m)
			}
		}
		maxID := last
		process := func(m *tg.Message) {
			if int64(m.ID) > maxID {
				maxID = int64(m.ID)
			}
			if startFrom != nil && time.Unix(int64(m.Date), 0).Before(*startFrom) {
				return
			}
			bot := ""
			if b, ok := t.cfg.TG.ChannelBots[fmt.Sprintf("%d", ch)]; ok {
				bot = b
			}
			rec := MsgRec{
				ChannelID: ch, MsgID: int64(m.ID),
				MsgDate: time.Unix(int64(m.Date), 0).UTC().Format("2006-01-02T15:04:05+00:00"),
				Text:    m.Message, Buttons: extractButtons(m), Bot: bot,
			}
			defer func() {
				if r := recover(); r != nil {
					log.Printf("ERROR tg | 处理消息失败 ch=%d msg=%d: %v", ch, m.ID, r)
				}
			}()
			t.pipeline.HandleMessage(rec, false)
		}
		for i := len(pending) - 1; i >= 0; i-- {
			process(pending[i])
		}
		for i := len(edited) - 1; i >= 0; i-- {
			process(edited[i])
		}
		if maxID != last {
			lastSeen[ch] = maxID
		}
		if len(pending) > 0 || len(edited) > 0 {
			log.Printf("INFO tg | 补偿扫描完成 ch=%d 新增=%d 编辑=%d 最新=%d", ch, len(pending), len(edited), lastSeen[ch])
		} else {
			log.Printf("INFO tg | 补偿扫描完成 ch=%d 新增=0 编辑=0 最新=%d", ch, lastSeen[ch])
		}
	}
}

// ---------- 发消息 / 通知 ----------
func (t *TGService) resolvePeerByUsername(ctx context.Context, username string) (*tg.InputPeerUser, error) {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	key := strings.ToLower(username)
	t.mu.Lock()
	if p, ok := t.peers[key]; ok {
		t.mu.Unlock()
		return p, nil
	}
	t.mu.Unlock()
	api := t.getAPI()
	if api == nil {
		return nil, errors.New("TG 客户端未就绪")
	}
	res, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	if err != nil {
		return nil, err
	}
	for _, u := range res.Users {
		if usr, ok := u.(*tg.User); ok {
			p := &tg.InputPeerUser{UserID: usr.ID, AccessHash: usr.AccessHash}
			t.mu.Lock()
			t.peers[key] = p
			t.users[usr.ID] = p
			t.mu.Unlock()
			if usr.Username != "" {
				t.mu.Lock()
				t.peers[strings.ToLower(usr.Username)] = p
				t.mu.Unlock()
			}
			return p, nil
		}
	}
	return nil, fmt.Errorf("找不到用户 %s", username)
}

func randID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]) & 0x7fffffffffffffff)
}

func (t *TGService) SendTo(ctx context.Context, chat, text string) error {
	api := t.getAPI()
	if api == nil {
		return errors.New("TG 客户端未就绪")
	}
	if strings.HasPrefix(chat, "@") || !isDigits(strings.TrimPrefix(chat, "-")) {
		peer, err := t.resolvePeerByUsername(ctx, chat)
		if err != nil {
			return err
		}
		_, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
			Peer: peer, Message: text, RandomID: randID(),
		})
		return err
	}
	// 数字 id：先按用户查
	id, ok := parseInt64(chat)
	if !ok {
		return fmt.Errorf("无法解析通知目标 %s", chat)
	}
	t.mu.Lock()
	peer := t.users[id]
	t.mu.Unlock()
	if peer == nil {
		return fmt.Errorf("未知通知目标 %s（请把 bot 换成 @username）", chat)
	}
	_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer: peer, Message: text, RandomID: randID(),
	})
	return err
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func parseInt64(s string) (int64, bool) {
	var n int64
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n); err != nil {
		return 0, false
	}
	return n, true
}

// isTGMessageEdited 判断历史窗口内的编辑消息是否需要重新入库（仅处理已入库且正文变化的编辑）。
func isTGMessageEdited(m *tg.Message, stored map[string]any) bool {
	if m == nil || m.EditDate == 0 || stored == nil {
		return false
	}
	raw := m.Message
	if rs := []rune(raw); len(rs) > 2000 {
		raw = string(rs[:2000])
	}
	return asStr(stored["raw"]) != raw
}

// ---------- 向 bot 领取 115 链接 ----------
func u16Slice(text string, offset, length int) string {
	u := utf16.Encode([]rune(text))
	if offset < 0 || offset >= len(u) {
		return ""
	}
	end := offset + length
	if end > len(u) {
		end = len(u)
	}
	return string(utf16.Decode(u[offset:end]))
}

func (t *TGService) cachedLink(key string) (string, string, bool) {
	t.cacheMu.Lock()
	defer t.cacheMu.Unlock()
	e, ok := t.cache[key]
	if !ok || e.URL == "" {
		return "", "", false
	}
	// 无时间戳的旧缓存视为过期；超过 TTL 也重取（避免分享被取消后一直用死链）
	if e.FetchedAt <= 0 || time.Since(time.Unix(e.FetchedAt, 0)) > linkCacheTTL {
		delete(t.cache, key)
		return "", "", false
	}
	return e.URL, e.Password, true
}

func (t *TGService) FetchLink(botUsername, startParam string, expectTmdb int64, expectTitle string) (string, string) {
	key := botUsername + "|" + startParam
	if u, p, ok := t.cachedLink(key); ok {
		return u, p
	}
	api := t.getAPI()
	if api == nil {
		log.Printf("WARN linkbot | TG 未连接")
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	peer, err := t.resolvePeerByUsername(ctx, botUsername)
	if err != nil {
		log.Printf("WARN linkbot | 找不到 bot %s: %v", botUsername, err)
		return "", ""
	}
	tSend := time.Now()
	if _, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer: peer, Message: "/start " + startParam, RandomID: randID(),
	}); err != nil {
		log.Printf("WARN linkbot | 发送 /start 失败: %v", err)
		return "", ""
	}
	wait := 30 * time.Second
	for attempt := 1; attempt <= 2; attempt++ {
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			time.Sleep(2 * time.Second)
			resp, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 8})
			if err != nil {
				log.Printf("WARN linkbot | 轮询 bot 回复异常: %v", err)
				continue
			}
			for _, m := range extractMessages(resp) {
				if m.Out {
					continue
				}
				mt := time.Unix(int64(m.Date), 0)
				if mt.Before(tSend.Add(-10 * time.Second)) {
					continue
				}
				if u, p, ok := pickLink(m, expectTmdb, expectTitle); ok {
					t.cacheMu.Lock()
					t.cache[key] = linkCacheEntry{URL: u, Password: p, MsgID: m.ID, FetchedAt: time.Now().Unix()}
					t.cacheMu.Unlock()
					t.saveCache()
					log.Printf("INFO linkbot | 已从 %s 取到链接（key=%s）", botUsername, startParam)
					return u, p
				}
			}
		}
		if attempt == 1 {
			log.Printf("INFO linkbot | bot %s 首轮未命中，重发一次 /start", botUsername)
			_, _ = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: peer, Message: "/start " + startParam, RandomID: randID(),
			})
		}
	}
	log.Printf("WARN linkbot | bot %s 在 %.0fs 内未返回可用链接（key=%s）", botUsername, wait.Seconds()*2, startParam)
	return "", ""
}

func pickLink(m *tg.Message, expectTmdb int64, expectTitle string) (string, string, bool) {
	text := m.Message
	// bot 回复 telegra.ph 页面（ed2k 资源）：只要内容对得上这部剧就返回该链接，由 pipeline 按 ed2k 跳过转存
	relTitles := []string{}
	if expectTitle != "" {
		relTitles = append(relTitles, expectTitle)
	}
	if expectTmdb != 0 {
		relTitles = append(relTitles, fmt.Sprintf("tmdb-%d", expectTmdb))
	}
	relevant := func(s string) bool {
		if len(relTitles) == 0 {
			return true
		}
		for _, t := range relTitles {
			if strings.Contains(s, t) {
				return true
			}
		}
		return false
	}
	tele := ""
	for _, e := range m.Entities {
		if ent, ok := e.(*tg.MessageEntityTextURL); ok && isEd2kLink(ent.URL) {
			tele = ent.URL
			break
		}
	}
	if tele == "" && relevant(text) {
		tele = telegraphLink(text)
	}
	if tele != "" && (relevant(text) || relevant(tele)) {
		return tele, "", true
	}
	for _, e := range m.Entities {
		switch ent := e.(type) {
		case *tg.MessageEntityTextURL:
			if ent.URL == "" || !is115Share(ent.URL) {
				continue
			}
			covered := u16Slice(text, ent.Offset, ent.Length)
			if expectTmdb != 0 {
				if !strings.Contains(covered, fmt.Sprintf("tmdb-%d", expectTmdb)) {
					continue
				}
			} else if expectTitle != "" && !strings.Contains(covered, expectTitle) {
				continue
			}
			pw := ""
			if pm := rePassword.FindStringSubmatch(ent.URL); pm != nil {
				pw = pm[1]
			}
			return ent.URL, pw, true
		case *tg.MessageEntityURL:
			u := u16Slice(text, ent.Offset, ent.Length)
			// 正文明确是别的 tmdb 编号且不含本剧标题时拒绝；纯裸链接回复（无其它 tmdb）仍放行
			if is115Share(u) && (relevant(text) || !hasForeignTmdb(text, expectTmdb)) {
				pw := ""
				if pm := rePassword.FindStringSubmatch(u); pm != nil {
					pw = pm[1]
				}
				return u, pw, true
			}
		}
	}
	for _, mm := range reChainURL.FindAllString(text, -1) {
		if !is115Share(mm) || !(relevant(text) || !hasForeignTmdb(text, expectTmdb)) {
			continue
		}
		pw := ""
		if pm := rePassword.FindStringSubmatch(mm); pm != nil {
			pw = pm[1]
		}
		return mm, pw, true
	}
	return "", "", false
}

func hasForeignTmdb(text string, expectTmdb int64) bool {
	if expectTmdb == 0 {
		return false
	}
	for _, m := range reTmdbRef.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n != expectTmdb {
			return true
		}
	}
	return false
}

// ---------- 交互登录 ----------
type consoleAuth struct {
	r *bufio.Reader
}

func (a *consoleAuth) ask(prompt string) (string, error) {
	fmt.Fprint(os.Stdout, prompt)
	line, err := a.r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
func (a *consoleAuth) Phone(ctx context.Context) (string, error) {
	return a.ask("请输入手机号（含国家码，如 +8613800138000）: ")
}
func (a *consoleAuth) Password(ctx context.Context) (string, error) {
	return a.ask("请输入两步验证密码（没有直接回车）: ")
}
func (a *consoleAuth) AcceptTermsOfService(ctx context.Context, tos tg.HelpTermsOfService) error {
	return nil
}
func (a *consoleAuth) SignUp(ctx context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("账号未注册，无法登录")
}
func (a *consoleAuth) Code(ctx context.Context, sentCode *tg.AuthSentCode) (string, error) {
	return a.ask("请输入 Telegram 收到的验证码: ")
}

func runLogin(cfg *Config) error {
	_ = os.MkdirAll(filepath.Dir(cfg.TG.SessionFile), 0o755)
	// 覆盖旧的 Telethon session 前先备份，避免把 sqlite 当 gotd JSON 解析报错
	if st, err := os.Stat(cfg.TG.SessionFile); err == nil && st.Size() > 0 {
		f, _ := os.Open(cfg.TG.SessionFile)
		h := make([]byte, 2)
		n, _ := f.Read(h)
		f.Close()
		if n > 0 && !strings.HasPrefix(strings.TrimSpace(string(h[:n])), "{") {
			if err := os.WriteFile(cfg.TG.SessionFile+".telethon.bak", mustRead(cfg.TG.SessionFile), 0o600); err != nil {
				return fmt.Errorf("备份旧 session 失败（拒绝覆盖）: %w", err)
			}
			if err := os.Remove(cfg.TG.SessionFile); err != nil {
				return fmt.Errorf("移除旧 session 失败: %w", err)
			}
		}
	}
	client := telegram.NewClient(cfg.TG.APIID, cfg.TG.APIHash, cfg.clientOptions())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	a := &consoleAuth{r: bufio.NewReader(os.Stdin)}
	return client.Run(ctx, func(ctx context.Context) error {
		flow := auth.NewFlow(a, auth.SendCodeOptions{})
		if err := client.Auth().IfNecessary(ctx, flow); err != nil {
			return err
		}
		me, err := client.Self(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("登录成功：%s (id=%d)，session 已保存到 %s\n", me.FirstName, me.ID, cfg.TG.SessionFile)
		return nil
	})
}
