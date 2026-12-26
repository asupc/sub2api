//go:build unit

package service

// openai_gateway_workbuddy_test.go 单元测试：raw CC 漏斗的 workbuddy 分叉——
// URL（realm 选路）/ UA 三段式与 X-Machine-ID 头族 / 体归一化（强制 stream、
// prompt_cache_key）/ SSE 透传含 usage / 非流式聚合 / 错误分类 → 账号状态映射。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func wbGatewayAccount(realm string) *Account {
	credentials := map[string]any{
		"access_token":  "wb-at",
		"refresh_token": "wb-rt",
		"expires_at":    time.Now().Add(24 * time.Hour).Unix(),
		"realm":         realm,
		"uid":           "uid-abc123",
		"api_protocol":  "adaptive",
	}
	return &Account{
		ID:          7,
		Name:        "wb-gw",
		Platform:    PlatformWorkbuddy,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: credentials,
		Extra:       map[string]any{},
	}
}

// wbSSEStream 组装一段标准 OpenAI CC SSE 响应（含 usage 末帧与 [DONE]）。
func wbSSEStream() string {
	var b strings.Builder
	b.WriteString(`data: {"id":"cmpl-1","object":"chat.completion.chunk","created":1770000000,"model":"glm-5.3","choices":[{"index":0,"delta":{"role":"assistant","content":"你"},"finish_reason":null}]}` + "\n\n")
	b.WriteString(`data: {"id":"cmpl-1","object":"chat.completion.chunk","created":1770000000,"model":"glm-5.3","choices":[{"index":0,"delta":{"content":"好"},"finish_reason":null}]}` + "\n\n")
	b.WriteString(`data: {"id":"cmpl-1","object":"chat.completion.chunk","created":1770000000,"model":"glm-5.3","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n")
	b.WriteString(`data: {"id":"cmpl-1","object":"chat.completion.chunk","created":1770000000,"model":"glm-5.3","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":22,"total_tokens":33}}` + "\n\n")
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func wbNewForwardContext(body []byte) (*gin.Context, *bytes.Buffer) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec.Body
}

func TestCCPlatformWorkbuddyTerminatesOnlyOnValidEOF(t *testing.T) {
	const opener = `data: {"id":"upstream","choices":[{"delta":{"role":"assistant"}}]}` + "\n\n"
	const partial = `data: {"id":"upstream","choices":[{"delta":{"content":"partial"}}]}` + "\n\n"
	const usage = `data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2}}` + "\n\n"
	const finish = `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	const explicit = `data: {"choices":[],"usage":{"prompt_tokens":11}}{"error":{"message":"not a successful stream"}}` + "\n\n"
	account := wbGatewayAccount("cn")
	for _, tc := range []struct {
		name, body, expectedCode string
		failover, cancel         bool
	}{
		{name: "empty", failover: true},
		{name: "preamble only", body: opener, failover: true},
		{name: "empty usage is not terminal", body: opener + `data: {"usage":{}}` + "\n\n", failover: true},
		{name: "partial", body: partial, expectedCode: OpenAIUpstreamStreamTruncatedCode},
		{name: "finish", body: partial + finish},
		{name: "usage", body: partial + usage},
		{name: "done", body: partial + "data: [DONE]\n\n"},
		{name: "explicit error even after glued terminal usage", body: partial + explicit, expectedCode: "upstream_stream_error"},
		{name: "client canceled", body: partial, cancel: true},
	} {
		for _, protocol := range []string{"messages", "responses"} {
			t.Run(tc.name+"/"+protocol, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, nil)
				if tc.cancel {
					ctx, cancel := context.WithCancel(c.Request.Context())
					cancel()
					c.Request = c.Request.WithContext(ctx)
				}
				resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
				svc := &OpenAIGatewayService{}
				var result *OpenAIForwardResult
				var err error
				terminal := "event: message_stop"
				if protocol == "messages" {
					result, err = svc.streamChatCompletionsAsAnthropic(c, resp, account, "m", "m", "m", nil, nil, time.Now())
				} else {
					terminal = "event: response.completed"
					result, err = svc.streamChatCompletionsAsResponses(c, resp, account, "m", nil, nil, false, nil, "m", "m", nil, nil, time.Now())
				}
				switch {
				case tc.cancel:
					require.ErrorIs(t, err, context.Canceled)
					require.NotContains(t, rec.Body.String(), terminal)
				case tc.failover:
					var failover *UpstreamFailoverError
					require.ErrorAs(t, err, &failover)
					require.False(t, c.Writer.Written())
				case tc.expectedCode != "":
					var failure *CCPlatformError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, tc.expectedCode, failure.Code)
					require.NotContains(t, rec.Body.String(), terminal)
					require.Contains(t, rec.Body.String(), "partial")
					if strings.Contains(tc.body, "prompt_tokens") {
						require.Equal(t, 11, result.Usage.InputTokens)
					}
				default:
					require.NoError(t, err)
					require.Contains(t, rec.Body.String(), terminal)
				}
			})
		}
	}

	svc := &OpenAIGatewayService{}
	for _, tc := range []struct {
		status int
		body   string
		check  func(*http.Response, error)
	}{
		{http.StatusOK, partial, func(_ *http.Response, err error) { require.ErrorIs(t, err, ErrOpenAIUpstreamStreamTruncated) }},
		{http.StatusOK, partial + finish, func(resp *http.Response, err error) {
			require.NoError(t, err)
			require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
		}},
		{http.StatusTooManyRequests, `{"error":{"message":"upstream HTTP error"}}`, func(resp *http.Response, err error) {
			require.NoError(t, err)
			body, readErr := io.ReadAll(resp.Body)
			require.NoError(t, readErr)
			require.Contains(t, string(body), "upstream HTTP error")
		}},
	} {
		resp := &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
		tc.check(resp, svc.wrapWorkbuddyChatResponse(resp, false, "m"))
		_ = resp.Body.Close()
	}
	for _, raw := range []string{partial, partial + finish, partial + explicit} {
		c, out := wbNewForwardContext(nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw))}
		_, err := svc.streamRawChatCompletions(c, resp, account, "m", "m", "m", nil, nil, time.Now(), 1)
		if raw == partial {
			require.Error(t, err)
			code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
			require.True(t, ok)
			require.Equal(t, OpenAIUpstreamStreamTruncatedCode, code)
		} else if raw == partial+explicit {
			var failure *CCPlatformError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, "upstream_stream_error", failure.Code)
			require.NotContains(t, out.String(), "[DONE]")
			require.NotContains(t, out.String(), "not a successful stream")
		} else {
			require.NoError(t, err)
		}
		require.Contains(t, out.String(), "partial")
	}
}

