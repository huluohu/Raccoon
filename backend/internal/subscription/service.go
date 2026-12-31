// Package subscription 实现订阅系统（docs/01 §3.2 / docs/05 §5）。
//
// 职责：周期检查来源 → 发现新内容 → 防重复 → 走统一任务系统入队。
// 关键纪律：订阅产生的任务与手动任务同一队列同一状态机（docs/01 §5.1）。
package subscription

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/huluohu/raccoon/internal/config"
	"github.com/huluohu/raccoon/internal/engine"
	"github.com/huluohu/raccoon/internal/logx"
	"github.com/huluohu/raccoon/internal/store"
	"github.com/huluohu/raccoon/internal/task"
)

const (
	// maxConcurrentChecks 同时检查的订阅上限。此前到期订阅全部并发起
	// yt-dlp 解析，20 个源同一分钟到期就 20 个进程齐跑，抢带宽抢 CPU，
	// 还容易被平台限流。排队等槽位，不丢检查。
	maxConcurrentChecks = 4
	// checkTimeout 单次检查上限。discover 无超时时一个挂死的解析
	// 能把该订阅的单飞锁永久占住，之后再也查不了。
	checkTimeout = 3 * time.Minute
)

// Service 订阅服务。
type Service struct {
	st  *store.Store
	cfg *config.Config
	eng *engine.Set
	mgr *task.Manager
	log *logx.Logger

	mu       sync.Mutex
	checking map[string]bool // 订阅 ID → 检查中（单飞，docs/04 §4）
	sem      chan struct{}   // 并发检查槽位
}

// New 构造订阅服务。
func New(st *store.Store, cfg *config.Config, eng *engine.Set, mgr *task.Manager, logger *logx.Logger) *Service {
	return &Service{st: st, cfg: cfg, eng: eng, mgr: mgr, log: logger,
		checking: map[string]bool{}, sem: make(chan struct{}, maxConcurrentChecks)}
}

// Start 启动周期检查循环（每分钟扫一次到期的订阅）。
func (s *Service) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.checkDue(ctx)
			}
		}
	}()
}

// checkDue 检查所有到期订阅。
func (s *Service) checkDue(ctx context.Context) {
	now := time.Now().UnixMilli()
	subs, err := s.st.DueSubscriptions(now, 20)
	if err != nil {
		s.log.Error("到期订阅查询失败", map[string]any{"err": err.Error()})
		return
	}
	for _, sub := range subs {
		// panic 兜底（2026-12-31 功能审查补）：检查循环的 panic 此前直接杀死
		// 整个进程。sub 按参传入（go.mod go1.21 语义，闭包捕获循环变量会串）。
		go func(sub *store.Subscription) {
			defer func() {
				if rec := recover(); rec != nil {
					s.log.Error("订阅检查 panic 已恢复", map[string]any{"sub_id": sub.ID, "panic": fmt.Sprint(rec)})
				}
			}()
			select {
			case s.sem <- struct{}{}:
				defer func() { <-s.sem }()
			case <-ctx.Done():
				return
			}
			cctx, cancel := context.WithTimeout(ctx, checkTimeout)
			defer cancel()
			_, _ = s.CheckOne(cctx, sub)
		}(sub)
	}
}

