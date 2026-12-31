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
	"io"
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
	part := 0 // 首段取流后按 room.RoomID 定（虎牙个性域名 URL 与文件名里的 profileRoom 数字 ID 不同）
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
		if part == 0 {
			part = nextPartNumber(opts.SaveDir, room.RoomID)
		}

		name := liveSegmentName(room, part)
		path := filepath.Join(opts.SaveDir, name)
		start := time.Now()
		reresolve := func() (*resolve.LiveRoom, error) {
			if platform == "douyu" {
				return resolve.ResolveDouyuStream(ctx, roomID, maxBitrate, hc)
			}
			return resolve.ResolveHuyaStream(ctx, roomID, maxBitrate, hc)
		}
		paths, offline, segErr := e.recordSegment(ctx, room, opts, segSec, path, totalBytes, onProgress, reresolve)
		segFiles := 0
		for _, p := range paths {
			if st, serr := os.Stat(p); serr == nil && st.Size() > 0 {
				files = append(files, DownloadedFile{Path: p, Size: st.Size()})
				totalBytes += st.Size()
				segFiles++
			}
		}
		if segFiles > 0 {
			part++
			if onProgress != nil {
				onProgress(Progress{Percent: -1, Downloaded: totalBytes})
			}
		}
		if ctx.Err() != nil {
			return filesOrNil(files), ctx.Err()
		}
		if offline && len(files) > 0 {
			return files, nil // 段内探活发现下播，收尾成功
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

// recordSegment 录满一段（segSec 墙钟）落盘 path（mkv）。
//
// 段内断流续录：虎牙 FLV 连接几秒一断、重连后时间戳重置会把 muxer
// 弄崩（2026-12-31 实测段碎成 ~10s 一片）。改 chunk 模式：ffmpeg 提前
// 退出就在本段内换 CDN 节点/重新取流续下一 chunk，段末 concat 成一个
// 完整分段。返回 offline=true 表示续录探活发现已下播（本段照常收尾）。
func (e *LiveEngine) recordSegment(ctx context.Context, room *resolve.LiveRoom, opts DownloadOpts, segSec int, path string, baseBytes int64, onProgress func(Progress), reresolve func() (*resolve.LiveRoom, error)) ([]string, bool, error) {
	deadline := time.Now().Add(time.Duration(segSec) * time.Second)
	var chunks []string
	var chunkBytes int64
	urls := room.StreamURLs
	if len(urls) == 0 {
		urls = []string{room.StreamURL}
	}
	urlIdx := 0
	quickFail := 0
	offline := false
	var lastErr error
	for time.Now().Before(deadline) && ctx.Err() == nil {
		remain := int(time.Until(deadline).Seconds())
		if remain < 3 {
			break
		}
		chunkPath := fmt.Sprintf("%s.chunk%03d.flv", path, len(chunks)+1)
		start := time.Now()
		err := e.recordChunk(ctx, room, urls[urlIdx%len(urls)], opts, remain, chunkPath, baseBytes+chunkBytes, onProgress)
		elapsed := time.Since(start)
		if st, serr := os.Stat(chunkPath); serr == nil && st.Size() > 0 {
			chunks = append(chunks, chunkPath)
			chunkBytes += st.Size()
			if elapsed >= 10*time.Second {
				quickFail = 0
			}
		} else {
			_ = os.Remove(chunkPath)
		}
		if ctx.Err() != nil {
			break
		}
		if time.Now().After(deadline.Add(-3 * time.Second)) {
			break // 录满本段
		}
		// 提前退出：断流/节点死/下播。换节点并重新取流（防盗链时效+探活）。
		lastErr = err
		if elapsed < 10*time.Second {
			quickFail++
			if quickFail >= 8 {
				break
			}
		}
		urlIdx++
		if reresolve != nil {
			if nr, rerr := reresolve(); rerr == nil {
				if !nr.Live {
					offline = true
					break
				}
				room = nr
				if len(nr.StreamURLs) > 0 {
					urls = nr.StreamURLs
				}
			}
		}
		if serr := sleepCtx(ctx, 2*time.Second); serr != nil {
			break
		}
	}
	if len(chunks) == 0 {
		if lastErr != nil {
			return nil, offline, lastErr
		}
		return nil, offline, fmt.Errorf("直播段无数据")
	}
	// 段末拼装：chunk 转 mpegts 后字节拼接再转 mkv。concat demuxer 遇
	// chunk 边界截断 GOP 会静默截断丢内容（虎牙实测 23MB→6MB），TS 拼接
	// 对时间戳不连续容忍度高（实测时长/体积完整）。
	var tss []string
	var tsBytes int64
	var keep []string
	for i, c := range chunks {
		ts := fmt.Sprintf("%s.chunk%03d.ts", path, i+1)
		remux := []string{"-hide_banner", "-loglevel", "error", "-nostdin",
			"-i", c, "-map", "0:v:0", "-map", "0:a:0?", "-c", "copy",
			"-bsf:v", "h264_mp4toannexb", "-f", "mpegts", "-y", ts}
		if rerr := RunCmd(context.Background(), e.ffmpeg, remux, nil, opts.SaveDir); rerr == nil {
			if st, serr := os.Stat(ts); serr == nil && st.Size() > 0 {
				tss = append(tss, ts)
				tsBytes += st.Size()
				_ = os.Remove(c)
				continue
			}
		}
		// 转 TS 失败的 chunk 原样保留交付，不丢内容。
		k := fmt.Sprintf("%s-%02d.flv", strings.TrimSuffix(path, ".mkv"), i+1)
		_ = os.Rename(c, k)
		keep = append(keep, k)
	}
	if len(tss) == 0 {
		return keep, offline, nil
	}
	merged := path + ".merged.ts"
	if err := concatFiles(merged, tss); err != nil {
		return append(keep, tss...), offline, nil
	}
	for _, ts := range tss {
		_ = os.Remove(ts)
	}
	remux := []string{"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", merged, "-map", "0:v:0", "-map", "0:a:0?", "-c", "copy",
		"-f", "matroska", "-y", path}
	rerr := RunCmd(context.Background(), e.ffmpeg, remux, nil, opts.SaveDir)
	if st, serr := os.Stat(path); rerr == nil && serr == nil && st.Size() >= tsBytes*8/10 {
		_ = os.Remove(merged)
		return append([]string{path}, keep...), offline, nil
	}
	// 转封装失败/缩水：保留 TS 合并件交付，不丢内容。
	_ = os.Remove(path)
	tsOut := strings.TrimSuffix(path, ".mkv") + ".ts"
	_ = os.Rename(merged, tsOut)
	return append([]string{tsOut}, keep...), offline, nil
}

// concatFiles 字节拼接多个文件到 dst。
func concatFiles(dst string, srcs []string) error {
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	for _, src := range srcs {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			in.Close()
			return err
		}
		in.Close()
	}
	return nil
}

