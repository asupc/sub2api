package admin

// workbuddy_credit_handler.go 二开新增：WorkBuddy 积分中心管理端 HTTP 处理器。
//
//	GET  /admin/credits/overview         积分总览 + 到期提醒（零上游请求）
//	GET  /admin/credits/packages         逐包积分构成对比 + 到期分布
//	GET  /admin/credits/balance-history  余额水位时序 + 每日净变化 + 账号统计
//	GET  /admin/credits/consumption      按小时/天积分与 Token 消耗及兑换率 + 按账号/模型聚合
//	GET  /admin/credits/ledger           积分变动审计流水（分页）
//	POST /admin/credits/refresh-all      手动触发全池 WorkBuddy 账号余额刷新

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// WorkbuddyCreditHandler WorkBuddy 积分中心处理器。
type WorkbuddyCreditHandler struct {
	analytics    *service.WorkbuddyCreditAnalyticsService
	oauthService *service.WorkbuddyOAuthService
	accountRepo  service.AccountRepository
	settings     *service.SettingService
}

// NewWorkbuddyCreditHandler 构造处理器。
func NewWorkbuddyCreditHandler(
	analytics *service.WorkbuddyCreditAnalyticsService,
	oauthService *service.WorkbuddyOAuthService,
	accountRepo service.AccountRepository,
	settings *service.SettingService,
) *WorkbuddyCreditHandler {
	return &WorkbuddyCreditHandler{
		analytics:    analytics,
		oauthService: oauthService,
		accountRepo:  accountRepo,
		settings:     settings,
	}
}

