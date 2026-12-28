//go:build unit

package workbuddy

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type wbRoundTripFn func(*http.Request) (*http.Response, error)

func (f wbRoundTripFn) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// ---------------------------------------------------------------------------
// W1+W2：CN 会话 UUIDv4 复用、UUIDv7 轮次/消息 ID、trace/B3 头
// ---------------------------------------------------------------------------

func TestCNConversationUUIDv4Rules(t *testing.T) {
	// 合法 UUIDv4（含大写与无连字符）规范化小写带连字符直接沿用。
	u := newUUIDv4Hyphenated()
	upper := strings.ToUpper(u)
	got := cnConversationUUIDv4(upper)
	if got != u {
		t.Errorf("入站 UUIDv4 应规范化沿用: got %q want %q", got, u)
	}
	compact := strings.ReplaceAll(u, "-", "")
	if got := cnConversationUUIDv4(compact); got != u {
		t.Errorf("32 hex UUIDv4 应规范化: got %q want %q", got, u)
	}
	// 非 UUID key 稳定映射 UUIDv4，不同 key 不同值。
	a1, a2 := cnConversationUUIDv4("conv-session-A"), cnConversationUUIDv4("conv-session-A")
	b := cnConversationUUIDv4("conv-session-B")
	if a1 != a2 || a1 == b || a1 == "conv-session-A" {
		t.Errorf("映射稳定性/区分性失败: %q %q %q", a1, a2, b)
	}
	for _, s := range []string{a1, b} {
		_, ok := parseCanonicalUUIDv4(s)
		if !ok || len(s) != 36 {
			t.Errorf("非 UUIDv4 形态: %q", s)
		}
	}
	// v1 等其他版本 UUID 不作为 UUIDv4 沿用，走哈希映射。
	notV4 := "00000000-0000-1000-8000-000000000000"
	if got := cnConversationUUIDv4(notV4); got == notV4 {
		t.Errorf("非 v4 UUID 不应原样沿用: %q", got)
	}
}

func TestCNChatSessionAndTurnIDs(t *testing.T) {
	cred := Credentials{AccessToken: "at", UID: "u1", Realm: "cn"}
	// 同一 CacheKeyID 跨轮复用同一个 X-Conversation-ID；轮主键与消息 ID 为 UUIDv7。
	mk := func(meta ChatMeta) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		ChatHeaders(req, cred, meta)
		return req
	}
	r1 := mk(ChatMeta{CacheKeyID: "sticky-key-1", ConversationRequestID: NewMessageID()})
	r2 := mk(ChatMeta{CacheKeyID: "sticky-key-1", ConversationRequestID: NewMessageID()})
	if r1.Header.Get("X-Conversation-ID") != r2.Header.Get("X-Conversation-ID") {
		t.Errorf("同会话跨轮 X-Conversation-ID 不稳定: %q vs %q", r1.Header.Get("X-Conversation-ID"), r2.Header.Get("X-Conversation-ID"))
	}
	if r1.Header.Get("X-Conversation-Request-ID") == r2.Header.Get("X-Conversation-Request-ID") {
		t.Errorf("不同轮应各自新轮主键")
	}
	for _, r := range []*http.Request{r1, r2} {
		convReq := r.Header.Get("X-Conversation-Request-ID")
		msg := r.Header.Get("X-Conversation-Message-ID")
		trace := r.Header.Get("X-Trace-ID")
		if !isHexUUIDv7(convReq) || !isHexUUIDv7(msg) {
			t.Fatalf("CN 轮主键/消息 ID 必须为无连字符 UUIDv7: convReq=%q msg=%q", convReq, msg)
		}
		if msg == convReq {
			t.Error("message_id 应与轮主键不同值")
		}
		if r.Header.Get("X-Request-ID") != msg || r.Header.Get("X-Root-Request-ID") != convReq {
			t.Error("X-Request-ID 应等于 messageID 且 X-Root-Request-ID 等于轮主键")
		}
		if len(trace) != 32 || !validTraceID(trace) || trace == convReq {
			t.Errorf("CN trace_id 应为独立随机 32 hex: %q", trace)
		}
		if r.Header.Get("X-B3-TraceId") != trace || r.Header.Get("X-B3-SpanId") != msg[:16] || r.Header.Get("X-B3-Sampled") != "1" {
			t.Errorf("B3 头族不一致: %v", r.Header)
		}
		assertBaggage8Members(t, r)
	}
	// 上层传入合法 32 hex UUIDv7 轮主键时沿用（轮内重试可复用）。
	validTurn := NewHexIDV7()
	r3 := mk(ChatMeta{ConversationRequestID: validTurn, TraceID: "0123456789abcdef0123456789abcdef"})
	if r3.Header.Get("X-Conversation-Request-ID") != validTurn || r3.Header.Get("X-Trace-ID") != "0123456789abcdef0123456789abcdef" {
		t.Errorf("显式合法 UUIDv7 轮主键与 trace 应沿用: %v", r3.Header)
	}

	// 会话源优先级 meta.ConversationID > meta.CacheKeyID。
	r4 := mk(ChatMeta{ConversationID: "explicit-key", CacheKeyID: "cache-key"})
	if got := r4.Header.Get("X-Conversation-ID"); got != cnConversationUUIDv4("explicit-key") {
		t.Errorf("meta.ConversationID 优先级错误: %q", got)
	}
	// 无会话标识随机 UUIDv4。
	r5, r6 := mk(ChatMeta{}), mk(ChatMeta{})
	if r5.Header.Get("X-Conversation-ID") == r6.Header.Get("X-Conversation-ID") {
		t.Error("无会话标识时应随机生成 UUIDv4")
	}
}

