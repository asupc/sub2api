package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/trae"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// 本文件是 raw Chat Completions 传输漏斗的 trae 平台分叉（协议实现见
// internal/pkg/trae）。trae 账号 credentials 强制 api_protocol=adaptive，任意
// 入站协议（/v1/chat/completions、/v1/responses、/v1/messages）都经
// resolveUpstreamProtocol 收敛到 chat_completions，再由 sendCCUpstreamRequest
// 里的平台分叉接管真实上游：
//
//   - URL：变体端点表的 AgentHost + /api/agent/v3/llm_utils_chat（traeChatURL）；
//   - 请求体：pkg/trae.PrepareLLMChatBody 改写（content 数组化 / tools 参数字符串化 /
//     固定字段覆写，上游恒为流式）；
//   - 请求头：删净默认 Bearer 头后注入 Cloud-IDE-JWT 头族（applyTraeChatHeaders）；
//   - 响应：流式用 StreamConvert 包装为 OpenAI SSE 透传给既有中继；非流式在本地
//     Aggregate 成单个 chat.completion（上游不支持非流式）。流内 error 事件按
//     classifyTraeUpstreamFailure 映射为合成 HTTP 状态，交既有 failover / 账号
//     状态链处理。

// traeAccountCredentials 从账号 credentials 解析 trae 契约字段并补齐身份标识。
func traeAccountCredentials(account *Account) (*trae.Credentials, error) {
	if account == nil {
		return nil, errors.New("trae account is nil")
	}
	if account.Platform != PlatformTrae {
		return nil, fmt.Errorf("account %d is not a trae account", account.ID)
	}
	creds, err := trae.ParseCredentials(map[string]string{
		"jwt":                account.GetCredential("jwt"),
		"refresh_token":      account.GetCredential("refresh_token"),
		"expires_at":         account.GetCredential("expires_at"),
		"variant":            account.GetCredential("variant"),
		"uid":                account.GetCredential("uid"),
		"device_id":          account.GetCredential("device_id"),
		"machine_id":         account.GetCredential("machine_id"),
		"device_private_key": account.GetCredential("device_private_key"),
	})
	if err != nil {
		return nil, err
	}
	creds.JWT = trae.NormalizeJWT(creds.JWT)
	creds.EnsureIdentity()
	return creds, nil
}

// traeChatURL 解析 trae 账号的对话上游端点：按 variant 的区域端点表取
// AgentHost（mchost 域），拼 llm_utils_chat 路径。base_url 不参与（端点由
// 产品线决定，运营不可配置错端点）。
func traeChatURL(account *Account) (string, error) {
	creds, err := traeAccountCredentials(account)
	if err != nil {
		return "", err
	}
	return creds.VariantOf().Endpoints().AgentHost + trae.LLMChatPath, nil
}

// applyTraeChatBody 把标准 OpenAI CC 请求体改写为 llm_utils_chat 请求体
// （pkg/trae.PrepareLLMChatBody：模型名映射、content/tools 形态、固定字段）。
func applyTraeChatBody(account *Account, body []byte) ([]byte, error) {
	creds, err := traeAccountCredentials(account)
	if err != nil {
		return nil, err
	}
	variant := creds.VariantOf()
	// Max Mode（issue #53 三版）：顺带确保官方模型目录新鲜（24h TTL、单飞、
	// 静默失败）——目录里的 max > dev 决定本次请求是否注入 is_max_mode。
	// 异步进行：目录未同步时本次按默认窗口出站（不猜数字），下批请求生效。
	if jwt := strings.TrimSpace(creds.JWT); jwt != "" {
		go trae.EnsureCatalog(context.Background(), nil, variant.Region(), jwt)
	}
	prepared := trae.PrepareLLMChatBody(body, variant, trae.DefaultModel, creds.UID, creds.DeviceID, creds.MachineID)
	return injectTraeReasoningEffortLevel(prepared, account), nil
}

