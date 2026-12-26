package service

// openai_gateway_workbuddy.go 二开新增：raw Chat Completions 漏斗的 WorkBuddy 分叉。
//
// 协议收敛架构：workbuddy 账号 credentials 强制 api_protocol=adaptive，且供应商
// profile 只声明 chat_completions 端点 → resolveUpstreamProtocol 把任意入站协议
// （Anthropic / Responses / CC）都收敛到 chat_completions → 全部流量进
// forwardAsRawChatCompletions，本文件在该漏斗做平台分叉：
//
//   - URL：realm → {chatBase}/v2/chat/completions（cn=www.workbuddy.cn 或 WB_CN_CHAT_BASE，
//     global=www.workbuddy.ai；不走账号 base_url，上游域由 realm 唯一决定）；
//   - 体：pkg/workbuddy.PrepareChatBody 归一化（强制 stream、max_tokens 翻译、
//     tool_choice/role/image_url 归一、prompt_cache_key 注入；global 补兜底 system
//     与 effort 档位降级）；
//   - 头：pkg/workbuddy.ChatHeaders 头族（UA 三段式 / X-Machine-ID 会话族 /
//     Authorization Bearer），删净默认头再注入；
//   - 响应：上游是标准 OpenAI SSE——流式直接走既有 streamRawChatCompletions 中继；
//     非流式客户端请求同样以流出站（上游拒绝非流式），在本地聚合 SSE 为
//     chat.completion JSON（bufferWorkbuddyChatCompletions）；
//   - 错误：handleWorkbuddyUpstreamError 按 pkg 错误分类（ClassifyError）映射账号
//     状态（限流/积分耗尽/session dead/模型封禁/UA 风控/token 失效）。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/sjson"
)

// workbuddyChatEndpointPath chat 出站路径（CN 与 global 共用 /v2 单路径；
// 不用 /console/chat/completions——该路径挂腾讯云 WAF body 内容规则）。
const workbuddyChatEndpointPath = "/v2/chat/completions"

// 11-128「请求被拦截，请重新发送」的同号同 body 重发预算（400ms/800ms 退避）。
var (
	workbuddyAdvisoryResendMax  = 2
	workbuddyAdvisoryResendBase = 400 * time.Millisecond
)

// workbuddyRateLimitFallbackCooldown 限流无重置线索时的本地冷却兜底；
// workbuddyRateLimitCooldownCap 有线索（resetAt/Retry-After）时的封顶。
const (
	workbuddyRateLimitFallbackCooldown = 10 * time.Minute
	workbuddyRateLimitCooldownCap      = 2 * time.Hour
	// workbuddyWafCooldownBase WAF 403 账号软冷却基数（源项目 wafCooldownBase 同值）。
	workbuddyWafCooldownBase = 60 * time.Second
)

// workbuddyRequestPathRefresher 指向最近构造的 WorkbuddyOAuthService，供请求路径
// 401/403 时触发一次强制 token 刷新（注册表模式，与 RegisterPlatformOpsRunner 同款；
// 网关与 oauth 服务分属不同 wire 节点，无法经构造参数直达）。
var workbuddyRequestPathRefresher atomic.Pointer[WorkbuddyOAuthService]

// workbuddyChatBaseURL realm → chat 域基址。CN 域支持 WB_CN_CHAT_BASE 环境变量
// 覆盖（移植自 workbuddy2api-panel 7fcc20a cn.chat_base：官方桌面端已改用
// www.workbuddy.cn，copilot.tencent.com 对部分海外出口 TLS 握手复位；空 = 回落
// 内置默认，老部署零影响）。
func workbuddyChatBaseURL(cred workbuddy.Credentials) string {
	if cred.IsGlobal() {
		return DefaultWorkbuddyGlobalBaseURL
	}
	return workbuddyCNChatBaseURL()
}

// workbuddyCNChatBaseURL CN chat 域基址（环境变量覆盖优先）。
func workbuddyCNChatBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("WB_CN_CHAT_BASE")); v != "" {
		return strings.TrimSuffix(v, "/")
	}
	return DefaultWorkbuddyCNChatBaseURL
}

// workbuddyConsoleSystemFallback 兜底 system 正文：只写行为约定，不写身份
// （panel e4e6f5c / issue #187）。与 pkg/workbuddy 的 consoleSystemFallback 同文。
const workbuddyConsoleSystemFallback = "Follow the user's instructions and respond in the user's language."

// workbuddyEnsureConsoleSystem global realm 兜底 system 注入（移植自 pkg
// client.go ensureConsoleSystem——防上游 code 11-128，未导出故在此复刻）：
// 首条消息非 system 时在 messages 最前补 fallback system（不声明身份）。
func workbuddyEnsureConsoleSystem(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return body
	}
	if first, ok := msgs[0].(map[string]any); ok {
		if role, _ := first["role"].(string); strings.EqualFold(strings.TrimSpace(role), "system") {
			return body
		}
	}
	obj["messages"] = append([]any{map[string]any{"role": "system", "content": workbuddyConsoleSystemFallback}}, msgs...)
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// prepareWorkbuddyForwardBody 出站体归一化：PrepareChatBody（强制 stream / 参数
// 归一 / prompt_cache_key）+ global 兜底 system + max_tokens 缺省兜底。
// conversationID 留空：CC 漏斗的 body 不携带会话标识，cache key 回落按账号 uid
// 派生（源项目同款回落）。
func prepareWorkbuddyForwardBody(cred workbuddy.Credentials, account *Account, body []byte, sessionKey string) []byte {
	prepared := workbuddy.PrepareChatBodyWithSession(cred, body, "", sessionKey)
	if cred.IsGlobal() {
		prepared = workbuddyEnsureConsoleSystem(prepared)
	}
	prepared = workbuddyApplyCatalogDefaults(account, prepared)
	return prepared
}

