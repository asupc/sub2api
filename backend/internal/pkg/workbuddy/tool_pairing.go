// tool_pairing.go 出站请求体的工具配对修复：拆条合并（merge）→ 结果归批（repack）
// → 孤儿清理（cleanup），顺序与 hub build_upstream_body 一致（先合并拆条让 repack
// 看到完整批次，最后才对称裁剪孤儿）。
//
// 移植来源：
//   - workbuddy2api-panel internal/upstream/tool_pairing.go 的 cleanupOrphanToolCalls
//     （2026-10-14，含空 function.name 否决分支）；
//   - workbuddy2api-hub wb_proxy.py 的 merge_adjacent_tool_calls /
//     repack_tool_result_blocks（2026-10-29 全面对照移植；repack 含 #420 修复——
//     插在 tool_calls 与结果之间/结果中间的消息移到整批结果之后，不再直接放弃重排）。
//
// 背景：OpenAI 兼容协议要求带 tool_calls 的 assistant 消息，其每一个 tool_call id
// 都必须有对应的一条 role:tool 结果消息；反之 role:tool 消息也必须有对应的前置
// tool_call。缺任一侧，WorkBuddy 上游都会以 HTTP 400 拒绝整个请求。
//
// 工具执行失败时（参数非法、超时、工具不存在……）客户端会把 assistant 的 tool_calls
// 持久化进会话历史，却写不回结果消息。这条坏历史随后被每次请求原样重放——上游对之后
// 每一条用户消息都返回 400，整条会话报废。网关是最后一道防线：发出请求前剔除无法配对
// 的条目让会话自愈，宁可丢一轮工具上下文，也好过整条会话死亡。
//
// 另一条致命形态（线上 11133）：上游流式响应在工具调用 name 分片到达前异常结束时，
// 聚合器按占位符产出 name:"" 的条目，客户端把它写进会话历史；下一轮原样转发，
// 上游判 400 {"code":11133,"extError":{"code":"model_param_invalid"}}
// （tool_calls[i].function.name must be a non-empty string），且**带不带配对结果
// 都会拒**——整条会话从此每轮 503，只能手动清空历史。
package workbuddy

import "strings"

// CleanupOrphanToolCalls 在倒置修复与归批后，按最近的 assistant 批次对称裁剪没有配对
// 的调用和结果，并移除显式空白 function.name 的调用。每次调用只保留第一条结果；
// 后续批次复用 call_0 不影响本批。没有修改时返回原 slice。
func CleanupOrphanToolCalls(messages []any) ([]any, bool) {
	type callKey struct {
		batch int
		id    string
	}
	// 按批次记第一条结果的位置。索引 +1 区分尚无结果和位于开头的消息。
	results := make(map[callKey]int)
	batch := -1
	hasTraffic := false
	for i, raw := range messages {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch msg["role"] {
		case "assistant":
			batch = i
			if !hasTraffic {
				hasTraffic = len(declaredToolCallIDs(msg)) != 0
			}
		case "tool":
			id, _ := msg["tool_call_id"].(string)
			if id == "" {
				continue
			}
			hasTraffic = true
			key := callKey{batch, id}
			if results[key] == 0 {
				results[key] = i + 1
			}
		}
	}
	if !hasTraffic {
		return messages, false
	}

	keepResults := make(map[int]bool, len(results))
	changed := false
	for i, raw := range messages {
		msg, ok := raw.(map[string]any)
		if !ok || msg["role"] != "assistant" {
			continue
		}
		calls, _ := msg["tool_calls"].([]any)
		if len(calls) == 0 {
			continue
		}
		kept := make([]any, 0, len(calls))
		for _, rawCall := range calls {
			call, ok := rawCall.(map[string]any)
			if !ok || toolCallNameEmpty(call) {
				continue
			}
			id, _ := call["id"].(string)
			if result := results[callKey{i, id}]; result != 0 && !keepResults[result] {
				keepResults[result] = true
				kept = append(kept, call)
			}
		}
		if len(kept) == len(calls) {
			continue
		}
		changed = true
		if len(kept) == 0 {
			delete(msg, "tool_calls")
		} else {
			msg["tool_calls"] = kept
		}
	}

	kept := make([]any, 0, len(messages))
	for i, raw := range messages {
		if msg, ok := raw.(map[string]any); ok && msg["role"] == "tool" && !keepResults[i+1] {
			changed = true
			continue
		}
		kept = append(kept, raw)
	}
	if !changed {
		return messages, false
	}
	return kept, true
}