func TestUUIDv7LayoutAndConversationKeyFromBody(t *testing.T) {
	before := time.Now().UnixMilli()
	id := NewHexIDV7()
	after := time.Now().UnixMilli()
	if len(id) != 32 {
		t.Fatalf("len=%d want 32", len(id))
	}
	if _, err := hex.DecodeString(id); err != nil {
		t.Fatalf("非 hex: %v", err)
	}
	if id[12] != '7' || !strings.ContainsRune("89ab", rune(id[16])) {
		t.Errorf("版本位/variant 错误: %q", id)
	}
	ms, err := strconv.ParseInt(id[:12], 16, 64)
	if err != nil || ms < before || ms > after {
		t.Errorf("时间戳前缀 %d 不在 [%d,%d] 内", ms, before, after)
	}

	for _, tc := range []struct{ body, want string }{
		{`{"metadata":{"conversation_id":"c1","conversationId":"c2"},"conversation_id":"c3"}`, "c1"},
		{`{"metadata":{"conversationId":"c2"}}`, "c2"},
		{`{"conversation_id":"c3"}`, "c3"},
		{`{"conversationId":"c4"}`, "c4"},
		{`{"metadata":{"conversation_id":"  "}}`, ""},
	} {
		if got := ConversationKeyFromBody([]byte(tc.body)); got != tc.want {
			t.Errorf("ConversationKeyFromBody(%s)=%q want %q", tc.body, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// body 客户端形态字段、剔除键与 content 归一
// ---------------------------------------------------------------------------

func TestPayloadExtrasAndContentNormalization(t *testing.T) {
	cred := cnCred()
	convKey := "session-extras-1"
	in := []byte(`{
		"model":"glm-5.2","store":true,"prompt_cache_retention":"24h",
		"messages":[
			{"role":"user","content":null},
			{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"c1","content":""},
			{"role":"assistant","content":[]}
		]
	}`)
	// 末条是 assistant content=[] → 归一为 ""，且 initiator = "agent"。
	out := PrepareChatBodyWithSession(cred, in, "", convKey)
	obj := parseObj(t, out)
	if _, has := obj["store"]; has {
		t.Error("store 应删除")
	}
	if _, has := obj["prompt_cache_retention"]; has {
		t.Error("prompt_cache_retention 应删除")
	}
	if obj["cache_retention"] != "long" {
		t.Errorf("cache_retention=%v want long", obj["cache_retention"])
	}
	if _, has := obj["reasoning_summary"]; has {
		t.Errorf("未开推理不应补 reasoning_summary: %v", obj["reasoning_summary"])
	}
	if _, has := obj["prompt_cache_key"]; has {
		t.Error("CN 不应注入 prompt_cache_key")
	}
	msgs := obj["messages"].([]any)
	// 工具配对完整时序：assistant(tool_calls) + tool 结果相邻，其后 assistant("")。
	var lastRole string
	for _, m := range msgs {
		mm := m.(map[string]any)
		if v, has := mm["content"]; !has || v != "" {
			t.Errorf("空 content 应归一为 \"\"，got %v (msg=%v)", v, mm)
		}
		lastRole = mm["role"].(string)
	}
	_ = lastRole

	ev, ok := obj["extra_vars"].(map[string]any)
	if !ok {
		t.Fatalf("extra_vars 缺失: %v", obj["extra_vars"])
	}
	if ev["interactionType"] != "prompt" || ev["initiator"] != "agent" {
		t.Errorf("extra_vars initiator/interactionType=%v/%v", ev["initiator"], ev["interactionType"])
	}
	hmStr, ok := ev["harnessMetadata"].(string)
	if !ok {
		t.Fatalf("harnessMetadata 必须是 JSON 字符串而非对象: %T", ev["harnessMetadata"])
	}
	// 键顺序字节级核对（schemaVersion 在 harnessVersion 之前等）。
	wantPrefix := `{"schemaVersion":1,"harnessVersion":"`
	if !strings.HasPrefix(hmStr, wantPrefix) {
		t.Errorf("harnessMetadata 键顺序前缀不符: %s", hmStr)
	}
	var hm map[string]any
	if err := json.Unmarshal([]byte(hmStr), &hm); err != nil {
		t.Fatalf("harnessMetadata JSON 解析: %v", err)
	}
	if hm["schemaVersion"] != float64(1) || hm["harnessVersion"] != cliVersion(cred) || hm["stepIndex"] != float64(0) {
		t.Errorf("harnessMetadata 字段值=%v", hm)
	}
	ctxID, _ := hm["contextWindowId"].(string)
	if _, ok := parseCanonicalUUIDv4(ctxID); ok {
		t.Errorf("contextWindowId 应为 UUIDv7 而非 v4: %s", ctxID)
	}
	if len(ctxID) != 36 || ctxID[14] != '7' {
		t.Errorf("contextWindowId 应为带连字符 UUIDv7: %q", ctxID)
	}
	// 同会话跨轮 contextWindowId 稳定，且整次 PrepareChatBody 输出确定性一致。
	out2 := PrepareChatBodyWithSession(cred, in, "", convKey)
	if string(out) != string(out2) {
		t.Error("同入参 PrepareChatBody 输出应确定性一致")
	}
	otherObj := parseObj(t, PrepareChatBodyWithSession(cred, in, "", "other-conv-key"))
	otherCtx := otherObj["extra_vars"].(map[string]any)["harnessMetadata"].(string)
	if otherCtx == hmStr {
		t.Error("不同会话应派生不同 contextWindowId")
	}

	// 末条 user → initiator=user；reasoning 判据各分支与已有键不覆盖。
	for _, tc := range []struct {
		extra string
		want  bool
	}{
		{`,"reasoning_effort":"none"`, true},
		{`,"reasoningEffort":"high"`, true},
		{`,"reasoning":{"effort":"low"}`, true},
		{`,"thinking":{"type":"ENABLED"}`, true},
		{`,"thinking":{"type":"disabled"}`, false},
		{``, false},
	} {
		b := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]` + tc.extra + `}`)
		o := parseObj(t, PrepareChatBody(cred, b, convKey))
		_, has := o["reasoning_summary"]
		if has != tc.want {
			t.Errorf("extra=%s reasoning_summary has=%v want %v", tc.extra, has, tc.want)
		}
		if tc.want && o["reasoning_summary"] != "auto" {
			t.Errorf("reasoning_summary=%v want auto", o["reasoning_summary"])
		}
	}

	// 已有三键原样保留不覆盖。
	keep := []byte(`{"model":"m","cache_retention":"short","reasoning_summary":"off","extra_vars":{"mine":1},"messages":[{"role":"assistant","content":"done"},{"role":"user","content":"q"}]}`)
	ko := parseObj(t, PrepareChatBody(cred, keep, convKey))
	if ko["cache_retention"] != "short" || ko["reasoning_summary"] != "off" || ko["extra_vars"].(map[string]any)["mine"] != float64(1) {
		t.Errorf("已有字段不应被覆盖: %v", ko)
	}
	keo := ko["extra_vars"].(map[string]any)
	_ = keo
	// 末条 user initiator 应为 user（再测一次无 extra_vars 覆盖的）。
	uo := parseObj(t, PrepareChatBody(cred, []byte(`{"model":"m","messages":[{"role":"user","content":"q"},{"role":"assistant","content":"a"},{"role":"user","content":"next"}]}`), convKey))
	if uo["extra_vars"].(map[string]any)["initiator"] != "user" {
		t.Errorf("末条 user 应 initiator=user")
	}
}

// ---------------------------------------------------------------------------
// 媒体模型排除名单
// ---------------------------------------------------------------------------

func TestMediaModelExcludedWithoutTags(t *testing.T) {
	for _, id := range fpKnownMediaModelIDs {
		if !nonChatModel(id, 32768, nil) || !nonChatModel(strings.ToUpper(id), 32768, nil) {
			t.Errorf("媒体模型 %q 无 tags 时也应被 nonChatModel 排除", id)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v3/config", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"models":[{"id":"hunyuan-image-alpha","name":"img","maxOutputTokens":8192}]}}`))
	})
	mux.HandleFunc("/console/enterprises/personal/models", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"models":[{"id":"glm-5.2","name":"GLM","maxOutputTokens":16384},{"id":"hy-image-3.5","maxOutputTokens":8192}]}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(srv)
	out, err := c.FetchModels(context.Background(), cnCred())
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	for _, mi := range out {
		if knownMediaModel(mi.ID) {
			t.Errorf("媒体模型不应混入目录: %s", mi.ID)
		}
	}
	if len(out) == 0 || out[0].ID != "glm-5.2" {
		t.Errorf("普通对话模型应保留: %+v", out)
	}
}

