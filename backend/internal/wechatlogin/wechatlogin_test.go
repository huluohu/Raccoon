package wechatlogin

// wechatlogin_test.go：扫码协议的状态机与换会话解析（假端点，不触网）。
// 真机全链路验证见 live_manual_test.go 与 2026-12-28 的 /tmp 工件。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeQRPage 造 qrconnect 页面（含 uuid）+ 码图 + 长轮询 + 换会话四件套。
func fakeEndpoints(t *testing.T, pollBody string, exchangeCode int, exchangeBody string, withCookie bool) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/connect/qrconnect", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>window.redirect_uri="https://channels.weixin.qq.com/oauth?uuid=FAKEUUID123"</html>`))
	})
	mux.HandleFunc("/connect/qrcode/FAKEUUID123", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fake-jpeg-bytes"))
	})
	mux.HandleFunc("/connect/l/qrconnect", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(pollBody))
	})
	mux.HandleFunc("/auth/auth_with_oauth", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RawQuery, "data=") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if withCookie {
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-fake%2B", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "wxuin", Value: "42", Path: "/"})
		}
		w.WriteHeader(exchangeCode)
		_, _ = w.Write([]byte(exchangeBody))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	QrConnectURL = ts.URL + "/connect/qrconnect"
	QrImageBaseURL = ts.URL + "/connect/qrcode/"
	LongPollBaseURL = ts.URL + "/connect/l/qrconnect"
	ExchangeURL = ts.URL + "/auth/auth_with_oauth"
}

func TestGetLoginQR(t *testing.T) {
	fakeEndpoints(t, "", 201, `{}`, false)
	qr, err := New(nil).GetLoginQR(context.Background())
	if err != nil {
		t.Fatalf("GetLoginQR: %v", err)
	}
	if qr.UUID != "FAKEUUID123" || len(qr.Image) == 0 {
		t.Fatalf("二维码不完整: %+v", qr)
	}
}

func TestPollLoginStatus_States(t *testing.T) {
	cases := []struct {
		body  string
		want  LoginStatus
		codeW string
	}{
		{"window.wx_errcode='408';window.wx_code='';", StatusWaiting, ""},
		{"window.wx_errcode='404';window.wx_code='';", StatusScanned, ""},
		{"window.wx_errcode='405';window.wx_code='abc123';", StatusConfirmed, "abc123"},
		{"window.wx_errcode='402';window.wx_code='';", StatusExpired, ""},
	}
	for _, tc := range cases {
		fakeEndpoints(t, tc.body, 201, `{}`, false)
		st, code, err := New(nil).PollLoginStatus(context.Background(), "FAKEUUID123")
		if err != nil {
			t.Fatalf("poll %q: %v", tc.body, err)
		}
		if st != tc.want || code != tc.codeW {
			t.Errorf("body=%q → (%v,%q) want (%v,%q)", tc.body, st, code, tc.want, tc.codeW)
		}
	}
}

func TestExchangeSession_Success(t *testing.T) {
	// 真机形状：201 + Set-Cookie(sessionid/wxuin) + {"errCode":0}。
	fakeEndpoints(t, "", http.StatusCreated, `{"errCode":0,"data":{}}`, true)
	cookie, err := New(nil).ExchangeSession(context.Background(), "good-code")
	if err != nil {
		t.Fatalf("ExchangeSession: %v", err)
	}
	if !strings.Contains(cookie, "sessionid=sess-fake%2B") || !strings.Contains(cookie, "wxuin=42") {
		t.Fatalf("Cookie 头不完整: %q", cookie)
	}
}

func TestExchangeSession_RejectedCode(t *testing.T) {
	// 真机形状：code 无效 → {"errCode":10008,"errMsg":"Param error"}。
	fakeEndpoints(t, "", http.StatusCreated, `{"errMsg":"Param error","errCode":10008,"desc":"参数错误"}`, false)
	if _, err := New(nil).ExchangeSession(context.Background(), "stale-code"); err == nil {
		t.Fatal("过期 code 应报错")
	}
}

func TestExchangeSession_NoCookie(t *testing.T) {
	fakeEndpoints(t, "", http.StatusCreated, `{"errCode":0,"data":{}}`, false)
	if _, err := New(nil).ExchangeSession(context.Background(), "good"); err == nil {
		t.Fatal("成功但无 Set-Cookie 应报错")
	}
}
