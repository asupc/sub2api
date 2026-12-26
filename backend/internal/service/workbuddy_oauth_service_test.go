//go:build unit

package service

// workbuddy_oauth_service_test.go 单元测试：登录会话 / token 刷新写回 /
// NeedsRefresh 边界 / 凭据校验归一化 / quota 快照与恢复。
// 上游一律经 RoundTripper 桩（newWorkbuddyUpstreamClient / newWorkbuddyDeviceLogin 接缝）。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// 测试工具。
// ---------------------------------------------------------------------------

// wbRoundTripFunc RoundTripper 桩。
type wbRoundTripFunc func(*http.Request) (*http.Response, error)

func (f wbRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func wbJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// wbRepoRecorder 记录型账号仓库桩（未覆盖方法经 nil 嵌入 panic，测试失败显式暴露）。
type wbRepoRecorder struct {
	AccountRepository
	mu           sync.Mutex
	account      *Account
	platformList []Account
	updateCreds  map[int64]map[string]any
	updateExtras []map[int64]map[string]any
	rateLimited  []time.Time
	modelLimits  []struct {
		id    int64
		scope string
	}
	setErrors      []string
	clearErrors    []int64
	setSchedulable []bool
}

func (r *wbRepoRecorder) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account != nil && r.account.ID == id {
		clone := *r.account
		return &clone, nil
	}
	return nil, ErrAccountNotFound
}

func (r *wbRepoRecorder) ListByPlatform(_ context.Context, _ string) ([]Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Account, len(r.platformList))
	copy(out, r.platformList)
	return out, nil
}

func (r *wbRepoRecorder) UpdateCredentials(_ context.Context, id int64, credentials map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.updateCreds == nil {
		r.updateCreds = map[int64]map[string]any{}
	}
	r.updateCreds[id] = credentials
	return nil
}

func (r *wbRepoRecorder) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateExtras = append(r.updateExtras, map[int64]map[string]any{id: updates})
	return nil
}

func (r *wbRepoRecorder) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rateLimited = append(r.rateLimited, resetAt)
	return nil
}

func (r *wbRepoRecorder) SetModelRateLimit(_ context.Context, id int64, scope string, _ time.Time, _ ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modelLimits = append(r.modelLimits, struct {
		id    int64
		scope string
	}{id, scope})
	return nil
}

func (r *wbRepoRecorder) SetError(_ context.Context, _ int64, errorMsg string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setErrors = append(r.setErrors, errorMsg)
	return nil
}

func (r *wbRepoRecorder) RecoverWorkbuddyNoCreditIfUnchanged(_ context.Context, id int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account == nil || r.account.ID != id || r.account.Status != StatusError || r.account.ErrorMessage != WorkbuddyNoCreditReason {
		return false, nil
	}
	r.clearErrors = append(r.clearErrors, id)
	r.setSchedulable = append(r.setSchedulable, true)
	r.account.Status, r.account.ErrorMessage, r.account.Schedulable = StatusActive, "", true
	return true, nil
}

func (r *wbRepoRecorder) ClearError(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clearErrors = append(r.clearErrors, id)
	return nil
}

func (r *wbRepoRecorder) SetSchedulable(_ context.Context, _ int64, schedulable bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setSchedulable = append(r.setSchedulable, schedulable)
	return nil
}

// wbStubClientFactory 替换包级客户端工厂为 RoundTripper 桩，返回还原函数。
func wbStubClientFactory(t *testing.T, fn wbRoundTripFunc) {
	t.Helper()
	prev := newWorkbuddyUpstreamClient
	newWorkbuddyUpstreamClient = func(_ string, _ time.Duration) *workbuddy.Client {
		return workbuddy.NewClient(&http.Client{Transport: fn})
	}
	t.Cleanup(func() { newWorkbuddyUpstreamClient = prev })
}

func wbWorkbuddyAccount() *Account {
	return &Account{
		ID:       42,
		Name:     "wb-1",
		Platform: PlatformWorkbuddy,
		Type:     AccountTypeOAuth,
		Status:   StatusActive,
		Credentials: map[string]any{
			"access_token":  "old-access",
			"refresh_token": "old-refresh",
			"expires_at":    time.Now().Add(2 * time.Hour).Unix(),
			"realm":         "cn",
			"uid":           "uid-abc123",
			"api_protocol":  "adaptive",
			"model_mapping": map[string]any{"public": "glm-5.3"},
		},
		Extra: map[string]any{},
	}
}

// ---------------------------------------------------------------------------
// TokenRefresher。
// ---------------------------------------------------------------------------

