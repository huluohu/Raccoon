package store

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestListSubscriptions_百订阅量测 100 个订阅 × 每源 20 条记录时列表耗时。
// 只记录量测数字（-v 可见），不断言耗时上限，避免 CI 机器差异误报。
func TestListSubscriptions_百订阅量测(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "perf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < 100; i++ {
		sub := &Subscription{Platform: "youtube", SourceType: "list", SourceID: fmt.Sprintf("src-%d", i), SourceURL: fmt.Sprintf("https://example.com/%d", i), Enabled: true}
		if err := st.CreateSubscription(sub); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 20; j++ {
			if _, err := st.UpsertSubscriptionItem(sub.ID, fmt.Sprintf("item-%d", j), "t", "", "queued"); err != nil {
				t.Fatal(err)
			}
		}
	}
	var subs []*Subscription
	start := time.Now()
	for i := 0; i < 20; i++ {
		subs, err = st.ListSubscriptions()
		if err != nil {
			break
		}
	}
	elapsed := time.Since(start) / 20
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 100 || subs[0].ItemCounts.Total != 20 {
		t.Fatalf("列表结果不对: n=%d counts=%+v", len(subs), subs[0].ItemCounts)
	}
	t.Logf("ListSubscriptions 100订阅×20条: %s", elapsed)
}