// Overview GET /api/v1/admin/credits/overview
func (h *WorkbuddyCreditHandler) Overview(c *gin.Context) {
	res, err := h.analytics.GetOverview(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// Packages GET /api/v1/admin/credits/packages
func (h *WorkbuddyCreditHandler) Packages(c *gin.Context) {
	realm := strings.TrimSpace(c.Query("realm"))
	var accountID int64
	if raw := strings.TrimSpace(c.Query("account_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			accountID = id
		}
	}
	forceRefresh := strings.EqualFold(strings.TrimSpace(c.Query("refresh")), "true") || c.Query("refresh") == "1"

	res, err := h.analytics.GetPackages(c.Request.Context(), realm, accountID, forceRefresh)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// BalanceHistory GET /api/v1/admin/credits/balance-history
func (h *WorkbuddyCreditHandler) BalanceHistory(c *gin.Context) {
	days := 30
	if raw := strings.TrimSpace(c.Query("days")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			days = n
		}
	}
	realm := strings.TrimSpace(c.Query("realm"))
	var accountID int64
	if raw := strings.TrimSpace(c.Query("account_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			accountID = id
		}
	}
	res, err := h.analytics.GetBalanceHistory(c.Request.Context(), days, realm, accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// Consumption GET /api/v1/admin/credits/consumption
func (h *WorkbuddyCreditHandler) Consumption(c *gin.Context) {
	userTZ := c.Query("timezone")
	now := timezone.NowInUserLocation(userTZ)
	defaultStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -6)
	defaultEnd := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1)

	startTime := defaultStart
	endTime := defaultEnd

	if s := strings.TrimSpace(c.Query("start_date")); s != "" {
		t, err := timezone.ParseInUserLocation("2006-01-02", s, userTZ)
		if err != nil {
			response.BadRequest(c, "Invalid start_date format, use YYYY-MM-DD")
			return
		}
		startTime = t
	}
	if e := strings.TrimSpace(c.Query("end_date")); e != "" {
		t, err := timezone.ParseInUserLocation("2006-01-02", e, userTZ)
		if err != nil {
			response.BadRequest(c, "Invalid end_date format, use YYYY-MM-DD")
			return
		}
		endTime = t.AddDate(0, 0, 1)
	}

	granularity := strings.TrimSpace(c.DefaultQuery("granularity", "hour"))
	realm := strings.TrimSpace(c.Query("realm"))
	model := strings.TrimSpace(c.Query("model"))
	var accountID int64
	if raw := strings.TrimSpace(c.Query("account_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			accountID = id
		}
	}

	res, err := h.analytics.GetConsumption(c.Request.Context(), startTime.UTC(), endTime.UTC(), granularity, realm, accountID, model)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// Ledger GET /api/v1/admin/credits/ledger
func (h *WorkbuddyCreditHandler) Ledger(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	userTZ := c.Query("timezone")

	q := service.WorkbuddyLedgerQuery{
		Page:      page,
		PageSize:  pageSize,
		Realm:     strings.TrimSpace(c.Query("realm")),
		Direction: strings.TrimSpace(c.Query("direction")),
		Source:    strings.TrimSpace(c.Query("source")),
	}
	if raw := strings.TrimSpace(c.Query("account_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			q.AccountID = id
		}
	}
	if s := strings.TrimSpace(c.Query("start_date")); s != "" {
		t, err := timezone.ParseInUserLocation("2006-01-02", s, userTZ)
		if err != nil {
			response.BadRequest(c, "Invalid start_date format, use YYYY-MM-DD")
			return
		}
		u := t.UTC()
		q.StartTime = &u
	}
	if e := strings.TrimSpace(c.Query("end_date")); e != "" {
		t, err := timezone.ParseInUserLocation("2006-01-02", e, userTZ)
		if err != nil {
			response.BadRequest(c, "Invalid end_date format, use YYYY-MM-DD")
			return
		}
		u := t.AddDate(0, 0, 1).UTC()
		q.EndTime = &u
	}

	res, err := h.analytics.GetLedger(c.Request.Context(), q)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

type workbuddyRefreshItem struct {
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Success     bool   `json:"success"`
	Error       string `json:"error,omitempty"`
}

// RefreshAllBalances POST /api/v1/admin/credits/refresh-all
func (h *WorkbuddyCreditHandler) RefreshAllBalances(c *gin.Context) {
	if h.analytics != nil && !h.analytics.TryBeginManualRefresh() {
		response.ErrorFrom(c, infraerrors.Conflict("WORKBUDDY_REFRESH_IN_PROGRESS", "余额刷新正在进行中，请稍后再试"))
		return
	}
	if h.analytics != nil {
		defer h.analytics.EndManualRefresh()
	}

	accounts, err := h.accountRepo.ListByPlatform(c.Request.Context(), service.PlatformWorkbuddy)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	// 与请求生命周期解耦：前端关闭/超时不应中断已开始的批量刷新。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 3*time.Minute)
	defer cancel()

	targets := make([]service.Account, 0, len(accounts))
	for i := range accounts {
		if accounts[i].Status == service.StatusDisabled {
			continue
		}
		targets = append(targets, accounts[i])
	}
	items := make([]workbuddyRefreshItem, len(targets))
	for i := range targets {
		items[i] = workbuddyRefreshItem{AccountID: targets[i].ID, AccountName: targets[i].Name}
	}

	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var succeeded, failed int

	for i := range targets {
		wg.Add(1)
		go func(idx int, id int64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			perCtx, perCancel := context.WithTimeout(ctx, time.Minute)
			defer perCancel()
			_, qerr := h.oauthService.QueryWorkbuddyQuotaWithSource(perCtx, id, "manual_query", "手动批量刷新")
			mu.Lock()
			if qerr != nil {
				failed++
				items[idx].Success = false
				items[idx].Error = qerr.Error()
			} else {
				succeeded++
				items[idx].Success = true
			}
			mu.Unlock()
		}(i, targets[i].ID)
	}
	wg.Wait()

	response.Success(c, gin.H{
		"total":     succeeded + failed,
		"succeeded": succeeded,
		"failed":    failed,
		"items":     items,
	})
}

func (h *WorkbuddyCreditHandler) Models(c *gin.Context) {
	models, err := h.oauthService.GetModelCatalog(c.Request.Context(), c.Query("refresh") == "1")
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, models)
}

func (h *WorkbuddyCreditHandler) ThinkingPolicy(c *gin.Context) {
	policy, err := h.settings.GetWorkbuddyThinkingPolicy(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, policy)
}

func (h *WorkbuddyCreditHandler) UpdateThinkingPolicy(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	var policy service.WorkbuddyThinkingPolicy
	if err := c.ShouldBindJSON(&policy); err != nil {
		response.BadRequest(c, "Invalid WorkBuddy thinking policy")
		return
	}
	ctx := c.Request.Context()
	previous, err := h.settings.GetWorkbuddyThinkingPolicy(ctx)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	var catalogs []service.WorkbuddyModelCatalog
	for key, effort := range policy.ModelDefaults {
		if effort != previous.ModelDefaults[key] || effort == "" {
			catalogs, err = h.oauthService.GetModelCatalog(ctx, false)
			if err != nil {
				response.ErrorFrom(c, err)
				return
			}
			break
		}
	}
	if err := h.settings.SaveWorkbuddyThinkingPolicy(ctx, policy, previous, catalogs); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, nil)
}
