package trae

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// agent_v3_sse.go 移植 trae-workbuddy-switch src/trae/agent_v3.rs 的 V3Parser 与
// v3_stream_to_solo：把 agent v3 任务事件流就地翻译成既有 SOLO 事件流
// （event: output / token_usage / done / error），供 sse.go 原样消费。

type v3Call struct {
	id     string
	name   string
	pieces []any
}

type v3Parser struct {
	declared     map[string]bool
	declaredList []string // 排序后的声明名，保证宽松匹配结果稳定
	buf          []byte
	event        string
	data         strings.Builder
	calls        []v3Call
	callIndex    map[string]int
	doneSent     bool
	toolIDSeq    int
}

func newV3Parser(offeredToolNames []string) *v3Parser {
	declared := make(map[string]bool, len(offeredToolNames))
	for _, name := range offeredToolNames {
		declared[name] = true
	}
	list := make([]string, 0, len(declared))
	for name := range declared {
		list = append(list, name)
	}
	sort.Strings(list)
	return &v3Parser{
		declared:     declared,
		declaredList: list,
		callIndex:    map[string]int{},
	}
}

func soloFrame(event string, data map[string]any) string {
	return "event: " + event + "\ndata: " + marshalV3JSON(data) + "\n\n"
}

// TransformAgentV3StreamToSOLO 同步从 src 读取 agent v3 SSE 字节流，并把翻译后的 SOLO
// SSE 事件写入 dst（供 service 用 io.Pipe 包装成响应 Body）。
//
// offeredToolNames 传请求声明的工具名列表（可用 DeclaredAgentV3ToolNames(raw) 提取），
// 用于把 run_mcp / client_<name> 形态的工具调用归一回声明名。
// 上游正常结束但未发 done/turn_completion、或上游中途读失败时，fail-closed 发出 code=502
// 的 SOLO error 事件并正常结束（返回 nil，便于 io.Pipe 干净 EOF）；返回值仅在写 dst 失败时非 nil。
func TransformAgentV3StreamToSOLO(dst io.Writer, src io.Reader, offeredToolNames []string) error {
	parser := newV3Parser(offeredToolNames)
	writeFrames := func(frames []string) error {
		for _, f := range frames {
			if _, err := io.WriteString(dst, f); err != nil {
				return err
			}
		}
		return nil
	}
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if werr := writeFrames(parser.feed(buf[:n])); werr != nil {
				return werr
			}
		}
		if err != nil {
			if err == io.EOF {
				return writeFrames(parser.finish())
			}
			return writeFrames(parser.fail(fmt.Sprintf("上游 agent 任务连接中断：%v", err)))
		}
	}
}

func (p *v3Parser) feed(chunk []byte) []string {
	var out []string
	p.buf = append(p.buf, chunk...)
	for !p.doneSent {
		idx := bytes.IndexByte(p.buf, '\n')
		if idx < 0 {
			break
		}
		line := string(p.buf[:idx])
		p.buf = p.buf[idx+1:]
		line = strings.TrimRight(line, "\r")
		p.line(line, &out)
	}
	return out
}

func (p *v3Parser) finish() []string {
	var out []string
	if len(p.buf) > 0 {
		rest := strings.TrimRight(string(p.buf), "\r")
		p.buf = nil
		p.line(rest, &out)
	}
	p.dispatch(&out)
	if !p.doneSent {
		p.doneSent = true
		out = append(out, soloFrame("error", map[string]any{
			"code":    int64(502),
			"message": "上游 agent 任务在 turn 完成前结束（未收到 turn_completion）",
		}))
	}
	return out
}

func (p *v3Parser) fail(message string) []string {
	var out []string
	p.dispatch(&out)
	if !p.doneSent {
		p.doneSent = true
		out = append(out, soloFrame("error", map[string]any{"code": int64(502), "message": message}))
	}
	return out
}

func (p *v3Parser) line(line string, out *[]string) {
	if p.doneSent {
		return
	}
	if line == "" {
		p.dispatch(out)
		return
	}
	if rest, ok := strings.CutPrefix(line, "event:"); ok {
		p.event = strings.TrimSpace(rest)
	} else if rest, ok := strings.CutPrefix(line, "data:"); ok {
		p.data.WriteString(rest)
	}
}

func decodeV3Any(data string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	// 与 serde_json::from_str 一致：拒绝尾随非空白字符（例如两段拼接但未拆开的 JSON 对象）。
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false
	}
	return v, true
}

