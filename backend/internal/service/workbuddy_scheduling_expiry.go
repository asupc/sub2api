package service

// workbuddy_scheduling_expiry.go 二开新增：WorkBuddy 平台账号调度前的积分过期查询与排序。
//
// 业务语义：
//   - 在 WorkBuddy 账号调度前先查询候选账号的积分过期情况（extra["wb_quota"]），
//     若快照缺失、超过新鲜度 TTL 或记录的最早到期时间已过，则并发触发上游查询并回写缓存与 DB；
//   - 调度排序遵循「有过期优先，过期时间更早优先」：
//     1. 有未过期的有效到期时间（ExpiringAt > now 且有可用余额/不限量），按 ExpiringAt 升序；
//     2. 无 ExpiringAt 但 Expiring > 0；
//     3. 无过期积分（或余额为 0）。
//   - 相同过期优先级内保留既有调度顺序（优先级 / 负载均衡 / 高级调度评分 / LRU）。

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	// workbuddySchedulingQuotaFreshTTL 调度前积分过期快照的新鲜度窗口。
	// 窗口内直接复用缓存/快照，避免高频请求反复打上游 billing 接口触发风控。
	workbuddySchedulingQuotaFreshTTL = 5 * time.Minute
	// workbuddySchedulingQuotaFailCooldown 上游查询失败后的短暂冷却，避免坏账号拖慢每次调度。
	workbuddySchedulingQuotaFailCooldown = 1 * time.Minute
	// workbuddySchedulingQuotaProbeTimeout 调度前批量查询的总超时上限，防止阻塞请求。
	workbuddySchedulingQuotaProbeTimeout = 5 * time.Second
	// workbuddySchedulingQuotaMaxConcurrency 调度前并发探测上游的最大并发数。
	workbuddySchedulingQuotaMaxConcurrency = 4
)

type workbuddySchedulingQuotaCacheEntry struct {
	snapshot  *WorkbuddyQuotaSnapshot
	fetchedAt time.Time
	failedAt  time.Time
}

type workbuddySchedulingQuotaState struct {
	mu      sync.RWMutex
	entries map[int64]workbuddySchedulingQuotaCacheEntry
	sf      singleflight.Group
}

var (
	wbSchedulingQuotaState = &workbuddySchedulingQuotaState{
		entries: make(map[int64]workbuddySchedulingQuotaCacheEntry),
	}
	// workbuddySchedulingQuotaProber 测试接缝；为 nil 时默认走 workbuddyRequestPathRefresher。
	workbuddySchedulingQuotaProber func(ctx context.Context, account *Account) (*WorkbuddyQuotaSnapshot, error)
	// workbuddySchedulingNow 测试时钟接缝；默认 time.Now。
	workbuddySchedulingNow = time.Now
)

func resetWorkbuddySchedulingQuotaState() {
	wbSchedulingQuotaState.mu.Lock()
	wbSchedulingQuotaState.entries = make(map[int64]workbuddySchedulingQuotaCacheEntry)
	wbSchedulingQuotaState.mu.Unlock()
}

func recordWorkbuddySchedulingQuotaSnapshot(accountID int64, snapshot *WorkbuddyQuotaSnapshot, now time.Time) {
	if accountID <= 0 {
		return
	}
	if now.IsZero() {
		now = workbuddySchedulingNow()
	}
	var cloned *WorkbuddyQuotaSnapshot
	if snapshot != nil {
		cp := *snapshot
		cloned = &cp
	}
	wbSchedulingQuotaState.mu.Lock()
	wbSchedulingQuotaState.entries[accountID] = workbuddySchedulingQuotaCacheEntry{
		snapshot:  cloned,
		fetchedAt: now,
	}
	wbSchedulingQuotaState.mu.Unlock()
}

