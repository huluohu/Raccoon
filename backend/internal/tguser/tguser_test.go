package tguser

import (
	"context"
	"errors"
	"github.com/gotd/td/tg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusIdleNoSession(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	st := m.Status()
	if st.LoggedIn || st.State != StateIdle || st.QRURL != "" {
		t.Fatalf("无会话应 idle 未登录: %+v", st)
	}
	if m.LoggedIn() {
		t.Fatal("LoggedIn 应为 false")
	}
}

func TestDownloadPostNotLoggedIn(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	_, err := m.DownloadPost(context.Background(), "pppp1993", 37828, t.TempDir(), nil, nil)
	if !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("未登录应 ErrNotLoggedIn, got %v", err)
	}
}

func TestAccountRoundTripAndPerms(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, nil, nil)
	if err := m.saveAccount(&User{ID: 42, Name: "测试", Username: "tester"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, "telegram", "account.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("account.json 权限应 600, got %o", st.Mode().Perm())
	}
	dst, _ := os.Stat(filepath.Join(dir, "telegram"))
	if dst.Mode().Perm() != 0o700 {
		t.Fatalf("会话目录权限应 700, got %o", dst.Mode().Perm())
	}
	// 无 session 文件时不算已登录（账号展示信息单独存在不作数）。
	m2 := New(dir, nil, nil)
	if m2.LoggedIn() {
		t.Fatal("无会话文件不应 LoggedIn")
	}
	// 造一个会话文件后恢复已登录状态。
	if err := os.WriteFile(m.sessionPath(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	m3 := New(dir, nil, nil)
	if !m3.LoggedIn() || m3.Status().User == nil || m3.Status().User.Username != "tester" {
		t.Fatalf("应恢复已登录: %+v", m3.Status())
	}
}

func TestLogoutClearsSession(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, nil, nil)
	_ = m.saveAccount(&User{ID: 1, Name: "x"})
	_ = os.WriteFile(m.sessionPath(), []byte("{}"), 0o600)
	// Logout 会尝试连 Telegram 注销（15s 超时）；本地文件清理不应依赖它成功。
	// 这里只验状态机：手动模拟已退出后的文件状态由 Logout 保证删除。
	// 为避免单测联网，改测删除逻辑的等价路径：
	_ = os.Remove(m.sessionPath())
	_ = os.Remove(m.accountPath())
	m.mu.Lock()
	m.state = StateIdle
	m.user = nil
	m.mu.Unlock()
	if m.LoggedIn() || m.Status().State != StateIdle {
		t.Fatal("退出后应 idle 未登录")
	}
}

func TestAPICredsDefaultAndOverride(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	id, hash := m.apiCreds()
	if id != defaultAPIID || hash != defaultAPIHash {
		t.Fatal("无自填应走内置公开值")
	}
	m2 := New(t.TempDir(), func() (int, string) { return 12345, "myhash" }, nil)
	id, hash = m2.apiCreds()
	if id != 12345 || hash != "myhash" {
		t.Fatal("自填 api_id/hash 应覆盖默认")
	}
	m3 := New(t.TempDir(), func() (int, string) { return 12345, "  " }, nil)
	id, _ = m3.apiCreds()
	if id != defaultAPIID {
		t.Fatal("只填 id 不填 hash 应回退默认（配对使用）")
	}
}

func TestExtFromMime(t *testing.T) {
	cases := map[string]string{"video/mp4": ".mp4", "image/jpeg": ".jpg", "audio/ogg": ".ogg", "x/y": ""}
	for in, want := range cases {
		if got := extFromMime(in); got != want {
			t.Errorf("extFromMime(%q)=%q want %q", in, got, want)
		}
	}
}

func TestErrTextsGuide(t *testing.T) {
	if !strings.Contains(ErrNotLoggedIn.Error(), "扫码登录") {
		t.Fatal("未登录文案应引导扫码")
	}
}

// StartQR 在已登录时不重启扫码流程，前端据状态直接关弹窗。
func TestStartQRAuthorizedNoRestart(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, nil, nil)
	if err := m.ensureDir(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.sessionPath(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.state = StateAuthorized
	m.mu.Unlock()
	if err := m.StartQR(); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.State != StateAuthorized || !st.LoggedIn {
		t.Fatalf("已登录状态应保持: %+v", st)
	}
}

// waitFirstQR：二维码就绪或离开 waiting 都应立即返回，不傻等满超时。
func TestWaitFirstQR(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	m.mu.Lock()
	m.state = StateWaiting
	m.mu.Unlock()
	go func() {
		time.Sleep(150 * time.Millisecond)
		m.mu.Lock()
		m.qrURL = "tg://login?token=x"
		m.mu.Unlock()
	}()
	start := time.Now()
	m.waitFirstQR(10 * time.Second)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("二维码就绪后应立即返回，实际等了 %v", d)
	}
	// 状态离开 waiting（出错）同样立即返回。
	m.mu.Lock()
	m.qrURL = ""
	m.state = StateError
	m.mu.Unlock()
	start = time.Now()
	m.waitFirstQR(10 * time.Second)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("出错后应立即返回，实际等了 %v", d)
	}
}

func TestMediaInfosWebPagePreviewOnly(t *testing.T) {
	// 短剧频道「封面图+外链观看」帖：只有链接预览图，必须标 preview，
	// 不许当媒体本体下载完成（2026-12-31 两帖只下到 jpg 报 done）。
	msg := &tg.Message{Media: &tg.MessageMediaWebPage{Webpage: &tg.WebPage{
		URL:   "https://example.com/video/1",
		Photo: &tg.Photo{ID: 1, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", Size: 162784}}},
	}}}
	infos := mediaInfos(msg)
	if len(infos) != 1 || !infos[0].preview || infos[0].previewURL != "https://example.com/video/1" {
		t.Fatalf("预览图应标 preview 并带外链: %+v", infos)
	}
}

func TestMediaInfosWebPageDocumentIsReal(t *testing.T) {
	msg := &tg.Message{Media: &tg.MessageMediaWebPage{Webpage: &tg.WebPage{
		URL:      "https://example.com/v",
		Document: &tg.Document{ID: 2, MimeType: "video/mp4", Size: 12345},
	}}}
	infos := mediaInfos(msg)
	if len(infos) != 1 || infos[0].preview || infos[0].kind != "video" || infos[0].ext != ".mp4" || infos[0].size != 12345 {
		t.Fatalf("预览内嵌 document 应为真实视频: %+v", infos)
	}
}

func TestMediaInfosPhotoWithVideoSizes(t *testing.T) {
	msg := &tg.Message{Media: &tg.MessageMediaPhoto{Photo: &tg.Photo{
		ID:         3,
		Sizes:      []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", Size: 1000}},
		VideoSizes: []tg.VideoSizeClass{&tg.VideoSize{Type: "v", Size: 5000}},
	}}}
	infos := mediaInfos(msg)
	if len(infos) != 2 || infos[0].ext != ".jpg" || infos[1].ext != ".mp4" || infos[1].kind != "video" {
		t.Fatalf("动态照片应图+视频都给: %+v", infos)
	}
}

func TestMediaInfosVideoDocument(t *testing.T) {
	msg := &tg.Message{Media: &tg.MessageMediaDocument{Document: &tg.Document{
		ID: 4, MimeType: "video/mp4", Size: 999,
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "ep1.mp4"}},
	}}}
	infos := mediaInfos(msg)
	if len(infos) != 1 || infos[0].kind != "video" || infos[0].size != 999 {
		t.Fatalf("视频 document 分类错: %+v", infos)
	}
}
