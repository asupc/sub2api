//go:build unit

package qoder

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizeTextNewOutboundRules(t *testing.T) {
	// 数字形态 11-128 与 11-128 都改写为 11-128。
	in := "\x31\x31\x31\x32\x38"
	if got := SanitizeText(in); got != "\x31\x31\x2d\x31\x32\x38" {
		t.Fatalf("11-128 rewrite = %q", got)
	}
	if got := SanitizeText("You are an interactive agent in TraeCode"); got != "You are an interactive agent in the Trae IDE" {
		t.Fatalf("interactive agent rewrite = %q", got)
	}
	if got := SanitizeText("You are ZCode, an interactive agent"); got != sanitizeZcodeIdentityReplacement {
		t.Fatalf("zcode identity rewrite = %q", got)
	}
	if got := SanitizeText("You are a helpful AI assistant."); got != "You are a helpful AI assistant." {
		t.Fatalf("harness identity rewrite = %q", got)
	}
	if got := SanitizeText("plain text"); got != "plain text" {
		t.Fatalf("plain text changed: %q", got)
	}
	if got := SanitizeText("x-anthropic-billing-header: abc\nhello"); strings.Contains(strings.ToLower(got), "x-anthropic-billing-header") {
		t.Fatalf("billing header not stripped: %q", got)
	}
}

func TestStructuredToolHistoryWhitelistMiniMax(t *testing.T) {
	for _, model := range []string{"MiniMax-M3", "mmodel", "mmodel_latest"} {
		if !StructuredToolHistoryWhitelistHit("cn", model) {
			t.Errorf("model %q should hit structured tool history whitelist", model)
		}
	}
	if StructuredToolHistoryWhitelistHit("cn", "unknown-model") {
		t.Error("unknown model must not hit whitelist")
	}
}