// CheckOne 执行一次订阅检查（单飞；已检查中直接返回 ErrChecking）。
func (s *Service) CheckOne(ctx context.Context, sub *store.Subscription) (int, error) {
	s.mu.Lock()
	if s.checking[sub.ID] {
		s.mu.Unlock()
		return 0, ErrChecking
	}
	s.checking[sub.ID] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.checking, sub.ID)
		s.mu.Unlock()
	}()

	items, err := s.discover(ctx, sub)
	if err != nil {
		s.markFailed(sub, err)
		return 0, err
	}
	// 同轮去重：来源列表里同一条出现两次只处理一次。
	seen := map[string]bool{}
	uniq := items[:0]
	for _, it := range items {
		if seen[it.ItemID] {
			continue
		}
		seen[it.ItemID] = true
		uniq = append(uniq, it)
	}
	items = uniq
	lastItemID := ""
	if len(items) > 0 {
		lastItemID = items[len(items)-1].ItemID
	}

	// new_only 首次成功检查只建基线：存量全部记 skipped 不入队，
	// 之后出现的新条目才下载。此前首检把整个存量全量入队，
	// 与 backfill 没有区别，用户订阅一个 UP 主就被历史投稿淹没。
	if sub.Mode == "new_only" && sub.LastCheckedAt == nil {
		claims := make([]store.SubItemClaim, 0, len(items))
		results := make([]store.SubItemResult, 0, len(items))
		for _, it := range items {
			claims = append(claims, store.SubItemClaim{ItemID: it.ItemID, Title: it.Title})
			results = append(results, store.SubItemResult{ItemID: it.ItemID, Status: "skipped"})
		}
		if err := s.st.ClaimSubscriptionItems(sub.ID, claims); err != nil {
			s.markFailed(sub, err)
			return 0, err
		}
		if err := s.st.UpdateSubscriptionItemResults(sub.ID, results); err != nil {
			s.markFailed(sub, err)
			return 0, err
		}
		next := time.Now().Add(time.Duration(s.intervalOf(sub)) * time.Minute).UnixMilli()
		_ = s.st.MarkSubscriptionChecked(sub.ID, lastItemID, "", next)
		s.log.Info("订阅基线已建立", map[string]any{"sub_id": sub.ID, "baseline": len(items)})
		return 0, nil
	}

	// 批量查已记录状态（此前每条一条 Has 查询且错误被吞，DB 出错就重复入队）。
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ItemID)
	}
	existing, err := s.st.SubscriptionItemStatuses(sub.ID, ids)
	if err != nil {
		s.markFailed(sub, err)
		return 0, err
	}
	// 待入队 = 未记录的 + 上轮 failed/pending 的（提交失败/崩在半路可重试，
	// 此前 failed 被永久挡住，一次失败永远漏检）。
	var todo []DiscoveredItem
	for _, it := range items {
		st, ok := existing[it.ItemID]
		if !ok || st == "failed" || st == "pending" {
			todo = append(todo, it)
		}
	}
	queued := 0
	if len(todo) > 0 {
		// 先认领落库再入队：进程死在入队与记录之间也不会重复下载。
		claims := make([]store.SubItemClaim, 0, len(todo))
		for _, it := range todo {
			claims = append(claims, store.SubItemClaim{ItemID: it.ItemID, Title: it.Title})
		}
		if err := s.st.ClaimSubscriptionItems(sub.ID, claims); err != nil {
			s.markFailed(sub, err)
			return 0, err
		}
		quality := sub.Quality
		if quality == "" {
			quality = s.cfg.GetString("download.default_quality")
		}
		submitItems := make([]task.SubmitItem, 0, len(todo))
		for _, it := range todo {
			submitItems = append(submitItems, task.SubmitItem{URL: it.URL, Quality: quality})
		}
		results, submitErr := s.mgr.Submit(submitItems, task.SourceSubscription, sub.ID)
		updates := make([]store.SubItemResult, 0, len(todo))
		for i, it := range todo {
			status, taskID := "failed", ""
			if i < len(results) {
				switch {
				case results[i].Task != nil:
					taskID, status = results[i].Task.ID, "queued"
					queued++
				case results[i].ExistingID != "":
					taskID, status = results[i].ExistingID, "queued"
				default:
					status = "skipped"
				}
			}
			updates = append(updates, store.SubItemResult{ItemID: it.ItemID, TaskID: taskID, Status: status})
		}
		if err := s.st.UpdateSubscriptionItemResults(sub.ID, updates); err != nil {
			s.markFailed(sub, err)
			return queued, err
		}
		if submitErr != nil {
			// 已入队的照常计数，未入队的已标 failed 下轮重试；整轮按失败退避。
			s.markFailed(sub, submitErr)
			return queued, submitErr
		}
	}
	next := time.Now().Add(time.Duration(s.intervalOf(sub)) * time.Minute).UnixMilli()
	_ = s.st.MarkSubscriptionChecked(sub.ID, lastItemID, "", next)
	s.log.Info("订阅检查完成", map[string]any{"sub_id": sub.ID, "discovered": len(items), "queued": queued})
	return queued, nil
}

// markFailed 记录失败并按连续失败次数指数退避下次检查。
func (s *Service) markFailed(sub *store.Subscription, err error) {
	next := time.Now().Add(backoffDuration(s.intervalOf(sub), sub.FailCount+1)).UnixMilli()
	if _, e := s.st.MarkSubscriptionCheckFailed(sub.ID, err.Error(), next); e != nil {
		s.log.Error("订阅失败状态落库失败", map[string]any{"sub_id": sub.ID, "err": e.Error()})
	}
}

// backoffDuration 失败退避：interval × 2^min(failCount,4)，上限 16 倍。
// 单源长期故障（平台改版/凭据失效）不再每轮全速打解析，
// 恢复后一次成功即清零回到正常间隔。
func backoffDuration(intervalMin, failCount int) time.Duration {
	shift := failCount
	if shift > 4 {
		shift = 4
	}
	if shift < 0 {
		shift = 0
	}
	return time.Duration(intervalMin<<shift) * time.Minute
}

