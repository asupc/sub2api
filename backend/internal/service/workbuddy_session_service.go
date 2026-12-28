package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
)

const workbuddySessionExtraKey = "wb_session"

// Only redacted diagnostics belong in account.extra. No tokens, response bodies or URLs.
type workbuddySessionState struct {
	Fingerprint     string `json:"fingerprint"`
	State           string `json:"state"`
	Reported        bool   `json:"reported"`
	LastHeartbeatAt int64  `json:"last_heartbeat_at"`
	NextHeartbeatAt int64  `json:"next_heartbeat_at"`
	IntervalSeconds int64  `json:"interval_seconds"`
	Failures        int    `json:"failures"`
	HTTPStatus      int    `json:"http_status"`
	Code            int    `json:"code"`
}

func loadWorkbuddySession(account *Account) workbuddySessionState {
	var state workbuddySessionState
	if account != nil {
		raw, _ := json.Marshal(account.Extra[workbuddySessionExtraKey])
		_ = json.Unmarshal(raw, &state)
	}
	return state
}

func workbuddySessionEligible(account *Account) bool {
	return account != nil && account.Platform == PlatformWorkbuddy && account.Type == AccountTypeOAuth &&
		account.IsActive() && !account.IsCredentialShadow() && !workbuddyExplicitlyRejected(account)
}

func workbuddySessionDue(account *Account, now time.Time) bool {
	if !workbuddySessionEligible(account) {
		return false
	}
	cred, err := parseWorkbuddyCredentials(account)
	if err != nil {
		return false
	}
	state := loadWorkbuddySession(account)
	if state.Fingerprint != cred.SessionFingerprint() {
		return true
	}
	if state.State == "revoked" {
		return false
	}
	return state.NextHeartbeatAt <= now.Unix()
}

// Run under the existing ops account lock, reloading before network I/O. Probes
// never directly write credentials, disable accounts, or re-enable disabled rows.
// A plain 401 may renew credentials through the existing refresh coordinator.
func (s *WorkbuddyOpsService) runSession(ctx context.Context, account *Account) (string, error) {
	if account == nil {
		return "", errors.New("WorkBuddy session account is nil")
	}
	fresh, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil {
		return "", fmt.Errorf("load WorkBuddy session account: %w", err)
	}
	if !workbuddySessionEligible(fresh) {
		return "session presence skipped: account inactive or not OAuth", nil
	}
	cred, err := parseWorkbuddyCredentials(fresh)
	if err != nil {
		return "", errors.New("WorkBuddy session credentials incomplete")
	}
	state := loadWorkbuddySession(fresh)
	fp := cred.SessionFingerprint()
	if state.Fingerprint != fp {
		state = workbuddySessionState{Fingerprint: fp}
	}
	if state.State == "revoked" {
		return "session revoked: reauthorization required", nil
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	// Manual probes obey upstream backoff too.
	if state.NextHeartbeatAt > now.Unix() {
		return "session presence waiting for next interval", nil
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, 30*time.Second)
	defer cancelProbe()
	proxyURL, err := s.oauthService.proxyURL(probeCtx, fresh.ProxyID)
	if err != nil {
		return "", err
	}
	client := newWorkbuddyUpstreamClient(proxyURL, 15*time.Second)
	if !state.Reported {
		err = client.ReportSession(probeCtx, cred)
		if err == nil {
			state.Reported = true
		}
	}
	var reportErr *workbuddy.SessionPresenceError
	// Older deployments may implement heartbeat but not report yet.
	if errors.As(err, &reportErr) && (reportErr.Status == 404 || reportErr.Status == 501) {
		err = nil
	}
	var delay time.Duration
	if err == nil {
		delay, err = client.SessionHeartbeat(probeCtx, cred)
	}
	// Compute the next deadline from response completion, not request start.
	now = time.Now()
	if s.now != nil {
		now = s.now()
	}
	if err == nil {
		if delay < time.Minute {
			delay = time.Minute
		}
		state.State = "active"
		state.LastHeartbeatAt = now.Unix()
		state.IntervalSeconds = int64(delay / time.Second)
		state.Failures = 0
		state.HTTPStatus, state.Code = 0, 0
	} else {
		state.Failures++
		state.State = "error"
		delay = time.Minute
		for i := 1; i < state.Failures && delay < 5*time.Minute; i++ {
			delay *= 2
		}
		if delay > 5*time.Minute {
			delay = 5 * time.Minute
		}
		var upstream *workbuddy.SessionPresenceError
		if errors.As(err, &upstream) {
			state.HTTPStatus, state.Code = upstream.Status, upstream.Code
			switch {
			case upstream.Revoked:
				state.State = "revoked"
			case upstream.Status == http.StatusUnauthorized:
				state.State = "unauthorized"
				delay = 5 * time.Minute
			case upstream.Status == http.StatusNotFound || upstream.Status == http.StatusNotImplemented:
				state.State = "unsupported"
				delay = 30 * time.Minute
			}
			if upstream.RetryAfter > delay {
				delay = upstream.RetryAfter
			}
		}
	}
	if state.State == "unauthorized" && s.oauthService != nil && s.oauthService.refreshAPI != nil &&
		!workbuddyRTBackoffActive(fresh, cred.RefreshToken, now) {
		result, refreshErr := s.oauthService.refreshAPI.RefreshIfNeeded(withWorkbuddyForcedRefresh(ctx), fresh, s.oauthService.refresher, 0)
		if refreshErr == nil && !result.LockHeld && result.Account != nil && workbuddyTokensChanged(fresh, result.Account) {
			return "session access token renewed; presence will be re-reported", nil
		}
	}
	state.NextHeartbeatAt = now.Add(delay).Unix()
	if state.State == "revoked" {
		state.NextHeartbeatAt = 0
	}
	// Discard a result from credentials replaced by an in-flight reauthorization.
	current, getErr := s.accountRepo.GetByID(ctx, account.ID)
	if getErr != nil {
		return "", getErr
	}
	currentCred, parseErr := parseWorkbuddyCredentials(current)
	if parseErr != nil || !workbuddySessionEligible(current) || currentCred.SessionFingerprint() != fp {
		return "session observation discarded: account changed", nil
	}
	raw, _ := json.Marshal(state)
	var value map[string]any
	_ = json.Unmarshal(raw, &value)
	if saveErr := s.accountRepo.UpdateExtra(ctx, account.ID, map[string]any{workbuddySessionExtraKey: value}); saveErr != nil {
		return "", saveErr
	}
	if account.Extra == nil {
		account.Extra = map[string]any{}
	}
	account.Extra[workbuddySessionExtraKey] = value
	if state.State == "revoked" {
		return "", fmt.Errorf("WorkBuddy session revoked (HTTP %d, code=%d); reauthorization required", state.HTTPStatus, state.Code)
	}
	if err != nil {
		return "", fmt.Errorf("WorkBuddy session %s (HTTP %d, code=%d); next probe in %ds", state.State, state.HTTPStatus, state.Code, int64(delay/time.Second))
	}
	return fmt.Sprintf("session heartbeat active; reported=%t; next probe in %ds", state.Reported, state.IntervalSeconds), nil
}
