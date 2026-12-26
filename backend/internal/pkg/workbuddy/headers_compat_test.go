//go:build unit

package workbuddy

// headers_compat_test.go 桌面 chat 兼容档（WB_DESKTOP_CHAT_COMPAT）与 X-Private-Data 测试。
// 5.13.x 起默认 chat 已采用官方 SDK 头集（无 X-Requested-With / X-CodeBuddy-Request /
// acp-connection-id，带 x-stainless 7.39.0 与 X-Agent-*）；兼容档额外发 B3 parent 链。

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestAttributionOfficialProductAndPrivateData(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://example.com", nil)
	injectAttribution(req, Credentials{})
	if got := req.Header.Get("X-Product"); got != "SaaS" {
		t.Errorf("X-Product=%q want SaaS（官方值）", got)
	}
	// 保留二开既有 X-Private-Data 默认 "true" 与 env 覆盖口径。
	if got := req.Header.Get("X-Private-Data"); got != "true" {
		t.Errorf("X-Private-Data=%q want true（默认桌面口径）", got)
	}
	t.Setenv("WB_PRIVATE_DATA", "false")
	req2, _ := http.NewRequest(http.MethodPost, "https://example.com", nil)
	injectAttribution(req2, Credentials{})
	if got := req2.Header.Get("X-Private-Data"); got != "false" {
		t.Errorf("X-Private-Data=%q want false（显式覆盖）", got)
	}
}

func TestDesktopChatCompatSDKProfile(t *testing.T) {
	t.Setenv("WB_DESKTOP_CHAT_COMPAT", "1")
	req, _ := http.NewRequest(http.MethodPost, "https://example.com", nil)
	ChatHeaders(req, Credentials{UID: "u1", AccessToken: "tok"}, ChatMeta{})

	// 5.13.x chat 不发浏览器系/旧版请求头（兼容档同样不发）。
	for _, name := range []string{"Origin", "Referer", "Accept-Language", "X-Requested-With", "X-CodeBuddy-Request", "acp-connection-id", "X-Machine-ID", "X-Session-ID"} {
		if req.Header.Get(name) != "" {
			t.Errorf("兼容档不应发 %s", name)
		}
	}
	// SDK 指纹族存在，版本为 7.39.0。
	for _, name := range []string{
		"X-Stainless-Lang", "X-Stainless-Package-Version", "X-Stainless-OS",
		"X-Stainless-Arch", "X-Stainless-Runtime", "X-Stainless-Runtime-Version",
		"X-Stainless-Retry-Count",
	} {
		if req.Header.Get(name) == "" {
			t.Errorf("兼容档缺少 %s", name)
		}
	}
	if got := req.Header.Get("X-Stainless-Package-Version"); got != "7.39.0" {
		t.Errorf("X-Stainless-Package-Version=%q want 7.39.0", got)
	}
	if _, has := req.Header["X-Stainless-Timeout"]; has {
		t.Error("不应带 X-Stainless-Timeout（桌面预算未核实）")
	}
	// 兼容档额外 B3 parent 族：四段 b3 与 traceparent 一致。
	b3 := firstHeader(req.Header["b3"]) // 直写小写键，Get 规范化查不到
	parts := strings.Split(b3, "-")
	if len(parts) != 4 {
		t.Fatalf("b3=%q want 四段", b3)
	}
	if req.Header.Get("X-B3-TraceId") != parts[0] || req.Header.Get("X-B3-SpanId") != parts[1] ||
		req.Header.Get("X-B3-ParentSpanId") != parts[3] || parts[2] != "1" {
		t.Errorf("b3 与 X-B3-* 不同源: b3=%q trace=%q span=%q parent=%q", b3,
			req.Header.Get("X-B3-TraceId"), req.Header.Get("X-B3-SpanId"), req.Header.Get("X-B3-ParentSpanId"))
	}
	if tp := firstHeader(req.Header["traceparent"]); tp != "00-"+parts[0]+"-"+parts[1]+"-01" {
		t.Errorf("traceparent=%q 与 b3 不一致", tp)
	}
	// 会话头族与鉴权保持。
	if req.Header.Get("X-Conversation-ID") == "" || req.Header.Get("Authorization") == "" {
		t.Error("兼容档不应影响会话头族与鉴权")
	}
	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("兼容档 Accept=%q want application/json", got)
	}
}

func firstHeader(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

func TestDesktopChatCompatDefaultOff(t *testing.T) {
	os.Unsetenv("WB_DESKTOP_CHAT_COMPAT")
	req, _ := http.NewRequest(http.MethodPost, "https://example.com", nil)
	ChatHeaders(req, Credentials{UID: "u1", AccessToken: "tok"}, ChatMeta{})
	// 5.13.x 默认档：同样不发 X-CodeBuddy-Request / X-Requested-With / 浏览器头，
	// 带 x-stainless-*，但不发兼容档专属的 B3 ParentSpanId / 四段 b3 / traceparent。
	for _, name := range []string{"X-CodeBuddy-Request", "X-Requested-With", "Origin", "Referer", "X-Machine-ID", "X-Session-ID", "X-B3-ParentSpanId"} {
		if req.Header.Get(name) != "" {
			t.Errorf("默认档不应发 %s", name)
		}
	}
	if req.Header.Get("X-Stainless-Lang") == "" || req.Header.Get("X-Stainless-Package-Version") != "7.39.0" {
		t.Errorf("默认档应带 5.13.x x-stainless 指纹: lang=%q ver=%q", req.Header.Get("X-Stainless-Lang"), req.Header.Get("X-Stainless-Package-Version"))
	}
	if _, has := req.Header["b3"]; has {
		t.Error("默认档不应发四段 b3 单头")
	}
	if _, has := req.Header["traceparent"]; has {
		t.Error("默认档不应发 traceparent")
	}
	// 默认档 ID 形态：CN X-Conversation-Request-ID 为 32 hex UUIDv7，X-Trace-ID 独立 32 hex。
	if !isHexUUIDv7(req.Header.Get("X-Conversation-Request-ID")) {
		t.Errorf("CN 轮主键应为 32 hex UUIDv7: %q", req.Header.Get("X-Conversation-Request-ID"))
	}
}