func TestWorkbuddyTokenRefresher_CanAndNeedsRefreshBoundaries(t *testing.T) {
	refresher := NewWorkbuddyTokenRefresher(nil)

	account := wbWorkbuddyAccount()
	require.True(t, refresher.CanRefresh(account))
	require.False(t, refresher.NeedsRefresh(account, 0), "距到期 2h、窗口下限 30min：不应刷新")

	// 边界：距到期 40min（> 30min 下限）不刷新；20min 刷新。
	creds40 := wbWorkbuddyAccount()
	creds40.Credentials["expires_at"] = time.Now().Add(40 * time.Minute).Unix()
	require.False(t, refresher.NeedsRefresh(creds40, 0))
	creds20 := wbWorkbuddyAccount()
	creds20.Credentials["expires_at"] = time.Now().Add(20 * time.Minute).Unix()
	require.True(t, refresher.NeedsRefresh(creds20, 0))

	// 显式大窗口：距到期 3h、窗口 4h → 刷新。
	creds3h := wbWorkbuddyAccount()
	creds3h.Credentials["expires_at"] = time.Now().Add(3 * time.Hour).Unix()
	require.True(t, refresher.NeedsRefresh(creds3h, 4*time.Hour))

	// expires_at 缺失 / 非 workbuddy / 无 refresh_token → 不满足条件。
	noExpiry := wbWorkbuddyAccount()
	delete(noExpiry.Credentials, "expires_at")
	require.True(t, refresher.NeedsRefresh(noExpiry, 0))
	other := wbWorkbuddyAccount()
	other.Platform = PlatformGrok
	require.False(t, refresher.CanRefresh(other))
	require.False(t, refresher.NeedsRefresh(other, time.Hour))
	noRefresh := wbWorkbuddyAccount()
	noRefresh.Credentials["refresh_token"] = ""
	require.False(t, refresher.CanRefresh(noRefresh))
}

// ---------------------------------------------------------------------------
// 刷新写回。
// ---------------------------------------------------------------------------

type wbRefreshRepo struct {
	*wbRepoRecorder
	persistErr error
}

func (r *wbRefreshRepo) matches(id int64, expected map[string]any, proxyID *int64) bool {
	return r.account != nil && r.account.ID == id && r.account.Platform == PlatformWorkbuddy && r.account.Type == AccountTypeOAuth &&
		reflect.DeepEqual(r.account.Credentials, expected) && reflect.DeepEqual(r.account.ProxyID, proxyID)
}

func (r *wbRefreshRepo) UpdateWorkbuddyOAuthCredentialsIfUnchanged(_ context.Context, id int64, expected map[string]any, proxyID *int64, credentials map[string]any) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.persistErr != nil {
		return false, r.persistErr
	}
	if !r.matches(id, expected, proxyID) || workbuddyExplicitlyRejected(r.account) {
		return false, nil
	}
	r.updateCreds = map[int64]map[string]any{id: credentials}
	r.account.Credentials = credentials
	if _, exists := r.account.Extra[workbuddySessionStrikesExtraKey]; exists {
		r.account.Extra[workbuddySessionStrikesExtraKey] = 0
	}
	return true, nil
}

func (r *wbRefreshRepo) SetWorkbuddyOAuthRefreshErrorIfCredentialsUnchanged(_ context.Context, id int64, expected map[string]any, proxyID *int64, status, expectedError, message string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.matches(id, expected, proxyID) || r.account.Status != status || r.account.ErrorMessage != expectedError {
		return false, nil
	}
	if status != StatusDisabled {
		r.account.Status = StatusError
	}
	r.account.ErrorMessage = message
	r.account.Schedulable = false
	r.setErrors = append(r.setErrors, message)
	return true, nil
}

type wbRefreshCache struct {
	GeminiTokenCache
	mu       sync.Mutex
	held     bool
	leaseErr error
}

func (c *wbRefreshCache) AcquireWorkbuddyRefreshLock(_ context.Context, _ string, _ time.Duration) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held || c.leaseErr != nil {
		return "", c.leaseErr
	}
	c.held = true
	return "test-owner", nil
}

func (c *wbRefreshCache) ReleaseWorkbuddyRefreshLock(_ context.Context, _, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held = false
	return nil
}

func wbOAuthForRefresh(repo AccountRepository, cache GeminiTokenCache) *WorkbuddyOAuthService {
	svc := NewWorkbuddyOAuthService(repo, nil)
	svc.refreshAPI = NewOAuthRefreshAPI(repo, cache)
	return svc
}