func recordWorkbuddySchedulingQuotaFailure(accountID int64, now time.Time) {
	if accountID <= 0 {
		return
	}
	if now.IsZero() {
		now = workbuddySchedulingNow()
	}
	wbSchedulingQuotaState.mu.Lock()
	entry := wbSchedulingQuotaState.entries[accountID]
	entry.failedAt = now
	wbSchedulingQuotaState.entries[accountID] = entry
	wbSchedulingQuotaState.mu.Unlock()
}

func getWorkbuddySchedulingQuotaEntry(accountID int64) (workbuddySchedulingQuotaCacheEntry, bool) {
	wbSchedulingQuotaState.mu.RLock()
	entry, ok := wbSchedulingQuotaState.entries[accountID]
	wbSchedulingQuotaState.mu.RUnlock()
	return entry, ok
}

// parseWorkbuddyQuotaSnapshot 从 account.Extra["wb_quota"] 解析积分快照（不修改原 map）。
func parseWorkbuddyQuotaSnapshot(extra map[string]any) *WorkbuddyQuotaSnapshot {
	if len(extra) == 0 {
		return nil
	}
	raw, ok := extra[workbuddyQuotaExtraKey]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case *WorkbuddyQuotaSnapshot:
		if v == nil {
			return nil
		}
		cp := *v
		return &cp
	case WorkbuddyQuotaSnapshot:
		cp := v
		return &cp
	case map[string]any:
		data, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var snap WorkbuddyQuotaSnapshot
		if err := json.Unmarshal(data, &snap); err != nil {
			return nil
		}
		return &snap
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var snap WorkbuddyQuotaSnapshot
		if err := json.Unmarshal(data, &snap); err != nil {
			return nil
		}
		return &snap
	}
}

func parseWorkbuddyExpiryTimestamp(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, time.FixedZone("CST", 8*3600)); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func workbuddyQuotaSnapshotUpdatedAt(snapshot *WorkbuddyQuotaSnapshot, fetchedAt time.Time) time.Time {
	if !fetchedAt.IsZero() {
		return fetchedAt
	}
	if snapshot == nil {
		return time.Time{}
	}
	if t, ok := parseWorkbuddyExpiryTimestamp(snapshot.UpdatedAt); ok {
		return t
	}
	return time.Time{}
}

func isWorkbuddyQuotaSnapshotFresh(snapshot *WorkbuddyQuotaSnapshot, fetchedAt time.Time, now time.Time) bool {
	if snapshot == nil {
		return false
	}
	updatedAt := workbuddyQuotaSnapshotUpdatedAt(snapshot, fetchedAt)
	if updatedAt.IsZero() || now.Sub(updatedAt) > workbuddySchedulingQuotaFreshTTL {
		return false
	}
	// 如果快照记录的最早到期时间已经过去，说明该批次积分已到期，需重新查询最新过期情况。
	if expAt, ok := parseWorkbuddyExpiryTimestamp(snapshot.ExpiringAt); ok && !expAt.After(now) {
		return false
	}
	return true
}

func defaultWorkbuddyQuotaProber(ctx context.Context, account *Account) (*WorkbuddyQuotaSnapshot, error) {
	if workbuddySchedulingQuotaProber != nil {
		return workbuddySchedulingQuotaProber(ctx, account)
	}
	svc := workbuddyRequestPathRefresher.Load()
	if svc == nil {
		return nil, nil
	}
	return svc.QueryWorkbuddyQuotaForAccount(ctx, account)
}

func hasWorkbuddyQuotaProber() bool {
	return workbuddySchedulingQuotaProber != nil || workbuddyRequestPathRefresher.Load() != nil
}

// workbuddyExpiryRank 表示单个 WorkBuddy 账号的积分过期调度优先级（越小越优先）。
type workbuddyExpiryRank struct {
	// tier: 0 = 有未来明确到期时刻；1 = 无明确到期时刻但 Expiring > 0；2 = 无过期积分
	tier     int
	expiryAt time.Time
}

