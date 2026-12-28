//go:build unit

package workbuddy

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSessionPresenceProtocol(t *testing.T) {
	cred := Credentials{AccessToken: "private-at", RefreshToken: "private-rt", UID: "uid", Realm: RealmGlobal, DeviceID: "login-device"}
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		require.Equal(t, "POST", r.Method)
		body, _ := io.ReadAll(r.Body)
		require.Equal(t, "{}", string(body))
		require.Equal(t, "Bearer private-at", r.Header.Get("Authorization"))
		require.Empty(t, r.Header.Get("X-Refresh-Token"))
		require.Equal(t, "workbuddy-ai", r.Header.Get("X-Client-Product"))
		if r.URL.Path == sessionReportPath {
			require.Equal(t, "login-device", r.Header.Get("X-Device-Id"))
			require.Equal(t, "login-device", r.Header.Get("X-Channel-Device-Id"))
			require.Equal(t, sessionDeviceName, r.Header.Get("X-Device-Name"))
		} else {
			require.Empty(t, r.Header.Get("X-Device-Id"))
		}
		fmt.Fprint(w, `{"code":0,"data":{"next_heartbeat_seconds":123}}`)
	}))
	defer srv.Close()
	client := newTestClient(srv)
	require.NoError(t, client.ReportSession(context.Background(), cred))
	delay, err := client.SessionHeartbeat(context.Background(), cred)
	require.NoError(t, err)
	require.Equal(t, 123*time.Second, delay)
	require.Equal(t, []string{sessionReportPath, sessionHeartbeatPath}, paths)
}

func TestSessionHeartbeatTiming(t *testing.T) {
	for _, tc := range []struct {
		body string
		want time.Duration
	}{
		{`{"code":0,"next_heartbeat_seconds":90}`, 90 * time.Second},
		{`{"code":0,"next_heartbeat_seconds":true}`, time.Minute},
		{`{"code":0,"data":{"next_heartbeat_seconds":1}}`, 10 * time.Second},
		{`{"code":0,"data":{"next_heartbeat_seconds":999999}}`, time.Hour},
		{`{"code":0,"data":{"next_heartbeat_seconds":-1}}`, time.Minute},
		{`{"code":0,"data":{"next_heartbeat_seconds":true}}`, time.Minute},
		{`{"code":0,"data":{"next_heartbeat_seconds":"NaN"}}`, time.Minute},
		{`{"code":0,"data":{}}`, time.Minute},
	} {
		t.Run(tc.body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) }))
			defer srv.Close()
			got, err := newTestClient(srv).SessionHeartbeat(context.Background(), cnCred())
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestSessionPresenceDiagnosticsRedacted(t *testing.T) {
	for _, tc := range []struct {
		status  int
		body    string
		revoked bool
	}{
		{401, `{"code":12153,"msg":"unauthorized","requestId":"secret"}`, false},
		{401, `{"data":{"externalRevocation":true},"secret":"private"}`, true},
		{401, `{"externalRevocation":false,"requestId":"externalRevocation"}`, false},
		{401, `{"msg":"refresh token revoked"}`, true},
		{503, `{"msg":"refresh token revoked"}`, false},
		{404, `{"msg":"secret"}`, false},
		{200, `{"code":17,"msg":"secret"}`, false},
	} {
		t.Run(fmt.Sprint(tc.status, tc.body), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
			defer srv.Close()
			err := newTestClient(srv).ReportSession(context.Background(), cnCred())
			var presence *SessionPresenceError
			require.ErrorAs(t, err, &presence)
			require.Equal(t, tc.revoked, presence.Revoked)
			require.NotContains(t, err.Error(), "secret")
			require.NotContains(t, err.Error(), "private")
		})
	}
}

func TestSessionIdentityRoundTrip(t *testing.T) {
	a := cnCred()
	a.DeviceID = "login-device"
	b, err := ParseCredentials(a.ToMap())
	require.NoError(t, err)
	require.Equal(t, a.DeviceID, b.SessionDeviceID())
	require.Equal(t, a.SessionFingerprint(), b.SessionFingerprint())
	b.AccessToken = "rotated"
	require.NotEqual(t, a.SessionFingerprint(), b.SessionFingerprint())
	a.DeviceID = ""
	b = a
	require.Equal(t, a.SessionDeviceID(), b.SessionDeviceID())
	b.Realm = RealmGlobal
	require.NotEqual(t, a.SessionDeviceID(), b.SessionDeviceID())
}

func TestTokenExpiryJWTAndOverflow(t *testing.T) {
	now := time.Unix(1700000000, 0)
	jwt := "e30." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1700003600}`)) + ".sig"
	require.Equal(t, int64(1700003600), tokenExpiry(jwt, 5184000, now, 0))
	require.Equal(t, int64(1700000300), tokenExpiry(jwt, 300, now, 0))
	require.Equal(t, int64(17), tokenExpiry("opaque", math.MaxInt64, now, 17))
	cred, err := ParseCredentials(map[string]string{"access_token": jwt, "expires_at": "1800000000"})
	require.NoError(t, err)
	require.Equal(t, int64(1700003600), cred.ExpiresAt)
}

func TestDeviceLoginPreservesReportedDeviceID(t *testing.T) {
	var device string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			device = r.Header.Get("X-Device-Id")
			require.NotEmpty(t, device)
			require.Equal(t, device, r.Header.Get("X-Channel-Device-Id"))
			fmt.Fprint(w, `{"code":0,"data":{"state":"st-123","authUrl":"https://example.invalid"}}`)
		case "/v2/plugin/auth/token":
			fmt.Fprint(w, `{"code":0,"data":{"accessToken":"opaque","refreshToken":"rt"}}`)
		default:
			fmt.Fprint(w, `{"code":0,"data":{"uid":"uid"}}`)
		}
	}))
	defer srv.Close()
	dl, restore := newTestDeviceLogin(srv.URL, time.Now)
	defer restore()
	_, state, err := dl.Start(context.Background(), RealmCN)
	require.NoError(t, err)
	cred, err := dl.Poll(context.Background(), state)
	require.NoError(t, err)
	require.Equal(t, device, cred.DeviceID)
	require.Zero(t, cred.ExpiresAt, "missing expiresIn is unknown, not already expired")
}

func TestRefreshTokenNestedDataAndJWTExpiry(t *testing.T) {
	token := "e30." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1700003600}`)) + ".sig"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"code":0,"data":{"data":{"accessToken":%q,"refreshToken":"next","expiresIn":5184000}}}`, token)
	}))
	defer srv.Close()
	client := newTestClient(srv)
	client.now = func() time.Time { return time.Unix(1700000000, 0) }
	cred := cnCred()
	cred.DeviceID = "same-device"
	cred.RefreshToken = "old-refresh"
	refreshed, err := client.RefreshToken(context.Background(), cred)
	require.NoError(t, err)
	require.Equal(t, "next", refreshed.RefreshToken)
	require.Equal(t, "same-device", refreshed.DeviceID)
	require.Equal(t, int64(1700003600), refreshed.ExpiresAt)
}
