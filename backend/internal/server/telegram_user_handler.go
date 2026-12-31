package server

// telegram_user_handler.go：Telegram 账号扫码登录（MTProto 登录态）。
//
// 公开页下不了的频道帖子（网页端封禁展示/私有）靠登录会话下载。
// 扫码流程在 internal/tguser：后端生成 tg://login 二维码，前端渲染
// 并轮询状态；会话文件落数据目录，不经前端、不进日志。

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/huluohu/raccoon/internal/engine"
	"github.com/huluohu/raccoon/internal/httpx"
	"github.com/huluohu/raccoon/internal/tguser"
)

// tgUserFallback 把 tguser.Manager 适配到 engine 的回退接口。
type tgUserFallback struct{ m *tguser.Manager }

func (f tgUserFallback) LoggedIn() bool { return f.m.LoggedIn() }

func (f tgUserFallback) DownloadPost(ctx context.Context, channel string, postID int, destDir string,
	nameFor func(title string, index int, ext string) string,
	progress func(downloaded, total int64)) ([]engine.TelegramPostFile, error) {
	got, err := f.m.DownloadPost(ctx, channel, postID, destDir, nameFor, progress)
	if err != nil {
		return nil, err
	}
	out := make([]engine.TelegramPostFile, 0, len(got))
	for _, g := range got {
		out = append(out, engine.TelegramPostFile{Path: g.Path, Size: g.Size, Title: g.Title})
	}
	return out, nil
}

// setupTelegramUser 装配扫码登录管理器并注册路由。
// 必须在 setupTasks 之前调用（引擎回退注入在 setupTasks 里取 s.tgUser）。
func (s *Server) setupTelegramUser() {
	s.tgUser = tguser.New(s.cfg.GetString("storage.data_dir"), func() (int, string) {
		id, _ := strconv.Atoi(strings.TrimSpace(s.cfg.GetString("telegram.api_id")))
		return id, s.cfg.GetString("telegram.api_hash")
	}, func() (string, bool) {
		// MTProto 跟随全局 net.proxy +「使用代理」开关；现读配置，
		// 卡片拨开关后下一次扫码立即生效，不用重启。
		return s.cfg.GetString("net.proxy"), s.cfg.GetBool("telegram.use_proxy")
	})
	s.router.GET("/api/v1/integrations/telegram/user/status", s.requireAuth(s.handleTGUserStatus))
	s.router.POST("/api/v1/integrations/telegram/user/qrcode/start", s.requireAuth(s.csrfForSession(s.handleTGUserQRStart)))
	s.router.GET("/api/v1/integrations/telegram/user/qrcode/status", s.requireAuth(s.handleTGUserStatus))
	s.router.POST("/api/v1/integrations/telegram/user/logout", s.requireAuth(s.csrfForSession(s.handleTGUserLogout)))
}

func (s *Server) handleTGUserStatus(w http.ResponseWriter, r *http.Request) error {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": s.tgUser.Status()})
	return nil
}

func (s *Server) handleTGUserQRStart(w http.ResponseWriter, r *http.Request) error {
	if err := s.tgUser.StartQR(); err != nil {
		s.log.Warn("Telegram 扫码登录启动失败", map[string]any{"err": err.Error()})
		return httpx.Internal("扫码登录启动失败: " + err.Error())
	}
	st := s.tgUser.Status()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"state": st.State, "url": st.QRURL, "expires_in": st.ExpiresIn,
	}})
	return nil
}

func (s *Server) handleTGUserLogout(w http.ResponseWriter, r *http.Request) error {
	if err := s.tgUser.Logout(r.Context()); err != nil {
		return httpx.Internal("退出登录失败: " + err.Error())
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"logged_in": false}})
	return nil
}
