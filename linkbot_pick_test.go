package main

import (
	"testing"

	"github.com/gotd/td/tg"
)

func TestPickLinkTitleOnlyHyperlink(t *testing.T) {
	link := "https://115cdn.com/s/swl7ssq3wov?password=wzlz"
	title := "铁旅！邂逅铁道少女"
	// 机器人常见回复格式：纯文本里只有剧名，115 链接藏在文字超链接（TextURL）里
	text := "《" + title + "》115分享链接\n请勿转发。\n115视频分享（永久有效）"
	off := 1 // 跳过「《」
	m := &tg.Message{
		Message: text,
		Entities: []tg.MessageEntityClass{
			&tg.MessageEntityTextURL{Offset: off, Length: len(title) + 2, URL: link},
		},
	}
	u, pw, ok := pickLink(m, 302020, title)
	if !ok || u != link || pw != "wzlz" {
		t.Fatalf("剧名文字超链接应识别为链接, got u=%q pw=%q ok=%v", u, pw, ok)
	}

	// 超链接文字只是「点下方领取」，但正文含本剧 tmdb 编号，同样应通过
	m2 := &tg.Message{
		Message: "tmdb-302020 完结资源：\n点下方领取链接",
	}
	idx := len("tmdb-302020 完结资源：\n")
	utf16Off := 0
	for i, r := range m2.Message {
		if i == idx {
			break
		}
		if r > 0xffff {
			utf16Off += 2
		} else {
			utf16Off++
		}
	}
	m2.Entities = []tg.MessageEntityClass{
		&tg.MessageEntityTextURL{Offset: utf16Off, Length: 5, URL: link},
	}
	if u, _, ok := pickLink(m2, 302020, title); !ok || u != link {
		t.Fatalf("正文含目标 tmdb 的领取文字超链接应通过, got %q ok=%v", u, ok)
	}

	// 明确是其它 tmdb 条目且不含本剧标题的回复，不能被误抓
	m3 := &tg.Message{
		Message: "另一部剧 tmdb-22222 的链接，点击领取",
		Entities: []tg.MessageEntityClass{
			&tg.MessageEntityTextURL{Offset: 22, Length: 4, URL: link},
		},
	}
	if u, _, ok := pickLink(m3, 302020, title); ok {
		t.Fatalf("其它 tmdb 条目的超链接不应误抓: %s", u)
	}

	// 非 115 域名超链接仍拒绝
	m4 := &tg.Message{
		Message: text,
		Entities: []tg.MessageEntityClass{
			&tg.MessageEntityTextURL{Offset: 0, Length: 5, URL: "https://evil.example.com/s/115abc"},
		},
	}
	if _, _, ok := pickLink(m4, 302020, title); ok {
		t.Fatal("非 115 域名 TextURL 不应通过")
	}
}
