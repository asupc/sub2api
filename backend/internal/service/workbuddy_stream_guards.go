package service

// workbuddy_stream_guards.go 二开：WorkBuddy CC 流的收尾守卫（W5 异常 finish_reason + B4 工具参数完整性）。
//
// 源口径：
//   - W5（panel 3cd9f52 / 534f126）：finish_reason=error/network_error/abort/aborted 是「没跑完」，
//     不能当正常成功终态（length 是正常的输出额度截断，不算异常）。
//   - B4（panel bcf702a chatStatsReader）：上游可能把 tool_call 参数剪在半截仍照发
//     usage / [DONE] / finish_reason=tool_calls。按 index → id → 最近调用 累积分片的
//     name 与 arguments；收尾时若某调用全程缺非空 name，或 arguments 非空但不是合法 JSON，
//     判流未完成（空字符串参数视为合法空参，与源「非空且非法」口径一致）。
//
// 落点：挂载在 openAIRawStreamTerminalState（仅 workbuddy 模式开启），因此三条流式/聚合链
// 共用同一判据——raw CC 直转 streamRawChatCompletions、Messages/Responses CC 回退 scanCCStream
// 后的 ccFallbackStreamError、非流式本地聚合 wrapWorkbuddyChatResponse。无需改动桥接器的
// 未知 finish_reason 兜底映射，也不会影响其他平台自定义 finish_reason 的兼容性。

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

// isWorkbuddyAbnormalFinishReason 报告 finish_reason 是否属于异常终止集合
// （忽略大小写与首尾空格；length/stop/tool_calls/content_filter 均不算异常）。
func isWorkbuddyAbnormalFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "error", "network_error", "abort", "aborted":
		return true
	default:
		return false
	}
}

// workbuddyStreamGuard 累积单条 WorkBuddy SSE 流的异常终态与工具调用分片。
type workbuddyStreamGuard struct {
	abnormalFinish string

	toolArg     map[string]string
	toolName    map[string]string
	toolSeq     []string
	lastToolKey string
}

// observePayload 观察一行非 [DONE] 的 SSE data JSON 载荷（非法 JSON 忽略）。
func (g *workbuddyStreamGuard) observePayload(payload string) {
	if g == nil || payload == "" || payload == "[DONE]" || !gjson.Valid(payload) {
		return
	}
	for _, choice := range gjson.Get(payload, "choices").Array() {
		if fr := choice.Get("finish_reason").String(); fr != "" && isWorkbuddyAbnormalFinishReason(fr) {
			if g.abnormalFinish == "" {
				g.abnormalFinish = strings.ToLower(strings.TrimSpace(fr))
			}
		}
		for _, tc := range choice.Get("delta.tool_calls").Array() {
			g.noteToolCallDelta(tc)
		}
	}
}

// noteToolCallDelta 累积一个 tool_calls 分片：键规则 index → id → 最近调用（缺省 i:0），
// name 取首个非空分片，arguments 顺序拼接。
func (g *workbuddyStreamGuard) noteToolCallDelta(tc gjson.Result) {
	key := ""
	if idx := tc.Get("index"); idx.Exists() && idx.Type != gjson.Null {
		key = "i:" + strings.TrimSpace(idx.String())
	} else if id := strings.TrimSpace(tc.Get("id").String()); id != "" {
		key = "id:" + id
	} else if g.lastToolKey != "" {
		key = g.lastToolKey
	} else {
		key = "i:0"
	}
	if g.toolArg == nil {
		g.toolArg = map[string]string{}
		g.toolName = map[string]string{}
	}
	if _, exists := g.toolArg[key]; !exists {
		g.toolSeq = append(g.toolSeq, key)
	}
	fn := tc.Get("function")
	if name := fn.Get("name").String(); name != "" && g.toolName[key] == "" {
		g.toolName[key] = name
	}
	g.toolArg[key] += fn.Get("arguments").String()
	g.lastToolKey = key
}

// incompleteTools 返回缺非空 name 或参数非空且非法 JSON 的工具标签（按首次出现顺序）。
func (g *workbuddyStreamGuard) incompleteTools() []string {
	if g == nil || len(g.toolSeq) == 0 {
		return nil
	}
	var out []string
	for _, k := range g.toolSeq {
		args := strings.TrimSpace(g.toolArg[k])
		if g.toolName[k] != "" && (args == "" || json.Valid([]byte(args))) {
			continue
		}
		label := g.toolName[k]
		if label == "" {
			label = k
		}
		out = append(out, label)
	}
	return out
}

// failureReason 非空表示该流不应按干净正常终态收尾。
func (g *workbuddyStreamGuard) failureReason() string {
	if g == nil {
		return ""
	}
	if g.abnormalFinish != "" {
		return "workbuddy upstream abnormal finish_reason: " + g.abnormalFinish
	}
	if inc := g.incompleteTools(); len(inc) > 0 {
		return "workbuddy incomplete tool call arguments: " + strings.Join(inc, ", ")
	}
	return ""
}

func (g *workbuddyStreamGuard) failed() bool {
	return g.failureReason() != ""
}
