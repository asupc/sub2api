//go:build unit

package trae

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestTraeToolSchemaErrorStopsConversionAndPreservesUsage(t *testing.T) {
	input := "event: token_usage\ndata: {\"prompt_tokens\":11,\"completion_tokens\":2}\n\n" +
		"event: error\ndata: {\"code\":\"4027\",\"message\":\"rate limit token expired\"}\n\n" +
		"event: done\ndata: {}\n\n"
	var lines []string
	outcome := StreamConvert(strings.NewReader(input), "id", "m", func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if !outcome.Error.IsToolSchemaRejection() || outcome.Usage.Prompt != 11 || outcome.SawDone || len(lines) != 0 {
		t.Fatalf("stream = %+v; lines=%q", outcome, lines)
	}
	agg, err, usage := Aggregate(strings.NewReader(input), "id", "m")
	if !err.IsToolSchemaRejection() || agg != nil || usage.Prompt != 11 {
		t.Fatalf("aggregate=%v error=%v usage=%+v", agg, err, usage)
	}
	_, err, _ = Aggregate(iotestTraeBrokenReader{}, "id", "m")
	if !errors.Is(err, io.ErrUnexpectedEOF) || err.IsToolSchemaRejection() {
		t.Fatalf("a broken transport is not a tool schema rejection: %v", err)
	}
}

type iotestTraeBrokenReader struct{}

func (iotestTraeBrokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestParserHandlesChunkSplitAcrossEventBoundaries(t *testing.T) {
	parser := &SoloParser{}
	first := parser.Feed([]byte("id:1\nevent:output\ndata:{\"response\":\"he"))
	if len(first) != 0 {
		t.Fatal("半截事件不该产出")
	}
	second := parser.Feed([]byte("llo\"}\n\n"))
	if len(second) != 1 {
		t.Fatalf("got %d events", len(second))
	}
	if second[0].Event != "output" || second[0].Response != "hello" {
		t.Errorf("event = %+v", second[0])
	}
}

func TestParserKeepsMultibyteIntactAcrossChunks(t *testing.T) {
	parser := &SoloParser{}
	payload := `{"response":"你好"}`
	// 在「你」的 UTF-8 中间切开（网络分片不顾字符边界）。
	split := strings.Index(payload, "你") + 1
	head := append([]byte("event:output\ndata:"), payload[:split]...)
	if events := parser.Feed(head); len(events) != 0 {
		t.Fatal("半截事件不该产出")
	}
	tail := append([]byte(payload[split:]), []byte("\n\n")...)
	events := parser.Feed(tail)
	if len(events) != 1 || events[0].Response != "你好" {
		t.Fatalf("多字节被截断: %+v", events)
	}
}

func TestParserFinishFlushesUnterminatedEvent(t *testing.T) {
	parser := &SoloParser{}
	parser.Feed([]byte("event:output\ndata:{\"response\":\"tail\"}"))
	flushed := parser.Finish()
	if len(flushed) != 1 || flushed[0].Response != "tail" {
		t.Fatalf("flushed = %+v", flushed)
	}
}

func TestParseSoloEventReadsEveryDocumentedEvent(t *testing.T) {
	output := ParseSoloEvent("output", `{"response":"a","reasoning_content":"r","tool_calls":[{"function_call":{"name":"f"}}]}`)
	if output.Response != "a" || output.Reasoning != "r" || len(output.ToolCalls) == 0 {
		t.Errorf("output = %+v", output)
	}

	usage := ParseSoloEvent("token_usage", `{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"reasoning_tokens":1}`)
	want := TokenUsage{Prompt: 10, Completion: 2, Total: 12, Reasoning: 1}
	if usage.Usage == nil || *usage.Usage != want {
		t.Errorf("usage = %+v, want %+v", usage.Usage, want)
	}

	done := ParseSoloEvent("done", `{"finish_reason":"length"}`)
	if done.FinishReason != "length" {
		t.Errorf("finish_reason = %s", done.FinishReason)
	}

	turn := ParseSoloEvent("turn_completion", "{}")
	if turn.FinishReason != "stop" {
		t.Error("turn_completion 应为 stop")
	}

	errEvent := ParseSoloEvent("error", `{"code":1005,"message":"plan limit"}`)
	if errEvent.ErrorCode == nil || *errEvent.ErrorCode != 1005 || errEvent.ErrorMessage != "plan limit" {
		t.Errorf("error = %+v", errEvent)
	}
}

func TestParseSoloEventToleratesMalformedPayloads(t *testing.T) {
	if ParseSoloEvent("output", "not json").Response != "" {
		t.Error("非 JSON data 应保持零值")
	}
	if ParseSoloEvent("output", "[1,2]").Response != "" {
		t.Error("非对象 data 应保持零值")
	}
	// thought 事件的正文在 thought 字段。
	if ParseSoloEvent("thought", `{"thought":"t"}`).Response != "t" {
		t.Error("thought 正文读取失败")
	}
}

func TestTokenUsageFillsTotalAndMeaningfulness(t *testing.T) {
	partial := TokenUsageFromValue(map[string]any{"prompt_tokens": 3.0, "completion_tokens": 4.0})
	if partial.Total != 7 {
		t.Errorf("total 应补齐为 7, got %d", partial.Total)
	}
	if !partial.IsMeaningful() {
		t.Error("非全 0 应为 meaningful")
	}
	if (TokenUsage{}).IsMeaningful() {
		t.Error("全 0 不应 meaningful")
	}

	openai := TokenUsage{Prompt: 1, Completion: 2, Total: 3}.ToOpenAI()
	if openai["prompt_tokens"] != uint64(1) || openai["total_tokens"] != uint64(3) {
		t.Errorf("openai usage = %v", openai)
	}
	if _, exists := openai["reasoning_tokens"]; exists {
		t.Error("reasoning_tokens 不是 OpenAI 标准字段，不外发")
	}
}

func TestConvertToolCallsStripsPrivateFields(t *testing.T) {
	converted := ConvertToolCalls(json.RawMessage(`[
		{"id": "1", "function_call": {"name": "f", "arguments": "{}", "namespace": "x", "partial_arguments": "y"}}
	]`))
	if len(converted) != 1 {
		t.Fatalf("got %d 条", len(converted))
	}
	call := converted[0].(map[string]any)
	function := call["function"].(map[string]any)
	if function["name"] != "f" {
		t.Errorf("name = %v", function["name"])
	}
	if _, exists := function["namespace"]; exists {
		t.Error("namespace 必须剔除")
	}
	if _, exists := function["partial_arguments"]; exists {
		t.Error("partial_arguments 必须剔除")
	}
	if _, exists := call["function_call"]; exists {
		t.Error("不得保留 function_call 键")
	}
}

func TestChunkLineOmitsEmptyFinishReasonAndZeroUsage(t *testing.T) {
	parse := func(line string) map[string]any {
		t.Helper()
		trimmed := strings.TrimSuffix(strings.TrimPrefix(line, "data: "), "\n\n")
		var parsed map[string]any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			t.Fatal(err)
		}
		return parsed
	}

	plain := parse(ChunkLine("id", "m", map[string]any{"content": "x"}, "", nil))
	if plain["object"] != "chat.completion.chunk" || plain["model"] != "m" {
		t.Errorf("chunk 形状漂了: %v", plain)
	}
	choice := plain["choices"].([]any)[0].(map[string]any)
	if _, exists := choice["finish_reason"]; exists {
		t.Error("空 finish_reason 不应外发")
	}
	if _, exists := plain["usage"]; exists {
		t.Error("无 usage 不应外发")
	}

	// 全 0 的 usage 不应外发（否则客户端会显示 0 token）。
	withZero := parse(ChunkLine("id", "m", map[string]any{}, "stop", &TokenUsage{}))
	if _, exists := withZero["usage"]; exists {
		t.Error("全 0 usage 不应外发")
	}
	if withZero["choices"].([]any)[0].(map[string]any)["finish_reason"] != "stop" {
		t.Error("finish_reason 丢失")
	}

	withUsage := parse(ChunkLine("id", "m", map[string]any{}, "stop", &TokenUsage{Prompt: 1, Completion: 2, Total: 3}))
	if withUsage["usage"].(map[string]any)["total_tokens"] != float64(3) {
		t.Errorf("usage = %v", withUsage["usage"])
	}
}

func TestStreamConvertEmitsChunksThenDone(t *testing.T) {
	raw := "id:1\nevent:output\ndata:{\"response\":\"he\"}\n\n" +
		"id:2\nevent:output\ndata:{\"response\":\"llo\"}\n\n" +
		"id:3\nevent:token_usage\ndata:{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}\n\n" +
		"id:4\nevent:done\ndata:{\"finish_reason\":\"stop\"}\n\n"

	var lines []string
	outcome := StreamConvert(strings.NewReader(raw), "chatcmpl-1", "glm-5.3", func(line string) error {
		lines = append(lines, line)
		return nil
	})

	if len(lines) != 4 {
		t.Fatalf("got %d 行, want 4（两个正文 chunk + 结束 chunk + [DONE]）: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], `"content":"he"`) {
		t.Errorf("lines[0] = %s", lines[0])
	}
	if !strings.Contains(lines[1], `"content":"llo"`) {
		t.Errorf("lines[1] = %s", lines[1])
	}
	if !strings.Contains(lines[2], `"finish_reason":"stop"`) {
		t.Errorf("lines[2] = %s", lines[2])
	}
	// usage 应挂在最后一个 chunk 上。
	if !strings.Contains(lines[2], `"total_tokens":7`) {
		t.Errorf("usage 未挂上: %s", lines[2])
	}
	if lines[3] != "data: [DONE]\n\n" {
		t.Errorf("lines[3] = %q", lines[3])
	}
	if !outcome.SawDone || outcome.Usage.Total != 7 || outcome.Error != nil {
		t.Errorf("outcome = %+v", outcome)
	}
}

func TestStreamConvertForwardsErrorThenDone(t *testing.T) {
	raw := "id:1\nevent:error\ndata:{\"code\":1005,\"message\":\"plan limit\"}\n\n"
	var lines []string
	outcome := StreamConvert(strings.NewReader(raw), "chatcmpl-2", "m", func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if len(lines) != 2 {
		t.Fatalf("got %d 行, want 2（error chunk + [DONE]）", len(lines))
	}
	if !strings.Contains(lines[0], `"code":1005`) {
		t.Errorf("lines[0] = %s", lines[0])
	}
	if lines[1] != "data: [DONE]\n\n" {
		t.Errorf("lines[1] = %q", lines[1])
	}
	if outcome.Error == nil || outcome.Error.Code != 1005 || outcome.Error.Message != "plan limit" {
		t.Errorf("outcome.Error = %+v", outcome.Error)
	}
	if !outcome.SawDone {
		t.Error("error 后必须 SawDone")
	}
}

// TestStreamConvertAlwaysSendsDone 上游中途断流（无 done 事件）也必须补发 [DONE]，
// 绝不悬挂连接。
func TestStreamConvertAlwaysSendsDone(t *testing.T) {
	raw := "id:1\nevent:output\ndata:{\"response\":\"partial\"}\n\n"
	var lines []string
	outcome := StreamConvert(strings.NewReader(raw), "chatcmpl-3", "m", func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if len(lines) != 3 {
		t.Fatalf("got %d 行, want 3（正文 + 截断错误帧 + [DONE]）: %v", len(lines), lines)
	}
	if lines[2] != "data: [DONE]\n\n" {
		t.Errorf("末行 = %q", lines[2])
	}
	if !outcome.SawDone {
		t.Error("断流也必须 SawDone")
	}
	if outcome.Error == nil || outcome.Error.Code != 502 {
		t.Errorf("无结束标记 EOF 必须记 502 截断: %+v", outcome.Error)
	}
}

func TestAggregateBuildsChatCompletion(t *testing.T) {
	raw := "id:1\nevent:output\ndata:{\"response\":\"he\"}\n\n" +
		"id:2\nevent:output\ndata:{\"response\":\"llo\",\"reasoning_content\":\"think\"}\n\n" +
		"id:3\nevent:output\ndata:{\"tool_calls\":[{\"function_call\":{\"name\":\"read_file\",\"arguments\":\"{}\",\"namespace\":\"x\"}}]}\n\n" +
		"id:4\nevent:token_usage\ndata:{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}\n\n" +
		"id:5\nevent:done\ndata:{\"finish_reason\":\"stop\"}\n\n"

	response, upstreamErr, usage := Aggregate(strings.NewReader(raw), "chatcmpl-4", "glm-5.3")
	if upstreamErr != nil {
		t.Fatalf("unexpected error: %v", upstreamErr)
	}
	if response["object"] != "chat.completion" || response["id"] != "chatcmpl-4" {
		t.Errorf("response = %v", response)
	}
	choice := response["choices"].([]any)[0].(map[string]any)
	message := choice["message"].(map[string]any)
	if message["content"] != "hello" {
		t.Errorf("content = %v", message["content"])
	}
	if message["reasoning_content"] != "think" {
		t.Errorf("reasoning = %v", message["reasoning_content"])
	}
	calls := message["tool_calls"].([]any)
	call := calls[0].(map[string]any)
	if _, exists := call["function_call"]; exists {
		t.Error("聚合结果也不得保留 function_call 键")
	}
	if call["function"].(map[string]any)["name"] != "read_file" {
		t.Errorf("tool call = %v", call)
	}
	if choice["finish_reason"] != "tool_calls" {
		t.Errorf("finish_reason = %v，有工具调用时必须归一为 tool_calls", choice["finish_reason"])
	}
	if usage.Total != 7 {
		t.Errorf("usage = %+v", usage)
	}
	if response["usage"].(map[string]any)["total_tokens"] != uint64(7) {
		t.Error("聚合响应应带 usage")
	}
}

// TestToolCallsAccumulateAcrossFrames 覆盖 issue #172：首帧 name、后续帧
// arguments，聚合后必须只剩一条完整调用。
func TestToolCallsAccumulateAcrossFrames(t *testing.T) {
	tools := newToolCallAccumulator()
	tools.absorbAll(json.RawMessage(`[{"id":"call_a","function_call":{"name":"get_weather"}}]`))
	tools.absorbAll(json.RawMessage(`[{"function_call":{"arguments":"{\"city\":\"北京\"}"}}]`))
	merged := tools.merged()
	if len(merged) != 1 {
		t.Fatalf("got %d 条，分帧调用应合并为一条", len(merged))
	}
	call := merged[0].(map[string]any)
	if call["id"] != "call_a" {
		t.Errorf("id = %v", call["id"])
	}
	fn := call["function"].(map[string]any)
	if fn["name"] != "get_weather" || fn["arguments"] != `{"city":"北京"}` {
		t.Errorf("function = %v", fn)
	}
}

// TestToolCallsKeepParallelSlots 并行调用按上游 index 各归各位。
func TestToolCallsKeepParallelSlots(t *testing.T) {
	tools := newToolCallAccumulator()
	tools.absorbAll(json.RawMessage(`[
		{"index":0,"id":"a","function_call":{"name":"get_weather"}},
		{"index":1,"id":"b","function_call":{"name":"get_time"}}
	]`))
	tools.absorbAll(json.RawMessage(`[{"index":1,"function_call":{"arguments":"{\"tz\":\"UTC\"}"}}]`))
	tools.absorbAll(json.RawMessage(`[{"index":0,"function_call":{"arguments":"{\"city\":\"上海\"}"}}]`))
	merged := tools.merged()
	if len(merged) != 2 {
		t.Fatalf("got %d 条", len(merged))
	}
	first := merged[0].(map[string]any)["function"].(map[string]any)
	second := merged[1].(map[string]any)["function"].(map[string]any)
	if first["arguments"] != `{"city":"上海"}` || second["arguments"] != `{"tz":"UTC"}` {
		t.Errorf("parallel merge = %v / %v", first, second)
	}
}

// TestToolCallsStreamingDeltasStableIndex 流式分片用稳定槽位号，id 只在首帧下发。
func TestToolCallsStreamingDeltasStableIndex(t *testing.T) {
	tools := newToolCallAccumulator()
	first := tools.streamingDeltas(json.RawMessage(`[{"id":"call_a","function_call":{"name":"f"}}]`))
	if len(first) != 1 {
		t.Fatalf("first = %v", first)
	}
	entry := first[0].(map[string]any)
	if entry["index"] != 0 || entry["id"] != "call_a" {
		t.Errorf("first entry = %v", entry)
	}
	second := tools.streamingDeltas(json.RawMessage(`[{"function_call":{"arguments":"{}"}}]`))
	if len(second) != 1 {
		t.Fatalf("second = %v", second)
	}
	if _, hasID := second[0].(map[string]any)["id"]; hasID {
		t.Error("id 只应在首帧下发")
	}
	if second[0].(map[string]any)["index"] != 0 {
		t.Error("续写必须落在同一个槽位")
	}
}

// TestToolCallsMissingIDGetsStablePlaceholder 缺 id 时补 call_N。
func TestToolCallsMissingIDGetsStablePlaceholder(t *testing.T) {
	tools := newToolCallAccumulator()
	delta := tools.streamingDeltas(json.RawMessage(`[{"function_call":{"name":"f","arguments":"{}"}}]`))
	if delta[0].(map[string]any)["id"] != "call_0" {
		t.Errorf("delta = %v", delta)
	}
	if tools.merged()[0].(map[string]any)["id"] != "call_0" {
		t.Errorf("merged = %v", tools.merged())
	}
}

// TestPromoteToolFinish 有工具调用时 stop/空 -> tool_calls，其它原因不覆盖。
func TestPromoteToolFinish(t *testing.T) {
	cases := []struct {
		finish   string
		hasCalls bool
		want     string
	}{
		{"stop", true, "tool_calls"},
		{"", true, "tool_calls"},
		{"stop", false, "stop"},
		{"length", true, "length"},
		{"content_filter", true, "content_filter"},
	}
	for _, tc := range cases {
		if got := promoteToolFinish(tc.finish, tc.hasCalls); got != tc.want {
			t.Errorf("promoteToolFinish(%q,%v) = %q want %q", tc.finish, tc.hasCalls, got, tc.want)
		}
	}
}

func TestAggregateReturnsUpstreamError(t *testing.T) {
	raw := "id:1\nevent:error\ndata:{\"code\":1005,\"message\":\"plan limit\"}\n\n"
	response, upstreamErr, _ := Aggregate(strings.NewReader(raw), "id", "m")
	if response != nil {
		t.Error("报错时响应体应为 nil")
	}
	if upstreamErr == nil || upstreamErr.Code != 1005 {
		t.Errorf("upstreamErr = %+v", upstreamErr)
	}
}

// trae-switch #154：命中量必须能被解析出来（四种上游写法都认），且脏数据
// （命中 > prompt）钳到 prompt——否则下游命中率会 > 100%。
func TestTokenUsageCachedFromAllFourUpstreamShapes(t *testing.T) {
	cases := []struct {
		name  string
		usage map[string]any
		want  uint64
	}{
		// 值必须是 float64：JSON 解码到 map[string]any 的数字形态（int 字面量
		// 会绕过 read 的类型断言）。
		{"DeepSeek", map[string]any{"prompt_tokens": float64(100), "prompt_cache_hit_tokens": float64(90)}, 90},
		{"OpenAI", map[string]any{"prompt_tokens": float64(100), "prompt_tokens_details": map[string]any{"cached_tokens": float64(70)}}, 70},
		{"Anthropic", map[string]any{"prompt_tokens": float64(100), "cache_read_input_tokens": float64(60)}, 60},
		{"bare", map[string]any{"prompt_tokens": float64(100), "cached_tokens": float64(50)}, 50},
		{"missing", map[string]any{"prompt_tokens": float64(100)}, 0},
		{"dirty clamped", map[string]any{"prompt_tokens": float64(100), "cached_tokens": float64(150)}, 100},
	}
	for _, c := range cases {
		got := TokenUsageFromValue(c.usage).Cached
		var gotVal uint64
		if got != nil {
			gotVal = *got
		}
		if gotVal != c.want {
			t.Errorf("%s: cached = %d, want %d", c.name, got, c.want)
		}
	}
}

// trae-switch #154：cached_tokens 只在真有命中量时才写（缺键 = 上游没报或
// 没命中，多一个恒在的键会让严格校验的客户端拒帧）。
func TestTokenUsageToOpenAICachedTokensWireShape(t *testing.T) {
	noHit := TokenUsage{Prompt: 10, Completion: 1, Total: 11}.ToOpenAI()
	if _, ok := noHit["prompt_tokens_details"]; ok {
		t.Fatal("no hit: prompt_tokens_details must be absent")
	}
	nine := uint64(9)
	hit := TokenUsage{Prompt: 10, Completion: 1, Total: 11, Cached: &nine}.ToOpenAI()
	details, ok := hit["prompt_tokens_details"].(map[string]any)
	if !ok {
		t.Fatal("with hit: prompt_tokens_details must be present")
	}
	if details["cached_tokens"] != uint64(9) {
		t.Fatalf("cached_tokens = %v", details["cached_tokens"])
	}
	if hit["prompt_tokens"].(uint64) != 10 {
		t.Fatal("prompt_tokens keeps upstream total (includes cached)")
	}
}

// db4754a：缓存三态——未观测 / 明确无命中（0）/ 命中。
func TestTokenUsageCacheObservationTriState(t *testing.T) {
	zero := float64(0)
	// 显式 0 + 无池声明 ⇒ 不可测得的 miss，降级为未观测。
	var metadata map[string]any
	if err := json.Unmarshal([]byte(`{"prompt_cache_pool_record":null}`), &metadata); err != nil {
		t.Fatal(err)
	}
	pool := cachePoolAssigned(metadata)
	if pool == nil || *pool {
		t.Fatalf("explicit null pool = %v", pool)
	}
	usage := TokenUsageFromValue(map[string]any{"prompt_tokens": float64(10), "cached_tokens": zero})
	merged := mergeTokenUsage(nil, usage, pool)
	if merged.Cached != nil {
		t.Fatalf("zero without pool must be unobserved, got %d", *merged.Cached)
	}
	// 明确有池 ⇒ 0 是可信的未命中。
	assigned := true
	merged2 := mergeTokenUsage(nil, usage, &assigned)
	if merged2.Cached == nil || *merged2.Cached != 0 {
		t.Fatalf("measured zero must stay 0: %+v", merged2.Cached)
	}
	// 命中优先于无池声明（识别上游口径变化）。
	hit := TokenUsageFromValue(map[string]any{"prompt_tokens": float64(10), "cached_tokens": float64(7)})
	merged3 := mergeTokenUsage(nil, hit, &[]bool{false}[0])
	if merged3.Cached == nil || *merged3.Cached != 7 {
		t.Fatalf("hit must survive no-pool claim: %+v", merged3.Cached)
	}
	// 未见到 metadata 时保持旧行为。
	merged4 := mergeTokenUsage(nil, usage, nil)
	if merged4.Cached == nil || *merged4.Cached != 0 {
		t.Fatalf("legacy zero must stay zero: %+v", merged4.Cached)
	}
	// 后续帧没报缓存时沿用上一帧观测。
	prev := uint64(5)
	merged5 := mergeTokenUsage(&TokenUsage{Cached: &prev}, TokenUsage{Prompt: 10}, nil)
	if merged5.Cached == nil || *merged5.Cached != 5 {
		t.Fatalf("previous observation must carry over: %+v", merged5.Cached)
	}
}

// db4754a：ToOpenAI 区分未观测（缺键）与实测 0（保留 0）。
func TestTokenUsageToOpenAICacheWireShapeTriState(t *testing.T) {
	unknown := TokenUsage{Prompt: 10, Completion: 1, Total: 11}.ToOpenAI()
	if _, ok := unknown["prompt_tokens_details"]; ok {
		t.Fatal("unobserved cache must omit prompt_tokens_details")
	}
	zero := uint64(0)
	measured := TokenUsage{Prompt: 10, Completion: 1, Total: 11, Cached: &zero}.ToOpenAI()
	details, ok := measured["prompt_tokens_details"].(map[string]any)
	if !ok || details["cached_tokens"] != uint64(0) {
		t.Fatalf("measured zero must be emitted: %#v", measured)
	}
}