// reorderEarlyToolResults 把「早于其 tool_call」出现的 role:tool 结果移到对应
// assistant(tool_calls) 之后（panel 27b7458 / 11148）。OpenAI 兼容协议按位置
// 配对：tool 结果必须在声明它的 assistant 之后。Codex 经 cc-switch 类代理转发
// /v1/responses 时，input 里 function_call_output 可能排在 function_call 之前，
// 上游判 11148 tool_call_sequence_broken 顶死整条会话。
//
// 只调顺序、不改内容；同批结果保持原相对顺序。
//
// panel e14a3d0：按「最近的未应答声明」配对，而不是一律挂到最后一次声明。网关
// 自己就会产出跨轮重复的 id（上游流缺 id 时按轮内下标补 call_0），客户端存进历史
// 再发回来时同一会话每轮都有 call_0——顺序本来正确的历史会被整段挪到第二轮之后，
// 第一轮调用落空，正好造成该步要消除的 11148。
func reorderEarlyToolResults(messages []any) ([]any, bool) {
	if len(messages) < 2 {
		return messages, false
	}
	// 每个 id 的全部声明下标（正序遍历 → 升序）。
	decls := map[string][]int{}
	for i, raw := range messages {
		for _, id := range declaredToolCallIDs(raw) {
			decls[id] = append(decls[id], i)
		}
	}
	if len(decls) == 0 {
		return messages, false
	}
	type earlyBatch struct {
		ids     map[string]bool
		results []any
	}
	open := map[string]bool{} // 尚未得到结果的已声明调用
	answered := map[string]bool{}
	group := map[int]*earlyBatch{} // 声明下标 → 归它的早到结果（原相对顺序）
	early := make([]bool, len(messages))
	anyEarly := false
	for i, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch m["role"] {
		case "user":
			// 真正的新用户轮次后，允许同 ID 的下一轮结果先于声明出现。
			clear(answered)
		case "assistant":
			batch := group[i]
			for _, id := range declaredToolCallIDs(m) {
				if batch != nil && batch.ids[id] {
					delete(open, id)
					answered[id] = true
				} else {
					open[id] = true
					delete(answered, id)
				}
			}
		case "tool":
			id, _ := m["tool_call_id"].(string)
			if id == "" {
				continue
			}
			if open[id] {
				delete(open, id) // 顺序本来正确：原地配对，零改动
				answered[id] = true
				continue
			}
			if answered[id] {
				continue // 本轮重复结果留给清理，不挪给下一个复用 ID 的调用。
			}
			for _, j := range decls[id] {
				if j > i {
					early[i] = true
					anyEarly = true
					batch := group[j]
					if batch == nil {
						batch = &earlyBatch{ids: make(map[string]bool)}
						group[j] = batch
					}
					if !batch.ids[id] {
						batch.ids[id] = true
						batch.results = append(batch.results, raw)
					}
					answered[id] = true
					break
				}
			}
		}
	}
	if !anyEarly {
		return messages, false
	}

	out := make([]any, 0, len(messages))
	for i, raw := range messages {
		if early[i] {
			continue // 早到的结果不在此处落地
		}
		out = append(out, raw)
		// 早到的结果在原历史里先出现，后续去重必须优先保留它。
		if batch := group[i]; batch != nil {
			out = append(out, batch.results...)
		}
	}
	return out, true
}

