//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/trae"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

type traePolicyRepoStub struct {
	AccountRepository
	mu           sync.Mutex
	rateLimitCnt int
	setErrorCnt  int
}

func (s *traePolicyRepoStub) SetRateLimited(_ context.Context, _ int64, _ time.Time) error {
	s.mu.Lock()
	s.rateLimitCnt++
	s.mu.Unlock()
	return nil
}

func (s *traePolicyRepoStub) SetError(_ context.Context, _ int64, _ string) error {
	s.mu.Lock()
	s.setErrorCnt++
	s.mu.Unlock()
	return nil
}

func (s *traePolicyRepoStub) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rateLimitCnt, s.setErrorCnt
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// seedTraeCatalogWithModels 用注入的 RoundTripper 给 pkg/trae 预置新鲜目录，
// 既避免测试后台 EnsureCatalog 触网，也可用于 T4 Max Mode 窗口测试。
func seedTraeCatalogWithModels(t *testing.T, configName string, dev, maxWindow int64) {
	t.Helper()
	trae.ResetModelCatalogForTest()
	t.Cleanup(trae.ResetModelCatalogForTest)

	payload := fmt.Sprintf(`{"function_configs":[{"config_info_list":[{"config_name":%q,"context_window_tokens":{"dev":%d,"max":%d}}]}]}`,
		configName, dev, maxWindow)
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(payload)),
		}, nil
	})}
	trae.EnsureCatalog(context.Background(), client, trae.RegionCN, "test-jwt")
}

func newV3RunnerForTest(prefs *traeAgentV3PreferenceStore, nowMs int64, do func(*http.Request) (*http.Response, error)) *traeAgentV3Runner {
	return &traeAgentV3Runner{
		prefs:   prefs,
		nowMs:   func() int64 { return nowMs },
		enabled: func() bool { return true },
		do:      do,
	}
}

func newTraeChatTemplateReq(t *testing.T, account *Account, raw string) (*http.Request, []byte) {
	t.Helper()
	prepared, err := applyTraeChatBody(account, []byte(raw))
	require.NoError(t, err)
	target := trae.VariantTraeCN.Endpoints().AgentHost + trae.LLMChatPath
	if account.GetCredential("variant") != "" {
		creds, err := traeAccountCredentials(account)
		require.NoError(t, err)
		target = creds.VariantOf().Endpoints().AgentHost + trae.LLMChatPath
	}
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(prepared))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	return req, prepared
}

func httpResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

const (
	testV3AccessRejectedBody = `{"code":4011,"message":"access_rejected [U002]"}`
	testV3TextSSE            = "event: output\ndata: {\"response\":\"v3 回复\"}\n\nevent: token_usage\ndata: {\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}\n\nevent: turn_completion\ndata: {\"finish_reason\":\"stop\"}\n\n"
)

// ---------------------------------------------------------------------------
// T1：llm_utils_chat 头族对齐
// ---------------------------------------------------------------------------

