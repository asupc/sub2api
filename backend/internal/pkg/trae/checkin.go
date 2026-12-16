package trae

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// 上游签到业务码（trae-workbuddy-switch checkin.rs）：
//   - 9095 今日已签到 → 当日终态 done（成功侧）；
//   - 9074 设备被拒 → 当日终态 ineligible（不再重试，避免叠加风控）。
const (
	CheckinCodeAlready        int64 = 9095
	CheckinCodeDeviceRejected int64 = 9074
)

// 签到当日终态取值（存 account.extra["trae_checkin_terminal"]）。
const (
	CheckinTerminalDone       = "done"
	CheckinTerminalIneligible = "ineligible"
)

// 签到设备来源标签。
const (
	CheckinDeviceSourceClient  = "client"
	CheckinDeviceSourceDerived = "derived"
)

// CheckinStatusResult 签到状态预检结果（POST checkin_credits/status，体 `{}`）。
type CheckinStatusResult struct {
	// HTTPStatus 原始 HTTP 状态码（网络失败为 0）。
	HTTPStatus int `json:"http_status"`
	// Code 业务码（0 = 成功；nil 形态用 CodeValid 区分）。
	Code    int64 `json:"code"`
	HasCode bool  `json:"has_code"`
	// CheckedIn 今日是否已签到（HasCheckedIn=false 表示响应未给出该字段）。
	CheckedIn    bool `json:"checked_in"`
	HasCheckedIn bool `json:"has_checked_in"`
	// Credits 签到可获得的积分额度。
	Credits int64 `json:"credits"`
	// Message 上游文案。
	Message string `json:"message"`
}

// OK 业务是否成功（code == 0）。
func (r *CheckinStatusResult) OK() bool {
	return r.HasCode && r.Code == 0
}

// ClaimResult 签到 claim 结果（POST checkin_credits/claim，体 `{"req_source":1}`）。
type ClaimResult struct {
	// HTTPStatus 原始 HTTP 状态码（网络失败为 0，可据此分类错误 / 判断可重试）。
	HTTPStatus int `json:"http_status"`
	// Code 业务码；HasCode=false 且 HTTPStatus=0 表示网络层失败（可重试）。
	Code    int64 `json:"code"`
	HasCode bool  `json:"has_code"`
	// Message 上游文案。
	Message string `json:"message"`
	// Credits claim 响应里的标准 credits（原始留痕，缺失为 nil）。
	Credits *int64 `json:"credits,omitempty"`
	// ExtraCredits claim 响应里的 extra_credits（原始留痕，生效时优先于 credits）。
	ExtraCredits *int64 `json:"extra_credits,omitempty"`
}

// OK 业务是否成功（code == 0）。
func (r *ClaimResult) OK() bool {
	return r.HasCode && r.Code == 0
}

// EffectiveCredits 返回本次签到生效积分（extra_credits > credits > fallback）。
func (r *ClaimResult) EffectiveCredits(fallback int64) int64 {
	if r != nil {
		if r.ExtraCredits != nil {
			return *r.ExtraCredits
		}
		if r.Credits != nil {
			return *r.Credits
		}
	}
	return fallback
}

// CheckinClaimBody 是签到 claim 的固定请求体（对齐客户端插件：req_source=1）。
const CheckinClaimBody = `{"req_source":1}`

// CheckinStatus 调状态接口做预检：判断今日是否已签到、签到可得额度。
// 预检失败不阻断 claim——预检只是优化，上游状态接口偶发不可用时直接 claim 仍可能成功。
func CheckinStatus(ctx context.Context, httpClient *http.Client, variant Variant,
	jwtValue string, device DeviceIdentity) (*CheckinStatusResult, error) {

	status, body, err := postAccountBaseParsed(ctx, httpClient, variant, CheckinStatusPath, jwtValue, device)
	if err != nil {
		return nil, err
	}
	result := &CheckinStatusResult{HTTPStatus: status}
	if code, ok := lenientInt64(body["code"]); ok {
		result.Code, result.HasCode = code, true
	}
	if checked, ok := body["checked_in"].(bool); ok {
		result.CheckedIn, result.HasCheckedIn = checked, true
	}
	if credits, ok := lenientInt64(body["credits"]); ok {
		result.Credits = credits
	}
	result.Message, _ = body["message"].(string)
	if !result.OK() && result.Message == "" {
		result.Message = fmt.Sprintf("HTTP %d", status)
	}
	return result, nil
}

