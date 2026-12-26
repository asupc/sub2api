package trae

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"strings"
)

// llm_utils_chat 请求体的固定字段常量（出处：gateway payload.rs / mod.rs，逐字提取）。
const (
	// LLMChatPath SOLO 对话接口路径（消耗 IDE 积分，product_id 208）。
	LLMChatPath = "/api/agent/v3/llm_utils_chat"
	// WorkspaceID 固定工作区标识。
	WorkspaceID = "e04cdd"
	// PromptMaxTokens 固定提示词上限。
	PromptMaxTokens = 168000
	// ChatMode 固定对话模式。
	ChatMode = "FunctionCall"
	// IDEVersion 随上游校验字段一同下发的 IDE 版本号。
	IDEVersion = "0.1.50"
	// IDEVersionCode IDE 版本码。
	IDEVersionCode = "20260811"
	// AppVersionCode 客户端 App 版本码（数值；上游 binding 要求 int64）。
	// 上游 2026-10 新增必填字段（缺省报 400 code=4001 "missing required
	// parameter: app_version_code"），与 IDE 版本码同源（同一客户端构建）。
	AppVersionCode = 20260811
	// ChatAppID 客户端 App ID（参考实现硬编码值，非机密）。
	ChatAppID = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	// ChatPackageType 请求体的 package_type 字段（stable_cn 是 CN 稳定版通道）。
	ChatPackageType = "stable_cn"

	// DefaultModel 未指定模型时的默认值（客户端清单里的现行名）。
	DefaultModel = "deepseek-v4.1-flash"

	// DefaultMaxModeReplyTokens Max Mode 请求缺少回复预算时的兜底 max_tokens（源 DEFAULT_MAX_MODE_REPLY_TOKENS，issue #310）。
	DefaultMaxModeReplyTokens int64 = 64000
	// EnvMaxModeWire 控制 Max Mode 请求侧真切换（__max + user_message_context）；默认开启，
	// 值为 0/off/false/no（忽略大小写）时关闭并退回仅注入 is_max_mode 的旧行为。
	EnvMaxModeWire = "BUDDY_SWITCH_TRAE_MAX_MODE_WIRE"
)

// modelConfigAliases 历史别名 / 大小写归一表：模型名（小写）→ (config_name, model_name)。
// 只留「名字与客户端清单不一致」的条目；未登记的模型按派生规则生成
// （config_name = 名字、model_name = 名字 + "__dev"）——去掉后缀上游会回
// code 4023 model is unknown。
var modelConfigAliases = map[string][2]string{
	"deepseek-v4-flash":          {"DeepSeek-V4-Flash", "deepseek_v4_flash__dev"},
	"deepseek-v4-flash-official": {"DeepSeek-V4-Flash-Official", "DeepSeek-V4-Flash-Official__dev"},
	"deepseek-v4-pro":            {"DeepSeek-V4-Pro", "deepseek_v4_pro__dev"},
	"glm-5.2":                    {"glm-5.2", "glm-5.2__dev"},
	"glm-5.3":                    {"glm-5.3", "glm-5.3__dev"},
	"doubao-seed-2.1-pro":        {"Doubao-Seed-2.1-Pro", "Doubao-Seed-2.1-Pro__dev"},
	"seed-code-pro-0430":         {"Doubao-Seed-2.1-Pro", "Doubao-Seed-2.1-Pro__dev"},
	"doubao-seed-2.1-turbo":      {"Doubao-Seed-2.1-Turbo", "Doubao-Seed-2.1-Turbo__dev"},
	"kimi-k2.7-code":             {"kimi-k2.7-code", "kimi-k2.7-code__dev"},
	"minimax-m3":                 {"minimax-m3", "minimax-m3__dev"},
}

// ModelConfig 模型名 → (config_name, model_name) 映射。
//
// 规则（源码 2026-09-30 上游实测）：
//   - config_name = 客户端清单里的模型 name（本机实测 16/16 条 config_name == name）；
//   - model_name = 该名字 + "__dev"（去掉后缀直接 4023 model is unknown）；
//   - 空名退回内置默认模型；未登记的模型按派生规则生成而**不**回落默认模型
//     （回落会让「传错名字也拿到默认模型的回答」，是最难发现的错）。
func ModelConfig(model string) (configName, modelName string) {
	name := strings.TrimSpace(model)
	if name == "" {
		name = DefaultModel
	}
	if known, ok := modelConfigAliases[strings.ToLower(name)]; ok {
		return known[0], known[1]
	}
	return name, name + "__dev"
}

