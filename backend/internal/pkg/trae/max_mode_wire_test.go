//go:build unit

package trae

import (
	"encoding/json"
	"testing"
)

func TestPrepareLLMChatBodyMaxModeWireSwitch(t *testing.T) {
	ResetModelCatalogForTest()
	defer ResetModelCatalogForTest()
	t.Setenv(EnvMaxModeWire, "")

	catalogMem["cn"] = &ModelCatalog{Entries: []CatalogEntry{
		{ID: "glm-5.3", Dev: devPtr(200000), Max: maxPtr(1000000)},
		{ID: "DeepSeek-V4-Flash", Dev: devPtr(116000), Max: maxPtr(900000)},
		{ID: "doubao-seed-2.1-turbo", Dev: devPtr(256000), Max: maxPtr(256000)},
	}}

	decode := func(src string) map[string]any {
		t.Helper()
		out := PrepareLLMChatBody([]byte(src), VariantTraeCN, "glm-5.3", "u", "d", "m")
		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// 默认开启 wire：切 __max + user_message_context + 兜底 64000，顶层 prompt_max_tokens 不动
	on := decode(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`)
	if on["is_max_mode"] != true || on["model_name"] != "glm-5.3__max" {
		t.Fatalf("应切到 __max 并注入 is_max_mode: %v %v", on["is_max_mode"], on["model_name"])
	}
	if on["max_tokens"] != float64(DefaultMaxModeReplyTokens) {
		t.Errorf("缺省 max_tokens 应写回兜底 64000: %v", on["max_tokens"])
	}
	umi := on["user_message_context"].(map[string]any)["model_info"].(map[string]any)
	if umi["model_name"] != "glm-5.3__max" || umi["prompt_max_tokens"] != float64(1000000-64000) {
		t.Errorf("user_message_context.model_info 不符: %v", umi)
	}
	if on["prompt_max_tokens"] != float64(PromptMaxTokens) {
		t.Errorf("顶层 prompt_max_tokens 应保持 168000 不动: %v", on["prompt_max_tokens"])
	}

	// 入站正 max_tokens 优先保留
	inbound := decode(`{"model":"glm-5.3","max_tokens":32000,"messages":[{"role":"user","content":"hi"}]}`)
	if inbound["max_tokens"] != float64(32000) {
		t.Errorf("入站正 max_tokens 应保留: %v", inbound["max_tokens"])
	}
	umiIn := inbound["user_message_context"].(map[string]any)["model_info"].(map[string]any)
	if umiIn["prompt_max_tokens"] != float64(1000000-32000) {
		t.Errorf("入站回复预算下 prompt_max_tokens 应为 968000: %v", umiIn["prompt_max_tokens"])
	}
	// 窗口小于回复预算时 prompt_max_tokens 钳到 0（保持 max > dev 让模型仍命中 Max）
	catalogMem["cn"].Entries[0].Dev = devPtr(10000)
	catalogMem["cn"].Entries[0].Max = maxPtr(30000)
	smallWin := decode(`{"model":"glm-5.3","max_tokens":64000,"messages":[{"role":"user","content":"hi"}]}`)
	if smallWin["user_message_context"].(map[string]any)["model_info"].(map[string]any)["prompt_max_tokens"] != float64(0) {
		t.Errorf("prompt_max_tokens 应钳到非负: %v", smallWin["user_message_context"])
	}
	catalogMem["cn"].Entries[0].Dev = devPtr(200000)
	catalogMem["cn"].Entries[0].Max = maxPtr(1000000)

	// 历史别名 __max 映射复用 ModelConfig（保留下划线别名形态）
	alias := decode(`{"model":"deepseek-v4-flash","messages":[{"role":"user","content":"hi"}]}`)
	if alias["model_name"] != "deepseek_v4_flash__max" {
		t.Errorf("别名 __max 应为 deepseek_v4_flash__max: %v", alias["model_name"])
	}

	// env 关闭 -> 回到仅 is_max_mode + __dev 的旧行为
	for _, off := range []string{"0", "off", "false", "NO"} {
		t.Setenv(EnvMaxModeWire, off)
		offBody := decode(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`)
		if offBody["is_max_mode"] != true || offBody["model_name"] != "glm-5.3__dev" {
			t.Fatalf("env=%s 关闭后应保留 __dev + is_max_mode: %v %v", off, offBody["model_name"], offBody["is_max_mode"])
		}
		if _, has := offBody["user_message_context"]; has {
			t.Errorf("env=%s 关闭后不得注入 user_message_context", off)
		}
		if _, has := offBody["max_tokens"]; has {
			t.Errorf("env=%s 关闭后不得注入兜底 max_tokens", off)
		}
	}
	t.Setenv(EnvMaxModeWire, "")

	// 不支持窗口（max==dev 或目录无条目）：保持 __dev、不注入 is_max_mode / user_message_context
	noMax := decode(`{"model":"doubao-seed-2.1-turbo","messages":[{"role":"user","content":"hi"}]}`)
	if _, has := noMax["is_max_mode"]; has || noMax["model_name"] != "Doubao-Seed-2.1-Turbo__dev" {
		t.Errorf("max==dev 模型不应切 Max: %v", noMax["model_name"])
	}
	if _, has := noMax["user_message_context"]; has {
		t.Error("max==dev 模型不应注入 user_message_context")
	}
	missing := decode(`{"model":"kimi-k2.6","messages":[{"role":"user","content":"hi"}]}`)
	if missing["model_name"] != "kimi-k2.6__dev" {
		t.Errorf("目录未命中模型应保持 __dev: %v", missing["model_name"])
	}
	if _, has := missing["user_message_context"]; has {
		t.Error("目录未命中模型不应注入 user_message_context")
	}
}
