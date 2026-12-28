package server

// wechat_qrlogin_handler.go：微信视频号扫码登录（OAuth 扫码协议，免手动 Cookie）。
//
// 与 B 站扫码登录同构（qrlogin_handler.go）：后端申请二维码，前端只渲染；
// 手机确认后授权 code 换视频号助手会话，Cookie 加密进凭据中心，全程不经过
// 用户剪贴板。差异点：微信的二维码图由服务器端拉取（open.weixin.qq.com 的
// 码图直链有 Referer 校验，第三方页面直连不可靠），base64 直出给前端。
// 落库后的会话由凭据探针定期保活校验（credprobe 的 wechat 探针）。

import (
	"encoding/base64"
	"net/http"
	"time"

	"github.com/huluohu/raccoon/internal/httpx"
	"github.com/huluohu/raccoon/internal/store"
	"github.com/huluohu/raccoon/internal/wechatlogin"
)

// setupWeChatQRLogin 注册视频号扫码登录路由（挂在凭据域下）。
func (s *Server) setupWeChatQRLogin() {
	s.router.POST("/api/v1/credentials/wechat/qrcode/start", s.requireAuth(s.csrfForSession(s.handleWeChatQRStart)))
	s.router.POST("/api/v1/credentials/wechat/qrcode/poll", s.requireAuth(s.csrfForSession(s.handleWeChatQRPoll)))
}

// handleWeChatQRStart 申请二维码（图服务器端拉好，dataURL 直出）。
func (s *Server) handleWeChatQRStart(w http.ResponseWriter, r *http.Request) error {
	qr, err := wechatlogin.New(nil).GetLoginQR(r.Context())
	if err != nil {
		s.log.Warn("视频号二维码申请失败", map[string]any{"err": err.Error()})
		return httpx.BadGateway("视频号二维码申请失败: " + err.Error())
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"uuid":  qr.UUID,
			"image": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(qr.Image),
			// 微信扫码页有效期约 5 分钟（长轮询侧过期会明确报 expired）。
			"expires_in": 300,
		},
	})
	return nil
}

// handleWeChatQRPoll 长轮询扫码状态（单次长轮询，微信侧持连约 25s）。
// 确认后：授权 code 换会话 → 加密落凭据（platform=wechat，kind=session）。
func (s *Server) handleWeChatQRPoll(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		UUID string `json:"uuid"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	if req.UUID == "" {
		return httpx.Validation("uuid 不能为空")
	}
	client := wechatlogin.New(nil)
	st, code, err := client.PollLoginStatus(r.Context(), req.UUID)
	if err != nil {
		s.log.Warn("视频号扫码轮询失败", map[string]any{"err": err.Error()})
		return httpx.BadGateway("扫码状态查询失败: " + err.Error())
	}
	switch st {
	case wechatlogin.StatusWaiting:
		return s.writeQRStatus(w, "waiting_scan", "等待扫码")
	case wechatlogin.StatusScanned:
		return s.writeQRStatus(w, "scanned", "已扫码，请在微信上确认登录")
	case wechatlogin.StatusExpired:
		return s.writeQRStatus(w, "expired", "二维码已过期，请重新获取")
	case wechatlogin.StatusConfirmed:
		if s.vault == nil {
			return httpx.Internal("凭据加密模块未初始化")
		}
		cookie, err := client.ExchangeSession(r.Context(), code)
		if err != nil {
			s.log.Warn("视频号换会话失败", map[string]any{"err": err.Error()})
			return httpx.BadGateway("登录确认失败: " + err.Error())
		}
		cipher, err := s.vault.Encrypt([]byte(cookie))
		if err != nil {
			return httpx.Internal("凭据加密失败")
		}
		c := &store.Credential{
			Platform: "wechat",
			Kind:     "session",
			Label:    "视频号扫码登录 " + time.Now().Format("2006-01-02 15:04"),
		}
		if err := s.store.CreateCredential(c, cipher); err != nil {
			return httpx.Internal("凭据保存失败")
		}
		c.HasValue = true
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{"status": "success", "credential": c},
		})
		return nil
	}
	return s.writeQRStatus(w, "unknown", "未知状态")
}