func TestWorkbuddyRefreshAccountToken_MergesAndWritesBackCredentials(t *testing.T) {
	var gotPath string
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		gotPath = r.URL.Path
		require.Equal(t, "old-refresh", r.Header.Get("X-Refresh-Token"))
		require.Equal(t, "plugin", r.Header.Get("X-Auth-Refresh-Source"))
		return wbJSONResponse(http.StatusOK, `{"code":0,"msg":"","data":{"accessToken":"new-access","refreshToken":"new-refresh","expiresIn":5184000,"domain":"example.corp"}}`), nil
	})
	account := wbWorkbuddyAccount()
	account.Extra[workbuddySessionStrikesExtraKey] = 2
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
	svc := wbOAuthForRefresh(repo, &wbRefreshCache{})

	updated, err := svc.RefreshAccountToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "/v2/plugin/auth/token/refresh", gotPath)
	require.NotNil(t, repo.updateCreds[42])

	creds := repo.updateCreds[42]
	require.Equal(t, "new-access", creds["access_token"])
	require.Equal(t, "new-refresh", creds["refresh_token"])
	// 运营字段保留，token 字段更新。
	require.Equal(t, "adaptive", creds["api_protocol"])
	require.Equal(t, map[string]any{"public": "glm-5.3"}, creds["model_mapping"])
	require.Equal(t, "cn", creds["realm"])
	require.WithinDuration(t, time.Now().Add(60*24*time.Hour), time.Unix(parseInt64(t, creds["expires_at"]), 0), 2*time.Minute)
	require.Equal(t, "new-access", updated.Credentials["access_token"])
	require.Zero(t, updated.Extra[workbuddySessionStrikesExtraKey])
}

func parseInt64(t *testing.T, v any) int64 {
	t.Helper()
	switch n := v.(type) {
	case string:
		var out int64
		for _, ch := range n {
			out = out*10 + int64(ch-'0')
		}
		return out
	default:
		t.Fatalf("unexpected expires_at type %T", v)
		return 0
	}
}

func TestWorkbuddyRefreshAccountToken_RejectedRefreshTokenIsTerminal(t *testing.T) {
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		return wbJSONResponse(http.StatusUnauthorized, `{"code":12153,"msg":"Offline user session not found"}`), nil
	})
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: wbWorkbuddyAccount()}}
	svc := wbOAuthForRefresh(repo, &wbRefreshCache{})

	for range 2 {
		_, err := svc.RefreshAccountToken(context.Background(), wbWorkbuddyAccount())
		require.Equal(t, "WORKBUDDY_OAUTH_REFRESH_REJECTED", infraerrors.Reason(err))
	}
	require.Empty(t, repo.updateCreds, "拒绝的刷新不得写回凭据")
	require.Equal(t, []string{WorkbuddyRefreshRevokedReason}, repo.setErrors)
	require.Equal(t, StatusError, repo.account.Status)
}

func TestWorkbuddyRefreshSharedAcrossEntries(t *testing.T) {
	account := wbWorkbuddyAccount()
	account.Credentials["expires_at"] = time.Now().Unix()
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
	api := NewOAuthRefreshAPI(repo, &wbRefreshCache{})
	oauth := wbOAuthForRefresh(repo, nil)
	oauth.refreshAPI = api
	background := &TokenRefreshService{accountRepo: repo, refreshAPI: api, refreshPolicy: DefaultBackgroundRefreshPolicy()}
	background.SetWorkbuddyOAuthService(oauth)
	keepalive := &WorkbuddyOpsService{oauthService: oauth}
	started := make(chan struct{})
	unblock := make(chan struct{})
	calls := 0
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			close(started)
			<-unblock
		}
		return wbJSONResponse(http.StatusOK, `{"data":{"accessToken":"new-access","refreshToken":"new-refresh"}}`), nil
	})
	trigger := snapshotOAuthRefreshAccount(account)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	results := make(chan error, 4)
	go func() {
		results <- background.refreshWithRetry(ctx, trigger, oauth.refresher, oauth.refresher, 0)
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("background refresh did not start")
	}
	go func() { _, err := keepalive.runKeepalive(ctx, trigger); results <- err }()
	go func() { _, err := oauth.RefreshAccountToken(ctx, trigger); results <- err }()
	go func() { _, err := oauth.RefreshAccountToken(withOAuthRefreshRequestPath(ctx), trigger); results <- err }()
	close(unblock)
	for range 4 {
		require.NoError(t, <-results)
	}
	require.Equal(t, 1, calls)
	require.Equal(t, "new-refresh", repo.account.GetCredential("refresh_token"))
}

