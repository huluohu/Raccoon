package resolve

// wechat_channels_test.go：视频号分享链接元数据解析，断言对着**线上真实响应**
// （testdata/wechat_feed_info.json，2026-12-23 真浏览器抓取）。
//
// 铁律提醒：本解析器只承诺元数据。Web 预览面（2026-12-23 枚举）只有
// get_feed_info / get_userpage 两个端点，不提供视频流——测试不得臆造流字段。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestIsWeChatShareURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://weixin.qq.com/sph/AjVwphyfDH", true},
		{"https://channels.weixin.qq.com/finder-preview/pages/sph?id=AjVwphyfDH", true},
		{"https://weixin.qq.com/cgi-bin/foo", false},                     // 微信其他页面
		{"https://finder.video.qq.com/251/20304/stodownload?x=1", false}, // 直链不是分享链接
		{"https://v.qq.com/x/page/abc.html", false},
	}
	for _, c := range cases {
		if got := IsWeChatShareURL(c.url); got != c.want {
			t.Errorf("IsWeChatShareURL(%s)=%v want %v", c.url, got, c.want)
		}
	}
}

func TestParseWeChatShareID(t *testing.T) {
	if got := ParseWeChatShareID("https://weixin.qq.com/sph/AjVwphyfDH"); got != "AjVwphyfDH" {
		t.Errorf("短链 id 错: %q", got)
	}
	if got := ParseWeChatShareID("https://channels.weixin.qq.com/finder-preview/pages/sph?id=AjVwphyfDH"); got != "AjVwphyfDH" {
		t.Errorf("预览页 id 错: %q", got)
	}
	if got := ParseWeChatShareID("https://weixin.qq.com/"); got != "" {
		t.Errorf("非分享链接应得空 id: %q", got)
	}
}

func TestResolveWeChatChannelsFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/wechat_feed_info.json")
	if err != nil {
		t.Fatalf("读 fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("应为 POST，实得 %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/feed/get_feed_info") {
			t.Errorf("路径错: %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		if !strings.Contains(body, `"shortUri":"AjVwphyfDH"`) {
			t.Errorf("body 缺 shortUri: %s", body)
		}
		if !strings.Contains(body, `"generalToken":""`) {
			t.Errorf("body 缺 generalToken（空串即可，无需登录）: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	old := weChatPreviewAPIBase
	weChatPreviewAPIBase = srv.URL + "/finder-preview/api"
	t.Cleanup(func() { weChatPreviewAPIBase = old })

	res, err := ResolveWeChatChannels(context.Background(),
		"https://weixin.qq.com/sph/AjVwphyfDH", srv.Client())
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if res.Platform != "wechat" || res.VideoID != "AjVwphyfDH" {
		t.Errorf("Platform/VideoID 错: %+v", res)
	}
	if !strings.Contains(res.Title, "韩立又打猴子了") {
		t.Errorf("标题应为文案 description: %q", res.Title)
	}
	if res.Uploader != "雾里小妖怪" {
		t.Errorf("作者错: %q", res.Uploader)
	}
	if res.AiredAt != 1797960052 {
		t.Errorf("发布时间错: %d", res.AiredAt)
	}
	if !strings.Contains(res.Thumbnail, "finder.video.qq.com") {
		t.Errorf("封面 URL 错: %q", res.Thumbnail)
	}
	// 诚实边界：本解析器不产出 MediaURL（Web 面没有流接口）
	if res.MediaURL != "" {
		t.Errorf("分享链接解析不应臆造媒体流: %q", res.MediaURL)
	}
}

func TestResolveWeChatChannelsRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 真实拒绝形态（2026-12-23 实测）
		_, _ = w.Write([]byte(`{"errCode":-1,"errMsg":"permission verification failed","error":null}`))
	}))
	defer srv.Close()
	old := weChatPreviewAPIBase
	weChatPreviewAPIBase = srv.URL + "/finder-preview/api"
	t.Cleanup(func() { weChatPreviewAPIBase = old })

	_, err := ResolveWeChatChannels(context.Background(),
		"https://weixin.qq.com/sph/ExpiredID", srv.Client())
	if err == nil {
		t.Fatal("接口拒绝应上抛")
	}
	if !strings.Contains(err.Error(), "permission verification failed") {
		t.Errorf("错误应如实携带上游 errMsg: %v", err)
	}
}
