// Session presence protocol ported semantically from workbuddy2api-hub wb_accounts.py.
package workbuddy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	sessionAuthUAFormat  = "WorkBuddy/%s"
	sessionReportPath    = "/v2/plugin/auth/sessions/report"
	sessionHeartbeatPath = "/v2/plugin/auth/sessions/heartbeat"
	sessionDeviceName    = "WorkBuddy-Desktop"
)

// SessionDeviceID preserves the login identity. Older imported accounts receive a
// stable per-realm/account ID, never a different random ID on every heartbeat.
func (c Credentials) SessionDeviceID() string {
	if c.DeviceID != "" {
		return c.DeviceID
	}
	sum := sha256.Sum256([]byte(c.RealmNormalized() + ":" + c.UID + ":device"))
	return hex.EncodeToString(sum[:16])
}

// SessionFingerprint is a one-way key, not a credential or an authorization check.
func (c Credentials) SessionFingerprint() string {
	raw, _ := json.Marshal([]string{c.RealmNormalized(), c.UID, c.EnterpriseID,
		c.SessionDeviceID(), c.AccessToken, clientVersion(c)})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func deviceReportHeaders(req *http.Request, id string) {
	// Reject control bytes rather than forwarding an imported value into a header.
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 256 {
		return
	}
	for _, ch := range id {
		if ch < 33 || ch > 126 {
			return
		}
	}
	req.Header.Set("X-Device-Id", id)
	req.Header.Set("X-Channel-Device-Id", id)
	req.Header.Set("X-Device-Name", url.PathEscape(sessionDeviceName))
}

func authUserAgent(cred Credentials) string {
	if cred.UserAgent != "" {
		return cred.UserAgent
	}
	return fmt.Sprintf(sessionAuthUAFormat, clientVersion(cred))
}

func sessionHeaders(req *http.Request, cred Credentials, report bool) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	req.Header.Set("User-Agent", authUserAgent(cred))
	domain := cred.Domain
	if domain == "" {
		if cred.IsGlobal() {
			domain = "www.workbuddy.ai"
		} else {
			domain = "copilot.tencent.com"
		}
	}
	req.Header.Set("X-Domain", domain)
	injectClientIdentityHeaders(req, cred)
	if cred.DeviceToken != "" {
		req.Header.Set("X-Device-Token", cred.DeviceToken)
	}
	if report {
		deviceReportHeaders(req, cred.SessionDeviceID())
	}
}

// SessionPresenceError carries only redacted diagnostics. A plain 401 is not
// evidence of refresh-token revocation; callers must not disable the account.
type SessionPresenceError struct {
	Status     int
	Code       int
	Revoked    bool
	RetryAfter time.Duration
}

func (e *SessionPresenceError) Error() string {
	return fmt.Sprintf("WorkBuddy session presence failed (HTTP %d, code=%d, revocation_confirmed=%t)", e.Status, e.Code, e.Revoked)
}

func explicitSessionRevocation(status int, raw []byte) bool {
	if status != http.StatusUnauthorized {
		return false
	}
	var obj struct {
		Msg      string `json:"msg"`
		Message  string `json:"message"`
		External bool   `json:"externalRevocation"`
		Data     struct {
			External bool `json:"externalRevocation"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	msg := strings.ToLower(obj.Msg + " " + obj.Message)
	return obj.External || obj.Data.External || strings.Contains(msg, "refresh token revoked") || strings.Contains(msg, "refresh_token_revoked") || strings.Contains(msg, "token has been revoked")
}

func (c *Client) sessionPresence(ctx context.Context, cred Credentials, path string) (apiEnvelope, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatBase(cred)+path, strings.NewReader("{}"))
	if err != nil {
		return apiEnvelope{}, err
	}
	sessionHeaders(req, cred, path == sessionReportPath)
	env, raw, err := c.doJSONRaw(ctx, req)
	if err == nil {
		return env, nil
	}
	var upstream *Error
	if errors.As(err, &upstream) {
		var body struct {
			Code int `json:"code"`
		}
		_ = json.Unmarshal(raw, &body)
		return env, &SessionPresenceError{Status: upstream.Status, Code: body.Code, Revoked: explicitSessionRevocation(upstream.Status, raw), RetryAfter: upstream.RetryAfter}
	}
	// Network/parse errors may contain URLs or upstream body: never persist them.
	return env, &SessionPresenceError{}
}

func (c *Client) ReportSession(ctx context.Context, cred Credentials) error {
	_, err := c.sessionPresence(ctx, cred, sessionReportPath)
	return err
}

// SessionHeartbeat honors server timing within safe bounds. The scheduler may
// poll more slowly, but must never poll faster than the returned interval.
func (c *Client) SessionHeartbeat(ctx context.Context, cred Credentials) (time.Duration, error) {
	env, err := c.sessionPresence(ctx, cred, sessionHeartbeatPath)
	if err != nil {
		return 0, err
	}
	var body struct {
		Next json.Number `json:"next_heartbeat_seconds"`
	}
	_ = json.Unmarshal(env.Data, &body)
	if body.Next == "" {
		_ = json.Unmarshal(env.NextHeartbeatSeconds, &body.Next)
	}
	n, _ := body.Next.Float64()
	if n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return time.Minute, nil
	}
	if n < 10 {
		n = 10
	}
	if n > 3600 {
		n = 3600
	}
	return time.Duration(n) * time.Second, nil
}
