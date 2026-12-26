//go:build unit

package qoder

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPorterGeneratedConstantsByteExact(t *testing.T) {
	// 由 Python AST 从源文件提取的字节 hex（避免人工转写中文标点失真）。
	wantHex := "0a5b5b716f6465722d70726f78793a20e5b7b2e79c81e795a5e4b8ade997b4e58685e5aeb9efbc9be5a682e99c80e5ae8ce695b4e58685e5aeb9efbc8ce8afb7e9878de696b0e8b083e794a8e5afb9e5ba94e5b7a5e585b7e68896e8afbbe58f96e58e9fe5a78be58685e5aeb95d5d0a"
	wantBytes, err := hex.DecodeString(wantHex)
	if err != nil {
		t.Fatal(err)
	}
	if toolResultOmissionMarker != string(wantBytes) {
		t.Fatalf("marker bytes mismatch:\n got %x\nwant %x", toolResultOmissionMarker, wantHex)
	}
	if strings.Contains(toolResultOmissionMarker, fmt.Sprintf("%d", 123)) || strings.Contains(toolResultOmissionMarker, "命令") {
		t.Fatal("marker must be fixed and tool-neutral")
	}
	if queueFinishPath != "/algo/api/v2/service/ask/finish?Encode=1" {
		t.Fatalf("queueFinishPath = %q", queueFinishPath)
	}
	if defaultCOSYVersion != "1.2.2-hotfix.2" || toolResultKeepTailDefault != 3 {
		t.Fatalf("defaults: %q / %d", defaultCOSYVersion, toolResultKeepTailDefault)
	}
}

func TestCachedMachineIdentityReadOnlyAndSSEHeaders(t *testing.T) {
	var spawnCalls atomic.Int32
	resetUmidState(t, func(_, _ string) MachineIdentity {
		spawnCalls.Add(1)
		return MachineIdentity{MachineToken: "subproc-t", MachineType: "subproc-y", MachineCode: "subproc-c"}
	})
	diskIdent := MachineIdentity{MachineToken: "umid-tok", MachineType: "umid-type", MachineCode: "umid-code"}
	seedUmidDiskCache(t, "cn", diskIdent)

	id := goldIdentity()
	id.Realm = "cn"
	s, err := NewCosySession(id)
	if err != nil {
		t.Fatal(err)
	}
	if s.Realm != "cn" {
		t.Fatalf("session realm = %q", s.Realm)
	}
	h := s.Headers(goldBody, "https://gateway.qoder.com.cn"+ChatPath, "dfmodel", true, "")
	if h.Get("cosy-machinetoken") != "umid-tok" || h.Get("cosy-machinetype") != "umid-type" ||
		h.Get("cosy-machinecode") != "umid-code" || h.Get("cosy-machineid") != s.MachineID {
		t.Fatalf("SSE headers should use cached UMID: %v", h)
	}
	if h.Get("cosy-clientip") != "" || h.Get("cosy-machinehostname") == "" {
		t.Fatalf("app SSE machineip/hostname mismatch: %v", h)
	}

	// 无缓存区域：回退派生值且不伪造 machinecode，不触发子进程。
	h2 := s.Headers(goldBody, "https://gateway.qoder.com.cn"+ChatPath, "", false, "application/json")
	_ = h2
	sIntl, err := NewCosySession(Identity{UID: id.UID, AccessToken: "dt-x", Realm: "intl"})
	if err != nil {
		t.Fatal(err)
	}
	hi := sIntl.Headers(goldBody, "https://api.qoder.sh"+ChatPath, "m1", true, "")
	if hi.Get("cosy-machinetoken") != sIntl.MachineToken || hi.Get("cosy-machinetype") != sIntl.MachineType {
		t.Fatalf("intl fallback derived token/type: %v", hi)
	}
	if hi.Get("cosy-machinecode") != "" {
		t.Fatal("uncached machinecode must not be fabricated")
	}
	if spawnCalls.Load() != 0 {
		t.Fatalf("headers must never spawn runtime-info, calls=%d", spawnCalls.Load())
	}

	// QD_MACHINE_IDENTITY_CACHE=off 禁用落盘查询（内存未预热时不读盘）。
	umidMu.Lock()
	umidMemCache = map[string]umidCacheEntry{}
	umidMu.Unlock()
	t.Setenv("QD_MACHINE_IDENTITY_CACHE", "off")
	if got := CachedMachineIdentity("cn"); got != (MachineIdentity{}) {
		t.Fatalf("disk cache disabled must return empty, got %+v", got)
	}
}

