// headers.go 构造四类上游请求头（common / chat / billing / refresh）。
//
// 移植自 workbuddy2api-panel internal/upstream/headers.go，并按 2026-12-25 真机抓包
// 与 panel b700a89 / 4065421 / 277745e（5.13.x 头集）及 trae f0cb557f / 81ead15e
// （wb-cn 指纹与 UUIDv7 轮次 ID）合并对齐。指纹/正则/品牌段字面量统一由 Python 脚本
// 从源文件字节级提取生成于 fingerprints_generated.go。
package workbuddy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// 版本常量（出站 UA 与 X-IDE-Version 用，数值来自 fingerprints_generated.go 字节提取）。
const (
	// defaultClientVersionCN / defaultClientVersionGlobal 出站 WorkBuddy 桌面端
	// 版本段：CN 5.13.2 / global 5.13.4。Credentials.ClientVersion 可覆盖。
	defaultClientVersionCN     = fpDefaultClientVersionCN
	defaultClientVersionGlobal = fpDefaultClientVersionGlobal
	// defaultCliVersionCN / defaultCliVersionGlobal 出站 UA 中 `CLI/<ver>` 段 =
	// 各分发包内置 @genie/agent-cli，5.13.x 两版并为同一档 2.185.0。Credentials.CLIVersion 可覆盖。
	defaultCliVersionCN     = fpDefaultCLIVersionCN
	defaultCliVersionGlobal = fpDefaultCLIVersionGlobal
	// defaultSDKVersion / defaultNodeVersion chat 链路 x-stainless-* SDK 指纹版本
	// （5.13.x @genie/agent-harness 与 CLI 均为 OpenAI Node SDK 7.39.0，node v22.21.1）。
	defaultSDKVersion  = fpClientSDKVersion
	defaultNodeVersion = fpClientNodeVersion
)

// 桌面端 X-Client-* 三头固定段与 Origin/Referer 基础域（按 realm 切换）。
const (
	defaultClientIdentityPlatform      = "windows"
	defaultClientIdentityProduct       = "WorkBuddy"
	defaultClientIdentityProductGlobal = "workbuddy-ai"

	originRefererCN     = "https://www.workbuddy.cn"
	originRefererGlobal = "https://www.workbuddy.ai"
)

// originRefererFor 按账号 realm 返回 Origin/Referer 基础域（web 层备用）：
// global → https://www.workbuddy.ai；cn → https://www.workbuddy.cn。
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
// 否则按 realm 取内置默认（CN 5.13.2 / global 5.13.4）。
func clientVersion(c Credentials) string {
	if c.ClientVersion != "" {
		return c.ClientVersion
	}
	if c.IsGlobal() {
		return defaultClientVersionGlobal
	}
	return defaultClientVersionCN
}

// cliVersion 生效的 CLI 版本：Credentials.CLIVersion 非空则取之，否则取内置默认。
func cliVersion(c Credentials) string {
	if c.CLIVersion != "" {
		return c.CLIVersion
	}
	if c.IsGlobal() {
		return defaultCliVersionGlobal
	}
	return defaultCliVersionCN
}

// injectClientIdentityHeaders 注入桌面端 X-Client-* 三头（双 realm 都发，只有产品段
// 按 realm 分叉：CN `WorkBuddy`，GL 小写 slug `workbuddy-ai`；panel 5.13.x 与二开现行一致）。
func injectClientIdentityHeaders(req *http.Request, c Credentials) {
	product := defaultClientIdentityProduct
	if c.IsGlobal() {
		product = defaultClientIdentityProductGlobal
	}
	req.Header.Set("X-Client-Version", clientVersion(c))
	req.Header.Set("X-Client-Platform", defaultClientIdentityPlatform)
	req.Header.Set("X-Client-Product", product)
}

// defaultWorkBuddyUA 组装 chat 默认客户端出站 UA（官方 SDK buildUserAgent 形态）：
// 5.13.x 起 CN 与 GL **统一双段驼峰** `WorkBuddy/<ver> WorkBuddy/<ver> CLI/<cli>`，
// GL 第二段不再是 `workbuddy-ai`（slug 只保留在 RPC 族 UA）。
func defaultWorkBuddyUA(c Credentials) string {
	ver := clientVersion(c)
	return "WorkBuddy/" + ver + " WorkBuddy/" + ver + " CLI/" + cliVersion(c)
}