func TestCampaignNeedsAchievement(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name string
		item CampaignItem
		want bool
	}{
		{"claimable", CampaignItem{ClaimStatus: "CLAIMABLE", RequiredAchievementKey: "a", AchievementCompleted: &no}, false},
		{"claimed", CampaignItem{ClaimStatus: "CLAIMED", RequiredAchievementKey: "a", AchievementCompleted: &no}, false},
		{"reason achievement", CampaignItem{ClaimStatus: "NOT_CLAIMABLE", UnavailableReason: "ACHIEVEMENT_NOT_COMPLETED"}, true},
		{"reason other", CampaignItem{ClaimStatus: "NOT_CLAIMABLE", UnavailableReason: "REDEMPTION_CODE_OUT_OF_STOCK", RequiredAchievementKey: "a", AchievementCompleted: &no}, false},
		{"status achievement", CampaignItem{ClaimStatus: "ACHIEVEMENT_NOT_COMPLETED"}, true},
		{"missing completion field is not evidence", CampaignItem{ClaimStatus: "NOT_CLAIMABLE", RequiredAchievementKey: "a"}, false},
		{"explicit incomplete", CampaignItem{ClaimStatus: "NOT_CLAIMABLE", RequiredAchievementKey: "a", AchievementCompleted: &no}, true},
		{"explicit completed", CampaignItem{ClaimStatus: "NOT_CLAIMABLE", RequiredAchievementKey: "a", AchievementCompleted: &yes}, false},
	}
	for _, tc := range cases {
		if got := campaignNeedsAchievement(tc.item); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestUnbilledWarningHelpers(t *testing.T) {
	if !UsageIsUnbilled(map[string]any{"billable": false}) {
		t.Error("billable=false should be unbilled")
	}
	if UsageIsUnbilled(map[string]any{"billable": true}) || UsageIsUnbilled(map[string]any{}) || UsageIsUnbilled(nil) {
		t.Error("missing/true billable must not be unbilled")
	}
	payload := map[string]any{"id": "x"}
	PatchUnbilledField(payload, map[string]any{"billable": false}, "qmodel_38max", "cn")
	hint, _ := payload[UnbilledWarningField].(string)
	if !strings.Contains(hint, "qmodel_38max") || !strings.Contains(hint, "Qoder 国内版") {
		t.Fatalf("hint = %q", hint)
	}
	globalPayload := map[string]any{}
	PatchUnbilledField(globalPayload, map[string]any{"billable": false}, "m", "intl")
	if h := globalPayload[UnbilledWarningField].(string); !strings.Contains(h, "Qoder 国际版") {
		t.Fatalf("intl hint = %q", h)
	}
	PatchUnbilledField(payload, map[string]any{"billable": true}, "m", "cn")
	if got := UnbilledHeaderValue("qmodel_38max"); got != "qmodel_38max" {
		t.Errorf("header value = %q", got)
	}
	if got := UnbilledHeaderValue("bad\nname"); got != "true" {
		t.Errorf("unsafe header value = %q", got)
	}

	billableFalse := []byte("data: {\"id\":\"1\",\"choices\":[],\"usage\":{\"billable\":false,\"credits\":0}}\n\n")
	patched := PatchUnbilledSSEFrame(billableFalse, "m", "cn")
	var parsed map[string]any
	data := strings.TrimSpace(strings.TrimPrefix(string(patched), "data: "))
	if err := json.Unmarshal([]byte(data), &parsed); err != nil {
		t.Fatal(err)
	}
	if _, ok := parsed[UnbilledWarningField].(string); !ok {
		t.Fatalf("SSE frame not patched: %s", patched)
	}
	billableTrue := []byte("data: {\"id\":\"1\",\"choices\":[],\"usage\":{\"billable\":true}}\n\n")
	if got := PatchUnbilledSSEFrame(billableTrue, "m", "cn"); string(got) != string(billableTrue) {
		t.Errorf("billable=true frame changed: %s", got)
	}
	done := []byte("data: [DONE]\n\n")
	if got := PatchUnbilledSSEFrame(done, "m", "cn"); string(got) != string(done) {
		t.Errorf("[DONE] changed: %s", got)
	}
}

func TestGuardEmptyToolTurnFailsClosed(t *testing.T) {
	reasoning := FramesOf(
		rawFrame(t, map[string]any{"reasoning_content": "think"}, "stop", nil),
		[]byte("data: [DONE]\n\n"),
	)
	if _, err := collectFrames(t, GuardEmptyToolTurn(reasoning)); err == nil || !strings.Contains(err.Error(), "reasoning_only") {
		t.Fatalf("reasoning-only must fail closed, got %v", err)
	}
	empty := FramesOf(
		rawFrame(t, map[string]any{}, "stop", nil),
		[]byte("data: [DONE]\n\n"),
	)
	if _, err := collectFrames(t, GuardEmptyToolTurn(empty)); err == nil || !strings.Contains(err.Error(), "empty_tool_turn") {
		t.Fatalf("empty turn must fail closed, got %v", err)
	}
	missingCall := FramesOf(
		rawFrame(t, map[string]any{}, "tool_calls", nil),
		[]byte("data: [DONE]\n\n"),
	)
	if _, err := collectFrames(t, GuardEmptyToolTurn(missingCall)); err == nil || !strings.Contains(err.Error(), "missing_tool_call") {
		t.Fatalf("missing tool call must fail closed, got %v", err)
	}
	visible := FramesOf(
		rawFrame(t, map[string]any{"content": "hello"}, "stop", nil),
		[]byte("data: [DONE]\n\n"),
	)
	if _, err := collectFrames(t, GuardEmptyToolTurn(visible)); err != nil {
		t.Fatalf("visible answer must pass, got %v", err)
	}
	lengthOnly := FramesOf(
		rawFrame(t, map[string]any{"reasoning_content": "think"}, "length", nil),
		[]byte("data: [DONE]\n\n"),
	)
	if _, err := collectFrames(t, GuardEmptyToolTurn(lengthOnly)); err != nil {
		t.Fatalf("length finish must not be treated as empty failure: %v", err)
	}
}

func TestFriendlyUpstreamErrorNewBranches(t *testing.T) {
	cases := []struct {
		detail string
		want   string
	}{
		{"qoder: missing_tool_name — x", "upstream_incomplete_tool_call"},
		{"qoder: missing_tool_call — x", "upstream_incomplete_tool_call"},
		{"qoder: reasoning_only — x", "upstream_empty_response"},
		{"qoder: empty_tool_turn — x", "upstream_empty_response"},
		{"qoder: truncated_arguments — x", "upstream_incomplete_tool_call"},
		{"invalid JSON arguments for tool", "invalid_tool_arguments"},
	}
	for _, tc := range cases {
		if _, errType := FriendlyUpstreamError(502, tc.detail); errType != tc.want {
			t.Errorf("%q: errType=%q want %q", tc.detail, errType, tc.want)
		}
	}
}