func TestCredentialsIdentitySetsRealmAndAppBodyProfile(t *testing.T) {
	creds := Credentials{UID: "u-realm", AccessToken: "dt-r", Realm: "intl"}
	if got := creds.Identity().Realm; got != "intl" {
		t.Fatalf("Identity().Realm = %q", got)
	}
	sess, err := NewCosySession(creds.Identity())
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]any{
		"model":    "auto",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	enc, err := BuildAgentChatBody(req, sess, "intl")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	raw, err := QoderDecode(enc)
	if err != nil || json.Unmarshal(raw, &body) != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["session_type"] != "app" || body["business"].(map[string]any)["product"] != "app" {
		t.Fatalf("app body profile: session_type=%v biz=%v", body["session_type"], body["business"])
	}
	if body["business"].(map[string]any)["version"] != COSYVersion {
		t.Fatalf("business.version = %v", body["business"].(map[string]any)["version"])
	}

	t.Setenv("QD_COSY_PROFILE", "legacy")
	enc2, err := BuildAgentChatBody(req, sess, "intl")
	if err != nil {
		t.Fatal(err)
	}
	raw2, _ := QoderDecode(enc2)
	var body2 map[string]any
	_ = json.Unmarshal(raw2, &body2)
	if body2["session_type"] != "qodercli" || body2["business"].(map[string]any)["product"] != "cli" {
		t.Fatalf("legacy body profile must keep template qodercli/cli: %v / %v", body2["session_type"], body2["business"])
	}
}

func TestFlattenMessagesSystemMergeAndSwitch(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "system", "content": "S1"},
		map[string]any{"role": "system", "content": ""},
		map[string]any{"role": "developer", "content": "D2"},
		map[string]any{"role": "user", "content": "u"},
		map[string]any{"role": "system", "content": "S3"},
	}
	t.Setenv("QD_MERGE_SYSTEM_MESSAGES", "")
	res := flattenMessages(msgs, false, false)
	if res.systemText == nil || *res.systemText != "S1\n\nD2\n\nS3" {
		t.Fatalf("merged system = %v", res.systemText)
	}
	for _, v := range []string{"0", "off", "FALSE", "no", "disable", "disabled"} {
		t.Setenv("QD_MERGE_SYSTEM_MESSAGES", v)
		res = flattenMessages(msgs, false, false)
		if res.systemText == nil || *res.systemText != "S1" {
			t.Fatalf("QD_MERGE_SYSTEM_MESSAGES=%s system = %v", v, res.systemText)
		}
	}
	t.Setenv("QD_MERGE_SYSTEM_MESSAGES", "on")
	res = flattenMessages([]any{map[string]any{"role": "system", "content": ""}}, false, false)
	if res.systemText != nil {
		t.Fatalf("all-empty system must return nil systemText: %v", *res.systemText)
	}
}

func toolMsgList(n int) []any {
	out := make([]any, 0, n+1)
	out = append(out, map[string]any{"role": "user", "content": "start"})
	for i := 0; i < n; i++ {
		content := fmt.Sprintf("tool-%d\n", i) + strings.Repeat(string(rune('a'+i)), 6000)
		out = append(out, map[string]any{"role": "tool", "tool_call_id": fmt.Sprintf("tc%d", i), "name": "read_file", "content": content})
	}
	return out
}