// newUUIDLike 生成 UUID v4 形态的随机串（上游要求 conversation_id 等字段形如 UUID）。
func newUUIDLike() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return RandomHex(16)
	}
	buf[6] = (buf[6] & 0x0f) | 0x40 // version 4
	buf[8] = (buf[8] & 0x3f) | 0x80 // variant 10xx
	hexed := hex.EncodeToString(buf)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hexed[0:8], hexed[8:12], hexed[12:16], hexed[16:20], hexed[20:32])
}

// conversationIdentitySource 从 OpenAI 请求体提取「对话稳定标识原文」
// （移植 trae-workbuddy-switch 88ed652 的 conversation_identity_source）。
//
// 优先级：
//  1. prompt_cache_key —— 客户端自带的提示词缓存键，同对话内天然稳定；
//  2. metadata.session_id —— 部分客户端把自身会话号放在元数据里；
//  3. 内容指纹：system 提示 + 首条 user 消息拼串。OpenAI 协议下多轮对话的
//     历史在 messages 头部只增不改，同一对话多次请求的指纹完全一致；
//  4. user —— 客户端传入的终端用户标识，**只能垫底**。
//
// 为什么 user 排在内容指纹之后：很多客户端把 user 填成固定的安装 ID
// （Cline / Continue 这类），让它优先会让该客户端的**全部对话塌缩成同一个
// 会话号**——跨对话同号比「每请求随机」更糟。账号维度已由 uid 混入哈希承担。
//
// 返回 "" 表示连指纹都拼不出，调用方退回随机 UUID。
func conversationIdentitySource(body map[string]any) string {
	for _, item := range []struct{ prefix, field string }{
		{"cache_key:", "prompt_cache_key"},
		{"metadata:", "metadata"},
	} {
		var raw string
		switch item.field {
		case "metadata":
			// metadata 是对象，取其 session_id 子字段。
			if metadata, ok := body[item.field].(map[string]any); ok {
				raw, _ = metadata["session_id"].(string)
			}
		default:
			raw, _ = body[item.field].(string)
		}
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			return item.prefix + trimmed
		}
	}
	if fingerprint := contentFingerprint(body); fingerprint != "" {
		return fingerprint
	}
	if user, ok := body["user"].(string); ok {
		if trimmed := strings.TrimSpace(user); trimmed != "" {
			return "user:" + trimmed
		}
	}
	return ""
}

// contentFingerprint 内容指纹：system 提示 + 首条 user 消息的文本拼串。
//
// 只取头部两段而不是整段历史：多轮对话的历史在 messages 头部只增不改，
// 头部两段足以区分对话，同时不必扫描越来越长的历史数组。
// 分段数组等复杂 content 整体序列化——同客户端同请求形态下结果稳定。
func contentFingerprint(body map[string]any) string {
	messages, ok := body["messages"].([]any)
	if !ok {
		return ""
	}
	var systemText, userText string
	hasSystem, hasUser := false, false
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := message["role"].(string)
		content, exists := message["content"]
		if !exists {
			continue
		}
		text, hasText := "", true
		switch value := content.(type) {
		case string:
			text = value
		case nil:
			hasText = false
		default:
			// 分段数组等复杂形态整体序列化（键序由 encoding/json 固定）。
			encoded, err := json.Marshal(value)
			if err != nil {
				hasText = false
			} else {
				text = string(encoded)
			}
		}
		if !hasText {
			continue
		}
		switch role {
		case "system":
			if !hasSystem {
				systemText, hasSystem = text, true
			}
		case "user":
			if !hasUser {
				userText, hasUser = text, true
			}
		}
		if hasSystem && hasUser {
			break // 两段都取到，无需继续扫描长对话。
		}
	}
	parts := make([]string, 0, 2)
	if hasSystem {
		parts = append(parts, "system:"+systemText)
	}
	if hasUser {
		parts = append(parts, "user:"+userText)
	}
	return strings.Join(parts, "|")
}

