package service

// qoder_queue_lease.go Qoder 10605 排队租约释放（移植 qoder2api-hub 937aedb
// _queue_finish_lease）：POST {gateway}/algo/api/v2/service/ask/finish?Encode=1，
// best-effort、失败静默。只在既有「冷却 + 换号」语义之前顺带归还上游队列租约，
// 不实现 queue/status 轮询（用户未选 Q7）。
//
// 并发与多 attempt 元数据来源：applyQoderChatTransport 把本次实际发出体的
// request_set_id / model_key / began_ms 挂到本次 *http.Request 的 Context 上
// （每次 attempt 独立，随 qoderNextGatewayRequest 换主机重试一并继承），
// 错误处理侧优先从 resp.Request.Context() 读取（多账号换号与并发请求互不串数据），
// 也支持 gin.Context 与 GetBody 解码兜底。发送网络请求一律经账号代理构造的
// newQoderHTTPClient，并使用 context.WithoutCancel 防止客户端断开导致发不出。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/qoder"
	"github.com/gin-gonic/gin"
)

// qoderAttemptMeta 一次实际发往 Qoder 的 agent_chat 请求元数据（排队租约用）。
type qoderAttemptMeta struct {
	RequestSetID string
	ModelKey     string
	BeganMs      int64
	// GatewayBase 本次请求实际命中的网关基址（scheme://host）；为空时取
	// GatewayCandidatesFor 首选。测试可注入 httptest.Server 地址。
	GatewayBase string
}

type qoderAttemptMetaCtxKey struct{}

const qoderAttemptMetaGinKey = "sub2api_qoder_queue_attempt_meta"

// qoderQueueProtocolEnabled QD_QUEUE_PROTOCOL（默认开；
// 0/off/false/no/disable/disabled 关闭，忽略大小写）。
func qoderQueueProtocolEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("QD_QUEUE_PROTOCOL"))) {
	case "0", "off", "false", "no", "disable", "disabled":
		return false
	}
	return true
}

// qoderQueueAttemptMetaFromWireBody 从 qoder_encode 后的出站体解码提取
// request_set_id 与 model_key（model_config.key 优先，回落 business.model_key），
// 保证与实际发出字节一致。beganMs <= 0 时取当前时间。
func qoderQueueAttemptMetaFromWireBody(encoded []byte, beganMs int64, gatewayBase string) *qoderAttemptMeta {
	decoded, err := qoder.QoderDecode(string(encoded))
	if err != nil {
		return nil
	}
	var obj map[string]any
	if json.Unmarshal(decoded, &obj) != nil {
		return nil
	}
	rsid, _ := obj["request_set_id"].(string)
	modelKey := ""
	if mc, ok := obj["model_config"].(map[string]any); ok {
		modelKey, _ = mc["key"].(string)
	}
	if modelKey == "" {
		if biz, ok := obj["business"].(map[string]any); ok {
			modelKey, _ = biz["model_key"].(string)
		}
	}
	if beganMs <= 0 {
		beganMs = time.Now().UnixMilli()
	}
	return &qoderAttemptMeta{
		RequestSetID: rsid,
		ModelKey:     modelKey,
		BeganMs:      beganMs,
		GatewayBase:  strings.TrimRight(gatewayBase, "/"),
	}
}

