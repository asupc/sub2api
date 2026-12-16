//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func setupWorkbuddySchedulingTestEnv(t *testing.T, now time.Time) {
	t.Helper()
	resetWorkbuddySchedulingQuotaState()
	prevProber := workbuddySchedulingQuotaProber
	prevNow := workbuddySchedulingNow
	workbuddySchedulingNow = func() time.Time { return now }
	t.Cleanup(func() {
		workbuddySchedulingQuotaProber = prevProber
		workbuddySchedulingNow = prevNow
		resetWorkbuddySchedulingQuotaState()
	})
}

func TestPrepareWorkbuddyCreditExpiryOrder_QueriesMissingAndStaleBeforeScheduling(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	setupWorkbuddySchedulingTestEnv(t, now)

	var probed sync.Map
	var probeCount atomic.Int32
	workbuddySchedulingQuotaProber = func(ctx context.Context, acc *Account) (*WorkbuddyQuotaSnapshot, error) {
		probeCount.Add(1)
		probed.Store(acc.ID, true)
		switch acc.ID {
		case 1:
			// 无过期积分
			return &WorkbuddyQuotaSnapshot{
				Remain:    500,
				Total:     500,
				UpdatedAt: now.Format(time.RFC3339),
			}, nil
		case 2:
			// 24h 后过期
			return &WorkbuddyQuotaSnapshot{
				Remain:     200,
				Total:      300,
				Expiring:   100,
				ExpiringAt: now.Add(24 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			}, nil
		case 3:
			// 3h 后过期（最早）
			return &WorkbuddyQuotaSnapshot{
				Remain:     50,
				Total:      100,
				Expiring:   50,
				ExpiringAt: now.Add(3 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			}, nil
		default:
			return nil, nil
		}
	}

	accounts := []*Account{
		{ID: 1, Platform: PlatformWorkbuddy, Priority: 1}, // 无 wb_quota
		{
			ID:       2,
			Platform: PlatformWorkbuddy,
			Priority: 2,
			// 已超过 5m 新鲜度窗口 -> 需重新查询
			Extra: map[string]any{
				workbuddyQuotaExtraKey: map[string]any{
					"remain":     200,
					"total":      300,
					"updated_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
				},
			},
		},
		{
			ID:       3,
			Platform: PlatformWorkbuddy,
			Priority: 10, // 静态优先级最低，但积分最早过期
			// ExpiringAt 已过期 -> 需重新查询
			Extra: map[string]any{
				workbuddyQuotaExtraKey: map[string]any{
					"remain":      50,
					"total":       100,
					"expiring":    50,
					"expiring_at": now.Add(-1 * time.Minute).Format(time.RFC3339),
					"updated_at":  now.Add(-1 * time.Minute).Format(time.RFC3339),
				},
			},
		},
		{
			ID:       4,
			Platform: PlatformWorkbuddy,
			Priority: 3,
			// 新鲜快照（1 分钟前更新，12h 后过期）-> 不应重复打上游
			Extra: map[string]any{
				workbuddyQuotaExtraKey: map[string]any{
					"remain":      100,
					"total":       100,
					"expiring":    100,
					"expiring_at": now.Add(12 * time.Hour).Format(time.RFC3339),
					"updated_at":  now.Add(-1 * time.Minute).Format(time.RFC3339),
				},
			},
		},
	}

	order := prepareWorkbuddyCreditExpiryOrder(context.Background(), accounts)
	require.True(t, order.enabled)
	require.Equal(t, int32(3), probeCount.Load(), "应查询缺失/过期/过旧的 3 个账号，跳过新鲜快照账号 4")
	_, probed4 := probed.Load(int64(4))
	require.False(t, probed4)

	ordered := append([]*Account(nil), accounts...)
	order.sortAccounts(ordered)
	// 期望顺序：3 (3h) -> 4 (12h) -> 2 (24h) -> 1 (无过期)
	require.Equal(t, []int64{3, 4, 2, 1}, []int64{ordered[0].ID, ordered[1].ID, ordered[2].ID, ordered[3].ID})

	// 再次调度（仍在新鲜度窗口内）不应再触发上游探测
	order2 := prepareWorkbuddyCreditExpiryOrder(context.Background(), accounts)
	require.True(t, order2.enabled)
	require.Equal(t, int32(3), probeCount.Load(), "缓存命中后不应重复查询上游")
}

func TestPrepareWorkbuddyCreditExpiryOrder_ProbeFailureCooldownAndFallback(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	setupWorkbuddySchedulingTestEnv(t, now)

	var probeCalls atomic.Int32
	workbuddySchedulingQuotaProber = func(ctx context.Context, acc *Account) (*WorkbuddyQuotaSnapshot, error) {
		probeCalls.Add(1)
		return nil, errors.New("upstream timeout")
	}

	accounts := []*Account{
		{ID: 1, Platform: PlatformWorkbuddy, Priority: 1},
		{
			ID:       2,
			Platform: PlatformWorkbuddy,
			Priority: 2,
			// 旧快照里有未来到期时间，探测失败时应回退复用旧快照
			Extra: map[string]any{
				workbuddyQuotaExtraKey: map[string]any{
					"remain":      100,
					"total":       100,
					"expiring":    100,
					"expiring_at": now.Add(6 * time.Hour).Format(time.RFC3339),
					"updated_at":  now.Add(-20 * time.Minute).Format(time.RFC3339),
				},
			},
		},
	}

	order := prepareWorkbuddyCreditExpiryOrder(context.Background(), accounts)
	require.True(t, order.enabled)
	require.Equal(t, int32(2), probeCalls.Load())

	ordered := append([]*Account(nil), accounts...)
	order.sortAccounts(ordered)
	require.Equal(t, int64(2), ordered[0].ID, "探测失败应回退到旧快照，仍优先调度有过期积分的账号 2")

	// 失败冷却期内再次调度不应重复打上游
	_ = prepareWorkbuddyCreditExpiryOrder(context.Background(), accounts)
	require.Equal(t, int32(2), probeCalls.Load(), "失败冷却期内不应重复探测")
}

func TestWorkbuddyCreditExpiryOrder_ZeroQuotaClearsExpiringPriority(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	setupWorkbuddySchedulingTestEnv(t, now)
	workbuddySchedulingQuotaProber = nil

	acc1 := &Account{
		ID:       1,
		Platform: PlatformWorkbuddy,
		Extra: map[string]any{
			workbuddyQuotaExtraKey: WorkbuddyQuotaSnapshot{
				Remain:     50,
				Total:      100,
				Expiring:   50,
				ExpiringAt: now.Add(2 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			},
		},
	}
	acc2 := &Account{
		ID:       2,
		Platform: PlatformWorkbuddy,
		Extra: map[string]any{
			workbuddyQuotaExtraKey: WorkbuddyQuotaSnapshot{
				Remain:     100,
				Total:      100,
				Expiring:   100,
				ExpiringAt: now.Add(10 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			},
		},
	}

	// 402 清零账号 1 后，调度缓存应立刻失效其过期优先权
	ZeroWorkbuddyQuotaExtra(context.Background(), nil, acc1.ID)

	order := prepareWorkbuddyCreditExpiryOrder(context.Background(), []*Account{acc1, acc2})
	require.True(t, order.enabled)
	ordered := []*Account{acc1, acc2}
	order.sortAccounts(ordered)
	require.Equal(t, int64(2), ordered[0].ID, "账号 1 清零后应优先调度仍有过期积分的账号 2")
}

func TestWorkbuddyCreditExpiryOrder_MixedCompositePoolPreservesNonWorkbuddySlots(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	setupWorkbuddySchedulingTestEnv(t, now)
	workbuddySchedulingQuotaProber = nil

	oa1 := &Account{ID: 10, Platform: PlatformOpenAI, Priority: 1}
	wbNoExpiry := &Account{
		ID:       20,
		Platform: PlatformWorkbuddy,
		Priority: 1,
		Extra: map[string]any{
			workbuddyQuotaExtraKey: WorkbuddyQuotaSnapshot{Remain: 200, Total: 200, UpdatedAt: now.Format(time.RFC3339)},
		},
	}
	oa2 := &Account{ID: 30, Platform: PlatformOpenAI, Priority: 2}
	wbSoon := &Account{
		ID:       40,
		Platform: PlatformWorkbuddy,
		Priority: 5,
		Extra: map[string]any{
			workbuddyQuotaExtraKey: WorkbuddyQuotaSnapshot{
				Remain:     50,
				Total:      100,
				Expiring:   50,
				ExpiringAt: now.Add(4 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			},
		},
	}

	pool := []*Account{oa1, wbNoExpiry, oa2, wbSoon}
	order := prepareWorkbuddyCreditExpiryOrder(context.Background(), pool)
	require.True(t, order.enabled)
	order.sortAccounts(pool)

	require.Equal(t, []int64{10, 40, 30, 20}, []int64{pool[0].ID, pool[1].ID, pool[2].ID, pool[3].ID})
}

func TestOpenAIAccountScheduler_WorkbuddyExpiryPriority(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	setupWorkbuddySchedulingTestEnv(t, now)

	var probed atomic.Int32
	workbuddySchedulingQuotaProber = func(ctx context.Context, acc *Account) (*WorkbuddyQuotaSnapshot, error) {
		probed.Add(1)
		switch acc.ID {
		case 101:
			// 无过期，但静态优先级最高（Priority=1）
			return &WorkbuddyQuotaSnapshot{Remain: 1000, Total: 1000, UpdatedAt: now.Format(time.RFC3339)}, nil
		case 102:
			// 2 天后过期
			return &WorkbuddyQuotaSnapshot{
				Remain:     300,
				Total:      300,
				Expiring:   300,
				ExpiringAt: now.Add(48 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			}, nil
		case 103:
			// 6 小时后过期（最早），但静态优先级最低（Priority=50）
			return &WorkbuddyQuotaSnapshot{
				Remain:     100,
				Total:      100,
				Expiring:   100,
				ExpiringAt: now.Add(6 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			}, nil
		default:
			return nil, nil
		}
	}

	svc := &OpenAIGatewayService{}
	sched := &defaultOpenAIAccountScheduler{
		service: svc,
		stats:   newOpenAIAccountRuntimeStats(),
	}
	filtered := []*Account{
		{ID: 101, Platform: PlatformWorkbuddy, Priority: 1, Concurrency: 5},
		{ID: 102, Platform: PlatformWorkbuddy, Priority: 10, Concurrency: 5},
		{ID: 103, Platform: PlatformWorkbuddy, Priority: 50, Concurrency: 5},
	}

	plan := sched.buildOpenAIAccountLoadPlan(
		context.Background(),
		OpenAIAccountScheduleRequest{Platform: PlatformWorkbuddy},
		filtered,
		map[int64]*AccountLoadInfo{},
	)
	require.Equal(t, int32(3), probed.Load(), "高级调度器在构建调度计划前应先查询 WorkBuddy 积分过期情况")
	require.Len(t, plan.selectionOrder, 3)
	require.Equal(t, int64(103), plan.selectionOrder[0].account.ID, "最早过期的账号 103 应排在首位")
	require.Equal(t, int64(102), plan.selectionOrder[1].account.ID, "其次过期账号 102 应排在第二")
	require.Equal(t, int64(101), plan.selectionOrder[2].account.ID, "无过期积分账号 101 应排在最后")
}

func TestOpenAIGatewayService_SelectBestAccount_WorkbuddyExpiryPriority(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	setupWorkbuddySchedulingTestEnv(t, now)

	workbuddySchedulingQuotaProber = func(ctx context.Context, acc *Account) (*WorkbuddyQuotaSnapshot, error) {
		switch acc.ID {
		case 1:
			return &WorkbuddyQuotaSnapshot{Remain: 500, Total: 500, UpdatedAt: now.Format(time.RFC3339)}, nil
		case 2:
			return &WorkbuddyQuotaSnapshot{
				Remain:     100,
				Total:      100,
				Expiring:   100,
				ExpiringAt: now.Add(5 * time.Hour).Format(time.RFC3339),
				UpdatedAt:  now.Format(time.RFC3339),
			}, nil
		default:
			return nil, nil
		}
	}

	svc := &OpenAIGatewayService{}
	accounts := []Account{
		{ID: 1, Platform: PlatformWorkbuddy, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Priority: 1},
		{ID: 2, Platform: PlatformWorkbuddy, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Priority: 10},
	}

	selected, _, _ := svc.selectBestAccount(context.Background(), nil, PlatformWorkbuddy, accounts, "", nil, false, "", false)
	require.NotNil(t, selected)
	require.Equal(t, int64(2), selected.ID, "应先查积分过期并优先调度有过期积分的账号 2")
}
