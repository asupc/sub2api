//go:build unit

package workbuddy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func cnCred() Credentials {
	return Credentials{AccessToken: "at", UID: "uid-1", EnterpriseID: "ent-1", Domain: "copilot.tencent.com"}
}

func globalCred() Credentials {
	return Credentials{AccessToken: "at", UID: "uid-1", Realm: "global"}
}

// TestDefaultWorkBuddyUA UA 三段式两态（CN / global 平台段切换，W1 版本对齐 5.12.x）。
func TestDefaultWorkBuddyUA(t *testing.T) {
	if got, want := defaultWorkBuddyUA(cnCred()), "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"; got != want {
		t.Errorf("CN UA=%q want %q", got, want)
	}
	if got, want := defaultWorkBuddyUA(globalCred()), "WorkBuddy/5.12.4 workbuddy-ai/5.12.4 CLI/2.181.0"; got != want {
		t.Errorf("global UA=%q want %q", got, want)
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

// TestBillingUA billing 域 UA：默认 axios；CN 签到族路径切 WorkBuddy/<ver>。
func TestBillingUA(t *testing.T) {
	if got, want := billingUA(cnCred()), "axios/1.16.1"; got != want {
		t.Errorf("billingUA=%q want %q", got, want)
	}
	req := httptest.NewRequest(http.MethodPost, "/billing/meter/daily-checkin", nil)
	if got, want := billingUserAgentByPath(req, cnCred()), "WorkBuddy/5.12.3"; got != want {
		t.Errorf("CN checkin UA=%q want %q", got, want)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/billing/meter/daily-checkin", nil)
	if got, want := billingUserAgentByPath(req2, globalCred()), "axios/1.16.1"; got != want {
		t.Errorf("global checkin UA=%q want %q", got, want)
	}
}

// TestRPCUA RPC 层 UA：global 首段 workbuddy-ai；CN WorkBuddy。
func TestRPCUA(t *testing.T) {
	if got, want := rpcUA(cnCred()), "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"; got != want {
		t.Errorf("CN rpcUA=%q want %q", got, want)
	}
	if got, want := rpcUA(globalCred()), "workbuddy-ai/5.12.4 workbuddy-ai/5.12.4 CLI/2.181.0"; got != want {
		t.Errorf("global rpcUA=%q want %q", got, want)
	}
}

// TestInjectConversationHeaders 会话头族完整性。
func TestInjectConversationHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	meta := ChatMeta{
		ConversationID:        "conv-in",
		ConversationRequestID: "0123456789abcdef0123456789abcdef",
		TraceID:               "trace-in",
	}
	injectConversationHeaders(req, meta, false)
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
		t.Errorf("合法 convReqID 应直接作 B3 TraceId，got %q", got)
	}
	if got := req.Header.Get("X-B3-SpanId"); got != msgID[:16] {
		t.Errorf("B3 SpanId=%q want messageID 前 16 hex", got)
	}

	// 非法 convReqID（非 hex）→ B3 TraceId 回落 messageID（聚合主键本身仍原样透传）。
	req2 := httptest.NewRequest(http.MethodPost, "/", nil)
	injectConversationHeaders(req2, ChatMeta{ConversationRequestID: "not-hex-id!!"}, false)
	if got := req2.Header.Get("X-B3-TraceId"); got != req2.Header.Get("X-Conversation-Message-ID") {
		t.Errorf("非法 convReqID 的 B3 TraceId 应回落 messageID，got %q", got)
	}
	if got := req2.Header.Get("X-Conversation-Request-ID"); got != "not-hex-id!!" {
		t.Errorf("非空 convReqID 应原样作聚合主键，got %q", got)
	}
	// 零值 meta：本级补发 32 hex 聚合主键与会话 ID。
	req3 := httptest.NewRequest(http.MethodPost, "/", nil)
	injectConversationHeaders(req3, ChatMeta{}, false)
	if got := req3.Header.Get("X-Conversation-Request-ID"); got == "" || !validTraceID(got) {
		t.Errorf("零值 meta 应补发 32 hex 聚合主键，got %q", got)
	}
	if got := req3.Header.Get("X-Conversation-ID"); got == "" || !validTraceID(got) {
		t.Errorf("空 ConversationID 应补发 32 hex 会话 ID（恒发），got %q", got)
	}
	// W9：CacheKeyID 作为 ConversationID 缺省时的稳定来源。
	req4 := httptest.NewRequest(http.MethodPost, "/", nil)
	injectConversationHeaders(req4, ChatMeta{CacheKeyID: "session-key-1"}, false)
	if got := req4.Header.Get("X-Conversation-ID"); got != "session-key-1" {
		t.Errorf("CacheKeyID 应作为 X-Conversation-ID 回落来源，got %q", got)
	}
}

// TestChatHeaders chat 专属头族（W1：去浏览器头 / X-Client-* 双 realm / 无机器与会话 ID）。
func TestChatHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(req, cnCred(), ChatMeta{})
	for k, v := range map[string]string{
		"Authorization":       "Bearer at",
		"X-User-Id":           "uid-1",
		"X-Enterprise-Id":     "ent-1",
		"X-Domain":            "copilot.tencent.com",
		"Accept":              "application/json",
		"User-Agent":          "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0",
		"X-Requested-With":    "XMLHttpRequest",
		"X-CodeBuddy-Request": "1",
		"X-Agent-Purpose":     "conversation",
		"X-IDE-Name":          "WorkBuddy",
		"X-IDE-Type":          "WorkBuddy",
		"X-IDE-Version":       "5.12.3",
		"X-Client-Version":    "5.12.3",
		"X-Client-Platform":   "windows",
		"X-Client-Product":    "WorkBuddy",
	} {
		if got := req.Header.Get(k); got != v {
			t.Errorf("CN chat header %s=%q want %q", k, got, v)
		}
	}
	for _, k := range []string{"Origin", "Referer", "Accept-Language", "X-Machine-ID", "X-Session-ID", "Accept-Encoding", "X-Refresh-Token"} {
		if got := req.Header.Get(k); got != "" {
			t.Errorf("CN chat 不应携带 %s，got %q", k, got)
		}
	}

	// 缺省字段的 X-No-* 约定。
	req2 := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(req2, Credentials{AccessToken: "at"}, ChatMeta{})
	if req2.Header.Get("X-No-User-Id") != "true" {
		t.Error("缺省 uid 应发 X-No-User-Id")
	}
	reqNoAuth := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(reqNoAuth, Credentials{}, ChatMeta{})
	if reqNoAuth.Header.Get("X-No-Authorization") != "true" {
		t.Error("缺省 token 应发 X-No-Authorization")
	}
	if req2.Header.Get("X-Enterprise-Id") != "" {
		t.Error("空 EnterpriseID 不应发 X-Enterprise-Id")
	}
	if got := req2.Header.Get("X-Domain"); got != "www.workbuddy.cn" {
		t.Errorf("CN 默认 X-Domain=%q want www.workbuddy.cn", got)
	}

	// global 账号：域头国际形态 + 国际 X-Client-Product + 国际 UA。
	req3 := httptest.NewRequest(http.MethodPost, "/", nil)
	ChatHeaders(req3, Credentials{AccessToken: "at", UID: "u", EnterpriseID: "ent", Domain: "x", Realm: "global"}, ChatMeta{})
	if req3.Header.Get("X-Enterprise-Id") != "" || req3.Header.Get("X-Domain") != "www.workbuddy.ai" {
		t.Error("global chat 不应带 X-Enterprise-Id 且 X-Domain=www.workbuddy.ai")
	}
	if req3.Header.Get("X-Client-Product") != "workbuddy-ai" || req3.Header.Get("X-Client-Version") != "5.12.4" {
		t.Errorf("global X-Client-* = %q/%q", req3.Header.Get("X-Client-Product"), req3.Header.Get("X-Client-Version"))
	}
	if got := req3.Header.Get("User-Agent"); got != "WorkBuddy/5.12.4 workbuddy-ai/5.12.4 CLI/2.181.0" {
		t.Errorf("global chat UA=%q", got)
	}
	if req3.Header.Get("Origin") != "" || req3.Header.Get("Accept-Language") != "" {
		t.Error("chat 不应发 Origin/Accept-Language")
	}
}

// TestBillingAndRefreshHeaders billing / refresh 域头族。
func TestBillingAndRefreshHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/billing/meter/daily-checkin", nil)
	BillingHeaders(req, cnCred())
	for k, v := range map[string]string{
		"Authorization":     "Bearer at",
		"X-User-Id":         "uid-1",
		"X-Enterprise-Id":   "ent-1",
		"X-Tenant-Id":       "ent-1",
		"X-Domain":          "copilot.tencent.com",
		"User-Agent":        "WorkBuddy/5.12.3",
		"X-Client-Version":  "5.12.3",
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
	RefreshHeaders(req2, c)
	if req2.Header.Get("X-Refresh-Token") != "rt-xyz" {
		t.Error("X-Refresh-Token 缺失")
	}
	if req2.Header.Get("X-Auth-Refresh-Source") != "plugin" {
		t.Error("X-Auth-Refresh-Source 应为 plugin")
	}
	if req2.Header.Get("User-Agent") != "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0" {
		t.Errorf("refresh 应走 RPC UA，got %q", req2.Header.Get("User-Agent"))
	}
	if req2.Header.Get("Accept") != "application/json, text/plain, */*" {
		t.Errorf("refresh Accept=%q", req2.Header.Get("Accept"))
	}
}
