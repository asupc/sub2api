//go:build unit

package workbuddy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func cnCred() Credentials {
	return Credentials{AccessToken: "at", UID: "uid-1", EnterpriseID: "ent-1", Domain: "copilot.tencent.com"}
}

func globalCred() Credentials {
	return Credentials{AccessToken: "at", UID: "uid-1", Realm: "global"}
}

// TestDefaultWorkBuddyUA chat UA 5.13.x 两域统一双段驼峰 WorkBuddy/<ver> WorkBuddy/<ver> CLI/<cli>。
func TestDefaultWorkBuddyUA(t *testing.T) {
	cnWant := "WorkBuddy/" + defaultClientVersionCN + " WorkBuddy/" + defaultClientVersionCN + " CLI/" + defaultCliVersionCN
	glWant := "WorkBuddy/" + defaultClientVersionGlobal + " WorkBuddy/" + defaultClientVersionGlobal + " CLI/" + defaultCliVersionGlobal
	if got := defaultWorkBuddyUA(cnCred()); got != cnWant {
		t.Errorf("CN UA=%q want %q", got, cnWant)
	}
	if got := defaultWorkBuddyUA(globalCred()); got != glWant {
		t.Errorf("global UA=%q want %q", got, glWant)
	}
	if defaultClientVersionCN != "5.13.2" || defaultClientVersionGlobal != "5.13.4" ||
		defaultCliVersionCN != "2.185.0" || defaultCliVersionGlobal != "2.185.0" || defaultSDKVersion != "7.39.0" {
		t.Errorf("版本常量不符合 5.13.x 基线: %s/%s cli %s/%s sdk %s",
			defaultClientVersionCN, defaultClientVersionGlobal, defaultCliVersionCN, defaultCliVersionGlobal, defaultSDKVersion)
	}
	// 凭据版本覆盖。
	c := cnCred()
	c.ClientVersion, c.CLIVersion = "6.0.0", "3.1.4"
	if got, want := defaultWorkBuddyUA(c), "WorkBuddy/6.0.0 WorkBuddy/6.0.0 CLI/3.1.4"; got != want {
		t.Errorf("override UA=%q want %q", got, want)
	}
	// 显式整串覆盖优先。
	c.UserAgent = "MyAgent/1.0"
	if got := userAgent(c); got != "MyAgent/1.0" {
		t.Errorf("UserAgent override=%q", got)
	}
}

// TestBillingUA 签到族两域均为 Chromium/Electron UA，其余 billing 为 axios；资源包补 Accept-Language。
func TestBillingUA(t *testing.T) {
	if got, want := billingUA(cnCred()), "axios/1.16.1"; got != want {
		t.Errorf("billingUA=%q want %q", got, want)
	}
	req := httptest.NewRequest(http.MethodPost, "/billing/meter/daily-checkin", nil)
	cnCheckinWant := fpCheckinUAHead + fpCheckinCNBrand + defaultClientVersionCN + fpCheckinUASuffix
	if got := billingUserAgentByPath(req, cnCred()); got != cnCheckinWant {
		t.Errorf("CN checkin UA=%q want %q", got, cnCheckinWant)
	}
	reqGL := httptest.NewRequest(http.MethodPost, "/billing/meter/daily-checkin", nil)
	glCheckinWant := fpCheckinUAHead + fpCheckinGLBrand1 + defaultClientVersionGlobal + fpCheckinGLBrand2 + defaultClientVersionGlobal + fpCheckinUASuffix
	if got := billingUserAgentByPath(reqGL, globalCred()); got != glCheckinWant {
		t.Errorf("global checkin UA=%q want %q", got, glCheckinWant)
	}

	// 三条资源包路径带 Accept-Language（CN zh / GL en），签到路径不带。
	for _, p := range []string{
		"/billing/meter/get-user-resource-summary",
		"/billing/meter/get-user-resource-paid-packages",
		"/billing/meter/get-user-resource-free-packages",
	} {
		rcn := httptest.NewRequest(http.MethodPost, p, nil)
		BillingHeaders(rcn, cnCred())
		if got := rcn.Header.Get("Accept-Language"); got != "zh" {
			t.Errorf("CN %s Accept-Language=%q want zh", p, got)
		}
		rgl := httptest.NewRequest(http.MethodPost, p, nil)
		BillingHeaders(rgl, globalCred())
		if got := rgl.Header.Get("Accept-Language"); got != "en" {
			t.Errorf("GL %s Accept-Language=%q want en", p, got)
		}
	}
	rCheck := httptest.NewRequest(http.MethodPost, "/billing/meter/daily-checkin", nil)
	BillingHeaders(rCheck, cnCred())
	if got := rCheck.Header.Get("Accept-Language"); got != "" {
		t.Errorf("签到路径不应发 Accept-Language, got %q", got)
	}
}

