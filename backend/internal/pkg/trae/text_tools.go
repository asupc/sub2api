package trae

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode"
)

// 文本形态的工具调用标签解析（源 trae-workbuddy-switch text_tools.rs，issue #154 B03）。
//
// GLM / Kimi / Qwen / Anthropic 风格会把调用写在正文文本标签里，OpenAI 客户端
// 只认 tool_calls。本文件把闭合结构还原成结构化调用；解析不出来就原样当正文。

// textToolMarkers 三种标签的开头（不含结尾的 `>` / `=`，因为可能带属性）。
var textToolMarkers = []string{"<tool_call", "<function_calls", "<function="}

// knownTextToolModel 已知会把工具调用写进正文文本标签的模型家族。
func knownTextToolModel(model string) bool {
	id := strings.ToLower(model)
	for _, needle := range []string{"glm", "kimi", "moonshot", "qwen", "claude", "anthropic"} {
		if strings.Contains(id, needle) {
			return true
		}
	}
	return false
}

// textToolScanEnabled 模型/环境开关门控：BUDDY_SWITCH_TRAE_TEXT_TOOL_SCAN=1 强制开、
// =0 强制关；未设置时按 knownTextToolModel 默认语义。
func textToolScanEnabled(model string) bool {
	return textToolScanEnabledWith(model, os.Getenv("BUDDY_SWITCH_TRAE_TEXT_TOOL_SCAN"))
}

func textToolScanEnabledWith(model, envValue string) bool {
	switch strings.ToLower(strings.TrimSpace(envValue)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return knownTextToolModel(model)
	}
}

// TextToolScanWith 综合「请求声明工具」与「模型/环境开关」决定是否扫描正文文本标签。
func TextToolScanWith(declaresTools bool, model string) bool {
	return declaresTools && textToolScanEnabled(model)
}

// TextToolChunk 一轮扫描的结果：可以安全下发的正文 + 解析出的完整调用。
type TextToolChunk struct {
	Text  string
	Calls []any
}

// TextToolScanner 增量扫描器：正文进、正文 + 调用出。
type TextToolScanner struct {
	held    string
	seq     int
	inFence bool
}

// Feed 喂入一段正文，返回现在就能下发的正文与已完整的调用。
func (s *TextToolScanner) Feed(input string) TextToolChunk {
	buffer := s.held + input
	s.held = ""
	var out TextToolChunk

	for {
		// 围栏代码块（```）整体原样透传，块内示例标签不得解析成调用。
		if s.inFence {
			if close := strings.Index(buffer, "```"); close >= 0 {
				out.Text += buffer[:close+3]
				buffer = buffer[close+3:]
				s.inFence = false
				continue
			}
			cut := len(buffer) - backticksToHold(buffer)
			out.Text += buffer[:cut]
			s.held = buffer[cut:]
			return out
		}

		fencePos := strings.Index(buffer, "```")
		markerPos, marker, markerOK := earliestTextToolMarker(buffer)
		fenceFirst := fencePos >= 0 && (!markerOK || fencePos <= markerPos)
		if fenceFirst {
			out.Text += buffer[:fencePos]
			if rel := strings.Index(buffer[fencePos+3:], "```"); rel >= 0 {
				end := fencePos + 3 + rel + 3
				out.Text += buffer[fencePos:end]
				buffer = buffer[end:]
				continue
			}
			cut := len(buffer) - backticksToHold(buffer)
			if cut < fencePos {
				cut = fencePos
			}
			out.Text += buffer[fencePos:cut]
			s.held = buffer[cut:]
			s.inFence = true
			return out
		}

		if !markerOK {
			keep := partialMarkerTail(buffer)
			if fenceKeep := partialFenceTail(buffer); fenceKeep > keep {
				keep = fenceKeep
			}
			cut := len(buffer) - keep
			out.Text += buffer[:cut]
			s.held = buffer[cut:]
			return out
		}

		out.Text += buffer[:markerPos]
		rest := buffer[markerPos:]
		consumed, calls, ok := parseTextToolMarker(rest, marker)
		if !ok {
			s.held = rest
			return out
		}
		if len(calls) == 0 {
			out.Text += rest[:consumed]
		}
		for _, item := range calls {
			call, _ := item.(map[string]any)
			if call == nil {
				continue
			}
			s.seq++
			if id, _ := call["id"].(string); id == "" {
				call["id"] = fmt.Sprintf("call_text_%d", s.seq)
			}
			if _, exists := call["type"]; !exists {
				call["type"] = "function"
			}
			out.Calls = append(out.Calls, call)
		}
		buffer = rest[consumed:]
	}
}

// Finish 流结束时冲刷：没闭合的标签原样当正文（不猜、不吞）。
func (s *TextToolScanner) Finish() TextToolChunk {
	text := s.held
	s.held = ""
	return TextToolChunk{Text: text}
}

type textToolMarker int

const (
	textMarkerGLM textToolMarker = iota
	textMarkerFunction
	textMarkerAnthropic
)

