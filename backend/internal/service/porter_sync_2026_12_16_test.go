//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/trae"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResendWorkbuddyAdvisoryBlocks(t *testing.T) {
	origBase := workbuddyAdvisoryResendBase
	workbuddyAdvisoryResendBase = time.Millisecond
	defer func() { workbuddyAdvisoryResendBase = origBase }()

	advisoryBody := `{"code":"` + "\x31\x31\x2d\x31\x32\x38" + `","msg":"request illegal"}`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader("data: {}\n\n")),
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	account := wbGatewayAccount("cn")
	body := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`)
	req, err := http.NewRequest(http.MethodPost, "https://copilot.tencent.com/v2/chat/completions", bytes.NewReader(body))
	require.NoError(t, err)
	first := &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(advisoryBody))}

	resp, err := svc.resendWorkbuddyAdvisoryBlocks(context.Background(), req, "", account, body, first, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, upstream.requests, 1, "advisory 400 must resend same body on same account")
	require.Equal(t, body, upstream.bodies[0])

	// 非 advisory 400 不重发。
	nonAdvisory := &httpUpstreamRecorder{responses: []*http.Response{
		{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":11101,"msg":"bad"}`))},
	}}
	svc2 := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: nonAdvisory}
	req2, _ := http.NewRequest(http.MethodPost, "https://copilot.tencent.com/v2/chat/completions", bytes.NewReader(body))
	resp2, err := svc2.resendWorkbuddyAdvisoryBlocks(context.Background(), req2, "", account, body, nonAdvisory.responses[0], nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, resp2.StatusCode)
	require.Len(t, nonAdvisory.requests, 0)
}

func TestNormalizeWorkbuddyEmptyChoicesSSELine(t *testing.T) {
	line := "data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"total_tokens\":5}}\n\n"
	out := normalizeWorkbuddyEmptyChoicesSSELine(line)
	require.Contains(t, out, `"choices":[{"delta":{},"index":0}]`)
	require.True(t, strings.HasPrefix(out, "data: "))

	normal := "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n"
	require.Equal(t, normal, normalizeWorkbuddyEmptyChoicesSSELine(normal))
	done := "data: [DONE]\n\n"
	require.Equal(t, done, normalizeWorkbuddyEmptyChoicesSSELine(done))
}

func TestWorkbuddySessionKeyFromHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)
	c.Request = httpRequestWithHeader(t, "X-BuddyHub-Session-ID", "sid-xyz")
	key := workbuddySessionKey(c)
	require.True(t, strings.HasPrefix(key, "h-"))
	require.Len(t, key, 34)
	require.Equal(t, key, workbuddySessionKey(c))
}

func httpRequestWithHeader(t *testing.T, name, value string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "/", nil)
	require.NoError(t, err)
	req.Header.Set(name, value)
	return req
}

type traeOpsListRepo struct {
	*traeOpsStubRepo
	accounts []Account
}

func (r *traeOpsListRepo) ListByPlatform(context.Context, string) ([]Account, error) {
	return r.accounts, nil
}

func TestTraeOpsRunCheckinTerminalShortCircuit(t *testing.T) {
	account := traeTestAccount()
	today := traeCheckinToday(account)
	account.Extra = map[string]any{
		traeCheckinTerminalKey: map[string]any{
			"date": today, "state": trae.CheckinTerminalDone, "message": "今日已签到（缓存）",
		},
	}
	repo := &traeOpsStubRepo{}
	svc := NewTraeOpsService(repo, nil, nil, 0)
	note, err := svc.runCheckin(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "今日已签到（缓存）", note)

	account.Extra[traeCheckinTerminalKey] = map[string]any{
		"date": today, "state": trae.CheckinTerminalIneligible, "message": "设备被上游拒绝（9074）",
	}
	note, err = svc.runCheckin(context.Background(), account)
	require.Error(t, err)
	require.Empty(t, note)
	require.Contains(t, err.Error(), "9074")
}

func TestTraeOpsCheckinTerminalSaveClear(t *testing.T) {
	repo := &traeOpsStubRepo{}
	account := traeTestAccount()
	saveTraeCheckinTerminal(context.Background(), repo, account, traeCheckinTerminal{
		Date: "2026-12-16", State: trae.CheckinTerminalDone, Message: "ok",
	})
	loaded := loadTraeCheckinTerminal(account)
	require.NotNil(t, loaded)
	require.Equal(t, "2026-12-16", loaded.Date)
	persisted, ok := repo.extras[account.ID][traeCheckinTerminalKey].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "done", persisted["state"])

	clearTraeCheckinTerminal(context.Background(), repo, account)
	require.Nil(t, loadTraeCheckinTerminal(account))
	_, still := repo.extras[account.ID][traeCheckinTerminalKey]
	require.True(t, still)
	require.Nil(t, repo.extras[account.ID][traeCheckinTerminalKey])
}

func TestTraeOpsSharedDeviceDetection(t *testing.T) {
	account := traeTestAccount()
	account.Credentials["device_id"] = "123456789012345"
	account.Credentials["variant"] = "solo_cn"
	creds, err := traeAccountCredentials(account)
	require.NoError(t, err)

	other := traeTestAccount()
	other.ID = 202
	other.Credentials["device_id"] = "123456789012345"
	other.Credentials["variant"] = "solo_cn"
	repo := &traeOpsListRepo{traeOpsStubRepo: &traeOpsStubRepo{}, accounts: []Account{*account, *other}}
	svc := NewTraeOpsService(repo, nil, nil, 0)
	require.True(t, svc.traeAccountSharedDevice(context.Background(), account, creds))

	other.Credentials["variant"] = "solo_global"
	require.False(t, svc.traeAccountSharedDevice(context.Background(), account, creds))
	other.Credentials["variant"] = "solo_cn"
	other.Credentials["device_id"] = "999999999999999"
	require.False(t, svc.traeAccountSharedDevice(context.Background(), account, creds))
}