// stableConversationID 由标识原文派生**稳定**的 UUID 形态会话号：
// SHA256 摘要前 16 字节 → UUID v4 位形（移植源 stable_conversation_id）。
//
// salt 区分字段用途（conv: / sess: / proj: 各一把盐）：同一对话派生出三个
// 互不相同、又各自稳定的 ID。手工置版本位 / 变体位，保证上游看到的仍是
// 标准 v4 UUID 形态（上游只认这种形状）。
func stableConversationID(source, salt string) string {
	sum := sha256.Sum256([]byte(salt + "|" + source))
	bytes := sum[:16]
	bytes[6] = (bytes[6] & 0x0f) | 0x40 // 版本位 → v4
	bytes[8] = (bytes[8] & 0x3f) | 0x80 // 变体位 → RFC 4122
	hexed := hex.EncodeToString(bytes)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hexed[0:8], hexed[8:12], hexed[12:16], hexed[16:20], hexed[20:32])
}

// ModelOf 从 OpenAI 请求体读取模型名；缺失或空白时用 defaultModel。
func ModelOf(body map[string]any, defaultModel string) string {
	if model, ok := body["model"].(string); ok {
		if trimmed := strings.TrimSpace(model); trimmed != "" {
			return trimmed
		}
	}
	return defaultModel
}

// WantsStream 客户端是否要求流式响应。
func WantsStream(body map[string]any) bool {
	stream, _ := body["stream"].(bool)
	return stream
}

// PrepareLLMChatBody 把标准 OpenAI chat/completions 请求体改写为 llm_utils_chat 请求体。
//
// 三处必须改写的形态：
//  1. content 只接受数组形态（[{"type":"text","text":…}]），字符串会被拒；
//  2. tools[].function.parameters 只接受 JSON 字符串，不接受对象；
//  3. assistant.tool_calls[].function 要改成 function_call（历史消息回传时），
//     无函数名的 tool_call 直接丢弃。
//
// 固定字段（stream=true 强制、function 按 variant 分家、workspace_id/prompt_max_tokens/
// mode/ide_version/app_id/package_type 等）覆写客户端传来的同名值——上游只认这一套。
//
// src 不是合法 JSON 对象时原样返回（交给上游报错，而不是在这里吞掉）。
func PrepareLLMChatBody(src []byte, variant Variant, defaultModel, uid, deviceID, machineID string) []byte {
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(src))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		return src
	}
	if body == nil {
		return src
	}

	toolsSuppressed := normalizeToolChoice(body)
	normalizeMessages(body, toolsSuppressed)
	identitySource := conversationIdentitySource(body)
	normalizeTools(body)

	configName, modelName := ModelConfig(ModelOf(body, defaultModel))

	// 固定字段：覆盖客户端可能传来的同名值。
	body["config_name"] = configName
	body["model_name"] = modelName
	// 上游只支持流式；stream:false 由调用方本地聚合。
	body["stream"] = true
	body["function"] = FunctionFor(variant)
	// 会话三 ID：按「对话内容 + 账号」稳定派生（对话复用），取不到指纹才随机
	// （移植源 88ed652 / conversation_identity_source + stable_conversation_id）。
	// 同一对话的多次请求（含多轮追加历史）派生出相同 ID，上游才能做路由亲和
	// 与提示词前缀缓存；不同对话互不串号。uid 必须混入哈希：两个账号发起内容
	// 相同的对话时，只按内容派生会得到完全相同的 ID——跨账号同会话号是典型的
	// 风控特征。
	//
	// 二开修正（2026-11-06）：此前三个 ID 恒为**每请求随机**，前缀缓存拿不到
	// 稳定的对话归属 ⇒ 线上 trae 全平台 9477 条请求 cache_read 恒为 0。
	deriveID := func(salt string) string {
		if identitySource == "" {
			return newUUIDLike()
		}
		return stableConversationID(identitySource+"|uid:"+uid, salt)
	}
	body["conversation_id"] = deriveID("conv:")
	body["user_id"] = uid
	body["session_id"] = deriveID("sess:")
	body["device_id"] = deviceID
	body["machine_id"] = machineID
	body["project_id"] = deriveID("proj:")
	body["workspace_id"] = WorkspaceID
	body["prompt_max_tokens"] = PromptMaxTokens
	body["mode"] = ChatMode
	body["ide_version"] = IDEVersion
	body["ide_version_code"] = IDEVersionCode
	body["app_version_code"] = AppVersionCode
	body["app_id"] = ChatAppID
	body["package_type"] = ChatPackageType
	// Max Mode（issue #53 三版 / #310）：官方目录 context_window_tokens 里 max > dev
	// 的模型注入 is_max_mode:true，并在 max_mode_wire 开启（默认开）时把 model_name
	// 切到 __max、注入 user_message_context.model_info 预算；顶层 prompt_max_tokens
	// 仍保持 168000 不变。目录未同步 / 不支持则不注入（不猜）。
	if _, maxWindow, ok := MaxModeWindow(variant.Region(), configName); ok {
		body["is_max_mode"] = true
		if MaxModeWireEnabled() {
			// 源 payload.rs max_mode_wire 逻辑（二开 budget 恒为 nil，条目回复预算即兜底 64000）：
			// inbound_reply 是原值 as_i64（未做 >0 过滤），仅在为 None 时把 max_tokens 写回请求体；
			// reply 本身取「入站正整数 > 兜底 64000」。
			inboundReply, hasInboundReply := maxTokensInt64(body["max_tokens"])
			reply := DefaultMaxModeReplyTokens
			if hasInboundReply && inboundReply > 0 {
				reply = inboundReply
			}
			if !hasInboundReply {
				body["max_tokens"] = reply
			}
			maxModel := maxModeModelName(modelName)
			body["model_name"] = maxModel
			promptBudget := maxWindow - reply
			if promptBudget < 0 {
				promptBudget = 0
			}
			body["user_message_context"] = map[string]any{
				"model_info": map[string]any{
					"model_name":        maxModel,
					"prompt_max_tokens": promptBudget,
				},
			}
		}
	}

	out, err := json.Marshal(body)
	if err != nil {
		return src
	}
	return out
}