func TestWorkbuddyRefreshUsesCurrentRouteForMetadataOnlyChange(t *testing.T) {
	old := wbWorkbuddyAccount()
	fresh := snapshotOAuthRefreshAccount(old)
	fresh.Credentials["model_mapping"].(map[string]any)["new"] = "model"
	proxyID := int64(23)
	fresh.ProxyID = &proxyID
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: fresh}}
	api := NewOAuthRefreshAPI(repo, &wbRefreshCache{})
	executor := &refreshAPIExecutorStub{credentials: MergeCredentials(fresh.Credentials, map[string]any{"access_token": "new", "refresh_token": "new"}), canRefresh: func(account *Account) bool {
		require.Equal(t, &proxyID, account.ProxyID)
		require.Equal(t, map[string]any{"public": "glm-5.3", "new": "model"}, account.Credentials["model_mapping"])
		return true
	}}
	result, err := api.RefreshIfNeeded(withWorkbuddyForcedRefresh(context.Background()), old, executor, 0)
	require.NoError(t, err)
	require.True(t, result.Refreshed)
	require.Equal(t, 1, executor.refreshCalls)
}

func TestWorkbuddyRefreshUsesOnlyMatchingGatewayAttempt(t *testing.T) {
	account := wbWorkbuddyAccount()
	original, err := http.NewRequest(http.MethodPost, "https://workbuddy.example", nil)
	require.NoError(t, err)
	original.Header.Set("Authorization", "Bearer old-access")
	snapshot := workbuddyRefreshAttemptSnapshot(account, original.Header.Get("Authorization"), "")
	require.NotNil(t, snapshot)
	account.Credentials["refresh_token"] = "replacement"
	require.Equal(t, "old-refresh", snapshot.GetCredential("refresh_token"))
	require.Nil(t, workbuddyRefreshAttemptSnapshot(account, "Bearer overridden", ""))
	id := int64(9)
	account.ProxyID = &id
	require.Nil(t, workbuddyRefreshAttemptSnapshot(account, "Bearer old-access", ""))
	redirected := original.Clone(context.Background())
	redirected.Header.Del("Authorization")
	resp := &http.Response{Request: redirected}
	bindWorkbuddyRefreshAttempt(resp, original, snapshot)
	require.Nil(t, resp.Request.Context().Value(workbuddyRefreshAttemptKey{}))
}

func TestWorkbuddyRefreshDoesNotReplayOrPauseOnAmbiguousFailure(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		status       int
		leaseErr     error
		persistErr   error
		calls        int
	}{
		// O2 起裸 HTTP 401/403 归吊销/拒绝类（见 TestWorkbuddyRefreshBare401RejectedAndBackoff），
		// 非 401/403 的 HTTP 408 超时仍属不确定结果：重放一次且不改账号状态。
		{name: "http 408 timeout", reason: "WORKBUDDY_OAUTH_REFRESH_FAILED", status: http.StatusRequestTimeout, calls: 2},
		{name: "lease unavailable", reason: "WORKBUDDY_OAUTH_REFRESH_UNAVAILABLE", leaseErr: errors.New("redis down")},
		{name: "persist failed", reason: "WORKBUDDY_OAUTH_PERSIST_FAILED", status: http.StatusOK, persistErr: errors.New("database down"), calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			wbStubClientFactory(t, func(*http.Request) (*http.Response, error) {
				calls++
				return wbJSONResponse(tc.status, `{"data":{"accessToken":"new-access","refreshToken":"new-refresh"}}`), nil
			})
			account := wbWorkbuddyAccount()
			repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}, persistErr: tc.persistErr}
			oauth := wbOAuthForRefresh(repo, &wbRefreshCache{leaseErr: tc.leaseErr})
			_, err := oauth.RefreshAccountToken(context.Background(), account)
			require.Equal(t, tc.reason, infraerrors.Reason(err))
			_, err = oauth.RefreshAccountToken(context.Background(), account)
			require.Error(t, err)
			require.Equal(t, tc.calls, calls)
			require.Empty(t, repo.setErrors)
			require.Empty(t, repo.updateCreds)
		})
	}
}

func TestWorkbuddyRefreshDoesNotOverwriteConcurrentReauthorization(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: wbWorkbuddyAccount()}}
			oauth := wbOAuthForRefresh(repo, &wbRefreshCache{})
			old := snapshotOAuthRefreshAccount(repo.account)
			calls := 0
			wbStubClientFactory(t, func(*http.Request) (*http.Response, error) {
				calls++
				repo.mu.Lock()
				fresh := wbWorkbuddyAccount()
				fresh.Credentials["refresh_token"] = "reauthorized"
				repo.account = fresh
				repo.mu.Unlock()
				if status == http.StatusUnauthorized {
					return wbJSONResponse(status, `{"code":12153}`), nil
				}
				return wbJSONResponse(status, `{"data":{"accessToken":"not-current","refreshToken":"not-current"}}`), nil
			})
			current, err := oauth.RefreshAccountToken(context.Background(), old)
			require.NoError(t, err)
			require.Equal(t, "reauthorized", current.GetCredential("refresh_token"))
			current, err = oauth.RefreshAccountToken(context.Background(), old)
			require.NoError(t, err)
			require.Equal(t, "reauthorized", current.GetCredential("refresh_token"))
			require.Equal(t, 1, calls)
			require.Empty(t, repo.setErrors)
			require.Empty(t, repo.updateCreds)
		})
	}
}