func TestTraeChatHeadersLLMChatFingerprint(t *testing.T) {
	// 预置后台目录缓存避免 apply 以外无关触网（本测试只调头函数，防御性设置）。
	t.Setenv("BUDDY_SWITCH_TRAE_IDE_VERSION", "")
	t.Setenv("BUDDY_SWITCH_TRAE_IDE_VERSION_CODE", "")

	header := http.Header{
		"Authorization": []string{"Bearer old"},
		"User-Agent":    []string{"Mozilla/old"},
		"Referer":       []string{"https://www.trae.cn/"},
		"X-Custom-Drop": []string{"1"},
	}
	require.NoError(t, applyTraeChatHeaders(header, traeTestAccount()))

	require.Empty(t, header.Get("Referer"), "必须去掉 Referer")
	require.Equal(t, "application/json", header.Get("Content-Type"))
	require.Equal(t, "text/event-stream", header.Get("Accept"))
	require.Equal(t, "identity", header.Get("Accept-Encoding"))
	require.Equal(t, "Trae/0.1.50", header.Get("User-Agent"))

	// 三通道 JWT + uid
	require.Equal(t, "Cloud-IDE-JWT trae-jwt-token", header.Get("Authorization"))
	require.Equal(t, "trae-jwt-token", header.Get("X-Ide-Token"))
	require.Equal(t, "trae-jwt-token", header.Get("X-Cloudide-Token"))
	require.Equal(t, "70001", header.Get("X-Uid"))

	// 固定指纹头
	wantStatic := map[string]string{
		"x-plugin-channel":     "icube-ai",
		"x-app-id":             "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8",
		"x-app-version":        "default",
		"x-app-version-code":   "20260811",
		"x-ide-version":        "0.1.50",
		"x-ide-version-code":   "20260811",
		"x-ide-version-type":   "stable",
		"x-device-type":        "windows",
		"x-device-brand":       "CREFG-XX",
		"x-device-cpu":         "Intel",
		"x-os-version":         "Windows 11 Home China",
		"request-traffic-type": "prod",
		"package-type":         "stable_cn",
		"x-lgw-req-sdk-type":   "3",
		"x-lscbd-aid":          "787976",
		"x-lscbd-platform":     "windows",
		"x-ss-dp":              "787976",
		"app-version":          "0.1.50",
	}
	for k, want := range wantStatic {
		require.Equal(t, want, header.Get(k), "header %s", k)
	}

	// 设备与账号保留头
	require.Equal(t, "1234567890123456", header.Get("X-Device-Id"))
	require.Equal(t, "0f4a8b2c-1111-2222-3333-444455556666", header.Get("X-Machine-Id"))
	require.Equal(t, "70001", header.Get("X-Market-User-Id"))

	// trace 与 request ID 格式
	traceID := header.Get("X-Tt-Trace-Id")
	require.Len(t, traceID, 71)
	require.Regexp(t, regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{32}-01$`), traceID)
	require.Len(t, header.Get("X-Custom-Trace-Id"), 16)
	require.Equal(t, traceID[:16], header.Get("X-Custom-Trace-Id"))
	require.True(t, strings.HasPrefix(header.Get("X-Custom-Trace-Id"), "00-"))

	flow := header.Get("X-Flow-Traceparent")
	require.Regexp(t, regexp.MustCompile(`^04-[0-9a-f]{32}-[0-9a-f]{32}-01$`), flow)
	require.Equal(t, "04-"+traceID[3:35], flow[:35])

	reqID := header.Get("X-Request-Id")
	require.Regexp(t, regexp.MustCompile(`^req_[0-9a-f]{32}$`), reqID)
	require.Equal(t, reqID, header.Get("X-Trae-Request-Id"))

	// 每请求生成新 trace / request ID
	header2 := make(http.Header)
	require.NoError(t, applyTraeChatHeaders(header2, traeTestAccount()))
	require.NotEqual(t, traceID, header2.Get("X-Tt-Trace-Id"))
	require.NotEqual(t, reqID, header2.Get("X-Request-Id"))

	// env 版本覆盖
	t.Setenv("BUDDY_SWITCH_TRAE_IDE_VERSION", "0.2.99")
	t.Setenv("BUDDY_SWITCH_TRAE_IDE_VERSION_CODE", "20261226")
	header3 := make(http.Header)
	require.NoError(t, applyTraeChatHeaders(header3, traeTestAccount()))
	require.Equal(t, "Trae/0.2.99", header3.Get("User-Agent"))
	require.Equal(t, "0.2.99", header3.Get("App-Version"))
	require.Equal(t, "0.2.99", header3.Get("X-Ide-Version"))
	require.Equal(t, "20261226", header3.Get("X-App-Version-Code"))
	require.Equal(t, "20261226", header3.Get("X-Ide-Version-Code"))
}

// ---------------------------------------------------------------------------
// T2：AccessRejected（403 access_rejected / 4011）错误类别
// ---------------------------------------------------------------------------

func TestTraeAccessRejectedClassification(t *testing.T) {
	require.Equal(t, traeErrAccessRejected, classifyTraeHTTPErrKind(403, testV3AccessRejectedBody))
	require.Equal(t, traeErrAccessRejected, classifyTraeHTTPErrKind(403, `{"code": 4011}`))
	require.Equal(t, traeErrAccessRejected, classifyTraeHTTPErrKind(403, `{"msg":"ACCESS_REJECTED [U002]"}`))

	// SessionDead 优先级高于 AccessRejected
	require.Equal(t, traeErrSessionDead, classifyTraeHTTPErrKind(403, `{"code":4011,"message":"access_rejected Offline user session not found 12153"}`))
	require.Equal(t, traeErrSessionDead, classifyTraeErrKind(4011, "access_rejected 12153"))

	// 普通 403 仍归 AuthRejected；非 403 纯文案在 HTTP 分类里仍按状态码
	require.Equal(t, traeErrAuthRejected, classifyTraeHTTPErrKind(403, `{"error":"forbidden"}`))
	require.Equal(t, traeErrAuthRejected, classifyTraeHTTPErrKind(401, testV3AccessRejectedBody))

	// 流内分类：code==4011 或文案标记均命中（不限 status）
	require.Equal(t, traeErrAccessRejected, classifyTraeErrKind(4011, "任意文案"))
	require.Equal(t, traeErrAccessRejected, classifyTraeErrKind(0, "access_rejected [U002]"))
	require.Equal(t, http.StatusForbidden, classifyTraeUpstreamFailure(4011, "access_rejected [U002]"))
	require.Equal(t, http.StatusForbidden, traeKindStatus(traeErrAccessRejected, 0))
}

func TestTraeAccessRejectedHTTPErrorGovernance(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name          string
		status        int
		body          string
		msg           string
		wantHandled   bool
		wantCCStatus  int
		wantCCType    string
		wantRateLimit int
		wantSetError  int
	}{
		{
			name: "4011 code", status: 403, body: testV3AccessRejectedBody, msg: "access_rejected [U002]",
			wantHandled: true, wantCCStatus: 403, wantCCType: "permission_error",
		},
		{
			name: "access_rejected text without numeric code", status: 403, body: `{"message":"access_rejected"}`, msg: "access_rejected",
			wantHandled: true, wantCCStatus: 403, wantCCType: "permission_error",
		},
		{
			name: "12153 session dead wins", status: 403, body: `{"code":12153,"message":"Offline user session not found"}`,
			wantHandled: true, wantCCStatus: 0, wantSetError: 1,
		},
		{
			name: "plain 403 keeps AuthRejected 60s cooldown", status: 403, body: `{"error":"forbidden"}`, msg: "forbidden",
			wantHandled: true, wantCCStatus: 0, wantRateLimit: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &traePolicyRepoStub{}
			svc := &OpenAIGatewayService{accountRepo: repo}
			account := traeTestAccount()
			resp := httpResp(tc.status, tc.body)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

			handled, err := svc.handleTraeUpstreamHTTPError(context.Background(), c, account, resp, []byte(tc.body), tc.msg)
			require.Equal(t, tc.wantHandled, handled)
			require.Error(t, err)

			if tc.wantCCStatus != 0 {
				var perr *CCPlatformError
				require.ErrorAs(t, err, &perr)
				require.Equal(t, tc.wantCCStatus, perr.Status)
				require.Equal(t, tc.wantCCType, perr.Type)
				require.True(t, perr.RequestScoped, "AccessRejected 必须 RequestScoped 不换号不重试")
			} else {
				var perr *CCPlatformError
				require.False(t, errors.As(err, &perr), "非 AccessRejected 不应走 AccessRejected CCPlatformError")
			}
			rl, se := repo.counts()
			require.Equal(t, tc.wantRateLimit, rl, "SetRateLimited 次数")
			require.Equal(t, tc.wantSetError, se, "SetError 次数")
		})
	}
}

func TestTraeAccessRejectedStreamErrorNoPenalty(t *testing.T) {
	repo := &traePolicyRepoStub{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := traeTestAccount()

	svc.handleTraeUpstreamStreamError(context.Background(), nil, account, &trae.UpstreamError{Code: 4011, Message: "access_rejected [U002]"})
	svc.handleTraeUpstreamStreamError(context.Background(), nil, account, &trae.UpstreamError{Code: 0, Message: "access_rejected [U002]"})

	rl, se := repo.counts()
	require.Zero(t, rl, "流内 4011 access_rejected 不得限流冷却")
	require.Zero(t, se, "流内 4011 access_rejected 不得 SetError 罚号")
	require.NotEqual(t, StatusError, account.Status)

	// 普通 429 流内错误仍保留 60s 冷却对照
	svc.handleTraeUpstreamStreamError(context.Background(), nil, account, &trae.UpstreamError{Code: 429, Message: "rate limited"})
	rl, _ = repo.counts()
	require.Equal(t, 1, rl)
}

func TestTraeAccessRejectedEndToEndHTTP403(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("BUDDY_SWITCH_TRAE_AGENT_V3", "0") // 隔离 T3，验证纯 T2 HTTP 错误链

	body := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"你好"}],"stream":false}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(testV3AccessRejectedBody)),
	}}
	repo := &traePolicyRepoStub{}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream, accountRepo: repo}

	_, err := svc.forwardAsRawChatCompletions(context.Background(), c, traeTestAccount(), body, "")
	require.Error(t, err)
	var perr *CCPlatformError
	require.ErrorAs(t, err, &perr)
	require.Equal(t, http.StatusForbidden, perr.Status)
	require.Equal(t, "permission_error", perr.Type)
	require.True(t, perr.RequestScoped)
	rl, se := repo.counts()
	require.Zero(t, rl)
	require.Zero(t, se)
}

// ---------------------------------------------------------------------------
// O1：model_info.reasoning_effort_level 默认注入
// ---------------------------------------------------------------------------

func TestApplyTraeChatBodyReasoningEffortInjection(t *testing.T) {
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)

	account := traeTestAccount()
	account.Extra = map[string]any{
		UpstreamModelMetadataExtraKey: map[string]any{
			"models": map[string]any{
				"glm-5.3": map[string]any{
					"id":                         "glm-5.3",
					"supported_reasoning_levels": []string{"light", "high", "extra_high"},
					"default_reasoning_level":    "high",
				},
			},
		},
	}

	// medium 按条目默认档 high 映射；已有 model_info 合并而非整块替换；顶层 reasoning_effort 保留。
	out, err := applyTraeChatBody(account, []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"medium","model_info":{"keep_key":"keep_val"}}`))
	require.NoError(t, err)
	require.Equal(t, "high", gjson.GetBytes(out, "model_info.reasoning_effort_level").String())
	require.Equal(t, "keep_val", gjson.GetBytes(out, "model_info.keep_key").String())
	require.Equal(t, "medium", gjson.GetBytes(out, "reasoning_effort").String())

	// 无 model_info 时新建；extra_high 精确命中
	out2, err := applyTraeChatBody(account, []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"extra_high"}`))
	require.NoError(t, err)
	require.Equal(t, "extra_high", gjson.GetBytes(out2, "model_info.reasoning_effort_level").String())

	// model_info 脏数据（非对象）不覆盖不写入
	out3, err := applyTraeChatBody(account, []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","model_info":"dirty"}`))
	require.NoError(t, err)
	require.Equal(t, "dirty", gjson.GetBytes(out3, "model_info").String())
	require.False(t, gjson.GetBytes(out3, "model_info.reasoning_effort_level").Exists())

	// 账号无档位声明不注入
	noMeta, err := applyTraeChatBody(traeTestAccount(), []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(noMeta, "model_info").Exists())
	require.Equal(t, "high", gjson.GetBytes(noMeta, "reasoning_effort").String())

	// 开关关闭跳过
	t.Setenv("BUDDY_SWITCH_TRAE_REASONING_EFFORT", "off")
	off, err := applyTraeChatBody(account, []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(off, "model_info").Exists())
}

