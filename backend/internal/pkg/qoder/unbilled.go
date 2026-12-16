package qoder

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 未计费回答提示（移植 trae-workbuddy-switch 38ad571 / qoder payload.rs）。
// 只作为旁路提示，不改状态码、不改正文与 usage；billable 字段缺失一律不判。
const (
	UnbilledWarningHeader = "x-buddy-switch-unbilled-model"
	UnbilledWarningField  = "x_buddy_switch_unbilled_model"
)

const unbilledHintTemplate = "上游对模型 `%s`（%s）的这次回答未计费（usage.billable=false，credits=0）。这通常说明该名字不在官方模型清单里：上游没有按它计费，可能并没有真的用到你要的模型。可用 id 见 `GET /v1/models`（统一网关需带命名空间前缀，如 `qoder-global/…`）"

// UsageIsUnbilled 仅当上游 usage 显式给出 billable=false 时为真。
func UsageIsUnbilled(usage map[string]any) bool {
	if usage == nil {
		return false
	}
	v, ok := usage["billable"].(bool)
	return ok && !v
}

// UnbilledHint 生成带请求模型与作用域的未计费可读提示。
func UnbilledHint(model, realm string) string {
	scope := "Qoder 国际版"
	if strings.EqualFold(strings.TrimSpace(realm), "cn") {
		scope = "Qoder 国内版"
	}
	return fmt.Sprintf(unbilledHintTemplate, model, scope)
}

// UnbilledHeaderValue 把模型名限制为可见 ASCII；非常规模型名回落 true。
func UnbilledHeaderValue(model string) string {
	if model == "" {
		return "true"
	}
	for i := 0; i < len(model); i++ {
		if model[i] < 0x20 || model[i] > 0x7e {
			return "true"
		}
	}
	return model
}

// PatchUnbilledField 在非流式响应对象上附加未计费提示字段（就地插入）。
func PatchUnbilledField(payload map[string]any, usage map[string]any, model, realm string) {
	if payload == nil || !UsageIsUnbilled(usage) {
		return
	}
	payload[UnbilledWarningField] = UnbilledHint(model, realm)
}

// PatchUnbilledSSEFrame 仅在带 usage 且 billable=false 的帧上附加提示字段，
// 其余帧（含 [DONE]、计费帧、错误帧）逐字节原样返回。
func PatchUnbilledSSEFrame(frame []byte, model, realm string) []byte {
	text := string(frame)
	if !strings.HasPrefix(text, "data: ") {
		return frame
	}
	data := strings.TrimSpace(strings.TrimPrefix(text, "data: "))
	if data == "[DONE]" || !strings.Contains(data, "billable") {
		return frame
	}
	var chunk map[string]any
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return frame
	}
	usage, _ := chunk["usage"].(map[string]any)
	if !UsageIsUnbilled(usage) {
		return frame
	}
	chunk[UnbilledWarningField] = UnbilledHint(model, realm)
	out, err := json.Marshal(chunk)
	if err != nil {
		return frame
	}
	return []byte("data: " + string(out) + "\n\n")
}
