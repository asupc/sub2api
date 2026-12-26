//go:build unit

package qoder

import (
	"reflect"
	"strings"
	"testing"
)

// 常量逐字对照 qoder_accounts.py L39-80 REALM_CONFIGS。
func TestRealmConfigsGolden(t *testing.T) {
	cn := RealmConfigs["cn"]
	if cn.OpenAPI != "https://openapi.qoder.com.cn" || cn.Gateway != "https://gateway.qoder.com.cn" {
		t.Fatalf("cn endpoints: %+v", cn)
	}
	if !reflect.DeepEqual(cn.OpenAPIFallbacks, []string{"https://gateway.qoder.com.cn"}) {
		t.Fatalf("cn openapi fallbacks: %v", cn.OpenAPIFallbacks)
	}
	if cn.ClientID != "1c5e33e1-364d-4ce6-b02c-acaa81274a5c" {
		t.Fatalf("cn client id: %s", cn.ClientID)
	}
	if cn.RedirectURI != "qoder-work-cn://" || cn.Domain != "qoder.com.cn" {
		t.Fatalf("cn redirect/domain: %+v", cn)
	}
	if cn.UA != "QoderWork/1.1.75" {
		t.Fatalf("cn ua: %s", cn.UA)
	}
	if !cn.SendClientID || !cn.SendRedirectURI || !cn.NonceDashed {
		t.Fatal("cn oauth flags: client_id+redirect_uri+dashed nonce")
	}

	intl := RealmConfigs["intl"]
	if intl.OpenAPI != "https://api.qoder.sh" || intl.Gateway != "https://api.qoder.sh" {
		t.Fatalf("intl endpoints: %+v", intl)
	}
	if !reflect.DeepEqual(intl.OpenAPIFallbacks, []string{"https://openapi.qoder.sh"}) {
		t.Fatalf("intl openapi fallbacks: %v", intl.OpenAPIFallbacks)
	}
	if len(intl.GatewayFallbacks) != 3 ||
		intl.GatewayFallbacks[0] != "https://api3.qoder.sh" ||
		intl.GatewayFallbacks[1] != "https://api2.qoder.sh" ||
		intl.GatewayFallbacks[2] != "https://api1.qoder.sh" {
		t.Fatalf("intl fallbacks: %+v", intl.GatewayFallbacks)
	}
	if intl.ClientID != "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb" {
		t.Fatalf("intl client id: %s", intl.ClientID)
	}
	if intl.RedirectURI != "qoder://aicoding.aicoding-agent/login-success" {
		t.Fatalf("intl redirect uri: %s", intl.RedirectURI)
	}
	if intl.UA != "Qoder/1.1.75" || intl.Domain != "qoder.com" {
		t.Fatalf("intl ua/domain: %+v", intl)
	}
	if !intl.SendClientID || intl.SendRedirectURI || intl.NonceDashed {
		t.Fatal("intl oauth flags: client_id, no redirect_uri, hex nonce")
	}
}

func TestRealmFallbacks(t *testing.T) {
	if got, want := Realm("unknown"), Realm("cn"); !reflect.DeepEqual(got, want) {
		t.Fatalf("unknown realm must use the CN configuration: got %+v, want %+v", got, want)
	}
	public, err := RealmConfigFor("unknown", "public")
	if err != nil || !reflect.DeepEqual(public, RealmConfigs["cn"]) || public == RealmConfigs["cn"] {
		t.Fatalf("explicit public fallback must return a copy of CN config: %+v, err=%v", public, err)
	}
	if !ValidRealm("intl") || ValidRealm("us") {
		t.Fatal("ValidRealm")
	}
	if got := GatewayCandidates("intl"); len(got) != 4 || got[0] != "https://api.qoder.sh" || got[1] != "https://api3.qoder.sh" {
		t.Fatalf("intl candidates: %+v", got)
	}
	if got := GatewayCandidates("cn"); len(got) != 1 {
		t.Fatalf("cn candidates: %+v", got)
	}
}