// TestRPCUA RPC 层 UA：global 首段 workbuddy-ai，CN WorkBuddy。
func TestRPCUA(t *testing.T) {
	cnWant := fpV3RPCBrandCN + "/" + defaultClientVersionCN + " " + fpV3RPCBrandCN + "/" + defaultClientVersionCN + " CLI/" + defaultCliVersionCN
	glWant := fpV3RPCBrandGlobal + "/" + defaultClientVersionGlobal + " " + fpV3RPCBrandGlobal + "/" + defaultClientVersionGlobal + " CLI/" + defaultCliVersionGlobal
	if got := rpcUA(cnCred()); got != cnWant {
		t.Errorf("CN rpcUA=%q want %q", got, cnWant)
	}
	if got := rpcUA(globalCred()); got != glWant {
		t.Errorf("global rpcUA=%q want %q", got, glWant)
	}
	if got := v3ProbeUA(globalCred()); got != glWant {
		t.Errorf("v3ProbeUA(global)=%q want %q", got, glWant)
	}
	if got := v3ProbeUA(cnCred()); got != cnWant {
		t.Errorf("v3ProbeUA(cn)=%q want %q", got, cnWant)
	}
}

// TestInjectConversationHeaders Global 会话头族保持既有风格；CN 在专门测试中覆盖。
func TestInjectConversationHeaders(t *testing.T) {
	g := globalCred()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	meta := ChatMeta{
		ConversationID:        "conv-in",
		ConversationRequestID: "0123456789abcdef0123456789abcdef",
		TraceID:               "trace-in",
	}
	injectConversationHeaders(req, g, meta, false)
	want := map[string]string{
		"X-Conversation-ID":         "conv-in",
		"X-Conversation-Request-ID": meta.ConversationRequestID,
		"X-Root-Request-ID":         meta.ConversationRequestID,
		"X-Trace-ID":                "trace-in",
		"X-B3-Sampled":              "1",
	}
	for k, v := range want {
		if got := req.Header.Get(k); got != v {
			t.Errorf("%s=%q want %q", k, got, v)
		}
	}
	msgID := req.Header.Get("X-Conversation-Message-ID")
	if msgID == "" || len(msgID) != 32 || !validTraceID(msgID) {
		t.Errorf("messageID=%q want 32 hex", msgID)
	}
	if req.Header.Get("X-Request-ID") != msgID {
		t.Error("X-Request-ID 应等于 X-Conversation-Message-ID")
	}
	if got := req.Header.Get("X-B3-TraceId"); got != meta.ConversationRequestID {
		t.Errorf("trace 非法时合法 convReqID 应作 B3 TraceId，got %q", got)
	}
	if got := req.Header.Get("X-B3-SpanId"); got != msgID[:16] {
		t.Errorf("B3 SpanId=%q want messageID 前 16 hex", got)
	}

	// B3 优先级：合法 trace_id 优先于合法 convReqID。
	reqT := httptest.NewRequest(http.MethodPost, "/", nil)
	injectConversationHeaders(reqT, g, ChatMeta{
		ConversationRequestID: "0123456789abcdef0123456789abcdef",
		TraceID:               "abcdef0123456789abcdef0123456789",
	}, false)
	if got := reqT.Header.Get("X-B3-TraceId"); got != "abcdef0123456789abcdef0123456789" {
		t.Errorf("合法 trace_id 应优先作 B3 TraceId，got %q", got)
	}

	// 非法 convReqID 与非法 trace → B3 TraceId 回落 messageID（聚合主键本身仍原样透传）。
	req2 := httptest.NewRequest(http.MethodPost, "/", nil)
	injectConversationHeaders(req2, g, ChatMeta{ConversationRequestID: "not-hex-id!!"}, false)
	if got := req2.Header.Get("X-B3-TraceId"); got != req2.Header.Get("X-Conversation-Message-ID") {
		t.Errorf("非法 convReqID 的 B3 TraceId 应回落 messageID，got %q", got)
	}
	if got := req2.Header.Get("X-Conversation-Request-ID"); got != "not-hex-id!!" {
		t.Errorf("非空 convReqID 应原样作聚合主键，got %q", got)
	}
	// 零值 meta：本级补发 32 hex 聚合主键与会话 ID。
	req3 := httptest.NewRequest(http.MethodPost, "/", nil)
	injectConversationHeaders(req3, g, ChatMeta{}, false)
	if got := req3.Header.Get("X-Conversation-Request-ID"); got == "" || !validTraceID(got) {
		t.Errorf("零值 meta 应补发 32 hex 聚合主键，got %q", got)
	}
	if got := req3.Header.Get("X-Conversation-ID"); got == "" || !validTraceID(got) {
		t.Errorf("空 ConversationID 应补发会话 ID（恒发），got %q", got)
	}
	// W9：CacheKeyID 作为 Global ConversationID 缺省时的稳定来源。
	req4 := httptest.NewRequest(http.MethodPost, "/", nil)
	injectConversationHeaders(req4, g, ChatMeta{CacheKeyID: "session-key-1"}, false)
	if got := req4.Header.Get("X-Conversation-ID"); got != "session-key-1" {
		t.Errorf("CacheKeyID 应作为 X-Conversation-ID 回落来源，got %q", got)
	}
}