// workbuddyApplyCatalogDefaults 按模型目录快照补两处出站缺省（hub #121/#542）：
// max_tokens 缺省与 reasoning_effort 档位映射。显式值一律不覆盖。
func workbuddyApplyCatalogDefaults(account *Account, body []byte) []byte {
	body = workbuddyFillDefaultMaxTokens(account, body)
	return workbuddyMapReasoningEffort(account, body)
}

// workbuddyMapReasoningEffort 请求档位不在目录 supported 里时改写为默认档
// （hub map_reasoning_effort：DefaultReasoningLevel → 首个 supported）。目录
// canDisableThinking 语义（off/none 回落）依赖上游目录字段，快照没有——保守透传。
func workbuddyMapReasoningEffort(account *Account, body []byte) []byte {
	if account == nil || len(body) == 0 {
		return body
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	key := ""
	if _, ok := obj["reasoning_effort"]; ok {
		key = "reasoning_effort"
	} else if _, ok := obj["reasoningEffort"]; ok {
		key = "reasoningEffort"
	} else {
		return body
	}
	reqStr, ok := obj[key].(string)
	if !ok || strings.TrimSpace(reqStr) == "" {
		return body
	}
	model, _ := obj["model"].(string)
	meta, ok := account.GetUpstreamModelMetadata(model)
	if !ok || len(meta.SupportedReasoningLevels) == 0 {
		return body
	}
	req := strings.ToLower(strings.TrimSpace(reqStr))
	if req == "none" || req == "off" {
		return body
	}
	for _, lv := range meta.SupportedReasoningLevels {
		if strings.EqualFold(strings.TrimSpace(lv), req) {
			return body
		}
	}
	replacement := strings.TrimSpace(meta.DefaultReasoningLevel)
	if replacement == "" {
		replacement = meta.SupportedReasoningLevels[0]
	}
	obj[key] = replacement
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// workbuddyFillDefaultMaxTokens 客户端未显式给输出上限时补目录 maxOutputTokens
// （hub #121）：Codex Responses 等客户端缺省 max_tokens 时上游按默认 32k 截断长
// 推理（无正文只 reasoning 的输出被掐）；用模型目录宣告的 maxOutputTokens 兜底。
// 显式 max_tokens / max_completion_tokens 一律不覆盖（PrepareChatBody 已把别名
// 翻译为 max_tokens，此处只认最终形态，双检防翻译前置路径差异）。
func workbuddyFillDefaultMaxTokens(account *Account, body []byte) []byte {
	if account == nil || len(body) == 0 {
		return body
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	if _, has := obj["max_tokens"]; has {
		return body
	}
	if _, has := obj["max_completion_tokens"]; has {
		return body
	}
	model, _ := obj["model"].(string)
	meta, ok := account.GetUpstreamModelMetadata(model)
	if !ok || meta.MaxOutputTokens <= 0 {
		return body
	}
	obj["max_tokens"] = meta.MaxOutputTokens
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// applyWorkbuddyChatTransport 在 sendCCUpstreamRequest 构建的出站请求上注入
// WorkBuddy 头族：删净默认 Authorization 后由 ChatHeaders 统一设置（Bearer
// access_token / 缺省 X-No-* 约定）；Content-Type / Accept / UA / Accept-Language
// 均被 Header.Set 覆盖为官方桌面端形态。账号 user_agent 凭证可显式覆盖整串 UA
// （优先级：credentials.user_agent > openai user_agent 覆写 > 默认三段式）。
// 放在账号级 header_overrides 之前应用，保持运营覆写的最高优先级。
func workbuddySessionKey(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	return workbuddy.SessionKeyFromHeader(c.Request.Header.Get(workbuddy.SessionHeader))
}

func applyWorkbuddyChatTransport(req *http.Request, account *Account, sessionKey string) error {
	cred, err := parseWorkbuddyCredentials(account)
	if err != nil {
		return fmt.Errorf("parse workbuddy credentials: %w", err)
	}
	if cred.UserAgent == "" {
		if ua := account.GetOpenAIUserAgent(); ua != "" {
			cred.UserAgent = ua
		}
	}
	// ConversationID 透传优先：CC 白名单不含该头，客户端未给就不伪造；
	// ConversationRequestID 是聚合主键（必发），每条出站消息独立生成。
	req.Header.Del("Authorization")
	workbuddy.ChatHeaders(req, cred, workbuddy.ChatMeta{
		ConversationID:        sessionKey,
		CacheKeyID:            sessionKey,
		ConversationRequestID: workbuddy.NewMessageID(),
	})
	return nil
}

// ---------------------------------------------------------------------------
// 非流式聚合：上游强制 stream，客户端非流式请求在本地把 SSE 聚合为 chat.completion。
// ---------------------------------------------------------------------------

// workbuddyChunkAggregator CC SSE → 非流式 chat.completion 的聚合状态机。
// 文本字段按 choice 累积为 string（ChatMessage.Content 是 json.RawMessage，
// 收口时再序列化），tool_calls 按 (choice, tool index) 累积。
type workbuddyChunkAggregator struct {
	resp        apicompat.ChatCompletionsResponse
	choices     map[int]*apicompat.ChatChoice
	contents    map[int]*strings.Builder
	reasonings  map[int]*strings.Builder
	refusals    map[int]*strings.Builder
	toolCalls   map[int]map[int]*apicompat.ChatToolCall // choice → tool index → 累积调用
	maxChoice   int
	sawChoice   bool
	maxToolCall map[int]int
}

func newWorkbuddyChunkAggregator(model string) *workbuddyChunkAggregator {
	return &workbuddyChunkAggregator{
		resp:        apicompat.ChatCompletionsResponse{Object: "chat.completion", Model: model},
		choices:     map[int]*apicompat.ChatChoice{},
		contents:    map[int]*strings.Builder{},
		reasonings:  map[int]*strings.Builder{},
		refusals:    map[int]*strings.Builder{},
		toolCalls:   map[int]map[int]*apicompat.ChatToolCall{},
		maxToolCall: map[int]int{},
	}
}

// choiceOf 取（或创建）choice 的累积槽位（含文本构造器）。
func (a *workbuddyChunkAggregator) choiceOf(index int) *apicompat.ChatChoice {
	if _, ok := a.contents[index]; !ok {
		a.contents[index] = &strings.Builder{}
		a.reasonings[index] = &strings.Builder{}
		a.refusals[index] = &strings.Builder{}
	}
	acc, ok := a.choices[index]
	if !ok {
		acc = &apicompat.ChatChoice{Index: index, Message: apicompat.ChatMessage{Role: "assistant"}}
		a.choices[index] = acc
		if !a.sawChoice || index > a.maxChoice {
			a.maxChoice = index
		}
		a.sawChoice = true
	}
	return acc
}

// Observe 累积单个 chunk。
func (a *workbuddyChunkAggregator) Observe(chunk *apicompat.ChatCompletionsChunk) {
	if chunk == nil {
		return
	}
	if a.resp.ID == "" {
		a.resp.ID = chunk.ID
		a.resp.Created = chunk.Created
	}
	if chunk.Model != "" && a.resp.Model == "" {
		a.resp.Model = chunk.Model
	}
	if chunk.SystemFingerprint != "" {
		a.resp.SystemFingerprint = chunk.SystemFingerprint
	}
	if chunk.ServiceTier != "" {
		a.resp.ServiceTier = chunk.ServiceTier
	}
	if chunk.Usage != nil {
		usage := *chunk.Usage
		a.resp.Usage = &usage
	}
	for _, choice := range chunk.Choices {
		acc := a.choiceOf(choice.Index)
		if role := choice.Delta.Role; role != "" {
			acc.Message.Role = role
		}
		if choice.Delta.Content != nil && *choice.Delta.Content != "" {
			a.contents[choice.Index].WriteString(*choice.Delta.Content)
		}
		if rc := choice.Delta.ReasoningContent; rc != nil && *rc != "" {
			a.reasonings[choice.Index].WriteString(*rc)
		} else if rc := choice.Delta.Reasoning; rc != nil && *rc != "" {
			a.reasonings[choice.Index].WriteString(*rc)
		}
		if choice.Delta.Refusal != nil && *choice.Delta.Refusal != "" {
			a.refusals[choice.Index].WriteString(*choice.Delta.Refusal)
		}
		for _, tc := range choice.Delta.ToolCalls {
			idx := 0
			if tc.Index != nil {
				idx = *tc.Index
			}
			byIndex, ok := a.toolCalls[choice.Index]
			if !ok {
				byIndex = map[int]*apicompat.ChatToolCall{}
				a.toolCalls[choice.Index] = byIndex
			}
			if idx > a.maxToolCall[choice.Index] {
				a.maxToolCall[choice.Index] = idx
			}
			accTC, ok := byIndex[idx]
			if !ok {
				typ := tc.Type
				if typ == "" {
					typ = "function"
				}
				accTC = &apicompat.ChatToolCall{ID: tc.ID, Type: typ}
				byIndex[idx] = accTC
			}
			if tc.ID != "" && accTC.ID == "" {
				accTC.ID = tc.ID
			}
			if tc.Function.Name != "" && accTC.Function.Name == "" {
				accTC.Function.Name = tc.Function.Name
			}
			accTC.Function.Arguments += tc.Function.Arguments
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			acc.FinishReason = *choice.FinishReason
		}
	}
}

// Finish 收口为非流式响应（choices 按下标升序、tool_calls 按流序展开、
// 文本字段序列化回 ChatMessage.Content）。
func (a *workbuddyChunkAggregator) Finish() apicompat.ChatCompletionsResponse {
	encodeText := func(s string) json.RawMessage {
		if s == "" {
			return nil
		}
		raw, err := json.Marshal(s)
		if err != nil {
			return nil
		}
		return raw
	}
	for i := 0; i <= a.maxChoice; i++ {
		choice, ok := a.choices[i]
		if !ok {
			continue
		}
		choice.Message.Content = encodeText(a.contents[i].String())
		if r := a.reasonings[i].String(); r != "" {
			choice.Message.ReasoningContent = r
		}
		if r := a.refusals[i].String(); r != "" {
			choice.Message.Refusal = r
		}
		if byIndex := a.toolCalls[i]; len(byIndex) > 0 {
			// 展开 tool_calls（去 Index，非流式响应不带）。
			calls := make([]apicompat.ChatToolCall, 0, len(byIndex))
			for j := 0; j <= a.maxToolCall[i]; j++ {
				if tc, ok := byIndex[j]; ok {
					calls = append(calls, *tc)
				}
			}
			choice.Message.ToolCalls = calls
		}
		a.resp.Choices = append(a.resp.Choices, *choice)
	}
	if a.resp.ID == "" {
		a.resp.ID = "chatcmpl-workbuddy-" + workbuddy.NewMessageID()
	}
	if a.resp.Created == 0 {
		a.resp.Created = time.Now().Unix()
	}
	if len(a.resp.Choices) == 0 {
		a.resp.Choices = append(a.resp.Choices, apicompat.ChatChoice{
			Index:        0,
			Message:      apicompat.ChatMessage{Role: "assistant"},
			FinishReason: "stop",
		})
	}
	return a.resp
}

// workbuddyUsageFromChat apicompat.ChatUsage → 网关计费用量。
func workbuddyUsageFromChat(u apicompat.ChatUsage) OpenAIUsage {
	out := OpenAIUsage{
		InputTokens:  u.PromptTokens,
		OutputTokens: u.CompletionTokens,
	}
	if u.PromptTokensDetails != nil {
		out.CacheReadInputTokens = u.PromptTokensDetails.CachedTokens
	}
	return out
}

// wrapWorkbuddyChatResponse 上游响应形态归一（sendCCUpstreamRequest 出口调用）：
// workbuddy 上游恒以 SSE 回流（拒绝非流式）。调用方期望流式（stream=true）时本就是
// 标准 OpenAI SSE，直接透传；期望非流式（stream=false）时本地聚合为 chat.completion
// JSON 并替换 resp.Body，使三条 raw CC 路径（CC / Responses / Anthropic 入站）的既有
// buffer 处理器无需平台特判。usage 已含在聚合 JSON（PrepareChatBody 注入的
// include_usage 让末帧携带 usage），调用方按非流式体提取即可。
func (s *OpenAIGatewayService) wrapWorkbuddyChatResponse(resp *http.Response, stream bool, model string) error {
	if stream || resp == nil || resp.Body == nil || resp.StatusCode >= 400 {
		return nil
	}
	agg := newWorkbuddyChunkAggregator(model)
	scan := s.scanCCStream(nil, resp, nil, model, "openai chat workbuddy aggregate", resp.Header.Get("x-request-id"), time.Now(), true, nil, agg.Observe)
	if scan.Err != nil {
		return fmt.Errorf("workbuddy aggregate stream read: %w", scan.Err)
	}
	if !scan.Terminal.Terminated() {
		if scan.Terminal.wbGuard != nil {
			if reason := scan.Terminal.wbGuard.failureReason(); reason != "" {
				return fmt.Errorf("%w: %s", ErrOpenAIUpstreamStreamTruncated, reason)
			}
		}
		return ErrOpenAIUpstreamStreamTruncated
	}
	if !scan.Terminal.sawDone {
		logCCStreamMissingDoneSentinel("openai chat workbuddy aggregate", resp.Header.Get("x-request-id"))
	}
	raw, err := json.Marshal(agg.Finish())
	if err != nil {
		return fmt.Errorf("workbuddy aggregate marshal: %w", err)
	}
	// 二开：apicompat.ChatUsage 无 credits 字段，聚合 JSON 会丢掉 usage.credit；
	// 用 scanCCStream 原始提取值回填，供 RecordUsage 记录账号今日积分消耗。
	if scan.Usage.Credits > 0 {
		if patched, serr := sjson.SetBytes(raw, "usage.credit", scan.Usage.Credits); serr == nil {
			raw = patched
		}
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	resp.ContentLength = int64(len(raw))
	resp.Header.Set("Content-Type", "application/json")
	return nil
}

// ---------------------------------------------------------------------------
// 上游错误 → 账号状态映射。
// ---------------------------------------------------------------------------

// workbuddyModelParamInvalidRetryWait 11133 偶发参数拒绝的同号重试等待（panel 075bff3
// paramInvalidRetryWait；测试可临时调小）。11153 修复重试不额外等待。
var workbuddyModelParamInvalidRetryWait = 500 * time.Millisecond

// resendWorkbuddyAdvisoryBlocks 同账号同 body 重发 WorkBuddy 可同号抢救的 400：
//   - 11-128「建议重发」拦截：最多 workbuddyAdvisoryResendMax 次（400ms/800ms 退避）；
//   - 11133 model_param_invalid 偶发拒绝：最多 1 次，等 500ms 后原 prepared body/头重发
//     （panel 075bff3，钉死同号保住前缀缓存）；
//   - 11153「must end with a user message」：最多 1 次，在尾部 tool 与连续 user 之间插入
//     {"role":"assistant","content":""} 后重发（panel 963af34 ReplyAfterTools）；形态不符
//     （ok=false，如 assistant prefill 结尾）不重发，直接按请求级 400 透传。
//
// 三类重试各自独立计数、总次数有界（默认最多 2+1+1=4 次），均钉死同一账号、复用原请求头与
// 凭据。未重试或重试仍 400 时完整恢复 resp.Body，交由下游既有 400 请求级 fail-fast 透传，
// 不罚号、不解粘性、不占轮转槽位。
func (s *OpenAIGatewayService) resendWorkbuddyAdvisoryBlocks(
	ctx context.Context,
	req *http.Request,
	proxyURL string,
	account *Account,
	body []byte,
	resp *http.Response,
	err error,
) (*http.Response, error) {
	readAndRestore := func(r *http.Response) []byte {
		if r == nil || r.Body == nil {
			return nil
		}
		raw, rerr := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		if rerr != nil {
			return nil
		}
		return raw
	}
	resend := func(sendBody []byte) {
		retryReq := req.Clone(req.Context())
		retryReq.Body = io.NopCloser(bytes.NewReader(sendBody))
		retryReq.ContentLength = int64(len(sendBody))
		retryReq.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(sendBody)), nil
		}
		resp, err = s.doOpenAIUpstream(retryReq, proxyURL, account)
	}

	for attempt := 0; attempt < workbuddyAdvisoryResendMax && err == nil && resp != nil && resp.StatusCode == http.StatusBadRequest; attempt++ {
		raw := readAndRestore(resp)
		if !workbuddy.IsAdvisoryBlock(string(raw)) {
			break
		}
		delay := workbuddyAdvisoryResendBase * time.Duration(attempt+1)
		slog.Warn("workbuddy advisory block (11-128), resending same body on same account",
			"account_id", account.ID, "attempt", attempt+1, "max", workbuddyAdvisoryResendMax, "delay", delay)
		if serr := sleepWithContext(ctx, delay); serr != nil {
			return resp, nil
		}
		resend(body)
	}
	if err != nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
		return resp, err
	}

	// 11133 model_param_invalid 偶发同号重试一次（body 快照即本次实际发出的 JSON）。
	sentBody := body
	raw := readAndRestore(resp)
	if workbuddy.IsModelParamInvalid(string(raw)) {
		delay := workbuddyModelParamInvalidRetryWait
		slog.Warn("workbuddy 11133 model_param_invalid, retrying once on same account after backoff",
			"account_id", account.ID, "delay", delay)
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return resp, nil
			}
		}
		resend(sentBody)
		if err != nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
			return resp, err
		}
		raw = readAndRestore(resp)
	}

	// 11153 工具结果后紧跟 user：插入空 assistant 修复后同号重试一次（每请求只做一次）。
	if workbuddy.IsAfterToolsRefused(string(raw)) {
		if fixed, ok := workbuddy.ReplyAfterTools(sentBody); ok {
			slog.Warn("workbuddy 11153 after-tools refused, inserting empty assistant and retrying once on same account",
				"account_id", account.ID)
			resend(fixed)
		} else {
			slog.Warn("workbuddy 11153 after-tools refused with unfixable message shape, pass through 400 without rotate",
				"account_id", account.ID)
		}
	}
	return resp, err
}

