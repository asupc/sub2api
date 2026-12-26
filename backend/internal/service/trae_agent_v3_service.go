package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/trae"
	"go.uber.org/zap"
)

// 本文件承载 Trae 网关的两项纯增量能力：
//  1. O1（源 issue #310）：reasoning_effort → model_info.reasoning_effort_level 注入；
//  2. T3（源 issue #347）：llm_utils_chat 403 access_rejected 时的 agent v3
//     （create_agent_task）回退通道与 1 小时优先窗口。

// ---------------------------------------------------------------------------
// O1：model_info.reasoning_effort_level 注入（纯加法）
// ---------------------------------------------------------------------------

// injectTraeReasoningEffortLevel 在 PrepareLLMChatBody 产出的 JSON 体上补
// model_info.reasoning_effort_level（顶层 reasoning_effort 原样保留）。
// 无账号档位声明 / 开关关闭 / 脏数据 model_info 时不做任何改动，返回原字节。
func injectTraeReasoningEffortLevel(prepared []byte, account *Account) []byte {
	if !trae.ReasoningEffortInjectionEnabled() || account == nil {
		return prepared
	}
	var obj map[string]any
	if err := json.Unmarshal(prepared, &obj); err != nil || obj == nil {
		return prepared
	}
	requested, isStr := obj["reasoning_effort"].(string)
	if !isStr || strings.TrimSpace(requested) == "" {
		return prepared
	}

	// 声明档位优先按 config_name 查账号模型元数据，未命中再按顶层 model 兜底；
	// 两者都没有 SupportedReasoningLevels 时不猜档位。
	lookupIDs := make([]string, 0, 2)
	if cfg, ok := obj["config_name"].(string); ok && strings.TrimSpace(cfg) != "" {
		lookupIDs = append(lookupIDs, strings.TrimSpace(cfg))
	}
	if m, ok := obj["model"].(string); ok && strings.TrimSpace(m) != "" {
		lookupIDs = append(lookupIDs, strings.TrimSpace(m))
	}
	var chosen string
	mapped := false
	for _, id := range lookupIDs {
		meta, ok := account.GetUpstreamModelMetadata(id)
		if !ok || len(meta.SupportedReasoningLevels) == 0 {
			continue
		}
		if level, ok := trae.MapReasoningEffortLevel(requested, meta.SupportedReasoningLevels, meta.DefaultReasoningLevel); ok {
			chosen, mapped = level, true
			break
		}
	}
	if !mapped {
		return prepared
	}

	if rawInfo, exists := obj["model_info"]; exists {
		info, ok := rawInfo.(map[string]any)
		if !ok || info == nil {
			// 客户端把 model_info 塞成了非对象脏数据（含 null）：不覆盖、不写入。
			return prepared
		}
		info["reasoning_effort_level"] = chosen
	} else {
		obj["model_info"] = map[string]any{"reasoning_effort_level": chosen}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return prepared
	}
	return out
}

// ---------------------------------------------------------------------------
// T3：agent v3 回退状态机与 1 小时偏好窗口
// ---------------------------------------------------------------------------

const (
	traeAgentV3PreferredTTL = time.Hour
	traeAgentV3EnvSwitch    = "BUDDY_SWITCH_TRAE_AGENT_V3"
)

// traeAgentV3FallbackEnabled 报告 agent v3 回退是否开启（默认开启；
// BUDDY_SWITCH_TRAE_AGENT_V3 为 0/off/false/no（忽略大小写）时关闭）。
func traeAgentV3FallbackEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(traeAgentV3EnvSwitch))) {
	case "0", "off", "false", "no":
		return false
	default:
		return true
	}
}

// traeAgentV3PreferenceStore 进程内「v3 优先」窗口表（key 为账号 uid）。
// 读取时惰性删除过期项，写入时顺带清理全表过期项防止长期泄漏。
type traeAgentV3PreferenceStore struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func newTraeAgentV3PreferenceStore() *traeAgentV3PreferenceStore {
	return &traeAgentV3PreferenceStore{until: make(map[string]time.Time)}
}

func (s *traeAgentV3PreferenceStore) isPreferred(key string, now time.Time) bool {
	if s == nil || key == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.until[key]
	if !ok {
		return false
	}
	if !now.Before(exp) {
		delete(s.until, key)
		return false
	}
	return true
}

func (s *traeAgentV3PreferenceStore) remember(key string, now time.Time, ttl time.Duration) {
	if s == nil || key == "" || ttl <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.until {
		if !now.Before(exp) {
			delete(s.until, k)
		}
	}
	s.until[key] = now.Add(ttl)
}