// TestChatHeaders chat 5.13.x 头集：去 X-Requested-With/X-CodeBuddy-Request/acp-connection-id，
// 带 X-Agent-* / x-stainless 7.39.0 / baggage / X-Device-Token。
func TestChatHeaders(t *testing.T) {
	cred := cnCred()
	cred.DeviceToken = "dev-tok-123"
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	// 模拟上游管道预先写入的旧头，ChatHeaders 应剥离。
	req.Header.Set("X-CodeBuddy-Request", "1")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("acp-connection-id", "acp-old")
	ChatHeaders(req, cred, ChatMeta{})
	for k, v := range map[string]string{
		"Authorization":     "Bearer at",
		"X-User-Id":         "uid-1",
		"X-Enterprise-Id":   "ent-1",
		"X-Domain":          "copilot.tencent.com",
		"Accept":            "application/json",
		"User-Agent":        "WorkBuddy/" + defaultClientVersionCN + " WorkBuddy/" + defaultClientVersionCN + " CLI/" + defaultCliVersionCN,
		"X-Agent-Purpose":   "conversation",
		"X-IDE-Name":        "WorkBuddy",
		"X-IDE-Type":        "WorkBuddy",
		"X-IDE-Version":     defaultClientVersionCN,
		"X-Client-Version":  defaultClientVersionCN,
		"X-Client-Platform": "windows",
		"X-Client-Product":  "WorkBuddy",
		"X-Agent-Core":      fpAgentCoreValue,
		"X-Feature-Module":  fpFeatureModuleLocalTask,
		"X-Agent-Intent":    fpAgentIntentCraft,
		"X-Agent-Type":      fpAgentTypeMain,
		"X-Agent-Runtime":   fpAgentRuntimeLocal,
		"X-Device-Token":    "dev-tok-123",
		"X-Auth-Method":     "bearer",
	} {
		if got := req.Header.Get(k); got != v {
			t.Errorf("CN chat header %s=%q want %q", k, got, v)
		}
	}
	if got := req.Header.Get("X-Stainless-Package-Version"); got != defaultSDKVersion {
		t.Errorf("X-Stainless-Package-Version=%q want %s", got, defaultSDKVersion)
	}
	for _, k := range []string{
		"Origin", "Referer", "Accept-Language", "X-Machine-ID", "X-Session-ID", "Accept-Encoding",
		"X-Refresh-Token", "X-Requested-With", "X-CodeBuddy-Request", "acp-connection-id",
	} {
		if got := req.Header.Get(k); got != "" {
			t.Errorf("CN chat 不应携带 %s，got %q", k, got)
		}
	}

	// 身份头 X-Userinfo：uin / owner_uin / token_source=bearer（企业号带 enterprise_id）。
	rawInfo, err := base64.StdEncoding.DecodeString(req.Header.Get("X-Userinfo"))
	if err != nil {
		t.Fatalf("X-Userinfo base64: %v", err)
	}
	var info map[string]any
	if err := json.Unmarshal(rawInfo, &info); err != nil {
		t.Fatalf("X-Userinfo json: %v", err)
	}
	if info["uin"] != "uid-1" || info["token_source"] != "bearer" || info["owner_uin"] != "ent-1" {
		t.Errorf("X-Userinfo payload=%v", info)
	}
	// baggage 固定 8 成员与顺序。
	assertBaggage8Members(t, req)

	// 缺省字段的 X-No-* 约定与个人号身份头（无 enterprise_id）。
	req2 := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(req2, Credentials{AccessToken: "at", UID: "u-personal"}, ChatMeta{})
	if req2.Header.Get("X-No-User-Id") != "" {
		t.Error("有 uid 时不应发 X-No-User-Id")
	}
	rawInfo2, _ := base64.StdEncoding.DecodeString(req2.Header.Get("X-Userinfo"))
	info2 := map[string]any{}
	_ = json.Unmarshal(rawInfo2, &info2)
	if info2["uin"] != "u-personal" || info2["token_source"] != "bearer" {
		t.Errorf("个人号 X-Userinfo=%v", info2)
	}
	if _, has := info2["owner_uin"]; has {
		t.Errorf("个人号无 enterprise 不应带 owner_uin: %v", info2)
	}
	// 静态 API Key（ck_ 前缀）不注入身份头族。
	reqKey := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(reqKey, Credentials{AccessToken: fpAPIKeyTokenPrefixes[0] + "statickey", UID: "u-key"}, ChatMeta{})
	if reqKey.Header.Get("X-Auth-Method") != "" || reqKey.Header.Get("X-Userinfo") != "" {
		t.Error("静态 API Key 不应注入 X-Auth-Method / X-Userinfo")
	}

	reqNoAuth := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(reqNoAuth, Credentials{}, ChatMeta{})
	if reqNoAuth.Header.Get("X-No-Authorization") != "true" {
		t.Error("缺省 token 应发 X-No-Authorization")
	}
	reqAnon := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(reqAnon, Credentials{AccessToken: "at"}, ChatMeta{})
	if reqAnon.Header.Get("X-No-User-Id") != "true" {
		t.Error("缺省 uid 应发 X-No-User-Id")
	}
	if got := req2.Header.Get("X-Domain"); got != "www.workbuddy.cn" {
		t.Errorf("CN 默认 X-Domain=%q want www.workbuddy.cn", got)
	}

	// global 账号：域头国际形态 + 国际 X-Client-Product + 双段驼峰 chat UA + rpcUA refresh。
	req3 := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(req3, Credentials{AccessToken: "at", UID: "u", EnterpriseID: "ent", Domain: "x", Realm: "global"}, ChatMeta{})
	if req3.Header.Get("X-Enterprise-Id") != "" || req3.Header.Get("X-Domain") != "www.workbuddy.ai" {
		t.Error("global chat 不应带 X-Enterprise-Id 且 X-Domain=www.workbuddy.ai")
	}
	if req3.Header.Get("X-Client-Product") != "workbuddy-ai" || req3.Header.Get("X-Client-Version") != defaultClientVersionGlobal {
		t.Errorf("global X-Client-* = %q/%q", req3.Header.Get("X-Client-Product"), req3.Header.Get("X-Client-Version"))
	}
	glChatWant := "WorkBuddy/" + defaultClientVersionGlobal + " WorkBuddy/" + defaultClientVersionGlobal + " CLI/" + defaultCliVersionGlobal
	if got := req3.Header.Get("User-Agent"); got != glChatWant {
		t.Errorf("global chat UA=%q want %q", got, glChatWant)
	}
	if req3.Header.Get("Origin") != "" || req3.Header.Get("Accept-Language") != "" {
		t.Error("chat 不应发 Origin/Accept-Language")
	}
}

