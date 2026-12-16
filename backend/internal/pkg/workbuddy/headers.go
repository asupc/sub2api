// headers.go 构造四类上游请求头（common / chat / billing / refresh）。
//
// 移植自 workbuddy2api-panel internal/upstream/headers.go。规则来源为该项目的
// docs/api-reference.md 与官方客户端逆向（版本号逐字对齐官方分发包）。
package workbuddy

import (
	"os"
	"runtime"

	cryptorand "crypto/rand"
	"encoding/hex"
	"fmt"
	mathrand "math/rand/v2"
	"net/http"
	"strings"
)

// 版本常量（出站 UA 与 X-IDE-Version 用）。
const (
	// defaultClientVersionCN / defaultClientVersionGlobal 出站 WorkBuddy 桌面端
	// 版本段，按 realm 切换（panel 2fa6876：2026-11-16 按 5.11.3 分发包复核，
	// CN 5.11.3 / global 5.9.4）。Credentials.ClientVersion 可覆盖。
	defaultClientVersionCN     = "5.12.3"
	defaultClientVersionGlobal = "5.12.4"
	// defaultCliVersionCN / defaultCliVersionGlobal 出站 UA 中 `CLI/<ver>` 段 =
	// 各分发包内置 @genie/agent-cli，随包走（CN 5.11.3 带 2.176.0；国际分包
	// 最新仍 5.9.4 带 2.165.0）。Credentials.CLIVersion 可覆盖。
	defaultCliVersionCN     = "2.181.0"
	defaultCliVersionGlobal = "2.181.0"
	// defaultSDKVersion / defaultNodeVersion 桌面 chat 兼容档（WB_DESKTOP_CHAT_COMPAT）
	// 的 x-stainless-* SDK 指纹版本（hub sdk / node，OpenAI Node SDK 6.25.0 默认值）。
	defaultSDKVersion  = "6.25.0"
	defaultNodeVersion = "v22.21.1"

	// defaultClientIdentityPlatform / defaultClientIdentityProduct 5.11.3 桌面端
	// X-Client-* 三头里的两段固定值（panel 96265d7，2026-11-18 真机 130 次命中无一
	// 例外：windows / WorkBuddy）。版本段不在这里，走 clientVersion（可覆盖）。
	defaultClientIdentityPlatform      = "windows"
	defaultClientIdentityProduct       = "WorkBuddy"
	defaultClientIdentityProductGlobal = "workbuddy-ai"
)

// Origin/Referer 基础域（按 realm 切换）。
const (
	originRefererCN     = "https://www.workbuddy.cn"
	originRefererGlobal = "https://www.workbuddy.ai"
)

// originRefererFor 按账号 realm 返回 Origin/Referer 基础域：
// global → https://www.workbuddy.ai；cn → https://www.codebuddy.cn。
func originRefererFor(c Credentials) string {
	if c.IsGlobal() {
		return originRefererGlobal
	}
	return originRefererCN
}

// acceptLanguageFor 官方桌面端 RPC 层不发 Accept-Language；保留历史单值 "zh"。
func acceptLanguageFor(c Credentials) string {
	return "zh"
}

// clientVersion 生效的 WorkBuddy 桌面端版本：Credentials.ClientVersion 非空则取之，
// 否则按 realm 取内置默认（CN / global 版本号不同）。
func clientVersion(c Credentials) string {
	if c.ClientVersion != "" {
		return c.ClientVersion
	}
	if c.IsGlobal() {
		return defaultClientVersionGlobal
	}
	return defaultClientVersionCN
}

// cliVersion 生效的 CLI 版本：Credentials.CLIVersion 非空则取之，否则按
// realm 取内置默认（两个分发包的 CLI 档不同）。
func cliVersion(c Credentials) string {
	if c.CLIVersion != "" {
		return c.CLIVersion
	}
	if c.IsGlobal() {
		return defaultCliVersionGlobal
	}
	return defaultCliVersionCN
}

