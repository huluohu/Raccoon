//go:build live

package wechatlogin

import (
	"context"
	"os"
	"testing"
	"time"
)

// 实码验证：GetLoginQR 出真二维码并存盘（手机扫码用），
// 然后长轮询至确认（或超时），打印状态迁移轨迹。
func TestLiveQRGenerate(t *testing.T) {
	c := New(nil)
	qr, err := c.GetLoginQR(context.Background())
	if err != nil {
		t.Fatalf("GetLoginQR: %v", err)
	}
	os.WriteFile("/tmp/wx_login_qr.jpg", qr.Image, 0o644)
	t.Logf("uuid=%s image=%d bytes -> /tmp/wx_login_qr.jpg", qr.UUID, len(qr.Image))
}

// 独立的长轮询测试：从已有 uuid 轮询（配合扫码）。
func TestLivePoll(t *testing.T) {
	uuid := os.Getenv("WX_QR_UUID")
	if uuid == "" {
		t.Skip("WX_QR_UUID 未设置")
	}
	c := New(nil)
	deadline := time.Now().Add(110 * time.Second)
	for time.Now().Before(deadline) {
		st, code, err := c.PollLoginStatus(context.Background(), uuid)
		if err != nil {
			t.Logf("poll err: %v", err)
		} else {
			t.Logf("status=%s code=%q", st, code)
			if st == StatusConfirmed {
				os.WriteFile("/tmp/wx_code.txt", []byte(code), 0o644)
				return
			}
		}
		time.Sleep(800 * time.Millisecond)
	}
	t.Log("轮询窗口结束（未确认）")
}
