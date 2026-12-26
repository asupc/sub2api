//go:build unit

package trae

import "testing"

func TestMapReasoningEffortLevel(t *testing.T) {
	declared := []string{"light", "high", "extra_high"}
	cases := []struct {
		req    string
		decl   []string
		def    string
		want   string
		wantOK bool
	}{
		{"HIGH", declared, "", "high", true},
		{" high ", declared, "", "high", true},
		{"medium", declared, "high", "high", true},
		{"MEDIUM", []string{"light", "High"}, "high", "High", true},
		// 默认档不在声明里 -> 强度序 medium(3) 以下最高 light(2)
		{"medium", declared[:1], "high", "light", true},
		{"medium", []string{"light", "high"}, "extra_high", "light", true},
		{"medium", []string{"light", "high"}, "", "light", true},
		// medium 精确命中声明时保留声明原写法
		{"MEDIUM", []string{"medium", "high"}, "high", "medium", true},
		// 强度序别名
		{"low", []string{"light", "high"}, "", "light", true},
		{"xhigh", []string{"high", "max"}, "", "high", true},
		{"max", []string{"light", "extra_high"}, "", "extra_high", true},
		// 所有声明档都更高 -> 最低档
		{"off", []string{"minimal", "light", "high"}, "", "minimal", true},
		{"off", []string{"light", "high"}, "", "light", true},
		{"minimal", []string{"off", "high"}, "", "off", true},
		// 不可识别 / 空声明 / 声明里无可识别档位
		{"turbo", declared, "", "", false},
		{"high", nil, "", "", false},
		{"high", []string{"", "weird"}, "", "", false},
		{"", declared, "", "", false},
	}
	for i, tc := range cases {
		got, ok := MapReasoningEffortLevel(tc.req, tc.decl, tc.def)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("case %d: MapReasoningEffortLevel(%q, %v, %q) = (%q,%v), want (%q,%v)",
				i, tc.req, tc.decl, tc.def, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestReasoningEffortInjectionEnabled(t *testing.T) {
	t.Setenv(v3EnvReasoningEffort, "")
	// 未设置时（显式置空字符串也视为未关闭）返回 true
	if !ReasoningEffortInjectionEnabled() {
		t.Error("默认应开启思考档位注入")
	}
	for _, off := range []string{"0", "off", "OFF", "false", "No", " off "} {
		t.Setenv(v3EnvReasoningEffort, off)
		if ReasoningEffortInjectionEnabled() {
			t.Errorf("%q 应关闭注入", off)
		}
	}
	for _, on := range []string{"1", "on", "true", "yes", "random"} {
		t.Setenv(v3EnvReasoningEffort, on)
		if !ReasoningEffortInjectionEnabled() {
			t.Errorf("%q 不应关闭注入", on)
		}
	}
}