// MaxModeWireEnabled 报告 Max Mode 请求侧真切换是否开启（默认开，env=0/off/false/no 关闭）。
func MaxModeWireEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvMaxModeWire))) {
	case "0", "off", "false", "no":
		return false
	default:
		return true
	}
}

// maxModeModelName 由 ModelConfig 派生的 model_name 把 __dev 换成 __max
// （源 max_model_name(model)：先复用别名映射再替换后缀；不以 __dev 结尾则追加 __max）。
func maxModeModelName(derivedModelName string) string {
	base := strings.TrimSuffix(derivedModelName, "__dev")
	return base + "__max"
}

// maxTokensInt64 对应 Rust Value::as_i64：只认整数数值（不接受字符串或小数）。
func maxTokensInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		if n == math.Trunc(n) && !math.IsInf(n, 0) {
			return int64(n), true
		}
	}
	return 0, false
}

// normalizeMessages 消息数组归一化（源 payload.rs normalize_messages，issue #154 B03）：
//  1. content 字符串 → 数组；assistant 的 tool_calls → function_call，丢无名调用，
//     工具名大小写逐字保留（#276）；
//  2. tool_choice=none 时把历史 call / result 转成文本（上游不收无 tools 的 tool 角色）；
//  3. 孤儿 tool 结果（找不到对应 call）连同结果丢弃（避免 11148）；
//  4. 空工具结果补 "(no output)"；
//  5. 工具结果里的图片搬到下一轮 user，原位留说明文本；
//  6. 并行 tool 结果收紧到对应 assistant 之后，再合并相邻同角色消息。
func normalizeMessages(body map[string]any, toolsSuppressed bool) {
	messages, ok := body["messages"].([]any)
	if !ok {
		return
	}

	// ① 逐条规范化 + 收集仍然活着的 call id。
	liveCalls := make(map[string]struct{})
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := message["role"].(string); role == "assistant" {
			if calls, ok := message["tool_calls"].([]any); ok {
				kept := make([]any, 0, len(calls))
				for _, callItem := range calls {
					call, ok := callItem.(map[string]any)
					if !ok {
						continue
					}
					if function, exists := call["function"]; exists {
						delete(call, "function")
						call["function_call"] = function
					}
					functionCall, ok := call["function_call"].(map[string]any)
					if !ok {
						continue
					}
					name, _ := functionCall["name"].(string)
					if strings.TrimSpace(name) == "" {
						continue
					}
					if id, _ := call["id"].(string); strings.TrimSpace(id) != "" {
						liveCalls[strings.TrimSpace(id)] = struct{}{}
					}
					kept = append(kept, call)
				}
				if len(kept) == 0 {
					delete(message, "tool_calls")
				} else {
					message["tool_calls"] = kept
				}
			}
		}
		if text, ok := message["content"].(string); ok {
			message["content"] = []any{map[string]any{"type": "text", "text": text}}
		}
	}

	// ② tool_choice=none：历史 call / result 全部转文本。
	if toolsSuppressed {
		rewriteToolHistoryAsText(messages)
		messages = mergeAdjacentSameRoleMessages(messages)
		body["messages"] = messages
		return
	}

	// ③④⑤ 过滤孤儿、补空结果、搬图片。
	out := make([]any, 0, len(messages))
	var pendingImages []any
	for _, item := range messages {
		message, ok := item.(map[string]any)
		isTool := ok && message["role"] == "tool"
		if !isTool && len(pendingImages) > 0 {
			out = append(out, map[string]any{"role": "user", "content": pendingImages})
			pendingImages = nil
		}
		if isTool {
			callID, _ := message["tool_call_id"].(string)
			callID = strings.TrimSpace(callID)
			if callID != "" {
				if _, alive := liveCalls[callID]; !alive {
					continue
				}
			}
			out = append(out, normalizeToolResult(message, &pendingImages))
		} else {
			out = append(out, item)
		}
	}
	if len(pendingImages) > 0 {
		out = append(out, map[string]any{"role": "user", "content": pendingImages})
	}
	// 先收紧并行 tool 结果，再合并相邻同角色消息（顺序不能反）。
	reorderParallelToolResults(&out)
	out = mergeAdjacentSameRoleMessages(out)
	body["messages"] = out
}