// ---------------------------------------------------------------------------
// T4：Max Mode __max + user_message_context 在 applyTraeChatBody 输出验证
// ---------------------------------------------------------------------------

func TestApplyTraeChatBodyMaxModeOutput(t *testing.T) {
	seedTraeCatalogWithModels(t, "glm-5.3", 200000, 1000000)
	t.Setenv(trae.EnvMaxModeWire, "")

	out, err := applyTraeChatBody(traeTestAccount(), []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	require.True(t, gjson.GetBytes(out, "is_max_mode").Bool())
	require.Equal(t, "glm-5.3__max", gjson.GetBytes(out, "model_name").String())
	require.True(t, gjson.GetBytes(out, "user_message_context.model_info.prompt_max_tokens").Exists())
	require.Equal(t, "glm-5.3__max", gjson.GetBytes(out, "user_message_context.model_info.model_name").String())
}

// ---------------------------------------------------------------------------
// T3：agent v3 回退状态机（注入 do 函数的纯单元测试）
// ---------------------------------------------------------------------------

func TestTraeAgentV3PreferredWindowHit(t *testing.T) {
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)
	account := traeTestAccount()
	raw := `{"model":"glm-5.3","messages":[{"role":"user","content":"你好 v3"}],"stream":false}`
	template, prepared := newTraeChatTemplateReq(t, account, raw)

	var mu sync.Mutex
	var calledURLs []string
	var capturedPin, capturedAt, capturedBody string
	do := func(req *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		mu.Lock()
		calledURLs = append(calledURLs, req.URL.String())
		mu.Unlock()
		require.Contains(t, req.URL.String(), trae.AgentV3Path)
		require.Equal(t, "Cloud-IDE-JWT trae-jwt-token", req.Header.Get("Authorization"))
		require.Equal(t, "trae-jwt-token", req.Header.Get("X-Cloudide-Token"))
		require.Equal(t, "application/json", req.Header.Get("Content-Type"))
		capturedPin = req.Header.Get("X-Request-Pin")
		capturedAt = req.Header.Get("X-Requested-At")
		capturedBody = string(b)
		return httpResp(200, testV3TextSSE), nil
	}

	nowMs := int64(1_800_000_000_000)
	prefs := newTraeAgentV3PreferenceStore()
	prefs.remember("70001", time.UnixMilli(nowMs), traeAgentV3PreferredTTL)
	runner := newV3RunnerForTest(prefs, nowMs, do)

	resp, err := runner.send(template, account, prepared, []byte(raw))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)
	require.Len(t, calledURLs, 1, "偏好窗口内 v3 成功不应再发 llm_utils_chat")

	// 加封 body 可解密回 v3 请求 JSON
	plain, err := trae.UnsealAgentV3Payload(capturedBody, capturedPin, capturedAt)
	require.NoError(t, err)
	require.NotEmpty(t, plain)
	available := gjson.GetBytes(plain, "available_tool_list").Array()
	require.Len(t, available, 16, "sealed no-tools requests must still have 16 slots")
	for i, label := range available {
		require.Equal(t, fmt.Sprintf("__trae_client_tool_slot_%d", i), label.String())
	}
	require.Empty(t, gjson.GetBytes(plain, "mcp_tool_list").Array(), "padding must not become executable MCP tools")

	// pipe 流出的 SOLO SSE 可被既有 AggregateWithOptions 消费
	agg, upErr, _ := trae.AggregateWithOptions(resp.Body, "c1", "glm-5.3", false)
	require.Nil(t, upErr)
	choice := agg["choices"].([]any)[0].(map[string]any)
	msg := choice["message"].(map[string]any)
	require.Contains(t, fmt.Sprint(msg["content"]), "v3 回复")
}