// declaredToolCallIDs 返回一条 assistant 消息 tool_calls 里的非空 id（其他消息为 nil）。
func declaredToolCallIDs(raw any) []string {
	m, ok := raw.(map[string]any)
	if !ok || m["role"] != "assistant" {
		return nil
	}
	tcs, _ := m["tool_calls"].([]any)
	var ids []string
	for _, tci := range tcs {
		if tc, ok := tci.(map[string]any); ok {
			if id, _ := tc["id"].(string); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// 修复链入口：按 panel 顺序调用重排/合并/归批/清理，返回是否发生任何改动。
// reorderEarly 必须排最前：倒置未修时 repack 会把早到的 tool 当普通消息直通，
// cleanup 又判配对完整，倒置会一路带上去。
func RepairToolPairing(messages []any) ([]any, bool) {
	changedAny := false
	if out, ch := reorderEarlyToolResults(messages); ch {
		messages, changedAny = out, true
	}
	if out, ch := MergeAdjacentToolCalls(messages); ch {
		messages, changedAny = out, true
	}
	if out, ch := RepackToolResultBlocks(messages); ch {
		messages, changedAny = out, true
	}
	if out, ch := CleanupOrphanToolCalls(messages); ch {
		messages, changedAny = out, true
	}
	return messages, changedAny
}

// emptyMessageContent 判定 assistant 消息的 content 是否「无内容」。
// None / "" / [] 三种空形态都算：客户端对空内容的输出形态不一致，
// 拆条批次必须对任一形态都合并（漏掉 [] 正是最初的 11148 案例）。
func emptyMessageContent(v any) bool {
	switch c := v.(type) {
	case nil:
		return true
	case string:
		return c == ""
	case []any:
		return len(c) == 0
	}
	return false
}

// mergeReasoningContent 把 src 的 reasoning_content 折进 dst（两者都有时换行连接）。
// DeepSeek 多轮思考要求 reasoning_content 回传，合并消息时不能丢。
func mergeReasoningContent(dst, src map[string]any) {
	rc, _ := src["reasoning_content"].(string)
	if rc == "" {
		return
	}
	if prev, _ := dst["reasoning_content"].(string); prev != "" {
		dst["reasoning_content"] = prev + "\n" + rc
	} else {
		dst["reasoning_content"] = rc
	}
}

// MergeAdjacentToolCalls 把相邻的 assistant tool_calls 消息合并回一条。
//
// 部分 OpenAI 兼容 Agent 客户端把一个并行批次重放成多条相邻 assistant 消息、
// 每条只带一个 tool_call。DeepSeek 系上游对这种形态返回 400 code 11148
// （tool_call_sequence_broken）并报废会话（重试永远重放同一份历史，换号无用）。
// 合并声明即可恢复上游接受的形态。条件严格、不发明语义：
//   - 必须相邻；
//   - 前条必须是带 tool_calls 的 assistant；有明确收尾或重复调用 ID 时不并批；
//   - 后条也带调用时，空正文照旧合并，非空正文仅在两侧内容可无损拼接时合并。
//
// 纯字符串 content 的 assistant 仍可折进前面无 content 的 tool_calls assistant。
// 所有形态都保留 reasoning_content（DeepSeek 多轮思考要求回传）。
func MergeAdjacentToolCalls(messages []any) ([]any, bool) {
	if len(messages) < 2 {
		return messages, false
	}
	out := make([]any, 0, len(messages))
	changed := false
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			out = append(out, m)
			continue
		}
		if role, _ := msg["role"].(string); role != "assistant" || len(out) == 0 {
			out = append(out, m)
			continue
		}
		prev, ok := out[len(out)-1].(map[string]any)
		if !ok {
			out = append(out, m)
			continue
		}
		if prole, _ := prev["role"].(string); prole != "assistant" {
			out = append(out, m)
			continue
		}
		prevCalls, prevHasCalls := prev["tool_calls"].([]any)
		tcs, hasCalls := msg["tool_calls"].([]any)
		prevPhase, _ := prev["phase"].(string)
		phase, _ := msg["phase"].(string)
		if strings.EqualFold(strings.TrimSpace(prevPhase), "final_answer") || strings.EqualFold(strings.TrimSpace(phase), "final_answer") {
			out = append(out, m)
			continue
		}
		if hasCalls && len(tcs) > 0 && prevHasCalls && len(prevCalls) > 0 && !toolBatchesShareID(prev, msg) {
			prevContent, nextContent := prev["content"], msg["content"]
			prevText, prevIsText := prevContent.(string)
			nextText, nextIsText := nextContent.(string)
			prevParts, prevIsParts := prevContent.([]any)
			nextParts, nextIsParts := nextContent.([]any)
			switch {
			case emptyMessageContent(nextContent):
				// 前条内容不变，包括非空结构化 parts。
			case emptyMessageContent(prevContent):
				prev["content"] = nextContent
			case prevIsText && nextIsText:
				prev["content"] = prevText + nextText
			case prevIsParts && nextIsParts:
				prev["content"] = append(append([]any{}, prevParts...), nextParts...)
			case prevIsText && nextIsParts:
				prev["content"] = append([]any{map[string]any{"type": "text", "text": prevText}}, nextParts...)
			case prevIsParts && nextIsText:
				prev["content"] = append(append([]any{}, prevParts...), map[string]any{"type": "text", "text": nextText})
			default:
				out = append(out, m)
				continue
			}
			prev["tool_calls"] = append(append([]any{}, prevCalls...), tcs...)
			mergeReasoningContent(prev, msg)
			changed = true
			continue
		}
		// 形态 2：本条无 tool_calls、纯字符串 content → 折进前面无 content 的 tool_calls 条。
		if _, has := msg["tool_calls"]; !has {
			if content, isStr := msg["content"].(string); isStr && content != "" &&
				prevHasCalls && len(prevCalls) > 0 && emptyMessageContent(prev["content"]) {
				prev["content"] = content
				mergeReasoningContent(prev, msg)
				changed = true
				continue
			}
		}
		out = append(out, m)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

func toolBatchesShareID(a, b map[string]any) bool {
	ids := make(map[string]bool)
	for _, id := range declaredToolCallIDs(a) {
		ids[id] = true
	}
	for _, id := range declaredToolCallIDs(b) {
		if ids[id] {
			return true
		}
	}
	return false
}

// RepackToolResultBlocks 保证 tool_calls 批次与其结果相邻。
//
// 上游要求 role:tool 结果紧跟发起调用的 assistant 消息、中间不能插任何消息。
// Codex 的 image_resize_notice（developer 消息）会插在 tool 输出之后、并行调用时
// 落在两条结果之间，配对读作断裂，上游拒整条请求（11148）并报废会话。本函数
// 只重排：结果不变、相对顺序不变，「插队」消息（含结果之前的第一条）统一移到
// 整批结果之后（#420 修复：此前遇到 tool_calls 与首条结果之间的插入消息会直接
// 放弃重排，配对依旧断裂）。
func RepackToolResultBlocks(messages []any) ([]any, bool) {
	if len(messages) < 3 {
		return messages, false
	}
	out := make([]any, 0, len(messages))
	changed := false
	i := 0
	for i < len(messages) {
		m := messages[i]
		msg, ok := m.(map[string]any)
		if !ok {
			out = append(out, m)
			i++
			continue
		}
		if role, _ := msg["role"].(string); role != "assistant" {
			out = append(out, m)
			i++
			continue
		}
		calls, ok := msg["tool_calls"].([]any)
		if !ok || len(calls) == 0 {
			out = append(out, m)
			i++
			continue
		}
		want := map[string]bool{}
		for _, tci := range calls {
			if tc, ok := tci.(map[string]any); ok {
				if id, ok := tc["id"].(string); ok && id != "" {
					want[id] = true
				}
			}
		}
		out = append(out, m)
		i++
		// 收集紧跟的结果与插队消息：tool 且 id 属本批 → 结果；其余按边界规则处理。
		// panel 5cb9471（B6）边界：只在两种情况 break——
		//   ① 遇到带 tool_calls 的 assistant（下一组组头，不能被当插入物吞掉）；
		//   ② 本批尚未收到任何结果（len(results)==0）时遇到 user（轮次边界，跨轮复用
		//      tool_call_id 时防止误吸下一轮结果）。
		// 普通无 tool_calls 的 assistant 与 system/developer 一样记入 between 后移；
		// 若本批最终一条结果也没收到，between 原样落在原位、changed 不变，交 cleanup 处理。
		var results, between []any
	inner:
		for i < len(messages) {
			mm, ok := messages[i].(map[string]any)
			if !ok {
				break
			}
			role, _ := mm["role"].(string)
			if role == "tool" {
				id, _ := mm["tool_call_id"].(string)
				if want[id] {
					results = append(results, mm)
					changed = changed || len(between) > 0
				} else {
					// 无关结果不遮挡本批的后续结果；归批后再清理。
					between = append(between, mm)
				}
				i++
				continue
			}
			if role == "assistant" {
				if next, _ := mm["tool_calls"].([]any); len(next) > 0 {
					break inner
				}
			}
			if len(results) == 0 && role == "user" {
				break inner
			}
			between = append(between, mm)
			i++
		}
		out = append(out, results...)
		out = append(out, between...)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// toolCallNameEmpty 判断 assistant.tool_calls[] 单项的 function.name 是否为空。
// 仅当 function 对象存在、name 字段存在且为空白字符串时判真；
// function / name 字段缺失时判假——历史报文里存在不带 function 的占位条目，
// 上游不会因此拒参，这里不扩大打击面。
func toolCallNameEmpty(tc map[string]any) bool {
	fn, ok := tc["function"].(map[string]any)
	if !ok {
		return false
	}
	name, ok := fn["name"].(string)
	if !ok {
		return false
	}
	return strings.TrimSpace(name) == ""
}