func TestWorkbuddyForward_StreamTransportAndSSERelay(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(wbSSEStream())),
	}}
	repo := &wbRepoRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}
	account := wbGatewayAccount("cn")

	body := []byte(`{"model":"glm-5.3","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	c, responseBody := wbNewForwardContext(body)
	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
	require.NoError(t, err)
	require.NotNil(t, result)

	req := upstream.lastReq
	require.NotNil(t, req)
	// URL：realm cn → www.workbuddy.cn + /v2 单路径。
	require.Equal(t, "https://www.workbuddy.cn/v2/chat/completions", req.URL.String())
	// UA 三段式（WorkBuddy/<ver> WorkBuddy/<ver> CLI/<ver>）。
	require.Equal(t, "WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0", req.Header.Get("User-Agent"))
	// 5.13.x chat 头族：Bearer / X-Client-*；不再发 X-CodeBuddy-Request / X-Machine-ID。
	require.Equal(t, "Bearer wb-at", req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("X-CodeBuddy-Request"))
	require.Empty(t, req.Header.Get("X-Requested-With"))
	require.Equal(t, "5.13.2", req.Header.Get("X-Client-Version"))
	require.Equal(t, "windows", req.Header.Get("X-Client-Platform"))
	require.Equal(t, "WorkBuddy", req.Header.Get("X-Client-Product"))
	require.Empty(t, req.Header.Get("X-Machine-ID"))
	require.Empty(t, req.Header.Get("X-Session-ID"))
	require.Empty(t, req.Header.Get("Origin"))
	require.Equal(t, "uid-abc123", req.Header.Get("X-User-Id"))
	// 会话聚合主键必发。
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{32}$`), req.Header.Get("X-Conversation-Request-ID"))
	// 安全红线：chat 请求绝不携带 X-Refresh-Token。
	require.Empty(t, req.Header.Get("X-Refresh-Token"))

	// 体归一化：stream 保持、include_usage；CN 5.13.x 不再自动注入 prompt_cache_key。
	upstreamBody := upstream.lastBody
	require.True(t, gjson.GetBytes(upstreamBody, "stream").Bool())
	require.True(t, gjson.GetBytes(upstreamBody, "stream_options.include_usage").Bool())
	require.Empty(t, gjson.GetBytes(upstreamBody, "prompt_cache_key").String(), "CN chat 不再自动注入 prompt_cache_key")

	// SSE 透传给客户端 + usage 提取。
	require.Contains(t, responseBody.String(), `"content":"你"`)
	require.Contains(t, responseBody.String(), "[DONE]")
	require.Equal(t, 11, result.Usage.InputTokens)
	require.Equal(t, 22, result.Usage.OutputTokens)
	require.Equal(t, workbuddyChatEndpointPath, result.UpstreamEndpoint)
}

func TestWorkbuddyForward_GlobalRealmRoutingAndUA(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(wbSSEStream())),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: &wbRepoRecorder{}}
	account := wbGatewayAccount("global")

	body := []byte(`{"model":"gpt-6-astra","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	c, _ := wbNewForwardContext(body)
	_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
	require.NoError(t, err)

	require.Equal(t, "https://www.workbuddy.ai/v2/chat/completions", upstream.lastReq.URL.String())
	// 5.13.x global chat UA 统一双段驼峰 WorkBuddy；slug 保留在 X-Client-Product。
	require.Equal(t, "WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0", upstream.lastReq.Header.Get("User-Agent"))
	require.Empty(t, upstream.lastReq.Header.Get("X-CodeBuddy-Request"))
	require.Equal(t, "www.workbuddy.ai", upstream.lastReq.Header.Get("X-Domain"))
	require.Equal(t, "workbuddy-ai", upstream.lastReq.Header.Get("X-Client-Product"))
	// Global realm 仍注入按账号 uid 隔离的 prompt_cache_key。
	cacheKey := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
	require.True(t, strings.HasPrefix(cacheKey, "wb2a-uid-abc1-"), "global cache key 须按账号 uid 隔离，got %q", cacheKey)
}

func TestWorkbuddyForward_NonStreamClientAggregatesSSE(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(wbSSEStream())),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: &wbRepoRecorder{}}
	account := wbGatewayAccount("cn")

	// 客户端非流式：上游仍以流出站（上游拒绝非流式）。
	body := []byte(`{"model":"glm-5.3","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	c, responseBody := wbNewForwardContext(body)
	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.Stream)

	require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool(), "上游侧必须强制 stream")

	// 聚合出标准 chat.completion JSON。
	resp := responseBody.String()
	require.Equal(t, "chat.completion", gjson.Get(resp, "object").String())
	require.Equal(t, "你好", gjson.Get(resp, "choices.0.message.content").String())
	require.Equal(t, "stop", gjson.Get(resp, "choices.0.finish_reason").String())
	require.Equal(t, "glm-5.3", gjson.Get(resp, "model").String())
	require.Equal(t, 11, result.Usage.InputTokens)
	require.Equal(t, 22, result.Usage.OutputTokens)
	require.NotContains(t, resp, "data:", "非流式响应不得残留 SSE 帧")
}

// 二开：workbuddy 上游 usage.credit（单数）经聚合回填，供每日积分统计。
// apicompat.ChatUsage 无 credits 字段，聚合器会丢——由 wrapWorkbuddyChatResponse
// 用 scanCCStream 的原始提取值 sjson 回填。
func TestWorkbuddyForward_NonStreamAggregateCarriesCredit(t *testing.T) {
	stream := strings.Replace(wbSSEStream(),
		`"usage":{"prompt_tokens":11,"completion_tokens":22,"total_tokens":33}`,
		`"usage":{"prompt_tokens":11,"completion_tokens":22,"total_tokens":33,"credit":1.75}`,
		1)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: &wbRepoRecorder{}}
	account := wbGatewayAccount("cn")

	body := []byte(`{"model":"glm-5.3","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	c, responseBody := wbNewForwardContext(body)
	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1.75, result.Usage.Credits, "聚合路径的 usage.credit 必须被提取")
	require.Equal(t, 1.75, gjson.Get(responseBody.String(), "usage.credit").Float(), "聚合 JSON 必须回填 usage.credit")
}

// ---------------------------------------------------------------------------
// 错误分类 → 账号状态映射。
// ---------------------------------------------------------------------------

func wbNewGatewayWithRepo(repo *wbRepoRecorder) *OpenAIGatewayService {
	return &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: &httpUpstreamRecorder{}, accountRepo: repo}
}

func wbErrorContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	return c
}

func TestWorkbuddyUpstreamError_PlainRateLimitScopedToModel(t *testing.T) {
	repo := &wbRepoRecorder{}
	svc := wbNewGatewayWithRepo(repo)
	account := wbGatewayAccount("cn")
	resp := &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":0,"msg":"请求过于频繁，将在 2099-01-01 10:00:00 重置"}`))}

	handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account, resp, []byte(`{"code":0,"msg":"请求过于频繁，将在 2099-01-01 10:00:00 重置"}`), "请求过于频繁", "glm-5.3")
	require.True(t, handled)
	require.NotNil(t, foErr, "模型限流须换号")
	// 通用软限流只锁当前模型，账号其他模型仍可调度。
	require.Empty(t, repo.rateLimited)
	require.Len(t, repo.modelLimits, 1)
	require.Equal(t, "glm-5.3", repo.modelLimits[0].scope)
	require.Empty(t, repo.setErrors)
}

