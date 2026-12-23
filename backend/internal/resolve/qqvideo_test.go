package resolve

// qqvideo_test.go：腾讯视频解析器，断言对着**线上抓来的真实响应**（testdata/）。
//
// 数据链路（2026-12-23 实测验证）：
//   v.qq.com/x/cover/<cid>/<vid>.html（或 /x/page/<vid>.html）
//   → h5vv6.video.qq.com/getvinfo（自造 ckey：AES-128-CBC，算法与密钥
//     为腾讯客户端公开逻辑，无登录、无设备指纹服务，性质同芒果 tk2）
//   → vl.vi[0]：ti=真实标题 td=时长(字符串!) ul.ui[].url+hls.pt=m3u8
//   → 免费档位 fl.fi[]（name/cname/每档 drm 标志）
// 铁律：解析逻辑必须能吃下真实响应；线上改版时先重抓 fixture 再改解析。

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestIsQQVideoURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://v.qq.com/x/cover/mzc002000tqsinr/w41030yqiqq.html", true},
		{"https://v.qq.com/x/page/q326831cny0.html", true},
		{"https://V.QQ.COM/x/page/abc123.html", true},            // 大小写不敏感
		{"https://v.qq.com/x/cover/mzc002000tqsinr.html", false}, // 系列页（多集），单集引擎不劫持
		{"https://v.qq.com/", false},
		{"https://new.qq.com/omn/20261223/xxx.html", false},       // 腾讯新闻，不是视频页
		{"https://channels.weixin.qq.com/x/page/abc.html", false}, // 视频号归 wechat 引擎
	}
	for _, c := range cases {
		if got := IsQQVideoURL(c.url); got != c.want {
			t.Errorf("IsQQVideoURL(%s)=%v want %v", c.url, got, c.want)
		}
	}
}

func TestParseQQVideoURL(t *testing.T) {
	vid, cid, ok := parseQQVideoURL("https://v.qq.com/x/cover/mzc002000tqsinr/w41030yqiqq.html")
	if !ok || vid != "w41030yqiqq" || cid != "mzc002000tqsinr" {
		t.Fatalf("cover 形态解析错: vid=%q cid=%q ok=%v", vid, cid, ok)
	}
	vid, cid, ok = parseQQVideoURL("https://v.qq.com/x/page/q326831cny0.html")
	if !ok || vid != "q326831cny0" || cid != "" {
		t.Fatalf("page 形态解析错: vid=%q cid=%q ok=%v", vid, cid, ok)
	}
	if _, _, ok := parseQQVideoURL("https://v.qq.com/x/cover/mzc002000tqsinr.html"); ok {
		t.Fatal("系列页不应解析出单集")
	}
}

// TestQQPayload 结构锁定：ordinal 前缀 + 固定字段序 + 空格补齐到 16 字节块。
func TestQQPayload(t *testing.T) {
	vid, pageURL, guid := "w41030yqiqq", "https://v.qq.com/x/cover/mzc002000tqsinr/w41030yqiqq.html", "abcd1234abcd1234"
	p := qqPayload(vid, pageURL, guid, 1700000000)
	if !strings.HasPrefix(p, "|") {
		t.Fatalf("payload 应以 ordinal 前缀开头: %q", p[:60])
	}
	inner := strings.TrimRight(p[strings.Index(p[1:], "|")+2:], " ") // 不含补齐空格
	wantOrd := 0
	for _, r := range inner {
		wantOrd += int(r)
	}
	if !strings.HasPrefix(p, "|"+itoa(wantOrd)+"|") {
		t.Fatalf("ordinal 前缀不对: %q", p[:20])
	}
	if !strings.Contains(p, "|w41030yqiqq|1700000000|mg3c3b04ba|3.5.57|abcd1234abcd1234|") {
		t.Errorf("payload 字段序不对: %q", p[:120])
	}
	if !strings.HasSuffix(strings.TrimRight(p, " "), "|Mozilla|Netscape|Windows x86_64|00|") {
		t.Errorf("payload 尾部不对: %q", p[len(p)-60:])
	}
	if len(p)%16 != 0 {
		t.Fatalf("payload 应空格补齐到 16 字节块: len=%d", len(p))
	}
}