// applyTraeChatHeaders 删净 sendCCUpstreamRequest 已设置的默认头（Bearer
// Authorization、白名单透传头、默认 UA）后注入 llm_utils_chat 对齐头族（源 d1284846
// send_llm_chat / buildTraeHeaders：三通道 JWT、stable_cn、Trae/<ver> UA、identity
// 编码与 71 字符 trace 链）。调用点位于账号级 header 覆写之前，运营覆写仍拥有最高优先级。
func applyTraeChatHeaders(header http.Header, account *Account) error {
	creds, err := traeAccountCredentials(account)
	if err != nil {
		return err
	}
	for key := range header {
		header.Del(key)
	}
	for key, value := range trae.LLMChatStaticHeaders() {
		header.Set(key, value)
	}
	header.Set("Content-Type", "application/json")
	// 上游只支持流式；stream:false 由 wrapTraeChatResponse 本地聚合。
	header.Set("Accept", "text/event-stream")
	header.Set("Accept-Encoding", "identity")
	ideVersion := trae.LLMChatIDEVersion()
	ideVersionCode := trae.LLMChatIDEVersionCode()
	header.Set("User-Agent", "Trae/"+ideVersion)
	header.Set("Authorization", trae.AuthorizationHeader(creds.JWT))
	header.Set("X-Ide-Token", creds.JWT)
	header.Set("X-Cloudide-Token", creds.JWT)
	header.Set("X-Uid", creds.UID)
	header.Set("X-App-Version-Code", ideVersionCode)
	header.Set("X-Ide-Version", ideVersion)
	header.Set("X-Ide-Version-Code", ideVersionCode)
	header.Set("App-Version", ideVersion)
	header.Set("X-Device-Id", creds.DeviceID)
	header.Set("X-Machine-Id", creds.MachineID)
	// trace_id 为 W3C 形态 "00-<32hex>-<32hex>-01"（71 字符）；源 x-custom-trace-id
	// 直接切前 16 字符（含 "00-" 前缀），不要改成纯 hex。
	traceID := "00-" + trae.RandomHex(16) + "-" + trae.RandomHex(16) + "-01"
	requestID := "req_" + trae.RandomHex(16)
	header.Set("X-Custom-Trace-Id", traceID[:16])
	header.Set("X-Flow-Traceparent", "04-"+traceID[3:35]+"-"+trae.RandomHex(16)+"-01")
	header.Set("X-Tt-Trace-Id", traceID)
	header.Set("X-Request-Id", requestID)
	header.Set("X-Trae-Request-Id", requestID)
	header.Set("X-Market-User-Id", creds.UID)
	return nil
}

// traeStreamBody 把管道读端包装为可 Close 的响应体：Close 取消读端，
// 让后台转换 goroutine 经写失败退出，不泄漏。
type traeStreamBody struct {
	reader        *io.PipeReader
	closeUpstream func()
}

func (b *traeStreamBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *traeStreamBody) Close() error {
	err := b.reader.Close()
	b.closeUpstream()
	return err
}