func (s *traeAgentV3PreferenceStore) forget(key string) {
	if s == nil || key == "" {
		return
	}
	s.mu.Lock()
	delete(s.until, key)
	s.mu.Unlock()
}

var globalTraeAgentV3Prefs = newTraeAgentV3PreferenceStore()

// traeAgentV3Runner 可注入 HTTP do 函数的 v3 状态机（测试可直接替换 do 或 nowMs）。
type traeAgentV3Runner struct {
	prefs   *traeAgentV3PreferenceStore
	nowMs   func() int64
	enabled func() bool
	do      func(req *http.Request) (*http.Response, error)
}

type traeAgentV3Attempt struct {
	applicable bool
	ok         bool
	status     int // 0 表示传输层失败
	detail     string
	resp       *http.Response
}

// sendTraeUpstreamWithAgentV3 是 CC 漏斗 Trae 分支的发送入口：非 CN / 开关关闭 /
// 非 JSON 对象请求体时原样走 s.doOpenAIUpstream（代理、超时、transport 完全一致）；
// 满足条件时走 T3 回退状态机，v3 请求同样复用 s.doOpenAIUpstream。
func (s *OpenAIGatewayService) sendTraeUpstreamWithAgentV3(
	upstreamReq *http.Request,
	proxyURL string,
	account *Account,
	preparedBody []byte,
	rawBody []byte,
) (*http.Response, error) {
	runner := &traeAgentV3Runner{
		prefs:   globalTraeAgentV3Prefs,
		nowMs:   func() int64 { return time.Now().UnixMilli() },
		enabled: traeAgentV3FallbackEnabled,
		do: func(req *http.Request) (*http.Response, error) {
			return s.doOpenAIUpstream(req, proxyURL, account)
		},
	}
	return runner.send(upstreamReq, account, preparedBody, rawBody)
}

func (r *traeAgentV3Runner) isEnabled() bool {
	if r.enabled != nil {
		return r.enabled()
	}
	return traeAgentV3FallbackEnabled()
}

func (r *traeAgentV3Runner) now() time.Time {
	if r.nowMs != nil {
		return time.UnixMilli(r.nowMs())
	}
	return time.Now()
}

func (r *traeAgentV3Runner) prefsStore() *traeAgentV3PreferenceStore {
	if r.prefs != nil {
		return r.prefs
	}
	return globalTraeAgentV3Prefs
}

func traeAgentV3PrefKey(account *Account, creds *trae.Credentials) string {
	if creds != nil && strings.TrimSpace(creds.UID) != "" {
		return strings.TrimSpace(creds.UID)
	}
	if account != nil {
		return "account:" + strconv.FormatInt(account.ID, 10)
	}
	return ""
}

// traeAgentV3URL 由 llm_utils_chat 的实际上游 URL 推导 create_agent_task URL
// （源两者共用同一 state.upstream 基址，即变体 Endpoints().AgentHost）。
func traeAgentV3URL(chatURL *url.URL) string {
	if chatURL == nil {
		return trae.VariantSoloCN.Endpoints().AgentHost + trae.AgentV3Path
	}
	base := strings.TrimSuffix(chatURL.String(), trae.LLMChatPath)
	return base + trae.AgentV3Path
}

func decodeTraeJSONObject(b []byte) map[string]any {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil
	}
	return m
}

// cloneWithBody 克隆模板请求并换入新的请求体（避免共享一次性 Body）。
func cloneTraeUpstreamRequest(template *http.Request, payload []byte) *http.Request {
	req := template.Clone(template.Context())
	bodyBytes := append([]byte(nil), payload...)
	req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	req.ContentLength = int64(len(bodyBytes))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(bodyBytes)), nil
	}
	return req
}