// normalizeWorkbuddyEmptyChoicesSSELine 给带 `choices: []` 的纯 usage 帧补一个
// 空 delta choice（不带 finish_reason），避免严格客户端判「no choices in chunk」。
// 仅处理 choices 键存在且为空数组的数据行，其余行逐字节原样返回。
func normalizeWorkbuddyEmptyChoicesSSELine(line string) string {
	payload, ok := extractOpenAISSEDataLine(line)
	if !ok {
		return line
	}
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "[DONE]" || !strings.Contains(trimmed, `"choices"`) {
		return line
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) != nil {
		return line
	}
	rawChoices, has := obj["choices"]
	if !has {
		return line
	}
	choices, _ := rawChoices.([]any)
	if len(choices) > 0 {
		return line
	}
	obj["choices"] = []any{map[string]any{"index": 0, "delta": map[string]any{}}}
	out, err := json.Marshal(obj)
	if err != nil {
		return line
	}
	return "data: " + string(out)
}

// handleWorkbuddyUpstreamError 处理 workbuddy 平台的 >=400 上游响应。
// 返回 (handled, failoverErr)：handled=false 表示该类别未接管，调用方继续走
// 既有通用 failover 链（5xx / not_found / WAF / 内容策略 / 参数错误等）；
// handled=true 且 failoverErr=nil 表示不换号、按上游原文透传给客户端
// （11102 模型封禁 / 11140 UA 风控）。
func (s *OpenAIGatewayService) handleWorkbuddyUpstreamError(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	resp *http.Response,
	respBody []byte,
	upstreamMsg string,
	upstreamModel string,
) (bool, *UpstreamFailoverError) {
	if resp != nil && resp.StatusCode == http.StatusBadRequest && workbuddy.IsAdvisoryBlock(string(respBody)) {
		// 同号同 body 重发预算耗尽仍是「建议重发」拦截：请求/渠道级反滥用暂停，
		// 不冷却、不换号、不喂连败，直接 400 带提示回客户端。
		hint := "upstream channel check rejected this request (11-128) even after automatic resends; retry the turn — switching accounts will not help"
		msg := strings.TrimSpace(upstreamMsg)
		if msg == "" {
			msg = "upstream blocked the request (channel verification, 11-128)"
		}
		msg = msg + " — " + hint
		if raw, merr := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": msg,
				"type":    "invalid_request_error",
				"code":    "channel_verification_blocked",
			},
		}); merr == nil {
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			resp.ContentLength = int64(len(raw))
			resp.Header.Set("Content-Type", "application/json")
		}
		slog.Warn("workbuddy advisory block exhausted resends (no punishment, no rotate)",
			"account_id", account.ID, "status", resp.StatusCode, "message", upstreamMsg)
		return true, nil
	}
	kind := workbuddy.ClassifyError(resp.StatusCode, respBody)
	return s.applyWorkbuddyUpstreamErrorKind(ctx, c, account, kind, resp, respBody, upstreamMsg, upstreamModel)
}