// ---------------------------------------------------------------------------
// 重试/裸 500 辅助函数
// ---------------------------------------------------------------------------

func TestIsModelParamInvalidFamily(t *testing.T) {
	for _, body := range []string{
		`{"code":11133,"msg":"bad"}`,
		`{"code": 11133}`,
		`{"code":"11133"}`,
		`{"extError":{"code":"model_param_invalid"}}`,
		`Invalid Request Parameters here`,
		`request parameters do not meet the current model requirements`,
	} {
		if !IsModelParamInvalid(body) {
			t.Errorf("应命中 11133 家族: %s", body)
		}
	}
	for _, body := range []string{
		`{"code":11103,"msg":"Backend [x] is not supported"}`,
		`{"code":11135,"msg":"invalid image"}`,
		`{"code":111530}`,
		`{"code":6004,"msg":"rate limit"}`,
		``,
	} {
		if IsModelParamInvalid(body) {
			t.Errorf("不应命中 11133 家族: %s", body)
		}
	}
}

func TestIsAfterToolsRefusedAndReplyAfterTools(t *testing.T) {
	for _, s := range []string{
		`request must end with a user message`, `MUST END WITH A USER MESSAGE`,
		`{"code":11153,"msg":"x"}`, `{"code":"11153"}`, `{"code": 11153 }`,
	} {
		if !IsAfterToolsRefused(s) {
			t.Errorf("IsAfterToolsRefused 应命中: %s", s)
		}
	}
	for _, s := range []string{`{"code":111530}`, `must end with tool message`, ``} {
		if IsAfterToolsRefused(s) {
			t.Errorf("IsAfterToolsRefused 不应命中: %s", s)
		}
	}

	positive := []byte(`{"model":"m","messages":[
		{"role":"assistant","tool_calls":[{"id":"c1"}]},
		{"role":"tool","tool_call_id":"c1","content":"res"},
		{"role":"user","content":"u1"},{"role":"user","content":"u2"}]}`)
	fixed, ok := ReplyAfterTools(positive)
	if !ok {
		t.Fatal("tool 后接连续 user 应触发修复")
	}
	msgs := parseObj(t, fixed)["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("修复后消息数=%d want 5", len(msgs))
	}
	ins := msgs[2].(map[string]any)
	if ins["role"] != "assistant" || ins["content"] != "" {
		t.Errorf("插入消息=%v", ins)
	}
	if msgs[1].(map[string]any)["role"] != "tool" || msgs[3].(map[string]any)["role"] != "user" {
		t.Error("插入位置应在最后一条 tool 之后、第一条尾部 user 之前")
	}

	negatives := []string{
		``, `not json`, `{}`,
		`{"messages":[]}`,
		`{"messages":[{"role":"tool","content":"r"}]}`,
		`{"messages":[{"role":"tool","content":"r"},{"role":"user","content":"u"},{"role":"assistant","content":"prefill"}]}`,
		`{"messages":[{"role":"tool","content":"r"},{"role":"system","content":"note"},{"role":"user","content":"u"}]}`,
		`{"messages":[{"role":"user","content":"u1"},{"role":"user","content":"u2"}]}`,
	}
	for _, n := range negatives {
		if out, ok := ReplyAfterTools([]byte(n)); ok || out != nil {
			t.Errorf("不符合形态应返回 (nil,false): %s → %s,%v", n, out, ok)
		}
	}
}

