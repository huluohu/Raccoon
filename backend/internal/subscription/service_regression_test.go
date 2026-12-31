package subscription

// 订阅增强回归：new_only 基线、failed 重试、去重、失败退避、空来源保基线。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/huluohu/raccoon/internal/engine"
	"github.com/huluohu/raccoon/internal/store"
)

// writeFakePlaylist 写一个 cat $FAKE_JSON 的假 yt-dlp，测试中改文件即改发现结果。
func writeFakePlaylist(t *testing.T) (bin, jsonFile string) {
	t.Helper()
	dir := t.TempDir()
	jsonFile = filepath.Join(dir, "entries.json")
	t.Setenv("FAKE_JSON", jsonFile)
	bin = filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat \"$FAKE_JSON\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, jsonFile
}

func setEntries(t *testing.T, jsonFile string, ids ...string) {
	t.Helper()
	entries := ""
	for i, id := range ids {
		if i > 0 {
			entries += ","
		}
		entries += fmt.Sprintf(`{"id":%q,"title":"t-%s","url":"https://example.com/%s"}`, id, id, id)
	}
	body := fmt.Sprintf(`{"title":"假列表","uploader":"u","entries":[%s]}`, entries)
	if err := os.WriteFile(jsonFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newSub(t *testing.T, st *store.Store, id, mode string) *store.Subscription {
	t.Helper()
	sub := &store.Subscription{ID: id, Platform: "youtube", SourceType: "list", SourceID: id,
		SourceURL: "https://example.com/" + id, Title: id, Mode: mode, Enabled: true, IntervalMin: 30}
	if err := st.CreateSubscription(sub); err != nil {
		t.Fatal(err)
	}
	return sub
}

func reload(t *testing.T, st *store.Store, id string) *store.Subscription {
	t.Helper()
	sub, err := st.GetSubscription(id)
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

// new_only 首检只建基线不入队存量，之后的新条目才入队。
func TestNewOnly_首检基线后只下新条目(t *testing.T) {
	svc, st, _ := newTestService(t)
	bin, jsonFile := writeFakePlaylist(t)
	svc.eng.YTDLP = engine.NewYTDLP(bin, "")
	sub := newSub(t, st, "sub-base", "new_only")

	setEntries(t, jsonFile, "e1", "e2")
	n, err := svc.CheckOne(context.Background(), sub)
	if err != nil || n != 0 {
		t.Fatalf("首检应只建基线 queued=0，实际 n=%d err=%v", n, err)
	}
	items, _ := st.ListSubscriptionItems(sub.ID, 10)
	if len(items) != 2 || items[0].Status != "skipped" {
		t.Fatalf("基线条目应记 skipped，实际 %+v", items)
	}

	setEntries(t, jsonFile, "e1", "e2", "e3")
	n, err = svc.CheckOne(context.Background(), reload(t, st, sub.ID))
	if err != nil || n != 1 {
		t.Fatalf("第二轮应只入队新条目 e3，实际 n=%d err=%v", n, err)
	}
	// 第三轮无新条目：不重复入队。
	n, err = svc.CheckOne(context.Background(), reload(t, st, sub.ID))
	if err != nil || n != 0 {
		t.Fatalf("无新条目不应重复入队，实际 n=%d err=%v", n, err)
	}
}

// 上轮提交失败（failed）的条目本轮重试入队，不再永久漏检。
func TestFailed条目_下轮重试入队(t *testing.T) {
	svc, st, _ := newTestService(t)
	bin, jsonFile := writeFakePlaylist(t)
	svc.eng.YTDLP = engine.NewYTDLP(bin, "")
	sub := newSub(t, st, "sub-retry", "backfill")
	if _, err := st.UpsertSubscriptionItem(sub.ID, "e1", "t-e1", "", "failed"); err != nil {
		t.Fatal(err)
	}
	setEntries(t, jsonFile, "e1")
	n, err := svc.CheckOne(context.Background(), sub)
	if err != nil || n != 1 {
		t.Fatalf("failed 条目应重试入队，实际 n=%d err=%v", n, err)
	}
	statuses, _ := st.SubscriptionItemStatuses(sub.ID, []string{"e1"})
	if statuses["e1"] != "queued" {
		t.Fatalf("重试后状态应 queued，实际 %q", statuses["e1"])
	}
}

// 检查失败：fail_count 递增、退避拉长、last_checked 不动（基线不丢）。
func Test检查失败_退避且不丢基线(t *testing.T) {
	svc, st, _ := newTestService(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho boom >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc.eng.YTDLP = engine.NewYTDLP(bin, "")
	sub := newSub(t, st, "sub-fail", "new_only")

	before := time.Now().UnixMilli()
	if _, err := svc.CheckOne(context.Background(), sub); err == nil {
		t.Fatal("发现失败应返回错误")
	}
	got := reload(t, st, sub.ID)
	if got.FailCount != 1 {
		t.Fatalf("fail_count 应为 1，实际 %d", got.FailCount)
	}
	if got.LastCheckedAt != nil {
		t.Fatal("失败不应写 last_checked_at（new_only 基线会丢）")
	}
	// interval 30 分钟，首次失败退避 2 倍 ≈ 60 分钟后。
	wantMin := before + 55*60_000
	if got.NextCheckAt < wantMin {
		t.Fatalf("退避后 next_check_at 应 ≥ +55min，实际 +%dmin", (got.NextCheckAt-before)/60_000)
	}
}

// 来源暂时为空不抹 last_item_id 基线。
func Test空来源_保留基线(t *testing.T) {
	svc, st, _ := newTestService(t)
	bin, jsonFile := writeFakePlaylist(t)
	svc.eng.YTDLP = engine.NewYTDLP(bin, "")
	sub := newSub(t, st, "sub-empty", "new_only")
	setEntries(t, jsonFile, "e1")
	if _, err := svc.CheckOne(context.Background(), sub); err != nil {
		t.Fatal(err)
	}
	setEntries(t, jsonFile)
	if _, err := svc.CheckOne(context.Background(), reload(t, st, sub.ID)); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, st, sub.ID); got.LastItemID != "e1" {
		t.Fatalf("空来源不应抹基线，last_item_id=%q", got.LastItemID)
	}
}

func TestBackoffDuration(t *testing.T) {
	cases := []struct{ interval, fail, wantMin int }{
		{30, 0, 30}, {30, 1, 60}, {30, 2, 120}, {30, 4, 480}, {30, 9, 480},
	}
	for _, c := range cases {
		if got := backoffDuration(c.interval, c.fail); got != time.Duration(c.wantMin)*time.Minute {
			t.Errorf("backoff(%d,%d)=%s want %dm", c.interval, c.fail, got, c.wantMin)
		}
	}
}

// 量测：500 条已记录内容的一轮检查（去重路径）耗时，只记录不断言。
func Test检查量测_500条去重(t *testing.T) {
	svc, st, _ := newTestService(t)
	bin, jsonFile := writeFakePlaylist(t)
	svc.eng.YTDLP = engine.NewYTDLP(bin, "")
	sub := newSub(t, st, "sub-perf", "backfill")
	ids := make([]string, 500)
	for i := range ids {
		ids[i] = fmt.Sprintf("e%d", i)
	}
	setEntries(t, jsonFile, ids...)
	if _, err := svc.CheckOne(context.Background(), sub); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 5; i++ {
		n, err := svc.CheckOne(context.Background(), reload(t, st, sub.ID))
		if err != nil || n != 0 {
			t.Fatalf("去重轮应 queued=0，实际 n=%d err=%v", n, err)
		}
	}
	t.Logf("500条去重检查一轮: %s", time.Since(start)/5)
}
