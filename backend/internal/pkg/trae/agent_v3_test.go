//go:build unit

package trae

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func TestAgentV3SealKnownAnswersAndRoundtrip(t *testing.T) {
	if v3BaseKeyHex != agentV3TestBaseKeyHex {
		t.Fatalf("根密钥漂移: %s", v3BaseKeyHex)
	}
	rawKey, err := hex.DecodeString(v3BaseKeyHex)
	if err != nil || len(rawKey) != 32 {
		t.Fatalf("根密钥必须 32 字节 hex: len=%d err=%v", len(rawKey), err)
	}
	if v3AppID != ChatAppID {
		t.Fatalf("v3 AppId 常量不一致: %s vs %s", v3AppID, ChatAppID)
	}

	salt := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	nonce := bytes.Repeat([]byte{9}, 12)
	for _, tc := range agentV3SealKnownAnswers {
		body, saltHex, err := SealAgentV3Payload([]byte(tc[0]), 1700000000, salt, nonce)
		if err != nil {
			t.Fatal(err)
		}
		if body != tc[1] {
			t.Errorf("已知向量 body 不符:\n got %s\nwant %s", body, tc[1])
		}
		if saltHex != "0102030405060708" {
			t.Errorf("saltHex = %s", saltHex)
		}
		plain, err := UnsealAgentV3Payload(body, saltHex, "1700000000")
		if err != nil || string(plain) != tc[0] {
			t.Fatalf("解封失败: %v %q", err, plain)
		}
		if _, err := UnsealAgentV3Payload(body, saltHex, "1700000001"); err == nil {
			t.Fatal("错误 AAD 不应解封成功")
		}
		if _, err := UnsealAgentV3Payload(body, "0000000000000000", "1700000000"); err == nil {
			t.Fatal("错误 pin 不应解封成功")
		}
	}

	if _, _, err := SealAgentV3Payload([]byte("{}"), 1, []byte{1, 2}, nonce); err == nil {
		t.Fatal("非法 salt 长度应报错")
	}
	if _, _, err := SealAgentV3Payload([]byte("{}"), 1, salt, []byte{1, 2}); err == nil {
		t.Fatal("非法 nonce 长度应报错")
	}

	// 随机 salt/nonce 往返
	body, saltHex, atSec, err := SealAgentV3Now([]byte(`{"payload":"世界"}`))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := UnsealAgentV3Payload(body, saltHex, jsonIntString(atSec))
	if err != nil || string(plain) != `{"payload":"世界"}` {
		t.Fatalf("随机加封往返失败: %v %q", err, plain)
	}
}