func decodeV3Object(data string) (map[string]any, bool) {
	v, ok := decodeV3Any(data)
	if !ok {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func (p *v3Parser) dispatch(out *[]string) {
	event := p.event
	data := strings.TrimSpace(p.data.String())
	p.event = ""
	p.data.Reset()
	if data == "" || p.doneSent {
		return
	}
	if data == "[DONE]" {
		p.doneSent = true
		*out = append(*out, soloFrame("done", map[string]any{"finish_reason": "stop"}))
		return
	}
	d, ok := decodeV3Object(data)
	if !ok {
		return
	}
	typ := strings.ToLower(event)
	switch typ {
	case "error":
		code, message := v3ErrorOf(d, data)
		p.doneSent = true
		*out = append(*out, soloFrame("error", map[string]any{"code": code, "message": message}))
	case "token_usage", "usage":
		if usage := normalizeV3Usage(d); usage != nil {
			*out = append(*out, soloFrame("token_usage", usage))
		}
	case "tool_call", "tool_calls":
		p.collectCall(d)
	case "turn_completion", "done", "chat_done":
		*out = append(*out, p.flushToolCalls()...)
		reason := normalizeV3Finish(d)
		p.doneSent = true
		*out = append(*out, soloFrame("done", map[string]any{"finish_reason": reason}))
	case "":
		_, hasThought := d["thought"]
		_, hasResponse := d["response"]
		_, hasContent := d["content"]
		_, hasCode := d["code"]
		_, hasErr := d["error"]
		if !hasThought && !hasResponse && !hasContent && (hasCode || hasErr) {
			code, message := v3ErrorOf(d, data)
			p.doneSent = true
			*out = append(*out, soloFrame("error", map[string]any{"code": code, "message": message}))
			return
		}
		fallthrough
	default:
		p.dispatchText(typ, d, out)
	}
}

func (p *v3Parser) dispatchText(typ string, d map[string]any, out *[]string) {
	switch typ {
	case "", "thought", "output", "message", "content", "delta":
		var text string
		if typ == "thought" {
			text = firstV3String(d, "thought", "response", "content")
		} else {
			text = firstV3String(d, "response", "content", "delta", "thought")
		}
		reasoning := v3String(d, "reasoning_content")
		if text != "" || reasoning != "" {
			payload := map[string]any{}
			if text != "" {
				payload["response"] = text
			}
			if reasoning != "" {
				payload["reasoning_content"] = reasoning
			}
			*out = append(*out, soloFrame("output", payload))
		}
	}
}

func firstV3String(d map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := d[k].(string); ok {
			return s
		}
	}
	return ""
}

func v3FirstTrimmedString(d map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := d[k].(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				return t
			}
		}
	}
	return ""
}

func (p *v3Parser) collectCall(d map[string]any) {
	id := v3FirstTrimmedString(d, "toolcall_id", "tool_call_id", "toolCallId", "id")
	name := v3FirstTrimmedString(d, "tool_name", "name")
	args, hasArgs := d["arguments"]
	if !hasArgs {
		args, hasArgs = d["args"]
	}

	var index int
	if id != "" {
		key := "id:" + id
		if existing, ok := p.callIndex[key]; ok {
			index = existing
		} else {
			index = -1
			for i, call := range p.calls {
				if call.id == "" && (call.name == name || name == "") {
					index = i
					p.calls[i].id = id
					if p.calls[i].name == "" && name != "" {
						p.calls[i].name = name
					}
					p.callIndex[key] = i
					break
				}
			}
			if index < 0 {
				p.calls = append(p.calls, v3Call{id: id, name: name})
				index = len(p.calls) - 1
				p.callIndex[key] = index
			}
		}
	} else {
		key := "name:" + name
		if existing, ok := p.callIndex[key]; ok {
			index = existing
		} else {
			p.calls = append(p.calls, v3Call{name: name})
			index = len(p.calls) - 1
			p.callIndex[key] = index
		}
	}

	call := &p.calls[index]
	if call.name == "" && name != "" {
		call.name = name
	}
	if hasArgs && args != nil {
		call.pieces = append(call.pieces, args)
	}
}

func (p *v3Parser) flushToolCalls() []string {
	if len(p.calls) == 0 {
		return nil
	}
	calls := p.calls
	p.calls = nil
	p.callIndex = map[string]int{}
	var rendered []any
	for _, call := range calls {
		if one, ok := p.renderCall(call); ok {
			rendered = append(rendered, one)
		}
	}
	if len(rendered) == 0 {
		return nil
	}
	return []string{soloFrame("output", map[string]any{"tool_calls": rendered})}
}

