package main

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	reTitle = regexp.MustCompile(`^([^\s:：]+)\s*[:：]\s*(.+?)\s*\((\d{4})\)\s*\{tmdb-(\d+)\}(?:\s*S(\d{1,3})(?:E(\d{1,4}))?)?`)
	reState = regexp.MustCompile(`^(完结|热更|全集|全\d+集|更新至)\s*(.*)$`)
	reSize  = regexp.MustCompile(`(?i)体\s*积\**\s*[:：]\s*([\d.]+\s*[KMGT]i?B?)`)
	reScore = regexp.MustCompile(`评\s*分\**\s*[:：]\s*(\d+(?:\.\d+)?)`)

	reGimyTitle = regexp.MustCompile(`^\[([^\]]{1,6})\]\s*[:：]\s*(.+?)\s*\((\d{4})\)\s*$`)
	reGimyEP    = regexp.MustCompile(`^S(\d{1,3})(?:E(\d{1,4})(?:-E?(\d{1,4}))?).*$`)
	reGimyCat   = regexp.MustCompile(`(?m)分\s*类\s*[:：]\s*(.+)$`)
	reGimyTMDB  = regexp.MustCompile(`(?i)TMDB\s*ID\s*[:：]\s*(\d+)`)
	reGimyGenre = regexp.MustCompile(`(?m)类\s*型\s*[:：]\s*(.+)$`)
	reGimySize  = regexp.MustCompile(`(?im)大\s*小\s*[:：]\s*([\d.]+\s*[KMGT]i?B)`)
	reGimyFiles = regexp.MustCompile(`文\s*件\s*[:：]\s*(\d+)\s*个`)
	reGimyScore = regexp.MustCompile(`(?m)评\s*分\s*[:：]\s*(\d+(?:\.\d+)?)`)
	reMovieURL  = regexp.MustCompile(`themoviedb\.org/movie/\d+`)
	reTeleURL   = regexp.MustCompile(`(?i)https?://(?:telegra\.ph|telegraph\.ph)/[^\s"'<>，。！？；：、（）【】「」]*`)

	reStateMark = regexp.MustCompile(`[·・]\s*完结|^完结\s*$`)
	reBotLink   = regexp.MustCompile(`^https?://t\.me/([A-Za-z0-9_]+)\?(?:.*&)?start=([A-Za-z0-9_\-]+)`)
	rePassword  = regexp.MustCompile(`[?&]password=([0-9A-Za-z]+)`)
	reEmojiLead = regexp.MustCompile(`^[^\w\x{4e00}-\x{9fff}]+\s*`)
)

const emojiPrefix = "🎥📺🎬🎞️🍿 "

func cleanStr(s string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "*"))
}

func cleanStrPtr(s string) any {
	v := cleanStr(s)
	if v == "" {
		return nil
	}
	return v
}

func parseGimy(lines []string, out *Parsed) bool {
	m := reGimyTitle.FindStringSubmatch(lines[0])
	if m == nil {
		return false
	}
	out.Category = nil
	out.Title = cleanStr(m[2])
	if y, err := strconv.Atoi(m[3]); err == nil {
		out.Year = int64(y)
	}
	kind := m[1]
	out.Kind = kind

	specDone := false
	for _, line := range lines[1:minInt(4, len(lines))] {
		s := cleanStr(line)
		me := reGimyEP.FindStringSubmatch(s)
		if me != nil && me[1] != "" {
			if n, err := strconv.Atoi(me[1]); err == nil {
				out.Season = int64(n)
			}
			if me[2] != "" {
				if n, err := strconv.Atoi(me[2]); err == nil {
					out.Episode = int64(n)
				}
			}
			if me[3] != "" {
				if n, err := strconv.Atoi(me[3]); err == nil {
					out.EpisodeEnd = int64(n)
				}
			}
			if strings.Contains(s, "完结") {
				out.State = "完结"
			}
			continue
		}
		if s != "" && !strings.HasPrefix(s, "文件") && !strings.HasPrefix(s, "备注") && !specDone {
			out.Spec = s
			specDone = true
			break
		}
	}

	full := strings.Join(lines, "\n")
	// 电影判定：[电影] 类型，或 TMDB 链接指向 /movie/
	if kind == "电影" || reMovieURL.MatchString(full) {
		out.IsMovie = true
	}
	if mc := reGimyCat.FindStringSubmatch(full); mc != nil {
		out.Category = cleanStr(mc[1])
	} else if kind == "纪录片" {
		out.Category = "纪录片"
	} else if kind == "电影" {
		out.Category = "电影"
	}
	if mg := reGimyGenre.FindStringSubmatch(full); mg != nil {
		parts := regexp.MustCompile(`[,，/]`).Split(mg[1], -1)
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out.Genres = append(out.Genres, s)
			}
		}
	}
	if mt := reGimyTMDB.FindStringSubmatch(full); mt != nil {
		if n, err := strconv.Atoi(mt[1]); err == nil {
			out.TmdbID = int64(n)
		}
	}
	if ms := reGimySize.FindStringSubmatch(full); ms != nil {
		out.SizeText = strings.ReplaceAll(ms[1], " ", "")
	}
	if mf := reGimyFiles.FindStringSubmatch(full); mf != nil {
		if n, err := strconv.Atoi(mf[1]); err == nil {
			out.Files = int64(n)
		}
	}
	if msc := reGimyScore.FindStringSubmatch(full); msc != nil {
		out.Score = msc[1]
	}

	if out.State == nil {
		marked := false
		for _, l := range lines[:minInt(4, len(lines))] {
			if reStateMark.MatchString(strings.TrimSpace(l)) || strings.TrimSpace(l) == "完结" {
				marked = true
				break
			}
		}
		if marked {
			out.State = "完结"
		} else {
			out.State = "热更"
		}
	}
	return true
}