func countShrunkTools(flat []map[string]any, structured bool) int {
	n := 0
	for _, m := range flat {
		content, _ := m["content"].(string)
		isTool := m["role"] == "tool"
		if !structured {
			isTool = strings.HasPrefix(content, ToolResultMarker)
		}
		if isTool && strings.Contains(content, toolResultOmissionMarker) {
			n++
		}
	}
	return n
}

func TestToolResultTailScopeKeepEnvAndPrefixStability(t *testing.T) {
	orig := ToolResultKeepChars
	ToolResultKeepChars = 2000
	defer func() { ToolResultKeepChars = orig }()
	t.Setenv("QD_TOOL_RESULT_KEEP", "")
	t.Setenv("QD_TOOL_RESULT_KEEP_TAIL", "")
	t.Setenv("QD_TOOL_RESULT_SCOPE", "")

	msgs := toolMsgList(5)
	res := flattenMessages(msgs, false, false)
	if got := countShrunkTools(res.messages, false); got != 2 {
		t.Fatalf("default tail=3 of 5 should shrink 2, got %d", got)
	}
	// structured 分支同样按 tail 保护（body 在分支前统一判定）。
	sres := flattenMessages(msgs, false, true)
	if got := countShrunkTools(sres.messages, true); got != 2 {
		t.Fatalf("structured default tail should shrink 2, got %d", got)
	}

	// 前缀稳定性：末尾追加 user 消息后，原前缀工具结果序列化字节不变。
	base := []any{
		map[string]any{"role": "user", "content": "u0"},
	}
	for i := 0; i < 3; i++ {
		base = append(base, map[string]any{"role": "tool", "name": "grep", "content": fmt.Sprintf("g%d\n", i) + strings.Repeat("x", 5000)})
	}
	after := append(append([]any{}, base...), map[string]any{"role": "user", "content": "follow-up"})
	f1 := flattenMessages(base, false, false).messages
	f2 := flattenMessages(after, false, false).messages
	if len(f2) < len(f1) {
		t.Fatal("flat prefix shrank unexpectedly")
	}
	for i := range f1 {
		if marshalNoEscape(f1[i]) != marshalNoEscape(f2[i]) {
			t.Fatalf("prefix message %d bytes changed after appending user: %s vs %s", i, marshalNoEscape(f1[i]), marshalNoEscape(f2[i]))
		}
	}

	// N=0 在 tail 模式是保护 0 条（全削），负数也压到 0，非法值回退 3。
	t.Setenv("QD_TOOL_RESULT_KEEP_TAIL", "0")
	if got := countShrunkTools(flattenMessages(msgs, false, false).messages, false); got != 5 {
		t.Fatalf("tail=0 must shrink all 5, got %d", got)
	}
	t.Setenv("QD_TOOL_RESULT_KEEP_TAIL", "-4")
	if got := countShrunkTools(flattenMessages(msgs, false, false).messages, false); got != 5 {
		t.Fatalf("negative tail must clamp to 0 (shrink all), got %d", got)
	}
	t.Setenv("QD_TOOL_RESULT_KEEP_TAIL", "abc")
	if got := countShrunkTools(flattenMessages(msgs, false, false).messages, false); got != 2 {
		t.Fatalf("invalid tail must fallback to 3 (shrink 2), got %d", got)
	}

	// scope=all 全削；scope=turn 只削最后 user 之前的。
	t.Setenv("QD_TOOL_RESULT_KEEP_TAIL", "")
	t.Setenv("QD_TOOL_RESULT_SCOPE", "all")
	if got := countShrunkTools(flattenMessages(msgs, false, false).messages, false); got != 5 {
		t.Fatalf("scope=all must shrink 5, got %d", got)
	}
	t.Setenv("QD_TOOL_RESULT_SCOPE", "turn")
	turnMsgs := append(toolMsgList(4), map[string]any{"role": "user", "content": "next"})
	// turnMsgs: user, t0..t3(4条), user -> 最后 user 后无 tool，故 4 条全削。
	if got := countShrunkTools(flattenMessages(turnMsgs, false, false).messages, false); got != 4 {
		t.Fatalf("scope=turn with trailing user should shrink 4, got %d", got)
	}
	turnMsgs2 := append(turnMsgs, map[string]any{"role": "tool", "content": strings.Repeat("z", 5000)}, map[string]any{"role": "tool", "content": strings.Repeat("w", 5000)})
	// turnMsgs2: 最后 user 后有 2 条 tool 受保护，前面 4 条被削。
	if got := countShrunkTools(flattenMessages(turnMsgs2, false, false).messages, false); got != 4 {
		t.Fatalf("scope=turn current-turn tools protected, expected 4 shrunk, got %d", got)
	}

	// QD_TOOL_RESULT_KEEP 覆盖：0/off 关闭削减；500 缩短保留长度。
	t.Setenv("QD_TOOL_RESULT_SCOPE", "tail")
	t.Setenv("QD_TOOL_RESULT_KEEP_TAIL", "0")
	t.Setenv("QD_TOOL_RESULT_KEEP", "off")
	if got := countShrunkTools(flattenMessages(msgs, false, false).messages, false); got != 0 {
		t.Fatalf("QD_TOOL_RESULT_KEEP=off must disable shrinking, got %d", got)
	}
	t.Setenv("QD_TOOL_RESULT_KEEP", "500")
	one := flattenMessages([]any{map[string]any{"role": "tool", "content": strings.Repeat("q", 5000)}}, false, false)
	content := one.messages[0]["content"].(string)
	bodyOnly := strings.ReplaceAll(content, toolResultOmissionMarker, "")
	if len(content) < 500 || strings.Count(bodyOnly, "q") != 1000 {
		t.Fatalf("QD_TOOL_RESULT_KEEP=500 should keep 500 head + 500 tail, q count=%d", strings.Count(content, "q"))
	}
}

