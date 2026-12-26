package trae

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// AgentV3Options agent v3 出站请求组装与请求头参数。
type AgentV3Options struct {
	// JWT 账号 Cloud-IDE-JWT（裸 token 或带 "Cloud-IDE-JWT " 前缀均可，内部统一归一）。
	JWT string
	// UserID 账号 uid（body.user_id / X-Uid，也是 unique_user_id 的回落）。
	UserID string
	// DeviceID 账号设备 ID（body.device_id / X-Device-Id / unique_user_id 优先值）。
	DeviceID string
	// MachineID 账号机器 ID（X-Machine-Id）。
	MachineID string
	// Version 显式覆盖 v3 IDE 版本；空则取 env BUDDY_SWITCH_TRAE_V3_IDE_VERSION > 常量 3.4.38。
	// Go 服务端不做本机客户端版本探测。
	Version string
	// VersionCode 显式覆盖 v3 版本码；空则取 env BUDDY_SWITCH_TRAE_V3_IDE_VERSION_CODE > 常量 20261124。
	VersionCode string

	// Pin X-Request-Pin（SealAgentV3Payload / SealAgentV3 返回的 saltHex）。仅 AgentV3Headers 用。
	Pin string
	// AtSec X-Requested-At（加封所用的秒级时间戳，AAD 原文）。仅 AgentV3Headers 用。
	AtSec int64
	// NowMs 毫秒时间戳：AgentV3Headers 用于 X-Requested-At-Ms；BuildAgentV3Body 用于北京时间。
	// 0（或负值）时取当前时间。
	NowMs int64
}

func resolveAgentV3Version(override string) string {
	if v := strings.TrimSpace(override); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv(v3EnvIDEVersion)); v != "" {
		return v
	}
	return v3DefaultIDEVersion
}

func resolveAgentV3VersionCode(override string) string {
	if v := strings.TrimSpace(override); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv(v3EnvIDEVersionCode)); v != "" {
		return v
	}
	return v3DefaultIDEVersionCode
}

// AgentV3Headers 生成 v3 出站请求头（源 agent_v3.rs v3_headers；与 llm_utils_chat 头独立）。
// 返回的 map 可直接逐个 req.Header.Set(k, v) 设置到 *http.Request。
func AgentV3Headers(opts AgentV3Options) map[string]string {
	jwt := NormalizeJWT(opts.JWT)
	version := resolveAgentV3Version(opts.Version)
	versionCode := resolveAgentV3VersionCode(opts.VersionCode)
	// 与源一致：trace = 两个 UUID simple 各前 16 hex 拼接；span = 第三个 UUID simple 前 16 hex。
	trace := RandomHex(8) + RandomHex(8)
	span := RandomHex(8)
	reqUUID := newUUIDLike()
	nowMs := opts.NowMs
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	return map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "text/event-stream",
		"Accept-Encoding":      "identity",
		"User-Agent":           "TraeClient/TTNet",
		"Authorization":        jwtPrefix + jwt,
		"X-Cloudide-Token":     jwt,
		"X-Ide-Token":          jwt,
		"X-Uid":                opts.UserID,
		"X-App-Id":             ChatAppID,
		"App-Version":          version,
		"X-App-Version":        version,
		"X-Ide-Version":        version,
		"X-Ide-Version-Code":   versionCode,
		"X-App-Version-Code":   versionCode,
		"X-Ide-Version-Type":   "stable",
		"X-Plugin-Channel":     v3PluginChannel,
		"Package-Type":         "stable_cn",
		"X-Device-Id":          opts.DeviceID,
		"X-Machine-Id":         opts.MachineID,
		"X-Device-Type":        "windows",
		"X-Device-Cpu":         "Intel",
		"X-OS-Version":         "Windows 11 Pro",
		"X-Device-Brand":       "All%20Series",
		"Request-Traffic-Type": "prod",
		"X-User-Region":        "CN",
		"X-Harness":            "1",
		"X-Bridge-Transport":   "aha",
		"X-Agent-Host-Type":    "0",
		"X-Lgw-Req-Sdk-Type":   "3",
		"X-Custom-Trace-Id":    trace,
		"Traceparent":          "00-" + trace + "-" + span + "-01",
		"X-Flow-Traceparent":   "04-" + trace + "-" + span + "-01",
		"X-Request-Id":         "req_" + reqUUID,
		"X-Trae-Request-Id":    reqUUID,
		"X-Request-Pin":        opts.Pin,
		"X-Requested-At":       strconv.FormatInt(opts.AtSec, 10),
		"X-Requested-At-Ms":    strconv.FormatInt(nowMs, 10),
	}
}