// ErrChecking 检查进行中（单飞）。
var ErrChecking = fmt.Errorf("检查进行中")

// DiscoveredItem 发现的一条内容。
type DiscoveredItem struct {
	ItemID string
	Title  string
	URL    string
}

// discover 从来源发现内容（真实调用引擎解析播放列表/收藏夹/UP 主投稿）。
func (s *Service) discover(ctx context.Context, sub *store.Subscription) ([]DiscoveredItem, error) {
	switch sub.SourceType {
	case "favorite", "uploader", "list":
	default:
		return nil, fmt.Errorf("未知的订阅来源类型: %s", sub.SourceType)
	}
	// 收藏夹/UP 主需要平台 API 凭据；这里用引擎的 playlist 解析能力。
	// 未配置凭据时如实返回错误，不静默跳过。
	//
	// 出口与其它链路一致：走全局 net.proxy（订阅自己没有独立的代理配置项）。
	// 之前这一步恒直连 —— 只靠代理可达的站点，订阅永远发现不到内容，
	// 也就永远不会建任务（2026-10-28 定位）。
	res, err := s.eng.YTDLP.ResolvePlaylist(ctx, sub.SourceURL, s.cfg.GetString("net.proxy"))
	if err != nil {
		return nil, err
	}
	out := make([]DiscoveredItem, 0, len(res.Entries))
	for _, e := range res.Entries {
		if e.URL == "" {
			continue
		}
		id := e.ID
		if id == "" {
			// 无 ID 的条目用 URL 作去重键，否则全部挤在空 ID 上互相误判已下载。
			id = e.URL
		}
		out = append(out, DiscoveredItem{ItemID: id, Title: e.Title, URL: e.URL})
	}
	if sub.Mode == "range" && sub.RangeFrom != nil && sub.RangeTo != nil {
		from, to := int(*sub.RangeFrom), int(*sub.RangeTo)
		if from < 0 {
			from = 0
		}
		if to > len(out) || to <= 0 {
			to = len(out)
		}
		if from < len(out) {
			out = out[from:to]
		} else {
			out = nil
		}
	}
	return out, nil
}

func (s *Service) intervalOf(sub *store.Subscription) int {
	if sub.IntervalMin > 0 {
		return sub.IntervalMin
	}
	if v := s.cfg.GetInt("subscription.interval_min"); v > 0 {
		return v
	}
	return 30
}

// ParseSource 解析订阅来源（创建前预览，docs/04 §2.6）。
func (s *Service) ParseSource(ctx context.Context, url string) (*store.ParsePreview, error) {
	return s.mgr.Preview(ctx, url)
}

// SourceIDFromURL 从来源 URL 提取稳定标识（收藏夹 ID / UP 主 mid / 播放列表 ID）。
func SourceIDFromURL(url string) string {
	u := strings.TrimSpace(url)
	// B 站收藏夹：https://space.bilibili.com/{mid}/favlist?fid=xxx
	if i := strings.Index(u, "favlist?fid="); i >= 0 {
		rest := u[i+len("favlist?fid="):]
		end := strings.IndexAny(rest, "&/")
		if end > 0 {
			rest = rest[:end]
		}
		return "fav:" + rest
	}
	// B 站空间：https://space.bilibili.com/{mid}
	if strings.Contains(u, "space.bilibili.com/") {
		rest := u[strings.Index(u, "space.bilibili.com/")+len("space.bilibili.com/"):]
		end := strings.IndexAny(rest, "/?#")
		if end > 0 {
			rest = rest[:end]
		}
		if rest != "" {
			return "space:" + rest
		}
	}
	// 通用：取 URL 末段。
	parts := strings.Split(strings.TrimRight(u, "/"), "/")
	last := parts[len(parts)-1]
	if last == "" {
		return u
	}
	return last
}

// SourceTypeFromURL 猜来源类型。
func SourceTypeFromURL(url string) string {
	u := strings.ToLower(url)
	switch {
	case strings.Contains(u, "favlist"):
		return "favorite"
	case strings.Contains(u, "space.bilibili.com/"), strings.Contains(u, "/user/"):
		return "uploader"
	default:
		return "list"
	}
}

// PlatformFromURL 猜平台。
func PlatformFromURL(url string) string {
	return engine.PlatformGuess(url)
}

// FormatCount 供界面展示的条目数格式化。
func FormatCount(n int) string { return strconv.Itoa(n) }