func TestAgentV3Headers(t *testing.T) {
	t.Setenv(v3EnvIDEVersion, "")
	t.Setenv(v3EnvIDEVersionCode, "")

	h := AgentV3Headers(AgentV3Options{
		JWT: "jwt-a", UserID: "uid-a", DeviceID: "dev-1", MachineID: "machine-1",
		Pin: "0102030405060708", AtSec: 1700000000, NowMs: 1700000000123,
	})
	checks := map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "text/event-stream",
		"Accept-Encoding":      "identity",
		"User-Agent":           "TraeClient/TTNet",
		"Authorization":        "Cloud-IDE-JWT jwt-a",
		"X-Ide-Token":          "jwt-a",
		"X-Cloudide-Token":     "jwt-a",
		"X-Uid":                "uid-a",
		"X-User-Region":        "CN",
		"X-Plugin-Channel":     "stable_cn",
		"Package-Type":         "stable_cn",
		"X-App-Id":             ChatAppID,
		"X-Ide-Version":        "3.4.38",
		"App-Version":          "3.4.38",
		"X-App-Version":        "3.4.38",
		"X-Ide-Version-Code":   "20261124",
		"X-App-Version-Code":   "20261124",
		"X-Ide-Version-Type":   "stable",
		"X-Device-Id":          "dev-1",
		"X-Machine-Id":         "machine-1",
		"X-Device-Type":        "windows",
		"X-Device-Cpu":         "Intel",
		"X-OS-Version":         "Windows 11 Pro",
		"X-Device-Brand":       "All%20Series",
		"Request-Traffic-Type": "prod",
		"X-Harness":            "1",
		"X-Bridge-Transport":   "aha",
		"X-Agent-Host-Type":    "0",
		"X-Lgw-Req-Sdk-Type":   "3",
		"X-Request-Pin":        "0102030405060708",
		"X-Requested-At":       "1700000000",
		"X-Requested-At-Ms":    "1700000000123",
	}
	for k, want := range checks {
		if got := h[k]; got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	trace := h["X-Custom-Trace-Id"]
	if len(trace) != 32 {
		t.Fatalf("trace 应 32 hex: %q", trace)
	}
	if matched, _ := regexp.MatchString(`^[0-9a-f]{32}$`, trace); !matched {
		t.Errorf("trace 非纯 hex: %q", trace)
	}
	if h["Traceparent"] != "00-"+trace+"-"+h["Traceparent"][36:52]+"-01" || len(h["Traceparent"]) != 55 {
		t.Errorf("Traceparent 格式错误: %q", h["Traceparent"])
	}
	if !strings.HasPrefix(h["X-Flow-Traceparent"], "04-"+trace+"-") || len(h["X-Flow-Traceparent"]) != 55 {
		t.Errorf("X-Flow-Traceparent 格式错误: %q", h["X-Flow-Traceparent"])
	}
	if strings.TrimPrefix(h["X-Request-Id"], "req_") != h["X-Trae-Request-Id"] || !strings.HasPrefix(h["X-Request-Id"], "req_") {
		t.Errorf("Request-Id 关系不符: %q / %q", h["X-Request-Id"], h["X-Trae-Request-Id"])
	}

	// 版本优先级：显式入参 > env > 默认常量
	t.Setenv(v3EnvIDEVersion, "3.5.0")
	t.Setenv(v3EnvIDEVersionCode, "20270101")
	hEnv := AgentV3Headers(AgentV3Options{})
	if hEnv["X-Ide-Version"] != "3.5.0" || hEnv["X-Ide-Version-Code"] != "20270101" {
		t.Fatalf("env 版本覆盖未生效: %v", hEnv)
	}
	hOverride := AgentV3Headers(AgentV3Options{Version: "3.6.1", VersionCode: "20270202"})
	if hOverride["X-Ide-Version"] != "3.6.1" || hOverride["X-App-Version-Code"] != "20270202" {
		t.Fatalf("显式入参版本覆盖未生效: %v", hOverride)
	}
}

func TestFlattenV3MessagesSourceVector(t *testing.T) {
	messages := []any{
		map[string]any{"role": "system", "content": "be brief"},
		map[string]any{"role": "developer", "content": []any{map[string]any{"type": "text", "text": "extra rule"}}},
		map[string]any{"role": "user", "content": "weather?"},
		map[string]any{
			"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{
				"id": "call_1", "type": "function",
				"function": map[string]any{"name": "get_weather", "arguments": `{"city":"SZ"}`},
			}},
		},
		map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "sunny"},
		map[string]any{"role": "assistant", "content": "It is sunny."},
	}
	flat, system, hasSystem, ok := flattenV3Messages(messages)
	if !ok || !hasSystem {
		t.Fatalf("应拍平成功: ok=%v hasSystem=%v", ok, hasSystem)
	}
	if system != agentV3FlattenSystemExpected {
		t.Errorf("system 不符:\n got %q\nwant %q", system, agentV3FlattenSystemExpected)
	}
	if flat != agentV3FlattenPromptExpected {
		t.Errorf("prompt 不符:\n got %q\nwant %q", flat, agentV3FlattenPromptExpected)
	}

	if _, _, _, ok := flattenV3Messages([]any{map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,xxx"}},
		},
	}}); ok {
		t.Fatal("带图消息应拒绝")
	}
	if _, _, _, ok := flattenV3Messages([]any{map[string]any{"role": "system", "content": "only"}}); ok {
		t.Fatal("只有 system 无正文块应返回不适用")
	}
}

func v3BasePreparedForTest() map[string]any {
	return map[string]any{
		"model": "glm-5.3", "config_name": "glm-5.3", "model_name": "glm-5.3__dev",
		"function": "solo_agent", "stream": true, "conversation_id": "11111111-2222-4333-8444-555555555555",
	}
}