// wrapTraeChatResponse 把 trae 上游响应（恒为 SOLO 私有 SSE）转换为下游期望的
// 形态后替换 resp.Body，使既有 CC 中继（流式透传 / 非流式缓冲）无需感知 trae：
//
//   - 客户端要流式：Body 替换为 StreamConvert 管道（OpenAI SSE），转换在后台
//     goroutine 中进行；流内 error 事件转发给客户端的同时做账号级分类；
//   - 客户端要非流式：本地 Aggregate 成单个 chat.completion JSON；上游在流内
//     报错时按 classifyTraeUpstreamFailure 合成 HTTP 错误状态，交由调用方的
//     既有错误链（failover / 账号处置）统一处理。
//
// 两条路径的流内错误都经 handleTraeUpstreamStreamError 做账号级处置与 Ops 登记。
// c 可为 nil（测试/无 gin 上下文场景），此时只跳过 Ops 登记。
//
// model 为回显进响应体的模型名（取出站请求体的 model 字段）。
func (s *OpenAIGatewayService) wrapTraeChatResponse(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, clientStream bool, model string, declaresTools bool) error {
	if s == nil || account == nil || resp == nil || resp.Body == nil || resp.StatusCode >= 400 {
		return nil
	}
	chatID := "chatcmpl-" + trae.RandomHex(16)

	if clientStream {
		// 先取出原始上游 body：goroutine 若按引用读 resp.Body，会拿到下方替换后的
		// 管道自身（自读自写死锁）。
		upstreamBody := resp.Body
		var closeOnce sync.Once
		closeUpstream := func() { closeOnce.Do(func() { _ = upstreamBody.Close() }) }
		pipeReader, pipeWriter := io.Pipe()
		go func() {
			outcome := trae.StreamConvertWithOptions(upstreamBody, chatID, model, declaresTools, func(line string) error {
				_, err := pipeWriter.Write([]byte(line))
				return err
			})
			closeUpstream()
			if outcome.Error.IsToolSchemaRejection() {
				_ = pipeWriter.CloseWithError(traeToolSchemaRejection(outcome.Usage))
				return
			}
			if outcome.Error != nil {
				s.handleTraeUpstreamStreamError(ctx, c, account, outcome.Error)
			}
			_ = pipeWriter.Close()
		}()
		resp.Body = &traeStreamBody{reader: pipeReader, closeUpstream: closeUpstream}
		resp.Header.Set("Content-Type", "text/event-stream")
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		return nil
	}

	response, upstreamErr, usage := trae.AggregateWithOptions(resp.Body, chatID, model, declaresTools)
	if upstreamErr != nil && upstreamErr.Cause != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if upstreamErr.IsToolSchemaRejection() {
		return traeToolSchemaRejection(usage)
	}
	_ = resp.Body.Close()
	if upstreamErr != nil {
		// 非流式失败的账号级处置与 ops 记录走同一条流内错误通道（此前只把
		// 状态写回 resp，账号状态与错误看板都不会更新——exactly 线上"积分耗尽
		// 后继续被调度"的时间窗）。
		s.handleTraeUpstreamStreamError(ctx, c, account, upstreamErr)
		status := http.StatusBadGateway
		if upstreamErr.Cause == nil {
			status = classifyTraeUpstreamFailure(upstreamErr.Code, upstreamErr.Message)
		}
		errBody, _ := json.Marshal(trae.ErrorBody(strconv.FormatInt(upstreamErr.Code, 10), upstreamErr.Message))
		resp.StatusCode = status
		resp.Status = fmt.Sprintf("%d %s", status, http.StatusText(status))
		resp.Body = io.NopCloser(bytes.NewReader(errBody))
		resp.Header.Set("Content-Type", "application/json")
		resp.Header.Del("Content-Length")
		resp.ContentLength = int64(len(errBody))
		return nil
	}
	payload, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("marshal trae aggregated response: %w", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(payload))
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Del("Content-Length")
	resp.ContentLength = int64(len(payload))
	return nil
}

func traeToolSchemaRejection(usage trae.TokenUsage) *CCPlatformError {
	err := &CCPlatformError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "trae_upstream_4027",
		Message: "Tool function parameters must be a JSON Schema of type object.", RequestScoped: true}
	if usage.IsMeaningful() {
		wire, _ := json.Marshal(map[string]any{"usage": usage.ToOpenAI()})
		err.usage = extractCCStreamUsage(string(wire))
	}
	return err
}

func traeToolSchemaRejectionFromHTTP(body []byte) *CCPlatformError {
	if !gjson.ValidBytes(body) {
		return nil
	}
	for _, path := range []string{"code", "error.code"} {
		if gjson.GetBytes(body, path).String() == "4027" {
			return traeToolSchemaRejection(trae.TokenUsage{})
		}
	}
	return nil
}

// traeErrKind 上游错误治理类别（对齐 trae-workbuddy-switch pool.rs classify_solo/classify_http）。
type traeErrKind int