func TestTraeAgentV3PreferredWindowFailClearsPreferenceAndFallsBack(t *testing.T) {
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)
	account := traeTestAccount()
	raw := `{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":false}`
	template, prepared := newTraeChatTemplateReq(t, account, raw)

	nowMs := int64(1_800_000_000_000)
	prefs := newTraeAgentV3PreferenceStore()
	prefs.remember("70001", time.UnixMilli(nowMs), traeAgentV3PreferredTTL)

	var paths []string
	runner := newV3RunnerForTest(prefs, nowMs, func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		if req.URL.Path == trae.AgentV3Path {
			return httpResp(500, `{"error":"v3 boom"}`), nil
		}
		return httpResp(200, traeSoloSSE()), nil
	})

	resp, err := runner.send(template, account, prepared, []byte(raw))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)
	require.Equal(t, []string{trae.AgentV3Path, trae.LLMChatPath}, paths, "先试 v3，失败后清偏好回 llm_utils_chat")
	require.False(t, prefs.isPreferred("70001", time.UnixMilli(nowMs)), "v3 失败必须清掉偏好")
}

func TestTraeAgentV3FallbackOn403SuccessRecordsPreferenceAndTools(t *testing.T) {
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)
	account := traeTestAccount()
	raw := `{"model":"glm-5.3","messages":[{"role":"user","content":"查天气"}],"stream":true,"tools":[{"type":"function","function":{"name":"get_weather","description":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]}`
	template, prepared := newTraeChatTemplateReq(t, account, raw)

	v3ToolSSE := "event: output\ndata: {\"response\":\"正在查询\"}\n\n" +
		"event: tool_call\ndata: {\"id\":\"padding\",\"name\":\"__trae_client_tool_slot_1\",\"args\":{}}\n\n" +
		"event: tool_call\ndata: {\"toolcall_id\":\"c1\",\"tool_name\":\"run_mcp\",\"arguments\":\"{\\\"tool_name\\\":\\\"client_get_weather\\\",\\\"args\\\":\"}\n\n" +
		"event: tool_call\ndata: {\"toolcall_id\":\"c1\",\"arguments\":\"{\\\"city\\\":\\\"SZ\\\"}}\"}\n\n" +
		"event: token_usage\ndata: {\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}\n\n" +
		"event: turn_completion\ndata: {\"finish_reason\":\"end_turn\"}\n\n"

	var paths []string
	nowMs := int64(1_800_000_000_000)
	prefs := newTraeAgentV3PreferenceStore()
	runner := newV3RunnerForTest(prefs, nowMs, func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		if req.URL.Path == trae.AgentV3Path {
			sealed, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			plain, err := trae.UnsealAgentV3Payload(string(sealed), req.Header.Get("X-Request-Pin"), req.Header.Get("X-Requested-At"))
			require.NoError(t, err)
			available := gjson.GetBytes(plain, "available_tool_list").Array()
			require.Len(t, available, 16, "403 fallback must send the padded tool list")
			require.Equal(t, "client_get_weather", available[0].String())
			require.Equal(t, "__trae_client_tool_slot_15", available[15].String())
			require.Equal(t, available[0].String(), gjson.GetBytes(plain, "mcp_tool_list.0.tools.0.full_label").String())
			return httpResp(200, v3ToolSSE), nil
		}
		return httpResp(403, testV3AccessRejectedBody), nil
	})

	resp, err := runner.send(template, account, prepared, []byte(raw))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)
	require.Equal(t, []string{trae.LLMChatPath, trae.AgentV3Path}, paths)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	require.Equal(t, int64(-1), resp.ContentLength)

	// 1h 偏好已记录
	require.True(t, prefs.isPreferred("70001", time.UnixMilli(nowMs).Add(59*time.Minute)))

	// pipe 流直接交给既有 SOLO 聚合：文本与 run_mcp 解包后的工具调用正确还原
	agg, upErr, _ := trae.AggregateWithOptions(resp.Body, "c1", "glm-5.3", true)
	require.Nil(t, upErr)
	msg := agg["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	require.Contains(t, fmt.Sprint(msg["content"]), "正在查询")
	calls := msg["tool_calls"].([]any)
	require.Len(t, calls, 1)
	fn := calls[0].(map[string]any)["function"].(map[string]any)
	require.Equal(t, "get_weather", fn["name"])
	require.JSONEq(t, `{"city":"SZ"}`, fn["arguments"].(string))

	// 61 分钟后过期并惰性清理
	require.False(t, prefs.isPreferred("70001", time.UnixMilli(nowMs).Add(61*time.Minute)), "偏好 TTL 应为 1 小时")
}