func TestWorkbuddyUpstreamError_ModelLevel6004(t *testing.T) {
	repo := &wbRepoRecorder{}
	svc := wbNewGatewayWithRepo(repo)
	account := wbGatewayAccount("cn")
	body := []byte(`{"code":6004,"msg":"该模型的使用量超限"}`)

	handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account,
		&http.Response{StatusCode: 429, Header: http.Header{}}, body, "模型用量超限", "glm-5.3")
	require.True(t, handled)
	require.NotNil(t, foErr)
	// 6004：模型维度冷却，不动账号整体。
	require.Len(t, repo.modelLimits, 1)
	require.Equal(t, "glm-5.3", repo.modelLimits[0].scope)
	require.Empty(t, repo.rateLimited)
}

func TestWorkbuddyUpstreamError_SoftRateWithoutModelFallsBackToAccountCooldown(t *testing.T) {
	for _, model := range []string{"", "  "} {
		t.Run("模型="+model, func(t *testing.T) {
			repo := &wbRepoRecorder{}
			svc := wbNewGatewayWithRepo(repo)
			body := []byte(`{"code":0,"msg":"请求过于频繁"}`)

			handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), wbGatewayAccount("cn"),
				&http.Response{StatusCode: 429, Header: http.Header{}}, body, "请求过于频繁", model)
			require.True(t, handled)
			require.NotNil(t, foErr)
			// 搜索等无模型维度的路径仍按账号冷却。
			require.Len(t, repo.rateLimited, 1)
			require.Empty(t, repo.modelLimits)
			require.Empty(t, repo.setErrors)
		})
	}
}

func TestWorkbuddyUpstreamError_ModelProviderRateLimitScopedToModel(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			repo := &wbRepoRecorder{}
			svc := wbNewGatewayWithRepo(repo)
			body := []byte(`{"code":11140,"msg":"The model provider is rate-limiting requests."}`)

			handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), wbGatewayAccount("cn"),
				&http.Response{StatusCode: status, Header: http.Header{}}, body, "模型提供方限流", "kimi-k3.1-pro")
			require.True(t, handled)
			require.NotNil(t, foErr)
			// HTTP 429 和 HTTP 200 业务错误都只冷却受限模型。
			require.Len(t, repo.modelLimits, 1)
			require.Equal(t, "kimi-k3.1-pro", repo.modelLimits[0].scope)
			require.Empty(t, repo.rateLimited)
			require.Empty(t, repo.setErrors)
		})
	}
}

