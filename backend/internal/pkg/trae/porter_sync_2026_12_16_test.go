//go:build unit

package trae

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func decodePrepared(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal prepared body: %v\n%s", err, raw)
	}
	return out
}

func TestPreparePayloadNormalizesToolHistory(t *testing.T) {
	body := []byte(`{"model":"glm-5.3","messages":[
		{"role":"assistant","tool_calls":[
			{"id":"c1","type":"function","function":{"name":"Read","arguments":"{\"a\":1}"}},
			{"id":"c2","type":"function","function":{"name":"  ","arguments":"{}"}}
		]},
		{"role":"tool","tool_call_id":"c1","content":""},
		{"role":"tool","tool_call_id":"orphan","content":"x"},
		{"role":"tool","tool_call_id":"c1","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]},
		{"role":"user","content":"next"}
	]}`)
	out := decodePrepared(t, PrepareLLMChatBody(body, VariantSoloCN, DefaultModel, "uid1", "dev1", "mach1"))
	messages := out["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages = %#v", messages)
	}
	assistant := messages[0].(map[string]any)
	calls := assistant["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("unnamed call must be dropped: %#v", calls)
	}
	if calls[0].(map[string]any)["function_call"].(map[string]any)["name"] != "Read" {
		t.Fatalf("call name/case changed: %#v", calls[0])
	}
	tool := messages[1].(map[string]any)
	toolText, _ := json.Marshal(tool["content"])
	if !strings.Contains(string(toolText), "(no output)") || !strings.Contains(string(toolText), "(the result's image follows)") {
		t.Fatalf("tool placeholders missing: %s", toolText)
	}
	user := messages[2].(map[string]any)
	userText, _ := json.Marshal(user["content"])
	if !strings.Contains(string(userText), "data:image/png;base64,AAA") || !strings.Contains(string(userText), "next") {
		t.Fatalf("tool image not moved to user: %s", userText)
	}
	if strings.Contains(string(userText), "orphan") {
		t.Fatal("orphan tool result must be dropped")
	}
}

func TestPreparePayloadToolChoiceNoneRewritesHistoryAsText(t *testing.T) {
	body := []byte(`{"model":"glm-5.3","tool_choice":"none","tools":[{"type":"function","function":{"name":"Read","parameters":{"type":"object"}}}],"messages":[
		{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"Read","arguments":"{\"a\":1}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"ok"},
		{"role":"user","content":"hi"}
	]}`)
	out := decodePrepared(t, PrepareLLMChatBody(body, VariantSoloCN, DefaultModel, "uid1", "dev1", "mach1"))
	if _, has := out["tools"]; has {
		t.Fatal("tool_choice none must suppress tools")
	}
	messages := out["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages = %#v", messages)
	}
	assistant := messages[0].(map[string]any)
	if _, has := assistant["tool_calls"]; has {
		t.Fatal("tool_calls must be rewritten away")
	}
	if text, _ := json.Marshal(assistant["content"]); !strings.Contains(string(text), "[tool_call] Read(") || !strings.Contains(string(text), `{\"a\":1}`) {
		t.Fatalf("assistant text = %s", text)
	}
	user := messages[1].(map[string]any)
	if user["role"] != "user" {
		t.Fatalf("converted tool/user must merge into user: %#v", user)
	}
	text, _ := json.Marshal(user["content"])
	if !strings.Contains(string(text), "[tool_result] ok") || !strings.Contains(string(text), "hi") {
		t.Fatalf("merged user content = %s", text)
	}
}

