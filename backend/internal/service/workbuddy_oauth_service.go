package service

// workbuddy_oauth_service.go 二开新增：WorkBuddy 平台的登录会话管理与账号 token 刷新。
//
// 上游协议实现见 internal/pkg/workbuddy（设备授权流 / token 刷新 / billing / growth），
// 本文件只做 sub2api 侧的会话编排与凭据持久化：
//   - StartLogin/PollLogin 包装 pkg 的 DeviceLogin（state 会话进程内、TTL 15min）；
//   - RefreshAccountToken 刷新并把新凭据写回账号（保留 api_protocol / model_mapping
//     等运营字段，只覆盖 token 相关键）；
//   - WorkbuddyTokenRefresher 实现 TokenRefresher/OAuthRefreshExecutor，供
//     TokenRefreshService 后台保活（NeedsRefresh = expires_at 近 30min）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
)

// workbuddyRefreshEarlyWindow access token 到期前的提前刷新窗口（30min）。
// 上游实测 token 有效期 60d，提前刷新只为兜底，不是热路径。
const workbuddyRefreshEarlyWindow = 30 * time.Minute

// workbuddyLoginSessionTTL 登录 state 会话的保留时长（与 pkg loginTTL 对齐 15min）。
const workbuddyLoginSessionTTL = 15 * time.Minute

// WorkbuddyOAuthService WorkBuddy 设备流登录与账号 token 刷新。
type WorkbuddyOAuthService struct {
	accountRepo     AccountRepository
	proxyRepo       ProxyRepository
	refreshAPI      *OAuthRefreshAPI
	refresher       *WorkbuddyTokenRefresher
	creditAnalytics *WorkbuddyCreditAnalyticsService
	modelCatalog    workbuddyModelCatalogCache

	mu       sync.Mutex
	sessions map[string]*workbuddyLoginSession // state → 会话
}

// SetCreditAnalyticsService 注入 WorkBuddy 积分中心观测服务（用于余额刷新写入水位与流水）。
func (s *WorkbuddyOAuthService) SetCreditAnalyticsService(svc *WorkbuddyCreditAnalyticsService) {
	if s != nil {
		s.creditAnalytics = svc
	}
}

// workbuddyLoginSession 一次设备授权的进程内会话（持有各自代理的 DeviceLogin）。
type workbuddyLoginSession struct {
	device  *workbuddy.DeviceLogin
	realm   string
	created time.Time
	done    *workbuddy.Credentials // 授权完成后缓存凭证：state 建号路径幂等取回，TTL 内有效
}

// NewWorkbuddyOAuthService 构造服务。proxyRepo 为 nil 时登录/刷新均不走代理。
func NewWorkbuddyOAuthService(accountRepo AccountRepository, proxyRepo ProxyRepository) *WorkbuddyOAuthService {
	svc := &WorkbuddyOAuthService{
		accountRepo: accountRepo,
		proxyRepo:   proxyRepo,
		sessions:    map[string]*workbuddyLoginSession{},
	}
	svc.refresher = NewWorkbuddyTokenRefresher(svc)
	return svc
}

// StartLogin 发起设备授权：返回用户浏览器打开的授权 URL 与 state。
// realm ∈ {cn, global}（空按 cn）；proxyID 可选（登录走代理）。
func (s *WorkbuddyOAuthService) StartLogin(ctx context.Context, realm string, proxyID *int64) (authURL string, state string, err error) {
	realm = workbuddy.ResolveRealm(realm, "")
	proxyURL, err := s.proxyURL(ctx, proxyID)
	if err != nil {
		return "", "", err
	}
	device := newWorkbuddyDeviceLogin(proxyURL)
	authURL, state, err = device.Start(ctx, realm)
	if err != nil {
		return "", "", infraerrors.Newf(http.StatusBadGateway, "WORKBUDDY_OAUTH_LOGIN_START_FAILED", "发起 WorkBuddy 设备授权失败: %v", err)
	}
	s.mu.Lock()
	s.sweepLoginSessionsLocked(time.Now())
	s.sessions[state] = &workbuddyLoginSession{device: device, realm: realm, created: time.Now()}
	s.mu.Unlock()
	return authURL, state, nil
}