// userAgent 返回 chat 出站 UA。优先级：Credentials.UserAgent 显式覆盖 > 按 realm
// 默认三段式（账号级 header_overrides 在网关层后应用，优先级仍最高）。
func userAgent(c Credentials) string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return defaultWorkBuddyUA(c)
}

// rpcUA 出站 RPC/REST 层 UA：global 首段与第二段均为 slug `workbuddy-ai`，CN 两段均为
// `WorkBuddy`。Credentials.UserAgent 非空时同样显式覆盖。
func rpcUA(c Credentials) string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return rpcBrandUA(c)
}

// rpcBrandUA 不受 UserAgent 覆盖影响的官方 RPC UA 形态（供 /v3/config RPC 探测路使用）。
func rpcBrandUA(c Credentials) string {
	brand := fpV3RPCBrandCN
	if c.IsGlobal() {
		brand = fpV3RPCBrandGlobal
	}
	ver := clientVersion(c)
	return brand + "/" + ver + " " + brand + "/" + ver + " CLI/" + cliVersion(c)
}

// v3ProbeUA /v3/config 5.13.x RPC UA 探测路：
// CN `WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0`；
// GL `workbuddy-ai/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0`（panel v3ProbeUA 口径）。
func v3ProbeUA(c Credentials) string {
	return rpcBrandUA(c)
}

// billingUA billing 域默认出站 UA：桌面端 billing 层走 axios 实例。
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

// checkinUA 签到族 Chromium/Electron UA（panel checkinUA 字节提取模板）：
//   - CN：... WorkBuddy/<ver> Chrome/... Safari/537.36
//   - GL：... WorkBuddyAI/<ver> workbuddy-ai/<ver> Chrome/... Safari/537.36
func checkinUA(c Credentials) string {
	ver := clientVersion(c)
	if c.IsGlobal() {
		return fpCheckinUAHead + fpCheckinGLBrand1 + ver + fpCheckinGLBrand2 + ver + fpCheckinUASuffix
	}
	return fpCheckinUAHead + fpCheckinCNBrand + ver + fpCheckinUASuffix
}

// billingUserAgentByPath 5.12.0 起（含 5.13.x）签到族两条路径 CN 与 GL 均用 Electron UA；
// 其余 billing 路径走 axios UA。Credentials.UserAgent 显式覆盖优先。
func billingUserAgentByPath(req *http.Request, c Credentials) string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	if req != nil && req.URL != nil && isCheckinPath(req.URL.Path) {
		return checkinUA(c)
	}
	return billingUA(c)
}

// CommonHeaders 设置所有 API 共享的请求头（chat/billing 域请求的基底）。
func CommonHeaders(req *http.Request, c Credentials) {
	commonHeaders(req, c)
}

// commonHeaders CommonHeaders 实现：RPC 层默认 UA 走 rpcUA，带 X-Client-* 与
// 账号配置了 DeviceToken 时的 X-Device-Token（注入在 common 层，chat / refresh /
// busy / report / v3config 等链路自动继承，避免各函数重复设置）。
func commonHeaders(req *http.Request, c Credentials) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("Accept-Encoding", "gzip, compress, deflate, br")
	req.Header.Set("User-Agent", rpcUA(c))
	injectClientIdentityHeaders(req, c)
	if c.DeviceToken != "" {
		req.Header.Set("X-Device-Token", c.DeviceToken)
	}
}

// desktopChatCompatEnabled 桌面 chat 可选协议一致性开关（WB_DESKTOP_CHAT_COMPAT=1）。
// 5.13.x 起默认 chat 头族本身即官方 5.13.x 形态（无 X-Requested-With / X-CodeBuddy-Request /
// acp-connection-id，带 x-stainless 7.39.0 与 X-Agent-* 族）；开启本开关额外补
// B3 父子 span 链（X-B3-ParentSpanId / 四段 b3 单头 / traceparent），其余字段值与默认档一致。
func desktopChatCompatEnabled() bool {
	return strings.TrimSpace(os.Getenv("WB_DESKTOP_CHAT_COMPAT")) == "1"
}