func (p *v3Parser) renderCall(call v3Call) (map[string]any, bool) {
	var sb strings.Builder
	for _, piece := range call.pieces {
		if s, ok := piece.(string); ok {
			sb.WriteString(s)
		} else {
			sb.WriteString(marshalV3JSON(piece))
		}
	}
	wholeTrimmed := strings.TrimSpace(sb.String())

	var name string
	var args map[string]any
	parsed, parsedOK := decodeV3Object(wholeTrimmed)
	if wholeTrimmed != "" && parsedOK {
		name, args = p.unwrapCall(call.name, parsed)
	} else if isV3KeyByKeyPieces(call.pieces) {
		name, args = p.unwrapCall(call.name, mergeV3Args(call.pieces))
	} else {
		if strings.TrimSpace(call.name) == "" {
			return nil, false
		}
		name = strings.TrimSpace(call.name)
		args = map[string]any{"arguments": wholeTrimmed}
	}

	name = p.declaredName(name)
	if strings.TrimSpace(name) == "" || strings.HasPrefix(name, v3ToolSlotPrefix) {
		return nil, false
	}
	id := call.id
	if strings.TrimSpace(id) == "" {
		p.toolIDSeq++
		id = fmt.Sprintf("call_v3_%d", p.toolIDSeq)
	}
	arguments := marshalV3JSON(args)
	if arguments == "" {
		arguments = "{}"
	}
	return map[string]any{
		"id":   id,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": arguments,
		},
	}, true
}

func (p *v3Parser) stripClientPrefix(name string) string {
	if !p.declared[name] {
		if rest, ok := strings.CutPrefix(name, "client_"); ok && p.declared[rest] {
			return rest
		}
	}
	return name
}

func (p *v3Parser) unwrapCall(name string, args map[string]any) (string, map[string]any) {
	name = strings.TrimSpace(name)
	if name != "run_mcp" {
		return p.stripClientPrefix(name), args
	}
	inner := ""
	if s, ok := args["tool_name"].(string); ok {
		inner = s
	} else if s, ok := args["name"].(string); ok {
		inner = s
	}
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return name, args
	}
	inner = p.stripClientPrefix(inner)

	innerVal, hasInner := args["args"]
	if !hasInner {
		innerVal, hasInner = args["arguments"]
	}
	var innerMap map[string]any
	if hasInner {
		if text, ok := innerVal.(string); ok {
			if parsed, ok := decodeV3Any(text); ok {
				innerMap, _ = parsed.(map[string]any)
			} else {
				innerMap = map[string]any{"arguments": text}
			}
		} else {
			innerMap, _ = innerVal.(map[string]any)
		}
	}
	if innerMap == nil {
		innerMap = map[string]any{}
	}
	return inner, innerMap
}

func (p *v3Parser) declaredName(name string) string {
	if len(p.declared) == 0 || p.declared[name] {
		return name
	}
	plain := func(text string) string {
		var b strings.Builder
		for i := 0; i < len(text); i++ {
			c := text[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				b.WriteByte(c)
			}
		}
		return b.String()
	}
	target := plain(name)
	for _, candidate := range p.declaredList {
		if plain(candidate) == target {
			return candidate
		}
	}
	return name
}

func codeInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		i, err := v.Int64()
		return i, err == nil
	case float64:
		i, ok := maxTokensInt64(v)
		return i, ok
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return i, err == nil
	}
	return 0, false
}

func v3ErrorOf(d map[string]any, raw string) (int64, string) {
	errVal := d["error"]
	errMap, _ := errVal.(map[string]any)
	message := raw
	for _, cand := range []any{d["message"], d["msg"], func() any {
		if errMap != nil {
			return errMap["message"]
		}
		return nil
	}(), errVal} {
		if s, ok := cand.(string); ok {
			message = s
			break
		}
	}
	codeVal := d["code"]
	if _, ok := d["code"]; !ok && errMap != nil {
		codeVal = errMap["code"]
	}
	code := int64(0)
	if c, ok := codeInt64(codeVal); ok {
		code = c
	}
	return code, message
}

