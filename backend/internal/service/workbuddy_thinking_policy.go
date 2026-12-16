package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const workbuddyThinkingSettingKey = "workbuddy_thinking_policy"

// ModelDefaults uses realm:model keys for the mapped, upstream model ID.
type WorkbuddyThinkingPolicy struct {
	Mode          string            `json:"mode"`
	ModelDefaults map[string]string `json:"model_defaults"`
}

type workbuddyThinkingCache struct {
	mu      sync.Mutex
	policy  WorkbuddyThinkingPolicy
	expires time.Time
}

func (s *SettingService) GetWorkbuddyThinkingPolicy(ctx context.Context) (WorkbuddyThinkingPolicy, error) {
	cache := &s.workbuddyThinking
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Now().Before(cache.expires) {
		return cache.policy, nil
	}
	policy := WorkbuddyThinkingPolicy{Mode: "disabled", ModelDefaults: map[string]string{}}
	value, err := s.settingRepo.GetValue(ctx, workbuddyThinkingSettingKey)
	switch {
	case errors.Is(err, ErrSettingNotFound):
	case err != nil:
		return WorkbuddyThinkingPolicy{}, err
	default:
		if err := json.Unmarshal([]byte(value), &policy); err != nil {
			return WorkbuddyThinkingPolicy{}, err
		}
	}
	cache.policy, cache.expires = policy, time.Now().Add(5*time.Second)
	return policy, nil
}

func (s *SettingService) SaveWorkbuddyThinkingPolicy(ctx context.Context, policy WorkbuddyThinkingPolicy, previous WorkbuddyThinkingPolicy, catalogs []WorkbuddyModelCatalog) error {
	switch policy.Mode {
	case "disabled", "client", "level", "all":
	default:
		return infraerrors.BadRequest("WORKBUDDY_INVALID_THINKING_MODE", "Invalid WorkBuddy thinking mode")
	}
	choices := make(map[string]workbuddy.ModelInfo)
	for _, catalog := range catalogs {
		for _, model := range catalog.Models {
			choices[catalog.Realm+":"+model.ID] = model
		}
	}
	// Keep existing settings when a model temporarily disappears from the catalog.
	for key, value := range policy.ModelDefaults {
		if previous.ModelDefaults[key] == value && value != "" {
			continue
		}
		model, ok := choices[key]
		if !ok || !workbuddySupportsConfiguredEffort(model, value) {
			return infraerrors.BadRequest("WORKBUDDY_INVALID_MODEL_EFFORT", "Unsupported WorkBuddy thinking effort for "+key)
		}
	}
	if policy.ModelDefaults == nil {
		policy.ModelDefaults = map[string]string{}
	}
	value, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	cache := &s.workbuddyThinking
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if err := s.settingRepo.Set(ctx, workbuddyThinkingSettingKey, string(value)); err != nil {
		return err
	}
	cache.policy, cache.expires = policy, time.Now().Add(5*time.Second)
	return nil
}

func workbuddySupportsConfiguredEffort(model workbuddy.ModelInfo, value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "off":
		return model.CanDisableThinking
	case "minimal", "low", "medium", "high", "xhigh", "max":
		for _, effort := range model.Efforts {
			if value == strings.ToLower(strings.TrimSpace(effort)) {
				return true
			}
		}
	}
	return false
}

func (s *OpenAIGatewayService) prepareWorkbuddyGatewayBody(ctx context.Context, cred workbuddy.Credentials, account *Account, body []byte, sessionKey string) []byte {
	prepared := prepareWorkbuddyForwardBody(cred, account, body, sessionKey)
	if s.settingService == nil || s.settingService.settingRepo == nil {
		return prepared
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	policy, err := s.settingService.GetWorkbuddyThinkingPolicy(ctx)
	if err != nil {
		return prepared
	}
	return policy.apply(cred.RealmNormalized(), body, prepared)
}

func (p WorkbuddyThinkingPolicy) apply(realm string, original, prepared []byte) []byte {
	if p.Mode != "client" && p.Mode != "level" && p.Mode != "all" {
		return prepared
	}
	model := gjson.GetBytes(prepared, "model").String()
	target := strings.ToLower(strings.TrimSpace(p.ModelDefaults[realm+":"+model]))
	if model == "" || target == "" {
		return prepared
	}
	key := "reasoning_effort"
	effort := gjson.GetBytes(original, key)
	if !effort.Exists() {
		if camel := gjson.GetBytes(original, "reasoningEffort"); camel.Exists() {
			key, effort = "reasoningEffort", camel
		}
	}
	isOff := func(value string) bool {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "off", "none", "disabled":
			return true
		}
		return false
	}
	disabled := isOff(effort.String()) || isOff(gjson.GetBytes(original, "thinking.type").String()) || isOff(gjson.GetBytes(original, "thinking").String())
	if disabled && p.Mode != "all" {
		// Preserve explicit off even if the legacy global normalizer converted it to a positive effort.
		target = "off"
	} else if effort.Exists() && (p.Mode == "client" || (p.Mode == "level" && target == "off")) {
		return prepared
	}
	out, _ := sjson.DeleteBytes(prepared, "reasoning_effort")
	out, _ = sjson.DeleteBytes(out, "reasoningEffort")
	if target == "off" {
		out, _ = sjson.SetBytes(out, "thinking", map[string]string{"type": "disabled"})
		return out
	}
	if disabled {
		out, _ = sjson.SetBytes(out, "thinking", map[string]string{"type": "enabled"})
	}
	out, _ = sjson.SetBytes(out, key, target)
	return out
}
