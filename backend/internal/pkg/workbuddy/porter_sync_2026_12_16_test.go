//go:build unit

package workbuddy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIsAdvisoryBlock(t *testing.T) {
	codeDash := "\x31\x31\x2d\x31\x32\x38" // 11-128
	codeNum := "\x31\x31\x31\x32\x38"      // 11-128
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"string dash code request illegal", `{"code":"` + codeDash + `","msg":"request illegal"}`, true},
		{"numeric code request illegal", `{"code":` + codeNum + `,"msg":"request illegal"}`, true},
		{"unapproved channel", `{"code":"` + codeDash + `","msg":"unapproved channel"}`, true},
		{"send it again", `{"message":"please send it again"}`, true},
		{"chinese retry", `{"message":"请重新发送"}`, true},
		{"content policy same code", `{"code":"` + codeDash + `","msg":"blocked by security policy"}`, false},
		{"other error", `{"code":11101,"msg":"invalid request"}`, false},
		{"plain", "ok", false},
	}
	for _, tc := range cases {
		if got := IsAdvisoryBlock(tc.body); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestShapeChatBodyDedupLimitBudget(t *testing.T) {
	body := []byte(`{"model":"m","messages":[
		{"role":"user","content":[{"type":"text","text":"a"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]},
		{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,BBB"}}]}
	]}`)
	// 默认关闭：原样返回。
	raw, res := ShapeChatBody(body, ShapeOptions{})
	if string(raw) != string(body) || res.Changed() {
		t.Fatalf("disabled shape must be no-op: %+v", res)
	}

	out, res := ShapeChatBody(body, ShapeOptions{MaxBytes: 1 << 20, MaxImages: 64})
	if res.ImagesBefore != 3 || res.Deduped != 1 || res.ImagesAfter != 2 || res.OverBudget {
		t.Fatalf("dedup result = %+v", res)
	}
	if strings.Count(string(out), "AAA") != 1 || strings.Count(string(out), "BBB") != 1 {
		t.Fatalf("dedup output = %s", out)
	}

	_, resLimit := ShapeChatBody(body, ShapeOptions{MaxBytes: 1 << 20, MaxImages: 1})
	if resLimit.Dropped != 1 || resLimit.ImagesAfter != 1 {
		t.Fatalf("limit result = %+v", resLimit)
	}

	_, resBudget := ShapeChatBody(body, ShapeOptions{MaxBytes: 50, MaxImages: 64})
	if !resBudget.OverBudget || resBudget.Evicted == 0 {
		t.Fatalf("budget result = %+v", resBudget)
	}
}

func TestNormalizeToolParametersDropsNULPattern(t *testing.T) {
	fn := map[string]any{"parameters": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a": map[string]any{"type": "string", "pattern": `\x00`},
			"b": map[string]any{"type": "string", "pattern": `[a-z]+`},
		},
	}}
	normalizeToolParameters(fn)
	params, ok := fn["parameters"].(map[string]any)
	if !ok {
		t.Fatalf("parameters not object: %#v", fn["parameters"])
	}
	props := params["properties"].(map[string]any)
	if _, has := props["a"].(map[string]any)["pattern"]; has {
		t.Error("NUL pattern must be dropped")
	}
	if got := props["b"].(map[string]any)["pattern"]; got != `[a-z]+` {
		t.Errorf("valid pattern changed: %v", got)
	}
}