// applyWorkbuddyUpstreamErrorKind 按已判定的 Kind 执行账号处置（处置语义与
// handleWorkbuddyUpstreamError 完全一致——后者是 chat 路径的「收包后分类再处置」
// 便捷入口）。搜索路径复用本函数：pkg Search 收包时已用**完整 body** 分过类，
// 若再走 handleWorkbuddyUpstreamError 会拿截断后的 RawBody 重分一次，存在
// 标记被截断导致 Kind 漂移的边缘风险；直接传 Kind 消除该风险，不引入第二套处置。
func (s *OpenAIGatewayService) applyWorkbuddyUpstreamErrorKind(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	kind workbuddy.ErrorKind,
	resp *http.Response,
	respBody []byte,
	upstreamMsg string,
	upstreamModel string,
) (bool, *UpstreamFailoverError) {
	body := string(respBody)

	appendFailover := func(kindLabel string) {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "failover",
			Message:            fmt.Sprintf("workbuddy %s: %s", kindLabel, upstreamMsg),
		})
	}

	switch {
	case workbuddy.IsBareServer500(resp.StatusCode, respBody):
		// B2（panel 3cd9f52）：无业务码裸 HTTP 500 是网关/会话侧瞬时故障，不是账号的错。
		// 只返回换号用 UpstreamFailoverError（shouldDisable=false、同号重试=false），
		// 不调用 handleOpenAIAccountUpstreamError / rateLimitService，不冷却、不喂连败。
		slog.Warn("workbuddy bare HTTP 500 without business code (rotate only, no account penalty)",
			"account_id", account.ID, "message", upstreamMsg)
		appendFailover("bare_500")
		return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, false)

	case resp.StatusCode == http.StatusBadRequest && (workbuddy.IsModelParamInvalid(body) || workbuddy.IsAfterToolsRefused(body)):
		// W4 兜底：同号抢救已尽力（11133 重试仍 400 / 11153 修复后仍 400 / 11153 形态不符
		// 无法修复）。请求级确定性拒绝与账号健康无关：不罚号、不冷却、不轮转全池，
		// 原样 400 透传给客户端（与 KindBadParams 同口径）。
		slog.Warn("workbuddy param/after-tools 400 after rescue budget (no punishment, no rotate)",
			"account_id", account.ID, "message", upstreamMsg)
		return true, nil

	case kind == workbuddy.KindHardCredit:
		// 402 / 14018+429 积分耗尽：快照清零 + status=error（wb_no_credit）+
		// 不可调度；checkin/balance 成功后自动恢复。
		ZeroWorkbuddyQuotaExtra(ctx, s.accountRepo, account.ID)
		if err := s.accountRepo.SetError(ctx, account.ID, WorkbuddyNoCreditReason); err != nil {
			slog.Warn("workbuddy set no-credit error failed", "account_id", account.ID, "error", err)
		} else {
			account.Status = StatusError
			account.ErrorMessage = WorkbuddyNoCreditReason
			account.Schedulable = false
		}
		appendFailover("hard_credit")
		return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, true, false)

	case kind == workbuddy.KindSoftRate:
		resetAt := workbuddyRateLimitResetAt(resp.Header, body)
		// 软限流只冷却当前 (账号,模型)，避免 6004、11140 等模型限流连带锁住
		// 账号的其他模型；搜索等没有模型维度的路径才回落账号级冷却。
		if strings.TrimSpace(upstreamModel) != "" {
			reason := "wb soft rate limit"
			if workbuddy.IsModelRateLimit(body) {
				reason = "wb model rate limit (6004)"
			}
			if err := s.accountRepo.SetModelRateLimit(ctx, account.ID, upstreamModel, resetAt, reason); err != nil {
				slog.Warn("workbuddy set model rate limit failed", "account_id", account.ID, "model", upstreamModel, "error", err)
			}
		} else if err := s.accountRepo.SetRateLimited(ctx, account.ID, resetAt); err != nil {
			slog.Warn("workbuddy set rate limit failed", "account_id", account.ID, "error", err)
		}
		appendFailover("soft_rate")
		return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, false)

	case kind == workbuddy.KindSessionDead:
		// 12153 session dead：连续 3 次容忍计数后才罚号；前两次仅本次 failover 换号。
		strikes := bumpWorkbuddySessionStrikes(ctx, s.accountRepo, account)
		if strikes >= workbuddySessionStrikeLimit {
			if err := s.accountRepo.SetError(ctx, account.ID, "wb_session_dead"); err != nil {
				slog.Warn("workbuddy set session-dead error failed", "account_id", account.ID, "error", err)
			}
			appendFailover("session_dead_persist")
			return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, true, false)
		}
		slog.Warn("workbuddy session dead tolerated", "account_id", account.ID, "strikes", strikes)
		appendFailover("session_dead")
		return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, false)

	case kind == workbuddy.KindModelBlocked:
		if workbuddy.ModelBlockReasonFor(body) == "11158" {
			// 11158「该账号类型无权使用该模型」：(账号,模型) 级确定性拒绝——账号整体
			// 健康，换有权限的账号仍可能成功。写模型级限流锁（24h，账号类型权限不会
			// 自发变化）后换号轮转；全池同错时 failover 耗尽按上游 400 原文透传，
			// 等价于源项目「全域无权限 → model_unavailable」的客户端可见语义。
			// 移植自 workbuddy2api-panel 6ee5491。
			if err := s.accountRepo.SetModelRateLimit(ctx, account.ID, upstreamModel, time.Now().Add(24*time.Hour), "11158 model not allowed for account type"); err != nil {
				slog.Warn("workbuddy set model forbidden lock failed", "account_id", account.ID, "model", upstreamModel, "error", err)
			}
			appendFailover("model_forbidden")
			return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, false)
		}
		// 11102 该后端无此模型：不罚账号；向客户端返回模型不可用（不换号）。
		return true, nil

	case kind == workbuddy.KindBadParams:
		// 请求级确定性错误（11101 请求体畸形 / 11151 空 text 段 / 11152 工具名不合规）：
		// 同 body 换任何账号结果不变。不罚号、不轮转，400 原文透传让客户端改请求
		//（panel 733942a / f987bac：落到通用链会逐号白打 + 喂连败，末端 503 把
		//「改 schema」报成「账号都挂了」）。
		slog.Warn("workbuddy bad params (request-level, no punishment, no rotate)", "account_id", account.ID, "status", resp.StatusCode, "message", upstreamMsg)
		return true, nil

	case kind == workbuddy.KindChannelRefused:
		// 11-128 通道校验失败（上游判定请求可能不是官方客户端发出）：账号本身健康——
		// 官方客户端可正常使用同一账号，这不是账号级故障。不罚账号（无冷却/禁用/错误
		// 计数），本次换号轮转继续（换号不改通道指纹，全池同错时按上游原文透传给客户
		// 端，提示排查客户端指纹）。移植自 workbuddy2api-panel 7a8b7a7：此前按裸
		// "request illegal" 文案误判成账号封禁，会把健康账号打下线。
		slog.Warn("workbuddy channel refused (no punishment, rotate)", "account_id", account.ID, "status", resp.StatusCode, "message", upstreamMsg)
		appendFailover("channel_refused")
		return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, false)

	case kind == workbuddy.KindUpstreamBusy:
		// 6020 排队、6021 满载、11134 供应商过载和网关频控都与账号健康无关。
		// 不罚号、不轮转，合成 503 让客户端退避，body 保留上游原文及 requestId。
		if resp.Header == nil {
			resp.Header = http.Header{}
		}
		slog.Warn("workbuddy upstream busy (queue/provider overload, no punishment, no rotate)", "account_id", account.ID, "message", upstreamMsg)
		appendFailover("upstream_busy")
		resp.StatusCode = http.StatusServiceUnavailable
		// 上游若给了等待口径（11134 的 retry_policy.retry_after / 6020-6021 的
		// data.retry_after），透出 Retry-After 让客户端按上游节奏退避；已有头优先。
		if resp.Header.Get("Retry-After") == "" {
			if d, ok := workbuddy.ParseRetryAfter(resp.Header); ok {
				resp.Header.Set("Retry-After", strconv.Itoa(int(d.Seconds())))
			} else if d, ok := workbuddy.ParseBodyRetryAfter(respBody); ok {
				resp.Header.Set("Retry-After", strconv.Itoa(int(d.Seconds())))
			}
		}
		return true, nil

	case kind == workbuddy.KindAccountFault:
		if workbuddy.IsAccountRestricted(body) {
			// 11140 request illegal 账号被上游限制（异常行为/风控）：重登无效，只能在
			// WorkBuddy 官方渠道申诉解除。置 error 停调度（防继续送死刷风控），本次
			// 换号轮转。与 11140 的模型级限流变体（"rate-limiting" 文案 → KindSoftRate）
			// 和 11-128 通道拒绝（→ KindChannelRefused）的分流见 pkg/workbuddy/errors.go。
			// 移植自 workbuddy2api-panel 7a8b7a7。
			if err := s.accountRepo.SetError(ctx, account.ID, "wb_restricted: account restricted by upstream (11140 request illegal); appeal in WorkBuddy to lift the restriction"); err != nil {
				slog.Warn("workbuddy set restricted error failed", "account_id", account.ID, "error", err)
			} else {
				account.Status = StatusError
				account.ErrorMessage = "wb_restricted"
				account.Schedulable = false
			}
			appendFailover("account_restricted")
			return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, true, false)
		}
		// 14017 试用未激活等其余账号级故障：透传原文 + 告警，不计 strike。
		slog.Warn("workbuddy account fault (pass-through)", "account_id", account.ID, "status", resp.StatusCode, "message", upstreamMsg)
		return true, nil

	case kind == workbuddy.KindWafBlock:
		// 403 无业务信封（APISIX WAF 拦截页/空体/纯文本）：链路或出口 IP 的频控
		// 信号，不是账号凭据失效。必须在此接管——回落通用链会走 handleOpenAI403
		// 的计数升级路径，而 WAF 形态多为空体/纯文本（不享 HTML 豁免），三次即
		// SetError 永久禁号；且 403 在 failover 状态集里会逐账号重放，一个坏出口
		// 足以把整组账号打下线。处置对齐源项目 wafCooldownBase：账号软冷却
		//（优先 Retry-After 头，缺失 60s 基数，封顶 2h），本次换号、到期自愈。
		resetAt := workbuddyWafCooldown(resp.Header)
		if err := s.accountRepo.SetRateLimited(ctx, account.ID, resetAt); err != nil {
			slog.Warn("workbuddy set waf cooldown failed", "account_id", account.ID, "error", err)
		}
		appendFailover("waf_block")
		return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, false)

	case kind == workbuddy.KindClient && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden):
		// hub #440/#691 401 判定收紧：只有「JSON 业务体」或「带网关
		// WWW-Authenticate」的 401 才是真凭证失效；中间层代理页/拦截页的 HTML 401
		//（无 WWW-Authenticate、非 JSON 体）不触发刷新、不罚号、按上游原文透传
		//——否则中间层一抽风就把好号标成 token 过期停用。
		if resp.StatusCode == http.StatusUnauthorized && !workbuddyRealCredentialFailure(resp.Header, body) {
			slog.Warn("workbuddy 401 without credential evidence (interstitial, pass-through)",
				"account_id", account.ID, "message", upstreamMsg)
			return true, nil
		}
		// 401/403 token 失效：仅对实际发送了账号凭据的请求触发强刷。
		// 本次仍换号（新 token 下次请求生效）。
		if resp.Request != nil {
			attempt, _ := resp.Request.Context().Value(workbuddyRefreshAttemptKey{}).(*Account)
			s.triggerWorkbuddyRequestPathRefresh(ctx, attempt)
		}
		appendFailover("auth_retry")
		return true, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, false)

	default:
		return false, nil
	}
}