func TestTraeAgentV3FallbackNotApplicableKeepsOriginal403(t *testing.T) {
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)
	account := traeTestAccount()
	raw := `{"model":"glm-5.3","messages":[{"role":"user","content":[{"type":"text","text":"看图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}],"stream":false}`
	template, prepared := newTraeChatTemplateReq(t, account, raw)

	var paths []string
	prefs := newTraeAgentV3PreferenceStore()
	runner := newV3RunnerForTest(prefs, time.Now().UnixMilli(), func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		return httpResp(403, testV3AccessRejectedBody), nil
	})

	resp, err := runner.send(template, account, prepared, []byte(raw))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 403, resp.StatusCode)
	gotBody, _ := io.ReadAll(resp.Body)
	require.Equal(t, testV3AccessRejectedBody, string(gotBody), "不适用 v3 时必须完整保留原 403 body")
	require.Equal(t, []string{trae.LLMChatPath}, paths, "图片请求不得发出 v3 HTTP 请求")
}

func TestTraeAgentV3FallbackFailureMergePolicies(t *testing.T) {
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)
	account := traeTestAccount()
	raw := `{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":false}`
	template, prepared := newTraeChatTemplateReq(t, account, raw)

	t.Run("v3 transport failure keeps 403 AccessRejected", func(t *testing.T) {
		repo := &traePolicyRepoStub{}
		svc := &OpenAIGatewayService{accountRepo: repo}
		prefs := newTraeAgentV3PreferenceStore()
		runner := newV3RunnerForTest(prefs, time.Now().UnixMilli(), func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == trae.AgentV3Path {
				return nil, errors.New("dial tcp 10.0.0.1:443: i/o timeout")
			}
			return httpResp(403, testV3AccessRejectedBody), nil
		})
		resp, err := runner.send(template, account, prepared, []byte(raw))
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 403, resp.StatusCode)
		respBytes, _ := io.ReadAll(resp.Body)
		require.Contains(t, string(respBytes), "access_rejected")
		require.Contains(t, string(respBytes), "agent v3")

		// 走原错误链仍判为 AccessRejected：0 冷却 + 403 permission_error RequestScoped
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp.Body = io.NopCloser(bytes.NewReader(respBytes))
		handled, hErr := svc.handleTraeUpstreamHTTPError(context.Background(), c, account, resp, respBytes, string(respBytes))
		require.True(t, handled)
		var perr *CCPlatformError
		require.ErrorAs(t, hErr, &perr)
		require.Equal(t, 403, perr.Status)
		require.Equal(t, "permission_error", perr.Type)
		rl, se := repo.counts()
		require.Zero(t, rl)
		require.Zero(t, se)
		require.False(t, prefs.isPreferred("70001", time.Now()))
	})

	t.Run("v3 HTTP 429 uses v3 status and merged text", func(t *testing.T) {
		prefs := newTraeAgentV3PreferenceStore()
		runner := newV3RunnerForTest(prefs, time.Now().UnixMilli(), func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == trae.AgentV3Path {
				return httpResp(429, `{"code":429,"message":"v3 rate limited detail"}`), nil
			}
			return httpResp(403, testV3AccessRejectedBody), nil
		})
		resp, err := runner.send(template, account, prepared, []byte(raw))
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 429, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		require.Contains(t, string(body), "access_rejected")
		require.Contains(t, string(body), "v3 rate limited detail")
		require.False(t, prefs.isPreferred("70001", time.Now()))
	})
}

