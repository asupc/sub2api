//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWorkbuddySessionReportHeartbeatAndDue(t *testing.T) {
	account := wbWorkbuddyAccount()
	repo := &wbRepoRecorder{account: account}
	now := time.Now().Truncate(time.Second)
	svc := NewWorkbuddyOpsService(repo, NewWorkbuddyOAuthService(repo, nil), nil, time.Minute)
	svc.now = func() time.Time { return now }
	reports, beats := 0, 0
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v2/plugin/auth/sessions/report":
			reports++
		case "/v2/plugin/auth/sessions/heartbeat":
			beats++
		default:
			t.Fatalf("unexpected endpoint %s", r.URL.Path)
		}
		return wbJSONResponse(200, `{"code":0,"data":{"next_heartbeat_seconds":120}}`), nil
	})
	require.True(t, workbuddySessionDue(account, now))
	note, err := svc.runSession(context.Background(), account)
	require.NoError(t, err)
	require.Contains(t, note, "heartbeat active")
	state := loadWorkbuddySession(account)
	require.Equal(t, "active", state.State)
	require.True(t, state.Reported)
	require.Equal(t, now.Add(120*time.Second).Unix(), state.NextHeartbeatAt)
	require.False(t, workbuddySessionDue(account, now))
	_, err = svc.runSession(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 1, reports)
	require.Equal(t, 1, beats, "manual probes respect timing")
	now = now.Add(120 * time.Second)
	_, err = svc.runSession(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 1, reports)
	require.Equal(t, 2, beats)
	account.Credentials["access_token"] = "rotated"
	require.True(t, workbuddySessionDue(account, now), "new credentials reset presence")
	_, err = svc.runSession(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 2, reports)
	require.Equal(t, 3, beats)
}

func TestWorkbuddySessionErrorsAreNonTerminal(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		body, state string
		delay       time.Duration
	}{
		{"unauthorized", 401, `{"code":12153,"msg":"secret"}`, "unauthorized", 5 * time.Minute},
		{"revoked", 401, `{"data":{"externalRevocation":true},"msg":"secret"}`, "revoked", 0},
		{"unsupported", 404, `{"msg":"secret"}`, "unsupported", 30 * time.Minute},
		{"server", 503, `{"msg":"secret"}`, "error", time.Minute},
		{"business", 200, `{"code":99,"msg":"secret"}`, "error", time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := wbWorkbuddyAccount()
			repo := &wbRepoRecorder{account: account}
			now := time.Now().Truncate(time.Second)
			svc := NewWorkbuddyOpsService(repo, NewWorkbuddyOAuthService(repo, nil), nil, time.Minute)
			svc.now = func() time.Time { return now }
			// Report succeeded already, test heartbeat classification itself.
			cred, err := parseWorkbuddyCredentials(account)
			require.NoError(t, err)
			account.Extra[workbuddySessionExtraKey] = workbuddySessionState{Fingerprint: cred.SessionFingerprint(), Reported: true}
			wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) { return wbJSONResponse(tc.status, tc.body), nil })
			_, err = svc.runSession(context.Background(), account)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secret")
			state := loadWorkbuddySession(account)
			require.Equal(t, tc.state, state.State)
			if tc.delay == 0 {
				require.Zero(t, state.NextHeartbeatAt)
				require.False(t, workbuddySessionDue(account, now.Add(time.Hour)))
			} else {
				require.Equal(t, now.Add(tc.delay).Unix(), state.NextHeartbeatAt)
			}
			require.Empty(t, repo.setErrors)
			require.Equal(t, StatusActive, account.Status)
			require.Empty(t, repo.updateCreds, "heartbeat must not rewrite credentials")
		})
	}
}

func TestWorkbuddySessionNetworkBackoff(t *testing.T) {
	account := wbWorkbuddyAccount()
	repo := &wbRepoRecorder{account: account}
	now := time.Now().Truncate(time.Second)
	svc := NewWorkbuddyOpsService(repo, nil, nil, time.Minute)
	svc.now = func() time.Time { return now }
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("private token in network error")
	})
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		_, err := svc.runSession(context.Background(), account)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "private")
		require.Equal(t, now.Add(wait).Unix(), loadWorkbuddySession(account).NextHeartbeatAt)
		now = now.Add(wait)
	}
}

