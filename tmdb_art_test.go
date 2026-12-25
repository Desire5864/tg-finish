package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestArtImagePathWhitelist(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := testConfig()
	pipe := r3Pipeline(t, &cfg, st, nil, nil)
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}

	badPaths := []string{
		"/tmdb-img/original/abcdefghij123456.jpg",
		"/tmdb-img/w9999/abcdefghij123456.jpg",
		"/tmdb-img/w780/../secret.jpg",
		"/tmdb-img/w780/abcdefghij123456.svg",
		"/tmdb-img/w780/abcdefghij123456.jpg%2f..%2f..%2fetc",
		"/tmdb-img/w780/short.jpg",
		"/tmdb-img/w780/sub/dir/abcdefghij123456.jpg",
	}
	for _, p := range badPaths {
		req := httptest.NewRequest("GET", p, nil)
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		ws.ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Errorf("GET %s code=%d, want 400", p, rec.Code)
		}
	}
}

func TestArtEndpointsFetchFallbackAndCache(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var metaHits, imgHits atomic.Int32
	metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metaHits.Add(1)
		switch r.URL.Path {
		case "/tv/101":
			_, _ = w.Write([]byte(`{"id":101,"backdrop_path":"/back101abcdefghijkl.jpg","poster_path":"/post101abcdefghijkl.jpg"}`))
		case "/tv/202":
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"status_code":34}`))
		case "/movie/202":
			_, _ = w.Write([]byte(`{"id":202,"backdrop_path":"/back202abcdefghijkl.jpg","poster_path":"/post202abcdefghijkl.jpg"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer metaSrv.Close()

	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		imgHits.Add(1)
		if strings.Contains(r.URL.Path, "missing") {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("fake-jpeg-bytes-for-cache-test"))
	}))
	defer imgSrv.Close()

	oldBase := tmdbImageBase
	tmdbImageBase = imgSrv.URL
	defer func() { tmdbImageBase = oldBase }()

	cfg := testConfig()
	cfg.App.AuthToken = "secret-tok" // 验证图片接口免 token、art 接口需要 token
	pipe := r3Pipeline(t, &cfg, st, nil, nil)
	tmdb := &TMDB{Base: metaSrv.URL, Key: "k-test", Lang: "zh-CN", Client: metaSrv.Client()}
	pipe.TMDB = tmdb
	ws := &WebServer{cfg: &cfg, pipeline: pipe, store: st}

	// 1. art 接口无 token 应 403
	req := httptest.NewRequest("GET", "/api/tmdb/art?tmdb=101,202", nil)
	req.RemoteAddr = "10.0.0.2:1234"
	rec := httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("art without token code=%d, want 403", rec.Code)
	}

	// 2. art 接口带 token：101 走 tv，202 tv 404 后回退 movie 成功
	req = httptest.NewRequest("GET", "/api/tmdb/art?tmdb=101,202,101", nil)
	req.Header.Set("X-Token", "secret-tok")
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("art code=%d body=%s", rec.Code, rec.Body.String())
	}
	var artResp struct {
		Art map[string]ArtInfo `json:"art"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &artResp); err != nil {
		t.Fatal(err)
	}
	if artResp.Art["101"].Backdrop != "/back101abcdefghijkl.jpg" {
		t.Fatalf("101 backdrop = %+v", artResp.Art["101"])
	}
	if artResp.Art["202"].Backdrop != "/back202abcdefghijkl.jpg" {
		t.Fatalf("202 fallback backdrop = %+v", artResp.Art["202"])
	}
	hitsAfterFirst := metaHits.Load()
	if hitsAfterFirst < 3 {
		t.Fatalf("expected upstream meta calls (tv101 + tv202 404 + movie202), got %d", hitsAfterFirst)
	}

	// 3. 第二次查走 SQLite 缓存，不再打上游
	req = httptest.NewRequest("GET", "/api/tmdb/art?tmdb=101,202", nil)
	req.Header.Set("X-Token", "secret-tok")
	rec = httptest.NewRecorder()
	ws.ServeHTTP(rec, req)
	if metaHits.Load() != hitsAfterFirst {
		t.Fatalf("art 未命中缓存：upstream 请求从 %d 涨到 %d", hitsAfterFirst, metaHits.Load())
	}

	// 4. 图片代理：免 token 可访问、落盘缓存后第二次不再打上游
	imgReq := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/tmdb-img/w780/back101abcdefghijkl.jpg", nil)
		r.RemoteAddr = "10.0.0.9:1234"
		rec := httptest.NewRecorder()
		ws.ServeHTTP(rec, r)
		return rec
	}
	ir1 := imgReq()
	if ir1.Code != 200 || ir1.Header().Get("Content-Type") != "image/jpeg" || !strings.Contains(ir1.Body.String(), "fake-jpeg") {
		t.Fatalf("image proxy failed: code=%d ct=%s body=%s", ir1.Code, ir1.Header().Get("Content-Type"), ir1.Body.String())
	}
	ir2 := imgReq()
	if ir2.Code != 200 || imgHits.Load() != 1 {
		t.Fatalf("image disk cache failed: code=%d upstream img hits=%d, want 1", ir2.Code, imgHits.Load())
	}
	if !strings.Contains(ir1.Header().Get("Cache-Control"), "max-age=86400") {
		t.Fatalf("image Cache-Control = %q", ir1.Header().Get("Cache-Control"))
	}

	// 5. 正式前端标记检查
	for _, m := range []string{"/api/tmdb/art?tmdb=", "/tmdb-img/w780/", "d-cover-img", "data-art-tid"} {
		if !strings.Contains(string(indexHTML), m) {
			t.Errorf("前端缺少背景图实现标记: %s", m)
		}
	}
}
