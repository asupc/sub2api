//go:build unit

package service

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/qoder"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type qoderFinishCapture struct {
	mu      sync.Mutex
	bodies  [][]byte
	headers []http.Header
	paths   []string
	queries []string
}

func (c *qoderFinishCapture) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		c.mu.Lock()
		c.bodies = append(c.bodies, b)
		c.headers = append(c.headers, r.Header.Clone())
		c.paths = append(c.paths, r.URL.Path)
		c.queries = append(c.queries, r.URL.RawQuery)
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":"200"}`))
	}
}

func (c *qoderFinishCapture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bodies)
}

func TestQoderQueueFinishWireFormatHeadersAndSignature(t *testing.T) {
	gin.SetMode(gin.TestMode)
	capture := &qoderFinishCapture{}
	srv := httptest.NewServer(capture.handler(t))
	defer srv.Close()

	svc := &OpenAIGatewayService{}
	account := qoderTestAccount()
	began := time.Now().Add(-1500 * time.Millisecond).UnixMilli()
	meta := &qoderAttemptMeta{
		RequestSetID: "rsid-lease-1",
		ModelKey:     "model-<tag>&x",
		BeganMs:      began,
		GatewayBase:  srv.URL,
	}

	// 客户端 ctx 已取消也要能发出（context.WithoutCancel）。
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	require.True(t, svc.releaseQoderQueueLease(canceledCtx, account, meta))
	require.Equal(t, 1, capture.count())

	capture.mu.Lock()
	wire := string(capture.bodies[0])
	hdr := capture.headers[0]
	path := capture.paths[0]
	rawQuery := capture.queries[0]
	capture.mu.Unlock()

	require.Equal(t, "/algo/api/v2/service/ask/finish", path)
	require.Equal(t, "Encode=1", rawQuery)
	require.Equal(t, "application/json", hdr.Get("Content-Type"))
	require.Empty(t, hdr.Get("x-model-key"), "ask/finish 不应带 x-model-key")
	require.Equal(t, "application/json", hdr.Get("Accept"))
	require.True(t, strings.HasPrefix(hdr.Get("Authorization"), "Bearer COSY."), hdr.Get("Authorization"))
	require.Equal(t, "u-1001", hdr.Get("cosy-user"))

	// 双层结构：wire = QoderEncode({"payload": "<innerJSON>", "encodeVersion":"1"})
	decoded, err := qoder.QoderDecode(wire)
	require.NoError(t, err)
	var outer map[string]any
	require.NoError(t, json.Unmarshal(decoded, &outer))
	require.Equal(t, "1", outer["encodeVersion"])
	innerStr, ok := outer["payload"].(string)
	require.True(t, ok)
	// 内层为紧凑 JSON 且不转义 HTML，字段顺序与源一致。
	require.True(t, strings.HasPrefix(innerStr, `{"model_key":"model-<tag>&x","request_set_id":"rsid-lease-1","user_id":"u-1001","time_consumed":`), innerStr)
	var inner struct {
		ModelKey     string `json:"model_key"`
		RequestSetID string `json:"request_set_id"`
		UserID       string `json:"user_id"`
		TimeConsumed int64  `json:"time_consumed"`
	}
	require.NoError(t, json.Unmarshal([]byte(innerStr), &inner))
	require.Equal(t, "model-<tag>&x", inner.ModelKey)
	require.Equal(t, "rsid-lease-1", inner.RequestSetID)
	require.Equal(t, "u-1001", inner.UserID)
	require.GreaterOrEqual(t, inner.TimeConsumed, int64(1400))
	require.Less(t, inner.TimeConsumed, int64(60000))

	// 核对 COSY 签名绑定 wire body 与剥 /algo 后的 path。
	auth := strings.TrimPrefix(hdr.Get("Authorization"), "Bearer ")
	parts := strings.Split(auth, ".")
	require.Len(t, parts, 3)
	require.Equal(t, "COSY", parts[0])
	payloadRaw, err := base64.StdEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var signPayload map[string]string
	require.NoError(t, json.Unmarshal(payloadRaw, &signPayload))
	require.NotEmpty(t, signPayload["requestId"])
	require.Equal(t, qoder.COSYVersion, signPayload["cosyVersion"])
	sess, err := qoderCosySession(account)
	require.NoError(t, err)
	expectedSig := md5.Sum([]byte(parts[1] + "\n" + sess.CosyKey + "\n" + hdr.Get("cosy-date") + "\n" + wire + "\n" + "/api/v2/service/ask/finish"))
	require.Equal(t, hex.EncodeToString(expectedSig[:]), parts[2])
}

func TestQoderQueueFinishDisabledOrMissingRequestSetID(t *testing.T) {
	capture := &qoderFinishCapture{}
	srv := httptest.NewServer(capture.handler(t))
	defer srv.Close()

	svc := &OpenAIGatewayService{}
	account := qoderTestAccount()

	// 无 request_set_id 不发。
	require.False(t, svc.releaseQoderQueueLease(context.Background(), account, &qoderAttemptMeta{ModelKey: "m", GatewayBase: srv.URL}))
	require.Equal(t, 0, capture.count())

	t.Setenv("QD_QUEUE_PROTOCOL", "")
	for _, offVal := range []string{"0", "off", "OFF", "false", "no", "disable", "disabled"} {
		t.Setenv("QD_QUEUE_PROTOCOL", offVal)
		require.False(t, svc.releaseQoderQueueLease(context.Background(), account,
			&qoderAttemptMeta{RequestSetID: "rsid-x", GatewayBase: srv.URL}), "QD_QUEUE_PROTOCOL=%s", offVal)
	}
	require.Equal(t, 0, capture.count())
	t.Setenv("QD_QUEUE_PROTOCOL", "on")
	require.True(t, svc.releaseQoderQueueLease(context.Background(), account,
		&qoderAttemptMeta{RequestSetID: "rsid-on", BeganMs: time.Now().UnixMilli() - 500, GatewayBase: srv.URL}))
	require.Equal(t, 1, capture.count())
}