// workbuddyRateLimitResetAt 限流冷却截止时刻：上游明示重置时间优先（body 的
// 「将在 … 重置」/ Retry-After 头），否则本地兜底 10min；有线索时封顶 2h。
func workbuddyRateLimitResetAt(header http.Header, body string) time.Time {
	now := time.Now()
	if reset, ok := workbuddy.ParseRateReset(body); ok && reset.After(now) {
		if reset.Before(now.Add(workbuddyRateLimitCooldownCap)) {
			return reset
		}
		return now.Add(workbuddyRateLimitCooldownCap)
	}
	if d, ok := workbuddy.ParseRetryAfter(header); ok {
		return now.Add(d)
	}
	return now.Add(workbuddyRateLimitFallbackCooldown)
}

// workbuddyWafCooldown WAF 403 的账号软冷却截止时刻：优先 Retry-After 头
// （复用 ParseRetryAfter 的纯数字解析与 2h 上限），缺失按 wafCooldownBase
// （对齐源项目 workbuddy2api-panel 的 60s 基数）。不罚号，到期自愈。
func workbuddyWafCooldown(header http.Header) time.Time {
	if d, ok := workbuddy.ParseRetryAfter(header); ok && d > 0 {
		return time.Now().Add(d)
	}
	return time.Now().Add(workbuddyWafCooldownBase)
}

