package trae

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// agent_v3_body.go 逐字段移植 trae-workbuddy-switch src/trae/agent_v3.rs 的 build_v3_body。

type offeredV3Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

func defaultV3Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

// DeclaredAgentV3ToolNames 提取请求经 tools + tool_choice 过滤后对外提供的工具名列表
// （与 v3 body 的 mcp_tool_list 同源，可直接传给 TransformAgentV3StreamToSOLO）。
func DeclaredAgentV3ToolNames(raw map[string]any) []string {
	offered := offeredV3Tools(raw)
	names := make([]string, 0, len(offered))
	for _, tool := range offered {
		names = append(names, tool.Name)
	}
	return names
}

func offeredV3Tools(raw map[string]any) []offeredV3Tool {
	choice := raw["tool_choice"]
	if s, ok := choice.(string); ok && s == "none" {
		return nil
	}
	only := ""
	switch c := choice.(type) {
	case map[string]any:
		var nameVal any
		if f, ok := c["function"].(map[string]any); ok {
			if n, exists := f["name"]; exists {
				nameVal = n
			}
		}
		if nameVal == nil {
			nameVal = c["name"]
		}
		if s, ok := nameVal.(string); ok {
			only = strings.TrimSpace(s)
		}
	case string:
		switch c {
		case "", "auto", "required", "any":
		default:
			only = strings.TrimSpace(c)
		}
	}
	tools, ok := raw["tools"].([]any)
	if !ok {
		return nil
	}
	var out []offeredV3Tool
	seen := map[string]bool{}
	for _, item := range tools {
		toolMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn := toolMap
		if f, ok := toolMap["function"].(map[string]any); ok {
			fn = f
		}
		name, _ := fn["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" || (only != "" && name != only) || seen[name] {
			continue
		}
		seen[name] = true
		desc, _ := fn["description"].(string)
		params := defaultV3Parameters()
		if p, ok := fn["parameters"].(map[string]any); ok {
			params = p
		}
		out = append(out, offeredV3Tool{Name: name, Description: desc, Parameters: params})
	}
	return out
}

// availableV3ToolList mirrors upstream available_tool_list_for_upstream (#379).
// Keep real MCP labels in declaration order and pad the list to at least 16 slots;
// never expose the padding as executable tools or truncate a larger real tool list.
func availableV3ToolList(toolNames []string) []string {
	names := make([]string, 0, max(v3AvailableToolSlots, len(toolNames)))
	seen := make(map[string]bool, len(toolNames))
	for _, name := range toolNames {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		label := "client_" + name
		if seen[label] {
			continue
		}
		seen[label] = true
		names = append(names, label)
	}
	for len(names) < v3AvailableToolSlots {
		names = append(names, fmt.Sprintf("%s%d", v3ToolSlotPrefix, len(names)))
	}
	return names
}

// marshalV3JSON 与 serde_json::to_string 对齐：紧凑、不转义 HTML 字符（< > &）。
func marshalV3JSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func v3String(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// contentV3Text 对应源 content_text：返回 (文本, 是否含图拒绝)。第二个 bool=false 表示遇到图片。
func contentV3Text(content any) (string, bool) {
	switch c := content.(type) {
	case nil:
		return "", true
	case string:
		return c, true
	case []any:
		var chunks []string
		for _, part := range c {
			switch p := part.(type) {
			case string:
				chunks = append(chunks, p)
			case map[string]any:
				kind := v3String(p, "type")
				if kind == "image_url" || kind == "image" || kind == "input_image" {
					return "", false
				}
				if _, exists := p["image_url"]; exists {
					return "", false
				}
				if _, exists := p["image"]; exists {
					return "", false
				}
				if t, ok := p["text"].(string); ok {
					chunks = append(chunks, t)
				} else if t, ok := p["content"].(string); ok {
					chunks = append(chunks, t)
				}
			}
		}
		return strings.Join(chunks, "\n"), true
	case map[string]any:
		if _, exists := c["image_url"]; exists {
			return "", false
		}
		if _, exists := c["image"]; exists {
			return "", false
		}
		if t, ok := c["text"].(string); ok {
			return t, true
		}
		if t, ok := c["content"].(string); ok {
			return t, true
		}
		return "", true
	default:
		return "", true
	}
}

func v3CallField(call map[string]any, key string) any {
	fn := call
	if rawFn, exists := call["function"]; exists {
		fn, _ = rawFn.(map[string]any)
	}
	return fn[key]
}

func collectV3ToolName(call map[string]any, out map[string]string) {
	name, _ := v3CallField(call, "name").(string)
	id := v3String(call, "id")
	if id != "" && name != "" {
		out[id] = name
	}
}

func v3ToolCallNote(call map[string]any) string {
	name, _ := v3CallField(call, "name").(string)
	id := v3String(call, "id")
	var argsText string
	switch a := v3CallField(call, "arguments").(type) {
	case nil:
		argsText = ""
	case string:
		argsText = a
	default:
		argsText = marshalV3JSON(a)
	}
	return "\n[Assistant called tool " + name + " (call_id=" + id + ") with arguments: " + argsText + "]"
}

// flattenV3Messages 拍平消息：ok=false 表示含图或无有效正文块（均不走 v3）。
func flattenV3Messages(messages []any) (flatPrompt, system string, hasSystem bool, ok bool) {
	var systemParts []string
	var blocks []string
	toolNames := map[string]string{}

	for _, item := range messages {
		msg, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		role := v3String(msg, "role")
		if role == "assistant" || role == "model" {
			if calls, isArr := msg["tool_calls"].([]any); isArr {
				for _, c := range calls {
					if cm, isM := c.(map[string]any); isM {
						collectV3ToolName(cm, toolNames)
					}
				}
			}
			if fc, isM := msg["function_call"].(map[string]any); isM {
				collectV3ToolName(fc, toolNames)
			}
		}
	}

	for _, item := range messages {
		msg, isMap := item.(map[string]any)
		if !isMap {
			msg = map[string]any{}
		}
		role := v3String(msg, "role")
		textRaw, noImage := contentV3Text(msg["content"])
		if !noImage {
			return "", "", false, false
		}
		text := strings.TrimSpace(textRaw)
		switch role {
		case "system", "developer":
			if text != "" {
				systemParts = append(systemParts, text)
			}
		case "user":
			blocks = append(blocks, "User: "+text)
		case "assistant", "model":
			block := "Assistant:"
			if text != "" {
				block = "Assistant: " + text
			}
			if calls, isArr := msg["tool_calls"].([]any); isArr {
				for _, c := range calls {
					if cm, isM := c.(map[string]any); isM {
						block += v3ToolCallNote(cm)
					}
				}
			}
			if fc, isM := msg["function_call"].(map[string]any); isM {
				block += v3ToolCallNote(fc)
			}
			blocks = append(blocks, block)
		case "tool", "function":
			id := v3String(msg, "tool_call_id")
			name, hasName := msg["name"].(string)
			if !hasName {
				name = toolNames[id]
			}
			suffix := ""
			if name != "" {
				suffix = ", name=" + name
			}
			blocks = append(blocks, "Tool result (call_id="+id+suffix+"):\n"+text)
		default:
			if text != "" {
				blocks = append(blocks, role+": "+text)
			}
		}
	}
	if len(blocks) == 0 {
		return "", "", false, false
	}
	hasSystem = len(systemParts) > 0
	if hasSystem {
		system = strings.Join(systemParts, "\n\n")
	}
	return strings.Join(blocks, "\n\n"), system, hasSystem, true
}

func v3HasToolResult(messages []any) bool {
	for _, item := range messages {
		if m, ok := item.(map[string]any); ok {
			r := v3String(m, "role")
			if r == "tool" || r == "function" {
				return true
			}
		}
	}
	return false
}

func trimEndAll(s, suffix string) string {
	for strings.HasSuffix(s, suffix) {
		s = strings.TrimSuffix(s, suffix)
	}
	return s
}

func v3ShanghaiDateAndTime(nowMs int64) (string, string) {
	t := time.UnixMilli(nowMs).In(time.FixedZone("Asia/Shanghai", 8*3600))
	weekdays := []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	return t.Format("2006-01-02"), t.Format("20060102 15:04:05, ") + weekdays[int(t.Weekday())]
}

// BuildAgentV3Body 组装 agent v3 请求体（源 build_v3_body）。
//
// raw 是客户端原始 OpenAI 请求体解析 map（含 messages/tools/tool_choice）；prepared 是
// PrepareLLMChatBody 产出的 llm_utils_chat 体 map。
// 返回 ok=false 表示本请求不适合走 v3（无 messages / 含图片 / git_ai 或 multimodal 通道 /
// 无有效正文块 / 无 base_model），调用方应回退原 llm_utils_chat 路径。
func BuildAgentV3Body(raw map[string]any, prepared map[string]any, opts AgentV3Options) (map[string]any, bool) {
	if raw == nil {
		return nil, false
	}
	messages, isArr := raw["messages"].([]any)
	if !isArr {
		return nil, false
	}
	flatPrompt, system, hasSystem, ok := flattenV3Messages(messages)
	if !ok {
		return nil, false
	}

	offered := offeredV3Tools(raw)
	toolNames := make([]string, 0, len(offered))
	for _, tool := range offered {
		toolNames = append(toolNames, tool.Name)
	}

	promptParts := []string{flatPrompt}
	if len(toolNames) > 0 {
		promptParts = append(promptParts, fmt.Sprintf(v3ToolNoteFormat, strings.Join(toolNames, ",")))
	}
	if v3HasToolResult(messages) {
		promptParts = append(promptParts, v3ToolResultFollowupNote)
	}
	prompt := strings.Join(promptParts, "\n\n")

	function := strings.TrimSpace(v3String(prepared, "function"))
	if function == "" {
		function = "solo_agent"
	}
	if function == "git_ai" || function == "multimodal" {
		return nil, false
	}
	agentType := "solo_agent"
	if function == "code_reviewer" {
		agentType = "code_reviewer"
	}

	modelNameField := v3String(prepared, "model_name")
	configName := strings.TrimSpace(v3String(prepared, "config_name"))
	if configName == "" {
		if m, isStr := prepared["model"].(string); isStr {
			configName = m
		} else if m, isStr := raw["model"].(string); isStr {
			configName = m
		}
	}
	configName = strings.TrimSpace(configName)
	baseModel := configName
	if baseModel == "" {
		baseModel = trimEndAll(trimEndAll(modelNameField, "__dev"), "__max")
	}
	if baseModel == "" {
		return nil, false
	}

	isMax := false
	if b, _ := prepared["is_max_mode"].(bool); b {
		isMax = strings.HasSuffix(modelNameField, "__max")
	}

	conversationID := strings.TrimSpace(v3String(prepared, "conversation_id"))
	if conversationID == "" {
		conversationID = newUUIDLike()
	}
	sessionID := RandomHex(12)
	userInputID := RandomHex(12)

	nowMs := opts.NowMs
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	date, currentTime := v3ShanghaiDateAndTime(nowMs)

	var mcpToolList any = []any{}
	var mcpToolName any = map[string]any{}
	if len(offered) > 0 {
		tools := make([]any, 0, len(offered))
		for _, tool := range offered {
			schemaText := marshalV3JSON(tool.Parameters)
			if schemaText == "" {
				schemaText = `{"type":"object","properties":{}}`
			}
			tools = append(tools, map[string]any{
				"name":         tool.Name,
				"full_label":   "client_" + tool.Name,
				"description":  tool.Description,
				"input_schema": schemaText,
			})
		}
		mcpToolList = []any{map[string]any{
			"server_name":               "client",
			"defer_loading_server_name": "client",
			"tools":                     tools,
		}}
		mcpToolName = map[string]any{"client": toolNames}
	}

	var sysVar any
	if hasSystem {
		sysVar = system
	}
	vars := agentV3RenderVariables(agentType, baseModel, date, currentTime, sysVar, opts.UserID, opts.DeviceID, prompt)
	renderVarsText := marshalV3JSON(vars)

	query := marshalV3JSON([]any{map[string]any{
		"type": "text",
		"data": map[string]any{"content": prompt},
	}})
	userQuery := query

	jwt := NormalizeJWT(opts.JWT)
	modeType := 0
	if isMax {
		modeType = 1
	}
	body := map[string]any{
		"agent_id":              nil,
		"tunnel_id":             nil,
		"is_custom_model":       false,
		"provider":              "",
		"conversation_id":       conversationID,
		"session_id":            sessionID,
		"user_id":               opts.UserID,
		"device_id":             opts.DeviceID,
		"ide_version":           resolveAgentV3Version(opts.Version),
		"plugin_channel":        v3PluginChannel,
		"agent_type":            agentType,
		"function":              function,
		"config_name":           baseModel,
		"model_name":            baseModel,
		"config_source":         1,
		"agent_version":         "v3",
		"mode_type":             modeType,
		"is_solo_mode":          true,
		"session_type":          "side_chat",
		"permission_profile_id": "auto_approval",
		"extra": map[string]any{
			"auth_token": jwt,
			"user_scope": "marscode",
		},
		"query": query,
		"user_input": map[string]any{
			"id": userInputID,
			"messages": []any{
				map[string]any{"type": "text", "text_content": prompt},
			},
			"query": userQuery,
		},
		"history_id_list":      []any{},
		"missing_history":      nil,
		"available_tool_list":  availableV3ToolList(toolNames),
		"mcp_tool_list":        mcpToolList,
		"mcp_tool_name":        mcpToolName,
		"render_context":       map[string]any{"variables": renderVarsText, "references": map[string]any{}},
		"request_seq":          1,
		"queue_id":             nil,
		"custom_agent_list":    []any{},
		"custom_subagent_info": map[string]any{},
		"extra_config": map[string]any{
			"disable_parallel_agent":                    true,
			"enable_todo_list":                          true,
			"enable_core_memory":                        false,
			"enable_ask_user_question_tool_user_config": true,
			"enable_init_command_user_config":           false,
			"enable_chat_memory_user_config":            false,
			"enable_cloud_memory_client_config":         false,
			"disable_exit_plan_mode_tool":               true,
			"visible_session_ids":                       nil,
			"hooks_configured":                          false,
		},
		"skill_list":                         []any{},
		"skill_list_changed":                 false,
		"access_type":                        0,
		"is_remote_req":                      false,
		"mcp_folder_base_path":               "",
		"enable_decouple_model_extra_config": true,
		"history_message_limit":              600,
		"raw_rules": []any{
			map[string]any{
				"file_path": "SYSTEM_INSTRUCTIONS.md",
				"content":   system,
				"rule_type": "always_apply",
			},
		},
	}

	// 思考档位：优先顶层 reasoning_effort_level，其次 model_info.reasoning_effort_level。
	effortStr, hasEffort := prepared["reasoning_effort_level"].(string)
	if !hasEffort {
		if info, isMap := prepared["model_info"].(map[string]any); isMap {
			effortStr, _ = info["reasoning_effort_level"].(string)
		}
	}
	effortStr = strings.TrimSpace(effortStr)
	if lower := strings.ToLower(effortStr); effortStr != "" && lower != "off" && lower != "none" {
		body["reasoning_effort_level"] = effortStr
	}

	preparedMaxTokens, hasPreparedMax := maxTokensInt64(prepared["max_tokens"])
	if hasPreparedMax && preparedMaxTokens <= 0 {
		hasPreparedMax = false
	}
	if isMax {
		mt := preparedMaxTokens
		if !hasPreparedMax {
			mt = DefaultMaxModeReplyTokens
		}
		body["max_tokens"] = mt
		body["context_window_size"] = 1000000
		body["prompt_max_tokens"] = 936000
		body["model_selection_strategy"] = "max"
		body["model_auto_selection"] = map[string]any{
			"strategy":                  "max",
			"fallback_to_advance_model": nil,
			"entitlement_id":            nil,
		}
	} else if hasPreparedMax {
		body["max_tokens"] = preparedMaxTokens
	}

	return body, true
}