func (r workbuddyExpiryRank) compare(other workbuddyExpiryRank) int {
	if r.tier != other.tier {
		if r.tier < other.tier {
			return -1
		}
		return 1
	}
	if r.tier == 0 {
		if r.expiryAt.Before(other.expiryAt) {
			return -1
		}
		if other.expiryAt.Before(r.expiryAt) {
			return 1
		}
	}
	return 0
}

func computeWorkbuddyExpiryRank(snapshot *WorkbuddyQuotaSnapshot, now time.Time) workbuddyExpiryRank {
	if snapshot == nil {
		return workbuddyExpiryRank{tier: 2}
	}
	hasBalance := snapshot.Unlimited || snapshot.Remain > 0 || snapshot.Expiring > 0
	if !hasBalance {
		return workbuddyExpiryRank{tier: 2}
	}
	if expAt, ok := parseWorkbuddyExpiryTimestamp(snapshot.ExpiringAt); ok && expAt.After(now) {
		return workbuddyExpiryRank{tier: 0, expiryAt: expAt}
	}
	if snapshot.Expiring > 0 {
		return workbuddyExpiryRank{tier: 1}
	}
	return workbuddyExpiryRank{tier: 2}
}

// workbuddyCreditExpiryOrder 持有单次调度周期内各 WorkBuddy 账号的积分过期排序视图。
type workbuddyCreditExpiryOrder struct {
	enabled bool
	ranks   map[int64]workbuddyExpiryRank
}