// ---------------------------------------------------------------------------
// 登录会话。
// ---------------------------------------------------------------------------

func TestWorkbuddyLogin_StartAndPollLifecycle(t *testing.T) {
	var tokenPolls int
	pollTrip := wbRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/v2/plugin/auth/state"):
			return wbJSONResponse(http.StatusOK, `{"code":0,"msg":"","data":{"state":"st-1","authUrl":"https://auth.example/authorize?x=1"}}`), nil
		case strings.Contains(r.URL.Path, "/v2/plugin/auth/token"):
			tokenPolls++
			if tokenPolls == 1 {
				// pending：业务 code 非 0（"login ing"）。
				return wbJSONResponse(http.StatusOK, `{"code":1,"msg":"login ing"}`), nil
			}
			return wbJSONResponse(http.StatusOK, `{"code":0,"msg":"","data":{"accessToken":"at-1","refreshToken":"rt-1","expiresIn":3600,"domain":"example.corp"}}`), nil
		case strings.Contains(r.URL.Path, "/v2/plugin/login/account"):
			return wbJSONResponse(http.StatusOK, `{"code":0,"msg":"","data":{"uid":"uid-xyz","nickname":"猫猫","enterpriseId":""}}`), nil
		default:
			return wbJSONResponse(http.StatusNotFound, `{}`), nil
		}
	})
	prevDevice := newWorkbuddyDeviceLogin
	newWorkbuddyDeviceLogin = func(_ string) *workbuddy.DeviceLogin {
		return workbuddy.NewDeviceLogin(&http.Client{Transport: pollTrip})
	}
	t.Cleanup(func() { newWorkbuddyDeviceLogin = prevDevice })

	svc := NewWorkbuddyOAuthService(&wbRepoRecorder{}, nil)
	authURL, state, err := svc.StartLogin(context.Background(), "cn", nil)
	require.NoError(t, err)
	require.Equal(t, "https://auth.example/authorize?x=1", authURL)
	require.Equal(t, "st-1", state)

	// 未完成：(nil, nil)。
	cred, err := svc.PollLogin(context.Background(), state)
	require.NoError(t, err)
	require.Nil(t, cred)

	// 完成：拿到完整凭证。
	cred, err = svc.PollLogin(context.Background(), state)
	require.NoError(t, err)
	require.NotNil(t, cred)
	require.Equal(t, "at-1", cred.AccessToken)
	require.Equal(t, "uid-xyz", cred.UID)
	require.Equal(t, "cn", cred.RealmNormalized())

	// 授权完成后凭证缓存在会话中：state 建号路径二次 poll 幂等取回同一凭证，
	// 不重复请求 token 端点（修复「登录会话不存在或已过期」建号失败）。
	again, err := svc.PollLogin(context.Background(), state)
	require.NoError(t, err)
	require.Equal(t, cred, again)
	require.Equal(t, 2, tokenPolls, "缓存命中不得再次触网")
}

// ---------------------------------------------------------------------------
// 凭据校验与归一化。
// ---------------------------------------------------------------------------

func TestValidateAndNormalizeWorkbuddyCredentials(t *testing.T) {
	valid := func() map[string]any {
		return map[string]any{
			"access_token":  "at",
			"refresh_token": "rt",
			"uid":           "u1",
			"realm":         "cn",
		}
	}
	require.NoError(t, ValidateWorkbuddyCredentials(valid()))

	for key := range map[string]string{"access_token": "", "refresh_token": "", "uid": ""} {
		bad := valid()
		delete(bad, key)
		err := ValidateWorkbuddyCredentials(bad)
		require.Error(t, err)
	}

	badRealm := valid()
	badRealm["realm"] = "mars"
	require.Error(t, ValidateWorkbuddyCredentials(badRealm))

	// 归一化：realm 缺省按 domain 推断（global），api_protocol 强制 adaptive。
	creds := valid()
	delete(creds, "realm")
	creds["domain"] = "tenant.workbuddy.ai"
	require.NoError(t, NormalizeWorkbuddyAccountCredentials(PlatformWorkbuddy, creds))
	require.Equal(t, "global", creds["realm"])
	require.Equal(t, "adaptive", creds["api_protocol"])

	// 非 workbuddy 平台 no-op。
	other := map[string]any{"foo": "bar"}
	require.NoError(t, NormalizeWorkbuddyAccountCredentials(PlatformGrok, other))
	require.NotContains(t, other, "api_protocol")
}