// recordChunk ffmpeg 拉一个 chunk（最长 remain 秒）；进度按文件大小轮询。
func (e *LiveEngine) recordChunk(ctx context.Context, room *resolve.LiveRoom, streamURL string, opts DownloadOpts, remain int, chunkPath string, baseBytes int64, onProgress func(Progress)) error {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin",
		"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5",
		"-rw_timeout", "20000000"}
	if opts.HTTPProxy != "" {
		args = append(args, "-http_proxy", opts.HTTPProxy)
	}
	args = append(args,
		"-headers", "Referer: "+room.Referer+"\r\nUser-Agent: Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36\r\n",
		"-i", streamURL,
		"-t", strconv.Itoa(remain),
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c", "copy",
		"-f", "flv",
		"-y", chunkPath,
	)
	// 硬超时：流卡死时 ffmpeg 重连会无限挂住，remain+30s 强制结束本 chunk。
	chunkCtx, cancel := context.WithTimeout(ctx, time.Duration(remain+30)*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		var lastSize int64
		lastAt := time.Now()
		lastGrowth := time.Now()
		for {
			select {
			case <-done:
				return
			case now := <-t.C:
				st, err := os.Stat(chunkPath)
				if err == nil && st.Size() > lastSize {
					lastGrowth = now
				}
				// 停滞看门狗：文件 12s 不长 = 节点假死，杀掉换节点续录，
				// 不等 rw_timeout+重连把整段耗空（虎牙实测）。
				if now.Sub(lastGrowth) > 12*time.Second {
					cancel()
					return
				}
				if err != nil {
					continue
				}
				if onProgress != nil {
					speed := int64(0)
					if dt := now.Sub(lastAt).Seconds(); dt > 0 && st.Size() > lastSize {
						speed = int64(float64(st.Size()-lastSize) / dt)
					}
					onProgress(Progress{Percent: -1, Downloaded: baseBytes + st.Size(), SpeedBps: speed})
				}
				lastSize, lastAt = st.Size(), now
			}
		}
	}()
	err := RunCmd(chunkCtx, e.ffmpeg, args, nil, opts.SaveDir)
	close(done)
	if ctx.Err() == nil && chunkCtx.Err() != nil {
		return nil
	}
	return err
}

var livePartRe = regexp.MustCompile(`part(\d+)\.(mkv|flv)$`)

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