func TestRepackToolResultBlocksB6Boundaries(t *testing.T) {
	call := func(id string) map[string]any {
		return map[string]any{"id": id, "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}}
	}
	// 1. 中间夹纯文本 assistant 不断开：结果收齐，纯文本后移，不被误判成组头。
	msgs := []any{
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{call("c1"), call("c2")}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r1"},
		map[string]any{"role": "assistant", "content": "纯文本插话"},
		map[string]any{"role": "tool", "tool_call_id": "c2", "content": "r2"},
	}
	out, ch := RepackToolResultBlocks(msgs)
	if !ch || len(out) != 4 {
		t.Fatalf("应重排: changed=%v out=%v", ch, out)
	}
	if out[1].(map[string]any)["role"] != "tool" || out[2].(map[string]any)["role"] != "tool" ||
		out[3].(map[string]any)["role"] != "assistant" {
		t.Errorf("重排顺序错误: %v", out)
	}
	// 交完整修复链后两个工具结果均保留不被孤儿清理。
	full, _ := RepairToolPairing(msgs)
	if len(full) != 4 {
		t.Errorf("完整修复链不应丢配对结果: %v", full)
	}

	// 2. 首条结果前遇到 user：不误后移也不跨轮吸结果。
	msgs2 := []any{
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{call("call_0")}},
		map[string]any{"role": "user", "content": "new turn"},
		map[string]any{"role": "tool", "tool_call_id": "call_0", "content": "other turn"},
	}
	out2, ch2 := RepackToolResultBlocks(msgs2)
	if ch2 || len(out2) != 3 || out2[1].(map[string]any)["role"] != "user" {
		t.Errorf("首条结果前 user 应 break 保持原序: changed=%v out=%v", ch2, out2)
	}

	// 3. 下一组带 tool_calls 的 assistant 组头绝不吞进 between。
	msgs3 := []any{
		map[string]any{"role": "assistant", "tool_calls": []any{call("a1")}},
		map[string]any{"role": "system", "content": "hook"},
		map[string]any{"role": "tool", "tool_call_id": "a1", "content": "ra"},
		map[string]any{"role": "assistant", "tool_calls": []any{call("b1")}},
		map[string]any{"role": "tool", "tool_call_id": "b1", "content": "rb"},
	}
	out3, _ := RepackToolResultBlocks(msgs3)
	var roles3 []string
	for _, m := range out3 {
		roles3 = append(roles3, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles3, ",") != "assistant,tool,system,assistant,tool" {
		t.Errorf("组头/结果/插入物顺序不符预期: %v", roles3)
	}
	if len(out3[3].(map[string]any)["tool_calls"].([]any)) == 0 ||
		out3[3].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["id"] != "b1" {
		t.Errorf("b1 组头应保持原位不被吞: %v", out3)
	}
}

func TestBare500AndWWWAuthenticate(t *testing.T) {
	if HasAnyBusinessCode([]byte(`{"code":0}`)) || HasAnyBusinessCode([]byte(`{"code":"0"}`)) ||
		HasAnyBusinessCode([]byte(`{}`)) || HasAnyBusinessCode([]byte(`plain text`)) ||
		HasAnyBusinessCode([]byte(`{"code":""}`)) {
		t.Error("code 缺失或为 0 / 空串不应算有业务码")
	}
	if !HasAnyBusinessCode([]byte(`{"error":{"code":11353}}`)) || !HasAnyBusinessCode([]byte(`[{"code":1}]`)) {
		t.Error("嵌套或数组内非零 code 应算有业务码")
	}
	if !IsBareServer500(500, []byte("gateway error")) || IsBareServer500(500, []byte(`{"code":11353}`)) ||
		IsBareServer500(502, []byte("gateway error")) {
		t.Error("IsBareServer500 判定错误")
	}

	c := NewClient(&http.Client{Transport: wbRoundTripFn(func(r *http.Request) (*http.Response, error) {
		h := http.Header{"Content-Type": []string{"application/json"}}
		h.Set("WWW-Authenticate", `Bearer realm="wb", error="invalid_token"`)
		return &http.Response{StatusCode: 500, Header: h, Body: io.NopCloser(strings.NewReader(`upstream gateway error`))}, nil
	})})
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/test", nil)
	_, _, err := c.doJSONRaw(context.Background(), req)
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("want *Error, got %v", err)
	}
	if ue.WWWAuthenticate != `Bearer realm="wb", error="invalid_token"` || !ue.Bare500 {
		t.Errorf("Error 字段=%+v", ue)
	}
	if strings.Contains(ue.Msg, "WWW-Authenticate") {
		t.Errorf("WWW-Authenticate 不应拼进透传 Msg: %q", ue.Msg)
	}

	// WWW-Authenticate 超 160 字符截断。
	longWA := strings.Repeat("a", 300)
	c2 := NewClient(&http.Client{Transport: wbRoundTripFn(func(r *http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("WWW-Authenticate", longWA)
		return &http.Response{StatusCode: 503, Header: h, Body: io.NopCloser(strings.NewReader(`{"code":500,"msg":"busy"}`))}, nil
	})})
	_, _, err = c2.doJSONRaw(context.Background(), req)
	errors.As(err, &ue)
	if len([]rune(ue.WWWAuthenticate)) > 164 || ue.WWWAuthenticate == "" || ue.Bare500 {
		t.Errorf("WWW-Authenticate 截断/非裸500失败: len=%d bare=%v", len([]rune(ue.WWWAuthenticate)), ue.Bare500)
	}
}

