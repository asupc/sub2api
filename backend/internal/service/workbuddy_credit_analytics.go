package service

// workbuddy_credit_analytics.go 二开新增：WorkBuddy 积分中心观测服务。
//
// 仅面向 workbuddy 平台，提供五项核心能力（参照 workbuddy2api-panel）：
//   1. GetOverview：全池与分域（CN / Global）可用积分汇总 + 积分到期提醒（含日均需耗）
//   2. GetPackages：逐包积分构成对比 + 按到期日聚合分布（复用 pkg/workbuddy CreditPackages）
//   3. GetBalanceHistory：30 分钟定时水位折线 + 每日净增/净减 + 按账号消耗/到账下界估算
//   4. GetConsumption：按小时/按天 Token & 积分双轴明细 + 按账号/按模型积分扣除与 token/积分兑换率
//   5. GetLedger：每次余额刷新变动留痕的审计流水

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
)

const (
	// workbuddyBalanceSampleInterval 余额水位采样节流间隔（按账号独立计时）。
	workbuddyBalanceSampleInterval = 30 * time.Minute
	// workbuddyLedgerMaxDelta 单次变动留痕上限（过滤企业不限量哨兵值与上游脏数据）。
	workbuddyLedgerMaxDelta int64 = 1_000_000
	// workbuddyPackagesCacheTTL 逐包构成查询的短 TTL 缓存，避免高频刷上游。
	workbuddyPackagesCacheTTL = 60 * time.Second
	// workbuddyExpectedSamplesPerDay 理论值 48 点/天；>=40 视为采样完整。
	workbuddyExpectedSamplesPerDay = 40
	// workbuddyUsageFlushInterval 请求用量内存聚合的异步落库周期。
	workbuddyUsageFlushInterval = 5 * time.Second
	// workbuddyUsageFlushSignalThreshold 待落库条目达到该数量时立即触发一次异步落库。
	workbuddyUsageFlushSignalThreshold = 500
	// 观测表保留天数：原始快照降采样为日级后保留 rawDays 天，日级保留 dailyDays 天，
	// 小时桶与单请求积分映射按各自保留窗口清理。
	workbuddyRetentionRawDays           = 14
	workbuddyRetentionDailyDays         = 180
	workbuddyRetentionHourlyDays        = 180
	workbuddyRetentionRequestCreditDays = 30
)

// WorkbuddyBalanceSnapshotRow 余额水位采样行。
type WorkbuddyBalanceSnapshotRow struct {
	ID          int64     `json:"id"`
	AccountID   int64     `json:"account_id"`
	Realm       string    `json:"realm"`
	Remain      int64     `json:"remain"`
	Total       int64     `json:"total"`
	Expiring    int64     `json:"expiring"`
	SampledAt   time.Time `json:"sampled_at"`
	Granularity string    `json:"granularity"`
}

// WorkbuddyCreditLedgerRow 积分变动流水行。
type WorkbuddyCreditLedgerRow struct {
	ID              int64     `json:"id"`
	AccountID       int64     `json:"account_id"`
	AccountName     string    `json:"account_name"`
	Realm           string    `json:"realm"`
	BeforeCredits   int64     `json:"before_credits"`
	AfterCredits    int64     `json:"after_credits"`
	Delta           int64     `json:"delta"`
	Source          string    `json:"source"`
	Note            string    `json:"note"`
	MeasuredCredits float64   `json:"measured_credits"`
	CreatedAt       time.Time `json:"created_at"`
}

// WorkbuddyRequestCreditRow 单请求实测积分消耗映射行。
type WorkbuddyRequestCreditRow struct {
	RequestID string  `json:"request_id"`
	AccountID int64   `json:"account_id"`
	Credits   float64 `json:"credits"`
}

// WorkbuddyCreditRetentionResult 保留策略清理结果（各表受影响行数）。
type WorkbuddyCreditRetentionResult struct {
	RolledSnapshots       int64 `json:"rolled_snapshots"`
	DeletedRawSnapshots   int64 `json:"deleted_raw_snapshots"`
	DeletedDailySnapshots int64 `json:"deleted_daily_snapshots"`
	DeletedHourlyRows     int64 `json:"deleted_hourly_rows"`
	DeletedRequestCredits int64 `json:"deleted_request_credits"`
}

