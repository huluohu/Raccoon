package resolve

// wechat_yuanbao_test.go：元宝解析通道的协议形状与错误映射（假端点，不触网）。
// 端点与鉴权错码的真机核对见 -tags live 的 TestLiveYuanbaoAnonymousProbe。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeYuanbao 全套替身：解析接口 + 预览接口。
func fakeYuanbao(t *testing.T, parseStatus int, parseBody string, feedBody string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/weixin/get_parse_result", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("T-Userid") == "" || !strings.Contains(r.Header.Get("Cookie"), "hy_token=") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"20000","message":"未知错误"}}`))
			return
		}
		// 契约锁：scene 必须是 JSON 数字（2026-12-29 真机教训——序列化成
		// 字符串 "1" 时元宝不报错、静默回空应答，链路「成功」地拿不到东西）。
		var bodyCheck struct {
			Scene any `json:"scene"`
		}
		_ = json.NewDecoder(r.Body).Decode(&bodyCheck)
		if _, isNum := bodyCheck.Scene.(float64); !isNum {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"scene-type"}}`))
			return
		}
		w.WriteHeader(parseStatus)
		_, _ = w.Write([]byte(parseBody))
	})
	mux.HandleFunc("/finder-preview/api/feed/get_feed_info", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RawQuery, "_rid=") || !strings.Contains(r.Header.Get("Referer"), "eid=") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated) // 真机形状：带凭据的预览应答是 201
		_, _ = w.Write([]byte(feedBody))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	yuanbaoAPIBase = ts.URL
	weChatPreviewPub = ts.URL
}

const cookieOK = "hy_user=u123; hy_token=tk456; other=x"

func TestYuanbaoResolve_MissingFields(t *testing.T) {
	fakeYuanbao(t, 200, `{}`, `{}`)
	if _, err := ResolveWeChatVideoViaYuanbao(context.Background(),
		"https://weixin.qq.com/sph/AbCdEf", "sessionid=x", nil); err == nil || !strings.Contains(err.Error(), "hy_user") {
		t.Fatalf("缺 hy_user/hy_token 应报字段名: %v", err)
	}
}

func TestYuanbaoResolve_AuthExpired(t *testing.T) {
	fakeYuanbao(t, 200, `{"error":{"code":"20000","message":"未知错误"}}`, ``)
	if _, err := ResolveWeChatVideoViaYuanbao(context.Background(),
		"https://weixin.qq.com/sph/AbCdEf", cookieOK, nil); err != YuanbaoAuthExpiredError {
		t.Fatalf("失效码 20000 应映射 YuanbaoAuthExpiredError: %v", err)
	}
}

func TestYuanbaoResolve_FullChain(t *testing.T) {
	// 真机形状：解析回 playable_url（query 携带 token+eid），带凭据重打预览出直链。
	fakeYuanbao(t, 200,
		`{"code":0,"data":{"playable_url":"https://channels.weixin.qq.com/finder-preview/pages/feed?token=TOK&eid=EID1"}}`,
		`{"errCode":0,"data":{"errMsg":{"type":0},"feedInfo":{"h264VideoInfo":{"videoUrl":"https://finder.video.qq.com/251/20304/stodownload?encfilekey=abc&token=xyz"}}}}`,
	)
	u, err := ResolveWeChatVideoViaYuanbao(context.Background(),
		"https://weixin.qq.com/sph/AbCdEf", cookieOK, nil)
	if err != nil {
		t.Fatalf("全链路应成功: %v", err)
	}
	if !strings.Contains(u, "stodownload?encfilekey=abc") {
		t.Fatalf("直链不符: %s", u)
	}
}

func TestYuanbaoResolve_VideoUnavailable(t *testing.T) {
	// 有登录态但这条不是视频（纯图文）：playable_url 为空。
	fakeYuanbao(t, 200, `{"code":0,"data":{}}`, ``)
	if _, err := ResolveWeChatVideoViaYuanbao(context.Background(),
		"https://weixin.qq.com/sph/AbCdEf", cookieOK, nil); err != ErrYuanbaoNoVideo {
		t.Fatalf("无视频应 ErrYuanbaoNoVideo: %v", err)
	}
}

func TestYuanbaoResolve_FeedErrMsg(t *testing.T) {
	// 凭据发了但预览接口回 errMsg（已删除/限制）。
	fakeYuanbao(t, 200,
		`{"code":0,"data":{"playable_url":"https://x/feed?token=T&eid=E"}}`,
		`{"errCode":0,"data":{"errMsg":{"type":1,"title":"<b>作品已删除</b>"},"feedInfo":{}}}`,
	)
	_, err := ResolveWeChatVideoViaYuanbao(context.Background(),
		"https://weixin.qq.com/sph/AbCdEf", cookieOK, nil)
	if err == nil || !strings.Contains(err.Error(), "作品已删除") {
		t.Fatalf("errMsg 应透出（去 HTML）: %v", err)
	}
}