// privateDataValue X-Private-Data 取值（hub #516）：WB_PRIVATE_DATA=true|false 显式覆盖；
// auto/缺省保留二开现行官方桌面默认 "true"（源 CN 个人号 false / GL true 的差异可由 env
// 显式覆盖；保留现值以避免改变既有隐私声明语义与历史口径）。
func privateDataValue() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WB_PRIVATE_DATA"))) {
	case "true":
		return "true"
	case "false":
		return "false"
	}
	return "true"
}

// identityOS / identityArch / identityNodeVersion x-stainless-* 宿主元数据
// （环境变量 WB_IDENTITY_OS / WB_IDENTITY_ARCH / WB_IDENTITY_NODE_VERSION 可覆盖）。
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

// injectSDKRuntimeHeaders 注入 OpenAI Node SDK 的 x-stainless-* 指纹族（5.13.x 官方
// chat 链路默认携带；桌面端不发 x-stainless-timeout）。
func injectSDKRuntimeHeaders(req *http.Request) {
	req.Header.Set("X-Stainless-Lang", "js")
	req.Header.Set("X-Stainless-Package-Version", defaultSDKVersion)
	req.Header.Set("X-Stainless-OS", identityOS())
	req.Header.Set("X-Stainless-Arch", identityArch())
	req.Header.Set("X-Stainless-Runtime", "node")
	req.Header.Set("X-Stainless-Runtime-Version", identityNodeVersion())
	req.Header.Set("X-Stainless-Retry-Count", "0")
}

// ChatMeta 一次 chat 出站的会话头族元数据。
type ChatMeta struct {
	// ConversationID X-Conversation-ID：客户端显式会话标识（或网关传入的会话键）。
	// CN 会归一化为 UUIDv4；Global 非空原值透传。
	ConversationID string
	// CacheKeyID 显式会话头派生键（X-BuddyHub-Session-ID），ConversationID 缺省时
	// 作为会话键来源（CN 据此稳定映射 UUIDv4；Global 沿用原值回落）。
	CacheKeyID string
	// ConversationRequestID X-Conversation-Request-ID：聚合主键。
	// CN 只接受 32 hex UUIDv7 形态（其余值如网关现传的随机 32 hex 会改写为新 UUIDv7，
	// 保证线上为 UUIDv7）；Global 非空原值沿用，空则补 NewMessageID()。
	ConversationRequestID string
	// TraceID X-Trace-ID：入站透传值；CN 空时补独立随机 32 hex，Global 空时回落 convReqID。
	TraceID string
}

// ChatHeaders 在 CommonHeaders 之上加 chat 专属的账号头（5.13.x 真机形态）。
func ChatHeaders(req *http.Request, c Credentials, meta ChatMeta) {
	compat := desktopChatCompatEnabled()
	commonHeaders(req, c)
	// 5.13.x chat 由内置 CLI 模型层直发：剥离 REST/浏览器/旧版头（含 CC 管道或外部
	// 预先写入的同名头），同时删掉 5.13.x 不再发送的 acp-connection-id。
	for _, h := range []string{
		"Origin", "Referer", "Accept-Language", "X-Machine-ID", "X-Session-ID",
		"Accept-Encoding", "X-Requested-With", "X-CodeBuddy-Request", "acp-connection-id",
	} {
		req.Header.Del(h)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent(c))
	// 5.13.x x-stainless 与 X-Agent-* 族在 chat 主对话默认携带（不区分兼容档）。
	injectSDKRuntimeHeaders(req)
	req.Header.Set("X-Agent-Core", fpAgentCoreValue)
	req.Header.Set("X-Feature-Module", fpFeatureModuleLocalTask)
	req.Header.Set("X-Agent-Intent", fpAgentIntentCraft)
	req.Header.Set("X-Agent-Type", fpAgentTypeMain)
	req.Header.Set("X-Agent-Runtime", fpAgentRuntimeLocal)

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
	req.Header.Del("X-Refresh-Token")
	if !c.IsGlobal() {
		if c.EnterpriseID != "" {
			req.Header.Set("X-Enterprise-Id", c.EnterpriseID)
		} else {
			req.Header.Del("X-Enterprise-Id")
		}
		domain := strings.TrimSpace(c.Domain)
		if domain == "" {
			domain = "www.workbuddy.cn"
		}
		req.Header.Set("X-Domain", domain)
	} else {
		req.Header.Del("X-Enterprise-Id")
		req.Header.Set("X-Domain", "www.workbuddy.ai")
	}
	injectAttribution(req, c)
	injectIdentityHeaders(req, c)
	if c.DeviceToken != "" {
		req.Header.Set("X-Device-Token", c.DeviceToken)
	}
	injectConversationHeaders(req, c, meta, compat)
	injectBaggage(req)
}

