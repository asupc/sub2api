package admin

// workbuddy_oauth_handler.go 二开新增：WorkBuddy 平台的管理端 OAuth 端点。
//
//	POST /admin/workbuddy/oauth/login-start        {realm, proxy_id?} → {url, state}
//	POST /admin/workbuddy/oauth/login-poll         {state} → {done, credentials?}
//	POST /admin/workbuddy/oauth/create-from-oauth  {state|credentials, name, ...} → 账号
//	POST /admin/workbuddy/accounts/:id/refresh     手动刷新 token
//	POST /admin/workbuddy/accounts/:id/reauthorize {state|credentials} → 原账号（凭据更新 + 清错误恢复调度）
//	GET  /admin/workbuddy/accounts/:id/quota       手动查积分余额 → extra["wb_quota"]

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// WorkbuddyOAuthHandler WorkBuddy 管理端 OAuth 处理器。
type WorkbuddyOAuthHandler struct {
	workbuddyOAuthService *service.WorkbuddyOAuthService
	adminService          service.AdminService
}

// NewWorkbuddyOAuthHandler 构造处理器。
func NewWorkbuddyOAuthHandler(workbuddyOAuthService *service.WorkbuddyOAuthService, adminService service.AdminService) *WorkbuddyOAuthHandler {
	return &WorkbuddyOAuthHandler{
		workbuddyOAuthService: workbuddyOAuthService,
		adminService:          adminService,
	}
}