// injectClientIdentityHeaders 注入 5.11.3 桌面端新增的 X-Client-* 三头。
//
// **只对国内版发，国际版一律不发**（panel 96265d7 / issue #257 的隔离口径）：
// 国际分发包停在 5.9.4，app.asar 里没有 proxy-env2 的 registerOutboundHeaderProvider，
// 官方国际客户端从不发这三个头；把国内 5.11.3 的形态套到国际链路等于给那条链加一层
// 它不存在的指纹。版本段跟随 clientVersion（config 可覆盖）。
//
// 依据（2026-11-18 真机抓包）：三个头恒同现，取值固定；覆盖范围是全局 axios/undici
// 拦截器，按 origin 判定而非路径——/v2/chat/completions、/v3/config、report、billing
// 全带。头序不作为指纹（官方自身三族各异，Go 落盘按字典序）。
//
// X-Device-Token 不在这里补：取值只有客户端 Turing SDK 能产，账号配置了
// device_token 时由 BillingHeaders 的既有注入点带上。
func injectClientIdentityHeaders(req *http.Request, c Credentials) {
	product := defaultClientIdentityProduct
	if c.IsGlobal() {
		product = defaultClientIdentityProductGlobal
	}
	req.Header.Set("X-Client-Version", clientVersion(c))
	req.Header.Set("X-Client-Platform", defaultClientIdentityPlatform)
	req.Header.Set("X-Client-Product", product)
}

// defaultWorkBuddyUA 组装默认客户端出站 UA（官方桌面端 buildUserAgent 形状）：
// `WorkBuddy/<clientVersion> <platform>/<clientVersion> CLI/<cliVersion>`。
// 平台段（第二段）按 realm 切换——CN 用 applicationName 同值 `WorkBuddy`，
// global 用官方国际版 applicationName `workbuddy-ai`（hub wb_identity.py
// desktop_ua，5.9.4 国际版桌面客户端：`WorkBuddy/5.9.4 workbuddy-ai/5.9.4
// CLI/2.165.0`）。
//
// 风控注意：平台段送错可能触发上游 403 code 11140 "request illegal" 风控。
// 官方无任何 UA 随机化，故默认确定性。
func defaultWorkBuddyUA(c Credentials) string {
	platform := "WorkBuddy"
	if c.IsGlobal() {
		platform = "workbuddy-ai"
	}
	return "WorkBuddy/" + clientVersion(c) + " " + platform + "/" + clientVersion(c) + " CLI/" + cliVersion(c)
}

// userAgent 返回客户端出站路径（chat/refresh/模型目录）的 UA。
// 优先级：Credentials.UserAgent 显式覆盖 > 按 realm 的默认三段式。
func userAgent(c Credentials) string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return defaultWorkBuddyUA(c)
}

// rpcUA 出站 RPC/REST 层 UA：global 首段为 slug `workbuddy-ai`，CN 为 `WorkBuddy`。
func rpcUA(c Credentials) string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	brand := "WorkBuddy"
	if c.IsGlobal() {
		brand = "workbuddy-ai"
	}
	ver := clientVersion(c)
	return brand + "/" + ver + " " + brand + "/" + ver + " CLI/" + cliVersion(c)
}

// billingUA billing 域出站 UA：桌面端 billing 层走 axios 实例。
func billingUA(c Credentials) string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return "axios/1.16.1"
}

// isCheckinPath 签到族（每日签到 / 签到活动状态）两条 billing 路径。
func isCheckinPath(p string) bool {
	return strings.HasSuffix(p, "/billing/meter/daily-checkin") ||
		strings.HasSuffix(p, "/billing/meter/checkin-activity-status")
}

// billingUserAgentByPath 5.12.0 起 CN 签到族两条路径用客户端串 WorkBuddy/<ver>。
func billingUserAgentByPath(req *http.Request, c Credentials) string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	if !c.IsGlobal() && req != nil && req.URL != nil && isCheckinPath(req.URL.Path) {
		return "WorkBuddy/" + clientVersion(c)
	}
	return billingUA(c)
}

// CommonHeaders 设置所有 API 共享的请求头（chat/billing 域请求的基底）。
func CommonHeaders(req *http.Request, c Credentials) {
	commonHeaders(req, c, false)
}

// commonHeaders CommonHeaders 的兼容档实现。sdkProfile=true（桌面 chat 兼容档，
// hub #643 WB_DESKTOP_CHAT_COMPAT）时**去掉浏览器系请求头**：X-Requested-With /
// Origin / Referer / X-CodeBuddy-Request / Accept-Language / X-Machine-ID /
// X-Session-ID——官方桌面 chat 由内置 CLI（OpenAI Node SDK）发出，浏览器头一个都
// 没有。只影响 chat 出站；billing / refresh / 模型目录走 CommonHeaders 不变。
func commonHeaders(req *http.Request, c Credentials, sdkProfile bool) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("Accept-Encoding", "gzip, compress, deflate, br")
	req.Header.Set("User-Agent", rpcUA(c))
	injectClientIdentityHeaders(req, c)
}