// TestQQCkeyRoundtrip 加密结果能用同一把公开密钥解回原文（锁算法实现）。
func TestQQCkeyRoundtrip(t *testing.T) {
	vid, pageURL, guid := "w41030yqiqq", "https://v.qq.com/x/cover/mzc002000tqsinr/w41030yqiqq.html", "abcd1234abcd1234"
	want := qqPayload(vid, pageURL, guid, 1700000000)
	got, err := hex.DecodeString(qqCkey(vid, pageURL, guid, 1700000000))
	if err != nil {
		t.Fatalf("ckey 不是合法 hex: %v", err)
	}
	block, err := aes.NewCipher(qqAESKey)
	if err != nil {
		t.Fatalf("aes key: %v", err)
	}
	mode := cipher.NewCBCDecrypter(block, qqAESIV)
	plain := make([]byte, len(got))
	mode.CryptBlocks(plain, got)
	if string(plain) != want {
		t.Fatalf("解密回原文不符:\n got=%q\nwant=%q", string(plain), want)
	}
}

func TestResolveQQVideoFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/qq_getvinfo_shd_hls.json")
	if err != nil {
		t.Fatalf("读 fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		if r.Form.Get("vid") != "w41030yqiqq" || r.Form.Get("cid") != "mzc002000tqsinr" {
			t.Errorf("请求参数缺 vid/cid: %v", r.Form)
		}
		if r.Form.Get("cKey") == "" {
			t.Error("请求缺 cKey")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	old := qqAPIBase
	qqAPIBase = srv.URL + "/getvinfo"
	t.Cleanup(func() { qqAPIBase = old })

	res, err := ResolveQQVideo(context.Background(),
		"https://v.qq.com/x/cover/mzc002000tqsinr/w41030yqiqq.html", srv.Client())
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if res.Title != "第2期下：初舞台排位赛结束！谁能晋级二赛段" {
		t.Errorf("标题错: %q", res.Title)
	}
	if res.Duration != 6771 {
		t.Errorf("时长错: %d（td 是字符串 \"6771.22\"，需宽容解析）", res.Duration)
	}
	if res.VideoID != "w41030yqiqq" {
		t.Errorf("VideoID 错: %q", res.VideoID)
	}
	if res.Platform != "tencent" {
		t.Errorf("Platform 错: %q", res.Platform)
	}
	// 免费档位（fl.fi drm=0）: hd=标清(480P) / shd=准高清(720P)
	if len(res.Qualities) != 2 || res.Qualities[0] != "480P" || res.Qualities[1] != "720P" {
		t.Errorf("档位错: %v", res.Qualities)
	}
	// m3u8 = ui.url + hls.pt（真实拼装规则，来自 fixture）
	if !strings.Contains(res.MediaURL, "f322363.ts.m3u8?ver=4") {
		t.Errorf("MediaURL 不是 ui.url+hls.pt 拼装: %q", res.MediaURL)
	}
	if !strings.HasPrefix(res.MediaURL, "https://omexts.tc.qq.com/") {
		t.Errorf("MediaURL 前缀错: %q", res.MediaURL)
	}
}

func TestResolveQQVideoUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 真实错误形态（getinfo/getvinfo 家族：QZOutputJson= 包裹 + code/msg）
		_, _ = w.Write([]byte(`QZOutputJson={"ip":"221.227.74.78","s":"f","em":93,"exem":3,"msg":"这个视频被外星人劫走，暂时看不了了~","code":"93.3"};`))
	}))
	defer srv.Close()
	old := qqAPIBase
	qqAPIBase = srv.URL + "/getvinfo"
	t.Cleanup(func() { qqAPIBase = old })

	_, err := ResolveQQVideo(context.Background(),
		"https://v.qq.com/x/page/deadbeef.html", srv.Client())
	if err == nil {
		t.Fatal("上游错误应上抛")
	}
	if !strings.Contains(err.Error(), "这个视频被外星人劫走") {
		t.Errorf("错误应如实携带上游 msg: %v", err)
	}
}

func TestResolveQQVideoNotQQ(t *testing.T) {
	if _, err := ResolveQQVideo(context.Background(), "https://example.com/x/page/a.html", nil); err == nil {
		t.Fatal("非腾讯链接应拒绝")
	}
}

// itoa 测试专用（避免为断言引入 strconv 噪音）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
