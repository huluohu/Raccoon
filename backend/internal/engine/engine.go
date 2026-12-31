package engine

// engine.go：引擎装配与启动自检（docs/08 W1.6）。
//
// 自检语义：yt-dlp 必须可用（缺失 → ENGINE_UNAVAILABLE 503，/health 降级）；
// ffmpeg 缺失仅降级提示（不需合并的源仍可下载）；
// gallery-dl 缺失只影响图片类站点（按需自检，不阻断启动）。

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/huluohu/raccoon/internal/resolve"
)

// Set 引擎集合。
type Set struct {
	YTDLP      *YTDLP
	GalleryDL  *GalleryDL
	WeChat     *WeChatEngine   // 微信视频号（分享链接元数据 + finder 直链下载）
	Douyin     *DouyinEngine   // 抖音（自研解析 internal/resolve）
	MGTV       *MgtvEngine     // 芒果TV（自研解析，免费内容免登录）
	Tencent    *TencentEngine  // 腾讯视频（自研解析，免费内容免登录）
	Telegram   *TelegramEngine // Telegram 频道帖子（自研解析 embed 公开页）
	Webpage    *WebpageEngine  // 存网页（普通网页 → 单 HTML/Markdown/截图）
	Live       *LiveEngine     // 斗鱼/虎牙直播（自研取流 + ffmpeg 分段）
	FFmpegBin  string          // 可为空（降级）
	FFprobeBin string          // 可为空（降级）；由 NewSet 自动探测，与 ffmpeg 同目录
	ffmpegErr  error           // 缓存 ffmpeg 自检结果
	ffmpedDone bool
}

// NewSet 构造；路径为空时自动探测。
func NewSet(ytdlpBin, ffmpegBin string) *Set {
	if ytdlpBin == "" {
		ytdlpBin = Lookup("yt-dlp")
	}
	if ffmpegBin == "" {
		ffmpegBin = Lookup("ffmpeg")
	}
	// ffprobe 通常与 ffmpeg 同目录（静态构建包含两个二进制）。
	ffprobeBin := ffprobeNext(ffmpegBin)
	ytdlp := NewYTDLP(ytdlpBin, ffmpegBin)
	return &Set{
		YTDLP:      ytdlp,
		GalleryDL:  NewGalleryDL(Lookup("gallery-dl")),
		WeChat:     NewWeChatEngine(ytdlp),
		Douyin:     NewDouyinEngine(ytdlp),
		MGTV:       NewMgtvEngine(ytdlp),
		Tencent:    NewTencentEngine(ytdlp),
		Telegram:   NewTelegramEngine(ytdlp),
		Webpage:    NewWebpageEngine(),
		Live:       NewLiveEngine(ffmpegBin),
		FFmpegBin:  ffmpegBin,
		FFprobeBin: ffprobeBin,
	}
}

// ffprobeNext 从 ffmpeg 路径推断 ffprobe 路径（同目录同名前缀替换）。
// 找不到时返回空串（降级：产物校验跳过）。
func ffprobeNext(ffmpegBin string) string {
	if ffmpegBin == "" {
		return Lookup("ffprobe")
	}
	dir := filepath.Dir(ffmpegBin)
	candidate := filepath.Join(dir, "ffprobe")
	if isRegularFile(candidate) {
		return candidate
	}
	return Lookup("ffprobe")
}

// CheckAll 启动自检：yt-dlp 必须可用（失败即不可启动下载域）；
// ffmpeg / gallery-dl 缺失只记录降级（不阻断）。
func (s *Set) CheckAll() error {
	return s.YTDLP.Available()
}

// EngineFor 按 URL 选引擎。
//
// 路由依据是站点类型而非平台名单：微信视频号走 WeChatEngine，
// 图片/图集类站点走 gallery-dl，视频/音频站点走 yt-dlp。
// 判不准时一律回 yt-dlp —— 它的 extractor 覆盖面更广，回退不会让任务直接失败。
func (s *Set) EngineFor(rawURL string) Engine {
	if IsWeChatChannelsURL(rawURL) && s.WeChat != nil {
		return s.WeChat
	}
	// 直链媒体必须先于域名判定：gallery-dl 对视频文件没有 extractor，
	// i.redd.it/xxx.mp4 这类「图站域名 + 媒体直链」按域名路由必失败。
	if IsDirectMediaURL(rawURL) {
		return s.YTDLP
	}
	// 抖音视频页/短链：自研解析（分享页无需凭据）；其余抖音形态回退 yt-dlp。
	if s.Douyin != nil && resolve.IsDouyinURL(rawURL) {
		return s.Douyin
	}
	// 芒果TV 单集页：自研三步解析（免登录拿免费档 m3u8）；系列页回退 yt-dlp。
	if s.MGTV != nil && resolve.IsMgtvURL(rawURL) {
		return s.MGTV
	}
	// 腾讯视频单集页：自研解析（免登录拿免费档 m3u8 + 真实标题）；系列页回退 yt-dlp。
	if s.Tencent != nil && resolve.IsQQVideoURL(rawURL) {
		return s.Tencent
	}
	// Telegram 频道帖子：自研解析 embed 公开页；频道主页/邀请链接回退 yt-dlp。
	if s.Telegram != nil && resolve.IsTelegramURL(rawURL) {
		return s.Telegram
	}
	// 斗鱼/虎牙直播间：自研取流（yt-dlp 斗鱼提取器失效、虎牙下载 403，2026-12-31 实测）。
	if s.Live != nil {
		if _, _, ok := resolve.IsLivePlatformURL(rawURL); ok {
			return s.Live
		}
	}
	if IsGalleryURL(rawURL) {
		return s.GalleryDL
	}
	// 普通网页（博客/文档/新闻等无平台 extractor 的页面）走存网页引擎：
	// yt-dlp generic 对这类页面只会报 Unsupported URL，存档才是用户要的。
	if s.Webpage != nil && IsWebpageURL(rawURL) {
		return s.Webpage
	}
	return s.YTDLP
}

// EngineForKind 按任务 kind 选引擎：kind=webpage 强制存网页（用户显式选
// 「存网页」模式时，哪怕是已知平台链接也按网页存）；其余按 URL 路由。
func (s *Set) EngineForKind(kind, rawURL string) Engine {
	if kind == "webpage" && s.Webpage != nil {
		return s.Webpage
	}
	return s.EngineFor(rawURL)
}

// GalleryAvailable gallery-dl 自检（图片类任务提交前调用，缺失时该任务失败而非全局失败）。
func (s *Set) GalleryAvailable() error {
	return s.GalleryDL.Available()
}

// PlatformGuess 从 URL 推断平台标识（创建任务时落库；解析成功后以 extractor 为准覆盖）。
func PlatformGuess(rawURL string) string { return platformOf("", rawURL) }

// Lookup 查找二进制：PATH > 常见安装位置（含用户 ~/bin，供开发机无 brew 环境）。
func Lookup(bin string) string {
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	for _, dir := range []string{"/usr/local/bin", "/usr/bin", "/opt/homebrew/bin", "~/bin"} {
		p := expandHome(filepath.Join(dir, bin))
		if isRegularFile(p) {
			return p
		}
	}
	return bin // 兜底原名：exec 失败由 Available() 统一转 503
}

func isRegularFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func expandHome(p string) string {
	if !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[2:])
}