// StartLogin 发起设备授权，返回授权 URL 与 state。
func (h *WorkbuddyOAuthHandler) StartLogin(c *gin.Context) {
	var req struct {
		Realm   string `json:"realm"`
		ProxyID *int64 `json:"proxy_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		req = struct {
			Realm   string `json:"realm"`
			ProxyID *int64 `json:"proxy_id"`
		}{}
	}
	authURL, state, err := h.workbuddyOAuthService.StartLogin(c.Request.Context(), req.Realm, req.ProxyID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"url": authURL, "state": state})
}

// PollLogin 轮询登录态：授权未完成返回 done=false；完成后返回完整凭证
// （前端拿 credentials 调 create-from-oauth 建号）。
func (h *WorkbuddyOAuthHandler) PollLogin(c *gin.Context) {
	var req struct {
		State string `json:"state" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	cred, err := h.workbuddyOAuthService.PollLogin(c.Request.Context(), req.State)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if cred == nil {
		response.Success(c, gin.H{"done": false})
		return
	}
	response.Success(c, gin.H{
		"done":        true,
		"credentials": h.workbuddyOAuthService.BuildAccountCredentials(cred),
		"nickname":    cred.Nickname,
		"realm":       cred.RealmNormalized(),
	})
}

// CreateAccountFromOAuth 用登录凭证（state 二次轮询或直接粘贴 credentials）建号。
func (h *WorkbuddyOAuthHandler) CreateAccountFromOAuth(c *gin.Context) {
	var req struct {
		State       string         `json:"state"`
		Credentials map[string]any `json:"credentials"`
		Name        string         `json:"name"`
		Notes       *string        `json:"notes"`
		ProxyID     *int64         `json:"proxy_id"`
		Concurrency int            `json:"concurrency"`
		Priority    int            `json:"priority"`
		GroupIDs    []int64        `json:"group_ids"`
		// ModelMapping 可选模型白名单（选中模型 {模型: 模型}），落 credentials。
		ModelMapping map[string]any `json:"model_mapping"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	credentials := req.Credentials
	if strings.TrimSpace(req.State) != "" {
		cred, err := h.workbuddyOAuthService.PollLogin(c.Request.Context(), req.State)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		if cred == nil {
			response.BadRequest(c, "WORKBUDDY_OAUTH_LOGIN_PENDING: 授权尚未完成，无法创建账号")
			return
		}
		credentials = h.workbuddyOAuthService.BuildAccountCredentials(cred)
	}
	if len(credentials) == 0 {
		response.BadRequest(c, "state or credentials is required")
		return
	}
	// 归一化：必填校验 + 强制 api_protocol=adaptive（与创建路径同规则）。
	credentials = service.MergeCredentials(credentials, map[string]any{"api_protocol": service.APIProtocolAdaptive})
	if len(req.ModelMapping) > 0 {
		credentials["model_mapping"] = req.ModelMapping
	}
	if err := service.ValidateWorkbuddyCredentials(credentials); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		if nickname, _ := credentials["nickname"].(string); strings.TrimSpace(nickname) != "" {
			name = strings.TrimSpace(nickname)
		}
	}
	if name == "" {
		name = "WorkBuddy OAuth Account"
	}
	account, err := h.adminService.CreateAccount(c.Request.Context(), &service.CreateAccountInput{
		Name:        name,
		Notes:       req.Notes,
		Platform:    service.PlatformWorkbuddy,
		Type:        service.AccountTypeOAuth,
		Credentials: credentials,
		ProxyID:     req.ProxyID,
		Concurrency: req.Concurrency,
		Priority:    req.Priority,
		GroupIDs:    req.GroupIDs,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, dto.AccountFromService(account))
}

// RefreshAccountToken 手动刷新账号 token（401/keepalive 兜底）。
func (h *WorkbuddyOAuthHandler) RefreshAccountToken(c *gin.Context) {
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	account, err := h.adminService.GetAccount(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if account.Platform != service.PlatformWorkbuddy {
		response.BadRequest(c, "Account platform does not match WorkBuddy OAuth endpoint")
		return
	}
	updated, err := h.workbuddyOAuthService.RefreshAccountToken(c.Request.Context(), account)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, dto.AccountFromService(updated))
}

// ReauthorizeAccount 用重新完成的设备授权（state 或直接 credentials）更新已有
// WorkBuddy OAuth 账号的凭据，保留模型映射、版本覆盖、header 覆写等运营字段；
// 账号处于错误态时清除错误并恢复调度（不处理人工禁用账号）。
// POST /admin/workbuddy/accounts/:id/reauthorize
func (h *WorkbuddyOAuthHandler) ReauthorizeAccount(c *gin.Context) {
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	var req struct {
		State       string         `json:"state"`
		Credentials map[string]any `json:"credentials"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	ctx := c.Request.Context()
	account, err := h.adminService.GetAccount(ctx, accountID)
	if err != nil {
		response.NotFound(c, "Account not found")
		return
	}
	if account.Platform != service.PlatformWorkbuddy || account.Type != service.AccountTypeOAuth {
		response.BadRequest(c, "Account is not a WorkBuddy OAuth account")
		return
	}
	if account.IsCredentialShadow() {
		response.BadRequest(c, "Cannot reauthorize a shadow account")
		return
	}

	var incoming map[string]any
	if strings.TrimSpace(req.State) != "" {
		cred, err := h.workbuddyOAuthService.PollLogin(ctx, req.State)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		if cred == nil {
			response.BadRequest(c, "WORKBUDDY_OAUTH_LOGIN_PENDING: 授权尚未完成，无法更新账号")
			return
		}
		incoming = h.workbuddyOAuthService.BuildAccountCredentials(cred)
	} else {
		if len(req.Credentials) == 0 {
			response.BadRequest(c, "state or credentials is required")
			return
		}
		incoming = req.Credentials
		if err := service.ValidateWorkbuddyCredentials(incoming); err != nil {
			response.ErrorFrom(c, err)
			return
		}
	}
	incoming = service.MergeCredentials(incoming, map[string]any{"api_protocol": service.APIProtocolAdaptive})
	if err := service.NormalizeWorkbuddyAccountCredentials(service.PlatformWorkbuddy, incoming); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	// 目标账号已有 uid 时，拒绝用另一个 WorkBuddy 账号的授权覆盖本账号：
	// 重新授权应针对同一账号，误登其他账号时给出明确报错而非静默换号。
	if existingUID := strings.TrimSpace(account.GetCredential("uid")); existingUID != "" {
		newUID, _ := incoming["uid"].(string)
		if strings.TrimSpace(newUID) != existingUID {
			response.ErrorFrom(c, infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_ACCOUNT_MISMATCH",
				"授权的 WorkBuddy 账号与当前账号不一致，请确认登录的是该账号后重试"))
			return
		}
	}
	// 新凭据覆盖认证字段（access_token / refresh_token / uid / realm 等），
	// 旧 credentials 中未被新凭据覆盖的键（model_mapping / 版本覆盖 /
	// header_overrides 等运营配置）原样保留。
	merged := service.MergeCredentials(account.Credentials, incoming)

	updated, err := h.adminService.UpdateAccount(ctx, accountID, &service.UpdateAccountInput{
		Type:        service.AccountTypeOAuth,
		Credentials: merged,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if err := h.adminService.UpdateAccountExtra(ctx, accountID, service.WorkbuddySessionStrikesResetExtra()); err != nil {
		slog.Warn("workbuddy_reauthorize.reset_strikes_failed", "account_id", accountID, "err", err)
	}

	// 仅对非人工禁用账号做错误态恢复：过期/凭据被拒的账号通常是 status=error
	// 且 schedulable=false，清除错误后需重新启用调度。
	if account.Status != service.StatusDisabled {
		if account.Status == service.StatusError || strings.TrimSpace(account.ErrorMessage) != "" {
			if cleared, clearErr := h.adminService.ClearAccountError(ctx, accountID); clearErr != nil {
				slog.Warn("workbuddy_reauthorize.clear_error_failed", "account_id", accountID, "err", clearErr)
			} else if cleared != nil {
				updated = cleared
			}
		}
		if account.Status == service.StatusError {
			if reEnabled, schedErr := h.adminService.SetAccountSchedulable(ctx, accountID, true); schedErr != nil {
				slog.Warn("workbuddy_reauthorize.reenable_failed", "account_id", accountID, "err", schedErr)
			} else if reEnabled != nil {
				updated = reEnabled
			}
		}
	}

	response.Success(c, dto.AccountFromService(updated))
}

// QueryQuota 手动查询积分余额（落 extra["wb_quota"] 后返回快照）。
func (h *WorkbuddyOAuthHandler) QueryQuota(c *gin.Context) {
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	snapshot, err := h.workbuddyOAuthService.QueryWorkbuddyQuota(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, snapshot)
}
