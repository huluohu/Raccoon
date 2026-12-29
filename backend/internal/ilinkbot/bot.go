package ilinkbot

// bot.go：授权后的收消息长轮询（对齐官方 monitor 循环与 internal/tgbot 的形态）。
//
// 关键协议细节：
//   - get_updates_buf 游标必须随每次应答更新并持久化，重启续传不重不漏；
//   - 只处理「微信用户发的完整消息」（message_type=USER 且 state=FINISH），
//     GENERATING 半截与机器人自己的消息跳过；
//   - errcode/ret = -14 表示 token 失效：官方约定暂停 1 小时（session-guard），
//     恢复只能重新扫码——浣熊把它上报给状态层，由用户决定重新授权；
//   - 连续失败退避：3 次 → 30s，其余 2s。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// OnMessage 入站文本消息回调（from 为微信用户 ID 形如 xxx@im.wechat）。
// contextToken 原样带回即可回消息；空文本/非文本不会触发。
type OnMessage func(from, text, contextToken string)

// StaleTokenHook token 失效时的上报点（服务层置状态、提示重新扫码）。
type StaleTokenHook func()

// Bot ClawBot 收消息循环。
type Bot struct {
	client    *Client
	onMessage OnMessage
	onStale   StaleTokenHook
	// StatePath 游标持久化文件路径（空 = 不持久化，重启从最新消息开始）。
	StatePath string

	running atomic.Bool
}

// NewBot 构造；token 为扫码授权得到的 bot_token。
func NewBot(base, token, statePath string, onMessage OnMessage, onStale StaleTokenHook) *Bot {
	return &Bot{
		client:    NewClient(base, token),
		onMessage: onMessage,
		onStale:   onStale,
		StatePath: statePath,
	}
}

// Running 是否在轮询中。
func (b *Bot) Running() bool { return b.running.Load() }

// loadBuf / saveBuf 游标持久化（对齐官方 sync-buf：一文件一游标）。
func (b *Bot) loadBuf() string {
	if b.StatePath == "" {
		return ""
	}
	raw, err := os.ReadFile(b.StatePath)
	if err != nil || len(raw) == 0 {
		return ""
	}
	return string(raw)
}

func (b *Bot) saveBuf(buf string) {
	if b.StatePath == "" || buf == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(b.StatePath), 0o755); err == nil {
		_ = os.WriteFile(b.StatePath, []byte(buf), 0o600)
	}
}

// Run 阻塞式长轮询主循环；ctx 取消即退出。
func (b *Bot) Run(ctx context.Context) error {
	buf := b.loadBuf()
	nextTimeout := longPollTimeout
	failures := 0
	_ = b.client.NotifyStart(ctx)
	b.running.Store(true)
	defer b.running.Store(false)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resp, err := b.client.GetUpdates(ctx, buf)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures++
			if failures >= 3 {
				failures = 0
				if !sleepCtx(ctx, 30*time.Second) {
					return ctx.Err()
				}
			} else if !sleepCtx(ctx, 2*time.Second) {
				return ctx.Err()
			}
			continue
		}
		if resp.LongPollingTimeoutMS > 0 {
			nextTimeout = time.Duration(resp.LongPollingTimeoutMS) * time.Millisecond
		}
		if nextTimeout < longPollTimeout {
			nextTimeout = longPollTimeout
		}
		// 协议层错误：-14 = token 失效（官方 session-guard：暂停 1 小时）。
		if (resp.Ret != 0 && resp.Ret != ErrStaleToken) || (resp.Errcode != 0 && resp.Errcode != ErrStaleToken) {
			failures++
			if failures >= 3 {
				failures = 0
				if !sleepCtx(ctx, 30*time.Second) {
					return ctx.Err()
				}
			} else if !sleepCtx(ctx, 2*time.Second) {
				return ctx.Err()
			}
			continue
		}
		if resp.Ret == ErrStaleToken || resp.Errcode == ErrStaleToken {
			if b.onStale != nil {
				b.onStale()
			}
			// 暂停一小时——期间重试无意义；用户重新扫码会换掉 Bot。
			if !sleepCtx(ctx, time.Hour) {
				return ctx.Err()
			}
			continue
		}
		failures = 0
		if resp.UpdatesBuf != "" && resp.UpdatesBuf != buf {
			buf = resp.UpdatesBuf
			b.saveBuf(buf)
		}
		for i := range resp.Msgs {
			m := &resp.Msgs[i]
			// 只消费「用户发的完整文本消息」；其他类型（图片/文件等）与
			// GENERATING 半截消息、机器人自发消息一律跳过。
			if m.MessageType != MessageTypeUser || m.MessageState != MessageStateFinish {
				continue
			}
			text := m.Text()
			if text == "" || m.FromUserID == "" {
				continue
			}
			func() {
				defer func() {
					// 单条消息处理 panic 不拖垮整个轮询循环。
					_ = recover()
				}()
				b.onMessage(m.FromUserID, text, m.ContextToken)
			}()
		}
	}
}

// SendText 对外暴露回复能力（服务层在消息回调里回执用）。
func (b *Bot) SendText(ctx context.Context, to, text, contextToken string) error {
	if !b.running.Load() {
		return errors.New("ilinkbot: bot 未在运行，无法发送")
	}
	if to == "" || text == "" || contextToken == "" {
		return fmt.Errorf("ilinkbot: 发送参数不全（to/context_token 必填）")
	}
	return b.client.SendText(ctx, to, text, contextToken)
}

// sleepCtx 可被 ctx 取消打断的 sleep；返回 false 表示已取消。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