// WorkbuddyCreditUsageBucketRow 小时级积分与 Token 聚合桶。
type WorkbuddyCreditUsageBucketRow struct {
	BucketHour       time.Time `json:"bucket_hour"`
	AccountID        int64     `json:"account_id"`
	Realm            string    `json:"realm"`
	Model            string    `json:"model"`
	Requests         int64     `json:"requests"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	TotalTokens      int64     `json:"total_tokens"`
	Credits          float64   `json:"credits"`
	CreditSamples    int64     `json:"credit_samples"`
	CreditTokens     int64     `json:"credit_tokens"`
}

// WorkbuddyLedgerQuery 流水查询条件。
type WorkbuddyLedgerQuery struct {
	Page      int
	PageSize  int
	AccountID int64
	Realm     string
	Direction string // all | in | out
	Source    string
	StartTime *time.Time
	EndTime   *time.Time
}

// WorkbuddyLedgerSummary 流水区间汇总。
type WorkbuddyLedgerSummary struct {
	TotalIn  int64 `json:"total_in"`
	TotalOut int64 `json:"total_out"`
	Net      int64 `json:"net"`
}

// WorkbuddyCreditRepository WorkBuddy 积分中心观测数据的窄仓库接口。
type WorkbuddyCreditRepository interface {
	InsertBalanceSnapshot(ctx context.Context, row WorkbuddyBalanceSnapshotRow) error
	LatestBalanceSnapshotByAccount(ctx context.Context, accountID int64) (*WorkbuddyBalanceSnapshotRow, error)
	ListBalanceSnapshots(ctx context.Context, since time.Time, realm string, accountID int64) ([]WorkbuddyBalanceSnapshotRow, error)

	InsertCreditLedger(ctx context.Context, row WorkbuddyCreditLedgerRow) error
	ListCreditLedger(ctx context.Context, q WorkbuddyLedgerQuery) ([]WorkbuddyCreditLedgerRow, int64, WorkbuddyLedgerSummary, error)
	LatestCreditLedgerByAccount(ctx context.Context, accountID int64) (*WorkbuddyCreditLedgerRow, error)
	SumRequestCredits(ctx context.Context, accountID int64, from, to time.Time) (float64, error)

	UpsertUsageBatch(ctx context.Context, buckets []WorkbuddyCreditUsageBucketRow, credits []WorkbuddyRequestCreditRow) error
	ListHourlyUsage(ctx context.Context, start, end time.Time, realm string, accountID int64, model string) ([]WorkbuddyCreditUsageBucketRow, error)

	GetRequestCredits(ctx context.Context, requestIDs []string) (map[string]float64, error)

	// WithAccountObservationLock 以账号粒度串行化一次余额观测（含基线读取、快照写入、
	// 流水写入）；回调收到的 repo 绑定在同一事务上，多副本/并发下不会重复记账。
	WithAccountObservationLock(ctx context.Context, accountID int64, fn func(ctx context.Context, txRepo WorkbuddyCreditRepository) error) error

	// RunCreditRetention 执行观测表降采样与过期清理。
	RunCreditRetention(ctx context.Context, now time.Time, tz string, rawDays, dailyDays, hourlyDays, requestCreditDays int) (WorkbuddyCreditRetentionResult, error)
}

// ---------- API 响应模型 ----------

type WorkbuddyRealmSummary struct {
	Realm        string `json:"realm"`
	AccountCount int    `json:"account_count"`
	ActiveCount  int    `json:"active_count"`
	Remain       int64  `json:"remain"`
	Total        int64  `json:"total"`
	Expiring     int64  `json:"expiring"`
}

type WorkbuddyExpiryReminderItem struct {
	AccountID       int64   `json:"account_id"`
	AccountName     string  `json:"account_name"`
	Realm           string  `json:"realm"`
	Status          string  `json:"status"` // active | paused | disabled
	Schedulable     bool    `json:"schedulable"`
	Remain          int64   `json:"remain"`
	Expiring        int64   `json:"expiring"`
	ExpiringAt      string  `json:"expiring_at"`
	ExpiryDate      string  `json:"expiry_date"`
	DaysLeft        int     `json:"days_left"`
	DailyBurnNeeded float64 `json:"daily_burn_needed"`
	UpdatedAt       string  `json:"updated_at"`
}

type WorkbuddyExpiryDateTotal struct {
	ExpiryDate   string `json:"expiry_date"`
	DaysLeft     int    `json:"days_left"`
	Expiring     int64  `json:"expiring"`
	AccountCount int    `json:"account_count"`
}

type WorkbuddyCreditOverviewResponse struct {
	TotalAccounts    int                           `json:"total_accounts"`
	ActiveAccounts   int                           `json:"active_accounts"`
	PausedAccounts   int                           `json:"paused_accounts"`
	DisabledAccounts int                           `json:"disabled_accounts"`
	TotalRemain      int64                         `json:"total_remain"`
	TotalCapacity    int64                         `json:"total_capacity"`
	TotalExpiring    int64                         `json:"total_expiring"`
	Realms           []WorkbuddyRealmSummary       `json:"realms"`
	ExpiryReminders  []WorkbuddyExpiryReminderItem `json:"expiry_reminders"`
	ExpiryByDate     []WorkbuddyExpiryDateTotal    `json:"expiry_by_date"`
	UpdatedAt        string                        `json:"updated_at"`
}

type WorkbuddyAccountPackagesRow struct {
	AccountID   int64                     `json:"account_id"`
	AccountName string                    `json:"account_name"`
	Realm       string                    `json:"realm"`
	Status      string                    `json:"status"`
	Enterprise  bool                      `json:"enterprise,omitempty"`
	Unlimited   bool                      `json:"unlimited,omitempty"`
	Remain      int64                     `json:"remain"`
	Size        int64                     `json:"size"`
	Packages    []workbuddy.CreditPackage `json:"packages"`
	Error       string                    `json:"error,omitempty"`
}

type WorkbuddyPackageExpirySlice struct {
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Remain      int64  `json:"remain"`
}

type WorkbuddyPackageExpiryDay struct {
	Date   string                        `json:"date"`
	Total  int64                         `json:"total"`
	Slices []WorkbuddyPackageExpirySlice `json:"slices"`
}

type WorkbuddyCreditPackagesResponse struct {
	Accounts   []WorkbuddyAccountPackagesRow `json:"accounts"`
	ExpiryDays []WorkbuddyPackageExpiryDay   `json:"expiry_days"`
	CachedAt   string                        `json:"cached_at"`
}

type WorkbuddyBalancePoint struct {
	Timestamp int64 `json:"ts"`
	Remain    int64 `json:"remain"`
}

type WorkbuddyBalanceSeries struct {
	AccountID   int64                   `json:"account_id"`
	AccountName string                  `json:"account_name"`
	Realm       string                  `json:"realm"`
	Status      string                  `json:"status"`
	Points      []WorkbuddyBalancePoint `json:"points"`
}

type WorkbuddyBalanceDailyItem struct {
	Date        string `json:"date"`
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Realm       string `json:"realm"`
	NetDelta    int64  `json:"net_delta"`
	ConsumedEst int64  `json:"consumed_est"`
	GainedEst   int64  `json:"gained_est"`
	Samples     int    `json:"samples"`
	Incomplete  bool   `json:"incomplete"`
}

type WorkbuddyBalanceAccountSummary struct {
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Realm       string `json:"realm"`
	Status      string `json:"status"`
	Current     int64  `json:"current"`
	Min         int64  `json:"min"`
	Max         int64  `json:"max"`
	NetChange   int64  `json:"net_change"`
	TodayNet    int64  `json:"today_net"`
	Yesterday   int64  `json:"yesterday_net"`
	ConsumedEst int64  `json:"consumed_est"`
	GainedEst   int64  `json:"gained_est"`
	Samples     int    `json:"samples"`
}

type WorkbuddyBalanceHistoryResponse struct {
	Days         int                              `json:"days"`
	Realm        string                           `json:"realm"`
	TotalCurrent int64                            `json:"total_current"`
	TotalNet     int64                            `json:"total_net"`
	TotalBurnEst int64                            `json:"total_burn_est"`
	TotalGainEst int64                            `json:"total_gain_est"`
	RealmCounts  map[string]int                   `json:"realm_counts"`
	Series       []WorkbuddyBalanceSeries         `json:"series"`
	Daily        []WorkbuddyBalanceDailyItem      `json:"daily"`
	Summary      []WorkbuddyBalanceAccountSummary `json:"summary"`
	GeneratedAt  string                           `json:"generated_at"`
}

type WorkbuddyConsumptionPeriodRow struct {
	Period           string  `json:"period"`
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	Credits          float64 `json:"credits"`
	CreditSamples    int64   `json:"credit_samples"`
	TokensPerCredit  float64 `json:"tokens_per_credit"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
}