func TestTraeAgentV3SkipsGlobalVariantAndEnvOff(t *testing.T) {
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)
	raw := `{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":false}`

	t.Run("global variant never uses v3", func(t *testing.T) {
		account := traeTestAccount()
		account.Credentials["variant"] = "trae_global"
		template, prepared := newTraeChatTemplateReq(t, account, raw)
		var urls []string
		runner := newV3RunnerForTest(newTraeAgentV3PreferenceStore(), time.Now().UnixMilli(), func(req *http.Request) (*http.Response, error) {
			urls = append(urls, req.URL.String())
			return httpResp(403, testV3AccessRejectedBody), nil
		})
		resp, err := runner.send(template, account, prepared, []byte(raw))
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 403, resp.StatusCode)
		require.Len(t, urls, 1)
		require.Equal(t, "https://core-normal.trae.ai"+trae.LLMChatPath, urls[0])
	})

	t.Run("BUDDY_SWITCH_TRAE_AGENT_V3=0 disables fallback even in preferred window", func(t *testing.T) {
		t.Setenv("BUDDY_SWITCH_TRAE_AGENT_V3", "off")
		account := traeTestAccount()
		template, prepared := newTraeChatTemplateReq(t, account, raw)
		prefs := newTraeAgentV3PreferenceStore()
		prefs.remember("70001", time.Now(), time.Hour)
		var urls []string
		// 用与网关入口一致的 sendTraeUpstreamWithAgentV3 验证真实 env 开关
		upstream := &traeV3MockUpstream{handler: func(req *http.Request) (*http.Response, error) {
			urls = append(urls, req.URL.Path)
			return httpResp(403, testV3AccessRejectedBody), nil
		}}
		svc := &OpenAIGatewayService{httpUpstream: upstream}
		resp, err := svc.sendTraeUpstreamWithAgentV3(template, "", account, prepared, []byte(raw))
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 403, resp.StatusCode)
		require.Equal(t, []string{trae.LLMChatPath}, urls)
	})
}