// ---------------------------------------------------------------------------
// quota 快照与恢复。
// ---------------------------------------------------------------------------

func TestWorkbuddyQueryQuota_SnapshotAndNoCreditRecovery(t *testing.T) {
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		require.Contains(t, r.URL.Path, "/billing/meter/get-user-resource")
		return wbJSONResponse(http.StatusOK, `{"code":0,"msg":"","data":{"Response":{"Data":{"Accounts":[{"PackageName":"free","CapacityRemain":120,"CapacitySize":500,"CycleEndTime":"2099-01-01 00:00:00"}]}}}}`), nil
	})

	// 积分耗尽罚停的账号：余额恢复 → 清错误 + 恢复调度。
	account := wbWorkbuddyAccount()
	account.Status = StatusError
	account.ErrorMessage = WorkbuddyNoCreditReason
	account.Schedulable = false
	repo := &wbRepoRecorder{account: account}
	svc := NewWorkbuddyOAuthService(repo, nil)

	snapshot, err := svc.QueryWorkbuddyQuota(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, int64(120), snapshot.Remain)
	require.Equal(t, int64(500), snapshot.Total)
	// CycleEndTime 2099 距 now 超过 48h 快过期窗口 → Expiring 计 0。
	require.Equal(t, int64(0), snapshot.Expiring)

	require.NotEmpty(t, repo.updateExtras, "wb_quota 快照应写入 extra")
	require.Equal(t, []int64{42}, repo.clearErrors)
	require.Equal(t, []bool{true}, repo.setSchedulable)
}

func TestWorkbuddyQuotaRecoveryDoesNotRescheduleConcurrentRevocation(t *testing.T) {
	account := wbWorkbuddyAccount()
	account.Status, account.ErrorMessage = StatusError, WorkbuddyNoCreditReason
	stale := *account
	account.ErrorMessage = WorkbuddyRefreshRevokedReason
	repo := &wbRepoRecorder{account: account}
	NewWorkbuddyOAuthService(repo, nil).recoverWorkbuddyNoCredit(context.Background(), &stale, &WorkbuddyQuotaSnapshot{Remain: 1})
	require.Equal(t, WorkbuddyRefreshRevokedReason, account.ErrorMessage)
	require.False(t, account.Schedulable)
	require.Empty(t, repo.clearErrors)
}

func TestWorkbuddyQueryQuota_NoRecoveryForUnrelatedErrors(t *testing.T) {
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		return wbJSONResponse(http.StatusOK, `{"code":0,"msg":"","data":{"Response":{"Data":{"Accounts":[{"CapacityRemain":10,"CapacitySize":500,"CycleEndTime":"2099-01-01 00:00:00"}]}}}}`), nil
	})
	account := wbWorkbuddyAccount()
	account.Status = StatusError
	account.ErrorMessage = "manually_disabled_by_operator"
	repo := &wbRepoRecorder{account: account}
	svc := NewWorkbuddyOAuthService(repo, nil)

	_, err := svc.QueryWorkbuddyQuota(context.Background(), 42)
	require.NoError(t, err)
	require.Empty(t, repo.clearErrors, "非 wb_no_credit 的错误不得被余额恢复逻辑误清")
}

// ---------------------------------------------------------------------------
// O2 作废 rt 退避台账 与 B3 目录失败保留上次 live 快照（2026-12-26 移植）。
// ---------------------------------------------------------------------------