func (r *traeAgentV3Runner) send(
	upstreamReq *http.Request,
	account *Account,
	preparedBody []byte,
	rawBody []byte,
) (*http.Response, error) {
	creds, credErr := traeAccountCredentials(account)
	enabled := r.isEnabled()
	if credErr != nil || !enabled || creds.VariantOf().Region() != trae.RegionCN {
		// 不触发 v3 的常规路径：原请求原样发送，与接线前完全一致。
		return r.do(upstreamReq)
	}
	rawMap := decodeTraeJSONObject(rawBody)
	preparedMap := decodeTraeJSONObject(preparedBody)
	if rawMap == nil || preparedMap == nil {
		return r.do(upstreamReq)
	}

	// 后续可能多次发送 llm_utils_chat / v3，关闭模板原始 Body 并改用克隆体。
	if upstreamReq.Body != nil {
		_ = upstreamReq.Body.Close()
	}
	v3URL := traeAgentV3URL(upstreamReq.URL)
	prefKey := traeAgentV3PrefKey(account, creds)
	store := r.prefsStore()

	v3Tried := false
	if store.isPreferred(prefKey, r.now()) {
		v3Tried = true
		start := time.Now()
		att := r.attempt(upstreamReq, v3URL, account, creds, rawMap, preparedMap)
		logger.L().Info("[TraeAgentV3] preferred window attempt",
			zap.Int64("account_id", account.ID),
			zap.String("pref_key", prefKey),
			zap.Bool("applicable", att.applicable),
			zap.Int("status", att.status),
			zap.Int64("elapsed_ms", time.Since(start).Milliseconds()),
		)
		if att.applicable && att.ok {
			return att.resp, nil
		}
		// v3 这次没通（或不适用）：清偏好，照常先试 llm_utils_chat。
		store.forget(prefKey)
	}

	chatResp, chatErr := r.do(cloneTraeUpstreamRequest(upstreamReq, preparedBody))
	if chatErr != nil || chatResp == nil {
		return chatResp, chatErr
	}
	if v3Tried || chatResp.StatusCode != http.StatusForbidden {
		return chatResp, nil
	}
	if chatResp.Body == nil {
		return chatResp, nil
	}

	// 读取原 403 body 以判定 access_rejected，并留副本供不触发/失败时原样还原。
	origBody, readErr := io.ReadAll(io.LimitReader(chatResp.Body, 8<<20))
	_ = chatResp.Body.Close()
	chatResp.Body = io.NopCloser(bytes.NewReader(origBody))
	chatResp.ContentLength = int64(len(origBody))
	if readErr != nil {
		return chatResp, nil
	}
	if !isTraeAccessRejected(string(origBody)) {
		return chatResp, nil
	}

	start := time.Now()
	att := r.attempt(upstreamReq, v3URL, account, creds, rawMap, preparedMap)
	logger.L().Info("[TraeAgentV3] fallback 403 access_rejected -> v3",
		zap.Int64("account_id", account.ID),
		zap.String("pref_key", prefKey),
		zap.Bool("applicable", att.applicable),
		zap.Int("status", att.status),
		zap.Int64("elapsed_ms", time.Since(start).Milliseconds()),
	)
	if !att.applicable {
		// 图片 / git_ai / multimodal / 无 base_model 等不适用：保留原 403（body 已还原）。
		return chatResp, nil
	}
	if att.ok {
		store.remember(prefKey, r.now(), traeAgentV3PreferredTTL)
		return att.resp, nil
	}

	// v3 也失败：合并两段错误文案；v3 传输层失败（status==0）保留原 403 走
	// AccessRejected（不罚号），否则用 v3 的状态码交既有分类链。
	v3StatusLabel := "—"
	failStatus := http.StatusForbidden
	if att.status != 0 {
		v3StatusLabel = strconv.Itoa(att.status)
		failStatus = att.status
	}
	origDetail := previewTraeText(string(origBody), 300)
	combined := origDetail + "；agent v3 回退亦失败（HTTP " + v3StatusLabel + "）：" + att.detail
	failBody := buildTraeCombinedErrorBody(origBody, failStatus, combined)

	chatResp.StatusCode = failStatus
	chatResp.Status = fmt.Sprintf("%d %s", failStatus, http.StatusText(failStatus))
	chatResp.Body = io.NopCloser(bytes.NewReader(failBody))
	chatResp.ContentLength = int64(len(failBody))
	chatResp.Header.Set("Content-Type", "application/json")
	chatResp.Header.Set("Content-Length", strconv.Itoa(len(failBody)))
	chatResp.Header.Del("Content-Encoding")
	return chatResp, nil
}