func TestBuildAgentV3BodyShapeAndTools(t *testing.T) {
	t.Setenv(v3EnvIDEVersion, "")
	t.Setenv(v3EnvIDEVersionCode, "")
	raw := map[string]any{
		"model": "glm-5.3",
		"messages": []any{
			map[string]any{"role": "system", "content": "be brief"},
			map[string]any{"role": "user", "content": "hi"},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{
				"name": "get_weather", "description": "query",
				"parameters": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
			}},
			map[string]any{"type": "function", "function": map[string]any{"name": "unused"}},
			map[string]any{"type": "function", "function": map[string]any{"name": "get_weather", "description": "dup"}},
		},
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}},
		"stream":      true,
	}
	body, ok := BuildAgentV3Body(raw, v3BasePreparedForTest(), AgentV3Options{
		UserID: "uid-a", JWT: "jwt-a", DeviceID: "dev-1", MachineID: "mach-1", NowMs: 1700000000000,
	})
	if !ok {
		t.Fatal("应能组装 v3 请求体")
	}
	if body["agent_version"] != "v3" || body["function"] != "solo_agent" || body["agent_type"] != "solo_agent" || body["mode_type"] != 0 {
		t.Errorf("基础字段不符: %v %v %v %v", body["agent_version"], body["function"], body["agent_type"], body["mode_type"])
	}
	if body["config_name"] != "glm-5.3" || body["model_name"] != "glm-5.3" {
		t.Errorf("model_name 不应带 __dev/__max 后缀: %v / %v", body["config_name"], body["model_name"])
	}
	if body["conversation_id"] != "11111111-2222-4333-8444-555555555555" || body["user_id"] != "uid-a" || body["device_id"] != "dev-1" {
		t.Errorf("会话/身份字段不符")
	}
	if body["ide_version"] != "3.4.38" || body["plugin_channel"] != "stable_cn" || body["is_solo_mode"] != true ||
		body["session_type"] != "side_chat" || body["permission_profile_id"] != "auto_approval" {
		t.Errorf("固定 v3 字段不符: %v", body["ide_version"])
	}
	sid := v3String(body, "session_id")
	uid := v3String(body["user_input"].(map[string]any), "id")
	if len(sid) != 24 || len(uid) != 24 || sid == uid {
		t.Errorf("session_id / user_input.id 应为不同 24 位 hex: %q %q", sid, uid)
	}
	extra := body["extra"].(map[string]any)
	if extra["auth_token"] != "jwt-a" || extra["user_scope"] != "marscode" {
		t.Errorf("extra 字段不符: %v", extra)
	}

	mcpList := body["mcp_tool_list"].([]any)
	tools := mcpList[0].(map[string]any)["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tool_choice 指定函数应只留该函数: %d", len(tools))
	}
	tool0 := tools[0].(map[string]any)
	if tool0["name"] != "get_weather" || tool0["full_label"] != "client_get_weather" {
		t.Errorf("工具项字段不符: %v", tool0)
	}
	schemaStr, _ := tool0["input_schema"].(string)
	if !strings.Contains(schemaStr, `"city"`) {
		t.Errorf("input_schema 应为 JSON 字符串: %q", schemaStr)
	}
	if mcpList[0].(map[string]any)["server_name"] != "client" {
		t.Errorf("mcp server_name 不符")
	}
	clientTools := body["mcp_tool_name"].(map[string]any)["client"].([]string)
	if len(clientTools) != 1 || clientTools[0] != "get_weather" {
		t.Errorf("mcp_tool_name 不符: %v", body["mcp_tool_name"])
	}

	rc := body["render_context"].(map[string]any)
	var vars map[string]any
	if err := json.Unmarshal([]byte(rc["variables"].(string)), &vars); err != nil {
		t.Fatal(err)
	}
	if len(vars) != 78 {
		t.Errorf("render_context.variables 应有 78 个键，实际 %d", len(vars))
	}
	prompt := v3String(vars, "raw_input")
	if !strings.Contains(prompt, "User: hi") || !strings.Contains(prompt, "Available tools: get_weather.") {
		t.Errorf("prompt 拼接不符: %q", prompt)
	}
	if strings.Contains(prompt, "Do NOT call the same tool") {
		t.Error("无工具结果不应带 followup 提示")
	}
	var query []any
	_ = json.Unmarshal([]byte(body["query"].(string)), &query)
	if query[0].(map[string]any)["data"].(map[string]any)["content"] != prompt {
		t.Error("query JSON 字符串应与 prompt 一致")
	}
	if vars["agent_type"] != "solo_agent" || vars["custom_agent_prompt"] != "be brief" || vars["input"] != prompt ||
		vars["brand"] != "Trae" || vars["unique_user_id"] != "dev-1" {
		t.Errorf("variables 关键值不符: %v", vars["custom_agent_prompt"])
	}
	// UTC 1700000000 + 8h = 2023-11-15 06:13:20 Wednesday
	if vars["date"] != "2023-11-15" || vars["current_time"] != "20231115 06:13:20, Wednesday" {
		t.Errorf("北京时间日期格式不符: %v / %v", vars["date"], vars["current_time"])
	}
	if vars["available_terminals"] != "<available_terminal>\nNo available terminals. Running command will automatically create a new terminal.\n</available_terminal>" {
		t.Errorf("available_terminals 字面量不符: %q", vars["available_terminals"])
	}
	if body["raw_rules"].([]any)[0].(map[string]any)["content"] != "be brief" {
		t.Error("raw_rules 应携带 system 指令")
	}
	if _, has := body["max_tokens"]; has {
		t.Error("非 Max 且 prepared 无 max_tokens 时不注入 max_tokens")
	}
	if body["history_message_limit"] != 600 || body["config_source"] != 1 {
		t.Error("history_message_limit / config_source 不符")
	}
	names := DeclaredAgentV3ToolNames(raw)
	if len(names) != 1 || names[0] != "get_weather" {
		t.Errorf("DeclaredAgentV3ToolNames = %v", names)
	}
}

