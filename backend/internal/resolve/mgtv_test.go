package resolve

// mgtv_test.go：芒果TV 解析器，fixture 全部来自线上三步 API 的真实响应。
//
// 链路（2026-12-23 实测，无需登录）：
//   1. 页面 mgtv.com/b/{cid}/{vid}.html 提取 vid；
//   2. GET pcweb.api.mgtv.com/player/video?tk2&video_id&type=pch5
//      —— tk2 自造：base64url("did={uuid}|pno=1030|ver=0.3.0301|clit={ts}") 后整串反转
//      → data.info（标题/简介/时长/封面）+ data.atc.pm2；
//   3. GET tinker.glb.mgtv.com/player/getSource?…pm2… → data.stream（清晰度档，
//      1080P 是 VIP 档无 url，免费档 480P/576P/720P）+ stream_domain；
//   4. GET stream_domain + stream.url（/atcl?pm2=…）→ info = m3u8 直链。
//   下载需带 Referer: https://www.mgtv.com/（引擎适配层负责）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// mgtvFixtureServe 用真实三步响应起替身站，返回替身基址映射。
func mgtvFixtureServe(t *testing.T) map[string]string {
	t.Helper()
	load := func(name string) []byte {
		raw, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatalf("读 fixture %s: %v", name, err)
		}
		return raw
	}
	mux := http.NewServeMux()
	// getSource fixture 里的 stream_domain 是真实 CDN 主机——resolver 会直接拿它拼
	// /atcl 请求，替身站拦不住（2026-12-28 发现：pm2 签名过期后该测试打真网吃
	// "auth failed"，12-23 起一直在悄悄依赖签名有效期）。此处把 stream_domain
	// 重写到替身站，让 /atcl 请求落回 fixture，测试彻底离线。
	var srvURL string
	mux.HandleFunc("/player/video", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("video_id") != "15588271" {
			_, _ = w.Write([]byte(`{"code":200,"data":{"info":{}}}`)) // 未知 vid：空 info
			return
		}
		_, _ = w.Write(load("mgtv_player_video.json"))
	})
	mux.HandleFunc("/player/getSource", func(w http.ResponseWriter, r *http.Request) {
		body := strings.ReplaceAll(string(load("mgtv_get_source.json")),
			"https://disp-glb.titan.mgtv.com", srvURL)
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/atcl", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(load("mgtv_atcl.json"))
	})
	srv := httptest.NewServer(mux)
	srvURL = srv.URL
	t.Cleanup(srv.Close)

	return map[string]string{
		"api":    srv.URL, // player/video
		"tinker": srv.URL, // player/getSource
		"disp":   srv.URL, // stream_domain + /atcl
	}
}

func withMgtvBases(t *testing.T, bases map[string]string) {
	t.Helper()
	old := mgtvBases
	mgtvBases = bases
	t.Cleanup(func() { mgtvBases = old })
}

func TestIsMgtvURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://www.mgtv.com/b/427837/15588271.html", true},
		{"https://w.mgtv.com/b/427837/15588271.html", true},
		{"http://www.mgtv.com/v/1/290525/f/3116640.html", true},
		{"https://www.mgtv.com/b/333652/7329822.html?fpa=1&fpos=2", true},
		// 系列页/首页/其他站：本层不收
		{"https://www.mgtv.com/s/3186780.html", false},
		{"https://www.mgtv.com/", false},
		{"https://www.bilibili.com/video/BV1xx", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsMgtvURL(c.url); got != c.want {
			t.Errorf("IsMgtvURL(%q) = %v，期望 %v", c.url, got, c.want)
		}
	}
}

// 真实三步 fixture → Resolution（m3u8 直链 + 元数据）。
func TestResolveMgtv(t *testing.T) {
	withMgtvBases(t, mgtvFixtureServe(t))

	res, err := ResolveMgtv(context.Background(), "https://www.mgtv.com/b/427837/15588271.html", nil)
	if err != nil {
		t.Fatalf("ResolveMgtv: %v", err)
	}
	if res.VideoID != "15588271" {
		t.Errorf("VideoID = %q", res.VideoID)
	}
	if !strings.Contains(res.Title, "春日迟迟再出发") {
		t.Errorf("Title = %q", res.Title)
	}
	if res.Duration != 4026 {
		t.Errorf("Duration = %d，期望 4026（页面秒）", res.Duration)
	}
	// 真实 fixture 里封面是 http://（2img.hitv.com），不臆造 https
	if res.Thumbnail == "" || !strings.HasPrefix(res.Thumbnail, "http") {
		t.Errorf("Thumbnail = %q", res.Thumbnail)
	}
	if !strings.HasPrefix(res.MediaURL, "https://") ||
		!strings.Contains(res.MediaURL, "mgtv.com/c1/2022/") {
		t.Errorf("MediaURL = %q（应为芒果 CDN m3u8）", res.MediaURL)
	}
	if !strings.HasSuffix(strings.Split(res.MediaURL, "?")[0], ".m3u8") {
		t.Errorf("MediaURL 应为 m3u8: %q", res.MediaURL)
	}
	if res.Platform != "mgtv" {
		t.Errorf("Platform = %q", res.Platform)
	}
	// 免费档位清单（不含 VIP 1080P）：解析器应把档位带出来供预览展示
	if len(res.Qualities) == 0 {
		t.Error("应至少解析出一档免费清晰度")
	}
	for _, q := range res.Qualities {
		if strings.Contains(q, "1080") {
			t.Errorf("VIP 档不应出现在免费档位里: %q", q)
		}
	}
}

// 系列页 /s/{sid}.html 无单集 vid：明确不支持。
func TestResolveMgtvSeriesPageUnsupported(t *testing.T) {
	_, err := ResolveMgtv(context.Background(), "https://www.mgtv.com/s/3186780.html", nil)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("系列页应返回 ErrUnsupported，实际: %v", err)
	}
}

// player/video 200 但 info 为空：内容不存在，如实报。
func TestResolveMgtvNotFound(t *testing.T) {
	bases := mgtvFixtureServe(t)
	withMgtvBases(t, bases)

	_, err := ResolveMgtv(context.Background(), "https://www.mgtv.com/b/12345/99999999.html", nil)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("空 info 应返回 ErrNotFound，实际: %v", err)
	}
}

// getSource 无免费档（全 VIP）→ 明确报不可下，不臆造。
func TestResolveMgtvAllVip(t *testing.T) {
	mux := http.NewServeMux()
	playerJSON, _ := json.Marshal(map[string]any{})
	_ = playerJSON
	mux.HandleFunc("/player/video", func(w http.ResponseWriter, r *http.Request) {
		// 从真实 fixture 抽取最小 info+atc.pm2 结构（保持字段形状）
		raw, _ := os.ReadFile("testdata/mgtv_player_video.json")
		var full map[string]any
		_ = json.Unmarshal(raw, &full)
		info := full["data"].(map[string]any)
		info["info"] = map[string]any{"title": "T", "duration": 10}
		b, _ := json.Marshal(full)
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/player/getSource", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":200,"data":{"stream_domain":["https://d.example"],"stream":[{"standardName":"1080P","url":""}]}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	withMgtvBases(t, map[string]string{"api": srv.URL, "tinker": srv.URL, "disp": srv.URL})

	_, err := ResolveMgtv(context.Background(), "https://www.mgtv.com/b/427837/15588271.html", nil)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("全 VIP 档应返回 ErrUnsupported，实际: %v", err)
	}
}