// prepareWorkbuddyCreditExpiryOrder 在账号调度前确保 WorkBuddy 候选账号的积分过期信息已查询，
// 并返回用于排序的过期优先级视图。无 WorkBuddy 账号时零开销直接返回。
func prepareWorkbuddyCreditExpiryOrder(ctx context.Context, accounts []*Account) workbuddyCreditExpiryOrder {
	if len(accounts) == 0 {
		return workbuddyCreditExpiryOrder{}
	}
	wbAccounts := make([]*Account, 0)
	seen := make(map[int64]struct{})
	for _, acc := range accounts {
		if acc == nil || acc.Platform != PlatformWorkbuddy {
			continue
		}
		if _, dup := seen[acc.ID]; dup {
			continue
		}
		seen[acc.ID] = struct{}{}
		wbAccounts = append(wbAccounts, acc)
	}
	if len(wbAccounts) == 0 {
		return workbuddyCreditExpiryOrder{}
	}

	now := workbuddySchedulingNow()
	snapshots := make(map[int64]*WorkbuddyQuotaSnapshot, len(wbAccounts))
	toProbe := make([]*Account, 0, len(wbAccounts))

	for _, acc := range wbAccounts {
		extraSnap := parseWorkbuddyQuotaSnapshot(acc.Extra)
		extraUpdated := workbuddyQuotaSnapshotUpdatedAt(extraSnap, time.Time{})

		entry, hasEntry := getWorkbuddySchedulingQuotaEntry(acc.ID)
		chosenSnap := extraSnap
		chosenFetched := time.Time{}
		if hasEntry && entry.snapshot != nil {
			entryUpdated := workbuddyQuotaSnapshotUpdatedAt(entry.snapshot, entry.fetchedAt)
			if extraSnap == nil || !extraUpdated.After(entryUpdated) {
				chosenSnap = entry.snapshot
				chosenFetched = entry.fetchedAt
			}
		}

		if chosenSnap != nil {
			snapshots[acc.ID] = chosenSnap
		}
		if isWorkbuddyQuotaSnapshotFresh(chosenSnap, chosenFetched, now) {
			continue
		}
		if hasEntry && !entry.failedAt.IsZero() && now.Sub(entry.failedAt) < workbuddySchedulingQuotaFailCooldown {
			continue
		}
		toProbe = append(toProbe, acc)
	}

	if len(toProbe) > 0 && hasWorkbuddyQuotaProber() {
		probeCtx, cancel := context.WithTimeout(ctx, workbuddySchedulingQuotaProbeTimeout)
		defer cancel()

		var (
			mu  sync.Mutex
			wg  sync.WaitGroup
			sem = make(chan struct{}, workbuddySchedulingQuotaMaxConcurrency)
		)
		for _, acc := range toProbe {
			acc := acc
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-probeCtx.Done():
					return
				}

				key := strconv.FormatInt(acc.ID, 10)
				val, err, _ := wbSchedulingQuotaState.sf.Do(key, func() (any, error) {
					snap, perr := defaultWorkbuddyQuotaProber(probeCtx, acc)
					if perr != nil {
						recordWorkbuddySchedulingQuotaFailure(acc.ID, workbuddySchedulingNow())
						return nil, perr
					}
					if snap != nil {
						recordWorkbuddySchedulingQuotaSnapshot(acc.ID, snap, workbuddySchedulingNow())
					}
					return snap, nil
				})
				if err != nil {
					slog.Warn("workbuddy pre-schedule quota expiry query failed",
						"account_id", acc.ID, "error", err)
					return
				}
				if snap, ok := val.(*WorkbuddyQuotaSnapshot); ok && snap != nil {
					mu.Lock()
					snapshots[acc.ID] = snap
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}

	ranks := make(map[int64]workbuddyExpiryRank, len(wbAccounts))
	hasAnyExpiring := false
	for _, acc := range wbAccounts {
		rank := computeWorkbuddyExpiryRank(snapshots[acc.ID], now)
		ranks[acc.ID] = rank
		if rank.tier < 2 {
			hasAnyExpiring = true
		}
	}
	if !hasAnyExpiring || len(wbAccounts) < 2 {
		return workbuddyCreditExpiryOrder{}
	}
	return workbuddyCreditExpiryOrder{
		enabled: true,
		ranks:   ranks,
	}
}

func (o workbuddyCreditExpiryOrder) rankOf(account *Account) workbuddyExpiryRank {
	if account == nil || !o.enabled {
		return workbuddyExpiryRank{tier: 2}
	}
	if r, ok := o.ranks[account.ID]; ok {
		return r
	}
	return workbuddyExpiryRank{tier: 2}
}

func (o workbuddyCreditExpiryOrder) compare(a, b *Account) int {
	if !o.enabled || a == nil || b == nil {
		return 0
	}
	if a.Platform != PlatformWorkbuddy || b.Platform != PlatformWorkbuddy {
		return 0
	}
	return o.rankOf(a).compare(o.rankOf(b))
}

// sortAccounts 仅在 WorkBuddy 账号占用的槽位内按积分过期优先级稳定重排，
// 保持非 WorkBuddy 账号在混合池中的原始位置不变且满足严格弱序。
func (o workbuddyCreditExpiryOrder) sortAccounts(accounts []*Account) {
	if !o.enabled || len(accounts) < 2 {
		return
	}
	indices := make([]int, 0, len(accounts))
	wbItems := make([]*Account, 0, len(accounts))
	for i, acc := range accounts {
		if acc != nil && acc.Platform == PlatformWorkbuddy {
			indices = append(indices, i)
			wbItems = append(wbItems, acc)
		}
	}
	if len(wbItems) < 2 {
		return
	}
	sort.SliceStable(wbItems, func(i, j int) bool {
		return o.rankOf(wbItems[i]).compare(o.rankOf(wbItems[j])) < 0
	})
	for i, idx := range indices {
		accounts[idx] = wbItems[i]
	}
}

// sortAccountWithLoad 与 sortAccounts 相同语义，作用于 []accountWithLoad。
func (o workbuddyCreditExpiryOrder) sortAccountWithLoad(items []accountWithLoad) {
	if !o.enabled || len(items) < 2 {
		return
	}
	indices := make([]int, 0, len(items))
	wbItems := make([]accountWithLoad, 0, len(items))
	for i, item := range items {
		if item.account != nil && item.account.Platform == PlatformWorkbuddy {
			indices = append(indices, i)
			wbItems = append(wbItems, item)
		}
	}
	if len(wbItems) < 2 {
		return
	}
	sort.SliceStable(wbItems, func(i, j int) bool {
		return o.rankOf(wbItems[i].account).compare(o.rankOf(wbItems[j].account)) < 0
	})
	for i, idx := range indices {
		items[idx] = wbItems[i]
	}
}

// sortCandidateScores 与 sortAccounts 相同语义，作用于高级调度器的候选切片。
func (o workbuddyCreditExpiryOrder) sortCandidateScores(items []openAIAccountCandidateScore) {
	if !o.enabled || len(items) < 2 {
		return
	}
	indices := make([]int, 0, len(items))
	wbItems := make([]openAIAccountCandidateScore, 0, len(items))
	for i, item := range items {
		if item.account != nil && item.account.Platform == PlatformWorkbuddy {
			indices = append(indices, i)
			wbItems = append(wbItems, item)
		}
	}
	if len(wbItems) < 2 {
		return
	}
	sort.SliceStable(wbItems, func(i, j int) bool {
		return o.rankOf(wbItems[i].account).compare(o.rankOf(wbItems[j].account)) < 0
	})
	for i, idx := range indices {
		items[idx] = wbItems[i]
	}
}

// allWorkbuddyCandidates 判断候选池是否全为 WorkBuddy 账号。
func allWorkbuddyCandidates(pool []openAIAccountCandidateScore) bool {
	if len(pool) == 0 {
		return false
	}
	for _, item := range pool {
		if item.account == nil || item.account.Platform != PlatformWorkbuddy {
			return false
		}
	}
	return true
}

// groupCandidatesByExpiryRank 把纯 WorkBuddy 候选池按过期优先级从高到低分桶，
// 同一过期时刻的账号落入同一桶以便继续走高级调度器组内评分与加权负载均衡。
func (o workbuddyCreditExpiryOrder) groupCandidatesByExpiryRank(pool []openAIAccountCandidateScore) [][]openAIAccountCandidateScore {
	if !o.enabled || len(pool) == 0 {
		return [][]openAIAccountCandidateScore{pool}
	}
	ordered := append([]openAIAccountCandidateScore(nil), pool...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return o.rankOf(ordered[i].account).compare(o.rankOf(ordered[j].account)) < 0
	})
	buckets := make([][]openAIAccountCandidateScore, 0, 4)
	start := 0
	for i := 1; i < len(ordered); i++ {
		if o.rankOf(ordered[i-1].account).compare(o.rankOf(ordered[i].account)) != 0 {
			buckets = append(buckets, ordered[start:i])
			start = i
		}
	}
	buckets = append(buckets, ordered[start:])
	return buckets
}

// filterByBestWorkbuddyExpiry 在分层过滤中仅保留积分过期优先级最高的 WorkBuddy 账号，
// 混合池中的非 WorkBuddy 账号原样保留。
func (o workbuddyCreditExpiryOrder) filterAccountWithLoad(accounts []accountWithLoad) []accountWithLoad {
	if !o.enabled || len(accounts) <= 1 {
		return accounts
	}
	var bestRank workbuddyExpiryRank
	foundWB := false
	for _, item := range accounts {
		if item.account == nil || item.account.Platform != PlatformWorkbuddy {
			continue
		}
		rank := o.rankOf(item.account)
		if !foundWB || rank.compare(bestRank) < 0 {
			bestRank = rank
			foundWB = true
		}
	}
	if !foundWB {
		return accounts
	}
	out := make([]accountWithLoad, 0, len(accounts))
	for _, item := range accounts {
		if item.account == nil || item.account.Platform != PlatformWorkbuddy {
			out = append(out, item)
			continue
		}
		if o.rankOf(item.account).compare(bestRank) == 0 {
			out = append(out, item)
		}
	}
	return out
}