// injectAttribution 注入用量归属头（X-Agent-Purpose / X-IDE-* / X-Product / X-Private-Data）。
func injectAttribution(req *http.Request, c Credentials) {
	req.Header.Set("X-Agent-Purpose", "conversation")
	req.Header.Set("X-IDE-Name", defaultClientIdentityProduct)
	req.Header.Set("X-IDE-Type", defaultClientIdentityProduct)
	req.Header.Set("X-IDE-Version", clientVersion(c))
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("X-Private-Data", privateDataValue())
}

// isStaticAPIKeyToken 判定 access token 是否为静态 API Key（ck_ / pt_ 前缀，
// 字节级提取自 panel auth.go apiTokenPrefixes）。静态 Key 不注入个人身份头族。
func isStaticAPIKeyToken(at string) bool {
	for _, p := range fpAPIKeyTokenPrefixes {
		if strings.HasPrefix(at, p) {
			return true
		}
	}
	return false
}

// injectIdentityHeaders 注入 5.13.x 个人号身份头族（panel injectIdentityHeaders）：
//   - 条件：非静态 API Key 的 Bearer 登录且有 uid；否则零注入；
//   - X-Auth-Method 恒为 "bearer"（不取 JWT token_source，例如 enterprise_switch 也发 bearer）；
//   - X-Userinfo = base64(JSON{uin, owner_uin?, id_source?, token_source:"bearer"})，
//     条件键缺省即不写（Go map Marshal 键序稳定）；
//   - 有 idSource（JWT id_source claim）时另发 X-Id-Source。
func injectIdentityHeaders(req *http.Request, c Credentials) {
	if strings.TrimSpace(c.UID) == "" || strings.TrimSpace(c.AccessToken) == "" || isStaticAPIKeyToken(c.AccessToken) {
		return
	}
	idSource := jwtStringClaim(c.AccessToken, "id_source")
	if idSource != "" {
		req.Header.Set("X-Id-Source", idSource)
	}
	method := fpIdentityAuthMethod
	req.Header.Set("X-Auth-Method", method)
	payload := map[string]any{"uin": c.UID}
	if enterprise := strings.TrimSpace(c.EnterpriseID); enterprise != "" {
		payload["owner_uin"] = enterprise
	}
	if idSource != "" {
		payload["id_source"] = idSource
	}
	payload["token_source"] = method
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	req.Header.Set("X-Userinfo", base64.StdEncoding.EncodeToString(raw))
}