type WorkbuddyConsumptionDimRow struct {
	Key              string  `json:"key"`
	Label            string  `json:"label"`
	Realm            string  `json:"realm,omitempty"`
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	Credits          float64 `json:"credits"`
	CreditSamples    int64   `json:"credit_samples"`
	AvgCreditsPerReq float64 `json:"avg_credits_per_req"`
	TokensPerCredit  float64 `json:"tokens_per_credit"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
}

type WorkbuddyConsumptionKPI struct {
	TotalRequests    int64   `json:"total_requests"`
	TotalTokens      int64   `json:"total_tokens"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	TotalCredits     float64 `json:"total_credits"`
	CreditSamples    int64   `json:"credit_samples"`
	AvgCreditsPerReq float64 `json:"avg_credits_per_req"`
	TokensPerCredit  float64 `json:"tokens_per_credit"`
}

type WorkbuddyConsumptionResponse struct {
	Granularity string                          `json:"granularity"`
	KPI         WorkbuddyConsumptionKPI         `json:"kpi"`
	Periods     []WorkbuddyConsumptionPeriodRow `json:"periods"`
	ByAccount   []WorkbuddyConsumptionDimRow    `json:"by_account"`
	ByModel     []WorkbuddyConsumptionDimRow    `json:"by_model"`
}

type WorkbuddyLedgerResponse struct {
	Items    []WorkbuddyCreditLedgerRow `json:"items"`
	Total    int64                      `json:"total"`
	Page     int                        `json:"page"`
	PageSize int                        `json:"page_size"`
	Summary  WorkbuddyLedgerSummary     `json:"summary"`
}

// ---------- Service 实现 ----------

// WorkbuddyCreditAnalyticsService WorkBuddy 积分中心观测服务。
type WorkbuddyCreditAnalyticsService struct {
	repo         WorkbuddyCreditRepository
	accountRepo  AccountRepository
	oauthService *WorkbuddyOAuthService
	now          func() time.Time

	refreshBusy atomic.Bool

	pkgMu       sync.Mutex
	pkgCache    *WorkbuddyCreditPackagesResponse
	pkgCachedAt time.Time
	pkgCacheKey string

	// 请求用量内存聚合：RecordRequestUsage 只做 O(1) 入队，由后台 loop 定时批量落库。
	pendingMu      sync.Mutex
	pendingBuckets map[workbuddyUsageBucketKey]*WorkbuddyCreditUsageBucketRow
	pendingCredits map[string]WorkbuddyRequestCreditRow
	flushSignal    chan struct{}
	flushOnce      sync.Once
	flushMu        sync.Mutex
}

type workbuddyUsageBucketKey struct {
	hour      time.Time
	accountID int64
	realm     string
	model     string
}

// SetWorkbuddyCreditAnalyticsService 注入 WorkBuddy 积分中心观测服务（可选）。
func (s *OpenAIGatewayService) SetWorkbuddyCreditAnalyticsService(svc *WorkbuddyCreditAnalyticsService) {
	if s != nil {
		s.workbuddyCreditAnalytics = svc
	}
}

// NewWorkbuddyCreditAnalyticsService 构造 WorkBuddy 积分观测服务。
func NewWorkbuddyCreditAnalyticsService(
	repo WorkbuddyCreditRepository,
	accountRepo AccountRepository,
	oauthService *WorkbuddyOAuthService,
) *WorkbuddyCreditAnalyticsService {
	return &WorkbuddyCreditAnalyticsService{
		repo:           repo,
		accountRepo:    accountRepo,
		oauthService:   oauthService,
		now:            time.Now,
		pendingBuckets: make(map[workbuddyUsageBucketKey]*WorkbuddyCreditUsageBucketRow),
		pendingCredits: make(map[string]WorkbuddyRequestCreditRow),
		flushSignal:    make(chan struct{}, 1),
	}
}

// RecordRequestUsage 记录单次 WorkBuddy 请求的 Token 与积分消耗（best-effort）。
// 仅做内存聚合入队，实际落库由 FlushPending 定时批量完成，避免每请求同步写两次 DB。
func (s *WorkbuddyCreditAnalyticsService) RecordRequestUsage(
	ctx context.Context,
	account *Account,
	requestID string,
	model string,
	usage OpenAIUsage,
) {
	if s == nil || s.repo == nil || account == nil || account.Platform != PlatformWorkbuddy {
		return
	}
	now := s.now().UTC()
	bucketHour := now.Truncate(time.Hour)
	realm := workbuddyAccountRealm(account)
	modelName := strings.TrimSpace(model)
	if modelName == "" {
		modelName = "(unknown)"
	}

	// Token 口径统一走 billingUsageTokens：WorkBuddy 适配层把上游 OpenAI 口径的
	// PromptTokens（含缓存命中）直接赋给 InputTokens，这里先剥离缓存读/写，
	// 避免 total_tokens 重复计入缓存；缓存写并入 prompt 侧统计。
	tokens := usage.billingUsageTokens()
	promptTokens := int64(tokens.InputTokens) + int64(tokens.CacheCreationTokens)
	completionTokens := int64(tokens.OutputTokens)
	cacheReadTokens := int64(tokens.CacheReadTokens)
	totalTokens := promptTokens + completionTokens + cacheReadTokens

	key := workbuddyUsageBucketKey{
		hour:      bucketHour,
		accountID: account.ID,
		realm:     realm,
		model:     modelName,
	}
	reqID := strings.TrimSpace(requestID)

	s.pendingMu.Lock()
	bucket, ok := s.pendingBuckets[key]
	if !ok {
		bucket = &WorkbuddyCreditUsageBucketRow{
			BucketHour: bucketHour,
			AccountID:  account.ID,
			Realm:      realm,
			Model:      modelName,
		}
		s.pendingBuckets[key] = bucket
	}
	bucket.Requests++
	bucket.PromptTokens += promptTokens
	bucket.CompletionTokens += completionTokens
	bucket.CacheReadTokens += cacheReadTokens
	bucket.TotalTokens += totalTokens
	if usage.Credits > 0 {
		bucket.Credits += usage.Credits
		bucket.CreditSamples++
		bucket.CreditTokens += totalTokens
		if reqID != "" {
			s.pendingCredits[reqID] = WorkbuddyRequestCreditRow{
				RequestID: reqID,
				AccountID: account.ID,
				Credits:   usage.Credits,
			}
		}
	}
	pendingItems := len(s.pendingBuckets) + len(s.pendingCredits)
	s.pendingMu.Unlock()

	s.ensureFlushLoop()
	if pendingItems >= workbuddyUsageFlushSignalThreshold {
		select {
		case s.flushSignal <- struct{}{}:
		default:
		}
	}
}