func TestWorkbuddyUpstreamError_QueueWaitingAndGatewayThrottleNoPunishment(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		header     http.Header
		retryAfter string
	}{
		{
			name:       "排队响应缺少头时回填等待秒数",
			body:       `{"code":6020,"msg":"queue.waiting.title","requestId":"r1","data":{"queue_position":12,"retry_after":10}}`,
			retryAfter: "10",
		},
		{
			name:       "排队等待秒数兼容字符串",
			body:       `{"code":6020,"msg":"queue.waiting.title","data":{"retry_after":"40"}}`,
			retryAfter: "40",
		},
		{
			name:       "保留已有重试头",
			body:       `{"code":6020,"msg":"queue.waiting.title","data":{"retry_after":10}}`,
			header:     http.Header{"Retry-After": []string{"30"}},
			retryAfter: "30",
		},
		{
			name:       "毫秒重试头优先于响应体",
			body:       `{"code":6020,"msg":"queue.waiting.title","data":{"retry_after":10}}`,
			header:     http.Header{"Retry-After-Ms": []string{"5000"}},
			retryAfter: "5",
		},
		{
			name: "网关裸429",
			body: `{"error_msg":"Too Many Requests"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &wbRepoRecorder{}
			svc := wbNewGatewayWithRepo(repo)
			resp := &http.Response{StatusCode: 429, Header: tc.header}

			handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), wbGatewayAccount("cn"),
				resp, []byte(tc.body), "上游繁忙", "kimi-k3.1-pro")
			require.True(t, handled)
			require.Nil(t, foErr, "渠道级繁忙不换号")
			require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
			require.Equal(t, tc.retryAfter, resp.Header.Get("Retry-After"))
			// 渠道问题不冷却账号或模型，也不禁用账号。
			require.Empty(t, repo.rateLimited)
			require.Empty(t, repo.modelLimits)
			require.Empty(t, repo.setErrors)
		})
	}
}

func TestWorkbuddyUpstreamError_HardCreditDisablesAccount(t *testing.T) {
	repo := &wbRepoRecorder{account: wbGatewayAccount("cn")}
	svc := wbNewGatewayWithRepo(repo)
	account := repo.account
	body := []byte(`{"code":14018,"msg":"积分不足"}`)

	handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account,
		&http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}}, body, "积分不足", "glm-5.3")
	require.True(t, handled)
	require.NotNil(t, foErr)
	require.Equal(t, []string{WorkbuddyNoCreditReason}, repo.setErrors)
	require.Equal(t, StatusError, account.Status)
	require.False(t, account.Schedulable)
	// 快照清零（extra 写入）。
	zeroed := false
	for _, e := range repo.updateExtras {
		for _, updates := range e {
			if _, ok := updates[workbuddyQuotaExtraKey]; ok {
				zeroed = true
			}
		}
	}
	require.True(t, zeroed, "402 应清零 wb_quota 快照")
}

func TestWorkbuddyUpstreamError_SessionDeadStrikeTolerance(t *testing.T) {
	repo := &wbRepoRecorder{account: wbGatewayAccount("cn")}
	svc := wbNewGatewayWithRepo(repo)
	account := repo.account
	body := []byte(`{"code":12153,"msg":"Offline user session not found"}`)
	resp := &http.Response{StatusCode: 401, Header: http.Header{}}

	// 前两次：仅换号，不罚号。
	for i := 1; i <= 2; i++ {
		handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account, resp, body, "session", "glm-5.3")
		require.True(t, handled)
		require.NotNil(t, foErr)
		require.Empty(t, repo.setErrors, "strike %d 不应罚号", i)
	}
	// 第三次：罚号。
	handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account, resp, body, "session", "glm-5.3")
	require.True(t, handled)
	require.NotNil(t, foErr)
	require.Equal(t, []string{"wb_session_dead"}, repo.setErrors)
	require.Equal(t, 3, account.Extra[workbuddySessionStrikesExtraKey])
}

func TestWorkbuddyUpstreamError_ModelBlockedAndAccountFaultPassThrough(t *testing.T) {
	repo := &wbRepoRecorder{account: wbGatewayAccount("cn")}
	svc := wbNewGatewayWithRepo(repo)

	// 11102 模型封禁：不罚账号、不换号（handled + nil → 原文透传）。
	handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), repo.account,
		&http.Response{StatusCode: 400, Header: http.Header{}},
		[]byte(`{"code":11102,"msg":"service info not found"}`), "no model", "glm-5.3")
	require.True(t, handled)
	require.Nil(t, foErr)
	require.Empty(t, repo.setErrors)
	require.Empty(t, repo.rateLimited)

	// 11140 request illegal（账号被上游限制，重登无效需官方申诉）：置 error 停调度
	// + 换号轮转（移植自 workbuddy2api-panel 7a8b7a7——此前仅透传不处置，被限制的
	// 账号会继续被选中送死刷风控）。
	handled, foErr = svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), repo.account,
		&http.Response{StatusCode: 403, Header: http.Header{}},
		[]byte(`{"code":11140,"msg":"request illegal"}`), "request illegal", "glm-5.3")
	require.True(t, handled)
	require.NotNil(t, foErr)
	require.Equal(t, []string{"wb_restricted: account restricted by upstream (11140 request illegal); appeal in WorkBuddy to lift the restriction"}, repo.setErrors)
}

// TestWorkbuddyUpstreamError_ChannelRefusedAndUpstreamBusy 11-128 通道拒绝与
// 6021 渠道满载的分流处置（移植自 workbuddy2api-panel 7a8b7a7 / f14f374）：
// 两者都不罚号；11-128 换号轮转，6021 不轮转且合成 503。
func TestWorkbuddyUpstreamError_ChannelRefusedAndUpstreamBusy(t *testing.T) {
	// 11-128 建议重发拦截：重发预算耗尽后不罚号、不换号，400 带提示回客户端。
	repo := &wbRepoRecorder{account: wbGatewayAccount("cn")}
	svc := wbNewGatewayWithRepo(repo)
	resp400 := &http.Response{StatusCode: 400, Header: http.Header{}}
	handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), repo.account,
		resp400, []byte(`{"code":"11-128","msg":"request illegal"}`), "request illegal", "glm-5.3")
	require.True(t, handled)
	require.Nil(t, foErr, "建议重发拦截不应换号")
	require.Equal(t, 400, resp400.StatusCode)
	bodyBytes, _ := io.ReadAll(resp400.Body)
	require.Contains(t, string(bodyBytes), "switching accounts will not help")
	require.Empty(t, repo.setErrors, "通道拒绝不得罚号")
	require.Empty(t, repo.rateLimited, "通道拒绝不得冷却")

	// 6021 queue.full：渠道级满载，不罚号、不轮转（fail-fast）、合成 503。
	repo2 := &wbRepoRecorder{account: wbGatewayAccount("cn")}
	svc2 := wbNewGatewayWithRepo(repo2)
	resp := &http.Response{StatusCode: 429, Header: http.Header{}}
	handled, foErr = svc2.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), repo2.account,
		resp, []byte(`{"code":6021,"msg":"queue.full.title"}`), "queue.full.title", "glm-5.3")
	require.True(t, handled)
	require.Nil(t, foErr, "渠道满载不换号")
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "合成 503 让客户端退避")
	require.Empty(t, repo2.setErrors, "渠道满载不得罚号")
	require.Empty(t, repo2.rateLimited, "渠道满载不得冷却")
}

func TestWorkbuddyUpstreamError_ServerErrorsFallBackToGenericChain(t *testing.T) {
	repo := &wbRepoRecorder{}
	svc := wbNewGatewayWithRepo(repo)
	account := wbGatewayAccount("cn")

	// 5xx / 404 未接管 → handled=false，交既有通用 failover 链；但 B2 无业务码裸 500
	//（含 code:0）已由平台层接管为「只换号不罚号」（另见 Bare500 测试）。带非零业务码
	// 的普通 500（code:500）仍回落通用链。
	for _, status := range []int{502, 404} {
		handled, _ := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account,
			&http.Response{StatusCode: status, Header: http.Header{}}, []byte(`{"code":0,"msg":"boom"}`), "boom", "glm-5.3")
		require.False(t, handled, "status %d 应回落通用链", status)
	}
	handled500, foErr500 := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account,
		&http.Response{StatusCode: 500, Header: http.Header{}}, []byte(`{"code":500,"msg":"internal error"}`), "internal error", "glm-5.3")
	require.False(t, handled500, "带业务码的 500 仍回落通用链")
	require.Nil(t, foErr500)
}

// TestWorkbuddyUpstreamError_WafBlockSoftCooldown 回归：403 无业务信封体
// （APISIX WAF 拦截页/空体/纯文本）此前未接管，回落通用链走 handleOpenAI403
// 的计数升级路径——WAF 形态多为空体/纯文本（不享 HTML 豁免），三次即
// SetError 永久禁号。修复后：账号软冷却（优先 Retry-After，缺失 60s 基数）、
// 不罚号、本次换号。
func TestWorkbuddyUpstreamError_WafBlockSoftCooldown(t *testing.T) {
	repo := &wbRepoRecorder{}
	svc := wbNewGatewayWithRepo(repo)
	account := wbGatewayAccount("cn")

	// 空体 403（WAF APISIX 拦截典型形态）。
	handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account,
		&http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}}, []byte(``), "", "glm-5.3")
	require.True(t, handled, "WAF 403 必须由平台层接管，不得回落通用计数链")
	require.NotNil(t, foErr)
	require.Empty(t, repo.setErrors, "WAF 不得罚号")
	require.Len(t, repo.rateLimited, 1)
	require.WithinDuration(t, time.Now().Add(workbuddyWafCooldownBase), repo.rateLimited[0], 10*time.Second)

	// 纯文本拦截页 + Retry-After 头：优先上游明示时长。
	repo2 := &wbRepoRecorder{}
	svc2 := wbNewGatewayWithRepo(repo2)
	handled, foErr = svc2.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), account,
		&http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"Retry-After": []string{"120"}}},
		[]byte(`Request blocked by APISIX`), "blocked", "glm-5.3")
	require.True(t, handled)
	require.NotNil(t, foErr)
	require.Empty(t, repo2.setErrors)
	require.Len(t, repo2.rateLimited, 1)
	require.WithinDuration(t, time.Now().Add(120*time.Second), repo2.rateLimited[0], 10*time.Second)
}

func TestWorkbuddyRateLimitResetAtParsesUpstreamResetTime(t *testing.T) {
	// 上游明示重置时间（UTC+8 文案）在下个整点附近 → 直接采用。
	future := time.Now().In(time.FixedZone("UTC+8", 8*3600)).Add(45 * time.Minute)
	body := "请求过于频繁，将在 " + future.Format("2006-01-02 15:04:05") + " 重置"
	resetAt := workbuddyRateLimitResetAt(http.Header{}, body)
	require.WithinDuration(t, future, resetAt, 2*time.Minute)

	// Retry-After 头（秒）优先于本地兜底。
	resetAt = workbuddyRateLimitResetAt(http.Header{"Retry-After": []string{"120"}}, "")
	require.WithinDuration(t, time.Now().Add(2*time.Minute), resetAt, 30*time.Second)

	// 上游重置时间超过两小时，仍按既有上限截断。
	resetAt = workbuddyRateLimitResetAt(http.Header{}, "请求过于频繁，将在 2099-01-01 10:00:00 重置")
	require.WithinDuration(t, time.Now().Add(workbuddyRateLimitCooldownCap), resetAt, time.Minute)

	// 无线索 → 兜底 10min。
	resetAt = workbuddyRateLimitResetAt(http.Header{}, "")
	require.WithinDuration(t, time.Now().Add(workbuddyRateLimitFallbackCooldown), resetAt, 30*time.Second)
}

// ---------------------------------------------------------------------------
// CC 回退路径（/v1/messages 与 /v1/responses 入站）——workbuddy 的核心验收点：
// Claude Code 经 forwardAnthropicViaRawChatCompletions 直连。
// ---------------------------------------------------------------------------

func TestWorkbuddyAnthropicInboundNonStreamViaCCFallback(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(wbSSEStream())),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: &wbRepoRecorder{}}
	account := wbGatewayAccount("cn")

	// Claude Code 非流式 /v1/messages 请求体。
	body := []byte(`{"model":"glm-5.3","max_tokens":128,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	c, responseBody := wbNewForwardContext(body)
	c.Request.URL.Path = "/v1/messages"
	result, err := svc.forwardAnthropicViaRawChatCompletions(context.Background(), c, account, body, "")
	require.NoError(t, err)
	require.NotNil(t, result)

	// 出站：workbuddy 端点 + 头族 + 体归一化（非流式客户端仍以流出站）。
	require.Equal(t, "https://www.workbuddy.cn/v2/chat/completions", upstream.lastReq.URL.String())
	require.Equal(t, "Bearer wb-at", upstream.lastReq.Header.Get("Authorization"))
	require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool(), "上游侧必须强制 stream")
	require.True(t, gjson.GetBytes(upstream.lastBody, "stream_options.include_usage").Bool())

	// 回程：SSE 已聚合为 JSON 并转换为 Anthropic 响应形态。
	resp := responseBody.String()
	require.Equal(t, "你好", gjson.Get(resp, "content.0.text").String())
	require.Equal(t, "end_turn", gjson.Get(resp, "stop_reason").String())
	require.NotContains(t, resp, "data:", "非流式响应不得残留 SSE 帧")
	require.Equal(t, 11, result.Usage.InputTokens)
	require.Equal(t, 22, result.Usage.OutputTokens)
}

func TestWorkbuddyResponsesInboundNonStreamViaCCFallback(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(wbSSEStream())),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: &wbRepoRecorder{}}
	account := wbGatewayAccount("cn")

	body := []byte(`{"model":"glm-5.3","stream":false,"input":"hi"}`)
	c, responseBody := wbNewForwardContext(body)
	c.Request.URL.Path = "/v1/responses"
	result, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), c, account, body, time.Now())
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Equal(t, "https://www.workbuddy.cn/v2/chat/completions", upstream.lastReq.URL.String())
	require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool())

	resp := responseBody.String()
	require.Equal(t, "response", gjson.Get(resp, "object").String())
	require.Equal(t, "你好", gjson.Get(resp, "output.0.content.0.text").String())
	require.NotContains(t, resp, "data:")
	require.Equal(t, 11, result.Usage.InputTokens)
	require.Equal(t, 22, result.Usage.OutputTokens)
}