const (
	traeErrNone traeErrKind = iota
	traeErrSessionDead
	traeErrAuthExpired
	traeErrAuthRejected
	traeErrToolHistory
	traeErrPlanLimit
	traeErrPlanLimitModel
	traeErrBadRequest
	traeErrSoftRate
	traeErrNotFound
	traeErrClient
	traeErrServer
	traeErrBusiness
	// traeErrAccessRejected 端点级拒绝（403 access_rejected / code 4011，issue #347）：
	// 账号本身没坏，不冷却、不罚号、不永久禁用；对外 403 permission_error 不可重试。
	traeErrAccessRejected
)

// 会话作废标记（与 WorkBuddy 共用同一常量来源）；命中即 SessionDead（永久）。
var traeSessionDeadMarkers = []string{"Offline user session not found", "12153"}

func containsTraeSessionDeadMarker(text string) bool {
	for _, marker := range traeSessionDeadMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

var traeAccessRejectedCodeRe = regexp.MustCompile(`"code"\s*:\s*4011`)

// isTraeAccessRejected 端点级拒绝判据（源 pool.rs is_access_rejected：小写包含
// access_rejected 或 "code":4011；额外兼容 JSON 冒号后空白）。
func isTraeAccessRejected(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "access_rejected") || traeAccessRejectedCodeRe.MatchString(lower)
}

// classifyTraeErrKind 按 SOLO 业务码 + 文案分类（pool.rs classify_solo 同序）。
func classifyTraeErrKind(code int64, message string) traeErrKind {
	if containsTraeSessionDeadMarker(message) {
		return traeErrSessionDead
	}
	if code == 4011 || isTraeAccessRejected(message) {
		return traeErrAccessRejected
	}
	lower := strings.ToLower(message)
	if code == 1001 || code == 20101 || strings.Contains(lower, "token expired") ||
		strings.Contains(lower, "session expired") {
		return traeErrAuthExpired
	}
	if code == 11148 || strings.Contains(lower, "tool history") ||
		strings.Contains(lower, "tool_history") || strings.Contains(lower, "tool result not found") {
		return traeErrToolHistory
	}
	if code == 1005 || strings.Contains(lower, "plan") {
		return traeErrPlanLimit
	}
	if code == 4001 || strings.Contains(lower, "model config is empty") {
		return traeErrNone
	}
	if code == 4027 || strings.Contains(lower, "must be a json schema") ||
		strings.Contains(lower, "tool call failed") {
		return traeErrBadRequest
	}
	if code == 4008 || strings.Contains(lower, "quota") ||
		strings.Contains(lower, "exceeded") || strings.Contains(lower, "rate") {
		return traeErrSoftRate
	}
	switch {
	case code == 20403 || code == 40036 || strings.Contains(lower, "device not match"):
		return traeErrAuthRejected
	case code == 4023 || strings.Contains(lower, "model is unknown") || strings.Contains(lower, "param is invalid"):
		return traeErrClient
	case code == 401 || code == 403:
		return traeErrAuthRejected
	case code == 429:
		return traeErrSoftRate
	case code == 404:
		return traeErrNotFound
	case code >= 400 && code < 500:
		return traeErrClient
	case code >= 500 && code < 600:
		return traeErrServer
	case code == 0:
		return traeErrNone
	default:
		return traeErrBusiness
	}
}

// classifyTraeHTTPErrKind 按 HTTP 状态 + 响应体分类（pool.rs classify_http）。
func classifyTraeHTTPErrKind(status int, body string) traeErrKind {
	if containsTraeSessionDeadMarker(body) {
		return traeErrSessionDead
	}
	if status == http.StatusForbidden && isTraeAccessRejected(body) {
		return traeErrAccessRejected
	}
	switch {
	case status == 401 || status == 403:
		return traeErrAuthRejected
	case status == 429:
		return traeErrSoftRate
	case status == 404:
		return traeErrNotFound
	case status >= 500:
		return traeErrServer
	case status >= 400:
		return traeErrClient
	default:
		return traeErrNone
	}
}