// ensureFlushLoop 惰性启动后台批量落库循环（每个服务实例仅一个 goroutine）。
func (s *WorkbuddyCreditAnalyticsService) ensureFlushLoop() {
	s.flushOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(workbuddyUsageFlushInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					s.FlushPending(context.Background())
				case <-s.flushSignal:
					s.FlushPending(context.Background())
				}
			}
		}()
	})
}

// FlushPending 将内存聚合的请求用量与单请求积分批量写入观测表（best-effort）。
func (s *WorkbuddyCreditAnalyticsService) FlushPending(ctx context.Context) {
	if s == nil || s.repo == nil {
		return
	}
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.pendingMu.Lock()
	if len(s.pendingBuckets) == 0 && len(s.pendingCredits) == 0 {
		s.pendingMu.Unlock()
		return
	}
	buckets := make([]WorkbuddyCreditUsageBucketRow, 0, len(s.pendingBuckets))
	for _, b := range s.pendingBuckets {
		buckets = append(buckets, *b)
	}
	credits := make([]WorkbuddyRequestCreditRow, 0, len(s.pendingCredits))
	for _, c := range s.pendingCredits {
		credits = append(credits, c)
	}
	s.pendingBuckets = make(map[workbuddyUsageBucketKey]*WorkbuddyCreditUsageBucketRow)
	s.pendingCredits = make(map[string]WorkbuddyRequestCreditRow)
	s.pendingMu.Unlock()

	if err := s.repo.UpsertUsageBatch(ctx, buckets, credits); err != nil {
		slog.Warn("workbuddy credit usage batch upsert failed", "buckets", len(buckets), "credits", len(credits), "error", err)
	}
}

// RecordBalanceObservation 记录一次真实余额观测（30 分钟节流写入水位表 + 变动留痕流水）。
// 基线读取、快照写入与流水写入在账号级事务锁内完成，多副本/并发下不会重复记账，
// 且先读基线再写快照，重启后首次观测不会把新写入值误当旧基线而吞掉变动。
func (s *WorkbuddyCreditAnalyticsService) RecordBalanceObservation(
	ctx context.Context,
	account *Account,
	snapshot *WorkbuddyQuotaSnapshot,
	source string,
	note string,
) {
	if s == nil || s.repo == nil || account == nil || snapshot == nil || account.Platform != PlatformWorkbuddy {
		return
	}
	// 企业不限量哨兵值不参与水位与流水统计，避免污染曲线和账本。
	if snapshot.Unlimited {
		return
	}
	if source == "" {
		source = "balance_sync"
	}
	now := s.now()
	realm := workbuddyAccountRealm(account)

	err := s.repo.WithAccountObservationLock(ctx, account.ID, func(ctx context.Context, repo WorkbuddyCreditRepository) error {
		// 1. 先读持久化基线：取最近一次快照与最近一条流水里时间更新的一方。
		latestSnap, serr := repo.LatestBalanceSnapshotByAccount(ctx, account.ID)
		if serr != nil {
			slog.Warn("workbuddy latest balance snapshot query failed", "account_id", account.ID, "error", serr)
			latestSnap = nil
		}
		latestLedger, lerr := repo.LatestCreditLedgerByAccount(ctx, account.ID)
		if lerr != nil {
			slog.Warn("workbuddy latest credit ledger query failed", "account_id", account.ID, "error", lerr)
			latestLedger = nil
		}

		var prevBal int64
		var hasBal bool
		var baselineTS time.Time
		if latestSnap != nil {
			prevBal = latestSnap.Remain
			baselineTS = latestSnap.SampledAt
			hasBal = true
		}
		if latestLedger != nil && (!hasBal || !latestLedger.CreatedAt.Before(baselineTS)) {
			prevBal = latestLedger.AfterCredits
			baselineTS = latestLedger.CreatedAt
			hasBal = true
		}

		// 2. 余额水位采样（按账号 30 分钟节流；节流依据持久化快照时间，多副本一致）。
		if latestSnap == nil || now.Sub(latestSnap.SampledAt) >= workbuddyBalanceSampleInterval {
			row := WorkbuddyBalanceSnapshotRow{
				AccountID:   account.ID,
				Realm:       realm,
				Remain:      snapshot.Remain,
				Total:       snapshot.Total,
				Expiring:    snapshot.Expiring,
				SampledAt:   now,
				Granularity: "raw",
			}
			if ierr := repo.InsertBalanceSnapshot(ctx, row); ierr != nil {
				slog.Warn("workbuddy balance snapshot insert failed", "account_id", account.ID, "error", ierr)
			}
		}

		// 3. 积分变动流水（与基线比对；首次观测仅建基线不记流水）。
		if !hasBal {
			return nil
		}
		delta := snapshot.Remain - prevBal
		if delta == 0 {
			return nil
		}
		if delta > workbuddyLedgerMaxDelta || delta < -workbuddyLedgerMaxDelta {
			slog.Warn("workbuddy credit ledger skipped abnormal delta", "account_id", account.ID, "before", prevBal, "after", snapshot.Remain)
			return nil
		}

		// 窗口内按请求上报的实测积分消耗，用于把净变动拆成「API 消耗」与「其它变动」。
		var measured float64
		if !baselineTS.IsZero() && now.After(baselineTS) {
			if v, qerr := repo.SumRequestCredits(ctx, account.ID, baselineTS, now); qerr != nil {
				slog.Warn("workbuddy measured request credits sum failed", "account_id", account.ID, "error", qerr)
			} else {
				measured = v
			}
		}

		entry := WorkbuddyCreditLedgerRow{
			AccountID:       account.ID,
			Realm:           realm,
			BeforeCredits:   prevBal,
			AfterCredits:    snapshot.Remain,
			Delta:           delta,
			Source:          source,
			Note:            note,
			MeasuredCredits: roundTo4(measured),
			CreatedAt:       now,
		}
		if ierr := repo.InsertCreditLedger(ctx, entry); ierr != nil {
			slog.Warn("workbuddy credit ledger insert failed", "account_id", account.ID, "error", ierr)
		}
		return nil
	})
	if err != nil {
		slog.Warn("workbuddy balance observation failed", "account_id", account.ID, "error", err)
	}
}

// TryBeginManualRefresh 尝试占用手动批量刷新名额（并发防重）。
func (s *WorkbuddyCreditAnalyticsService) TryBeginManualRefresh() bool {
	if s == nil {
		return false
	}
	return s.refreshBusy.CompareAndSwap(false, true)
}