func TestDetectRealmFromDomain(t *testing.T) {
	cases := map[string]string{
		"qoder.com":    "intl",
		"QODER.SH":     "intl",
		"qoder.com.cn": "cn",
		"example.com":  "cn",
		"":             "cn",
	}
	for domain, want := range cases {
		if got := DetectRealmFromDomain(domain); got != want {
			t.Fatalf("DetectRealmFromDomain(%q) = %q, want %q", domain, got, want)
		}
	}
}

func TestSessionDeadMarkers(t *testing.T) {
	if !SessionDead(`{"code":"TOKEN_EXPIRE"}`) {
		t.Fatal("TOKEN_EXPIRE must be dead")
	}
	if !SessionDead("error 12153 queued") {
		t.Fatal("12153 must be dead")
	}
	if !SessionDead("Offline user session not found") {
		t.Fatal("offline marker must be dead")
	}
	if SessionDead("some transient error") {
		t.Fatal("ordinary error must not be dead")
	}
}

func TestEndpointConstants(t *testing.T) {
	checks := map[string]string{
		PathDevicePoll:     "/api/v1/deviceToken/poll",
		PathDeviceRefresh:  "/api/v1/deviceToken/refresh",
		PathJobExchange:    "/api/v1/jobToken/exchange",
		PathJobRefresh:     "/api/v1/jobToken/refresh",
		PathUserinfo:       "/api/v1/userinfo",
		PathQuotaUsage:     "/api/v2/quota/usage",
		PathUserPlan:       "/api/v2/user/plan",
		PathCheckinStatus:  "/sash/api/v1/me/daily-check-in/status",
		PathCheckinClaim:   "/sash/api/v1/me/daily-check-in/claim",
		PathProEligibility: "/sash/api/v1/me/pro-upgrade/eligibility",
		PathProClaim:       "/sash/api/v1/me/pro-upgrade/claim",
		PathCampaigns:      "/sash/api/v1/me/campaigns",
	}
	for got, want := range checks {
		if got != want {
			t.Fatalf("endpoint drift: %q != %q", got, want)
		}
	}
	if !strings.HasPrefix(ChatPath, "/algo/api/v2/service/pro/sse/agent_chat_generation?") {
		t.Fatalf("chat path: %s", ChatPath)
	}
	if !strings.Contains(ChatPath, "Encode=1") || !strings.Contains(ChatPath, "AgentId=agent_common") {
		t.Fatalf("chat path params: %s", ChatPath)
	}
	if ModelsPath != "/algo/api/v2/model/list?Encode=1" {
		t.Fatalf("models path: %s", ModelsPath)
	}
	if CampaignRewardPath("c1") != "/sash/api/v1/me/campaigns/c1/reward" ||
		CampaignClaimPath("c1") != "/sash/api/v1/me/campaigns/c1/claim" {
		t.Fatal("campaign paths")
	}
	if ClientUA != "Go-http-client/2.0" || DesktopClientType != "10" ||
		DesktopClientVersion != "0.4.8" || LoginTTLSeconds != 600 {
		t.Fatal("client constants drift")
	}
	if cosyMachineOS() == "" || machineHostname() == "" {
		t.Fatal("machine os/hostname resolver must be non-empty on this host")
	}
}