// qoderGatewayBaseOfURL 提取请求 URL 的 scheme://host 基址。
func qoderGatewayBaseOfURL(u *url.URL) string {
	if u == nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// attachQoderAttemptMetaToRequest 把本次出站请求对应的租约元数据挂到 req.Context()
// 并同步到 gin.Context（若提供）。直接原地替换 *req 使调用方持有的指针同步生效。
func attachQoderAttemptMetaToRequest(req *http.Request, body []byte, beganMs int64, ginCtx ...*gin.Context) {
	if req == nil {
		return
	}
	meta := qoderQueueAttemptMetaFromWireBody(body, beganMs, qoderGatewayBaseOfURL(req.URL))
	if meta == nil {
		return
	}
	*req = *req.WithContext(context.WithValue(req.Context(), qoderAttemptMetaCtxKey{}, meta))
	for _, c := range ginCtx {
		if c != nil {
			c.Set(qoderAttemptMetaGinKey, meta)
		}
	}
}

// qoderAttemptMetaFromResponse 按优先级取本次响应对应的排队租约元数据：
// resp.Request.Context() → resp.Request.GetBody() 解码 → gin.Context。
func qoderAttemptMetaFromResponse(resp *http.Response, ginCtx ...*gin.Context) *qoderAttemptMeta {
	if resp != nil && resp.Request != nil {
		if meta, ok := resp.Request.Context().Value(qoderAttemptMetaCtxKey{}).(*qoderAttemptMeta); ok && meta != nil {
			cp := *meta
			if cp.GatewayBase == "" {
				cp.GatewayBase = qoderGatewayBaseOfURL(resp.Request.URL)
			}
			return &cp
		}
		if resp.Request.GetBody != nil {
			if rc, err := resp.Request.GetBody(); err == nil {
				wire, rerr := io.ReadAll(rc)
				_ = rc.Close()
				if rerr == nil {
					return qoderQueueAttemptMetaFromWireBody(wire, time.Now().UnixMilli(), qoderGatewayBaseOfURL(resp.Request.URL))
				}
			}
		}
	}
	for _, c := range ginCtx {
		if c == nil {
			continue
		}
		if v, ok := c.Get(qoderAttemptMetaGinKey); ok {
			if meta, ok := v.(*qoderAttemptMeta); ok && meta != nil {
				cp := *meta
				return &cp
			}
		}
	}
	return nil
}

// releaseQoderQueueLease 发送一次 ask/finish 租约释放（best-effort，失败静默返回
// false）。无 request_set_id 或 QD_QUEUE_PROTOCOL 关闭时不发。
func (s *OpenAIGatewayService) releaseQoderQueueLease(ctx context.Context, account *Account, meta *qoderAttemptMeta) bool {
	if !qoderQueueProtocolEnabled() || account == nil || meta == nil || strings.TrimSpace(meta.RequestSetID) == "" {
		return false
	}
	sess, err := qoderCosySession(account)
	if err != nil || sess == nil {
		return false
	}
	creds, err := qoderAccountCredentials(account)
	if err != nil {
		return false
	}
	base := strings.TrimRight(meta.GatewayBase, "/")
	if base == "" {
		hosts, herr := qoder.GatewayCandidatesFor(creds.NormalizedRealm(), creds.VPCEndpoint)
		if herr != nil || len(hosts) == 0 {
			return false
		}
		base = strings.TrimRight(hosts[0], "/")
	}
	nowMs := time.Now().UnixMilli()
	elapsed := int64(0)
	if meta.BeganMs > 0 {
		elapsed = nowMs - meta.BeganMs
	}
	if elapsed < 0 {
		elapsed = 0
	}
	// 字段声明顺序与源 dict 字面量一致（model_key/request_set_id/user_id/time_consumed）。
	inner := struct {
		ModelKey     string `json:"model_key"`
		RequestSetID string `json:"request_set_id"`
		UserID       string `json:"user_id"`
		TimeConsumed int64  `json:"time_consumed"`
	}{
		ModelKey:     meta.ModelKey,
		RequestSetID: meta.RequestSetID,
		UserID:       sess.UID,
		TimeConsumed: elapsed,
	}
	outer := struct {
		Payload       string `json:"payload"`
		EncodeVersion string `json:"encodeVersion"`
	}{
		Payload:       qoder.MarshalNoEscape(inner),
		EncodeVersion: "1",
	}
	wire := qoder.QoderEncode([]byte(qoder.MarshalNoEscape(outer)))
	rawURL := base + qoder.QueueFinishPath

	// sess.Headers 签名的 body 即 wire 字符串，URL 用未编码的 rawURL；modelKey 传空。
	headers := sess.Headers(wire, rawURL, "", false, "application/json")
	headers.Set("content-type", "application/json")

	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, rawURL, strings.NewReader(wire))
	if err != nil {
		return false
	}
	req.Header = headers
	client := newQoderHTTPClient(upstreamModelsProxyURL(account), 4*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
