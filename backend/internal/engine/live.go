package engine

// live.go：斗鱼 / 虎牙直播录制引擎（2026-12-31 一期）。
//
// 为什么不用 yt-dlp：斗鱼提取器已失效（Unable to extract room id），
// 虎牙提取器真实直播间下载 403。改走自研取流（internal/resolve/live.go）
// + ffmpeg 分段录制：
//   - 每段重新取流（防盗链时效内），ffmpeg -t 分段时长 -c copy 落 mkv；
//   - 段与段之间探活：下播即收尾成功，仍开播续下一段；
//   - 重启续录：同房间已有 part 文件时编号续排，不覆盖已有分段。
//
// B 站直播仍走 yt-dlp 既有链路，本引擎只接斗鱼/虎牙。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/huluohu/raccoon/internal/resolve"
)

// LiveEngine 斗鱼/虎牙直播录制引擎。
type LiveEngine struct {
	ffmpeg string
}

// NewLiveEngine 构造直播引擎（ffmpeg 路径可为空，Available 时报错）。
func NewLiveEngine(ffmpeg string) *LiveEngine { return &LiveEngine{ffmpeg: ffmpeg} }

func (e *LiveEngine) Name() string    { return "live" }
func (e *LiveEngine) Version() string { return "1.0.0" }
func (e *LiveEngine) Available() error {
	if e.ffmpeg == "" {
		return &EngineError{Code: "ENGINE_UNAVAILABLE", Message: "ffmpeg 不可用，直播录制无法启动"}
	}
	return nil
}

// Resolve 直播间预览：开播状态 + 档位（不取流，避免防盗链过期误导）。
func (e *LiveEngine) Resolve(ctx context.Context, rawURL string, opts ResolveOpts) (*ResolveResult, error) {
	platform, roomID, ok := resolve.IsLivePlatformURL(rawURL)
	if !ok {
		return nil, &EngineError{Code: "NOT_SUPPORTED", Message: "非斗鱼/虎牙直播间链接"}
	}
	hc := proxyClient(opts.Proxy)
	var room *resolve.LiveRoom
	var err error
	if platform == "douyu" {
		room, err = resolve.ProbeDouyu(ctx, roomID, hc)
	} else {
		room, err = resolve.ProbeHuya(ctx, roomID, hc)
	}
	if err != nil {
		return nil, resolveEngineErr(err, platformLabel(platform))
	}
	res := &ResolveResult{
		Title: room.Title, Thumbnail: room.Thumbnail, Uploader: room.Uploader,
		Platform: platform, VideoID: room.RoomID,
	}
	if !room.Live {
		res.Description = "未开播"
	}
	for _, q := range []string{"1080p", "720p", "480p", "best"} {
		res.Formats = append(res.Formats, FormatInfo{Quality: q, Note: "直播档位"})
	}
	return res, nil
}

func platformLabel(p string) string {
	switch p {
	case "douyu":
		return "斗鱼"
	case "huya":
		return "虎牙"
	}
	return p
}

// Download 分段录制直到下播或取消。
func (e *LiveEngine) Download(ctx context.Context, rawURL string, opts DownloadOpts, onProgress func(Progress)) ([]DownloadedFile, error) {
	if err := e.Available(); err != nil {
		return nil, err
	}
	platform, roomID, ok := resolve.IsLivePlatformURL(rawURL)
	if !ok {
		return nil, &EngineError{Code: "NOT_SUPPORTED", Message: "非斗鱼/虎牙直播间链接"}
	}
	if err := os.MkdirAll(opts.SaveDir, 0o755); err != nil {
		return nil, &EngineError{Code: "IO", Message: "创建保存目录失败: " + err.Error()}
	}
	segSec := opts.SegmentSec
	if segSec <= 0 {
		segSec = 3600
	}
	maxBitrate := resolve.QualityBitrateCap(opts.Quality)
	hc := proxyClient(opts.HTTPProxy)

	var files []DownloadedFile
	var totalBytes int64
	consecutiveFail := 0
	part := nextPartNumber(opts.SaveDir, roomID)
	for {
		if err := ctx.Err(); err != nil {
			if len(files) > 0 {
				return files, err
			}
			return nil, err
		}
		var room *resolve.LiveRoom
		var err error
		if platform == "douyu" {
			room, err = resolve.ResolveDouyuStream(ctx, roomID, maxBitrate, hc)
		} else {
			room, err = resolve.ResolveHuyaStream(ctx, roomID, maxBitrate, hc)
		}
		if err != nil {
			consecutiveFail++
			if len(files) > 0 && consecutiveFail >= 8 {
				return files, nil // 已录到内容且连续取流失败：按收尾处理，不丢成品
			}
			if consecutiveFail >= 8 {
				return nil, resolveEngineErr(err, platformLabel(platform))
			}
			if serr := sleepCtx(ctx, 5*time.Second); serr != nil {
				return filesOrNil(files), serr
			}
			continue
		}
		if !room.Live {
			if len(files) > 0 {
				return files, nil // 下播收尾
			}
			return nil, &EngineError{Code: "NOT_LIVE", Message: platformLabel(platform) + "直播间未开播"}
		}
		consecutiveFail = 0

		name := liveSegmentName(room, part)
		path := filepath.Join(opts.SaveDir, name)
		start := time.Now()
		segErr := e.recordSegment(ctx, room, opts, segSec, path, totalBytes, onProgress)
		if st, serr := os.Stat(path); serr != nil || st.Size() == 0 {
			// 转封装失败时原件是同名 .flv，同样计入成品。
			path = strings.TrimSuffix(path, ".mkv") + ".flv"
		}
		if st, serr := os.Stat(path); serr == nil && st.Size() > 0 {
			files = append(files, DownloadedFile{Path: path, Size: st.Size()})
			totalBytes += st.Size()
			part++
			if onProgress != nil {
				onProgress(Progress{Percent: -1, Downloaded: totalBytes})
			}
		} else {
			_ = os.Remove(path) // 空段不留垃圾
		}
		if ctx.Err() != nil {
			return filesOrNil(files), ctx.Err()
		}
		elapsed := time.Since(start)
		if segErr != nil && elapsed < 10*time.Second {
			// 秒退：流地址失效/被风控。探活区分下播与异常。
			consecutiveFail++
			if consecutiveFail >= 8 {
				if len(files) > 0 {
					return files, nil
				}
				return nil, &EngineError{Code: "ENGINE_ERROR", Message: "直播流拉取连续失败: " + segErr.Error()}
			}
			if serr := sleepCtx(ctx, 5*time.Second); serr != nil {
				return filesOrNil(files), serr
			}
		}
		// 正常录满一段或流自然结束：下一轮循环先探活再决定续录/收尾。
	}
}