// OpenAPICandidates 候选顺序与 intl 专属 center.qoder.sh（源 openapi_candidates）。
func TestOpenAPICandidates(t *testing.T) {
	// intl：主基址(api.qoder.sh) -> openapi_fallbacks(openapi.qoder.sh) -> center.qoder.sh -> openapi.{domain} -> website。
	intl := OpenAPICandidates("intl")
	if len(intl) < 4 {
		t.Fatalf("intl candidates too few: %v", intl)
	}
	if intl[0] != "https://api.qoder.sh" || intl[1] != "https://openapi.qoder.sh" {
		t.Fatalf("intl primary/fallback: %v", intl)
	}
	center := -1
	openapiDomain := -1
	website := -1
	for i, h := range intl {
		switch h {
		case "https://center.qoder.sh":
			center = i
		case "https://openapi.qoder.com":
			openapiDomain = i
		case "https://qoder.com":
			website = i
		}
	}
	if center < 0 || openapiDomain < 0 || website < 0 {
		t.Fatalf("intl missing entries: %v", intl)
	}
	// center 必须排在官网域名之前（issue: 回退候选）。
	if center > openapiDomain || center > website {
		t.Fatalf("center.qoder.sh must precede website: %v", intl)
	}

	// cn：无 center.qoder.sh（实测 401，故仅 intl）。
	cn := OpenAPICandidates("cn")
	for _, h := range cn {
		if h == "https://center.qoder.sh" {
			t.Fatalf("cn must not include center.qoder.sh: %v", cn)
		}
	}
	if cn[0] != "https://openapi.qoder.com.cn" || cn[1] != "https://gateway.qoder.com.cn" {
		t.Fatalf("cn primary/fallback: %v", cn)
	}

	// env 覆盖主基址（QD_{REALM}_OPENAPI）。
	t.Setenv("QD_INTL_OPENAPI", "https://proxy.example/")
	got := OpenAPICandidates("intl")
	if got[0] != "https://proxy.example" {
		t.Fatalf("env override: %v", got)
	}
	// 去重：主基址与 openapi.{domain} 相同（cn）时不重复。
	seen := map[string]bool{}
	for _, h := range cn {
		if seen[h] {
			t.Fatalf("duplicate candidate: %v", cn)
		}
		seen[h] = true
	}
}

// 404 免探缓存：命中后不再探基址，TTL 后重探。
func TestOpenAPIPathMissingCache(t *testing.T) {
	resetOpenAPIMissingCache()
	if OpenAPIPathMissing("intl", "/sash/x") {
		t.Fatal("should start empty")
	}
	markOpenAPIPathMissing("intl", "/sash/x")
	if !OpenAPIPathMissing("intl", "/sash/x") {
		t.Fatal("should be marked missing")
	}
	if OpenAPIPathMissing("cn", "/sash/x") {
		t.Fatal("must be realm-scoped")
	}
	resetOpenAPIMissingCache()
	if OpenAPIPathMissing("intl", "/sash/x") {
		t.Fatal("reset must clear")
	}
}

// TestParseVPCEndpoint 覆盖 5599074：实例名与三个专属域都能解析，非法
// 形态（端口/路径/公网域/空白）拒绝。
func TestParseVPCEndpoint(t *testing.T) {
	for _, input := range []string{"acme", "acme.vpc.qoder.com.cn", "acme-openapi.vpc.qoder.com.cn", "acme-gateway.vpc.qoder.com.cn"} {
		cfg, err := ParseVPCEndpoint(input)
		if err != nil {
			t.Fatalf("%q: %v", input, err)
		}
		if cfg.Instance != "acme" ||
			cfg.OpenAPI != "https://acme-openapi.vpc.qoder.com.cn" ||
			cfg.Gateway != "https://acme-gateway.vpc.qoder.com.cn" {
			t.Fatalf("%q -> %+v", input, cfg)
		}
	}
	for _, input := range []string{" acme", "acme ", "acme:8443", "acme/x", "https://acme.example.com", "acme?x=1", "acme#f"} {
		if _, err := ParseVPCEndpoint(input); err == nil {
			t.Errorf("%q must be rejected", input)
		}
	}
}

// TestRealmConfigForVPC 企业实例只用专属域且不回退公网。
func TestRealmConfigForVPC(t *testing.T) {
	cfg, err := RealmConfigFor("cn", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VPCInstance != "acme" || len(cfg.GatewayFallbacks) != 0 || len(cfg.OpenAPIFallbacks) != 0 {
		t.Fatalf("cfg = %+v", cfg)
	}
	if open, err := OpenAPICandidatesFor("cn", "acme"); err != nil || len(open) != 1 || open[0] != cfg.OpenAPI {
		t.Fatalf("vpc openapi candidates = %v, err=%v", open, err)
	}
	got, err := GatewayCandidatesFor("cn", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "https://acme-gateway.vpc.qoder.com.cn" {
		t.Fatalf("gateway candidates = %v", got)
	}
	if _, err := RealmConfigFor("intl", "acme"); err == nil {
		t.Fatal("intl must reject VPC")
	}
}