func TestWorkbuddyRTRejectBackoffLifecycle(t *testing.T) {
	account := wbWorkbuddyAccount()
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
	svc := NewWorkbuddyOAuthService(repo, nil)
	refresher := svc.refresher

	upstreamCalls := 0
	stubRejected := true
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		upstreamCalls++
		if stubRejected {
			resp := wbJSONResponse(http.StatusUnauthorized, `<html>401 Authorization Required</html>`)
			resp.Header.Set("WWW-Authenticate", `Bearer realm="wb", error="invalid_token"`)
			return resp, nil
		}
		return wbJSONResponse(http.StatusOK, `{"code":0,"data":{"accessToken":"fresh-at","refreshToken":"fresh-rt","expiresIn":5184000}}`), nil
	})

	// 1. 自动后台刷新首次被拒（裸 401 + WWW-Authenticate）→ 返回拒绝错误并记录 6h 退避指纹。
	_, err := refresher.Refresh(context.Background(), account)
	var rej *workbuddy.RefreshTokenRejectedError
	require.ErrorAs(t, err, &rej)
	require.Equal(t, 401, rej.Code)
	require.Contains(t, rej.Error(), "WWW-Authenticate", "401 诊断应带 WWW-Authenticate")
	require.Equal(t, 1, upstreamCalls)
	require.True(t, workbuddyRTBackoffActive(account, "old-refresh", time.Now()))
	require.NotEmpty(t, repo.updateExtras, "退避记录应持久化到 Extra")

	// 2. 同一枚 rt 在退避窗口内再走自动刷新 → 拿到锁后、发请求前跳过，不触网、不清 access_token。
	_, err = refresher.Refresh(context.Background(), account)
	require.ErrorIs(t, err, ErrWorkbuddyRTBackoffActive)
	require.ErrorIs(t, err, errRefreshSkipped, "包装为 errRefreshSkipped 以便后台链按跳过而非失败计数")
	require.Equal(t, 1, upstreamCalls, "退避期内自动链路不得再发上游请求")
	require.Equal(t, "old-access", account.GetCredential("access_token"))

	// 3. 手动（force）链路不受退避拦截，成功后清除退避记录。
	stubRejected = false
	merged, err := refresher.Refresh(withWorkbuddyForcedRefresh(context.Background()), account)
	require.NoError(t, err)
	require.Equal(t, "fresh-at", merged["access_token"])
	require.Equal(t, 2, upstreamCalls)
	require.False(t, workbuddyRTBackoffActive(account, "fresh-rt", time.Now()))
	_, stillInExtra := account.Extra[workbuddyRTRejectBackoffExtraKey]
	require.False(t, stillInExtra, "刷新成功后应清除 Extra 退避键")

	// 4. 退避期内换了新 rt（重授权）→ 指纹不同自动放行。
	svc.setWorkbuddyRTBackoff(context.Background(), account, "old-refresh")
	account.Credentials["refresh_token"] = "rotated-by-relogin"
	require.False(t, workbuddyRTBackoffActive(account, "rotated-by-relogin", time.Now()))
	_, err = refresher.Refresh(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 3, upstreamCalls)

	// 5. 退避到期 → 自动放行。
	account.Credentials["refresh_token"] = "rt-after-expiry"
	account.Extra[workbuddyRTRejectBackoffExtraKey] = map[string]any{
		"fp":    workbuddyRTFingerprint("rt-after-expiry"),
		"until": time.Now().Add(-time.Minute).Unix(),
	}
	_, err = refresher.Refresh(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 4, upstreamCalls)
}

func TestWorkbuddyRTBackoffInBackgroundCoordinatorChain(t *testing.T) {
	account := wbWorkbuddyAccount()
	account.Credentials["expires_at"] = time.Now().Add(-time.Minute).Unix()
	account.Extra[workbuddyRTRejectBackoffExtraKey] = map[string]any{
		"fp":    workbuddyRTFingerprint(account.GetCredential("refresh_token")),
		"until": time.Now().Add(time.Hour).Unix(),
	}
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
	svc := wbOAuthForRefresh(repo, &wbRefreshCache{})
	calls := 0
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return wbJSONResponse(http.StatusOK, `{"code":0,"data":{"accessToken":"should-not-reach","refreshToken":"rt-x"}}`), nil
	})
	background := &TokenRefreshService{accountRepo: repo, refreshAPI: svc.refreshAPI, refreshPolicy: DefaultBackgroundRefreshPolicy()}
	background.SetWorkbuddyOAuthService(svc)

	// 自动后台 refresher 链路（非 force）：退避命中 → 跳过标识，零上游调用，无账号错误写入。
	err := background.refreshWithRetry(context.Background(), snapshotOAuthRefreshAccount(account), svc.refresher, svc.refresher, 0)
	require.ErrorIs(t, err, ErrWorkbuddyRTBackoffActive)
	require.ErrorIs(t, err, errRefreshSkipped)
	require.Zero(t, calls, "后台自动刷新退避期内不应触达上游")
	require.Empty(t, repo.setErrors, "跳过不得标记账号 revoked/error")
	require.Empty(t, repo.updateCreds)

	// 手动 RefreshAccountToken：清除退避并正常尝试上游。
	_, err = svc.RefreshAccountToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, "should-not-reach", repo.account.GetCredential("access_token"))
	_, exists := repo.account.Extra[workbuddyRTRejectBackoffExtraKey]
	require.False(t, exists)
}