func filesOrNil(files []DownloadedFile) []DownloadedFile {
	if len(files) == 0 {
		return nil
	}
	return files
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// recordSegment ffmpeg 拉一段流落盘；进度按文件大小轮询上报。
func (e *LiveEngine) recordSegment(ctx context.Context, room *resolve.LiveRoom, opts DownloadOpts, segSec int, path string, baseBytes int64, onProgress func(Progress)) error {
	// 先录 FLV 再转封装 mkv：虎牙 FLV 连接几秒一断，必须开 ffmpeg
	// -reconnect 续拉；重连新流拼进 mkv 会产生重复轨道/坏文件（实测），
	// 拼进 FLV 是原生形态，段末 -c copy 转封装即修复时间戳。
	tmpPath := path + ".flv"
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin",
		"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5",
		"-rw_timeout", "20000000"}
	if opts.HTTPProxy != "" {
		args = append(args, "-http_proxy", opts.HTTPProxy)
	}
	args = append(args,
		"-headers", "Referer: "+room.Referer+"\r\nUser-Agent: Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36\r\n",
		"-i", room.StreamURL,
		"-t", strconv.Itoa(segSec),
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c", "copy",
		"-f", "flv",
		"-y", tmpPath,
	)
	done := make(chan struct{})
	if onProgress != nil {
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			var lastSize int64
			lastAt := time.Now()
			for {
				select {
				case <-done:
					return
				case now := <-t.C:
					st, err := os.Stat(tmpPath)
					if err != nil {
						continue
					}
					speed := int64(0)
					if dt := now.Sub(lastAt).Seconds(); dt > 0 && st.Size() > lastSize {
						speed = int64(float64(st.Size()-lastSize) / dt)
					}
					lastSize, lastAt = st.Size(), now
					onProgress(Progress{Percent: -1, Downloaded: baseBytes + st.Size(), SpeedBps: speed})
				}
			}
		}()
	}
	// 硬超时：流卡死时 ffmpeg 重连会无限挂住（虎牙实测段内停滞数分钟），
	// 分段时长 + 60s 宽限后强制结束本段，下一轮重新取流续录。
	segCtx, cancel := context.WithTimeout(ctx, time.Duration(segSec+60)*time.Second)
	defer cancel()
	err := RunCmd(segCtx, e.ffmpeg, args, nil, opts.SaveDir)
	close(done)
	// 转封装成 mkv（即使录制被取消/超时，已落盘部分也转出来不丢）。
	if st, serr := os.Stat(tmpPath); serr == nil && st.Size() > 0 {
		remux := []string{"-hide_banner", "-loglevel", "error", "-nostdin",
			"-i", tmpPath, "-map", "0:v:0", "-map", "0:a:0?", "-c", "copy",
			"-f", "matroska", "-y", path}
		if rerr := RunCmd(context.Background(), e.ffmpeg, remux, nil, opts.SaveDir); rerr == nil {
			_ = os.Remove(tmpPath)
		} else {
			// 转封装失败：保留 FLV 原件改名交付，不丢内容。
			_ = os.Rename(tmpPath, strings.TrimSuffix(path, ".mkv")+".flv")
		}
	}
	if ctx.Err() == nil && segCtx.Err() != nil {
		return nil // 本段超时收尾，已落盘部分有效，续下一段
	}
	return err
}

var livePartRe = regexp.MustCompile(`part(\d+)\.mkv$`)

// nextPartNumber 续录编号：同房间已有分段时从最大编号+1 开始，不覆盖。
func nextPartNumber(dir, roomID string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 1
	}
	max := 0
	marker := "[" + roomID + "]"
	for _, e := range entries {
		if !strings.Contains(e.Name(), marker) {
			continue
		}
		if m := livePartRe.FindStringSubmatch(e.Name()); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > max {
				max = n
			}
		}
	}
	return max + 1
}

func liveSegmentName(room *resolve.LiveRoom, part int) string {
	title := sanitizeFilename(strings.TrimSpace(room.Title))
	if title == "" {
		title = platformLabel(room.Platform) + "直播"
	}
	if r := []rune(title); len(r) > 60 {
		title = string(r[:60])
	}
	return fmt.Sprintf("%s [%s] %s part%03d.mkv",
		title, room.RoomID, time.Now().Format("20060102-150405"), part)
}

// sortFiles 按路径排序（测试与产物稳定序）。
func sortFiles(files []DownloadedFile) {
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
}