// PollLogin 轮询登录态：(nil, nil) 表示仍在等待授权（done=false）；
// 完成后返回完整凭证并缓存在会话中——create-from-oauth 以 state 二次调用时
// 幂等取回同一凭证（与 trae CompleteLogin 同语义），会话由 TTL/sweep 回收。
func (s *WorkbuddyOAuthService) PollLogin(ctx context.Context, state string) (*workbuddy.Credentials, error) {
	if strings.TrimSpace(state) == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_STATE_REQUIRED", "state is required")
	}
	s.mu.Lock()
	sess, ok := s.sessions[state]
	if ok && time.Since(sess.created) > workbuddyLoginSessionTTL {
		delete(s.sessions, state)
		ok = false
	}
	// 已完成的授权直接取缓存，不重复触网（state 建号路径）。
	if ok && sess.done != nil {
		cached := sess.done
		s.mu.Unlock()
		return cached, nil
	}
	s.mu.Unlock()
	if !ok {
		return nil, infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_SESSION_NOT_FOUND", "登录会话不存在或已过期，请重新发起添加账号")
	}
	cred, err := sess.device.Poll(ctx, state)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "WORKBUDDY_OAUTH_POLL_FAILED", "%v", err)
	}
	if cred == nil {
		return nil, nil // 授权尚未完成，前端继续轮询
	}
	s.mu.Lock()
	sess.done = cred
	s.mu.Unlock()
	return cred, nil
}

// sweepLoginSessionsLocked 回收过期登录会话（调用方持锁）。
func (s *WorkbuddyOAuthService) sweepLoginSessionsLocked(now time.Time) {
	for state, sess := range s.sessions {
		if now.Sub(sess.created) > workbuddyLoginSessionTTL {
			delete(s.sessions, state)
		}
	}
}

// WorkbuddySessionStrikesResetExtra 重新授权成功后清零 session dead 容忍计数。
// 调用方把返回值交给 UpdateAccountExtra（key 级合并，不影响其它运营字段）。
func WorkbuddySessionStrikesResetExtra() map[string]any {
	return map[string]any{workbuddySessionStrikesExtraKey: 0, workbuddySessionExtraKey: nil}
}

// ---------------------------------------------------------------------------
// O2：作废 refresh_token 退避台账（存 account.Extra["wb_rt_reject_backoff"]）。
// 思想来源 trae 606e440f：业务拒绝（12153 / 401 / 403）后对同一枚 rt 指纹记 6 小时
// 退避；自动后台刷新在拿到锁后、发上游请求前检查并跳过；换 rt 或到期自动放行；
// 刷新成功或手动刷新/重授权后清除。
// ---------------------------------------------------------------------------

const (
	workbuddyRTRejectBackoffExtraKey = "wb_rt_reject_backoff"
	workbuddyRTRejectBackoffDuration = 6 * time.Hour
	workbuddyRTBackoffPersistTimeout = 5 * time.Second
)

// ErrWorkbuddyRTBackoffActive 自动后台刷新命中作废 rt 退避窗口而跳过的标识错误
// （与 errRefreshSkipped 一起包装返回，不计入刷新失败或 provider 熔断连败）。
var ErrWorkbuddyRTBackoffActive = errors.New("workbuddy refresh token in revocation backoff")

// workbuddyRTFingerprint 取 refresh_token 的 sha256 hex 指纹（不存令牌原文）。
func workbuddyRTFingerprint(rt string) string {
	rt = strings.TrimSpace(rt)
	if rt == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rt))
	return hex.EncodeToString(sum[:])
}

func workbuddyBackoffUntilValue(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	case string:
		i, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return i
	default:
		return 0
	}
}

// workbuddyRTBackoffActive 报告当前 rt 是否命中同一指纹且未到期的退避记录。
func workbuddyRTBackoffActive(account *Account, currentRT string, now time.Time) bool {
	if account == nil || len(account.Extra) == 0 {
		return false
	}
	raw, ok := account.Extra[workbuddyRTRejectBackoffExtraKey]
	if !ok || raw == nil {
		return false
	}
	entry, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	fp, _ := entry["fp"].(string)
	until := workbuddyBackoffUntilValue(entry["until"])
	if fp == "" || until <= 0 || now.Unix() >= until {
		return false
	}
	curFP := workbuddyRTFingerprint(currentRT)
	return curFP != "" && curFP == fp
}

