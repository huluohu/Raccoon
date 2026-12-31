package engine

// 真实直播间录制 E2E（默认跳过）：
//   RACCOON_LIVE_E2E=1 RACCOON_LIVE_E2E_SEC=630 \
//   RACCOON_LIVE_DOUYU=https://www.douyu.com/9999 \
//   RACCOON_LIVE_HUYA=https://www.huya.com/660000 \
//   go test -run TestLiveE2E -timeout 30m ./internal/engine/

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestLiveE2E(t *testing.T) {
	if os.Getenv("RACCOON_LIVE_E2E") != "1" {
		t.Skip("未设 RACCOON_LIVE_E2E=1")
	}
	sec := 630
	if v := os.Getenv("RACCOON_LIVE_E2E_SEC"); v != "" {
		sec, _ = strconv.Atoi(v)
	}
	ffmpeg := os.Getenv("FFMPEG_BIN")
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	e := NewLiveEngine(ffmpeg)
	for _, tc := range []struct{ name, url string }{
		{"douyu", os.Getenv("RACCOON_LIVE_DOUYU")},
		{"huya", os.Getenv("RACCOON_LIVE_HUYA")},
	} {
		if tc.url == "" {
			continue
		}
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := os.Getenv("RACCOON_LIVE_E2E_DIR")
			if dir == "" {
				dir = t.TempDir()
			} else {
				dir = dir + "/" + tc.name
				_ = os.MkdirAll(dir, 0o755)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(sec)*time.Second)
			defer cancel()
			start := time.Now()
			files, err := e.Download(ctx, tc.url, DownloadOpts{
				SaveDir: dir, Quality: "1080p", SegmentSec: 300,
				HTTPProxy: os.Getenv("RACCOON_LIVE_E2E_PROXY"),
			}, func(p Progress) {
				t.Logf("%s progress downloaded=%d speed=%d", tc.name, p.Downloaded, p.SpeedBps)
			})
			t.Logf("%s elapsed=%s files=%v err=%v", tc.name, time.Since(start), files, err)
			if len(files) == 0 {
				t.Fatalf("%s 无录制产物 err=%v", tc.name, err)
			}
			var total int64
			for _, f := range files {
				total += f.Size
			}
			if total < 10<<20 {
				t.Fatalf("%s 产物过小 total=%d", tc.name, total)
			}
		})
	}
}
