// payload_extras.go 出站 chat body 的客户端形态字段：cache_retention / reasoning_summary / extra_vars。
// 移植自 panel payload_extras.go（a3bf457），全部「缺才补、已有不动」。
package workbuddy

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// defaultCacheRetention 客户端缺省的 prompt 缓存保留档（resolveCacheRetention 的 "long"）。
const defaultCacheRetention = "long"

// procStartMs 进程启动毫秒时间：派生 contextWindowId 的 UUIDv7 时间字段用。
var procStartMs = time.Now().UnixMilli()

// harnessMetadata 是 extra_vars.harnessMetadata 里那段 JSON 字符串的结构
// （字段顺序照抄客户端 buildHarnessMetadata：schemaVersion → harnessVersion →
// stepIndex → contextWindowId → agent）。
type harnessMetadata struct {
	SchemaVersion   int                  `json:"schemaVersion"`
	HarnessVersion  string               `json:"harnessVersion"`
	StepIndex       int                  `json:"stepIndex"`
	ContextWindowID string               `json:"contextWindowId"`
	Agent           harnessMetadataAgent `json:"agent"`
}

type harnessMetadataAgent struct {
	Depth int `json:"depth"`
}

// injectClientExtras 在已解析的出站 body 上补三条客户端形态字段（均不覆盖已有键）。
func injectClientExtras(obj map[string]any, cliVer, convKey, convReqID string) {
	if obj == nil {
		return
	}
	if _, has := obj["cache_retention"]; !has {
		obj["cache_retention"] = defaultCacheRetention
	}
	if _, has := obj["reasoning_summary"]; !has && reasoningRequested(obj) {
		obj["reasoning_summary"] = "auto"
	}
	if _, has := obj["extra_vars"]; !has {
		obj["extra_vars"] = buildClientExtraVars(obj, cliVer, convKey, convReqID)
	}
}

// reasoningRequested 复刻客户端 injectReasoningSummaryIfNeeded 开启判据：
// reasoning_effort / reasoningEffort / reasoning.effort 任一为字符串，或 thinking.type=enabled。
func reasoningRequested(obj map[string]any) bool {
	for _, k := range []string{"reasoning_effort", "reasoningEffort"} {
		if _, ok := obj[k].(string); ok {
			return true
		}
	}
	if r, ok := obj["reasoning"].(map[string]any); ok {
		if _, ok := r["effort"].(string); ok {
			return true
		}
	}
	if th, ok := obj["thinking"].(map[string]any); ok {
		if typ, _ := th["type"].(string); strings.EqualFold(strings.TrimSpace(typ), "enabled") {
			return true
		}
	}
	return false
}

// buildClientExtraVars 组装 extra_vars（harnessMetadata 是 JSON 字符串而非对象）。
func buildClientExtraVars(obj map[string]any, cliVer, convKey, convReqID string) map[string]any {
	if cliVer == "" {
		cliVer = defaultCliVersionCN
	}
	raw, err := json.Marshal(harnessMetadata{
		SchemaVersion:   1,
		HarnessVersion:  cliVer,
		StepIndex:       0,
		ContextWindowID: contextWindowIDFor(convKey, convReqID),
		Agent:           harnessMetadataAgent{Depth: 0},
	})
	if err != nil {
		return nil
	}
	return map[string]any{
		"harnessMetadata": string(raw),
		"initiator":       trailingInitiator(obj),
		"interactionType": "prompt",
	}
}

// trailingInitiator 末条消息 role=user → "user"，其余（含空消息表）按客户端默认分支处理。
func trailingInitiator(obj map[string]any) string {
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return "user"
	}
	last, ok := msgs[len(msgs)-1].(map[string]any)
	if !ok {
		return "user"
	}
	if role, _ := last["role"].(string); strings.EqualFold(strings.TrimSpace(role), "user") {
		return "user"
	}
	return "agent"
}

// contextWindowIDFor 派生上下文窗口 ID（36 字符带连字符 UUIDv7）：
// 时间字段取进程启动毫秒，其余字节由 sha256("wb2a:ctxwin:" + seed) 前 10 字节派生，
// seed 依次取 convKey、convReqID、进程固定占位串；版本位 7、variant 10。同会话跨轮稳定。
func contextWindowIDFor(convKey, convReqID string) string {
	seed := convKey
	if seed == "" {
		seed = convReqID
	}
	if seed == "" {
		seed = "\x00no-conversation"
	}
	sum := sha256.Sum256([]byte(fpCtxWindowSalt + seed))
	var b [16]byte
	ms := uint64(procStartMs)
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	copy(b[6:], sum[:10])
	b[6] = (b[6] & 0x0f) | 0x70 // version 7
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