// workbuddyRealCredentialFailure 判定 401 是否为真凭证失效（hub #440/#691）：
// 网关的真失效带 WWW-Authenticate 或 JSON 业务信封体；中间层代理页/拦截页是
// HTML/纯文本且无 WWW-Authenticate。空 body 不算证据（交由 TokenRefresher 的
// 到期前刷新兜底），语义与 hub「只有 JSON 凭证失效才走重新登录引导」一致。
func workbuddyRealCredentialFailure(header http.Header, body string) bool {
	if strings.TrimSpace(header.Get("Www-Authenticate")) != "" {
		return true
	}
	trimmed := strings.TrimSpace(body)
	return strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")
}

// clearWorkbuddySessionStrikes 成功路径清零 session dead 容忍计数（hub #630
// note_success：真实请求成功即证明凭据/会话健康，误计的容忍数立即归零，
// 与 workbuddy_oauth_service 刷新成功清零同口径）。
func clearWorkbuddySessionStrikes(ctx context.Context, repo AccountRepository, account *Account) {
	if repo == nil || account == nil || account.Extra == nil {
		return
	}
	if _, has := account.Extra[workbuddySessionStrikesExtraKey]; !has {
		return
	}
	if err := repo.UpdateExtra(ctx, account.ID, map[string]any{workbuddySessionStrikesExtraKey: 0}); err != nil {
		slog.Warn("workbuddy clear session strikes failed", "account_id", account.ID, "error", err)
		return
	}
	account.Extra[workbuddySessionStrikesExtraKey] = 0
}