// CheckinClaim 调签到接口执行签到（请求体固定 `{"req_source":1}`）。
//
// 仅网络层异常值得重试（业务失败重试是有害的：「套餐额度限制」「会话失效」
// 这类结果不会因重试而改变，反而成倍增加上游请求、触发风控）——
// 调用方可通过 HTTPStatus == 0 && !HasCode 判定网络层失败。
//
// 注意：code == 0 只代表 claim 请求被受理，最终是否成功必须由调用方再读回
// status 且 checked_in == true 确认（见 trae_ops_service.runCheckin）。
func CheckinClaim(ctx context.Context, httpClient *http.Client, variant Variant,
	jwtValue string, device DeviceIdentity) (*ClaimResult, error) {

	status, body := postAccountBaseBody(ctx, httpClient, variant, CheckinPath, jwtValue, device, CheckinClaimBody)
	if status == 0 {
		// 网络层失败：无业务码，调用方据此判定「可重试」。
		return &ClaimResult{HTTPStatus: 0, Message: body}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		snippet := body
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		// 非 JSON 响应视为业务失败（避免被当成网络错误反复重试）。
		return &ClaimResult{
			HTTPStatus: status,
			Message:    fmt.Sprintf("HTTP %d: 非 JSON 响应: %s", status, snippet),
		}, nil
	}
	result := &ClaimResult{HTTPStatus: status}
	if code, ok := lenientInt64(parsed["code"]); ok {
		result.Code, result.HasCode = code, true
	}
	result.Message, _ = parsed["message"].(string)
	if result.Message == "" {
		result.Message = fmt.Sprintf("HTTP %d", status)
	}
	result.Credits = claimCreditField(parsed, "credits")
	result.ExtraCredits = claimCreditField(parsed, "extra_credits")
	return result, nil
}

// claimCreditField 从 claim 响应解析 credits / extra_credits：兼容顶层与 data
// 嵌套两种形态，数值接受 JSON number 或数字字符串（源 checkin.rs claim_credit_fields）。
func claimCreditField(body map[string]any, key string) *int64 {
	if value, ok := lenientInt64(body[key]); ok {
		return &value
	}
	if data, ok := body["data"].(map[string]any); ok {
		if value, ok := lenientInt64(data[key]); ok {
			return &value
		}
	}
	return nil
}

// lenientInt64 解析数值：JSON number（float64）或数字字符串。
func lenientInt64(v any) (int64, bool) {
	switch value := v.(type) {
	case float64:
		return int64(value), true
	case int64:
		return value, true
	case int:
		return int64(value), true
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return n, true
		}
		if f, err := value.Float64(); err == nil {
			return int64(f), true
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

// ClientDeviceIDLen 客户端 storage.json 里 icube-dc 设备号的固定长度（15 位十进制）。
const ClientDeviceIDLen = 15

// IsClientDeviceID 判断设备号是否为客户端 icube-dc 形态（15 位 ASCII 数字）。
func IsClientDeviceID(deviceID string) bool {
	deviceID = strings.TrimSpace(deviceID)
	if len(deviceID) != ClientDeviceIDLen {
		return false
	}
	for i := 0; i < len(deviceID); i++ {
		if deviceID[i] < '0' || deviceID[i] > '9' {
			return false
		}
	}
	return true
}

// DeriveDeviceID 从 UID 确定性派生逐账号设备号（签到回落用）。
func DeriveDeviceID(uid string) string {
	return deriveDeviceID("trae:device:", uid)
}

// ResolveCheckinDevice 解析签到设备身份（源 checkin.rs resolve_checkin_device 语义）：
//   - 存储设备号为空、或同一变体内多个账号共用同一设备号（机器级 icube-dc）时，
//     回落逐账号确定性派生设备（避免多账号共用 x-device-id 被上游按设备限签）；
//   - 否则沿用账号自己的存储设备号（15 位客户端设备来源标记为 client）。
//
// shared 由调用方按同变体账号列表计算（其它账号存在相同非空 device_id）。
func ResolveCheckinDevice(uid, storedDeviceID string, shared bool) (DeviceIdentity, string) {
	stored := strings.TrimSpace(storedDeviceID)
	source := CheckinDeviceSourceDerived
	if stored != "" && !shared {
		if IsClientDeviceID(stored) {
			source = CheckinDeviceSourceClient
		}
		return DeviceIdentity{DeviceID: stored, MarketUserID: uid}, source
	}
	return DeviceIdentity{DeviceID: DeriveDeviceID(uid), MarketUserID: uid}, CheckinDeviceSourceDerived
}