func TestQoderQueuedRejectHandlersReleaseLeaseBeforeCooldown(t *testing.T) {
	gin.SetMode(gin.TestMode)
	capture := &qoderFinishCapture{}
	srv := httptest.NewServer(capture.handler(t))
	defer srv.Close()

	prevRefresher := qoderRequestPathRefresher.Load()
	qoderRequestPathRefresher.Store(nil)
	defer qoderRequestPathRefresher.Store(prevRefresher)

	account := qoderTestAccount()
	repo := newQoderPolicyRepo()
	svc := &OpenAIGatewayService{accountRepo: repo}

	// 1. 建流前 HTTP 403 10605 路径（handleQoderUpstreamError）：元数据来自本次 req。
	wireBody := qoder.QoderEncode([]byte(`{"request_set_id":"rsid-http-1","model_config":{"key":"qmodel_k"}}`))
	httpReq := httptest.NewRequest(http.MethodPost, srv.URL+qoder.ChatPath, bytes.NewReader([]byte(wireBody)))
	// 模拟出站发送前 applyQoderChatTransport 的元数据挂载（要求实际命中 host 由 GatewayBase 注入）。
	attachQoderAttemptMetaToRequest(httpReq, []byte(wireBody), time.Now().Add(-800*time.Millisecond).UnixMilli())
	meta, ok := httpReq.Context().Value(qoderAttemptMetaCtxKey{}).(*qoderAttemptMeta)
	require.True(t, ok)
	meta.GatewayBase = srv.URL // 测试服务器地址指向 ask/finish
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), qoderAttemptMetaCtxKey{}, meta))

	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    httpReq,
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	upstreamDetail := []byte(`{"code":"10605","isQueued":true,"retryAfterSeconds":30}`)
	handled, foErr := svc.handleQoderUpstreamError(context.Background(), c, account, resp, upstreamDetail, "queued", "auto")
	require.True(t, handled)
	require.NotNil(t, foErr)
	require.Equal(t, 1, capture.count(), "HTTP 10605 必须触发 ask/finish 释放")
	_, cooled := repo.rateLimited[account.ID]
	require.True(t, cooled, "释放租约后仍保留冷却语义")
	_ = wireBody

	// 2. 流内错误路径（handleQoderWrappedStreamError）：同样释放且不改换号冷却。
	wireBody2 := qoder.QoderEncode([]byte(`{"request_set_id":"rsid-stream-1","model_config":{"key":"stream_model"}}`))
	streamReq := httptest.NewRequest(http.MethodPost, srv.URL+qoder.ChatPath, bytes.NewReader([]byte(wireBody2)))
	attachQoderAttemptMetaToRequest(streamReq, []byte(wireBody2), time.Now().Add(-500*time.Millisecond).UnixMilli())
	smeta := streamReq.Context().Value(qoderAttemptMetaCtxKey{}).(*qoderAttemptMeta)
	smeta.GatewayBase = srv.URL
	sresp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    streamReq,
	}
	errOut := svc.handleQoderWrappedStreamError(context.Background(), account, sresp, "stream_model",
		errors.New(`{"code":"10605","isQueued":true,"retryAfterSeconds":30}`))
	require.NoError(t, errOut)
	require.Equal(t, 2, capture.count(), "流内 10605 必须触发 ask/finish 释放")

	// 校验两次释放各自对应自己的 request_set_id（并发/多 attempt 不串数据）。
	capture.mu.Lock()
	defer capture.mu.Unlock()
	d1, err := qoder.QoderDecode(string(capture.bodies[0]))
	require.NoError(t, err)
	var o1 map[string]any
	require.NoError(t, json.Unmarshal(d1, &o1))
	require.Contains(t, o1["payload"].(string), `"request_set_id":"rsid-http-1"`)
	require.Contains(t, o1["payload"].(string), `"model_key":"qmodel_k"`)

	d2, err := qoder.QoderDecode(string(capture.bodies[1]))
	require.NoError(t, err)
	var o2 map[string]any
	require.NoError(t, json.Unmarshal(d2, &o2))
	require.Contains(t, o2["payload"].(string), `"request_set_id":"rsid-stream-1"`)
}

func TestQoderAttemptMetaFromBodyAndGinContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := qoderTestAccount()
	origBody := []byte(`{"model":"qmodel","messages":[{"role":"user","content":"hi"}]}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	wire, err := applyQoderChatBody(account, origBody, "sess-lease-test", c)
	require.NoError(t, err)
	stored, ok := c.Get(qoderAttemptMetaGinKey)
	require.True(t, ok, "applyQoderChatBody 应把元数据写入 gin.Context")
	meta := stored.(*qoderAttemptMeta)

	// 与 QoderDecode 验证一致：wire body 内的 request_set_id 与 model_config.key。
	raw, err := qoder.QoderDecode(string(wire))
	require.NoError(t, err)
	var obj map[string]any
	require.NoError(t, json.Unmarshal(raw, &obj))
	require.Equal(t, obj["request_set_id"], meta.RequestSetID)
	require.Equal(t, obj["model_config"].(map[string]any)["key"], meta.ModelKey)
	require.NotEmpty(t, meta.RequestSetID)
}