func TestWorkbuddySessionSkipsInactiveAndStale(t *testing.T) {
	for _, status := range []string{StatusDisabled, StatusError} {
		account := wbWorkbuddyAccount()
		account.Status = status
		repo := &wbRepoRecorder{account: account}
		svc := NewWorkbuddyOpsService(repo, nil, nil, time.Minute)
		wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
			t.Fatal("inactive account must not be probed")
			return nil, nil
		})
		require.False(t, workbuddySessionDue(account, time.Now()))
		_, err := svc.runSession(context.Background(), account)
		require.NoError(t, err)
	}
	account := wbWorkbuddyAccount()
	repo := &wbRepoRecorder{account: account}
	svc := NewWorkbuddyOpsService(repo, nil, nil, time.Minute)
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v2/plugin/auth/sessions/heartbeat" {
			account.Credentials["access_token"] = "new-login"
		}
		return wbJSONResponse(200, `{"code":0,"data":{}}`), nil
	})
	note, err := svc.runSession(context.Background(), account)
	require.NoError(t, err)
	require.Contains(t, note, "discarded")
	require.Empty(t, repo.updateExtras)
}

func TestWorkbuddyKeepaliveDoesNotForceRotationOrClearBackoff(t *testing.T) {
	account := wbWorkbuddyAccount()
	repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
	oauth := wbOAuthForRefresh(repo, &wbRefreshCache{})
	svc := &WorkbuddyOpsService{oauthService: oauth}
	calls := 0
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return wbJSONResponse(200, `{"code":0,"data":{"accessToken":"next"}}`), nil
	})
	_, err := svc.runKeepalive(context.Background(), account)
	require.NoError(t, err)
	require.Zero(t, calls, "healthy tokens are not rotated daily")
	account.Credentials["expires_at"] = time.Now().Unix()
	oauth.setWorkbuddyRTBackoff(context.Background(), account, account.GetCredential("refresh_token"))
	_, err = svc.runKeepalive(context.Background(), account)
	require.ErrorIs(t, err, ErrWorkbuddyRTBackoffActive)
	require.Zero(t, calls, "auto task must respect the rejected-token backoff")
	require.True(t, workbuddyRTBackoffActive(account, account.GetCredential("refresh_token"), time.Now()))
}

func TestWorkbuddySession401RefreshesWithoutClearingBackoff(t *testing.T) {
	for _, rejectBackoff := range []bool{false, true} {
		t.Run(map[bool]string{false: "renew", true: "backoff"}[rejectBackoff], func(t *testing.T) {
			account := wbWorkbuddyAccount()
			repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
			oauth := wbOAuthForRefresh(repo, &wbRefreshCache{})
			svc := NewWorkbuddyOpsService(repo, oauth, nil, time.Minute)
			if rejectBackoff {
				oauth.setWorkbuddyRTBackoff(context.Background(), account, account.GetCredential("refresh_token"))
			}
			rotations := 0
			wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v2/plugin/auth/token/refresh" {
					rotations++
					return wbJSONResponse(200, `{"code":0,"data":{"accessToken":"renewed","refreshToken":"new-rt","expiresIn":7200}}`), nil
				}
				return wbJSONResponse(401, `{"code":12153,"msg":"unauthorized"}`), nil
			})
			note, err := svc.runSession(context.Background(), account)
			if rejectBackoff {
				require.Error(t, err)
				require.Zero(t, rotations)
				require.True(t, workbuddyRTBackoffActive(account, account.GetCredential("refresh_token"), time.Now()))
			} else {
				require.NoError(t, err)
				require.Equal(t, 1, rotations)
				require.Contains(t, note, "renewed")
				require.Equal(t, "new-rt", repo.account.GetCredential("refresh_token"))
			}
		})
	}
}