func assertBaggage8Members(t *testing.T, req *http.Request) {
	t.Helper()
	bg := req.Header.Get("baggage")
	parts := strings.Split(bg, ",")
	if len(parts) != 8 {
		t.Fatalf("baggage 成员数=%d want 8: %q", len(parts), bg)
	}
	wantKeys := []string{
		"buddyId", "buddyName", "workbuddy.prompt_request_id", "workbuddy.client_send_time",
		"codebuddy.session_id", "workbuddy.client_platform", "codebuddy.conversation_request_id", "x-agent-intent",
	}
	for i, wk := range wantKeys {
		kv := strings.SplitN(parts[i], "=", 2)
		if kv[0] != wk {
			t.Fatalf("baggage 第 %d 键=%q want %q（整串 %q）", i, kv[0], wk, bg)
		}
	}
	val := func(i int) string { return strings.SplitN(parts[i], "=", 2)[1] }
	if val(0) != "" || val(1) != "" {
		t.Errorf("buddyId/buddyName 应为空值: %q", bg)
	}
	if val(2) != req.Header.Get("X-Trace-ID") || val(4) != req.Header.Get("X-Conversation-ID") ||
		val(6) != req.Header.Get("X-Conversation-Request-ID") || val(5) != "pc" || val(7) != fpAgentIntentCraft {
		t.Errorf("baggage 动态值与出站头不一致: %q", bg)
	}
	if val(3) == "" {
		t.Errorf("client_send_time 不应为空: %q", bg)
	}
}

func TestBillingAndRefreshHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/billing/meter/daily-checkin", nil)
	BillingHeaders(req, cnCred())
	for k, v := range map[string]string{
		"Authorization":     "Bearer at",
		"X-User-Id":         "uid-1",
		"X-Enterprise-Id":   "ent-1",
		"X-Tenant-Id":       "ent-1",
		"X-Domain":          "copilot.tencent.com",
		"User-Agent":        checkinUA(cnCred()),
		"X-Client-Version":  defaultClientVersionCN,
		"X-Client-Platform": "windows",
		"X-Client-Product":  "WorkBuddy",
		"Accept-Encoding":   "gzip, compress, deflate, br",
	} {
		if got := req.Header.Get(k); got != v {
			t.Errorf("billing header %s=%q want %q", k, got, v)
		}
	}
	if req.Header.Get("X-Request-ID") == "" || !validTraceID(req.Header.Get("X-Request-ID")) {
		t.Error("billing 应带 32 hex X-Request-ID")
	}

	req2 := httptest.NewRequest(http.MethodPost, "/", nil)
	c := cnCred()
	c.RefreshToken = "rt-xyz"
	c.DeviceToken = "dt-refresh"
	RefreshHeaders(req2, c)
	if req2.Header.Get("X-Refresh-Token") != "rt-xyz" {
		t.Error("X-Refresh-Token 缺失")
	}
	if req2.Header.Get("X-Auth-Refresh-Source") != "plugin" {
		t.Error("X-Auth-Refresh-Source 应为 plugin")
	}
	if req2.Header.Get("User-Agent") != rpcUA(c) {
		t.Errorf("refresh 应走 RPC UA，got %q", req2.Header.Get("User-Agent"))
	}
	if req2.Header.Get("X-Device-Token") != "dt-refresh" {
		t.Errorf("refresh 应继承 common 的 X-Device-Token，got %q", req2.Header.Get("X-Device-Token"))
	}
	if req2.Header.Get("Accept") != "application/json, text/plain, */*" {
		t.Errorf("refresh Accept=%q", req2.Header.Get("Accept"))
	}
}

// 确保 body 快照读取后 req.Body 内容保持不变。
func TestChatHeadersPreservesRequestBody(t *testing.T) {
	raw := []byte(`{"model":"m","metadata":{"conversation_id":"body-sess-42"},"messages":[{"role":"user","content":"hi"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw))
	ChatHeaders(req, Credentials{AccessToken: "at", UID: "u", Realm: "cn"}, ChatMeta{})
	after, _ := io.ReadAll(req.Body)
	if !bytes.Equal(after, raw) {
		t.Fatalf("req.Body 被消耗未恢复: %q", after)
	}
	if req.Header.Get("X-Conversation-ID") != cnConversationUUIDv4("body-sess-42") {
		t.Errorf("body 会话源未生效: %q", req.Header.Get("X-Conversation-ID"))
	}
}