// bumpWorkbuddySessionStrikes 递增并持久化 session dead 容忍计数。
func bumpWorkbuddySessionStrikes(ctx context.Context, repo AccountRepository, account *Account) int {
	current := 0
	if account != nil && account.Extra != nil {
		switch v := account.Extra[workbuddySessionStrikesExtraKey].(type) {
		case float64:
			current = int(v)
		case int:
			current = v
		case int64:
			current = int(v)
		}
	}
	current++
	if repo != nil && account != nil {
		if err := repo.UpdateExtra(ctx, account.ID, map[string]any{workbuddySessionStrikesExtraKey: current}); err != nil {
			slog.Warn("workbuddy persist session strikes failed", "account_id", account.ID, "error", err)
		}
		if account.Extra == nil {
			account.Extra = map[string]any{}
		}
		account.Extra[workbuddySessionStrikesExtraKey] = current
	}
	return current
}

type workbuddyRefreshAttemptKey struct{}

// Bind only the account whose stored bearer and configured proxy were used by
// this request; operator Authorization overrides must not trigger a rotation.
func workbuddyRefreshAttemptSnapshot(account *Account, authorization, proxyURL string) *Account {
	if account == nil || account.Platform != PlatformWorkbuddy || account.Type != AccountTypeOAuth ||
		(account.ProxyID == nil && proxyURL != "") ||
		(account.ProxyID != nil && (account.Proxy == nil || account.Proxy.ID != *account.ProxyID || proxyURL != account.Proxy.URL())) {
		return nil
	}
	access := strings.TrimSpace(account.GetCredential("access_token"))
	if access == "" || authorization != "Bearer "+access {
		return nil
	}
	return snapshotOAuthRefreshAccount(account)
}