func TestWorkbuddyResolveCCFallbackTarget(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}

	token, targetURL, err := svc.resolveCCFallbackTarget(wbGatewayAccount("cn"))
	require.NoError(t, err)
	require.Equal(t, "wb-at", token)
	require.Equal(t, "https://www.workbuddy.cn/v2/chat/completions", targetURL)

	token, targetURL, err = svc.resolveCCFallbackTarget(wbGatewayAccount("global"))
	require.NoError(t, err)
	require.Equal(t, "wb-at", token)
	require.Equal(t, "https://www.workbuddy.ai/v2/chat/completions", targetURL)

	// 凭据缺失 → 明确报错（而非回落 openai api_key 路径）。
	broken := wbGatewayAccount("cn")
	delete(broken.Credentials, "access_token")
	_, _, err = svc.resolveCCFallbackTarget(broken)
	require.Error(t, err)
	require.Contains(t, err.Error(), "workbuddy")
}

// ---------------------------------------------------------------------------
// W4：11133 偶发同号重试一次 + 11153 修复后同号重试一次。
// ---------------------------------------------------------------------------

func wbHTTPResp(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestWorkbuddyRetryRescue_11133OnceRecoversSameAccountAndBody(t *testing.T) {
	origWait := workbuddyModelParamInvalidRetryWait
	workbuddyModelParamInvalidRetryWait = time.Millisecond
	defer func() { workbuddyModelParamInvalidRetryWait = origWait }()

	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11133,"msg":"model_param_invalid: provider rejected"}`),
		wbHTTPResp(http.StatusOK, "text/event-stream", wbSSEStream()),
	}}
	repo := &wbRepoRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}
	account := wbGatewayAccount("cn")

	body := []byte(`{"model":"glm-5.3","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	c, out := wbNewForwardContext(body)
	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 2, "首次 11133 后应同号重试 1 次")
	require.Equal(t, upstream.requests[0].Header.Get("Authorization"), upstream.requests[1].Header.Get("Authorization"))
	require.Equal(t, "Bearer wb-at", upstream.requests[1].Header.Get("Authorization"))
	require.Equal(t, upstream.bodies[0], upstream.bodies[1], "11133 重试必须复用完全相同的 prepared body")
	require.Contains(t, out.String(), "[DONE]")
	require.Empty(t, repo.setErrors)
	require.Empty(t, repo.rateLimited)
	require.Empty(t, repo.modelLimits)
}