func TestWorkbuddyRefreshBare401RejectedAndBackoff(t *testing.T) {
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		resp := wbJSONResponse(http.StatusUnauthorized, `{"error":"unauthorized"}`)
		resp.Header.Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		return resp, nil
	})
	account := wbWorkbuddyAccount()
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
	svc := wbOAuthForRefresh(repo, &wbRefreshCache{})
	_, err := svc.RefreshAccountToken(context.Background(), account)
	require.Equal(t, "WORKBUDDY_OAUTH_REFRESH_REJECTED", infraerrors.Reason(err))
	require.Equal(t, []string{WorkbuddyRefreshRevokedReason}, repo.setErrors)
	require.NotEmpty(t, repo.updateExtras)
	require.False(t, repo.updateCreds != nil && len(repo.updateCreds) > 0, "被拒刷新不得写凭据")
}

func wbCatalogDeadProxyAccount(realm string) Account {
	a := wbWorkbuddyAccount()
	pid := int64(77)
	a.ProxyID = &pid
	a.Proxy = &Proxy{Protocol: "http", Host: "127.0.0.1", Port: 1}
	a.Credentials["realm"] = realm
	if realm == workbuddy.RealmGlobal {
		a.Credentials["domain"] = "www.workbuddy.ai"
	} else {
		a.Credentials["domain"] = ""
	}
	return *a
}

func TestFetchWorkbuddyCatalogRealmPreservesLastLive(t *testing.T) {
	t.Setenv("WB_CN_CHAT_BASE", "http://127.0.0.1:1")
	prev := []workbuddy.ModelInfo{
		{ID: "prev-live-only-model", Display: "Previous Live Model"},
		{ID: "prev-second", Display: "Second"},
	}
	acc := wbCatalogDeadProxyAccount(workbuddy.RealmCN)
	// 连接 127.0.0.1:1 代理立即拒绝 → 本轮刷新失败，应保留上次 live 目录而非静态表。
	entry := fetchWorkbuddyCatalogRealmWithPrev(context.Background(), workbuddy.RealmCN, []Account{acc}, prev)
	require.Equal(t, "unavailable", entry.Status, "Status 保持前端已识别枚举值")
	require.Equal(t, prev, entry.Models)

	// 返回副本，修改返回切片不影响原缓存切片。
	entry.Models[0].ID = "mutated"
	require.Equal(t, "prev-live-only-model", prev[0].ID)

	// 无上次 live 缓存 → 回退静态兜底表。
	fallback := fetchWorkbuddyCatalogRealmWithPrev(context.Background(), workbuddy.RealmCN, []Account{acc}, nil)
	require.Equal(t, "unavailable", fallback.Status)
	require.Equal(t, workbuddy.FallbackModels(workbuddy.RealmCN), fallback.Models)

	// 无可用账号（非刷新失败而是无号）→ 维持 no_account 静态展示。
	paused := acc
	paused.Status = StatusDisabled
	noAcc := fetchWorkbuddyCatalogRealmWithPrev(context.Background(), workbuddy.RealmCN, []Account{paused}, prev)
	require.Equal(t, "no_account", noAcc.Status)
	require.Equal(t, workbuddy.FallbackModels(workbuddy.RealmCN), noAcc.Models)
}

func TestGetModelCatalogPreservesLiveSnapshotOnFailedRefresh(t *testing.T) {
	t.Setenv("WB_CN_CHAT_BASE", "http://127.0.0.1:1")
	prevCN := []workbuddy.ModelInfo{{ID: "cached-cn-live", Display: "Cached CN"}}
	cnAcc := wbCatalogDeadProxyAccount(workbuddy.RealmCN)
	repo := &wbRepoRecorder{platformList: []Account{cnAcc}}
	svc := NewWorkbuddyOAuthService(repo, nil)
	// 预置上一次 live 缓存但已过期，强制触发后台刷新路径。
	svc.modelCatalog.entries = []WorkbuddyModelCatalog{
		{Realm: workbuddy.RealmCN, Status: "live", Models: prevCN},
		{Realm: workbuddy.RealmGlobal, Status: "unavailable", Models: workbuddy.FallbackModels(workbuddy.RealmGlobal)},
	}
	svc.modelCatalog.expires = time.Now().Add(-time.Minute)

	entries, err := svc.GetModelCatalog(context.Background(), true)
	require.NoError(t, err)
	var cnEntry WorkbuddyModelCatalog
	for _, e := range entries {
		if e.Realm == workbuddy.RealmCN {
			cnEntry = e
		}
	}
	require.Equal(t, "unavailable", cnEntry.Status)
	require.Equal(t, prevCN, cnEntry.Models)
	// 缓存 TTL 为 30s 短重试（非 5min 长缓存）。
	svc.modelCatalog.mu.Lock()
	rem := time.Until(svc.modelCatalog.expires)
	svc.modelCatalog.mu.Unlock()
	require.Greater(t, rem, 0*time.Second)
	require.Less(t, rem, 2*time.Minute)
}