// EndManualRefresh 释放手动批量刷新名额。
func (s *WorkbuddyCreditAnalyticsService) EndManualRefresh() {
	if s != nil {
		s.refreshBusy.Store(false)
	}
}

// RunRetention 执行观测表降采样与过期清理（由运营任务每日触发一次）。
func (s *WorkbuddyCreditAnalyticsService) RunRetention(ctx context.Context) (WorkbuddyCreditRetentionResult, error) {
	if s == nil || s.repo == nil {
		return WorkbuddyCreditRetentionResult{}, nil
	}
	tz := "UTC"
	if loc := timezone.Location(); loc != nil {
		if name := loc.String(); name != "" && name != "Local" {
			tz = name
		}
	}
	return s.repo.RunCreditRetention(
		ctx,
		s.now(),
		tz,
		workbuddyRetentionRawDays,
		workbuddyRetentionDailyDays,
		workbuddyRetentionHourlyDays,
		workbuddyRetentionRequestCreditDays,
	)
}

// GetRequestCreditsMap 批量查询 request_id -> credits，供使用记录表补充消耗积分列。
func (s *WorkbuddyCreditAnalyticsService) GetRequestCreditsMap(ctx context.Context, requestIDs []string) map[string]float64 {
	if s == nil || s.repo == nil || len(requestIDs) == 0 {
		return nil
	}
	m, err := s.repo.GetRequestCredits(ctx, requestIDs)
	if err != nil {
		slog.Warn("workbuddy request credits batch lookup failed", "error", err)
		return nil
	}
	return m
}

// GetOverview 聚合全部 WorkBuddy 账号的积分总览与到期提醒（零上游请求）。
func (s *WorkbuddyCreditAnalyticsService) GetOverview(ctx context.Context) (*WorkbuddyCreditOverviewResponse, error) {
	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformWorkbuddy)
	if err != nil {
		return nil, err
	}
	now := s.now().In(timezone.Location())
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, timezone.Location())

	realmMap := map[string]*WorkbuddyRealmSummary{
		"cn":     {Realm: "cn"},
		"global": {Realm: "global"},
	}
	dateAgg := map[string]*WorkbuddyExpiryDateTotal{}

	out := &WorkbuddyCreditOverviewResponse{
		ExpiryReminders: make([]WorkbuddyExpiryReminderItem, 0),
		ExpiryByDate:    make([]WorkbuddyExpiryDateTotal, 0),
		UpdatedAt:       now.Format(time.RFC3339),
	}

	for i := range accounts {
		acct := &accounts[i]
		out.TotalAccounts++
		statusClass := workbuddyAccountStatusClass(acct)
		switch statusClass {
		case "active":
			out.ActiveAccounts++
		case "paused":
			out.PausedAccounts++
		default:
			out.DisabledAccounts++
		}

		realm := workbuddyAccountRealm(acct)
		rs, ok := realmMap[realm]
		if !ok {
			rs = &WorkbuddyRealmSummary{Realm: realm}
			realmMap[realm] = rs
		}
		rs.AccountCount++
		if statusClass == "active" {
			rs.ActiveCount++
		}

		q := parseWorkbuddyQuotaExtra(acct)
		if q == nil || q.Unlimited {
			continue
		}

		// 禁用号不计入可用总池，但仍可在到期提醒末尾展示
		if statusClass != "disabled" {
			out.TotalRemain += q.Remain
			out.TotalCapacity += q.Total
			out.TotalExpiring += q.Expiring
			rs.Remain += q.Remain
			rs.Total += q.Total
			rs.Expiring += q.Expiring
		}

		if q.Expiring > 0 && q.ExpiringAt != "" {
			expTime, perr := time.Parse(time.RFC3339, q.ExpiringAt)
			if perr == nil {
				expLocal := expTime.In(timezone.Location())
				expDay := time.Date(expLocal.Year(), expLocal.Month(), expLocal.Day(), 0, 0, 0, 0, timezone.Location())
				daysLeft := int(expDay.Sub(todayStart).Hours() / 24)
				if daysLeft < 1 {
					daysLeft = 1
				}
				dateStr := expLocal.Format("2006-01-02")
				dailyBurn := math.Round((float64(q.Expiring)/float64(daysLeft))*10) / 10
				out.ExpiryReminders = append(out.ExpiryReminders, WorkbuddyExpiryReminderItem{
					AccountID:       acct.ID,
					AccountName:     acct.Name,
					Realm:           realm,
					Status:          statusClass,
					Schedulable:     acct.Schedulable,
					Remain:          q.Remain,
					Expiring:        q.Expiring,
					ExpiringAt:      q.ExpiringAt,
					ExpiryDate:      dateStr,
					DaysLeft:        daysLeft,
					DailyBurnNeeded: dailyBurn,
					UpdatedAt:       q.UpdatedAt,
				})
				if statusClass != "disabled" {
					agg, exists := dateAgg[dateStr]
					if !exists {
						agg = &WorkbuddyExpiryDateTotal{ExpiryDate: dateStr, DaysLeft: daysLeft}
						dateAgg[dateStr] = agg
					}
					agg.Expiring += q.Expiring
					agg.AccountCount++
				}
			}
		}
	}

	// 排序：active → paused → disabled，同组内按剩余天数升序、到期量降序
	statusOrder := map[string]int{"active": 0, "paused": 1, "disabled": 2}
	sort.SliceStable(out.ExpiryReminders, func(i, j int) bool {
		a, b := out.ExpiryReminders[i], out.ExpiryReminders[j]
		if statusOrder[a.Status] != statusOrder[b.Status] {
			return statusOrder[a.Status] < statusOrder[b.Status]
		}
		if a.DaysLeft != b.DaysLeft {
			return a.DaysLeft < b.DaysLeft
		}
		return a.Expiring > b.Expiring
	})

	for _, agg := range dateAgg {
		out.ExpiryByDate = append(out.ExpiryByDate, *agg)
	}
	sort.SliceStable(out.ExpiryByDate, func(i, j int) bool {
		return out.ExpiryByDate[i].ExpiryDate < out.ExpiryByDate[j].ExpiryDate
	})

	out.Realms = []WorkbuddyRealmSummary{*realmMap["cn"], *realmMap["global"]}
	return out, nil
}

