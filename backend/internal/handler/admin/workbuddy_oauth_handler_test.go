//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type workbuddyReauthAdminStub struct {
	*stubAdminService
	account        *service.Account
	updatedInput   *service.UpdateAccountInput
	updatedExtra   map[string]any
	clearError     bool
	schedulableSet []bool
}

func (s *workbuddyReauthAdminStub) GetAccount(_ context.Context, _ int64) (*service.Account, error) {
	return s.account, nil
}

func (s *workbuddyReauthAdminStub) UpdateAccount(_ context.Context, _ int64, input *service.UpdateAccountInput) (*service.Account, error) {
	s.updatedInput = input
	updated := *s.account
	updated.Credentials = input.Credentials
	s.account = &updated
	return &updated, nil
}

func (s *workbuddyReauthAdminStub) UpdateAccountExtra(_ context.Context, _ int64, updates map[string]any) error {
	s.updatedExtra = updates
	return nil
}

func (s *workbuddyReauthAdminStub) ClearAccountError(_ context.Context, _ int64) (*service.Account, error) {
	s.clearError = true
	cleared := *s.account
	cleared.Status = service.StatusActive
	cleared.ErrorMessage = ""
	cleared.Schedulable = true
	s.account = &cleared
	return &cleared, nil
}

func (s *workbuddyReauthAdminStub) SetAccountSchedulable(_ context.Context, id int64, schedulable bool) (*service.Account, error) {
	s.schedulableSet = append(s.schedulableSet, schedulable)
	updated := *s.account
	updated.Schedulable = schedulable
	s.account = &updated
	return &updated, nil
}

func workbuddyReauthAccount() *service.Account {
	return &service.Account{
		ID:           42,
		Name:         "wb-1",
		Platform:     service.PlatformWorkbuddy,
		Type:         service.AccountTypeOAuth,
		Status:       service.StatusError,
		ErrorMessage: service.WorkbuddyRefreshRevokedReason,
		Schedulable:  false,
		Credentials: map[string]any{
			"access_token":   "old-access",
			"refresh_token":  "old-refresh",
			"uid":            "uid-1",
			"realm":          "cn",
			"api_protocol":   "adaptive",
			"model_mapping":  map[string]any{"public": "glm-5.3"},
			"client_version": "2.0.0",
		},
		Extra: map[string]any{"wb_session_strikes": 2},
	}
}

func invokeWorkbuddyReauthorize(t *testing.T, adminSvc service.AdminService, accountID string, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handler := NewWorkbuddyOAuthHandler(service.NewWorkbuddyOAuthService(nil, nil), adminSvc)
	router := gin.New()
	router.POST("/accounts/:id/reauthorize", handler.ReauthorizeAccount)
	req := httptest.NewRequest(http.MethodPost, "/accounts/"+accountID+"/reauthorize", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestWorkbuddyReauthorize_UpdatesCredentialsAndRecoversAccount(t *testing.T) {
	t.Parallel()

	adminSvc := &workbuddyReauthAdminStub{stubAdminService: newStubAdminService(), account: workbuddyReauthAccount()}
	rec := invokeWorkbuddyReauthorize(t, adminSvc, "42", `{"credentials":{
		"access_token":"new-access","refresh_token":"new-refresh","uid":"uid-1","realm":"cn","expires_at":"1800000000"
	}}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.NotNil(t, adminSvc.updatedInput)
	creds := adminSvc.updatedInput.Credentials
	require.Equal(t, "new-access", creds["access_token"])
	require.Equal(t, "new-refresh", creds["refresh_token"])
	// 运营配置保留。
	require.Equal(t, map[string]any{"public": "glm-5.3"}, creds["model_mapping"])
	require.Equal(t, "2.0.0", creds["client_version"])
	require.Equal(t, service.APIProtocolAdaptive, creds["api_protocol"])
	// 错误恢复 + 调度恢复 + 清零 session strikes。
	require.True(t, adminSvc.clearError)
	require.Equal(t, []bool{true}, adminSvc.schedulableSet)
	require.Equal(t, 0, adminSvc.updatedExtra["wb_session_strikes"])

	var resp struct {
		Data struct {
			ID           int64  `json:"id"`
			Status       string `json:"status"`
			Schedulable  bool   `json:"schedulable"`
			ErrorMessage string `json:"error_message"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, int64(42), resp.Data.ID)
	require.Equal(t, service.StatusActive, resp.Data.Status)
	require.True(t, resp.Data.Schedulable)
}

func TestWorkbuddyReauthorize_RejectsDifferentWorkbuddyAccount(t *testing.T) {
	t.Parallel()

	adminSvc := &workbuddyReauthAdminStub{stubAdminService: newStubAdminService(), account: workbuddyReauthAccount()}
	rec := invokeWorkbuddyReauthorize(t, adminSvc, "42", `{"credentials":{
		"access_token":"new-access","refresh_token":"new-refresh","uid":"uid-other","realm":"cn"
	}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "WORKBUDDY_OAUTH_ACCOUNT_MISMATCH")
	require.Nil(t, adminSvc.updatedInput)
	require.False(t, adminSvc.clearError)
	require.Equal(t, "old-access", adminSvc.account.Credentials["access_token"])
}

func TestWorkbuddyReauthorize_DisabledAccountStaysDisabled(t *testing.T) {
	t.Parallel()

	account := workbuddyReauthAccount()
	account.Status = service.StatusDisabled
	account.Schedulable = true
	adminSvc := &workbuddyReauthAdminStub{stubAdminService: newStubAdminService(), account: account}
	rec := invokeWorkbuddyReauthorize(t, adminSvc, "42", `{"credentials":{
		"access_token":"new-access","refresh_token":"new-refresh","uid":"uid-1","realm":"cn"
	}}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.False(t, adminSvc.clearError, "人工禁用账号不自动恢复状态")
	require.Empty(t, adminSvc.schedulableSet)
	require.Equal(t, "new-access", adminSvc.updatedInput.Credentials["access_token"])
}

func TestWorkbuddyReauthorize_RequiresStateOrCredentials(t *testing.T) {
	t.Parallel()

	adminSvc := &workbuddyReauthAdminStub{stubAdminService: newStubAdminService(), account: workbuddyReauthAccount()}
	rec := invokeWorkbuddyReauthorize(t, adminSvc, "42", `{}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Nil(t, adminSvc.updatedInput)
}
