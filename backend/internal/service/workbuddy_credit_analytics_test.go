package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubWorkbuddyCreditRepo struct {
	snapshots      []WorkbuddyBalanceSnapshotRow
	ledger         []WorkbuddyCreditLedgerRow
	hourly         []WorkbuddyCreditUsageBucketRow
	reqCredit      map[string]float64
	sumCredits     float64
	batchFlushCall int
}

func (r *stubWorkbuddyCreditRepo) InsertBalanceSnapshot(_ context.Context, row WorkbuddyBalanceSnapshotRow) error {
	row.ID = int64(len(r.snapshots) + 1)
	r.snapshots = append(r.snapshots, row)
	return nil
}

func (r *stubWorkbuddyCreditRepo) LatestBalanceSnapshotByAccount(_ context.Context, accountID int64) (*WorkbuddyBalanceSnapshotRow, error) {
	for i := len(r.snapshots) - 1; i >= 0; i-- {
		if r.snapshots[i].AccountID == accountID {
			cp := r.snapshots[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (r *stubWorkbuddyCreditRepo) ListBalanceSnapshots(_ context.Context, since time.Time, realm string, accountID int64) ([]WorkbuddyBalanceSnapshotRow, error) {
	var out []WorkbuddyBalanceSnapshotRow
	for _, s := range r.snapshots {
		if s.SampledAt.Before(since) {
			continue
		}
		if realm != "" && s.Realm != realm {
			continue
		}
		if accountID > 0 && s.AccountID != accountID {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func (r *stubWorkbuddyCreditRepo) InsertCreditLedger(_ context.Context, row WorkbuddyCreditLedgerRow) error {
	row.ID = int64(len(r.ledger) + 1)
	r.ledger = append(r.ledger, row)
	return nil
}

func (r *stubWorkbuddyCreditRepo) ListCreditLedger(_ context.Context, _ WorkbuddyLedgerQuery) ([]WorkbuddyCreditLedgerRow, int64, WorkbuddyLedgerSummary, error) {
	return r.ledger, int64(len(r.ledger)), WorkbuddyLedgerSummary{}, nil
}

func (r *stubWorkbuddyCreditRepo) LatestCreditLedgerByAccount(_ context.Context, accountID int64) (*WorkbuddyCreditLedgerRow, error) {
	for i := len(r.ledger) - 1; i >= 0; i-- {
		if r.ledger[i].AccountID == accountID {
			cp := r.ledger[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (r *stubWorkbuddyCreditRepo) SumRequestCredits(_ context.Context, _ int64, _, _ time.Time) (float64, error) {
	return r.sumCredits, nil
}

func (r *stubWorkbuddyCreditRepo) UpsertUsageBatch(_ context.Context, buckets []WorkbuddyCreditUsageBucketRow, credits []WorkbuddyRequestCreditRow) error {
	r.batchFlushCall++
	r.hourly = append(r.hourly, buckets...)
	if r.reqCredit == nil {
		r.reqCredit = map[string]float64{}
	}
	for _, c := range credits {
		r.reqCredit[c.RequestID] = c.Credits
	}
	return nil
}

func (r *stubWorkbuddyCreditRepo) ListHourlyUsage(_ context.Context, _, _ time.Time, _ string, _ int64, _ string) ([]WorkbuddyCreditUsageBucketRow, error) {
	return r.hourly, nil
}

func (r *stubWorkbuddyCreditRepo) GetRequestCredits(_ context.Context, requestIDs []string) (map[string]float64, error) {
	out := map[string]float64{}
	for _, id := range requestIDs {
		if v, ok := r.reqCredit[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func (r *stubWorkbuddyCreditRepo) WithAccountObservationLock(ctx context.Context, _ int64, fn func(ctx context.Context, txRepo WorkbuddyCreditRepository) error) error {
	return fn(ctx, r)
}

func (r *stubWorkbuddyCreditRepo) RunCreditRetention(_ context.Context, _ time.Time, _ string, _, _, _, _ int) (WorkbuddyCreditRetentionResult, error) {
	return WorkbuddyCreditRetentionResult{}, nil
}

func TestWorkbuddyCreditBalanceObservationThrottleAndLedger(t *testing.T) {
	repo := &stubWorkbuddyCreditRepo{}
	svc := NewWorkbuddyCreditAnalyticsService(repo, nil, nil)

	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	now := base
	svc.now = func() time.Time { return now }

	acct1 := &Account{ID: 1, Name: "wb-cn-1", Platform: PlatformWorkbuddy, Credentials: map[string]any{"realm": "cn"}}
	acct2 := &Account{ID: 2, Name: "wb-global-1", Platform: PlatformWorkbuddy, Credentials: map[string]any{"realm": "global"}}

	// 首次观测：写入水位，但仅建基线不写流水
	svc.RecordBalanceObservation(context.Background(), acct1, &WorkbuddyQuotaSnapshot{Remain: 500, Total: 1000}, "balance_sync", "")
	svc.RecordBalanceObservation(context.Background(), acct2, &WorkbuddyQuotaSnapshot{Remain: 300, Total: 500}, "balance_sync", "")
	require.Len(t, repo.snapshots, 2, "two distinct accounts must both record snapshots")
	require.Empty(t, repo.ledger, "first observation establishes baseline without ledger row")

	// 10 分钟后 acct1 签到 +30：水位被 30m 节流跳过，但流水正常留痕
	now = base.Add(10 * time.Minute)
	svc.RecordBalanceObservation(context.Background(), acct1, &WorkbuddyQuotaSnapshot{Remain: 530, Total: 1000}, "checkin", "每日签到")
	require.Len(t, repo.snapshots, 2, "within 30m window should throttle snapshot")
	require.Len(t, repo.ledger, 1)
	require.Equal(t, int64(30), repo.ledger[0].Delta)
	require.Equal(t, "checkin", repo.ledger[0].Source)

	// 31 分钟后 acct1 消耗 -15：水位重新落点 + 流水留痕（基线取更新的流水 after_credits）
	now = base.Add(31 * time.Minute)
	svc.RecordBalanceObservation(context.Background(), acct1, &WorkbuddyQuotaSnapshot{Remain: 515, Total: 1000}, "balance_sync", "")
	require.Len(t, repo.snapshots, 3)
	require.Len(t, repo.ledger, 2)
	require.Equal(t, int64(-15), repo.ledger[1].Delta)
	require.Equal(t, int64(530), repo.ledger[1].BeforeCredits)

	// 异常巨额跳变 (>1_000_000) 与企业不限量不污染流水
	now = base.Add(65 * time.Minute)
	svc.RecordBalanceObservation(context.Background(), acct1, &WorkbuddyQuotaSnapshot{Remain: 5_000_000}, "balance_sync", "")
	svc.RecordBalanceObservation(context.Background(), acct1, &WorkbuddyQuotaSnapshot{Remain: 1 << 40, Unlimited: true}, "balance_sync", "")
	require.Len(t, repo.ledger, 2, "abnormal delta and unlimited sentinel must not pollute ledger")
}

// 回归：进程重启后首次观测应先读取旧基线再插入新快照，不能把刚写入的新余额当成旧基线而吞掉变动。
func TestWorkbuddyCreditLedgerRestartBaselineNotSwallowed(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	repo := &stubWorkbuddyCreditRepo{
		snapshots: []WorkbuddyBalanceSnapshotRow{{
			ID:          1,
			AccountID:   1,
			Realm:       "cn",
			Remain:      500,
			Total:       1000,
			SampledAt:   base.Add(-2 * time.Hour),
			Granularity: "raw",
		}},
		sumCredits: 12.25,
	}
	svc := NewWorkbuddyCreditAnalyticsService(repo, nil, nil)
	now := base
	svc.now = func() time.Time { return now }

	acct := &Account{ID: 1, Name: "wb-cn-1", Platform: PlatformWorkbuddy, Credentials: map[string]any{"realm": "cn"}}
	svc.RecordBalanceObservation(context.Background(), acct, &WorkbuddyQuotaSnapshot{Remain: 480, Total: 1000}, "balance_sync", "重启后首次余额刷新")

	require.Len(t, repo.snapshots, 2, "stale snapshot should be followed by a fresh sample")
	require.Len(t, repo.ledger, 1, "restart first observation must not swallow the balance delta")
	require.Equal(t, int64(500), repo.ledger[0].BeforeCredits)
	require.Equal(t, int64(480), repo.ledger[0].AfterCredits)
	require.Equal(t, int64(-20), repo.ledger[0].Delta)
	require.InDelta(t, 12.25, repo.ledger[0].MeasuredCredits, 0.0001)
}

// 回归：WorkBuddy 上游 PromptTokens 含缓存命中，小时聚合不得重复计缓存；请求用量经内存聚合并批量落库。
func TestWorkbuddyCreditRequestUsageTokenDedupAndBatchFlush(t *testing.T) {
	repo := &stubWorkbuddyCreditRepo{}
	svc := NewWorkbuddyCreditAnalyticsService(repo, nil, nil)
	now := time.Date(2026, 12, 16, 10, 15, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	acct := &Account{ID: 1, Name: "wb-cn-1", Platform: PlatformWorkbuddy, Credentials: map[string]any{"realm": "cn"}}
	svc.RecordRequestUsage(context.Background(), acct, "req-1", "model-a", OpenAIUsage{
		InputTokens:          1000, // 含 400 缓存命中
		CacheReadInputTokens: 400,
		OutputTokens:         100,
		Credits:              2.5,
	})
	require.Empty(t, repo.hourly, "request usage must be buffered, not written synchronously")
	require.Zero(t, repo.reqCredit["req-1"])

	svc.FlushPending(context.Background())
	require.Equal(t, 1, repo.batchFlushCall)
	require.Len(t, repo.hourly, 1)
	b := repo.hourly[0]
	require.Equal(t, int64(1), b.Requests)
	require.Equal(t, int64(600), b.PromptTokens, "cached tokens must be stripped from prompt tokens")
	require.Equal(t, int64(400), b.CacheReadTokens)
	require.Equal(t, int64(100), b.CompletionTokens)
	require.Equal(t, int64(1100), b.TotalTokens, "cache must not be double counted")
	require.InDelta(t, 2.5, b.Credits, 0.0001)
	require.Equal(t, int64(1), b.CreditSamples)
	require.Equal(t, int64(1100), b.CreditTokens)
	require.InDelta(t, 2.5, repo.reqCredit["req-1"], 0.0001)

	// 同小时同账号同模型再次入队应合并为一个聚合桶
	svc.RecordRequestUsage(context.Background(), acct, "req-2", "model-a", OpenAIUsage{
		InputTokens:  200,
		OutputTokens: 50,
		Credits:      1.5,
	})
	svc.FlushPending(context.Background())
	require.Len(t, repo.hourly, 2, "flush appends one merged bucket per window")
	b2 := repo.hourly[1]
	require.Equal(t, int64(1), b2.Requests)
	require.Equal(t, int64(250), b2.TotalTokens)
}

func TestWorkbuddyOpsBalanceIntervalIs30Minutes(t *testing.T) {
	svc := NewWorkbuddyOpsService(nil, nil, nil, time.Minute)
	var found bool
	for _, task := range svc.Tasks() {
		if task.ID == "balance" {
			found = true
			require.Equal(t, 30*time.Minute, task.Interval)
		}
	}
	require.True(t, found)
}