// traeKindStatus 把治理类别映射为对外 HTTP 状态（pool.rs client_error_of_kind 口径：
// auth_401 默认 false，会话过期/作废/凭据被拒统一 429；code==0 认不出 -> 502）。
func traeKindStatus(kind traeErrKind, code int64) int {
	switch kind {
	case traeErrSessionDead, traeErrAuthExpired, traeErrAuthRejected,
		traeErrPlanLimit, traeErrSoftRate, traeErrBusiness:
		return http.StatusTooManyRequests
	case traeErrPlanLimitModel, traeErrAccessRejected:
		return http.StatusForbidden
	case traeErrServer:
		return http.StatusBadGateway
	case traeErrBadRequest, traeErrToolHistory, traeErrNotFound, traeErrClient:
		return http.StatusBadRequest
	case traeErrNone:
		if code == 0 {
			return http.StatusBadGateway
		}
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

// classifyTraeUpstreamFailure 流内/HTTP 业务码到对外状态码（保留原函数签名）。
func classifyTraeUpstreamFailure(code int64, message string) int {
	// 积分耗尽优先于业务码分类（code=0 时 kind 为 None，仍须对外 429）。
	if isTraeNoCreditFailure(message) {
		return http.StatusTooManyRequests
	}
	kind := classifyTraeErrKind(code, message)
	return traeKindStatus(kind, code)
}

// traeKindCode 客户端错误响应的机器码。
func traeKindCode(kind traeErrKind) string {
	switch kind {
	case traeErrToolHistory:
		return "trae_tool_history_invalid"
	case traeErrBadRequest:
		return "trae_upstream_400_bad_request"
	case traeErrNotFound:
		return "trae_upstream_not_found"
	case traeErrAccessRejected:
		return "AccessRejected"
	case traeErrClient:
		return "trae_upstream_client_error"
	case traeErrNone:
		return "trae_upstream_model_config_empty"
	default:
		return "trae_upstream_error"
	}
}

// applyTraeErrorMessagePolicy 按治理类别执行账号处置（pool.rs cooldown_of 口径）：
//   - SessionDead → status=error（需重新登录/导入凭据），永久停调度；
//   - PlanLimit → 12h 限流冷却；SoftRate/AuthExpired/AuthRejected/NotFound → 60s；
//   - Business → 300s；Client/Server → 600s；
//   - BadRequest/ToolHistory/AccessRejected/PlanLimitModel/None → 不冷却（AccessRejected 不罚号）。
func (s *OpenAIGatewayService) applyTraeErrorMessagePolicy(ctx context.Context, account *Account, kind traeErrKind) {
	if s == nil || s.accountRepo == nil || account == nil {
		return
	}
	actionCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if kind == traeErrSessionDead {
		msg := "trae session dead (12153 / Offline user session not found): re-login or re-import credentials required"
		if err := s.accountRepo.SetError(actionCtx, account.ID, msg); err != nil {
			logger.L().Warn("trae session dead: mark account error failed", zap.Int64("account_id", account.ID), zap.Error(err))
		} else {
			account.Status = StatusError
			account.ErrorMessage = msg
			account.Schedulable = false
		}
		return
	}
	var cooldown time.Duration
	switch kind {
	case traeErrPlanLimit:
		cooldown = 12 * time.Hour
	case traeErrSoftRate, traeErrAuthExpired, traeErrAuthRejected, traeErrNotFound:
		cooldown = 60 * time.Second
	case traeErrBusiness:
		cooldown = 300 * time.Second
	case traeErrClient, traeErrServer:
		cooldown = 600 * time.Second
	}
	if cooldown <= 0 {
		return
	}
	if err := s.accountRepo.SetRateLimited(actionCtx, account.ID, time.Now().Add(cooldown)); err != nil {
		logger.L().Warn("trae set rate limit failed", zap.Int64("account_id", account.ID), zap.Duration("cooldown", cooldown), zap.Error(err))
	}
}

// traeHTTPErrorKind 从 HTTP 错误响应体提取业务 code/message 后再分类。
func traeHTTPErrorKind(status int, body string) (traeErrKind, int64) {
	if containsTraeSessionDeadMarker(body) {
		return traeErrSessionDead, 0
	}
	code, _ := strconv.ParseInt(strings.TrimSpace(gjson.Get(body, "code").String()), 10, 64)
	if code == 0 {
		code, _ = strconv.ParseInt(strings.TrimSpace(gjson.Get(body, "error.code").String()), 10, 64)
	}
	msg := strings.TrimSpace(gjson.Get(body, "message").String())
	if msg == "" {
		msg = strings.TrimSpace(gjson.Get(body, "error.message").String())
	}
	if msg == "" {
		msg = strings.TrimSpace(gjson.Get(body, "msg").String())
	}
	// HTTP 路径对齐源 classify_http：仅 status==403 且 body 命中标记或 code==4011 判
	// AccessRejected（避免合并错误文案里残留 access_rejected 字样把其它状态误判）。
	if status == http.StatusForbidden && isTraeAccessRejected(body) {
		return traeErrAccessRejected, code
	}
	if code != 0 {
		kind := classifyTraeErrKind(code, msg)
		if kind == traeErrAccessRejected && code != 4011 {
			return classifyTraeHTTPErrKind(status, body), code
		}
		return kind, code
	}
	return classifyTraeHTTPErrKind(status, body), 0
}

// handleTraeUpstreamHTTPError 处理 trae >=400 HTTP 响应。返回 handled=true 表示
// 已接管（可带 failover/request-scoped 错误）；false 时继续通用 failover 链。
func (s *OpenAIGatewayService) handleTraeUpstreamHTTPError(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	resp *http.Response,
	respBody []byte,
	upstreamMsg string,
) (bool, error) {
	kind, code := traeHTTPErrorKind(resp.StatusCode, string(respBody))
	if kind == traeErrServer {
		return false, nil // 5xx 交通用 failover 链
	}
	status := traeKindStatus(kind, code)
	if status == http.StatusBadGateway {
		return false, nil
	}
	s.applyTraeErrorMessagePolicy(ctx, account, kind)
	if kind == traeErrAccessRejected {
		// 端点级拒绝（issue #347）：非账号凭据问题，对外 403 permission_error、
		// RequestScoped 不换号不重试；0 冷却已由 applyTraeErrorMessagePolicy 保证。
		msg := strings.TrimSpace(upstreamMsg)
		if msg == "" {
			msg = strings.TrimSpace(string(respBody))
		}
		if msg == "" {
			msg = "上游拒绝了该请求（access_rejected）：请求被端点级拦截，非账号凭据问题"
		}
		return true, markCCPlatformError(c, &CCPlatformError{
			Status: http.StatusForbidden, Type: "permission_error",
			Code: traeKindCode(kind), Message: msg, RequestScoped: true,
		})
	}
	if status == http.StatusBadRequest {
		msg := strings.TrimSpace(upstreamMsg)
		if msg == "" {
			msg = strings.TrimSpace(string(respBody))
		}
		if msg == "" {
			msg = "trae upstream rejected the request"
		}
		return true, markCCPlatformError(c, &CCPlatformError{
			Status: http.StatusBadRequest, Type: "invalid_request_error",
			Code: traeKindCode(kind), Message: msg, RequestScoped: true,
		})
	}
	if kind == traeErrAuthExpired {
		// 默认策略 auth_401=false：429 可重试；文案附 relogin_required 提示（需重新登录）。
		upstreamMsg = strings.TrimSpace(upstreamMsg) + " (relogin_required)"
	}
	errBody, _ := json.Marshal(trae.ErrorBody(strconv.FormatInt(code, 10), strings.TrimSpace(upstreamMsg)))
	return true, s.newOpenAIAccountFailoverError(account, status, resp.Header, errBody, upstreamMsg, false, false)
}

// traeNoCreditMarkers 「积分 / 额度耗尽」的上游文案标记（口径同移植源
// trae-workbuddy-switch `HARD_CREDIT_MARKERS`）。ASCII 标记对全文小写后匹配，
// 中文标记按原文匹配。
//
// 刻意**不含**裸 `quota` / `credit` / `insufficient`：这三类词会命中「配额剩余
// 查询失败」「credit 字段缺失」等非耗尽语义，据此冻结账号属于误伤；来源实现同样
// 只认完整短语。
var traeNoCreditMarkers = []string{
	"insufficient credit",
	"no credit",
	"credit exhausted",
	"credits exhausted",
	"out of credit",
	"quota exceeded",
	"quota exhaust",
	"payment required",
	"credit not enough",
	"not enough credit",
	"积分不足",
	"额度不足",
	"余额不足",
	"积分用完",
	"额度用尽",
	"没有积分",
}

// isTraeNoCreditFailure 判定上游错误文案是否表示「积分 / 额度已耗尽」。
func isTraeNoCreditFailure(message string) bool {
	if strings.TrimSpace(message) == "" {
		return false
	}
	lowered := strings.ToLower(message)
	for _, marker := range traeNoCreditMarkers {
		if strings.Contains(lowered, marker) {
			return true
		}
	}
	return false
}

// handleTraeUpstreamStreamError 处理流式转换中发现的流内错误：按上游错误做
// 账号级处置，并登记到 Ops 错误日志（wire 状态已固化为 200，因此必须走
// MarkOpsStreamError 的带内通道，否则错误看板上完全隐形）。ctx 经 WithoutCancel
// 使用（客户端可能已断开，drain 阶段的处置不能随之取消）。
//
// 处置：
//
//	积分 / 额度耗尽 → 快照清零 + status=error（trae_no_credit）+ 停调度；
//	                  签到 / 积分刷新成功后自动恢复（见 TraeOpsService）。
//	401 / token 失效 → status=error（jwt 已不可自愈，需重新授权）。
//	其余            → 仅记录，交由观测（与改造前一致）。
func (s *OpenAIGatewayService) handleTraeUpstreamStreamError(ctx context.Context, c *gin.Context, account *Account, upstreamErr *trae.UpstreamError) {
	if upstreamErr == nil || upstreamErr.IsToolSchemaRejection() || errors.Is(upstreamErr, context.Canceled) || errors.Is(upstreamErr, context.DeadlineExceeded) {
		return
	}
	status := http.StatusBadGateway
	if upstreamErr.Cause == nil {
		status = classifyTraeUpstreamFailure(upstreamErr.Code, upstreamErr.Message)
	}
	logger.L().Warn("trae chat stream reported upstream error",
		zap.Int64("account_id", account.ID),
		zap.Int64("upstream_code", upstreamErr.Code),
		zap.Int("mapped_status", status),
		zap.String("message", upstreamErr.Message),
	)
	// Ops 可见性：同一条错误无论是拒绝型还是瞬时型都要进错误看板
	//（改造前该路径零记录，线上表现为「失败的请求在看板上根本不存在」）。
	markTraeStreamErrorForOps(c, account, upstreamErr, status)

	if s.accountRepo == nil || upstreamErr.Cause != nil {
		return
	}
	actionCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	kind := classifyTraeErrKind(upstreamErr.Code, upstreamErr.Message)
	switch {
	case isTraeNoCreditFailure(upstreamErr.Message):
		// 积分耗尽：上游不会自愈，继续调度只会每次撞墙（线上实测：积分归零后
		// 仍被调度了 27 分钟、几十次 400~700ms 的立即拒绝，且全部计为"成功"）。
		// 处置口径对齐 qoder/workbuddy：快照清零 + 罚号 + 停调度，
		// 由签到 / 积分刷新任务在额度恢复后自动解冻。
		zeroTraeQuotaExtra(actionCtx, s.accountRepo, account.ID)
		if err := s.accountRepo.SetError(actionCtx, account.ID, TraeNoCreditReason); err != nil {
			logger.L().Warn("trae set no-credit error failed",
				zap.Int64("account_id", account.ID), zap.Error(err))
		} else {
			account.Status = StatusError
			account.ErrorMessage = TraeNoCreditReason
			account.Schedulable = false
		}
	default:
		s.applyTraeErrorMessagePolicy(ctx, account, kind)
	}
}

// markTraeStreamErrorForOps 把 trae 流内错误登记到 Ops 带内错误通道
// （ops_error_logs）。trae 的流内错误走不了 handler 层的通用错误链，必须在这里
// 显式标记；同时补上上游状态与错误详情，便于按错误码聚合排查。
func markTraeStreamErrorForOps(c *gin.Context, account *Account, upstreamErr *trae.UpstreamError, status int) {
	if c == nil || upstreamErr == nil {
		return
	}
	message := strings.TrimSpace(upstreamErr.Message)
	if message == "" {
		message = fmt.Sprintf("trae upstream error (code=%d)", upstreamErr.Code)
	}
	code := strconv.FormatInt(upstreamErr.Code, 10)
	errType := "upstream_error"
	kind := classifyTraeErrKind(upstreamErr.Code, upstreamErr.Message)
	switch {
	case upstreamErr.Cause == nil && isTraeNoCreditFailure(upstreamErr.Message):
		errType = "insufficient_quota"
	case kind == traeErrSessionDead || kind == traeErrAuthExpired || kind == traeErrAuthRejected || status == http.StatusUnauthorized:
		errType = "authentication_error"
	case kind == traeErrAccessRejected:
		errType = "permission_error"
	case status == http.StatusBadRequest:
		errType = "invalid_request_error"
	case status == http.StatusTooManyRequests:
		errType = "rate_limit_error"
	}
	setOpsUpstreamError(c, int(upstreamErr.Code), message, fmt.Sprintf(`{"code":%s,"message":%q}`, code, message))
	if account != nil {
		// 先登记上游尝试归因，再标记带内错误：MarkOpsStreamFailure 会在此刻快照
		// 上游错误上下文（顺序颠倒则快照里看不到本次尝试）。
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: int(upstreamErr.Code),
			Kind:               "stream_error",
			Message:            message,
		})
	}
	MarkOpsStreamFailure(c, errType, "trae_upstream_"+code, message, status)
}

