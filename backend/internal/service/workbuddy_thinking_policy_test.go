//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type workbuddyThinkingRepoStub struct {
	SettingRepository
	value string
}

func (r *workbuddyThinkingRepoStub) GetValue(_ context.Context, _ string) (string, error) {
	if r.value == "" {
		return "", ErrSettingNotFound
	}
	return r.value, nil
}

func (r *workbuddyThinkingRepoStub) Set(_ context.Context, _ string, value string) error {
	r.value = value
	return nil
}

func TestWorkbuddyThinkingPolicyGateway(t *testing.T) {
	for _, tc := range []struct {
		name, mode, realm, target, body, effort, thinking string
	}{
		{"unconfigured", "disabled", "cn", "high", `{"model":"demo"}`, "", ""},
		{"client fills missing", "client", "cn", "high", `{"model":"demo"}`, "high", ""},
		{"client keeps explicit", "client", "cn", "high", `{"model":"demo","reasoning_effort":"low"}`, "low", ""},
		{"level overrides camel", "level", "cn", "high", `{"model":"demo","reasoningEffort":"low"}`, "high", ""},
		{"level honors off", "level", "cn", "high", `{"model":"demo","reasoning_effort":"off"}`, "", "disabled"},
		{"client honors off after global normalization", "client", "global", "high", `{"model":"deepseek-v4.1-flash","reasoning_effort":"off"}`, "", "disabled"},
		{"level preserves effort when target off", "level", "cn", "off", `{"model":"demo","reasoning_effort":"low"}`, "low", ""},
		{"all re-enables", "all", "cn", "high", `{"model":"demo","thinking":{"type":"disabled"}}`, "high", "enabled"},
		{"all disables", "all", "cn", "off", `{"model":"demo","reasoning_effort":"high","reasoningEffort":"low"}`, "", "disabled"},
		{"realm isolated", "all", "global", "high", `{"model":"demo"}`, "", ""},
		{"model isolated", "all", "cn", "high", `{"model":"other","reasoning_effort":"low"}`, "low", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			settings := &SettingService{settingRepo: &workbuddyThinkingRepoStub{}}
			previous, err := settings.GetWorkbuddyThinkingPolicy(ctx)
			require.NoError(t, err)
			require.Equal(t, "disabled", previous.Mode)
			policy := WorkbuddyThinkingPolicy{Mode: tc.mode, ModelDefaults: map[string]string{
				"cn:demo": tc.target, "global:deepseek-v4.1-flash": "high",
			}}
			catalog := []WorkbuddyModelCatalog{
				{Realm: "cn", Models: []workbuddy.ModelInfo{{ID: "demo", CanDisableThinking: true, Efforts: []string{"high"}}}},
				{Realm: "global", Models: workbuddy.FallbackModels("global")},
			}
			require.NoError(t, settings.SaveWorkbuddyThinkingPolicy(ctx, policy, previous, catalog))
			svc := &OpenAIGatewayService{settingService: settings}
			cred := workbuddy.Credentials{Realm: tc.realm}
			out := svc.prepareWorkbuddyGatewayBody(ctx, cred, wbGatewayAccount(tc.realm), []byte(tc.body), "")
			effort := gjson.GetBytes(out, "reasoning_effort")
			if !effort.Exists() {
				effort = gjson.GetBytes(out, "reasoningEffort")
			}
			require.Equal(t, tc.effort, effort.String())
			require.Equal(t, tc.thinking, gjson.GetBytes(out, "thinking.type").String())
			require.True(t, gjson.GetBytes(out, "stream").Bool())
		})
	}
}

func TestWorkbuddyThinkingPolicyValidationAndPersistence(t *testing.T) {
	ctx := context.Background()
	repo := &workbuddyThinkingRepoStub{}
	settings := &SettingService{settingRepo: repo}
	prior, err := settings.GetWorkbuddyThinkingPolicy(ctx)
	require.NoError(t, err)
	catalog := []WorkbuddyModelCatalog{{Realm: "cn", Models: []workbuddy.ModelInfo{{ID: "demo", Efforts: []string{"high"}}}}}
	policy := WorkbuddyThinkingPolicy{Mode: "client", ModelDefaults: map[string]string{"cn:demo": "off"}}
	require.Error(t, settings.SaveWorkbuddyThinkingPolicy(ctx, policy, prior, catalog))
	policy.ModelDefaults["cn:demo"] = "high"
	require.NoError(t, settings.SaveWorkbuddyThinkingPolicy(ctx, policy, prior, catalog))
	otherProcess := &SettingService{settingRepo: repo}
	loaded, err := otherProcess.GetWorkbuddyThinkingPolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, policy, loaded)
}

func TestWorkbuddyCatalogNoActiveAccount(t *testing.T) {
	paused := wbGatewayAccount("cn")
	paused.Status = StatusDisabled
	entry := fetchWorkbuddyCatalogRealm(context.Background(), "cn", []Account{*paused})
	require.Equal(t, "no_account", entry.Status)
	require.NotEmpty(t, entry.Models)
	active := wbGatewayAccount("global")
	delete(active.Credentials, "access_token")
	entry = fetchWorkbuddyCatalogRealm(context.Background(), "global", []Account{*active})
	require.Equal(t, "unavailable", entry.Status)
	require.NotEmpty(t, entry.Models)
}