// desktopChatCompatEnabled 桌面 chat 可选协议一致性开关（hub #643）：
// 仅进程环境 WB_DESKTOP_CHAT_COMPAT=1 显式开启（默认关闭，行为与旧版一致）。
// 开启后仅桌面 chat 出站改走 SDK profile（去浏览器头 + x-stainless-* + B3 parent）；
// CLI/VSCode 形态、计费 REST、请求体、设备 token 与退避逻辑均不变。这是协议形态
// 对齐，不是 TLS 指纹模拟、也不构成免封保证。
func desktopChatCompatEnabled() bool {
	return strings.TrimSpace(os.Getenv("WB_DESKTOP_CHAT_COMPAT")) == "1"
}

// privateDataValue X-Private-Data 取值（hub #516）：WB_PRIVATE_DATA=true|false
// 显式覆盖；auto/缺省 = 官方桌面端默认 "true"（个人号 false / 企业号 true 的口径
// 属 CLI 身份，本包只模拟桌面身份，取桌面默认）。
func privateDataValue() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WB_PRIVATE_DATA"))) {
	case "true":
		return "true"
	case "false":
		return "false"
	}
	return "true"
}

// identityOS / identityArch / identityNodeVersion x-stainless-* 的宿主元数据
// （hub _identity_os/_identity_arch/node 版本）：环境变量 WB_IDENTITY_OS /
// WB_IDENTITY_ARCH / WB_IDENTITY_NODE_VERSION 可覆盖（与 TLS/网络栈同源取宿主
// 默认），固定值兜底保证确定性。
func identityOS() string {
	if v := strings.TrimSpace(os.Getenv("WB_IDENTITY_OS")); v != "" {
		return v
	}
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "MacOS"
	default:
		return "Linux"
	}
}

func identityArch() string {
	if v := strings.TrimSpace(os.Getenv("WB_IDENTITY_ARCH")); v != "" {
		return v
	}
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	case "386":
		return "ia32"
	default:
		return "x64"
	}
}

func identityNodeVersion() string {
	if v := strings.TrimSpace(os.Getenv("WB_IDENTITY_NODE_VERSION")); v != "" {
		return v
	}
	return defaultNodeVersion
}

// injectSDKRuntimeHeaders 注入 OpenAI Node SDK 的 x-stainless-* 指纹族（hub
// cli_stainless_headers，桌面兼容档去掉 x-stainless-timeout——桌面请求预算未核实，
// 不照抄 CLI 的值）。头名按官方 wire 小写（SDK Headers 迭代时键已小写化），
// 直写 map 绕过 Go 的规范化。
func injectSDKRuntimeHeaders(req *http.Request) {
	req.Header["x-stainless-lang"] = []string{"js"}
	req.Header["x-stainless-package-version"] = []string{defaultSDKVersion}
	req.Header["x-stainless-os"] = []string{identityOS()}
	req.Header["x-stainless-arch"] = []string{identityArch()}
	req.Header["x-stainless-runtime"] = []string{"node"}
	req.Header["x-stainless-runtime-version"] = []string{identityNodeVersion()}
	req.Header["x-stainless-retry-count"] = []string{"0"}
}

// ChatMeta 一次 chat 出站的会话头族元数据（后台按 X-Conversation-Request-ID
// 聚合请求：官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID）。
// 调用方在轮转循环外生成 conversationRequestID，循环内每次出站复用同值；
// TraceID 透传入站值（空 = 回落 conversationRequestID）。
// messageID（消息级，每条独立）由 ChatHeaders 内部生成，无需外部可见。
type ChatMeta struct {
	// ConversationID X-Conversation-ID：body 提取的入站值；空则由 injectConversationHeaders
	// 生成 32 hex 补发（2026-10-26 起恒发——国际端点收紧通道校验后，缺 X-Conversation-ID
	// 会 400/11-128 "conversation id missing"，见 workbuddy2api-panel 7a8b7a7）。
	ConversationID string
	// CacheKeyID 显式会话头派生键（X-BuddyHub-Session-ID），ConversationID 缺省时
	// 用作 X-Conversation-ID 的稳定来源（W9）。
	CacheKeyID string
	// ConversationRequestID X-Conversation-Request-ID / X-Root-Request-ID：聚合主键，必发。
	ConversationRequestID string
	// TraceID X-Trace-ID：入站透传值，空则回落 conversationRequestID。
	TraceID string
}