// GetPackages 并发查询全部 WorkBuddy 账号的逐包积分构成，并按到期日聚合分布。
func (s *WorkbuddyCreditAnalyticsService) GetPackages(
	ctx context.Context,
	realmFilter string,
	accountID int64,
	forceRefresh bool,
) (*WorkbuddyCreditPackagesResponse, error) {
	realmFilter = normalizeRealmFilter(realmFilter)
	cacheKey := realmFilter + "|" + formatInt64Key(accountID)
	if !forceRefresh {
		s.pkgMu.Lock()
		if s.pkgCache != nil && s.pkgCacheKey == cacheKey && s.now().Sub(s.pkgCachedAt) < workbuddyPackagesCacheTTL {
			cached := s.pkgCache
			s.pkgMu.Unlock()
			return cached, nil
		}
		s.pkgMu.Unlock()
	}

	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformWorkbuddy)
	if err != nil {
		return nil, err
	}
	targets := make([]Account, 0, len(accounts))
	for _, a := range accounts {
		if accountID > 0 && a.ID != accountID {
			continue
		}
		if realmFilter != "" && workbuddyAccountRealm(&a) != realmFilter {
			continue
		}
		targets = append(targets, a)
	}

	rows := make([]WorkbuddyAccountPackagesRow, len(targets))
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for i, acct := range targets {
		wg.Add(1)
		go func(idx int, a Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			item := WorkbuddyAccountPackagesRow{
				AccountID:   a.ID,
				AccountName: a.Name,
				Realm:       workbuddyAccountRealm(&a),
				Status:      workbuddyAccountStatusClass(&a),
				Packages:    []workbuddy.CreditPackage{},
			}
			cred, cerr := parseWorkbuddyCredentials(&a)
			if cerr != nil {
				item.Error = cerr.Error()
				rows[idx] = item
				return
			}
			if cred.IsEnterprise() {
				item.Enterprise = true
				q := parseWorkbuddyQuotaExtra(&a)
				if q != nil {
					item.Remain = q.Remain
					item.Size = q.Total
					item.Unlimited = q.Unlimited
				}
				rows[idx] = item
				return
			}
			proxyURL, perr := s.oauthService.proxyURL(ctx, a.ProxyID)
			if perr != nil {
				item.Error = perr.Error()
				rows[idx] = item
				return
			}
			client := newWorkbuddyUpstreamClient(proxyURL, 30*time.Second)
			packs, remain, size, qerr := client.CreditPackages(ctx, cred)
			if qerr != nil {
				item.Error = qerr.Error()
				rows[idx] = item
				return
			}
			item.Packages = packs
			item.Remain = remain
			item.Size = size
			rows[idx] = item
		}(i, acct)
	}
	wg.Wait()

	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Remain > rows[j].Remain })

	// 按自然日聚合跨账号到期分布
	loc := timezone.Location()
	dayAccMap := map[string]map[int64]*WorkbuddyPackageExpirySlice{}
	for _, r := range rows {
		if r.Status == "disabled" || r.Unlimited {
			continue
		}
		for _, pk := range r.Packages {
			if pk.Remain <= 0 || pk.ExpiresAt <= 0 {
				continue
			}
			dateStr := time.UnixMilli(pk.ExpiresAt).In(loc).Format("2006-01-02")
			accMap, ok := dayAccMap[dateStr]
			if !ok {
				accMap = map[int64]*WorkbuddyPackageExpirySlice{}
				dayAccMap[dateStr] = accMap
			}
			sl, ok := accMap[r.AccountID]
			if !ok {
				sl = &WorkbuddyPackageExpirySlice{AccountID: r.AccountID, AccountName: r.AccountName}
				accMap[r.AccountID] = sl
			}
			sl.Remain += pk.Remain
		}
	}

	expiryDays := make([]WorkbuddyPackageExpiryDay, 0, len(dayAccMap))
	for dateStr, accMap := range dayAccMap {
		d := WorkbuddyPackageExpiryDay{Date: dateStr, Slices: make([]WorkbuddyPackageExpirySlice, 0, len(accMap))}
		for _, sl := range accMap {
			d.Total += sl.Remain
			d.Slices = append(d.Slices, *sl)
		}
		sort.SliceStable(d.Slices, func(i, j int) bool { return d.Slices[i].Remain > d.Slices[j].Remain })
		expiryDays = append(expiryDays, d)
	}
	sort.SliceStable(expiryDays, func(i, j int) bool { return expiryDays[i].Date < expiryDays[j].Date })

	resp := &WorkbuddyCreditPackagesResponse{
		Accounts:   rows,
		ExpiryDays: expiryDays,
		CachedAt:   s.now().Format(time.RFC3339),
	}
	s.pkgMu.Lock()
	s.pkgCache = resp
	s.pkgCachedAt = s.now()
	s.pkgCacheKey = cacheKey
	s.pkgMu.Unlock()
	return resp, nil
}