// setWorkbuddyRTBackoff 记录被拒 rt 的 6 小时退避（Extra 原子 key 合并写回 + 内存副本更新）。
func (s *WorkbuddyOAuthService) setWorkbuddyRTBackoff(ctx context.Context, account *Account, rt string) {
	if s == nil || account == nil {
		return
	}
	fp := workbuddyRTFingerprint(rt)
	if fp == "" {
		return
	}
	entry := map[string]any{
		"fp":    fp,
		"until": time.Now().Add(workbuddyRTRejectBackoffDuration).Unix(),
	}
	if s.accountRepo != nil {
		pCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workbuddyRTBackoffPersistTimeout)
		defer cancel()
		if err := s.accountRepo.UpdateExtra(pCtx, account.ID, map[string]any{workbuddyRTRejectBackoffExtraKey: entry}); err != nil {
			slog.Warn("workbuddy_rt_backoff_persist_failed", "account_id", account.ID, "error", err)
		}
	}
	next := make(map[string]any, len(account.Extra)+1)
	for k, v := range account.Extra {
		next[k] = v
	}
	next[workbuddyRTRejectBackoffExtraKey] = entry
	account.Extra = next
}

// clearWorkbuddyRTBackoff 清除退避记录（Extra 中写 null 由 Postgres jsonb || 语义删键，并删内存键）。
func (s *WorkbuddyOAuthService) clearWorkbuddyRTBackoff(ctx context.Context, account *Account) {
	if s == nil || account == nil || len(account.Extra) == 0 {
		return
	}
	if _, exists := account.Extra[workbuddyRTRejectBackoffExtraKey]; !exists {
		return
	}
	if s.accountRepo != nil {
		pCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workbuddyRTBackoffPersistTimeout)
		defer cancel()
		if err := s.accountRepo.UpdateExtra(pCtx, account.ID, map[string]any{workbuddyRTRejectBackoffExtraKey: nil}); err != nil {
			slog.Warn("workbuddy_rt_backoff_clear_failed", "account_id", account.ID, "error", err)
		}
	}
	next := make(map[string]any, len(account.Extra))
	for k, v := range account.Extra {
		if k != workbuddyRTRejectBackoffExtraKey {
			next[k] = v
		}
	}
	account.Extra = next
}

// BuildAccountCredentials 由登录凭证构造账号 credentials（强制 api_protocol=adaptive，
// 使任意入站协议收敛到 raw Chat Completions 漏斗的 workbuddy 分叉）。
func (s *WorkbuddyOAuthService) BuildAccountCredentials(cred *workbuddy.Credentials) map[string]any {
	if cred == nil {
		return nil
	}
	out := map[string]any{}
	for k, v := range cred.ToMap() {
		out[k] = v
	}
	out["api_protocol"] = APIProtocolAdaptive
	return out
}