func earliestTextToolMarker(buffer string) (int, textToolMarker, bool) {
	best := -1
	kind := textMarkerGLM
	for _, marker := range textToolMarkers {
		index := strings.Index(buffer, marker)
		if index < 0 {
			continue
		}
		if best < 0 || index < best {
			best = index
			switch marker {
			case "<tool_call":
				kind = textMarkerGLM
			case "<function_calls":
				kind = textMarkerAnthropic
			default:
				kind = textMarkerFunction
			}
		}
	}
	return best, kind, best >= 0
}

func partialMarkerTail(buffer string) int {
	keep := 0
	for _, marker := range textToolMarkers {
		limit := len(marker)
		if len(buffer)+1 < limit {
			limit = len(buffer) + 1
		}
		for length := 1; length < limit; length++ {
			if strings.HasSuffix(buffer, marker[:length]) && length > keep {
				keep = length
			}
		}
	}
	return keep
}

func partialFenceTail(buffer string) int {
	run := 0
	for i := len(buffer) - 1; i >= 0; i-- {
		if buffer[i] != '`' {
			break
		}
		run++
	}
	if run > 2 {
		return 2
	}
	return run
}

func backticksToHold(buffer string) int {
	trailing := 0
	for i := len(buffer) - 1; i >= 0; i-- {
		if buffer[i] != '`' {
			break
		}
		trailing++
	}
	if trailing >= 3 {
		return 0
	}
	return trailing
}

func parseTextToolMarker(rest string, marker textToolMarker) (int, []any, bool) {
	switch marker {
	case textMarkerGLM:
		return parseGLMMarker(rest)
	case textMarkerFunction:
		return parseFunctionMarker(rest)
	default:
		return parseAnthropicMarker(rest)
	}
}

// jsonPrefixLen 从 text 开头算起，第一个完整 JSON 值占多少字节。
func jsonPrefixLen(text string) (int, bool) {
	if text == "" {
		return 0, false
	}
	depth := 0
	inString := false
	escaped := false
	for index := 0; index < len(text); index++ {
		ch := text[index]
		if inString {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return index + 1, true
			}
		}
	}
	return 0, false
}

func textToolUnescape(raw string) string {
	replacer := strings.NewReplacer(
		"&quot;", "\"",
		"&#39;", "'",
		"&lt;", "<",
		"&gt;", ">",
		"&amp;", "&",
		`\"`, "\"",
	)
	return replacer.Replace(raw)
}

func looseJSONValue(raw string) any {
	trimmed := strings.TrimSpace(raw)
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err == nil {
		return value
	}
	return textToolUnescape(trimmed)
}

func textToolAttributeName(head string) string {
	for _, quote := range []string{`"`, `'`} {
		needle := "name=" + quote
		start := strings.Index(head, needle)
		if start < 0 {
			continue
		}
		after := head[start+len(needle):]
		end := strings.Index(after, quote)
		if end >= 0 {
			return strings.TrimSpace(after[:end])
		}
	}
	return ""
}

func textToolCallJSON(name string, arguments any) map[string]any {
	var argsText string
	if text, ok := arguments.(string); ok {
		argsText = text
	} else {
		blob, _ := json.Marshal(arguments)
		argsText = string(blob)
	}
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": argsText,
		},
	}
}

// parseGLMMarker `<tool_call>name<arg_key>k</arg_key><arg_value>v</arg_value></tool_call>`。
func parseGLMMarker(rest string) (int, []any, bool) {
	headEnd := strings.IndexByte(rest, '>')
	if headEnd < 0 {
		return 0, nil, false
	}
	head := rest[:headEnd]
	afterHead := rest[headEnd+1:]
	const closing = "</tool_call>"
	if close := strings.Index(afterHead, closing); close >= 0 {
		body := afterHead[:close]
		consumed := headEnd + 1 + close + len(closing)
		call := glmTextCall(head, body)
		if call == nil {
			return 0, nil, false
		}
		return consumed, []any{call}, true
	}
	trimmed := strings.TrimLeftFunc(afterHead, unicode.IsSpace)
	skip := len(afterHead) - len(trimmed)
	length, ok := jsonPrefixLen(trimmed)
	if !ok {
		return 0, nil, false
	}
	body := trimmed[:length]
	consumed := headEnd + 1 + skip + length
	call := glmTextCall(head, body)
	if call == nil {
		return 0, nil, false
	}
	return consumed, []any{call}, true
}

func glmTextCall(head, body string) map[string]any {
	body = strings.TrimSpace(body)
	var name string
	var arguments any
	if attr := textToolAttributeName(head); attr != "" {
		name = attr
		if strings.HasPrefix(strings.TrimLeftFunc(body, unicode.IsSpace), "{") {
			arguments = looseJSONValue(body)
		} else {
			arguments = glmTextArguments(body)
		}
	} else {
		cut := strings.Index(body, "<arg_key>")
		if cut < 0 {
			cut = len(body)
		}
		name = strings.TrimSpace(strings.Trim(strings.TrimSpace(body[:cut]), `"`))
		if name == "" || strings.Contains(name, "{") || strings.Contains(name, " ") {
			return nil
		}
		arguments = glmTextArguments(body[cut:])
	}
	if name == "" {
		return nil
	}
	return textToolCallJSON(name, arguments)
}