// ---------------------------------------------------------------------------
// O2：RefreshToken 401/403 拒绝识别
// ---------------------------------------------------------------------------

func TestRefreshTokenRejected401403AndTransient(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wwwAuth  string
		rejected bool
		code     int
	}{
		{"12153 code", 200, `{"code":12153,"msg":"Offline user session not found"}`, "", true, 12153},
		{"12153 http400", 400, `{"code":12153,"msg":"expired"}`, "", true, 12153},
		{"bare 401 html", 401, `<html>401 Authorization Required</html>`, `Bearer error="invalid_token"`, true, 401},
		{"403 with code", 403, `{"code":12153,"msg":"forbidden session"}`, "", true, 12153},
		// Hub authentication handling: an ordinary permission denial is not a dead RT.
		{"403 other code", 403, `{"code":14099,"msg":"denied"}`, "", false, 0},
		{"401 intermediary html", 401, `<html>401 Authorization Required</html>`, "", false, 0},
		{"401 doctype html", 401, `<!DOCTYPE html><title>Unauthorized</title>`, "", false, 0},
		{"403 intermediary html", 403, `<html>Forbidden</html>`, "", false, 0},
		{"403 explicit challenge", 403, `<html>Forbidden</html>`, `Bearer error="invalid_token"`, true, 403},
		{"401 no code json", 401, `{"message":"Unauthorized"}`, "", true, 401},
		{"500 transient", 500, `upstream error`, "", false, 0},
		{"502 transient", 502, `bad gateway`, "", false, 0},
		{"407 proxy auth", 407, `proxy required`, "", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewClient(&http.Client{Transport: wbRoundTripFn(func(r *http.Request) (*http.Response, error) {
				h := http.Header{"Content-Type": []string{"application/json"}}
				if tc.wwwAuth != "" {
					h.Set("WWW-Authenticate", tc.wwwAuth)
				}
				return &http.Response{StatusCode: tc.status, Header: h, Body: http.NoBody}, nil
			})})
			// 用 httptest.Server 让 body 真实可读。
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tc.wwwAuth != "" {
					w.Header().Set("WWW-Authenticate", tc.wwwAuth)
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			c = newTestClient(srv)
			_, err := c.RefreshToken(context.Background(), Credentials{AccessToken: "at", RefreshToken: "rt"})
			var rej *RefreshTokenRejectedError
			got := errors.As(err, &rej)
			if got != tc.rejected {
				t.Fatalf("rejected=%v want %v, err=%v", got, tc.rejected, err)
			}
			if tc.rejected && rej.Code != tc.code {
				t.Errorf("Code=%d want %d", rej.Code, tc.code)
			}
			if tc.wwwAuth != "" && tc.rejected && !strings.Contains(rej.Error(), "WWW-Authenticate") {
				t.Errorf("拒绝错误详情应带 WWW-Authenticate 诊断: %s", rej.Error())
			}
		})
	}
}