// RefreshAccountToken 刷新账号 access token 并写回 credentials（合并保留运营字段）。
// 返回刷新后的账号（含新凭据）。
func (s *WorkbuddyOAuthService) RefreshAccountToken(ctx context.Context, account *Account) (*Account, error) {
	if account == nil || account.Platform != PlatformWorkbuddy || account.Type != AccountTypeOAuth {
		return nil, infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_INVALID_ACCOUNT", "account is not a WorkBuddy OAuth account")
	}
	if s == nil || s.refreshAPI == nil {
		return nil, infraerrors.New(http.StatusServiceUnavailable, "WORKBUDDY_OAUTH_REFRESH_UNAVAILABLE", "WorkBuddy refresh coordinator is unavailable")
	}
	// 手动刷新入口（管理员点击刷新 / 请求路径 401 强刷）：
	// 清除旧退避后正常尝试（Refresh 内按 force 标记同样跳过退避拦截），成功则不再写入退避。
	s.clearWorkbuddyRTBackoff(ctx, account)
	result, err := s.refreshAPI.RefreshIfNeeded(withWorkbuddyForcedRefresh(ctx), account, s.refresher, 0)
	if err != nil {
		var appErr *infraerrors.ApplicationError
		if errors.As(err, &appErr) {
			return nil, appErr
		}
		if errors.Is(err, errOAuthRefreshCredentialPersist) {
			return nil, infraerrors.New(http.StatusInternalServerError, "WORKBUDDY_OAUTH_PERSIST_FAILED", "WorkBuddy credentials could not be saved").WithCause(err)
		}
		return nil, infraerrors.New(http.StatusServiceUnavailable, "WORKBUDDY_OAUTH_REFRESH_UNAVAILABLE", "WorkBuddy refresh could not be completed").WithCause(err)
	}
	if result.LockHeld {
		return nil, infraerrors.New(http.StatusConflict, "WORKBUDDY_OAUTH_REFRESH_IN_PROGRESS", "WorkBuddy refresh is already in progress")
	}
	return result.Account, nil
}

// proxyURL 解析代理 ID → URL（nil ID / nil repo 返回空串即直连）。
func (s *WorkbuddyOAuthService) proxyURL(ctx context.Context, proxyID *int64) (string, error) {
	if proxyID == nil {
		return "", nil
	}
	if s.proxyRepo == nil {
		return "", infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_PROXY_NOT_AVAILABLE", "proxy repository is not available")
	}
	proxy, err := s.proxyRepo.GetByID(ctx, *proxyID)
	if err != nil {
		if errors.Is(err, ErrProxyNotFound) {
			return "", infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_PROXY_NOT_FOUND", "configured proxy was not found")
		}
		return "", infraerrors.New(http.StatusServiceUnavailable, "WORKBUDDY_OAUTH_PROXY_LOOKUP_FAILED", "proxy lookup is temporarily unavailable")
	}
	if proxy == nil {
		return "", infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_PROXY_NOT_FOUND", "configured proxy was not found")
	}
	return proxy.URL(), nil
}

// ---------------------------------------------------------------------------
// TokenRefresher 实现（TokenRefreshService 后台保活）。
// ---------------------------------------------------------------------------

// WorkbuddyTokenRefresher WorkBuddy 平台的 token 刷新器（CanRefresh=有 refresh_token；
// NeedsRefresh=expires_at 近窗口或已过期/缺失；Refresh=刷新并合并写回）。
type WorkbuddyTokenRefresher struct {
	oauthService *WorkbuddyOAuthService
}

// NewWorkbuddyTokenRefresher 构造刷新器。
func NewWorkbuddyTokenRefresher(oauthService *WorkbuddyOAuthService) *WorkbuddyTokenRefresher {
	return &WorkbuddyTokenRefresher{oauthService: oauthService}
}

// CacheKey 返回分布式刷新锁的缓存键。
func (r *WorkbuddyTokenRefresher) CacheKey(account *Account) string {
	return "workbuddy:account:" + strconv.FormatInt(account.ID, 10)
}

// CanRefresh 处理 workbuddy 平台的 OAuth 账号（须有 refresh_token）。
func (r *WorkbuddyTokenRefresher) CanRefresh(account *Account) bool {
	return account != nil && account.Platform == PlatformWorkbuddy && account.Type == AccountTypeOAuth &&
		strings.TrimSpace(account.GetCredential("refresh_token")) != ""
}

// NeedsRefresh expires_at 近 refreshWindow（下限 30min）内、已过期或缺失时为真。
func (r *WorkbuddyTokenRefresher) NeedsRefresh(account *Account, refreshWindow time.Duration) bool {
	if account == nil || !r.CanRefresh(account) {
		return false
	}
	if refreshWindow < workbuddyRefreshEarlyWindow {
		refreshWindow = workbuddyRefreshEarlyWindow
	}
	cred, err := parseWorkbuddyCredentials(account)
	if err != nil {
		return false
	}
	return cred.NeedsRefresh(refreshWindow, time.Now())
}