func normalizeV3Finish(d map[string]any) string {
	raw := "stop"
	if v, ok := d["finish_reason"].(string); ok {
		raw = v
	} else if v, ok := d["stop_reason"].(string); ok {
		raw = v
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "stop", "end_turn", "stop_sequence":
		return "stop"
	case "tool_use", "tool_calls", "function_call":
		return "tool_calls"
	case "length", "max_tokens", "max_output_tokens":
		return "length"
	case "content_filter", "refusal":
		return "content_filter"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func asV3U64(v any) (uint64, bool) {
	switch n := v.(type) {
	case json.Number:
		u, err := strconv.ParseUint(string(n), 10, 64)
		return u, err == nil
	case float64:
		if n >= 0 && n == float64(uint64(n)) {
			return uint64(n), true
		}
	}
	return 0, false
}

func normalizeV3Usage(d map[string]any) map[string]any {
	usage := d
	if u, ok := d["usage"].(map[string]any); ok {
		usage = u
	}
	num := func(keys ...string) uint64 {
		for _, k := range keys {
			if u, ok := asV3U64(usage[k]); ok {
				return u
			}
		}
		return 0
	}
	prompt := num("prompt_tokens", "input_tokens")
	completion := num("completion_tokens", "output_tokens")
	cacheRead := num("cache_read_input_tokens", "cached_tokens", "prompt_cache_hit_tokens")
	if details, ok := usage["prompt_tokens_details"].(map[string]any); ok {
		if u, ok := asV3U64(details["cached_tokens"]); ok && u > cacheRead {
			cacheRead = u
		}
	}
	cacheCreation := num("cache_creation_input_tokens", "cache_write_input_tokens")
	reasoning := num("reasoning_tokens")
	if details, ok := usage["completion_tokens_details"].(map[string]any); ok {
		if u, ok := asV3U64(details["reasoning_tokens"]); ok && u > reasoning {
			reasoning = u
		}
	}
	total := num("total_tokens")
	if prompt+completion > total {
		total = prompt + completion
	}
	if prompt == 0 && completion == 0 && total == 0 && cacheRead == 0 && cacheCreation == 0 {
		return nil
	}
	out := make(map[string]any, len(usage)+5)
	for k, v := range usage {
		out[k] = v
	}
	out["prompt_tokens"] = prompt
	out["completion_tokens"] = completion
	out["total_tokens"] = total
	if cacheRead > 0 {
		out["cache_read_input_tokens"] = cacheRead
	}
	if cacheCreation > 0 {
		out["cache_creation_input_tokens"] = cacheCreation
	}
	if reasoning > 0 {
		out["reasoning_tokens"] = reasoning
	}
	return out
}

func isV3KeyByKeyPieces(pieces []any) bool {
	if len(pieces) < 2 {
		return false
	}
	startsObject := false
	for _, piece := range pieces[1:] {
		switch v := piece.(type) {
		case map[string]any:
			startsObject = true
		case string:
			if strings.HasPrefix(strings.TrimLeft(v, " \t\r\n"), "{") {
				startsObject = true
			}
		}
		if startsObject {
			break
		}
	}
	if startsObject {
		return true
	}
	for _, piece := range pieces {
		switch v := piece.(type) {
		case map[string]any:
			continue
		case string:
			if _, ok := decodeV3Object(v); !ok {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func mergeV3Args(pieces []any) map[string]any {
	type keyState struct {
		key  string
		text string
		raw  any
	}
	states := make([]keyState, 0)
	stateIndex := map[string]int{}
	for _, piece := range pieces {
		var object map[string]any
		switch v := piece.(type) {
		case map[string]any:
			object = v
		case string:
			object, _ = decodeV3Object(v)
		}
		if object == nil {
			continue
		}
		// 按 key 排序遍历，保证 Go map 迭代顺序不影响同片内行为。
		keys := make([]string, 0, len(object))
		for k := range object {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value := object[key]
			idx, seen := stateIndex[key]
			if !seen {
				states = append(states, keyState{key: key})
				idx = len(states) - 1
				stateIndex[key] = idx
			}
			st := &states[idx]
			if text, ok := value.(string); ok {
				if text == "" {
					continue
				}
				if st.text != "" && strings.HasPrefix(text, st.text) {
					st.text = text
				} else {
					st.text += text
				}
			} else {
				st.raw = value
			}
		}
	}
	out := make(map[string]any, len(states))
	for _, st := range states {
		if st.text != "" {
			out[st.key] = st.text
		} else {
			out[st.key] = st.raw
		}
	}
	return out
}