func TestPreparePayloadParallelReorderAndMerge(t *testing.T) {
	body := []byte(`{"model":"glm-5.3","messages":[
		{"role":"user","content":"u1"},
		{"role":"assistant","tool_calls":[
			{"id":"c1","type":"function","function":{"name":"A","arguments":"{}"}},
			{"id":"c2","type":"function","function":{"name":"B","arguments":"{}"}}
		]},
		{"role":"user","content":"interleaved"},
		{"role":"tool","tool_call_id":"c2","content":"r2"},
		{"role":"tool","tool_call_id":"c1","content":"r1"}
	]}`)
	out := decodePrepared(t, PrepareLLMChatBody(body, VariantSoloCN, DefaultModel, "uid1", "dev1", "mach1"))
	messages := out["messages"].([]any)
	roles := make([]string, len(messages))
	for i, m := range messages {
		roles[i], _ = m.(map[string]any)["role"].(string)
	}
	want := []string{"user", "assistant", "tool", "tool", "user"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v want %v", roles, want)
	}
	if messages[2].(map[string]any)["tool_call_id"] != "c1" || messages[3].(map[string]any)["tool_call_id"] != "c2" {
		t.Fatalf("tool results not reordered by call declaration: %#v", messages[2:4])
	}

	mergeBody := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`)
	merged := decodePrepared(t, PrepareLLMChatBody(mergeBody, VariantSoloCN, DefaultModel, "uid1", "dev1", "mach1"))
	msgs := merged["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("adjacent same-role not merged: %#v", msgs)
	}
	if blocks := msgs[0].(map[string]any)["content"].([]any); len(blocks) != 2 {
		t.Fatalf("merged blocks = %#v", blocks)
	}
}

func TestPreparePayloadKimiSchemaRewrite(t *testing.T) {
	body := []byte(`{"model":"glm-5.3","tools":[
		{"type":"function","function":{"name":"Skill","parameters":{
			"$schema":"http://json-schema.org/draft-07/schema#",
			"type":"object",
			"$defs":{"X":{"type":"string"}},
			"properties":{
				"x":{"$ref":"#/$defs/X"},
				"y":{"anyOf":[{"type":"integer"}]},
				"z":{"enum":[true]},
				"d":{"$ref":"#/definitions/Missing"}
			}
		}}},
		{"type":"function","function":{"name":"Read","parameters":"{\"type\":\"object\",\"properties\":{\"s\":{\"$ref\":\"#/$defs/S\"}},\"$defs\":{\"S\":{\"type\":\"string\"}}}"}}
	],"messages":[{"role":"user","content":"hi"}]}`)
	out := decodePrepared(t, PrepareLLMChatBody(body, VariantSoloCN, DefaultModel, "uid1", "dev1", "mach1"))
	tools := out["tools"].([]any)
	first := tools[0].(map[string]any)["function"].(map[string]any)
	if first["name"] != "Skill" {
		t.Fatalf("tool name case changed: %v", first["name"])
	}
	paramsText, ok := first["parameters"].(string)
	if !ok {
		t.Fatalf("parameters must be JSON string: %T", first["parameters"])
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(paramsText), &schema); err != nil {
		t.Fatal(err)
	}
	if _, has := schema["$schema"]; has {
		t.Error("$schema must be dropped")
	}
	props := schema["properties"].(map[string]any)
	if props["x"].(map[string]any)["type"] != "string" {
		t.Errorf("local $ref not inlined: %v", props["x"])
	}
	if props["y"].(map[string]any)["type"] != "integer" {
		t.Errorf("single anyOf not collapsed: %v", props["y"])
	}
	if _, has := props["y"].(map[string]any)["anyOf"]; has {
		t.Error("anyOf must be removed after collapse")
	}
	if props["z"].(map[string]any)["type"] != "boolean" {
		t.Errorf("enum type not inferred: %v", props["z"])
	}
	if props["d"].(map[string]any)["$ref"] != "#/definitions/Missing" {
		t.Errorf("unresolved ref must be preserved: %v", props["d"])
	}

	second := tools[1].(map[string]any)["function"].(map[string]any)
	secondText, ok := second["parameters"].(string)
	if !ok {
		t.Fatalf("string parameters must remain string: %T", second["parameters"])
	}
	var secondSchema map[string]any
	if err := json.Unmarshal([]byte(secondText), &secondSchema); err != nil {
		t.Fatal(err)
	}
	if secondSchema["properties"].(map[string]any)["s"].(map[string]any)["type"] != "string" {
		t.Errorf("string parameters ref not inlined: %v", secondSchema)
	}

	// 环引用保留原 $ref 且不无限递归。
	cycle := []byte(`{"model":"glm-5.3","tools":[{"type":"function","function":{"name":"C","parameters":{
		"type":"object","$defs":{"A":{"$ref":"#/$defs/B"},"B":{"$ref":"#/$defs/A"}},"properties":{"a":{"$ref":"#/$defs/A"}}
	}}}],"messages":[]}`)
	cycleOut := decodePrepared(t, PrepareLLMChatBody(cycle, VariantSoloCN, DefaultModel, "uid1", "dev1", "mach1"))
	cycleParams := cycleOut["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(string)
	if !strings.Contains(cycleParams, "$ref") {
		t.Fatalf("cycle ref must be preserved: %s", cycleParams)
	}
}

func TestPreparePayloadToolChoiceKeywordCase(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"AUTO", "auto"},
		{"Required", "required"},
		{"Read", "Read"},
	} {
		body := []byte(`{"model":"glm-5.3","tool_choice":"` + tc.in + `","messages":[]}`)
		out := decodePrepared(t, PrepareLLMChatBody(body, VariantSoloCN, DefaultModel, "uid1", "dev1", "mach1"))
		if got := out["tool_choice"]; got != tc.want {
			t.Errorf("tool_choice %q -> %v want %q", tc.in, got, tc.want)
		}
	}
}

func TestReasoningGateCumulativeAndIncremental(t *testing.T) {
	var g reasoningGate
	if got := g.take("abc"); got != "abc" {
		t.Fatalf("first = %q", got)
	}
	if got := g.take("abc"); got != "" {
		t.Fatalf("duplicate incremental = %q", got)
	}
	if got := g.take("abcdef"); got != "def" {
		t.Fatalf("cumulative suffix = %q", got)
	}
	var g2 reasoningGate
	g2.take("hello")
	if got := g2.take("world"); got != "world" {
		t.Fatalf("incremental = %q", got)
	}
	if got := g2.take("world"); got != "" {
		t.Fatalf("duplicate incremental 2 = %q", got)
	}
	if got := g2.take("hello world"); got != "hello world" {
		t.Fatalf("non-cumulative repeated history must not be swallowed: %q", got)
	}
	// 超过 8KB 窗口后仍能校验累计重叠段，且多字节字符边界安全。
	var g3 reasoningGate
	big := strings.Repeat("你", 3000)
	if got := g3.take(big); got != big {
		t.Fatalf("big first len=%d", len(got))
	}
	if len(g3.tail) > reasoningGateWindow || !isUTF8CharBoundary(g3.tail, 0) {
		t.Fatalf("tail window invalid: len=%d", len(g3.tail))
	}
	if got := g3.take(big + "尾巴"); got != "尾巴" {
		t.Fatalf("suffix after window = %q", got)
	}
}

func TestStreamConvertBareDoneAndNoDuplicateFinish(t *testing.T) {
	raw := "event: output\ndata: {\"response\":\"hello\"}\n\n" +
		"data: [DONE]\n\n"
	var lines []string
	outcome := StreamConvert(strings.NewReader(raw), "id", "m", func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if len(lines) != 3 {
		t.Fatalf("bare done lines = %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[1], `"finish_reason":"stop"`) {
		t.Errorf("finish frame = %s", lines[1])
	}
	if lines[2] != "data: [DONE]\n\n" {
		t.Errorf("done line = %q", lines[2])
	}
	if outcome.Error != nil || !outcome.SawDone {
		t.Fatalf("outcome = %+v", outcome)
	}

	rawNamed := "event: output\ndata: {\"response\":\"hello\"}\n\n" +
		"event: done\ndata: {\"finish_reason\":\"stop\"}\n\n" +
		"event: turn_completion\ndata: {}\n\n" +
		"data: [DONE]\n\n"
	lines = nil
	outcome = StreamConvert(strings.NewReader(rawNamed), "id", "m", func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if len(lines) != 3 {
		t.Fatalf("named done lines = %d: %v", len(lines), lines)
	}
	if strings.Count(strings.Join(lines, ""), "[DONE]") != 1 {
		t.Fatalf("duplicate [DONE]: %v", lines)
	}
	if outcome.Error != nil || !outcome.SawDone {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestStreamConvertTextToolScanGating(t *testing.T) {
	toolTag := "<tool_call>bash<arg_key>command</arg_key><arg_value>ls -la</arg_value></tool_call>"
	raw := "event: output\ndata: " + mustJSONString(t, map[string]any{"response": toolTag}) + "\n\n" +
		"event: done\ndata: {\"finish_reason\":\"stop\"}\n\n"

	var lines []string
	outcome := StreamConvertWithOptions(strings.NewReader(raw), "id", "glm-5.3", true, func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if outcome.Error != nil || !outcome.SawDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	joined := strings.Join(lines, "")
	if strings.Contains(joined, "<tool_call") {
		t.Fatalf("tool tag leaked into content: %v", lines)
	}
	if !strings.Contains(joined, `"name":"bash"`) || !strings.Contains(joined, `"arguments":"{\"command\":\"ls -la\"}"`) {
		t.Fatalf("text tool call not emitted: %v", lines)
	}

	lines = nil
	StreamConvertWithOptions(strings.NewReader(raw), "id", "glm-5.3", false, func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if !strings.Contains(sseContentText(lines), "<tool_call>") {
		t.Fatalf("declaresTools=false must pass content verbatim: %v", lines)
	}

	// 代码围栏内标签原样透传。
	fence := "```\n" + toolTag + "\n```"
	fenceRaw := "event: output\ndata: " + mustJSONString(t, map[string]any{"response": fence}) + "\n\n" +
		"event: done\ndata: {}\n\n"
	lines = nil
	StreamConvertWithOptions(strings.NewReader(fenceRaw), "id", "glm-5.3", true, func(line string) error {
		lines = append(lines, line)
		return nil
	})
	fenceJoined := strings.Join(lines, "")
	if !strings.Contains(sseContentText(lines), "<tool_call>") || strings.Contains(fenceJoined, `"name":"bash"`) {
		t.Fatalf("fenced tool tag must stay text: %v", lines)
	}

	// 空 <function_calls></function_calls> 按正文返回不吞内容。
	emptyTag := "<function_calls></function_calls>"
	emptyRaw := "event: output\ndata: " + mustJSONString(t, map[string]any{"response": emptyTag}) + "\n\n" +
		"event: done\ndata: {}\n\n"
	lines = nil
	StreamConvertWithOptions(strings.NewReader(emptyRaw), "id", "glm-5.3", true, func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if !strings.Contains(sseContentText(lines), "<function_calls>") {
		t.Fatalf("empty function_calls must be preserved: %v", lines)
	}
}

func sseContentText(lines []string) string {
	var b strings.Builder
	for _, line := range lines {
		data := strings.TrimSpace(strings.TrimPrefix(line, "data: "))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		choices, _ := chunk["choices"].([]any)
		for _, c := range choices {
			cm, _ := c.(map[string]any)
			delta, _ := cm["delta"].(map[string]any)
			if text, ok := delta["content"].(string); ok {
				b.WriteString(text)
			}
		}
	}
	return b.String()
}

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	blob, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(blob)
}

func TestTextToolScannerFormats(t *testing.T) {
	var s TextToolScanner
	chunk := s.Feed(`<function=Read>{"path":"a.go"}</function>`)
	tail := s.Finish()
	chunk.Text += tail.Text
	chunk.Calls = append(chunk.Calls, tail.Calls...)
	if len(chunk.Calls) != 1 {
		t.Fatalf("calls = %#v", chunk.Calls)
	}
	fn := chunk.Calls[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "Read" || fn["arguments"] != `{"path":"a.go"}` {
		t.Fatalf("function call = %#v", fn)
	}

	var a TextToolScanner
	anth := a.Feed(`<function_calls><invoke name="Skill"><parameter name="name">x</parameter></invoke></function_calls>`)
	at := a.Finish()
	anth.Text += at.Text
	anth.Calls = append(anth.Calls, at.Calls...)
	if len(anth.Calls) != 1 {
		t.Fatalf("anthropic calls = %#v", anth.Calls)
	}
	afn := anth.Calls[0].(map[string]any)["function"].(map[string]any)
	if afn["name"] != "Skill" || !strings.Contains(afn["arguments"].(string), `"name":"x"`) {
		t.Fatalf("anthropic call = %#v", afn)
	}
}

func TestStreamConvertDropsTruncatedToolCallsOnLength(t *testing.T) {
	raw := "event: output\ndata: {\"tool_calls\":[{\"function_call\":{\"name\":\"Read\",\"arguments\":\"{\\\"a\\\":\"}}]}\n\n" +
		"event: done\ndata: {\"finish_reason\":\"max_tokens\"}\n\n"
	var lines []string
	outcome := StreamConvert(strings.NewReader(raw), "id", "m", func(line string) error {
		lines = append(lines, line)
		return nil
	})
	joined := strings.Join(lines, "")
	if strings.Contains(joined, "tool_calls") {
		t.Fatalf("truncated tool call must be dropped on length: %v", lines)
	}
	if !strings.Contains(joined, `"finish_reason":"length"`) {
		t.Fatalf("finish_reason must normalize to length: %v", lines)
	}
	if outcome.Error != nil || !outcome.SawDone {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestCheckinClaimParsesCreditsAndExtraCredits(t *testing.T) {
	server, _ := serveAccountBase(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"credits":"40","extra_credits":60}}`))
	})
	client := redirectClient(t, server)
	result, err := CheckinClaim(context.Background(), client, VariantSoloCN, "jwt", DeviceIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Credits == nil || *result.Credits != 40 || result.ExtraCredits == nil || *result.ExtraCredits != 60 {
		t.Fatalf("credits parse = %+v", result)
	}
	if got := result.EffectiveCredits(10); got != 60 {
		t.Fatalf("effective credits = %d want 60", got)
	}
	topLevel := &ClaimResult{Credits: int64Ptr(25)}
	if got := topLevel.EffectiveCredits(10); got != 25 {
		t.Fatalf("fallback credits = %d want 25", got)
	}
	if got := (&ClaimResult{}).EffectiveCredits(10); got != 10 {
		t.Fatalf("probe fallback = %d want 10", got)
	}
}

func int64Ptr(v int64) *int64 { return &v }

func TestResolveCheckinDevice(t *testing.T) {
	identity, source := ResolveCheckinDevice("uid-1", "123456789012345", false)
	if identity.DeviceID != "123456789012345" || source != CheckinDeviceSourceClient || identity.MarketUserID != "uid-1" {
		t.Fatalf("unique client device = %+v / %s", identity, source)
	}
	derived := DeriveDeviceID("uid-1")
	identity, source = ResolveCheckinDevice("uid-1", "123456789012345", true)
	if identity.DeviceID != derived || source != CheckinDeviceSourceDerived {
		t.Fatalf("shared device must fall back to derived: %+v / %s", identity, source)
	}
	identity, source = ResolveCheckinDevice("uid-1", "", false)
	if identity.DeviceID != derived || source != CheckinDeviceSourceDerived {
		t.Fatalf("empty device = %+v / %s", identity, source)
	}
	if !IsClientDeviceID("123456789012345") || IsClientDeviceID("1234567890123456") || IsClientDeviceID("12345678901234a") {
		t.Error("IsClientDeviceID validation mismatch")
	}
}