// attempt 尝试一次 agent v3：返回 applicable=false 表示本请求不适合走 v3
// （未发任何 v3 HTTP 请求）；applicable=true 且 ok=true 时 resp.Body 已包装为
// 翻译后的 SOLO SSE 流。
func (r *traeAgentV3Runner) attempt(
	template *http.Request,
	v3URL string,
	account *Account,
	creds *trae.Credentials,
	rawMap, preparedMap map[string]any,
) traeAgentV3Attempt {
	opts := trae.AgentV3Options{
		JWT:       creds.JWT,
		UserID:    creds.UID,
		DeviceID:  creds.DeviceID,
		MachineID: creds.MachineID,
		NowMs:     r.now().UnixMilli(),
	}
	bodyMap, ok := trae.BuildAgentV3Body(rawMap, preparedMap, opts)
	if !ok {
		return traeAgentV3Attempt{applicable: false}
	}
	plain, err := json.Marshal(bodyMap)
	if err != nil {
		return traeAgentV3Attempt{applicable: false}
	}
	sealedBody, saltHex, atSec, err := trae.SealAgentV3Now(plain)
	if err != nil {
		// 对齐源：加封失败返回 None（不适用），保留原 403。
		return traeAgentV3Attempt{applicable: false}
	}
	opts.Pin = saltHex
	opts.AtSec = atSec

	req, err := http.NewRequestWithContext(template.Context(), http.MethodPost, v3URL, strings.NewReader(sealedBody))
	if err != nil {
		return traeAgentV3Attempt{applicable: true, status: 0, detail: "agent v3 构建请求失败：" + err.Error()}
	}
	for key, value := range trae.AgentV3Headers(opts) {
		req.Header.Set(key, value)
	}
	// 运营覆写与 llm_utils_chat 路径一致最后生效。
	account.ApplyHeaderOverrides(req.Context(), req.Header)

	resp, err := r.do(req)
	if err != nil {
		return traeAgentV3Attempt{applicable: true, status: 0, detail: "agent v3 传输失败：" + previewTraeText(err.Error(), 300)}
	}
	if resp == nil {
		return traeAgentV3Attempt{applicable: true, status: 0, detail: "agent v3 传输失败：空响应"}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		offered := trae.DeclaredAgentV3ToolNames(rawMap)
		upstreamBody := resp.Body
		pipeReader, pipeWriter := io.Pipe()
		var closeOnce sync.Once
		closeUpstream := func() { closeOnce.Do(func() { _ = upstreamBody.Close() }) }
		go func() {
			defer closeUpstream()
			// TransformAgentV3StreamToSOLO 在 EOF 截断/读失败时内部已发 502 SOLO
			// error 帧并返回 nil，直接 Close 管道即可被下游正常消费。
			if err := trae.TransformAgentV3StreamToSOLO(pipeWriter, upstreamBody, offered); err != nil {
				_ = pipeWriter.CloseWithError(err)
				return
			}
			_ = pipeWriter.Close()
		}()
		resp.Body = &traeStreamBody{reader: pipeReader, closeUpstream: closeUpstream}
		resp.StatusCode = http.StatusOK
		resp.Status = "200 OK"
		if resp.Header == nil {
			resp.Header = make(http.Header)
		}
		resp.Header.Set("Content-Type", "text/event-stream")
		resp.Header.Del("Content-Length")
		resp.Header.Del("Content-Encoding")
		resp.ContentLength = -1
		return traeAgentV3Attempt{applicable: true, ok: true, status: resp.StatusCode, resp: resp}
	}

	var errText string
	if resp.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		_ = resp.Body.Close()
		errText = string(raw)
	}
	return traeAgentV3Attempt{
		applicable: true,
		status:     resp.StatusCode,
		detail:     previewTraeText(errText, 300),
	}
}

func buildTraeCombinedErrorBody(origBody []byte, failStatus int, combined string) []byte {
	if failStatus == http.StatusForbidden {
		if origMap := decodeTraeJSONObject(origBody); origMap != nil {
			origMap["message"] = combined
			if errObj, isMap := origMap["error"].(map[string]any); isMap {
				errObj["message"] = combined
			}
			if out, err := json.Marshal(origMap); err == nil {
				return out
			}
		}
	}
	code := failStatus
	if origCode := gjsonCodeOf(origBody); origCode != 0 && failStatus == http.StatusForbidden {
		code = origCode
	}
	out, _ := json.Marshal(map[string]any{"code": code, "message": combined})
	return out
}

func gjsonCodeOf(body []byte) int {
	m := decodeTraeJSONObject(body)
	if m == nil {
		return 0
	}
	switch c := m["code"].(type) {
	case json.Number:
		n, _ := strconv.Atoi(c.String())
		return n
	case float64:
		return int(c)
	case string:
		n, _ := strconv.Atoi(c)
		return n
	}
	return 0
}

func previewTraeText(text string, maxChars int) string {
	trimmed := strings.TrimSpace(text)
	runes := []rune(trimmed)
	if len(runes) <= maxChars {
		return trimmed
	}
	return string(runes[:maxChars])
}
