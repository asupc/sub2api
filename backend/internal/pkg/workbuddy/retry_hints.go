// retry_hints.go 请求级重试抢救判据与修复纯函数（供网关层直接调用，不做全局模型记忆）。
package workbuddy

import (
	"encoding/json"
	"regexp"
	"strings"
)

var afterToolsRefusedRE = regexp.MustCompile(afterToolsRefusedRegex)

// IsModelParamInvalid 报告上游错误 body 是否属于 11133 model_param_invalid 家族：
// code 标记 11133，或含 model_param_invalid / invalid request parameters /
// request parameters do not meet the current model requirements（子串字面量字节级
// 提取自 panel hint.go isModelParamInvalid）。11103（后端未启用）等其他码不算在内。
// 仅供网关侧「同号重试一次（保留前缀缓存，不轮转不罚号）」区分偶发 11133 用。
func IsModelParamInvalid(body string) bool {
	lower := strings.ToLower(body)
	if codeMarker(lower, fpModelParamInvalidCode) {
		return true
	}
	for _, sub := range fpModelParamInvalidSubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

// IsAfterToolsRefused 报告响应体是否为 11153「工具结果后须以 user 消息结尾」拒绝
// （识别 must end with a user message 文案或 code 11153；正则字节提取自 panel aftertools.go）。
func IsAfterToolsRefused(body string) bool {
	return afterToolsRefusedRE.MatchString(body)
}

// ReplyAfterTools 对 11153 形态 body 做请求级修复（panel aftertools.go ReplyAfterTools）：
// 仅当 messages 尾部是连续若干 user 且紧邻其前的非 user 消息是 tool 时，在最后一条
// tool 与尾部 user 之间插入 {"role":"assistant","content":""}，返回 (新 body, true)。
// 其余形态（非 JSON / 无 messages / 尾部非 user / 全 user / 前条非 tool）一律不碰，
// 返回 (nil, false) —— 调用方在 ok==false 时继续使用原 body。不做进程级 model 记忆。
func ReplyAfterTools(body []byte) ([]byte, bool) {
	if len(body) == 0 {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, false
	}
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return nil, false
	}
	i := len(msgs) - 1
	for i >= 0 {
		m, _ := msgs[i].(map[string]any)
		if role, _ := m["role"].(string); !strings.EqualFold(strings.TrimSpace(role), "user") {
			break
		}
		i--
	}
	if i == len(msgs)-1 || i < 0 {
		return nil, false
	}
	last, _ := msgs[i].(map[string]any)
	if role, _ := last["role"].(string); !strings.EqualFold(strings.TrimSpace(role), "tool") {
		return nil, false
	}
	insert := map[string]any{"role": "assistant", "content": ""}
	out := make([]any, 0, len(msgs)+1)
	out = append(out, msgs[:i+1]...)
	out = append(out, insert)
	out = append(out, msgs[i+1:]...)
	obj["messages"] = out
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, false
	}
	return raw, true
}
