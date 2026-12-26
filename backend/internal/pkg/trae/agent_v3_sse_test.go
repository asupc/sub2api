//go:build unit

package trae

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func driveV3Parser(raw string, chunkSize int, declared []string) string {
	p := newV3Parser(declared)
	var out []string
	data := []byte(raw)
	if chunkSize < 1 {
		chunkSize = 1
	}
	for start := 0; start < len(data); start += chunkSize {
		end := start + chunkSize
		if end > len(data) {
			end = len(data)
		}
		out = append(out, p.feed(data[start:end])...)
	}
	out = append(out, p.finish()...)
	return strings.Join(out, "")
}

func TestAgentV3StreamTranslateAndSOLOAggregate(t *testing.T) {
	raw := "event: thought\ndata: {\"thought\":\"thinking...\"}\n\n" +
		"event: output\ndata: {\"response\":\"Hi\",\"reasoning_content\":\"step\"}\n\n" +
		"event: tool_call\ndata: {\"toolcall_id\":\"c1\",\"tool_name\":\"run_mcp\",\"arguments\":\"{\\\"tool_name\\\":\\\"client_get_weather\\\",\\\"args\\\":\"}\n\n" +
		"event: tool_call\ndata: {\"toolcall_id\":\"c1\",\"arguments\":\"{\\\"city\\\":\\\"SZ\\\"}}\"}\n\n" +
		"event: token_usage\ndata: {\"usage\":{\"input_tokens\":7,\"output_tokens\":3,\"cache_read_input_tokens\":2}}\n\n" +
		"event: turn_completion\ndata: {\"finish_reason\":\"end_turn\"}\n\n"

	for _, chunk := range []int{1, 7, 4096} {
		joined := driveV3Parser(raw, chunk, []string{"get_weather"})
		if strings.Contains(joined, "event: error") {
			t.Fatalf("不应有 error 事件: %s", joined)
		}
		resp, upErr, usage := AggregateWithOptions(strings.NewReader(joined), "chat-1", "glm-5.3", true)
		if upErr != nil {
			t.Fatalf("SOLO 聚合报错: %+v, stream=%s", upErr, joined)
		}
		msg := resp["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
		if msg["content"] != "thinking...Hi" {
			t.Errorf("正文聚合不符: %v", msg["content"])
		}
		if msg["reasoning_content"] != "step" {
			t.Errorf("reasoning 聚合不符: %v", msg["reasoning_content"])
		}
		calls := msg["tool_calls"].([]any)
		if len(calls) != 1 {
			t.Fatalf("工具调用数应为 1: %v", msg["tool_calls"])
		}
		fn := calls[0].(map[string]any)["function"].(map[string]any)
		if fn["name"] != "get_weather" || fn["arguments"] != `{"city":"SZ"}` {
			t.Errorf("run_mcp 解包后的调用不符: %v", fn)
		}
		finish := resp["choices"].([]any)[0].(map[string]any)["finish_reason"]
		if finish != "tool_calls" {
			t.Errorf("有工具调用时 finish_reason 应归一为 tool_calls: %v", finish)
		}
		if usage.Prompt != 7 || usage.Completion != 3 || usage.Total != 10 || usage.Cached == nil || *usage.Cached != 2 {
			t.Errorf("usage 聚合不符: %+v cached=%v", usage, usage.Cached)
		}
	}
}

func TestAgentV3StreamCRLFMultiDataAndComments(t *testing.T) {
	// 注释行忽略、CRLF、跨多行 data 拼接、无结束标记后缀的尾行在 EOF 时冲刷
	raw := ": keepalive\r\nevent: output\r\ndata: {\"response\":\r\ndata: \"A\"}\r\n\r\n" +
		"event: chat_done\r\ndata: {\"finish_reason\":\"length\"}"
	joined := driveV3Parser(raw, 3, nil)
	resp, upErr, _ := Aggregate(strings.NewReader(joined), "c", "m")
	if upErr != nil {
		t.Fatalf("聚合错误: %+v", upErr)
	}
	msg := resp["choices"].([]any)[0].(map[string]any)
	if msg["finish_reason"] != "length" || msg["message"].(map[string]any)["content"] != "A" {
		t.Errorf("CRLF/多行 data 解析不符: %v", msg)
	}
}

func TestAgentV3ToolPiecesAndUnwrapVariants(t *testing.T) {
	// 按 key 逐段发对象 + 前缀替换合并 + 宽松名对齐 + 无 id 补 call_v3_N
	pieces := []any{map[string]any{"city": "She"}, map[string]any{"city": "Shenzhen", "unit": "c"}, map[string]any{"unit": "c", "days": 3}}
	if !isV3KeyByKeyPieces(pieces) {
		t.Fatal("应识别为按 key 逐段对象")
	}
	merged := mergeV3Args(pieces)
	if merged["city"] != "Shenzhen" || merged["unit"] != "c" || merged["days"] != 3 {
		t.Errorf("mergeV3Args 结果不符: %v", merged)
	}

	raw := "event: tool_call\ndata: {\"tool_name\":\"Get-Weather\",\"args\":{\"city\":\"She\"}}\n\n" +
		"event: tool_call\ndata: {\"tool_name\":\"Get-Weather\",\"args\":{\"city\":\"Shenzhen\",\"unit\":\"c\"}}\n\n" +
		"event: done\ndata: {\"stop_reason\":\"tool_use\"}\n\n" +
		"event: output\ndata: {\"response\":\"late\"}\n\n"
	joined := driveV3Parser(raw, 5, []string{"get_weather"})
	if strings.Count(joined, "event: done") != 1 || strings.Contains(joined, "late") || strings.Contains(joined, "event: error") {
		t.Fatalf("done 后尾帧应被丢弃: %s", joined)
	}
	resp, upErr, _ := Aggregate(strings.NewReader(joined), "c", "m")
	if upErr != nil {
		t.Fatalf("聚合失败: %v", upErr)
	}
	calls := resp["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["tool_calls"].([]any)
	c0 := calls[0].(map[string]any)
	fn := c0["function"].(map[string]any)
	if fn["name"] != "get_weather" || fn["arguments"] != `{"city":"Shenzhen","unit":"c"}` {
		t.Errorf("宽松对齐 + 参数合并失败: %v", fn)
	}
	if id, _ := c0["id"].(string); !strings.HasPrefix(id, "call_v3_") {
		t.Errorf("无 id 应补 call_v3_<seq>: %v", id)
	}

	// run_mcp args 为对象 / name 字段 / client_ 直接调用 / 非 JSON 参数透传
	raw2 := "event: tool_call\ndata: {\"id\":\"a1\",\"name\":\"run_mcp\",\"args\":{\"name\":\"client_get_weather\",\"args\":{\"city\":\"SZ\"}}}\n\n" +
		"event: tool_call\ndata: {\"id\":\"a2\",\"name\":\"client_get_weather\",\"args\":{}}\n\n" +
		"event: tool_call\ndata: {\"id\":\"x1\",\"name\":\"free_tool\",\"args\":\"not-json-at-all\"}\n\n" +
		"event: turn_completion\ndata: {\"finish_reason\":\"tool_calls\"}\n\n"
	j2 := driveV3Parser(raw2, 4, []string{"get_weather"})
	r2, ue2, _ := Aggregate(strings.NewReader(j2), "c", "m")
	if ue2 != nil {
		t.Fatalf("聚合失败: %v", ue2)
	}
	msg2 := r2["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg2["tool_calls"] == nil {
		t.Fatalf("应有 3 条工具调用: %s", j2)
	}
	tcList := msg2["tool_calls"].([]any)
	if len(tcList) != 3 {
		t.Fatalf("工具调用数 = %d, want 3", len(tcList))
	}
	fns := map[string]string{}
	for _, tc := range tcList {
		f := tc.(map[string]any)["function"].(map[string]any)
		fns[f["name"].(string)+"|"+tc.(map[string]any)["id"].(string)] = f["arguments"].(string)
	}
	if fns["get_weather|a1"] != `{"city":"SZ"}` || fns["get_weather|a2"] != `{}` {
		t.Errorf("run_mcp 对象解包 / client_ 剥离失败: %v", fns)
	}
	if fns["free_tool|x1"] != `{"arguments":"not-json-at-all"}` {
		t.Errorf("自由文本参数应原样透传包装: %v", fns)
	}
}

func TestAgentV3UsageCacheAndZeroSkip(t *testing.T) {
	raw := "event: token_usage\ndata: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"prompt_tokens_details\":{\"cached_tokens\":3},\"completion_tokens_details\":{\"reasoning_tokens\":2},\"cache_write_input_tokens\":5}}\n\n" +
		"event: token_usage\ndata: {\"input_tokens\":0,\"output_tokens\":0}\n\n" +
		"event: turn_completion\ndata: {}\n\n"
	joined := driveV3Parser(raw, 11, nil)
	if strings.Count(joined, "event: token_usage") != 1 {
		t.Fatalf("全 0 usage 不应发出: %s", joined)
	}
	_, _, usage := Aggregate(strings.NewReader(joined), "c", "m")
	if usage.Prompt != 10 || usage.Completion != 4 || usage.Total != 14 || usage.Cached == nil || *usage.Cached != 3 || usage.Reasoning != 2 {
		t.Errorf("usage 缓存/思考字段解析不符: %+v", usage)
	}
}

func TestAgentV3StreamErrorsAndTruncation(t *testing.T) {
	// EOF 截断 fail-closed 502
	trunc := driveV3Parser("event: output\ndata: {\"response\":\"partial\"}\n\n", 3, nil)
	if !strings.Contains(trunc, "event: error") || strings.Contains(trunc, "event: done") {
		t.Fatalf("截断应发 error 不发 done: %s", trunc)
	}
	if _, upErr, _ := Aggregate(strings.NewReader(trunc), "c", "m"); upErr == nil || upErr.Code != 502 {
		t.Errorf("截断流 SOLO 聚合应报 502: %+v", upErr)
	}

	// 上游 error 事件后停止
	errStream := driveV3Parser("event: error\ndata: {\"code\":4011,\"message\":\"access_rejected [U002]\"}\n\nevent: output\ndata: {\"response\":\"late\"}\n\n", 5, nil)
	if !strings.Contains(errStream, "\"code\":4011") || strings.Contains(errStream, "late") || strings.Contains(errStream, "turn_completion") {
		t.Errorf("上游 error 事件透传失败: %s", errStream)
	}
	if _, upErr, _ := Aggregate(strings.NewReader(errStream), "c", "m"); upErr == nil || upErr.Code != 4011 {
		t.Errorf("SOLO error 应被 sse.go 解析出 4011: %+v", upErr)
	}

	// 无名帧带 code/error 无正文 -> error；带正文 -> output
	unnamedErr := driveV3Parser("data: {\"code\":500,\"message\":\"boom\"}\n\n", 64, nil)
	if !strings.Contains(unnamedErr, "event: error\ndata: {\"code\":500,\"message\":\"boom\"}") {
		t.Errorf("无名错误帧解析失败: %s", unnamedErr)
	}
	namedContent := driveV3Parser("data: {\"content\":\"hello\",\"code\":0}\n\ndata: [DONE]\n\n", 4, nil)
	if strings.Contains(namedContent, "event: error") || !strings.Contains(namedContent, `"response":"hello"`) || strings.Count(namedContent, "event: done") != 1 {
		t.Errorf("含正文的 code 字段应按正文处理且 [DONE] 幂等: %s", namedContent)
	}

	// [DONE] 幂等与后续帧丢弃
	doneRaw := driveV3Parser("data: [DONE]\n\nevent: output\ndata: {\"response\":\"after\"}\n\n", 2, nil)
	if strings.Count(doneRaw, "event: done") != 1 || strings.Contains(doneRaw, "after") || strings.Contains(doneRaw, "event: error") {
		t.Errorf("[DONE] 后不应重复 done 或发 502: %s", doneRaw)
	}

	// finish_reason 映射
	for raw, want := range map[string]string{
		"max_tokens": "length", "stop_sequence": "stop", "refusal": "content_filter", "content_filter": "content_filter", "custom_x": "custom_x",
	} {
		out := driveV3Parser("event: done\ndata: {\"finish_reason\":\""+raw+"\"}\n\n", 128, nil)
		if !strings.Contains(out, `"finish_reason":"`+want+`"`) {
			t.Errorf("finish_reason %s 应映射为 %s: %s", raw, want, out)
		}
	}
}

type errAfterReader struct {
	data []byte
	done bool
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		return copy(p, r.data), nil
	}
	return 0, errors.New("connection reset")
}

func TestTransformAgentV3StreamToSOLOPipeAndFail(t *testing.T) {
	// io.Pipe + TransformAgentV3StreamToSOLO 模拟 service 包装方式
	pr, pw := io.Pipe()
	upstream := strings.NewReader("event: output\ndata: {\"response\":\"pipe-ok\"}\n\nevent: turn_completion\ndata: {\"finish_reason\":\"stop\"}\n\n")
	go func() {
		err := TransformAgentV3StreamToSOLO(pw, upstream, nil)
		_ = pw.CloseWithError(err)
	}()
	outBytes, err := io.ReadAll(pr)
	if err != nil {
		t.Fatal(err)
	}
	resp, upErr, _ := Aggregate(bytes.NewReader(outBytes), "c", "m")
	if upErr != nil || resp["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"] != "pipe-ok" {
		t.Fatalf("io.Pipe 端到端聚合失败: %v %+v", upErr, resp)
	}

	// 上游非 EOF 读失败：发出 502 SOLO error 事件并以 EOF 正常结束（返回 nil）
	var buf bytes.Buffer
	err = TransformAgentV3StreamToSOLO(&buf, &errAfterReader{data: []byte("event: output\ndata: {\"response\":\"x\"}\n\n")}, nil)
	if err != nil {
		t.Fatalf("已发出 SOLO error 帧后应返回 nil 便于 pipe EOF: %v", err)
	}
	if !strings.Contains(buf.String(), "event: error") || !strings.Contains(buf.String(), "connection reset") {
		t.Errorf("上游读失败应发出 502 错误帧: %s", buf.String())
	}
}