// mergeAdjacentSameRoleMessages 合并相邻同角色消息（不合并 tool 角色与带非空
// tool_calls 的 assistant）。
func mergeAdjacentSameRoleMessages(messages []any) []any {
	if len(messages) < 2 {
		return messages
	}
	mergeable := func(value any) bool {
		object, ok := value.(map[string]any)
		if !ok {
			return false
		}
		role, ok := object["role"].(string)
		if !ok || role == "tool" {
			return false
		}
		if calls, ok := object["tool_calls"].([]any); ok && len(calls) > 0 {
			return false
		}
		return true
	}
	merged := make([]any, 0, len(messages))
	for _, message := range messages {
		if mergeable(message) && len(merged) > 0 {
			previous := merged[len(merged)-1]
			if mergeable(previous) {
				prevObj := previous.(map[string]any)
				msgObj := message.(map[string]any)
				prevRole, _ := prevObj["role"].(string)
				msgRole, _ := msgObj["role"].(string)
				if prevRole == msgRole {
					prevBlocks, ok1 := contentBlocks(previous)
					nextBlocks, ok2 := contentBlocks(message)
					if ok1 && ok2 {
						prevObj["content"] = append(prevBlocks, nextBlocks...)
						continue
					}
				}
			}
		}
		merged = append(merged, message)
	}
	return merged
}

// contentBlocks 取消息 content 的块数组；字符串归一为单块、null/缺失视为空；
// 其它未知形态返回 false（不合并，避免丢失内容）。
func contentBlocks(message any) ([]any, bool) {
	object, ok := message.(map[string]any)
	if !ok {
		return nil, false
	}
	content, exists := object["content"]
	if !exists || content == nil {
		return []any{}, true
	}
	switch value := content.(type) {
	case []any:
		return append([]any{}, value...), true
	case string:
		return []any{map[string]any{"type": "text", "text": value}}, true
	default:
		return nil, false
	}
}

// reorderParallelToolResults 把属于某 assistant 并行 tool_calls 的结果收紧到
// 该 assistant 之后、按 call 声明顺序连续排列；缺失结果不补造。
func reorderParallelToolResults(messages *[]any) {
	slice := *messages
	index := 0
	for index < len(slice) {
		callIDs, ok := assistantCallIDs(slice[index])
		if !ok {
			index++
			continue
		}
		idSet := make(map[string]struct{}, len(callIDs))
		for _, id := range callIDs {
			idSet[id] = struct{}{}
		}
		found := make(map[string]any)
		cursor := index + 1
		for cursor < len(slice) {
			if message, ok := slice[cursor].(map[string]any); ok && message["role"] == "tool" {
				callID, _ := message["tool_call_id"].(string)
				callID = strings.TrimSpace(callID)
				if callID != "" {
					if _, wanted := idSet[callID]; wanted {
						found[callID] = slice[cursor]
						slice = append(slice[:cursor], slice[cursor+1:]...)
						continue
					}
				}
			}
			cursor++
		}
		if len(found) > 0 {
			ordered := make([]any, 0, len(found))
			for _, id := range callIDs {
				if message, ok := found[id]; ok {
					ordered = append(ordered, message)
					delete(found, id)
				}
			}
			next := make([]any, 0, len(slice)+len(ordered))
			next = append(next, slice[:index+1]...)
			next = append(next, ordered...)
			next = append(next, slice[index+1:]...)
			slice = next
		}
		index++
	}
	*messages = slice
}