// DefaultTraeModelIDs 是 /v1/models 的 trae 静态兜底清单（pkg/trae 的静态
// 20 条，按客户端清单口径保序）。
func DefaultTraeModelIDs() []string {
	return append([]string(nil), trae.ModelNames...)
}

// testTraeAccountConnection 经真实转发路径测试 trae 账号连接：复用
// sendCCUpstreamRequest 的 trae 分叉（体改写 + Cloud-IDE-JWT 头族 + SOLO SSE
// →OpenAI SSE 转换），响应流直接交给既有的 OpenAI 测试流解析器。
func (s *AccountTestService) testTraeAccountConnection(c *gin.Context, account *Account, modelID string, prompt string) error {
	ctx := c.Request.Context()
	testModelID := strings.TrimSpace(modelID)
	if testModelID == "" {
		testModelID = trae.DefaultModel
	}
	testModelID = account.GetMappedModel(testModelID)

	creds, err := traeAccountCredentials(account)
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	targetURL, err := traeChatURL(account)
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
	s.sendEvent(c, TestEvent{Type: "status", Text: "正在通过 llm_utils_chat 测试连接"})

	resp, err := s.openaiGatewayService.sendCCUpstreamRequest(ctx, c, account, targetURL, payloadBytes, true, creds.JWT, "", "")
	if err != nil {
		return s.sendErrorAndEnd(c, fmt.Sprintf("trae chat API request failed: %s", err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == http.StatusUnauthorized && s.accountRepo != nil {
			_ = s.accountRepo.SetError(ctx, account.ID, fmt.Sprintf("trae chat authentication failed (401): %s", string(body)))
		}
		return s.sendErrorAndEnd(c, fmt.Sprintf("trae chat API returned %d: %s", resp.StatusCode, string(body)))
	}
	// 分叉内已把 SOLO SSE 转换为 OpenAI SSE，直接复用既有测试流解析。
	return s.processOpenAIChatCompletionsStream(c, resp.Body)
}
