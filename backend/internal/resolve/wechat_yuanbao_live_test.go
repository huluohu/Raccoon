//go:build live

package resolve

// wechat_yuanbao_live_test.go：元宝解析通道的真机验证（-tags live）。
//
// TestLiveYuanbaoAnonymousProbe 不需要任何凭据：匿名打解析端点应回
// HTTP 401 + error.code=20000——钉死「端点存在 + 鉴权门形状」。
// TestLiveYuanbaoFullChain 需要真元宝 Cookie（YUANBAO_COOKIE 环境变量，
// 含 hy_user/hy_token）才跑全链路。

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestLiveYuanbaoAnonymousProbe(t *testing.T) {
	hc := &http.Client{Timeout: 20 * time.Second}
	// 匿名（无 hy_user/hy_token）→ 应判 YuanbaoAuthExpiredError。
	_, err := ResolveWeChatVideoViaYuanbao(context.Background(),
		"https://weixin.qq.com/sph/AjVwphyfDH", "", hc)
	if !errors.Is(err, YuanbaoAuthExpiredError) {
		t.Fatalf("匿名应判 YuanbaoAuthExpiredError，实际 %v", err)
	}
	t.Log("匿名探针：端点存在且鉴权门形状一致")
}

func TestLiveYuanbaoFullChain(t *testing.T) {
	cookie := os.Getenv("YUANBAO_COOKIE")
	if cookie == "" {
		t.Skip("YUANBAO_COOKIE 未设置")
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	u, err := ResolveWeChatVideoViaYuanbao(context.Background(),
		"https://weixin.qq.com/sph/AjVwphyfDH", cookie, hc)
	if err != nil {
		t.Fatalf("全链路: %v", err)
	}
	t.Logf("直链: %s", u[:80])
}