func glmTextArguments(body string) map[string]any {
	result := map[string]any{}
	rest := body
	for {
		start := strings.Index(rest, "<arg_key>")
		if start < 0 {
			break
		}
		after := rest[start+len("<arg_key>"):]
		keyEnd := strings.Index(after, "</arg_key>")
		if keyEnd < 0 {
			break
		}
		key := textToolUnescape(strings.TrimSpace(after[:keyEnd]))
		afterKey := strings.TrimLeftFunc(after[keyEnd+len("</arg_key>"):], unicode.IsSpace)
		afterValue, ok := strings.CutPrefix(afterKey, "<arg_value>")
		if !ok {
			break
		}
		valueEnd := strings.Index(afterValue, "</arg_value>")
		if valueEnd < 0 {
			break
		}
		result[key] = looseJSONValue(afterValue[:valueEnd])
		rest = afterValue[valueEnd+len("</arg_value>"):]
	}
	return result
}

// parseFunctionMarker Kimi / Qwen：`<function=name>{…}`。
func parseFunctionMarker(rest string) (int, []any, bool) {
	headEnd := strings.IndexByte(rest, '>')
	if headEnd < 0 {
		return 0, nil, false
	}
	head := rest[:headEnd]
	name, ok := strings.CutPrefix(head, "<function=")
	if !ok {
		return 0, nil, false
	}
	name = strings.Trim(strings.TrimSpace(name), `"`)
	if name == "" {
		return 0, nil, false
	}
	afterHead := rest[headEnd+1:]
	const closing = "</function>"
	if close := strings.Index(afterHead, closing); close >= 0 {
		body := strings.TrimSpace(afterHead[:close])
		consumed := headEnd + 1 + close + len(closing)
		return consumed, []any{textToolCallJSON(name, functionMarkerArguments(body))}, true
	}
	trimmed := strings.TrimLeftFunc(afterHead, unicode.IsSpace)
	skip := len(afterHead) - len(trimmed)
	length, ok := jsonPrefixLen(trimmed)
	if !ok {
		return 0, nil, false
	}
	consumed := headEnd + 1 + skip + length
	return consumed, []any{textToolCallJSON(name, functionMarkerArguments(trimmed[:length]))}, true
}

func functionMarkerArguments(body string) string {
	trimmed := strings.TrimSpace(body)
	if strings.HasPrefix(trimmed, "{") {
		var value any
		if err := json.Unmarshal([]byte(trimmed), &value); err == nil {
			blob, _ := json.Marshal(value)
			return string(blob)
		}
	}
	if trimmed == "" {
		return "{}"
	}
	blob, _ := json.Marshal(map[string]any{"input": textToolUnescape(trimmed)})
	return string(blob)
}

// parseAnthropicMarker `<function_calls>` 里包 0..N 个 `<invoke name="x">`。
func parseAnthropicMarker(rest string) (int, []any, bool) {
	headEnd := strings.IndexByte(rest, '>')
	if headEnd < 0 {
		return 0, nil, false
	}
	head := rest[:headEnd]
	if strings.HasSuffix(strings.TrimRightFunc(head, unicode.IsSpace), "/") {
		return headEnd + 1, []any{}, true
	}
	const closeBlock = "</function_calls>"
	end := strings.Index(rest, closeBlock)
	if end < 0 {
		return 0, nil, false
	}
	block := rest[:end]
	consumed := end + len(closeBlock)
	return consumed, anthropicTextCalls(block), true
}

func anthropicTextCalls(block string) []any {
	const open = "<invoke"
	const close = "</invoke>"
	calls := []any{}
	rest := block
	for {
		start := strings.Index(rest, open)
		if start < 0 {
			break
		}
		after := rest[start+len(open):]
		headEnd := strings.IndexByte(after, '>')
		if headEnd < 0 {
			break
		}
		head := after[:headEnd]
		bodyStart := after[headEnd+1:]
		bodyEnd := strings.Index(bodyStart, close)
		if bodyEnd < 0 {
			break
		}
		body := bodyStart[:bodyEnd]
		if name := textToolAttributeName(head); name != "" {
			calls = append(calls, textToolCallJSON(name, anthropicTextParameters(body)))
		}
		rest = bodyStart[bodyEnd+len(close):]
	}
	return calls
}

func anthropicTextParameters(body string) string {
	result := map[string]any{}
	rest := body
	const close = "</parameter>"
	for {
		start := strings.Index(rest, "<parameter")
		if start < 0 {
			break
		}
		after := rest[start+len("<parameter"):]
		headEnd := strings.IndexByte(after, '>')
		if headEnd < 0 {
			break
		}
		name := textToolAttributeName(after[:headEnd])
		if name == "" {
			break
		}
		valueStart := after[headEnd+1:]
		valueEnd := strings.Index(valueStart, close)
		if valueEnd < 0 {
			break
		}
		result[name] = looseJSONValue(valueStart[:valueEnd])
		rest = valueStart[valueEnd+len(close):]
	}
	blob, _ := json.Marshal(result)
	return string(blob)
}