func TestWorkbuddySessionReportUnsupportedDoesNotBlockHeartbeat(t *testing.T) {
	account := wbWorkbuddyAccount()
	repo := &wbRepoRecorder{account: account}
	svc := NewWorkbuddyOpsService(repo, nil, nil, time.Minute)
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v2/plugin/auth/sessions/report" {
			return wbJSONResponse(404, `{}`), nil
		}
		return wbJSONResponse(200, `{"code":0,"data":{"next_heartbeat_seconds":300}}`), nil
	})
	_, err := svc.runSession(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "active", loadWorkbuddySession(account).State)
	require.False(t, loadWorkbuddySession(account).Reported)
}

func TestWorkbuddySessionHonorsRetryAfter(t *testing.T) {
	account := wbWorkbuddyAccount()
	repo := &wbRepoRecorder{account: account}
	svc := NewWorkbuddyOpsService(repo, nil, nil, time.Minute)
	now := time.Now().Truncate(time.Second)
	svc.now = func() time.Time { return now }
	wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) {
		resp := wbJSONResponse(429, `{"msg":"rate limited"}`)
		resp.Header.Set("Retry-After", "900")
		return resp, nil
	})
	_, err := svc.runSession(context.Background(), account)
	require.Error(t, err)
	require.Equal(t, now.Add(15*time.Minute).Unix(), loadWorkbuddySession(account).NextHeartbeatAt)
	require.False(t, workbuddySessionDue(account, now.Add(10*time.Minute)))
}

func TestWorkbuddyIntermediaryRefreshErrorsDoNotExpireAccount(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{401, `<html><title>401 Authorization Required</title></html>`},
		{403, `<html>Forbidden</html>`},
		{403, `{"code":14099,"msg":"denied"}`},
	} {
		t.Run(http.StatusText(tc.status)+tc.body, func(t *testing.T) {
			account := wbWorkbuddyAccount()
			repo := &wbRefreshRepo{wbRepoRecorder: &wbRepoRecorder{account: account}}
			oauth := wbOAuthForRefresh(repo, &wbRefreshCache{})
			wbStubClientFactory(t, func(r *http.Request) (*http.Response, error) { return wbJSONResponse(tc.status, tc.body), nil })
			_, err := oauth.RefreshAccountToken(context.Background(), account)
			require.Error(t, err)
			require.Equal(t, StatusActive, account.Status)
			require.Empty(t, repo.setErrors)
			require.False(t, workbuddyRTBackoffActive(account, account.GetCredential("refresh_token"), time.Now()))
			require.Empty(t, repo.updateCreds)
		})
	}
}

func TestWorkbuddySessionTaskDueUsesLifecycleAndPlatformOverride(t *testing.T) {
	account := wbWorkbuddyAccount()
	repo := &wbRepoRecorder{account: account}
	svc := NewWorkbuddyOpsService(repo, nil, nil, time.Minute)
	now := time.Now().Truncate(time.Second)
	var task PlatformOpsTask
	for _, candidate := range svc.Tasks() {
		if candidate.ID == "session" {
			task = candidate
		}
	}
	require.True(t, svc.taskDue(account, task, now))
	cred, err := parseWorkbuddyCredentials(account)
	require.NoError(t, err)
	account.Extra[workbuddySessionExtraKey] = workbuddySessionState{Fingerprint: cred.SessionFingerprint(), NextHeartbeatAt: now.Add(time.Minute).Unix()}
	require.False(t, svc.taskDue(account, task, now), "never probe before server deadline")
	account.Extra[workbuddySessionExtraKey] = workbuddySessionState{Fingerprint: cred.SessionFingerprint(), NextHeartbeatAt: now.Add(-time.Second).Unix()}
	require.NoError(t, SaveOpsState(context.Background(), repo, account, "session", OpsStateEntry{LastRun: now.Add(-2 * time.Minute), NextRun: now.Add(10 * time.Minute)}))
	require.True(t, svc.taskDue(account, task, now), "lifecycle backoff owns schedule, not generic daily retry")
	task.Interval = 5 * time.Minute
	require.False(t, svc.taskDue(account, task, now), "platform config may slow probes")
	account.Status = StatusDisabled
	require.False(t, svc.taskDue(account, task, now.Add(time.Hour)))
}
