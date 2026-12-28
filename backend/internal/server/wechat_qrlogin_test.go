package server

// wechat_qrlogin_test.go：视频号扫码登录端到端（假微信端点 + 真路由 + 真凭据中心）。
//
// 验收点：start 返回 uuid 与码图 dataURL；poll 各状态语义正确；
// 确认后 code 换会话、凭据加密落库，API 永不回 Cookie 明文。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/wechatlogin"
)

// fakeWeChatEndpoints 造扫码四件套：qrconnect 页 / 码图 / 长轮询 / 换会话。
func fakeWeChatEndpoints(t *testing.T, pollBody, exchangeBody string, exchangeCookie bool) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/connect/qrconnect", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>window.redirect_uri="https://channels.weixin.qq.com/oauth?uuid=UUIDXYZ"</html>`))
	})
	mux.HandleFunc("/connect/qrcode/UUIDXYZ", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("jpeg"))
	})
	mux.HandleFunc("/connect/l/qrconnect", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(pollBody))
	})
	mux.HandleFunc("/auth/auth_with_oauth", func(w http.ResponseWriter, r *http.Request) {
		if exchangeCookie {
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-fake", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "wxuin", Value: "42", Path: "/"})
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(exchangeBody))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	wechatlogin.QrConnectURL = ts.URL + "/connect/qrconnect"
	wechatlogin.QrImageBaseURL = ts.URL + "/connect/qrcode/"
	wechatlogin.LongPollBaseURL = ts.URL + "/connect/l/qrconnect"
	wechatlogin.ExchangeURL = ts.URL + "/auth/auth_with_oauth"
}

func weChatQREnv(t *testing.T, pollBody, exchangeBody string, exchangeCookie bool) (baseURL string, cookie *http.Cookie, csrf string) {
	t.Helper()
	fakeWeChatEndpoints(t, pollBody, exchangeBody, exchangeCookie)
	_, baseURL, user, pass := newSecEnv(t)
	cookie, csrf = secLoginSession(t, baseURL, user, pass)
	return baseURL, cookie, csrf
}

func TestWeChatQRStart(t *testing.T) {
	baseURL, cookie, csrf := weChatQREnv(t, "", `{}`, false)
	code, body, _ := secDoBody(t, http.MethodPost, baseURL+"/api/v1/credentials/wechat/qrcode/start", "{}",
		secOpts{cookie: cookie, csrf: csrf})
	if code != http.StatusOK {
		t.Fatalf("start 应 200，实际 %d（body: %s）", code, body)
	}
	var out struct {
		Data struct {
			UUID  string `json:"uuid"`
			Image string `json:"image"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("解析失败: %v（body: %s）", err, body)
	}
	if out.Data.UUID == "" || !strings.HasPrefix(out.Data.Image, "data:image/jpeg;base64,") {
		t.Fatalf("二维码不完整: %s", body)
	}
}

func TestWeChatQRPoll_WaitingAndScanned(t *testing.T) {
	for _, tc := range []struct {
		body string
		want string
	}{
		{"window.wx_errcode='408';window.wx_code='';", "waiting_scan"},
		{"window.wx_errcode='404';window.wx_code='';", "scanned"},
	} {
		baseURL, cookie, csrf := weChatQREnv(t, tc.body, `{}`, false)
		code, body, _ := secDoBody(t, http.MethodPost, baseURL+"/api/v1/credentials/wechat/qrcode/poll",
			`{"uuid":"UUIDXYZ"}`, secOpts{cookie: cookie, csrf: csrf})
		if code != http.StatusOK || !strings.Contains(body, `"status":"`+tc.want+`"`) {
			t.Errorf("poll %q → %d %s，want status=%s", tc.body, code, body, tc.want)
		}
	}
}

func TestWeChatQRPoll_ConfirmedStoresCredential(t *testing.T) {
	// 真机形状：确认（405+code）→ 换会话 201+Set-Cookie+errCode0。
	baseURL, cookie, csrf := weChatQREnv(t,
		"window.wx_errcode='405';window.wx_code='the-code';",
		`{"errCode":0,"data":{}}`, true)
	code, body, _ := secDoBody(t, http.MethodPost, baseURL+"/api/v1/credentials/wechat/qrcode/poll",
		`{"uuid":"UUIDXYZ"}`, secOpts{cookie: cookie, csrf: csrf})
	if code != http.StatusOK || !strings.Contains(body, `"status":"success"`) {
		t.Fatalf("确认后应 success，实际 %d %s", code, body)
	}
	// 凭据已落库且明文永不外泄。
	code, body, _ = secDoBody(t, http.MethodGet, baseURL+"/api/v1/credentials", "", secOpts{cookie: cookie, csrf: csrf})
	if code != http.StatusOK {
		t.Fatalf("凭据列表应 200，实际 %d", code)
	}
	if !strings.Contains(body, `"platform":"wechat"`) {
		t.Fatalf("列表应有 wechat 凭据: %s", body)
	}
	if strings.Contains(body, "sess-fake") {
		t.Fatal("凭据 API 泄漏了 Cookie 明文")
	}
}

func TestWeChatQRPoll_ExpiredCodeRejected(t *testing.T) {
	// 真机形状：code 过期 → 换会话端点 errCode=10008，poll 返回 502 语义。
	baseURL, cookie, csrf := weChatQREnv(t,
		"window.wx_errcode='405';window.wx_code='stale';",
		`{"errMsg":"Param error","errCode":10008}`, false)
	code, body, _ := secDoBody(t, http.MethodPost, baseURL+"/api/v1/credentials/wechat/qrcode/poll",
		`{"uuid":"UUIDXYZ"}`, secOpts{cookie: cookie, csrf: csrf})
	if code != http.StatusBadGateway {
		t.Fatalf("过期 code 应 502，实际 %d %s", code, body)
	}
}