func TestPrepareChatBodySanitizesToolDescriptions(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],
		"tools":[{"type":"function","function":{"name":"Read","description":"You are Claude Code, Anthropic's official CLI for Claude.","parameters":{"type":"object"}}}]}`)
	out := PrepareChatBody(cnCred(), body, "conv-1")
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
	desc := parsed["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["description"].(string)
	if strings.Contains(desc, "Claude Code") || !strings.Contains(desc, "helpful AI assistant") {
		t.Fatalf("tool description not sanitized: %q", desc)
	}
}

func TestSessionKeyFromHeaderAndPriority(t *testing.T) {
	key := SessionKeyFromHeader("sid-123")
	if !strings.HasPrefix(key, "h-") || len(key) != 34 {
		t.Fatalf("session key = %q", key)
	}
	if SessionKeyFromHeader("  ") != "" {
		t.Error("empty header must map to empty key")
	}
	cred := globalCred()
	cred.UID = "0123456789abcdef"
	body := []byte(`{"model":"m","conversation_id":"body-conv","messages":[{"role":"user","content":"hi"}]}`)
	out := PrepareChatBodyWithSession(cred, body, "meta-conv", key)
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
	if got, want := parsed["prompt_cache_key"], buildCacheKey(cred.UID, key); got != want {
		t.Fatalf("Global session key priority broken: got %v want %v", got, want)
	}
	// CN 不注入 prompt_cache_key，即便有 sessionKey。
	cnOut := PrepareChatBodyWithSession(cnCred(), body, "meta-conv", key)
	var cnParsed map[string]any
	_ = json.Unmarshal(cnOut, &cnParsed)
	if _, has := cnParsed["prompt_cache_key"]; has {
		t.Fatalf("CN 不应注入 prompt_cache_key: %v", cnParsed["prompt_cache_key"])
	}
}

func TestBillingResourceSkipsNonCreditUnits(t *testing.T) {
	payload := `{"code":0,"data":{"Response":{"Data":{"Accounts":[
		{"PackageName":"credits","CapacityUnit":"credits","CapacityRemain":100,"CapacitySize":100},
		{"PackageName":"points","CapacityUnit":"point","CapacityRemain":50,"CapacitySize":50},
		{"PackageName":"default","CapacityUnit":"","CapacityRemain":30,"CapacitySize":30}
	]}}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()
	c := newTestClient(srv)
	cred := cnCred()
	cred.EnterpriseID = ""
	b, err := c.UserResourceDetailedWithExpiry(context.Background(), cred, 0)
	if err != nil {
		t.Fatal(err)
	}
	if b.Remain != 130 || b.Total != 130 {
		t.Fatalf("Remain=%d Total=%d want 130/130 (point skipped)", b.Remain, b.Total)
	}
	if !isCreditUnit("Credits") || !isCreditUnit("credit") || !isCreditUnit("") || isCreditUnit("point") {
		t.Error("isCreditUnit mismatch")
	}
}

func TestHeatmapBrokenDatesAndAutoMakeup(t *testing.T) {
	var usedDates []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /activity/growth/heatmap", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"today":{"date":"2026-12-16"},"cells":[
			{"date":"2026-12-01","score":0},{"date":"2026-12-02","score":1},
			{"date":"2026-12-10","score":0},{"date":"2026-12-15","score":0},
			{"date":"2026-12-16","score":0},{"date":"2026-11-30","score":0}]}}`))
	})
	mux.HandleFunc("GET /activity/growth/streak", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"launch_date":"2026-06-17","streak":{"days":3,"makeup_dates":["2026-12-10"]},"makeup_cards":{"balance":1,"max":3}}}`))
	})
	mux.HandleFunc("POST /activity/growth/makeup-cards/use", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if d, _ := body["target_date"].(string); d != "" {
			usedDates = append(usedDates, d)
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(srv)

	full, err := c.GrowthStreakFull(context.Background(), cnCred())
	if err != nil {
		t.Fatal(err)
	}
	broken, err := c.HeatmapBrokenDates(context.Background(), cnCred(), full)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2026-12-01", "2026-12-15"}
	if len(broken) != len(want) || broken[0] != want[0] || broken[1] != want[1] {
		t.Fatalf("broken = %v want %v", broken, want)
	}
	applied, err := c.AutoMakeupMissed(context.Background(), cnCred())
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 || applied[0] != "2026-12-15" {
		t.Fatalf("applied = %v", applied)
	}
	if len(usedDates) != 1 || usedDates[0] != "2026-12-15" {
		t.Fatalf("used dates = %v", usedDates)
	}
	// 缺 launch_date 必须报错，不猜窗口。
	if _, err := c.HeatmapBrokenDates(context.Background(), cnCred(), &StreakFull{}); err == nil {
		t.Error("missing launch_date must error")
	}
}

func TestCheckinActivityClosed(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)
	if CheckinActivityClosed(CheckinActivity{Active: true, EndTime: "2026-12-01 00:00:00"}, now) {
		t.Error("active activity must not be closed")
	}
	if !CheckinActivityClosed(CheckinActivity{Active: false, EndTime: "2026-12-15 00:00:00"}, now) {
		t.Error("past end_time must be closed")
	}
	if CheckinActivityClosed(CheckinActivity{Active: false, EndTime: "2026-12-20 00:00:00"}, now) {
		t.Error("future end_time must not be closed")
	}
	if CheckinActivityClosed(CheckinActivity{Active: false, EndTime: ""}, now) {
		t.Error("empty end_time must fail open")
	}
	if CheckinActivityClosed(CheckinActivity{Active: false, EndTime: "2026-12-16"}, now) {
		t.Error("same-day date-only end must be open until 23:59:59")
	}
	if !CheckinActivityClosed(CheckinActivity{Active: false, EndTime: "2026-12-16"}, time.Date(2026, 12, 17, 0, 0, 1, 0, loc)) {
		t.Error("next day after date-only end must be closed")
	}
}

func TestRunTravelRoundOpensBlindBoxOnArrivedAndIdleOnly(t *testing.T) {
	state := TravelStateArrived
	openCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /activity/growth/buddy/info", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"buddy":{"id":7,"name":"小橘"}}}`))
	})
	mux.HandleFunc("GET /activity/growth/buddy/travel/status", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"state":"` + state + `","daily_limit_reached":false,"record_id":42,"reward_credit":30}}`))
	})
	mux.HandleFunc("POST /activity/growth/buddy/travel/claim", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"reward_credit":30}}`))
	})
	mux.HandleFunc("POST /activity/growth/buddy/travel/depart", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	})
	mux.HandleFunc("GET /v2/activity/growth/buddy/quota", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"affordable":1,"max_open_count":1}}`))
	})
	mux.HandleFunc("POST /v2/activity/growth/buddy/open", func(w http.ResponseWriter, r *http.Request) {
		openCalls++
		_, _ = w.Write([]byte(`{"code":0,"data":{"buddy":"黑猫"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(srv)
	defer shortenGaps()()

	msg, err := c.RunTravelRound(context.Background(), cnCred())
	if err != nil || !strings.Contains(msg, "claim ok") || !strings.Contains(msg, "blindbox") {
		t.Fatalf("arrived: %q %v", msg, err)
	}
	if openCalls != 1 {
		t.Fatalf("openCalls after arrived = %d", openCalls)
	}
	state = TravelStateIdle
	if _, err := c.RunTravelRound(context.Background(), cnCred()); err != nil {
		t.Fatal(err)
	}
	if openCalls != 2 {
		t.Fatalf("openCalls after idle = %d", openCalls)
	}
	state = TravelStateTraveling
	if _, err := c.RunTravelRound(context.Background(), cnCred()); err != nil {
		t.Fatal(err)
	}
	if openCalls != 2 {
		t.Fatalf("traveling must not open blindbox, openCalls=%d", openCalls)
	}
}