// assistantCallIDs 取 assistant 消息非空 tool_calls 的 call id（按声明顺序）。
func assistantCallIDs(message any) ([]string, bool) {
	object, ok := message.(map[string]any)
	if !ok || object["role"] != "assistant" {
		return nil, false
	}
	calls, ok := object["tool_calls"].([]any)
	if !ok || len(calls) == 0 {
		return nil, false
	}
	ids := make([]string, 0, len(calls))
	for _, callItem := range calls {
		call, ok := callItem.(map[string]any)
		if !ok {
			continue
		}
		id, _ := call["id"].(string)
		id = strings.TrimSpace(id)
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, false
	}
	return ids, true
}

// rewriteToolHistoryAsText tool_choice=none 的历史改写：assistant call → 文本；
// tool 结果 → user 文本。
func rewriteToolHistoryAsText(messages []any) {
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := message["role"].(string)
		switch role {
		case "assistant":
			callsVal, exists := message["tool_calls"]
			if !exists {
				continue
			}
			delete(message, "tool_calls")
			var builder strings.Builder
			if list, ok := callsVal.([]any); ok {
				for _, callItem := range list {
					call, ok := callItem.(map[string]any)
					if !ok {
						continue
					}
					function, ok := call["function_call"].(map[string]any)
					if !ok {
						function, _ = call["function"].(map[string]any)
					}
					name, _ := function["name"].(string)
					if name == "" {
						name = "unknown"
					}
					args, _ := function["arguments"].(string)
					builder.WriteString(fmt.Sprintf("[tool_call] %s(%s)\n", name, args))
				}
			}
			if builder.Len() > 0 {
				pushTextBlock(message, strings.TrimRightFunc(builder.String(), func(r rune) bool { return r == '\n' || r == '\r' || r == ' ' || r == '\t' }))
			}
		case "tool":
			message["role"] = "user"
			delete(message, "tool_call_id")
			text := contentTextOf(message)
			if text == "" {
				text = emptyToolResultText
			}
			message["content"] = []any{map[string]any{"type": "text", "text": "[tool_result] " + text}}
		}
	}
}