func TestWorkbuddyRetryRescue_11133PersistentReturns400WithoutRotate(t *testing.T) {
	origWait := workbuddyModelParamInvalidRetryWait
	workbuddyModelParamInvalidRetryWait = time.Millisecond
	defer func() { workbuddyModelParamInvalidRetryWait = origWait }()

	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11133,"msg":"model_param_invalid"}`),
		wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11133,"msg":"model_param_invalid again"}`),
	}}
	repo := &wbRepoRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}
	account := wbGatewayAccount("cn")

	body := []byte(`{"model":"glm-5.3","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	c, _ := wbNewForwardContext(body)
	_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
	require.Error(t, err)
	var foErr *UpstreamFailoverError
	require.False(t, errors.As(err, &foErr), "重试仍 11133 应 400 透传不换号")
	require.Equal(t, http.StatusBadRequest, c.Writer.Status())
	require.Len(t, upstream.requests, 2, "11133 只同号重试一次")
	require.Equal(t, upstream.bodies[0], upstream.bodies[1])
	require.Empty(t, repo.setErrors)
	require.Empty(t, repo.rateLimited)
	require.Empty(t, repo.modelLimits)
}

func TestWorkbuddyRetryRescue_NonRescuable400NotRetried(t *testing.T) {
	origWait := workbuddyModelParamInvalidRetryWait
	workbuddyModelParamInvalidRetryWait = time.Millisecond
	defer func() { workbuddyModelParamInvalidRetryWait = origWait }()

	upstream := &httpUpstreamRecorder{resp: wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11101,"msg":"Unmarshal chat params failed"}`)}
	repo := &wbRepoRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}

	body := []byte(`{"model":"glm-5.3","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	c, _ := wbNewForwardContext(body)
	_, err := svc.forwardAsRawChatCompletions(context.Background(), c, wbGatewayAccount("cn"), body, "")
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, c.Writer.Status())
	require.Len(t, upstream.requests, 1, "普通 11101 400 不重发")
}

func TestWorkbuddyRetryRescue_11153FixInsertsAssistantAndRetriesOnce(t *testing.T) {
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11153,"msg":"the conversation must end with a user message"}`),
		wbHTTPResp(http.StatusOK, "text/event-stream", wbSSEStream()),
	}}
	repo := &wbRepoRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}

	body := []byte(`{"model":"gemini-3","stream":true,"messages":[{"role":"user","content":"u1"},{"role":"assistant","content":"","tool_calls":[{"id":"t1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"t1","content":"r1"},{"role":"user","content":"u2"}]}`)
	c, out := wbNewForwardContext(body)
	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, wbGatewayAccount("cn"), body, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 2)
	require.Contains(t, out.String(), "[DONE]")

	msgs := gjson.GetBytes(upstream.bodies[1], "messages").Array()
	require.Len(t, msgs, 5, "tool 与尾部 user 之间应插入一条空 assistant")
	require.Equal(t, "tool", msgs[2].Get("role").String())
	require.Equal(t, "assistant", msgs[3].Get("role").String())
	require.True(t, msgs[3].Get("content").Exists())
	require.Equal(t, "", msgs[3].Get("content").String())
	require.Equal(t, "user", msgs[4].Get("role").String())
	require.Empty(t, repo.setErrors)
	require.Empty(t, repo.rateLimited)
}

