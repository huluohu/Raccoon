// Package resolve 国内短视频平台的自研解析层。
//
// 为什么需要它：yt-dlp 对国内短视频站的 extractor 老旧且风控一碰就碎，
// 「架构上兜底」不等于「能用」。本包用各平台公开可用的分享页/接口解析出
// 直链与元数据，交回引擎的下载管线（预览与下载共用同一份解析结果）。
//
// 铁律（2026-12-23 定，源于元宝桥接臆造接口的教训）：
//  1. 每个解析器必须有**线上抓来的真实响应**做 fixture（testdata/），
//     禁止凭想象写解析——先抓真数据，再写代码；
//  2. 失败必须如实分类（链接失效/风控/不支持/上游异常），不得谎报；
//  3. 线上改版时：先重抓 fixture，再改解析，测试永远对着真数据。
package resolve

import (
	"errors"
	"strings"
	"time"
)

// RequestTimeout 平台解析的默认 HTTP 超时：解析只取页面/JSON，不该等太久。
// 导出供引擎适配层构造同口径客户端。
const RequestTimeout = 20 * time.Second

// hostOfURL 提取 URL 主机名（小写）；非 http(s) 或解析失败返回空串。
// 与 engine 包的同名逻辑保持同一语义，但不反向 import（引擎适配层依赖本包）。
func hostOfURL(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return ""
	}
	rest := s[strings.Index(s, "://")+3:]
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.Index(rest, "@"); i >= 0 { // 去掉 userinfo
		rest = rest[i+1:]
	}
	if i := strings.Index(rest, ":"); i >= 0 { // 去掉端口
		rest = rest[:i]
	}
	return strings.ToLower(rest)
}

// Resolution 平台无关的解析结果，供引擎适配层转成 ResolveResult。
type Resolution struct {
	Platform    string // 平台标识（douyin/mgtv/…）
	VideoID     string // 平台原生 ID
	Title       string
	Description string
	Uploader    string
	Thumbnail   string
	Duration    int64    // 秒（0=未知）
	MediaURL    string   // 媒体直链（优先无水印/免费最高档）
	MediaURLs   []string // 全部媒体直链（组图/多视频帖；单媒体时与 MediaURL 一致）
	AiredAt     int64    // 发布时间 unix 秒（0=未知）
	Qualities   []string // 可用免费档位名（空=该平台不区分档位）
	IsImageSet  bool     // 图集形态（本层不支持下载，仅用于错误提示）
}

// 错误分类：引擎适配层据此映射成 EngineError，用户看到的每句话都要如实。
var (
	// ErrNotFound 链接失效/内容不存在。
	ErrNotFound = errors.New("内容不存在或已失效")
	// ErrRiskControl 平台返回风控页/验证码页（数据被拦）。
	ErrRiskControl = errors.New("平台风控拦截，稍后重试或降低频率")
	// ErrUnsupported 内容形态本层暂不支持（如图集）。
	ErrUnsupported = errors.New("该内容形态暂不支持")
	// ErrUpstream 上游网络/服务异常（超时、5xx、响应不可解析）。
	ErrUpstream = errors.New("上游服务异常")
	// ErrNotDouyin 非本平台链接（防误路由）。
	ErrNotDouyin = errors.New("非抖音链接")
	// ErrNotTelegram 非 Telegram 频道帖子链接（防误路由）。
	ErrNotTelegram = errors.New("非 Telegram 频道帖子链接")
)