// ChatHeaders 在 CommonHeaders 之上加 chat 专属的账号头。
// 缺省字段用 X-No-* 约定（与 CodeBuddy 官方 CLI 一致）。
func ChatHeaders(req *http.Request, c Credentials, meta ChatMeta) {
	compat := desktopChatCompatEnabled()
	commonHeaders(req, c, compat)
	req.Header.Del("Origin")
	req.Header.Del("Referer")
	req.Header.Del("Accept-Language")
	req.Header.Del("X-Machine-ID")
	req.Header.Del("X-Session-ID")
	req.Header.Del("Accept-Encoding")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent(c))
	if compat {
		injectSDKRuntimeHeaders(req)
	} else {
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		req.Header.Set("X-CodeBuddy-Request", "1")
	}
	if c.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	} else {
		req.Header.Set("X-No-Authorization", "true")
	}
	if c.UID != "" {
		req.Header.Set("X-User-Id", c.UID)
	} else {
		req.Header.Set("X-No-User-Id", "true")
	}
	// 安全红线：绝不在 chat 请求里携带 X-Refresh-Token。
	// 企业/域头：只发有值的；CN 恒发 X-Domain（auth domain 优先，否则官方默认主机）。
	if !c.IsGlobal() {
		if c.EnterpriseID != "" {
			req.Header.Set("X-Enterprise-Id", c.EnterpriseID)
		}
		domain := strings.TrimSpace(c.Domain)
		if domain == "" {
			domain = "www.workbuddy.cn"
		}
		req.Header.Set("X-Domain", domain)
	} else {
		req.Header.Set("X-Domain", "www.workbuddy.ai")
	}
	injectAttribution(req, c)
	if c.DeviceToken != "" {
		req.Header.Set("X-Device-Token", c.DeviceToken)
	}
	injectConversationHeaders(req, meta, compat)
}

// injectAttribution 注入用量归属头（X-Agent-Purpose / X-IDE-* / X-Product）。
// 仅 chat/completions 路径生效。默认对齐官方桌面端：X-Agent-Purpose="conversation"
// + X-IDE-Name/Type="WorkBuddy" + X-IDE-Version=客户端版本 + X-Product="SaaS"。
// X-Product 官方值是 "SaaS"（hub wb_identity.py 三套身份统一；"WorkBuddy" 为旧
// 自创组合，属渠道指纹差异，hub v1.5.0 修正）。
func injectAttribution(req *http.Request, c Credentials) {
	req.Header.Set("X-Agent-Purpose", "conversation")
	req.Header.Set("X-IDE-Name", "WorkBuddy")
	req.Header.Set("X-IDE-Type", "WorkBuddy")
	req.Header.Set("X-IDE-Version", clientVersion(c))
	req.Header.Set("X-Product", "SaaS")
	// X-Private-Data 数据用途声明（hub #516）：官方桌面端默认 "true"；
	// WB_PRIVATE_DATA=true|false 显式覆盖（auto/缺省 = 官方默认）。
	req.Header.Set("X-Private-Data", privateDataValue())
}

// injectConversationHeaders 注入官方客户端会话头族（后台聚合）。
// 头族分四层，各司其职：
//   - X-Conversation-ID：会话级，多轮稳定（body 的 conversationId）。**恒发**：
//     入站没带时本级补一个 32 hex（workbuddy2api-panel 7a8b7a7——国际端点收紧
//     通道校验后缺该头直接 400/11-128 "conversation id missing"，透传优先的旧
//     口径不再安全）。
//   - X-Conversation-Request-ID：对话轮级聚合主键，必发。一次 user send 内的
//     所有 tool call/重试/换号/降级复用同一个 → 后台按它聚合成一条（不再碎片化）。
//   - X-Conversation-Message-ID = X-Request-ID：消息级，每条独立（32 位 hex）。
//   - X-Root-Request-ID：= conversationRequestID（根请求追踪）。
//   - X-Trace-ID：入站透传或 = conversationRequestID。
//   - X-B3-TraceId / X-B3-SpanId / X-B3-Sampled：链路族。B3 规范只认 16/32 hex
//     TraceId 与 16 hex SpanId；入站 conversationRequestID 非法时 TraceId 回落
//     messageID（恒 32 hex），SpanId 取 messageID[:16]（每消息新）。
func injectConversationHeaders(req *http.Request, meta ChatMeta, sdkProfile bool) {
	convReqID := meta.ConversationRequestID
	if convReqID == "" {
		// 零值 meta 也要保证聚合主键必发：本级补一个 32 hex。
		convReqID = NewMessageID()
	}
	messageID := NewMessageID()
	conversationID := meta.ConversationID
	if conversationID == "" {
		conversationID = strings.TrimSpace(meta.CacheKeyID)
	}
	if conversationID == "" {
		conversationID = NewMessageID()
	}
	req.Header.Set("X-Conversation-ID", conversationID)
	req.Header.Set("X-Conversation-Request-ID", convReqID)
	req.Header.Set("X-Conversation-Message-ID", messageID)
	req.Header.Set("X-Request-ID", messageID)
	req.Header.Set("X-Root-Request-ID", convReqID)
	traceID := meta.TraceID
	if traceID == "" {
		traceID = convReqID
	}
	req.Header.Set("X-Trace-ID", traceID)
	b3Trace := convReqID
	if !validTraceID(b3Trace) {
		b3Trace = messageID // 非法 B3 TraceId → 回落恒 32 hex 的消息级 ID
	}
	req.Header.Set("X-B3-TraceId", b3Trace)
	req.Header.Set("X-B3-SpanId", messageID[:16])
	req.Header.Set("X-B3-Sampled", "1")
	if sdkProfile {
		// 兼容档（hub trace_headers(with_parent=True)）：补 X-B3-ParentSpanId、
		// 四段 b3 单头（<trace>-<span>-1-<parent>）与 traceparent（官方自身代码只
		// 有第三方埋点库发 traceparent，仅兼容档发）。网关没有真实父子 span，
		// 合成一个父 span id，保证 b3 尾段与 X-B3-ParentSpanId 同源。
		span := messageID[:16]
		parent := NewMessageID()[:16]
		req.Header.Set("X-B3-ParentSpanId", parent)
		req.Header["b3"] = []string{b3Trace + "-" + span + "-1-" + parent}
		req.Header["traceparent"] = []string{"00-" + b3Trace + "-" + span + "-01"}
	}
}