func TestFetchModelsV3MergeAndHeaders(t *testing.T) {
	InvalidateModelsCache()
	defer InvalidateModelsCache()
	sess, err := NewCosySession(goldIdentity())
	if err != nil {
		t.Fatal(err)
	}
	var sawV3 atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/qsvr/api/v3/model/list":
			sawV3.Store(true)
			if r.URL.Query().Get("categories") != "qcode" || r.Method != http.MethodGet {
				t.Errorf("bad v3 request: %s %s", r.Method, r.URL)
			}
			if r.Header.Get("authorization") != "Bearer "+sess.AccessToken {
				t.Errorf("v3 authorization = %q", r.Header.Get("authorization"))
			}
			if r.Header.Get("user-agent") != "undici" || r.Header.Get("cosy-clienttype") != "10" ||
				r.Header.Get("cosy-version") != COSYVersion || r.Header.Get("cosy-machineid") != sess.MachineID ||
				r.Header.Get("cosy-machineos") == "" || r.Header.Get("accept") != "application/json" ||
				r.Header.Get("accept-encoding") != "identity" {
				t.Errorf("v3 headers = %v", r.Header)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"qcode":[{"key":"qmodel_latest","display_name":"Qwen4-Max","enable":false,"price_factor":0,"max_input_tokens":1000000},{"key":"shared_v3_v2","display_name":"FromV3"},{"key":""},{"key":"only_v3","enable":false}]}`))
		case "/algo/api/v2/model/list":
			if r.Header.Get("user-agent") != "undici" {
				t.Errorf("v2 user-agent must remain undici, got %q", r.Header.Get("user-agent"))
			}
			buf, _ := io.ReadAll(r.Body)
			if string(buf) != QoderEncode([]byte("{}")) || !strings.HasPrefix(r.Header.Get("authorization"), "Bearer COSY.") {
				t.Errorf("v2 signed GET invalid: body=%q auth=%q", string(buf), r.Header.Get("authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"chat":[{"key":"shared_v3_v2","display_name":"FromV2"},{"key":"only_v2","display_name":"OnlyV2"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origCN := RealmConfigs["cn"]
	cfgCN := *origCN
	cfgCN.Gateway = srv.URL
	cfgCN.GatewayFallbacks = nil
	cfgCN.OpenAPI = srv.URL
	RealmConfigs["cn"] = &cfgCN
	defer func() { RealmConfigs["cn"] = origCN }()

	client := NewClient(srv.Client())
	entries, err := client.FetchModels(context.Background(), "cn", sess)
	if err != nil {
		t.Fatal(err)
	}
	if !sawV3.Load() {
		t.Fatal("v3 endpoint was not called")
	}
	byKey := map[string]CatalogEntry{}
	for _, e := range entries {
		byKey[e.Key] = e
	}
	q := byKey["qmodel_latest"]
	if q.DisplayName != "Qwen4-Max" || q.Enable || q.PriceFactor == nil || *q.PriceFactor != 0 || q.MaxInputTokens != 1000000 {
		t.Fatalf("v3 overlay of qmodel_latest must keep false/0 and win display name: %+v", q)
	}
	if byKey["shared_v3_v2"].DisplayName != "FromV3" {
		t.Fatalf("shared key must prefer v3 entry: %+v", byKey["shared_v3_v2"])
	}
	if byKey["only_v2"].DisplayName != "OnlyV2" || byKey["only_v3"].Key != "only_v3" || byKey["only_v3"].DisplayName != "only_v3" {
		t.Fatalf("v2/v3 unique keys missing: v2=%+v v3=%+v", byKey["only_v2"], byKey["only_v3"])
	}

	// mergeDynamicModelLists 顺序：v3 条目排前，同 key v3 优先，v2 只补没有 key。
	v3 := []map[string]any{{"key": "b", "display_name": "B3"}, {"key": "a", "display_name": "A3"}}
	v2 := []map[string]any{{"key": "a", "display_name": "A2"}, {"key": "c", "display_name": "C2"}, {"key": "b", "display_name": "B2"}}
	ml := mergeDynamicModelLists(v3, v2)
	if len(ml) != 3 || ml[0]["key"] != "b" || ml[1]["key"] != "a" || ml[2]["key"] != "c" || ml[1]["display_name"] != "A3" {
		t.Fatalf("mergeDynamicModelLists = %+v", ml)
	}
	if got := mergeDynamicModelLists(nil, v2); len(got) != 3 {
		t.Fatalf("empty v3 must fallback to v2: %+v", got)
	}
}

func TestFetchModelsV3FallbackAndVPCSkip(t *testing.T) {
	InvalidateModelsCache()
	defer InvalidateModelsCache()
	sess, err := NewCosySession(goldIdentity())
	if err != nil {
		t.Fatal(err)
	}
	var v3Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/qsvr/api/v3/model/list" {
			v3Hits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/algo/api/v2/model/list" {
			_, _ = w.Write([]byte(`{"chat":[{"key":"v2_fallback_only","display_name":"V2Fallback"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	origCN := RealmConfigs["cn"]
	cfgCN := *origCN
	cfgCN.Gateway = srv.URL
	cfgCN.GatewayFallbacks = nil
	RealmConfigs["cn"] = &cfgCN
	defer func() { RealmConfigs["cn"] = origCN }()

	client := NewClient(srv.Client())
	entries, err := client.FetchModels(context.Background(), "cn", sess)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Key == "v2_fallback_only" {
			found = true
		}
	}
	if !found {
		t.Fatalf("v3 failure must fallback to v2 dynamic entries: %+v", entries)
	}

	// VPC 跳过 v3：直接单测 v3 拉取函数（返回前不发任何 HTTP）。
	before := v3Hits.Load()
	if got := client.fetchDynamicModelsV3(context.Background(), "cn", sess, "acme"); got != nil {
		t.Fatalf("VPC fetchDynamicModelsV3 must return nil, got %+v", got)
	}
	if v3Hits.Load() != before {
		t.Fatal("VPC fetchDynamicModelsV3 must not issue HTTP requests")
	}
}