func TestBuildAgentV3BodyMaxModeAndRejects(t *testing.T) {
	raw := map[string]any{
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":       []any{map[string]any{"type": "function", "function": map[string]any{"name": "a", "parameters": map[string]any{"type": "object"}}}},
		"tool_choice": "none",
	}
	prepared := v3BasePreparedForTest()
	prepared["model_name"] = "glm-5.3__max"
	prepared["is_max_mode"] = true
	prepared["model_info"] = map[string]any{"reasoning_effort_level": "high"}
	body, ok := BuildAgentV3Body(raw, prepared, AgentV3Options{UserID: "u", JWT: "jwt", NowMs: 1700000000000})
	if !ok {
		t.Fatal("Max v3 body 应成功")
	}
	if body["mode_type"] != 1 || body["reasoning_effort_level"] != "high" {
		t.Fatalf("mode_type / reasoning_effort_level 不符: %v %v", body["mode_type"], body["reasoning_effort_level"])
	}
	if body["max_tokens"] != DefaultMaxModeReplyTokens {
		t.Errorf("v3 Max max_tokens 兜底应为 64000: %v", body["max_tokens"])
	}
	if body["context_window_size"] != 1000000 || body["prompt_max_tokens"] != 936000 || body["model_selection_strategy"] != "max" {
		t.Errorf("v3 Max 窗口字段不符: %v %v %v", body["context_window_size"], body["prompt_max_tokens"], body["model_selection_strategy"])
	}
	if body["model_auto_selection"].(map[string]any)["strategy"] != "max" {
		t.Error("model_auto_selection 不符")
	}
	if body["model_name"] != "glm-5.3" || body["config_name"] != "glm-5.3" {
		t.Errorf("v3 model_name 应为 base_model: %v", body["model_name"])
	}
	if body["mcp_tool_list"].([]any) == nil || len(body["mcp_tool_list"].([]any)) != 0 || len(body["mcp_tool_name"].(map[string]any)) != 0 {
		t.Errorf("tool_choice=none 应输出空 mcp 列表: %v", body["mcp_tool_list"])
	}
	if strings.Contains(body["query"].(string), "Available tools") {
		t.Error("空工具不应拼 Available tools 提示")
	}

	// 入站正 max_tokens 优先
	prepared["max_tokens"] = int64(32000)
	b2, _ := BuildAgentV3Body(raw, prepared, AgentV3Options{})
	if b2["max_tokens"] != int64(32000) {
		t.Errorf("入站 max_tokens 应优先: %v", b2["max_tokens"])
	}
	// off / none 不注入档位
	for _, off := range []string{"off", "none", "OFF", " none "} {
		pOff := v3BasePreparedForTest()
		pOff["model_info"] = map[string]any{"reasoning_effort_level": off}
		bo, ok := BuildAgentV3Body(raw, pOff, AgentV3Options{})
		if !ok {
			t.Fatal("off 档位请求体仍应能组装")
		}
		if _, has := bo["reasoning_effort_level"]; has {
			t.Errorf("%q 档位不应写入", off)
		}
	}
	// 工具结果触发 followup 常量
	rawWithToolResult := map[string]any{"messages": []any{
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "function": map[string]any{"name": "f", "arguments": "{}"}}}},
		map[string]any{"role": "function", "name": "f", "content": "ok"},
	}}
	bt, ok := BuildAgentV3Body(rawWithToolResult, v3BasePreparedForTest(), AgentV3Options{})
	if !ok {
		t.Fatal("工具结果消息应能组装")
	}
	var tv map[string]any
	_ = json.Unmarshal([]byte(bt["render_context"].(map[string]any)["variables"].(string)), &tv)
	if !strings.Contains(v3String(tv, "raw_input"), v3ToolResultFollowupNote) {
		t.Error("含 tool/function 角色时应追加 TOOL_RESULT_FOLLOWUP_NOTE")
	}
	if _, has := tv["custom_agent_prompt"]; !has || tv["custom_agent_prompt"] != nil {
		t.Errorf("无 system 时 custom_agent_prompt 应为 null: %v", tv["custom_agent_prompt"])
	}
	// 非 object parameters 回落默认 object schema；tool_choice 字符串指定函数
	rawBadSchema := map[string]any{
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":       []any{map[string]any{"type": "function", "function": map[string]any{"name": "f", "parameters": "bad"}}, map[string]any{"type": "function", "function": map[string]any{"name": "g"}}},
		"tool_choice": "g",
	}
	bg, _ := BuildAgentV3Body(rawBadSchema, v3BasePreparedForTest(), AgentV3Options{})
	gtools := bg["mcp_tool_list"].([]any)[0].(map[string]any)["tools"].([]any)
	if len(gtools) != 1 || gtools[0].(map[string]any)["name"] != "g" {
		t.Errorf("字符串 tool_choice 过滤失败: %v", gtools)
	}
	// code_reviewer 特殊 agent_type
	pCR := v3BasePreparedForTest()
	pCR["function"] = "code_reviewer"
	bcr, ok := BuildAgentV3Body(raw, pCR, AgentV3Options{DeviceID: "", UserID: "uid-x"})
	if !ok || bcr["agent_type"] != "code_reviewer" || bcr["function"] != "code_reviewer" {
		t.Errorf("code_reviewer 分支不符: %v", bcr["agent_type"])
	}
	_ = json.Unmarshal([]byte(bcr["render_context"].(map[string]any)["variables"].(string)), &tv)
	if tv["unique_user_id"] != "uid-x" {
		t.Errorf("device_id 空时 unique_user_id 应回落 uid: %v", tv["unique_user_id"])
	}

	// 拒绝条件
	if _, ok := BuildAgentV3Body(map[string]any{}, v3BasePreparedForTest(), AgentV3Options{}); ok {
		t.Error("无 messages 不应走 v3")
	}
	for _, fn := range []string{"git_ai", "multimodal"} {
		pf := v3BasePreparedForTest()
		pf["function"] = fn
		if _, ok := BuildAgentV3Body(raw, pf, AgentV3Options{}); ok {
			t.Errorf("%s 通道不应走 v3", fn)
		}
	}
	pNoModel := map[string]any{}
	if _, ok := BuildAgentV3Body(raw, pNoModel, AgentV3Options{}); ok {
		t.Error("无法得到 base_model 时不应走 v3")
	}
}

func jsonIntString(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