// NewMessageID 生成消息级 ID：32 位 hex（UUID v4 去横线的长度形态），对齐官方
// X-Request-ID / X-Conversation-Message-ID。crypto/rand 失败（理论上不可能）时回落
// math/rand/v2 双 uint64 拼 32 hex——恒 32 hex、恒合法，可安全用作 B3 TraceId。
func NewMessageID() string {
	b := make([]byte, 16)
	if _, err := cryptorand.Read(b); err == nil {
		return hex.EncodeToString(b)
	}
	return fmt.Sprintf("%016x%016x", mathrand.Uint64()|1, mathrand.Uint64())
}

// validTraceID 判断 B3 TraceId 是否合法：16 或 32 位 hex（大小写均可）。
// 官方客户端生成的 conversationRequestId 是 32 位 hex（UUID 去横线），入站透传值
// 可能是任意形状（含横线/超长/非 hex），直接塞进 B3 头会破坏链路关联。
func validTraceID(s string) bool {
	if len(s) != 16 && len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return true
}

// BillingHeaders billing 域（余额/签到/report/成长任务）请求头。
func BillingHeaders(req *http.Request, c Credentials) {
	req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip, compress, deflate, br")
	req.Header.Set("X-Request-ID", NewMessageID())
	if ua := billingUserAgentByPath(req, c); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	if c.UID != "" {
		req.Header.Set("X-User-Id", c.UID)
	}
	if c.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", c.EnterpriseID)
		req.Header.Set("X-Tenant-Id", c.EnterpriseID)
	}
	domain := strings.TrimSpace(c.Domain)
	if domain == "" {
		if c.IsGlobal() {
			domain = "www.workbuddy.ai"
		} else {
			domain = "www.codebuddy.cn"
		}
	}
	req.Header.Set("X-Domain", domain)
	if c.DeviceToken != "" {
		req.Header.Set("X-Device-Token", c.DeviceToken)
	}
	injectClientIdentityHeaders(req, c)
}

// RefreshHeaders refresh 端点专属头（X-Refresh-Token 只允许出现在这里）。
func RefreshHeaders(req *http.Request, c Credentials) {
	CommonHeaders(req, c)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Refresh-Token", c.RefreshToken)
	if c.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", c.EnterpriseID)
	}
	req.Header.Set("X-Auth-Refresh-Source", "plugin")
	req.Header.Set("X-Product", "SaaS")
	if c.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	} else {
		req.Header.Set("X-No-Authorization", "true")
	}
	req.Header.Set("X-Request-ID", NewMessageID())
	if c.UID != "" {
		req.Header.Set("X-User-Id", c.UID)
	}
	domain := strings.TrimSpace(c.Domain)
	if domain == "" {
		if c.IsGlobal() {
			domain = "www.workbuddy.ai"
		} else {
			domain = "www.workbuddy.cn"
		}
	}
	req.Header.Set("X-Domain", domain)
}
