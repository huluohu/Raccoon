//go:build live

package server

// wechat_qrlogin_live_test.go：视频号探针/会话的真机验证（-tags live）。
// 需要真实会话：WX_SESSION=<Cookie 头字符串>（扫码换来的 sessionid/wxuin…）。

import (
	"context"
	"os"
	"testing"
)

func TestLiveWeChatProbe(t *testing.T) {
	plain := os.Getenv("WX_SESSION")
	if plain == "" {
		t.Skip("WX_SESSION 未设置")
	}
	out := wechatAuthDataProbe(context.Background(), "wechat", plain)
	if out != ProbeOK {
		t.Fatalf("真实会话应判 ProbeOK，实际 %v", out)
	}
	t.Log("探针判活：OK")
	// 匿名对照：空 Cookie 必判 ProbeUnauthorized（真机 errCode=300330）。
	if out2 := wechatAuthDataProbe(context.Background(), "wechat", ""); out2 != ProbeUnauthorized {
		t.Fatalf("匿名应判 ProbeUnauthorized，实际 %v", out2)
	}
	t.Log("探针判死：OK")
}