// contentTextOf 取一条消息的纯文本内容（数组里所有非空 text 拼接）。
func contentTextOf(message map[string]any) string {
	switch value := message["content"].(type) {
	case string:
		return value
	case []any:
		parts := make([]string, 0, len(value))
		for _, blockItem := range value {
			block, ok := blockItem.(map[string]any)
			if !ok {
				continue
			}
			text, _ := block["text"].(string)
			if strings.TrimSpace(text) == "" {
				continue
			}
			parts = append(parts, text)
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// pushTextBlock 给消息追加一段文本 block。
func pushTextBlock(message map[string]any, text string) {
	blocks := make([]any, 0, 1)
	if existing, exists := message["content"]; exists {
		switch value := existing.(type) {
		case []any:
			blocks = append(blocks, value...)
		case string:
			if value != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": value})
			}
		}
	}
	blocks = append(blocks, map[string]any{"type": "text", "text": text})
	message["content"] = blocks
}

const (
	// emptyToolResultText 空工具结果的占位文本（空 content 会被上游 4027 拒）。
	emptyToolResultText = "(no output)"
	// toolImageFollowsText 工具结果图片被搬到下一轮 user 后原位留下的说明文本。
	toolImageFollowsText = "(the result's image follows)"
)

// normalizeToolResult 工具结果归一：图片搬到 pendingImages、空结果补占位文本。
func normalizeToolResult(message map[string]any, pendingImages *[]any) any {
	contentVal, exists := message["content"]
	delete(message, "content")
	blocks := make([]any, 0)
	if exists {
		switch value := contentVal.(type) {
		case []any:
			blocks = append(blocks, value...)
		case string:
			blocks = append(blocks, map[string]any{"type": "text", "text": value})
		}
	}

	kept := make([]any, 0, len(blocks)+1)
	hasText := false
	movedImage := false
	for _, block := range blocks {
		blockObj, ok := block.(map[string]any)
		kind := ""
		if ok {
			kind, _ = blockObj["type"].(string)
		}
		if kind == "image" || kind == "image_url" || kind == "input_image" {
			*pendingImages = append(*pendingImages, block)
			movedImage = true
			continue
		}
		if ok {
			if textVal, hasTextKey := blockObj["text"]; hasTextKey {
				text, _ := textVal.(string)
				if strings.TrimSpace(text) != "" {
					hasText = true
					kept = append(kept, block)
				}
				// 空文本块直接丢，避免「空白 + 占位」并存。
				continue
			}
		}
		kept = append(kept, block)
	}
	if !hasText {
		kept = append(kept, map[string]any{"type": "text", "text": emptyToolResultText})
	}
	if movedImage {
		kept = append(kept, map[string]any{"type": "text", "text": toolImageFollowsText})
	}
	message["content"] = kept
	return message
}

// normalizeToolChoice tool_choice 归一化：上游只认 auto / required / 具体函数名 / 缺省。
// 返回 true 表示请求禁用了工具（none，连 tools 一并移除）。
func normalizeToolChoice(body map[string]any) bool {
	choice, exists := body["tool_choice"]
	if !exists {
		return false
	}
	delete(body, "tool_choice")
	suppress := func() {
		delete(body, "tools")
		delete(body, "functions")
	}
	switch c := choice.(type) {
	case string:
		trimmed := strings.TrimSpace(c)
		if strings.EqualFold(trimmed, "none") {
			suppress()
			return true
		}
		normalized := trimmed
		if strings.EqualFold(trimmed, "auto") {
			normalized = "auto"
		} else if strings.EqualFold(trimmed, "required") {
			normalized = "required"
		}
		body["tool_choice"] = normalized
		return false
	case map[string]any:
		kind, _ := c["type"].(string)
		kind = strings.ToLower(kind)
		switch kind {
		case "none":
			suppress()
			return true
		case "auto", "required":
			body["tool_choice"] = kind
			return false
		case "function":
			name := ""
			if function, ok := c["function"].(map[string]any); ok {
				name, _ = function["name"].(string)
			}
			if strings.TrimSpace(name) == "" {
				name, _ = c["name"].(string)
			}
			name = strings.TrimSpace(name)
			if name == "" {
				name = "auto"
			}
			body["tool_choice"] = name
			return false
		default:
			return false
		}
	default:
		return false
	}
}

// normalizeTools tools 归一化：函数名逐字保留；parameters 经 Kimi 兼容重写后
// 序列化为 JSON 字符串；无 function 的条目丢弃。
func normalizeTools(body map[string]any) {
	raw, exists := body["tools"]
	if !exists {
		return
	}
	list, ok := raw.([]any)
	if !ok {
		return
	}
	if len(list) == 0 {
		delete(body, "tools")
		return
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		function, ok := tool["function"].(map[string]any)
		if !ok {
			continue
		}
		if parameters, exists := function["parameters"]; exists {
			function["parameters"], _ = rewriteParametersForKimi(parameters)
		}
		kept = append(kept, item)
	}
	if len(kept) == 0 {
		delete(body, "tools")
	} else {
		body["tools"] = kept
	}
}

// rewriteParametersForKimi Kimi 对 parameters JSON Schema 的兼容重写
// （issue #154 B03）：本地 $ref 内联（环保留原 ref）、单支 anyOf/oneOf 塌陷、
// enum 缺 type 按首值补、丢弃根 $schema。入参可为对象或 JSON 字符串；
// 返回重写后的 JSON 字符串（无法处理时原样返回）。
func rewriteParametersForKimi(parameters any) (any, []string) {
	var schema map[string]any
	switch value := parameters.(type) {
	case map[string]any:
		cloned, ok := cloneJSONValue(value).(map[string]any)
		if !ok {
			return parameters, nil
		}
		schema = cloned
	case string:
		var parsed any
		decoder := json.NewDecoder(strings.NewReader(value))
		decoder.UseNumber()
		if err := decoder.Decode(&parsed); err != nil {
			return parameters, nil
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			return parameters, nil
		}
		schema = obj
	default:
		return parameters, nil
	}

	delete(schema, "$schema")
	root := cloneJSONValue(schema)
	var activeRefs []string
	var warnings []string
	rewritten := rewriteSchemaNode(schema, root, &activeRefs, &warnings)
	text, err := json.Marshal(rewritten)
	if err != nil {
		return parameters, nil
	}
	for _, warning := range warnings {
		log.Printf("[trae] tools[].function.parameters 存在无法安全重写的结构，保留原样：%s", warning)
	}
	return string(text), warnings
}

// cloneJSONValue 深拷贝 JSON 结构（schema 重写需要独立的 root 解析源）。
func cloneJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		cloned := make(map[string]any, len(v))
		for key, item := range v {
			cloned[key] = cloneJSONValue(item)
		}
		return cloned
	case []any:
		cloned := make([]any, len(v))
		for i, item := range v {
			cloned[i] = cloneJSONValue(item)
		}
		return cloned
	default:
		return value
	}
}