type Parsed struct {
	Kind       string
	IsMovie    bool
	Category   any
	Title      any
	Year       any
	TmdbID     any
	Season     any
	Episode    any
	EpisodeEnd any
	Files      any
	Genres     []string
	State      any
	Spec       any
	SizeText   any
	Score      any
	Raw        string
}

func parseMessage(text string) *Parsed {
	if text == "" {
		return nil
	}
	raw := text
	if rs := []rune(text); len(rs) > 2000 {
		raw = string(rs[:2000]) // 按字符截断，避免把 UTF-8 多字节字符切坏
	}
	out := &Parsed{Genres: []string{}, Raw: raw}
	lines := []string{}
	for _, l := range strings.Split(text, "\n") {
		if s := strings.TrimSpace(l); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if strings.HasPrefix(lines[0], "[") {
		if parseGimy(lines, out) {
			return out
		}
		return nil
	}
	head := strings.TrimSpace(strings.TrimLeft(lines[0], emojiPrefix))
	m := reTitle.FindStringSubmatch(head)
	if m == nil {
		head2 := reEmojiLead.ReplaceAllString(head, "")
		m = reTitle.FindStringSubmatch(head2)
	}
	if m == nil {
		return nil
	}
	out.Category = cleanStr(m[1])
	out.Title = cleanStr(m[2])
	if n, err := strconv.Atoi(m[3]); err == nil {
		out.Year = int64(n)
	}
	if n, err := strconv.Atoi(m[4]); err == nil {
		out.TmdbID = int64(n)
	}
	if m[5] != "" {
		if n, err := strconv.Atoi(m[5]); err == nil {
			out.Season = int64(n)
		}
	}
	if m[6] != "" {
		if n, err := strconv.Atoi(m[6]); err == nil {
			out.Episode = int64(n)
		}
	}

	// 第二行：完结/热更 + 规格
	for _, line := range lines[1:minInt(4, len(lines))] {
		s := cleanStr(line)
		if sub := reState.FindStringSubmatch(s); sub != nil {
			out.State = sub[1]
			out.Spec = cleanStrPtr(sub[2])
			break
		}
	}
	if out.State == nil {
		tail := ""
		if idx := strings.Index(head, "}"); idx >= 0 {
			tail = strings.TrimSpace(head[idx+1:])
		}
		if sub := reState.FindStringSubmatch(tail); sub != nil {
			out.State = sub[1]
			out.Spec = cleanStrPtr(sub[2])
		}
	}
	if ms := reSize.FindStringSubmatch(text); ms != nil {
		out.SizeText = strings.ReplaceAll(ms[1], " ", "")
	}
	if mc := reScore.FindStringSubmatch(text); mc != nil {
		out.Score = mc[1]
	}
	return out
}

type Button struct{ URL string }

// telegraphLink 取正文里的 telegra.ph 链接（这类页面放的是 ed2k 资源，不是 115 分享）。
func telegraphLink(text string) string {
	if m := reTeleURL.FindString(text); m != "" {
		return m
	}
	return ""
}

// isEd2kLink 判断链接是否 ed2k 类（telegra.ph / telegraph.ph / ed2k://）。
func isEd2kLink(link string) bool {
	l := strings.ToLower(strings.TrimSpace(link))
	if strings.HasPrefix(l, "ed2k://") {
		return true
	}
	return strings.Contains(l, "telegra.ph/") || strings.Contains(l, "telegraph.ph/")
}

// is115Share 判断链接是否 115 分享短链（校验官方域名，避免把带 115 字样的外部链接当分享）。
func is115Share(link string) bool {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return false
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	okHost := host == "115.com" || strings.HasSuffix(host, ".115.com") ||
		host == "115cdn.com" || strings.HasSuffix(host, ".115cdn.com") ||
		host == "115cdn.cn" || strings.HasSuffix(host, ".115cdn.cn")
	if !okHost {
		return false
	}
	p := strings.ToLower(u.Path)
	return strings.Contains(p, "/s/") || strings.Contains(p, "share")
}

func extractLink(buttons [][]Button) (string, string) {
	for _, row := range buttons {
		for _, b := range row {
			url := b.URL
			if url == "" {
				continue
			}
			if is115Share(url) {
				return "url", url
			}
			if isEd2kLink(url) {
				return "url", url
			}
			if m := reBotLink.FindStringSubmatch(url); m != nil {
				return "bot", m[1] + "|" + m[2]
			}
		}
	}
	return "", ""
}

func normalizeLink(url string) string {
	return strings.ReplaceAll(url, "115cdn.cn", "115cdn.com")
}

func splitPassword(url string) (string, string) {
	if url == "" {
		return "", ""
	}
	if m := rePassword.FindStringSubmatch(url); m != nil {
		return url, m[1]
	}
	return url, ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