// GetBalanceHistory 查询余额水位时序、每日净变化及按账号统计汇总。
func (s *WorkbuddyCreditAnalyticsService) GetBalanceHistory(
	ctx context.Context,
	days int,
	realmFilter string,
	accountID int64,
) (*WorkbuddyBalanceHistoryResponse, error) {
	if days <= 0 {
		days = 30
	}
	if days > 30 {
		days = 30
	}
	realmFilter = normalizeRealmFilter(realmFilter)

	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformWorkbuddy)
	if err != nil {
		return nil, err
	}
	acctMap := make(map[int64]Account, len(accounts))
	realmCounts := map[string]int{"cn": 0, "global": 0}
	for _, a := range accounts {
		acctMap[a.ID] = a
		r := workbuddyAccountRealm(&a)
		realmCounts[r]++
	}

	now := s.now().In(timezone.Location())
	since := now.AddDate(0, 0, -days)
	snapshots, err := s.repo.ListBalanceSnapshots(ctx, since, realmFilter, accountID)
	if err != nil {
		return nil, err
	}

	// 按账号分组（仓库已按 sampled_at 升序返回）
	grouped := make(map[int64][]WorkbuddyBalanceSnapshotRow)
	for _, row := range snapshots {
		grouped[row.AccountID] = append(grouped[row.AccountID], row)
	}

	todayStr := now.Format("2006-01-02")
	yesterdayStr := now.AddDate(0, 0, -1).Format("2006-01-02")
	loc := timezone.Location()

	out := &WorkbuddyBalanceHistoryResponse{
		Days:        days,
		Realm:       realmFilter,
		RealmCounts: realmCounts,
		Series:      make([]WorkbuddyBalanceSeries, 0, len(grouped)),
		Daily:       make([]WorkbuddyBalanceDailyItem, 0),
		Summary:     make([]WorkbuddyBalanceAccountSummary, 0, len(grouped)),
		GeneratedAt: now.Format(time.RFC3339),
	}

	for acctID, pts := range grouped {
		if len(pts) == 0 {
			continue
		}
		acct, exists := acctMap[acctID]
		name := "Account"
		realm := pts[len(pts)-1].Realm
		status := "disabled"
		if exists {
			name = acct.Name
			realm = workbuddyAccountRealm(&acct)
			status = workbuddyAccountStatusClass(&acct)
		}

		ser := WorkbuddyBalanceSeries{
			AccountID:   acctID,
			AccountName: name,
			Realm:       realm,
			Status:      status,
			Points:      make([]WorkbuddyBalancePoint, 0, len(pts)),
		}

		minVal, maxVal := pts[0].Remain, pts[0].Remain
		var consumedEst, gainedEst int64

		// 按自然日聚合
		type dayBucket struct {
			first, last int64
			consumed    int64
			gained      int64
			samples     int
		}
		dayMap := make(map[string]*dayBucket)
		dayOrder := make([]string, 0)

		for idx, p := range pts {
			ser.Points = append(ser.Points, WorkbuddyBalancePoint{
				Timestamp: p.SampledAt.Unix(),
				Remain:    p.Remain,
			})
			if p.Remain < minVal {
				minVal = p.Remain
			}
			if p.Remain > maxVal {
				maxVal = p.Remain
			}
			dKey := p.SampledAt.In(loc).Format("2006-01-02")
			db, ok := dayMap[dKey]
			if !ok {
				db = &dayBucket{first: p.Remain, last: p.Remain}
				dayMap[dKey] = db
				dayOrder = append(dayOrder, dKey)
			}
			if idx > 0 {
				diff := p.Remain - pts[idx-1].Remain
				if diff < 0 {
					consumedEst += -diff
					db.consumed += -diff
				} else if diff > 0 {
					gainedEst += diff
					db.gained += diff
				}
			}
			db.last = p.Remain
			db.samples++
		}

		var todayNet, yesterdayNet int64
		for _, dKey := range dayOrder {
			db := dayMap[dKey]
			net := db.last - db.first
			if dKey == todayStr {
				todayNet = net
			} else if dKey == yesterdayStr {
				yesterdayNet = net
			}
			out.Daily = append(out.Daily, WorkbuddyBalanceDailyItem{
				Date:        dKey,
				AccountID:   acctID,
				AccountName: name,
				Realm:       realm,
				NetDelta:    net,
				ConsumedEst: db.consumed,
				GainedEst:   db.gained,
				Samples:     db.samples,
				Incomplete:  dKey != todayStr && db.samples < workbuddyExpectedSamplesPerDay,
			})
		}

		current := pts[len(pts)-1].Remain
		netChange := current - pts[0].Remain

		out.Series = append(out.Series, ser)
		out.Summary = append(out.Summary, WorkbuddyBalanceAccountSummary{
			AccountID:   acctID,
			AccountName: name,
			Realm:       realm,
			Status:      status,
			Current:     current,
			Min:         minVal,
			Max:         maxVal,
			NetChange:   netChange,
			TodayNet:    todayNet,
			Yesterday:   yesterdayNet,
			ConsumedEst: consumedEst,
			GainedEst:   gainedEst,
			Samples:     len(pts),
		})

		if status != "disabled" {
			out.TotalCurrent += current
			out.TotalNet += netChange
			out.TotalBurnEst += consumedEst
			out.TotalGainEst += gainedEst
		}
	}

	sort.SliceStable(out.Summary, func(i, j int) bool {
		if (out.Summary[i].Status == "disabled") != (out.Summary[j].Status == "disabled") {
			return out.Summary[i].Status != "disabled"
		}
		return out.Summary[i].Current > out.Summary[j].Current
	})
	sort.SliceStable(out.Series, func(i, j int) bool {
		return out.Series[i].AccountName < out.Series[j].AccountName
	})
	sort.SliceStable(out.Daily, func(i, j int) bool {
		if out.Daily[i].Date != out.Daily[j].Date {
			return out.Daily[i].Date < out.Daily[j].Date
		}
		return out.Daily[i].AccountName < out.Daily[j].AccountName
	})

	return out, nil
}