// Refresh 刷新 token 并返回合并后的完整 credentials（保留运营字段）。
func (r *WorkbuddyTokenRefresher) Refresh(ctx context.Context, account *Account) (map[string]any, error) {
	if r == nil || r.oauthService == nil {
		return nil, errors.New("workbuddy oauth service is not configured")
	}
	cred, err := parseWorkbuddyCredentials(account)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_INVALID_CREDENTIALS", "WorkBuddy account credentials are incomplete")
	}
	// O2 自动后台刷新退避检查：本方法由 OAuthRefreshAPI.refreshWorkbuddy 在持有分布式
	// 刷新锁并重读 fresh 凭据后调用（即「拿到锁后、发上游请求前」）。ctx 带 force 标记的
	// 为 RefreshAccountToken 手动链路（已先行清除退避），不拦截。
	force, _ := ctx.Value(workbuddyForcedRefreshKey{}).(bool)
	if !force && workbuddyRTBackoffActive(account, cred.RefreshToken, time.Now()) {
		return nil, fmt.Errorf("%w: %w", errRefreshSkipped, ErrWorkbuddyRTBackoffActive)
	}
	proxyURL, err := r.oauthService.proxyURL(ctx, account.ProxyID)
	if err != nil {
		return nil, err
	}
	if account.ProxyID != nil {
		parsed, parseErr := url.Parse(proxyURL)
		if parseErr != nil || parsed.Scheme == "" || parsed.Hostname() == "" {
			return nil, infraerrors.New(http.StatusBadRequest, "WORKBUDDY_OAUTH_PROXY_INVALID", "configured WorkBuddy proxy URL is invalid")
		}
	}
	client := newWorkbuddyUpstreamClient(proxyURL, 30*time.Second)
	newCred, err := client.RefreshToken(ctx, cred)
	if err != nil {
		var rejected *workbuddy.RefreshTokenRejectedError
		if errors.As(err, &rejected) {
			r.oauthService.setWorkbuddyRTBackoff(ctx, account, cred.RefreshToken)
			return nil, workbuddyRefreshRejected(err)
		}
		var ue *workbuddy.Error
		if errors.As(err, &ue) && ue.WWWAuthenticate != "" {
			return nil, infraerrors.Newf(http.StatusBadGateway, "WORKBUDDY_OAUTH_REFRESH_FAILED", "WorkBuddy token refresh failed (WWW-Authenticate: %s)", ue.WWWAuthenticate).WithCause(err)
		}
		return nil, infraerrors.New(http.StatusBadGateway, "WORKBUDDY_OAUTH_REFRESH_FAILED", "WorkBuddy token refresh failed").WithCause(err)
	}
	r.oauthService.clearWorkbuddyRTBackoff(ctx, account)
	merged := MergeCredentials(account.Credentials, workbuddyCredentialsAnyMap(newCred))
	// 归一化强制 adaptive，防止历史数据缺该键后回落非 CC 路径。
	merged["api_protocol"] = APIProtocolAdaptive
	return merged, nil
}

// ---------------------------------------------------------------------------
// 共享小工具（oauth / usage / ops / 网关分叉共用）。
// ---------------------------------------------------------------------------