func TestWorkbuddyRetryRescue_11153UnfixableShapeOrPersistent400NotRotated(t *testing.T) {
	// assistant prefill 结尾：ReplyAfterTools ok=false，不重发直接透传 400。
	prefillUpstream := &httpUpstreamRecorder{responses: []*http.Response{
		wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11153,"msg":"must end with a user message"}`),
		wbHTTPResp(http.StatusOK, "text/event-stream", wbSSEStream()),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: prefillUpstream, accountRepo: &wbRepoRecorder{}}
	prefillBody := []byte(`{"model":"gemini-3","stream":true,"messages":[{"role":"user","content":"u0"},{"role":"assistant","content":"","tool_calls":[{"id":"t1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"t1","content":"r1"},{"role":"user","content":"u"},{"role":"assistant","content":"pre"}]}`)
	c, _ := wbNewForwardContext(prefillBody)
	_, err := svc.forwardAsRawChatCompletions(context.Background(), c, wbGatewayAccount("cn"), prefillBody, "")
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, c.Writer.Status())
	require.Len(t, prefillUpstream.requests, 1, "prefill 结尾形态不符不得重发")

	// 修复后第二次仍 11153：只打两次，第二次 body 带空 assistant，最终 400 不换号。
	persistUpstream := &httpUpstreamRecorder{responses: []*http.Response{
		wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11153,"msg":"must end with a user message"}`),
		wbHTTPResp(http.StatusBadRequest, "application/json", `{"code":11153,"msg":"must end with a user message"}`),
	}}
	repo := &wbRepoRecorder{}
	svc2 := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: persistUpstream, accountRepo: repo}
	fixBody := []byte(`{"model":"gemini-3","stream":true,"messages":[{"role":"user","content":"u0"},{"role":"assistant","content":"","tool_calls":[{"id":"t1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"t1","content":"r1"},{"role":"user","content":"u"}]}`)
	c2, _ := wbNewForwardContext(fixBody)
	_, err = svc2.forwardAsRawChatCompletions(context.Background(), c2, wbGatewayAccount("cn"), fixBody, "")
	require.Error(t, err)
	var foErr *UpstreamFailoverError
	require.False(t, errors.As(err, &foErr))
	require.Equal(t, http.StatusBadRequest, c2.Writer.Status())
	require.Len(t, persistUpstream.requests, 2)
	require.NotEqual(t, persistUpstream.bodies[0], persistUpstream.bodies[1])
	require.Empty(t, repo.setErrors)
	require.Empty(t, repo.rateLimited)
}

// ---------------------------------------------------------------------------
// B2：无业务码裸 HTTP 500 只换号不喂账号故障计数。
// ---------------------------------------------------------------------------

func TestWorkbuddyBare500RotateWithoutAccountPenalty(t *testing.T) {
	for _, bodyStr := range []string{"boom plain text", "", `{"code":0,"msg":"boom"}`} {
		repo := &wbRepoRecorder{}
		svc := wbNewGatewayWithRepo(repo)
		resp := &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(bodyStr))}
		handled, foErr := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), wbGatewayAccount("cn"), resp, []byte(bodyStr), "bare", "glm-5.3")
		require.True(t, handled, "裸 500 必须接管换号，body=%q", bodyStr)
		require.NotNil(t, foErr)
		require.False(t, foErr.RetryableOnSameAccount)
		require.Empty(t, repo.setErrors, "裸 500 不得 SetError")
		require.Empty(t, repo.rateLimited, "裸 500 不得冷却账号")
		require.Empty(t, repo.modelLimits, "裸 500 不得写模型级冷却")
	}

	// 带非零业务码的 500（非模型级码）仍走原有通用链分类；模型级 11134 业务码仍走 upstream_busy。
	repo := &wbRepoRecorder{}
	svc := wbNewGatewayWithRepo(repo)
	handledBiz, foBiz := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), wbGatewayAccount("cn"),
		&http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}}, []byte(`{"code":500,"msg":"internal error"}`), "internal", "glm-5.3")
	require.False(t, handledBiz)
	require.Nil(t, foBiz)

	respBusy := &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":11134,"msg":"provider overloaded"}`))}
	handledBusy, foBusy := svc.handleWorkbuddyUpstreamError(context.Background(), wbErrorContext(), wbGatewayAccount("cn"),
		respBusy, []byte(`{"code":11134,"msg":"provider overloaded"}`), "overloaded", "glm-5.3")
	require.True(t, handledBusy)
	require.Nil(t, foBusy)
	require.Equal(t, http.StatusServiceUnavailable, respBusy.StatusCode, "带业务码 11134 的 5xx 保持 KindUpstreamBusy 原行为")
	require.Empty(t, repo.setErrors)
	require.Empty(t, repo.rateLimited)

	// 完整转发链：裸 500 返回 UpstreamFailoverError 且不写响应、不罚号。
	upstream := &httpUpstreamRecorder{resp: wbHTTPResp(http.StatusInternalServerError, "text/plain", "upstream edge failure")}
	svc2 := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, accountRepo: repo}
	body := []byte(`{"model":"glm-5.3","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	c, _ := wbNewForwardContext(body)
	_, err := svc2.forwardAsRawChatCompletions(context.Background(), c, wbGatewayAccount("cn"), body, "")
	var fwdFO *UpstreamFailoverError
	require.ErrorAs(t, err, &fwdFO, "裸 500 完整链路必须触发换号 failover")
	require.False(t, c.Writer.Written())
	require.Empty(t, repo.setErrors)
	require.Empty(t, repo.rateLimited)
}

// ---------------------------------------------------------------------------
// W5 + B4：异常 finish_reason 与流尾工具参数完整性（跨三条消费链 + 非 WB 不受影响）。
// ---------------------------------------------------------------------------

func wbChunkLine(delta, finishReason string) string {
	fr := "null"
	if finishReason != "" {
		fr = `"` + finishReason + `"`
	}
	return `data: {"id":"c1","object":"chat.completion.chunk","created":1770000000,"model":"m","choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + fr + `}]}`
}

func requireWBStreamFailure(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err, "异常终态/不完整工具参数不得按成功收尾")
	var fo *UpstreamFailoverError
	var cp *CCPlatformError
	_, _, isReadErr := OpenAIUpstreamStreamReadErrorDetails(err)
	require.True(t, errors.As(err, &fo) || errors.As(err, &cp) || isReadErr, "错误须走既有 failover/流读错误/CCPlatformError 路径，got %T: %v", err, err)
}

func TestWorkbuddyStreamGuards_RawStreamAbnormalFinishAndToolArgs(t *testing.T) {
	account := wbGatewayAccount("cn")
	svc := &OpenAIGatewayService{cfg: &config.Config{}}

	abnormal := []string{"error", "network_error", "abort", "aborted", " Error ", "ABORTED"}
	for _, fr := range abnormal {
		t.Run("abnormal_"+strings.TrimSpace(fr), func(t *testing.T) {
			raw := strings.Join([]string{
				wbChunkLine(`{"role":"assistant","content":"partial"}`, ""),
				wbChunkLine(`{}`, fr),
				`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`,
				"data: [DONE]",
			}, "\n\n") + "\n\n"
			c, _ := wbNewForwardContext(nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(raw))}
			_, err := svc.streamRawChatCompletions(c, resp, account, "m", "m", "m", nil, nil, time.Now(), 1)
			requireWBStreamFailure(t, err)

			// 未写出语义字节（只有 finish 异常帧）→ 透明换号 failover 或读失败，绝不 nil。
			rawNoOut := wbChunkLine(`{}`, fr) + "\n\ndata: [DONE]\n\n"
			c2, _ := wbNewForwardContext(nil)
			resp2 := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(rawNoOut))}
			_, err2 := svc.streamRawChatCompletions(c2, resp2, account, "m", "m", "m", nil, nil, time.Now(), 1)
			requireWBStreamFailure(t, err2)
		})
	}

	// B4：半截 JSON 与全程缺 name → 失败；完整拼接 JSON / 空参 / length / stop → 成功。
	t.Run("half_json_args", func(t *testing.T) {
		raw := strings.Join([]string{
			wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Bei"}}]}`, ""),
			wbChunkLine(`{}`, "tool_calls"),
			`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`,
			"data: [DONE]",
		}, "\n\n") + "\n\n"
		c, _ := wbNewForwardContext(nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(raw))}
		_, err := svc.streamRawChatCompletions(c, resp, account, "m", "m", "m", nil, nil, time.Now(), 1)
		requireWBStreamFailure(t, err)
	})

	t.Run("missing_name", func(t *testing.T) {
		raw := strings.Join([]string{
			wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"arguments":"{\"a\":1}"}}]}`, ""),
			wbChunkLine(`{}`, "tool_calls"),
			"data: [DONE]",
		}, "\n\n") + "\n\n"
		c, _ := wbNewForwardContext(nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(raw))}
		_, err := svc.streamRawChatCompletions(c, resp, account, "m", "m", "m", nil, nil, time.Now(), 1)
		requireWBStreamFailure(t, err)
	})

	for _, tc := range []struct{ name, raw string }{
		{"complete_split_args", strings.Join([]string{
			wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"a\":"}}]}`, ""),
			wbChunkLine(`{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}`, ""),
			wbChunkLine(`{}`, "tool_calls"),
			"data: [DONE]",
		}, "\n\n") + "\n\n"},
		{"empty_args_allowed", strings.Join([]string{
			wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"ping"}}]}`, ""),
			wbChunkLine(`{}`, "tool_calls"),
			"data: [DONE]",
		}, "\n\n") + "\n\n"},
		{"finish_length", wbChunkLine(`{"content":"ok"}`, "length") + "\n\ndata: [DONE]\n\n"},
		{"finish_stop", wbChunkLine(`{"content":"ok"}`, "stop") + "\n\ndata: [DONE]\n\n"},
	} {
		t.Run("normal_"+tc.name, func(t *testing.T) {
			c, _ := wbNewForwardContext(nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.raw))}
			_, err := svc.streamRawChatCompletions(c, resp, account, "m", "m", "m", nil, nil, time.Now(), 1)
			require.NoError(t, err)
		})
	}

	// 非 WorkBuddy 平台：自定义 finish_reason（如 abort）原样视为兼容终态，不改变既有行为。
	nonWB := rawChatCompletionsTestAccount()
	rawOther := wbChunkLine(`{"content":"ok"}`, "abort") + "\n\ndata: [DONE]\n\n"
	cOther, _ := wbNewForwardContext(nil)
	respOther := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(rawOther))}
	_, errOther := svc.streamRawChatCompletions(cOther, respOther, nonWB, "m", "m", "m", nil, nil, time.Now(), 1)
	require.NoError(t, errOther, "非 WorkBuddy 平台对自定义 finish_reason 的兼容行为不得改变")
}

func TestWorkbuddyStreamGuards_FallbackBridgesNeverEmitCleanTerminalOnBadEnd(t *testing.T) {
	account := wbGatewayAccount("cn")
	svc := &OpenAIGatewayService{}

	cases := []struct {
		name string
		body string
		bad  bool
	}{
		{
			name: "abnormal_error_after_content",
			body: wbChunkLine(`{"content":"partial"}`, "") + "\n\n" + wbChunkLine(`{}`, "error") + "\n\n" +
				`data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2}}` + "\n\ndata: [DONE]\n\n",
			bad: true,
		},
		{
			name: "abnormal_network_error_upper_space",
			body: wbChunkLine(`{"content":"partial"}`, "") + "\n\n" + wbChunkLine(`{}`, " Network_Error ") + "\n\ndata: [DONE]\n\n",
			bad:  true,
		},
		{
			name: "half_json_args_with_usage_done",
			body: wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"x\":"}}]}`, "") + "\n\n" +
				wbChunkLine(`{}`, "tool_calls") + "\n\n" +
				`data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2}}` + "\n\ndata: [DONE]\n\n",
			bad: true,
		},
		{
			name: "missing_name_tool",
			body: wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{}"}}]}`, "") + "\n\n" +
				wbChunkLine(`{}`, "tool_calls") + "\n\ndata: [DONE]\n\n",
			bad: true,
		},
		{
			name: "normal_stop",
			body: wbChunkLine(`{"content":"ok"}`, "") + "\n\n" + wbChunkLine(`{}`, "stop") + "\n\ndata: [DONE]\n\n",
		},
		{
			name: "normal_length",
			body: wbChunkLine(`{"content":"ok"}`, "") + "\n\n" + wbChunkLine(`{}`, "length") + "\n\ndata: [DONE]\n\n",
		},
		{
			name: "normal_complete_tool_json",
			body: wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]}`, "") + "\n\n" +
				wbChunkLine(`{}`, "tool_calls") + "\n\ndata: [DONE]\n\n",
		},
	}

	for _, protocol := range []string{"messages", "responses"} {
		for _, tc := range cases {
			t.Run(protocol+"/"+tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, nil)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}
				var result *OpenAIForwardResult
				var err error
				cleanTerminal := "event: message_stop"
				if protocol == "messages" {
					result, err = svc.streamChatCompletionsAsAnthropic(c, resp, account, "m", "m", "m", nil, nil, time.Now())
				} else {
					cleanTerminal = "event: response.completed"
					result, err = svc.streamChatCompletionsAsResponses(c, resp, account, "m", nil, nil, false, nil, "m", "m", nil, nil, time.Now())
				}
				if tc.bad {
					requireWBStreamFailure(t, err)
					require.NotContains(t, rec.Body.String(), cleanTerminal, "异常收尾不得静默输出干净终态事件")
					_ = result
					return
				}
				require.NoError(t, err)
				if tc.name == "normal_length" {
					if protocol == "responses" {
						require.Contains(t, rec.Body.String(), "max_output_tokens")
						require.Contains(t, rec.Body.String(), "event: response.incomplete")
						require.NotContains(t, rec.Body.String(), "response.completed")
					} else {
						require.Contains(t, rec.Body.String(), "max_tokens")
						require.Contains(t, rec.Body.String(), cleanTerminal)
					}
					return
				}
				require.Contains(t, rec.Body.String(), cleanTerminal)
			})
		}
	}
}

func TestWorkbuddyNonStreamAggregateAbnormalOrHalfToolsTriggersFailover(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, mid := range []string{
		wbChunkLine(`{}`, "abort"),
		wbChunkLine(`{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"f","arguments":"{\"a\":"}}]}`, "") + "\n\n" + wbChunkLine(`{}`, "tool_calls"),
	} {
		body := []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		upstream := &httpUpstreamRecorder{resp: wbHTTPResp(http.StatusOK, "text/event-stream",
			wbChunkLine(`{"content":"partial"}`, "")+"\n\n"+mid+"\n\ndata: [DONE]\n\n")}
		svc.httpUpstream = upstream
		c, _ := wbNewForwardContext(body)
		_, err := svc.forwardAsRawChatCompletions(context.Background(), c, wbGatewayAccount("cn"), body, "")
		var foErr *UpstreamFailoverError
		require.ErrorAs(t, err, &foErr, "非流式聚合遇到异常 finish/半截工具参数须触发换号 failover")
		require.False(t, c.Writer.Written(), "failover 前不得向客户端提交 200")
	}
}