// rewriteSchemaNode 递归重写一个 JSON Schema 节点；root 是整份 parameters。
func rewriteSchemaNode(node any, root any, activeRefs *[]string, warnings *[]string) any {
	object, ok := node.(map[string]any)
	if !ok {
		return node
	}

	// ① 本地 $ref 内联。
	if reference, ok := object["$ref"].(string); ok {
		if target, found := resolveLocalSchemaRef(root, reference); found {
			if containsString(*activeRefs, reference) {
				*warnings = append(*warnings, fmt.Sprintf("检测到循环 $ref %s，保留原引用不内联", reference))
			} else {
				*activeRefs = append(*activeRefs, reference)
				inlined := rewriteSchemaNode(target, root, activeRefs, warnings)
				*activeRefs = (*activeRefs)[:len(*activeRefs)-1]
				if inlinedObj, ok := inlined.(map[string]any); ok {
					for key, value := range object {
						if key != "$ref" {
							inlinedObj[key] = value
						}
					}
				}
				return inlined
			}
		} else {
			*warnings = append(*warnings, fmt.Sprintf("$ref %s 无法在本地 schema 中解析，保留原样", reference))
		}
	}

	// ② 单支 anyOf / oneOf 塌陷；多支保留并告警。
	for _, keyword := range []string{"anyOf", "oneOf"} {
		branches, ok := object[keyword].([]any)
		if !ok {
			continue
		}
		if len(branches) == 1 {
			if branch, ok := branches[0].(map[string]any); ok {
				merged := cloneJSONValue(branch).(map[string]any)
				for key, value := range object {
					if key != keyword {
						merged[key] = value
					}
				}
				return rewriteSchemaNode(merged, root, activeRefs, warnings)
			}
			*warnings = append(*warnings, fmt.Sprintf("%s 唯一分支不是对象，无法安全塌陷，保留原样", keyword))
		} else if len(branches) > 1 {
			*warnings = append(*warnings, fmt.Sprintf("%s 含 %d 个分支，属复杂结构，保留原样不塌陷", keyword, len(branches)))
		}
	}

	// ③ enum 缺 type：按首个枚举值类型补（已有 type 不覆盖）。
	if enumValues, ok := object["enum"].([]any); ok && len(enumValues) > 0 {
		if _, hasType := object["type"]; !hasType {
			if kind := jsonTypeName(enumValues[0]); kind != "" {
				object["type"] = kind
			}
		}
	}

	// ④ 递归子节点（只递归对象形态节点，与源实现一致）。
	for key, child := range object {
		object[key] = rewriteSchemaNode(child, root, activeRefs, warnings)
	}
	return object
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// resolveLocalSchemaRef 解析本地片段引用（#、#/、#/$defs/X、#/definitions/X）。
func resolveLocalSchemaRef(root any, reference string) (any, bool) {
	if reference == "#" || reference == "#/" {
		return cloneJSONValue(root), true
	}
	path, ok := strings.CutPrefix(reference, "#/")
	if !ok {
		return nil, false
	}
	current := root
	for _, segment := range strings.Split(path, "/") {
		segment = strings.ReplaceAll(segment, "~1", "/")
		segment = strings.ReplaceAll(segment, "~0", "~")
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := object[segment]
		if !exists {
			return nil, false
		}
		current = next
	}
	return cloneJSONValue(current), true
}

// jsonTypeName JSON 值 → JSON Schema 类型名。
func jsonTypeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case json.Number:
		text := v.String()
		if strings.ContainsAny(text, ".eE") {
			return "number"
		}
		return "integer"
	case float64:
		if math.Trunc(v) == v {
			return "integer"
		}
		return "number"
	case int, int64:
		return "integer"
	default:
		return ""
	}
}
