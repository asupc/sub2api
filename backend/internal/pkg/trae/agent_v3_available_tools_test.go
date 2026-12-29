//go:build unit

package trae

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestAvailableV3ToolList(t *testing.T) {
	// Pin the upstream constants independently of the helper implementation.
	if v3AvailableToolSlots != 16 || v3ToolSlotPrefix != "__trae_client_tool_slot_" {
		t.Fatal("upstream tool slot constants drifted")
	}
	for _, count := range []int{0, 1, 9, 10, 15, 16, 17, 32} {
		t.Run(fmt.Sprintf("tools_%d", count), func(t *testing.T) {
			names := make([]string, count)
			for i := range names {
				names[i] = fmt.Sprintf("tool_%d", i)
			}
			got := availableV3ToolList(names)
			if len(got) != max(16, count) {
				t.Fatalf("got %d slots for %d tools", len(got), count)
			}
			for i, label := range got {
				want := fmt.Sprintf("__trae_client_tool_slot_%d", i)
				if i < count {
					want = "client_" + names[i]
				}
				if label != want {
					t.Errorf("slot %d = %q, want %q", i, label, want)
				}
			}
		})
	}
	got := availableV3ToolList([]string{" beta ", "", "alpha", "beta", " ", " alpha "})
	if len(got) != 16 || !slices.Equal(got[:2], []string{"client_beta", "client_alpha"}) || got[2] != "__trae_client_tool_slot_2" {
		t.Fatalf("trim/deduplicate/order/padding mismatch: %v", got)
	}
}

func TestBuildAgentV3BodyAvailableTools(t *testing.T) {
	for _, tc := range []struct {
		name   string
		count  int
		choice any
		want   []string
	}{
		{name: "no_tools"},
		{name: "one_tool", count: 1, want: []string{"tool_0"}},
		{name: "tool_choice_none", count: 3, choice: "none"},
		{name: "named_choice", count: 3, choice: "tool_1", want: []string{"tool_1"}},
		{name: "function_choice", count: 3, choice: map[string]any{"type": "function", "function": map[string]any{"name": "tool_2"}}, want: []string{"tool_2"}},
		{name: "more_than_16", count: 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := make([]any, 0, tc.count)
			for i := 0; i < tc.count; i++ {
				tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": fmt.Sprintf("tool_%d", i)}})
			}
			raw := map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "hello"}},
				"tools":    tools,
			}
			if tc.choice != nil {
				raw["tool_choice"] = tc.choice
			}
			wantNames := tc.want
			if tc.count > 16 {
				for i := 0; i < tc.count; i++ {
					wantNames = append(wantNames, fmt.Sprintf("tool_%d", i))
				}
			}
			body, ok := BuildAgentV3Body(raw, v3BasePreparedForTest(), AgentV3Options{NowMs: 1700000000000})
			if !ok {
				t.Fatal("body rejected")
			}
			// Check the actual JSON wire representation, not just Go slice types.
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Available []string `json:"available_tool_list"`
				MCP       []struct {
					Tools []struct {
						Label string `json:"full_label"`
					} `json:"tools"`
				} `json:"mcp_tool_list"`
				Names map[string][]string `json:"mcp_tool_name"`
			}
			if err := json.Unmarshal(encoded, &wire); err != nil {
				t.Fatal(err)
			}
			if len(wire.Available) != max(16, len(wantNames)) {
				t.Fatalf("unexpected slots: %v", wire.Available)
			}
			if !slices.Equal(DeclaredAgentV3ToolNames(raw), wantNames) || !slices.Equal(wire.Names["client"], wantNames) {
				t.Fatalf("padding leaked into declared/MCP tools: %v", wire.Names)
			}
			for i, label := range wire.Available {
				want := fmt.Sprintf("__trae_client_tool_slot_%d", i)
				if i < len(wantNames) {
					want = "client_" + wantNames[i]
					if len(wire.MCP) != 1 || len(wire.MCP[0].Tools) != len(wantNames) || wire.MCP[0].Tools[i].Label != want {
						t.Fatalf("real tools must match MCP full labels: %+v", wire.MCP)
					}
				}
				if label != want {
					t.Errorf("slot %d = %q, want %q", i, label, want)
				}
			}
			if len(wantNames) == 0 && len(wire.MCP) != 0 {
				t.Fatalf("padding must not become executable MCP tools: %+v", wire.MCP)
			}
			if strings.Contains(string(encoded), `"name":"__trae_client_tool_slot_`) || strings.Contains(body["query"].(string), v3ToolSlotPrefix) {
				t.Fatal("padding must not enter tool definitions or the prompt")
			}
		})
	}
}

func TestAgentV3StreamFiltersToolSlots(t *testing.T) {
	for _, realTool := range []bool{false, true} {
		for _, chunk := range []int{1, 7, 4096} {
			t.Run(fmt.Sprintf("real_%t_chunk_%d", realTool, chunk), func(t *testing.T) {
				var raw strings.Builder
				raw.WriteString("event: output\ndata: {\"response\":\"hello\"}\n\n")
				for i := 0; i < 16; i++ {
					name := fmt.Sprintf("__trae_client_tool_slot_%d", i)
					event := map[string]any{"id": fmt.Sprintf("slot_%d", i), "name": name, "args": map[string]any{}}
					if i%2 == 1 {
						event["name"] = "run_mcp"
						event["args"] = map[string]any{"tool_name": name, "args": map[string]any{}}
					}
					raw.WriteString("event: tool_call\ndata: " + marshalV3JSON(event) + "\n\n")
				}
				var declared []string
				if realTool {
					declared = []string{"get_weather"}
					raw.WriteString("event: tool_call\ndata: {\"id\":\"real\",\"name\":\"run_mcp\",\"args\":{\"tool_name\":\"client_get_weather\",\"args\":{\"city\":\"SZ\"}}}\n\n")
				}
				raw.WriteString("event: turn_completion\ndata: {\"finish_reason\":\"end_turn\"}\n\n")
				out := driveV3Parser(raw.String(), chunk, declared)
				if strings.Contains(out, v3ToolSlotPrefix) || strings.Contains(out, "event: error") || strings.Count(out, "event: done") != 1 {
					t.Fatalf("placeholder leakage or broken stream: %s", out)
				}
				resp, upErr, _ := AggregateWithOptions(strings.NewReader(out), "c", "m", realTool)
				if upErr != nil {
					t.Fatal(upErr)
				}
				msg := resp["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
				if msg["content"] != "hello" {
					t.Fatalf("text lost: %v", msg)
				}
				if !realTool {
					if strings.Contains(out, `"tool_calls"`) {
						t.Fatalf("placeholder-only stream exposed a tool call: %s", out)
					}
					return
				}
				calls := msg["tool_calls"].([]any)
				if len(calls) != 1 {
					t.Fatalf("want only the real call, got %v", calls)
				}
				fn := calls[0].(map[string]any)["function"].(map[string]any)
				if fn["name"] != "get_weather" || fn["arguments"] != `{"city":"SZ"}` {
					t.Fatalf("real tool call changed: %v", fn)
				}
			})
		}
	}
}