// injectConversationHeaders 注入官方客户端会话头族（对齐 trae session_headers.conversation_headers
// 与二开 Global 既有口径）。
func injectConversationHeaders(req *http.Request, c Credentials, meta ChatMeta, sdkProfile bool) {
	var convID, convReqID, messageID, traceID string
	if !c.IsGlobal() {
		// CN：X-Conversation-ID 按会话复用 UUIDv4（会话源依次 meta.ConversationID /
		// meta.CacheKeyID / body metadata.conversation_id、metadata.conversationId、
		// conversation_id；无会话标识才随机 UUIDv4）。
		convKey := strings.TrimSpace(meta.ConversationID)
		if convKey == "" {
			convKey = strings.TrimSpace(meta.CacheKeyID)
		}
		if convKey == "" {
			convKey = ConversationKeyFromBody(chatRequestBodySnapshot(req))
		}
		convID = cnConversationUUIDv4(convKey)
		// CN 轮主键：上层（含网关现有 NewMessageID() 随机 32 hex 传值）非 UUIDv7 hex
		// 形态时统一补/规范化为无连字符 UUIDv7，确保线上真是 UUIDv7；显式传合法 UUIDv7
		// 则沿用（支持轮内重试复用）。
		if isHexUUIDv7(meta.ConversationRequestID) {
			convReqID = strings.ToLower(strings.TrimSpace(meta.ConversationRequestID))
		} else {
			convReqID = NewHexIDV7()
		}
		messageID = NewHexIDV7()
		traceID = strings.TrimSpace(meta.TraceID)
		if traceID == "" {
			traceID = NewMessageID() // new_hex_id 语义的独立随机 32 hex
		}
	} else {
		// Global 保持原有 ID 风格。
		convID = meta.ConversationID
		if convID == "" {
			convID = strings.TrimSpace(meta.CacheKeyID)
		}
		if convID == "" {
			convID = NewMessageID()
		}
		convReqID = meta.ConversationRequestID
		if convReqID == "" {
			convReqID = NewMessageID()
		}
		messageID = NewMessageID()
		traceID = meta.TraceID
		if traceID == "" {
			traceID = convReqID
		}
	}

	req.Header.Set("X-Conversation-ID", convID)
	req.Header.Set("X-Conversation-Request-ID", convReqID)
	req.Header.Set("X-Conversation-Message-ID", messageID)
	req.Header.Set("X-Request-ID", messageID)
	req.Header.Set("X-Root-Request-ID", convReqID)
	req.Header.Set("X-Trace-ID", traceID)

	// B3 TraceId：优先合法 trace_id，其次合法轮主键，最后回落 message_id。
	b3Trace := ""
	if validTraceID(traceID) {
		b3Trace = traceID
	} else if validTraceID(convReqID) {
		b3Trace = convReqID
	} else {
		b3Trace = messageID
	}
	spanID := messageID[:16]
	req.Header.Set("X-B3-TraceId", b3Trace)
	req.Header.Set("X-B3-SpanId", spanID)
	req.Header.Set("X-B3-Sampled", "1")
	if sdkProfile {
		// 兼容档额外发 B3 父子 span 链（X-B3-ParentSpanId / 四段 b3 / traceparent）。
		parent := NewMessageID()[:16]
		req.Header.Set("X-B3-ParentSpanId", parent)
		req.Header["b3"] = []string{b3Trace + "-" + spanID + "-1-" + parent}
		req.Header["traceparent"] = []string{"00-" + b3Trace + "-" + spanID + "-01"}
	}
}

// injectBaggage 注入 5.13.x 固定顺序 8 成员 baggage（模板字节提取自 panel injectBaggage）：
//
//	buddyId=,buddyName=,workbuddy.prompt_request_id=<traceId>,
//	workbuddy.client_send_time=<ms>,codebuddy.session_id=<conv>,
//	workbuddy.client_platform=pc,codebuddy.conversation_request_id=<req>,
//	x-agent-intent=craft
//
// conv / req / trace 直接取本次已写入的请求头值，保证 baggage 与出站头恒一致。
func injectBaggage(req *http.Request) {
	trace := req.Header.Get("X-Trace-ID")
	if trace == "" {
		trace = req.Header.Get("X-B3-TraceId")
	}
	conv := req.Header.Get("X-Conversation-ID")
	convReqID := req.Header.Get("X-Conversation-Request-ID")
	ms := strconv.FormatInt(time.Now().UnixMilli(), 10)
	req.Header.Set("baggage", fmt.Sprintf(fpBaggageHeaderFormat, trace, ms, conv, convReqID, fpAgentIntentCraft))
}

// NewMessageID 生成消息级 ID：32 位随机 hex（无版本位约束）。
func NewMessageID() string {
	return newRandomHex16()
}

// validTraceID 判断 B3 TraceId 是否合法：16 或 32 位 hex（大小写均可）。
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
	// 资源包三条 billing 补 Accept-Language（CN zh / GL en）；签到族与其余路径不发。
	if req != nil && req.URL != nil {
		p := req.URL.Path
		if strings.HasSuffix(p, "/billing/meter/get-user-resource-summary") ||
			strings.HasSuffix(p, "/billing/meter/get-user-resource-paid-packages") ||
			strings.HasSuffix(p, "/billing/meter/get-user-resource-free-packages") {
			lang := "zh"
			if c.IsGlobal() {
				lang = "en"
			}
			req.Header.Set("Accept-Language", lang)
		}
	}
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
// 基底 CommonHeaders 已带 rpcUA（CN 与 chat UA 同为 WorkBuddy 双段驼峰）与 X-Device-Token。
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