func bindWorkbuddyRefreshAttempt(resp *http.Response, originalRequest *http.Request, snapshot *Account) {
	if resp.Request != nil && resp.Request.Header.Get("Authorization") != originalRequest.Header.Get("Authorization") {
		return // A redirect may have stripped the account bearer.
	}
	request := resp.Request
	if request == nil {
		request = originalRequest
	}
	resp.Request = request.WithContext(context.WithValue(request.Context(), workbuddyRefreshAttemptKey{}, snapshot))
}

// triggerWorkbuddyRequestPathRefresh uses the shared, conditional refresh path.
func (s *OpenAIGatewayService) triggerWorkbuddyRequestPathRefresh(ctx context.Context, attempt *Account) {
	svc := workbuddyRequestPathRefresher.Load()
	if svc == nil || attempt == nil {
		return
	}
	go func() {
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := svc.RefreshAccountToken(withOAuthRefreshRequestPath(refreshCtx), attempt); err != nil {
			slog.Warn("workbuddy request-path refresh failed", "account_id", attempt.ID, "reason", infraerrors.Reason(err))
		}
	}()
}

// testWorkbuddyAccountConnection 经真实转发路径测试 workbuddy 账号连接：复用
// sendCCUpstreamRequest 的 workbuddy 分叉（realm 端点 /v2/chat/completions + 官方
// 桌面端头族 + 体归一化；上游 SSE 为 OpenAI 形态直接透传），交既有测试流解析。
// （此前的通用 CN 供应商通道会拼 {base}/v1/chat/completions 并要求 api_key，
// 对 workbuddy 私有端点双双失效。）
func (s *AccountTestService) testWorkbuddyAccountConnection(c *gin.Context, account *Account, modelID string, prompt string) error {
	ctx := c.Request.Context()
	testModelID := strings.TrimSpace(modelID)
	if testModelID == "" {
		testModelID = DefaultWorkbuddyTestModel
	}
	testModelID = account.GetMappedModel(testModelID)

	creds, err := parseWorkbuddyCredentials(account)
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	targetURL, err := s.openaiGatewayService.rawChatCompletionsURL(account)
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.Flush()

	payload := createOpenAIChatCompletionsTestPayload(testModelID, prompt)
	payloadBytes, _ := json.Marshal(payload)
	s.sendEvent(c, TestEvent{Type: "test_start", Model: testModelID})
	s.sendEvent(c, TestEvent{Type: "status", Text: "正在通过 /v2/chat/completions 测试连接"})

	resp, err := s.openaiGatewayService.sendCCUpstreamRequest(ctx, c, account, targetURL, payloadBytes, true, creds.AccessToken, "", "")
	if err != nil {
		return s.sendErrorAndEnd(c, fmt.Sprintf("workbuddy chat API request failed: %s", err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == http.StatusUnauthorized && s.accountRepo != nil {
			_ = s.accountRepo.SetError(ctx, account.ID, fmt.Sprintf("workbuddy chat authentication failed (401): %s", string(body)))
		}
		return s.sendErrorAndEnd(c, fmt.Sprintf("workbuddy chat API returned %d: %s", resp.StatusCode, string(body)))
	}
	// 分叉内上游 SSE 即 OpenAI 形态（流式透传），直接复用既有测试流解析。
	return s.processOpenAIChatCompletionsStream(c, resp.Body)
}