// ---------------------------------------------------------------------------
// W2 基址隔离与 /v3/config host 固定
// ---------------------------------------------------------------------------

func TestCNBaseURLAndV3Isolation(t *testing.T) {
	t.Setenv("WB_CN_CHAT_BASE", "")
	c := NewClient(nil)
	cn := cnCred()
	if got := c.chatBase(cn); got != "https://www.workbuddy.cn" {
		t.Errorf("CN chatBase=%q want www.workbuddy.cn", got)
	}
	if got := c.v3ConfigBase(cn); got != "https://copilot.tencent.com" {
		t.Errorf("v3ConfigBase=%q 应固定 copilot.tencent.com", got)
	}
	if got := c.billingBase(cn); got != "https://www.codebuddy.cn" {
		t.Errorf("billingBase 不应变: %q", got)
	}
	// env 覆盖只影响 chatBase，不影响 /v3/config 基址。
	t.Setenv("WB_CN_CHAT_BASE", "https://override.example.com/")
	if got := c.chatBase(cn); got != "https://override.example.com" {
		t.Errorf("WB_CN_CHAT_BASE 覆盖失效: %q", got)
	}
	if got := c.v3ConfigBase(cn); got != "https://copilot.tencent.com" {
		t.Errorf("WB_CN_CHAT_BASE 不应把 /v3/config 带走: %q", got)
	}
	gl := globalCred()
	if c.chatBase(gl) != globalBase || c.v3ConfigBase(gl) != globalBase {
		t.Errorf("Global 基址不变: %q %q", c.chatBase(gl), c.v3ConfigBase(gl))
	}

	// 企业模型目录与 chat/refresh 走新 chatBase，/v3/config 走 rpcBaseCN。
	t.Setenv("WB_CN_CHAT_BASE", "")
	var seenURLs []string
	rt := wbRoundTripFn(func(r *http.Request) (*http.Response, error) {
		seenURLs = append(seenURLs, r.URL.String())
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[{"id":"glm-5.2","maxOutputTokens":8192}]}}`))}, nil
	})
	c = NewClient(&http.Client{Transport: rt})
	_, _ = c.FetchModels(context.Background(), cn)
	joined := strings.Join(seenURLs, "\n")
	if !strings.Contains(joined, "https://www.workbuddy.cn/console/enterprises/personal/models") ||
		!strings.Contains(joined, "https://copilot.tencent.com/v3/config") ||
		strings.Contains(joined, "https://www.workbuddy.cn/v3/config") {
		t.Errorf("基址隔离路由不符预期:\n%s", joined)
	}
	// refresh 也走新 chatBase 且带 chat 同形 UA。
	rtRefresh := wbRoundTripFn(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://www.workbuddy.cn/v2/plugin/auth/token/refresh" {
			t.Errorf("refresh URL=%s", r.URL.String())
		}
		if r.Header.Get("User-Agent") != defaultWorkBuddyUA(cn) {
			t.Errorf("CN refresh UA=%q want chat UA", r.Header.Get("User-Agent"))
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"accessToken":"new-at","expiresIn":3600}}`))}, nil
	})
	c = NewClient(&http.Client{Transport: rtRefresh})
	if _, err := c.RefreshToken(context.Background(), Credentials{AccessToken: "at", RefreshToken: "rt"}); err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
}

func TestCheckinAlreadyRepeatMarkers(t *testing.T) {
	for _, m := range []string{"repeat", "Repeat checkin already recorded", "已签到", "already checked in"} {
		if !isAlreadyCheckinMsg(m) {
			t.Errorf("应判为重复签到: %q", m)
		}
	}
	for _, m := range []string{"repeat checkin failed", "repeat fail: timeout", "already failed today", "签到失败", "重复签到失败，请重试"} {
		if isAlreadyCheckinMsg(m) {
			t.Errorf("含失败硬词不应误判为已签到: %q", m)
		}
	}
	// IsAlreadyCheckin 导出入口同样生效。
	ue := &Error{Msg: "repeat"}
	if !IsAlreadyCheckin(ue) {
		t.Error("IsAlreadyCheckin 应识别 repeat")
	}
}