// ---------------------------------------------------------------------------
// T3 端到端：经 sendCCUpstreamRequest / forwardAsRawChatCompletions 全链路
// ---------------------------------------------------------------------------

type traeV3MockUpstream struct {
	mu      sync.Mutex
	handler func(*http.Request) (*http.Response, error)
}

func (u *traeV3MockUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.handler(req)
}

func (u *traeV3MockUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.handler(req)
}

func TestForwardAsRawChatCompletions_TraeAgentV3FallbackEndToEnd(t *testing.T) {
	gin.SetMode(gin.TestMode)
	seedTraeCatalogWithModels(t, "seed-only-model", 200000, 200000)
	t.Setenv("BUDDY_SWITCH_TRAE_AGENT_V3", "1")
	t.Setenv("BUDDY_SWITCH_TRAE_REASONING_EFFORT", "0")
	// 清理可能由其他测试写入的全局 v3 偏好
	globalTraeAgentV3Prefs.forget("70001")
	t.Cleanup(func() { globalTraeAgentV3Prefs.forget("70001") })

	upstream := &traeV3MockUpstream{handler: func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case trae.AgentV3Path:
			// 校验 v3 请求独立头族（AgentV3Headers 的 X-Plugin-Channel 为 stable_cn）
			if req.Header.Get("X-Request-Pin") == "" || req.Header.Get("X-Plugin-Channel") != "stable_cn" {
				return nil, errors.New("v3 缺少 Pin / plugin channel 头")
			}
			return httpResp(200, testV3TextSSE), nil
		case trae.LLMChatPath:
			// 确认 CC 漏斗传入的 llm_utils_chat 走的是新 T1 头族
			if req.Header.Get("Package-Type") != "stable_cn" || req.Header.Get("X-Ide-Token") != "trae-jwt-token" {
				return nil, errors.New("llm_utils_chat 缺少 T1 对齐头")
			}
			return httpResp(403, testV3AccessRejectedBody), nil
		}
		return nil, fmt.Errorf("unexpected path %s", req.URL.Path)
	}}

	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

	// 1) 非流式客户端：403 -> v3 成功 -> SOLO 聚合 -> 单个 chat.completion JSON
	body := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":false}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	_, err := svc.forwardAsRawChatCompletions(context.Background(), c, traeTestAccount(), body, "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "v3 回复", gjson.Get(rec.Body.String(), "choices.0.message.content").String())

	// 2) 流式客户端：偏好窗口已记 → 直接 v3 → pipe SOLO → OpenAI SSE
	bodyStream := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyStream))
	_, err = svc.forwardAsRawChatCompletions(context.Background(), c2, traeTestAccount(), bodyStream, "")
	require.NoError(t, err)
	require.Contains(t, rec2.Body.String(), "chat.completion.chunk")
	require.Contains(t, rec2.Body.String(), "v3 回复")
	require.Contains(t, rec2.Body.String(), "data: [DONE]")
}