// GetConsumption 查询指定时间范围的积分消耗明细、按时段趋势与按账号/模型聚合。
func (s *WorkbuddyCreditAnalyticsService) GetConsumption(
	ctx context.Context,
	start, end time.Time,
	granularity string,
	realmFilter string,
	accountID int64,
	model string,
) (*WorkbuddyConsumptionResponse, error) {
	if granularity != "day" {
		granularity = "hour"
	}
	realmFilter = normalizeRealmFilter(realmFilter)

	rows, err := s.repo.ListHourlyUsage(ctx, start, end, realmFilter, accountID, strings.TrimSpace(model))
	if err != nil {
		return nil, err
	}

	accounts, _ := s.accountRepo.ListByPlatform(ctx, PlatformWorkbuddy)
	acctNames := make(map[int64]string, len(accounts))
	for _, a := range accounts {
		acctNames[a.ID] = a.Name
	}

	loc := timezone.Location()
	periodMap := map[string]*WorkbuddyConsumptionPeriodRow{}
	periodCreditTokens := map[string]int64{}

	acctMap := map[int64]*WorkbuddyConsumptionDimRow{}
	acctCreditTokens := map[int64]int64{}

	modelMap := map[string]*WorkbuddyConsumptionDimRow{}
	modelCreditTokens := map[string]int64{}

	var kpi WorkbuddyConsumptionKPI
	var kpiCreditTokens int64

	for _, r := range rows {
		kpi.TotalRequests += r.Requests
		kpi.PromptTokens += r.PromptTokens
		kpi.CompletionTokens += r.CompletionTokens
		kpi.CacheReadTokens += r.CacheReadTokens
		kpi.TotalTokens += r.TotalTokens
		kpi.TotalCredits += r.Credits
		kpi.CreditSamples += r.CreditSamples
		kpiCreditTokens += r.CreditTokens

		localT := r.BucketHour.In(loc)
		var pKey string
		if granularity == "day" {
			pKey = localT.Format("2006-01-02")
		} else {
			pKey = localT.Format("2006-01-02 15:00")
		}
		pr, ok := periodMap[pKey]
		if !ok {
			pr = &WorkbuddyConsumptionPeriodRow{Period: pKey}
			periodMap[pKey] = pr
		}
		pr.Requests += r.Requests
		pr.PromptTokens += r.PromptTokens
		pr.CompletionTokens += r.CompletionTokens
		pr.CacheReadTokens += r.CacheReadTokens
		pr.TotalTokens += r.TotalTokens
		pr.Credits += r.Credits
		pr.CreditSamples += r.CreditSamples
		periodCreditTokens[pKey] += r.CreditTokens

		ar, ok := acctMap[r.AccountID]
		if !ok {
			label := acctNames[r.AccountID]
			if label == "" {
				label = "Account #" + formatInt64Key(r.AccountID)
			}
			ar = &WorkbuddyConsumptionDimRow{
				Key:   formatInt64Key(r.AccountID),
				Label: label,
				Realm: r.Realm,
			}
			acctMap[r.AccountID] = ar
		}
		ar.Requests += r.Requests
		ar.PromptTokens += r.PromptTokens
		ar.CompletionTokens += r.CompletionTokens
		ar.CacheReadTokens += r.CacheReadTokens
		ar.TotalTokens += r.TotalTokens
		ar.Credits += r.Credits
		ar.CreditSamples += r.CreditSamples
		acctCreditTokens[r.AccountID] += r.CreditTokens

		mr, ok := modelMap[r.Model]
		if !ok {
			mr = &WorkbuddyConsumptionDimRow{Key: r.Model, Label: r.Model}
			modelMap[r.Model] = mr
		}
		mr.Requests += r.Requests
		mr.PromptTokens += r.PromptTokens
		mr.CompletionTokens += r.CompletionTokens
		mr.CacheReadTokens += r.CacheReadTokens
		mr.TotalTokens += r.TotalTokens
		mr.Credits += r.Credits
		mr.CreditSamples += r.CreditSamples
		modelCreditTokens[r.Model] += r.CreditTokens
	}

	kpi.CacheHitRate = calcCacheHitRate(kpi.PromptTokens, kpi.CacheReadTokens)
	if kpi.CreditSamples > 0 {
		kpi.AvgCreditsPerReq = roundTo4(kpi.TotalCredits / float64(kpi.CreditSamples))
	}
	if kpi.TotalCredits > 0 {
		kpi.TokensPerCredit = roundTo1(float64(kpiCreditTokens) / kpi.TotalCredits)
	}
	kpi.TotalCredits = roundTo4(kpi.TotalCredits)

	periods := make([]WorkbuddyConsumptionPeriodRow, 0, len(periodMap))
	for k, pr := range periodMap {
		pr.CacheHitRate = calcCacheHitRate(pr.PromptTokens, pr.CacheReadTokens)
		if pr.Credits > 0 {
			pr.TokensPerCredit = roundTo1(float64(periodCreditTokens[k]) / pr.Credits)
		}
		pr.Credits = roundTo4(pr.Credits)
		periods = append(periods, *pr)
	}
	sort.SliceStable(periods, func(i, j int) bool { return periods[i].Period < periods[j].Period })

	byAccount := make([]WorkbuddyConsumptionDimRow, 0, len(acctMap))
	for id, ar := range acctMap {
		ar.CacheHitRate = calcCacheHitRate(ar.PromptTokens, ar.CacheReadTokens)
		if ar.CreditSamples > 0 {
			ar.AvgCreditsPerReq = roundTo4(ar.Credits / float64(ar.CreditSamples))
		}
		if ar.Credits > 0 {
			ar.TokensPerCredit = roundTo1(float64(acctCreditTokens[id]) / ar.Credits)
		}
		ar.Credits = roundTo4(ar.Credits)
		byAccount = append(byAccount, *ar)
	}
	sort.SliceStable(byAccount, func(i, j int) bool { return byAccount[i].Credits > byAccount[j].Credits })

	byModel := make([]WorkbuddyConsumptionDimRow, 0, len(modelMap))
	for m, mr := range modelMap {
		mr.CacheHitRate = calcCacheHitRate(mr.PromptTokens, mr.CacheReadTokens)
		if mr.CreditSamples > 0 {
			mr.AvgCreditsPerReq = roundTo4(mr.Credits / float64(mr.CreditSamples))
		}
		if mr.Credits > 0 {
			mr.TokensPerCredit = roundTo1(float64(modelCreditTokens[m]) / mr.Credits)
		}
		mr.Credits = roundTo4(mr.Credits)
		byModel = append(byModel, *mr)
	}
	sort.SliceStable(byModel, func(i, j int) bool { return byModel[i].Credits > byModel[j].Credits })

	return &WorkbuddyConsumptionResponse{
		Granularity: granularity,
		KPI:         kpi,
		Periods:     periods,
		ByAccount:   byAccount,
		ByModel:     byModel,
	}, nil
}

// GetLedger 分页查询积分变动流水。
func (s *WorkbuddyCreditAnalyticsService) GetLedger(ctx context.Context, q WorkbuddyLedgerQuery) (*WorkbuddyLedgerResponse, error) {
	if q.Page <= 0 {
		q.Page = 1
	}
	if q.PageSize <= 0 || q.PageSize > 200 {
		q.PageSize = 50
	}
	q.Realm = normalizeRealmFilter(q.Realm)

	items, total, summary, err := s.repo.ListCreditLedger(ctx, q)
	if err != nil {
		return nil, err
	}
	return &WorkbuddyLedgerResponse{
		Items:    items,
		Total:    total,
		Page:     q.Page,
		PageSize: q.PageSize,
		Summary:  summary,
	}, nil
}

// ---------- 内部辅助函数 ----------

func workbuddyAccountRealm(acct *Account) string {
	if acct == nil {
		return "cn"
	}
	r := strings.ToLower(strings.TrimSpace(acct.GetCredential("realm")))
	if r == "global" || r == "intl" {
		return "global"
	}
	return "cn"
}

func workbuddyAccountStatusClass(acct *Account) string {
	if acct == nil {
		return "disabled"
	}
	if acct.Status != StatusActive {
		return "disabled"
	}
	if !acct.Schedulable {
		return "paused"
	}
	return "active"
}

func parseWorkbuddyQuotaExtra(acct *Account) *WorkbuddyQuotaSnapshot {
	if acct == nil || len(acct.Extra) == 0 {
		return nil
	}
	raw, ok := acct.Extra[workbuddyQuotaExtraKey]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var snap WorkbuddyQuotaSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return nil
	}
	return &snap
}

func normalizeRealmFilter(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "cn":
		return "cn"
	case "global", "intl":
		return "global"
	default:
		return ""
	}
}

func calcCacheHitRate(promptTokens, cacheReadTokens int64) float64 {
	denom := promptTokens + cacheReadTokens
	if denom <= 0 {
		return 0
	}
	return roundTo1(float64(cacheReadTokens) * 100 / float64(denom))
}

func roundTo1(v float64) float64 { return math.Round(v*10) / 10 }
func roundTo4(v float64) float64 { return math.Round(v*10000) / 10000 }

func formatInt64Key(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := v < 0
	u := uint64(v)
	if neg {
		u = uint64(-v)
	}
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