// ValidateWorkbuddyCredentials 校验 workbuddy 凭证必填项：access_token /
// refresh_token / uid 非空，realm ∈ {cn, global}（空按 domain 推断，仍空补 cn）。
// 可选字段（nickname / enterprise_id / domain / device_token / 版本段 / user_agent）
// 原样透传，不在此枚举。
func ValidateWorkbuddyCredentials(credentials map[string]any) error {
	if len(credentials) == 0 {
		return infraerrors.New(http.StatusBadRequest, "WORKBUDDY_CREDENTIALS_REQUIRED", "workbuddy credentials are required")
	}
	get := func(key string) string {
		if v, ok := credentials[key]; ok && v != nil {
			if s, ok := v.(string); ok {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	if get("access_token") == "" {
		return infraerrors.New(http.StatusBadRequest, "WORKBUDDY_CREDENTIALS_MISSING_ACCESS_TOKEN", "access_token is required")
	}
	if get("refresh_token") == "" {
		return infraerrors.New(http.StatusBadRequest, "WORKBUDDY_CREDENTIALS_MISSING_REFRESH_TOKEN", "refresh_token is required")
	}
	if get("uid") == "" {
		return infraerrors.New(http.StatusBadRequest, "WORKBUDDY_CREDENTIALS_MISSING_UID", "uid is required")
	}
	realm := get("realm")
	if realm == "" {
		realm = workbuddy.ResolveRealm("", get("domain"))
	}
	if realm != workbuddy.RealmCN && realm != workbuddy.RealmGlobal {
		return infraerrors.Newf(http.StatusBadRequest, "WORKBUDDY_CREDENTIALS_INVALID_REALM", "realm must be cn or global, got %q", realm)
	}
	return nil
}

// NormalizeWorkbuddyAccountCredentials 创建/更新路径的凭据归一化：非 workbuddy
// 平台 no-op；workbuddy 校验必填项并强制 api_protocol=adaptive（协议收敛架构：
// 任意入站协议 → raw Chat Completions 漏斗的 workbuddy 分叉）、补齐 realm。
func NormalizeWorkbuddyAccountCredentials(platform string, credentials map[string]any) error {
	if platform != PlatformWorkbuddy || credentials == nil {
		return nil
	}
	if err := ValidateWorkbuddyCredentials(credentials); err != nil {
		return err
	}
	credentials["api_protocol"] = APIProtocolAdaptive
	if strings.TrimSpace(stringValue(credentials["realm"])) == "" {
		credentials["realm"] = workbuddy.ResolveRealm("", strings.TrimSpace(stringValue(credentials["domain"])))
	}
	return nil
}

// parseWorkbuddyCredentials 从账号 credentials 解析 pkg 侧凭证（缺 access_token 报错）。
func parseWorkbuddyCredentials(account *Account) (workbuddy.Credentials, error) {
	if account == nil {
		return workbuddy.Credentials{}, errors.New("account is nil")
	}
	return workbuddy.ParseCredentials(workbuddyCredentialsStringMap(account))
}

// workbuddyCredentialsStringMap 把 JSONB 形态的 credentials 归一为 map[string]string
// （GetCredential 兼容数字/字符串两种值形态）。
func workbuddyCredentialsStringMap(account *Account) map[string]string {
	out := make(map[string]string, len(account.Credentials))
	for k := range account.Credentials {
		if v := account.GetCredential(k); v != "" {
			out[k] = v
		}
	}
	return out
}

// workbuddyCredentialsAnyMap pkg 凭证 → JSONB 形态 credentials。
func workbuddyCredentialsAnyMap(cred workbuddy.Credentials) map[string]any {
	out := map[string]any{}
	for k, v := range cred.ToMap() {
		out[k] = v
	}
	return out
}

// newWorkbuddyHTTPClient 构造挂代理的 http.Client（oauth/ops/quota 侧自用；
// 网关转发侧仍走既有 httpUpstream 传输）。timeout 为总超时（流式 chat 不用本 client）。
func newWorkbuddyHTTPClient(proxyURL string, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	if trimmed := strings.TrimSpace(proxyURL); trimmed != "" {
		parsed, err := url.Parse(trimmed)
		if err == nil && parsed.Scheme != "" && parsed.Host != "" {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

// newWorkbuddyUpstreamClient 统一的 pkg 客户端工厂（oauth/usage/ops 共用）。
// 包级变量是测试接缝：测试注入 RoundTripper 桩（workbuddy.NewClient(&http.Client{
// Transport: ...})），避免直连真实上游域。
var newWorkbuddyUpstreamClient = func(proxyURL string, timeout time.Duration) *workbuddy.Client {
	return workbuddy.NewClient(newWorkbuddyHTTPClient(proxyURL, timeout))
}

// newWorkbuddyDeviceLogin 设备授权管理器工厂（测试接缝，同 newWorkbuddyUpstreamClient）。
var newWorkbuddyDeviceLogin = func(proxyURL string) *workbuddy.DeviceLogin {
	return workbuddy.NewDeviceLogin(newWorkbuddyHTTPClient(proxyURL, 30*time.Second))
}
