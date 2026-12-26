package service

// cc_upstream_idle.go 二开：raw CC 上游字节流 idle 超时。
//
// workbuddy / qoder / trae 三条 raw CC 路径（CC / Responses / Anthropic 入站回退）
// 共用 sendCCUpstreamRequest，其读循环只有 scanner 没有读超时：上游静默卡住时
// 请求会一直挂到客户端断开。移植 workbuddy2api-panel ab1ded7 的
// stream_with_idle_timeout 语义——按「相邻字节块」计 idle，超时关闭上游 body 并
// 让读循环拿到明确错误，避免把静默卡死伪装成正常完成。
//
// workbuddy 默认 60s（panel 实测口径，仅 CN；WB_STREAM_IDLE_TIMEOUT_SECS 可覆盖
// 两个区域，0 关闭）；其余平台/区域沿用 gateway.stream_data_interval_timeout
//（未配置时关闭）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
)

// errCCUpstreamStreamIdle 上游流 idle 超时（读循环据此与普通断流区分）。
var errCCUpstreamStreamIdle = errors.New("upstream stream idle timeout")

// The byte watchdog and the line reader can expire on the same interval.
func isCCStreamIdleError(err error) bool {
	return errors.Is(err, errCCUpstreamStreamIdle) || errors.Is(err, errAnthropicNativeStreamIdle)
}

// workbuddyStreamIdleDefault workbuddy 上游字节 idle 缺省值（panel ab1ded7）。
const workbuddyStreamIdleDefault = 60 * time.Second

// ccUpstreamStreamIdle 返回该账号 raw CC 流的上游字节 idle 超时；0 表示禁用。
func (s *OpenAIGatewayService) ccUpstreamStreamIdle(account *Account) time.Duration {
	if account != nil && account.Platform == PlatformWorkbuddy {
		if raw := strings.TrimSpace(os.Getenv("WB_STREAM_IDLE_TIMEOUT_SECS")); raw != "" {
			if secs, err := strconv.Atoi(raw); err == nil {
				if secs <= 0 {
					return 0
				}
				return time.Duration(secs) * time.Second
			}
		}
		// panel 只为 CN 打开 60s 闸门；global 走通用配置，避免误杀长静默流。
		if cred, err := parseWorkbuddyCredentials(account); err != nil || !cred.IsGlobal() {
			return workbuddyStreamIdleDefault
		}
	}
	if s != nil && s.cfg != nil && s.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		return time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	return 0
}

// B9 按模型/档位覆盖 WorkBuddy 流空闲超时（panel 3cd9f52 model_idle_timeout_seconds）。
//
// 配置来源（仅 WorkBuddy 平台生效；其他平台直接回落原 ccUpstreamStreamIdle）：
//  1. 账号 Extra["wb_model_idle_timeout_seconds"]：JSON map（map[string]any 或字符串编码的
//     JSON map），如 {"claude-...":600,"deepseek...|high":120}；
//  2. 全局环境变量 WB_MODEL_IDLE_TIMEOUT_SECONDS：JSON map 字符串为主，兼容
//     "model:120,model|effort:600" 逗号分隔。
//
// 值合法范围 1..3600 秒（超界/非法项忽略）。两者按键合并时账号 Extra 优先；匹配优先级
// model|effort > model（键与查询的 model/effort 均小写去空格）。
const workbuddyModelIdleTimeoutExtraKey = "wb_model_idle_timeout_seconds"

// ccUpstreamStreamIdleFor 包级版本：命中模型/档位覆盖则返回覆盖值，否则回落包级默认
// ccUpstreamStreamIdle 口径（不含网关全局 StreamDataIntervalTimeout，供无 service 实例处用）。
func ccUpstreamStreamIdleFor(account *Account, model, effort string) time.Duration {
	if d, ok := workbuddyModelIdleOverride(account, model, effort); ok {
		return d
	}
	return (&OpenAIGatewayService{}).ccUpstreamStreamIdle(account)
}

// ccUpstreamStreamIdleFor 方法版本：未命中模型/档位覆盖时完整回落 s.ccUpstreamStreamIdle
// （保留 global 回落 StreamDataIntervalTimeout 等既有语义）。
func (s *OpenAIGatewayService) ccUpstreamStreamIdleFor(account *Account, model, effort string) time.Duration {
	if account != nil && account.Platform == PlatformWorkbuddy {
		if d, ok := workbuddyModelIdleOverride(account, model, effort); ok {
			return d
		}
	}
	return s.ccUpstreamStreamIdle(account)
}

// ccUpstreamModelEffort 从最终出站 CC body 提取 model 与 effort（供 cc_pipeline 调用点一行接入）。
func ccUpstreamModelEffort(body []byte) (string, string) {
	if len(body) == 0 {
		return "", ""
	}
	model := gjson.GetBytes(body, "model").String()
	effort := gjson.GetBytes(body, "reasoning_effort").String()
	if strings.TrimSpace(effort) == "" {
		effort = gjson.GetBytes(body, "reasoningEffort").String()
	}
	return model, effort
}

func workbuddyModelIdleOverride(account *Account, model, effort string) (time.Duration, bool) {
	if account == nil || account.Platform != PlatformWorkbuddy {
		return 0, false
	}
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return 0, false
	}
	e := strings.ToLower(strings.TrimSpace(effort))
	overrides := workbuddyModelIdleOverrideMap(account)
	if e != "" {
		if d, ok := overrides[m+"|"+e]; ok {
			return d, true
		}
	}
	if d, ok := overrides[m]; ok {
		return d, true
	}
	return 0, false
}

func workbuddyModelIdleOverrideMap(account *Account) map[string]time.Duration {
	out := map[string]time.Duration{}
	merge := func(m map[string]time.Duration) {
		for k, d := range m {
			out[k] = d
		}
	}
	if raw := strings.TrimSpace(os.Getenv("WB_MODEL_IDLE_TIMEOUT_SECONDS")); raw != "" {
		merge(parseWorkbuddyModelIdleMapString(raw))
	}
	if account != nil && account.Extra != nil {
		switch v := account.Extra[workbuddyModelIdleTimeoutExtraKey].(type) {
		case map[string]any:
			merge(parseWorkbuddyModelIdleAnyMap(v))
		case map[string]int:
			generic := make(map[string]any, len(v))
			for k, n := range v {
				generic[k] = n
			}
			merge(parseWorkbuddyModelIdleAnyMap(generic))
		case string:
			merge(parseWorkbuddyModelIdleMapString(v))
		}
	}
	return out
}

func parseWorkbuddyModelIdleMapString(raw string) map[string]time.Duration {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var m map[string]any
	if strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			return nil
		}
		return parseWorkbuddyModelIdleAnyMap(m)
	}
	// 兼容逗号分隔 "model:secs,model|effort:secs"。
	for _, part := range strings.Split(trimmed, ",") {
		kv := strings.SplitN(part, ":", 2)
		if len(kv) != 2 {
			continue
		}
		if m == nil {
			m = map[string]any{}
		}
		m[kv[0]] = strings.TrimSpace(kv[1])
	}
	return parseWorkbuddyModelIdleAnyMap(m)
}

func parseWorkbuddyModelIdleAnyMap(m map[string]any) map[string]time.Duration {
	out := map[string]time.Duration{}
	for k, v := range m {
		nk := normalizeWorkbuddyIdleKey(k)
		secs, ok := workbuddyIdleSecondsValue(v)
		if nk == "" || !ok || secs < 1 || secs > 3600 {
			continue
		}
		out[nk] = time.Duration(secs) * time.Second
	}
	return out
}

func normalizeWorkbuddyIdleKey(k string) string {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(k)), "|")
	if parts[0] == "" {
		return ""
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if len(parts) > 2 || (len(parts) == 2 && parts[1] == "") {
		return strings.TrimSpace(parts[0])
	}
	return strings.Join(parts, "|")
}

func workbuddyIdleSecondsValue(v any) (int, bool) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case json.Number:
		p, err := n.Float64()
		if err != nil {
			return 0, false
		}
		f = p
	case string:
		p, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return 0, false
		}
		f = p
	default:
		return 0, false
	}
	if f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

// ccUpstreamIdleBody 在底层 read closer 上按「上次成功读取」计 idle。
type ccUpstreamIdleBody struct {
	body    io.ReadCloser
	timeout time.Duration

	lastRead atomic.Int64 // UnixNano
	bytes    atomic.Int64
	timedOut atomic.Bool

	done      chan struct{}
	closeOnce sync.Once
}

// newCCUpstreamIdleBody 包装 body；timeout <= 0 时原样返回。
func newCCUpstreamIdleBody(body io.ReadCloser, timeout time.Duration) io.ReadCloser {
	if body == nil || timeout <= 0 {
		return body
	}
	b := &ccUpstreamIdleBody{body: body, timeout: timeout, done: make(chan struct{})}
	b.lastRead.Store(time.Now().UnixNano())
	go b.watch()
	return b
}

func (b *ccUpstreamIdleBody) watch() {
	// 轮询间隔取超时的 1/4，夹在 [50ms, 1s]：既能在超时后尽快关闭，又不会空转。
	interval := b.timeout / 4
	if interval > time.Second {
		interval = time.Second
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-ticker.C:
			if time.Since(time.Unix(0, b.lastRead.Load())) >= b.timeout {
				b.timedOut.Store(true)
				_ = b.body.Close()
				return
			}
		}
	}
}

func (b *ccUpstreamIdleBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.lastRead.Store(time.Now().UnixNano())
		b.bytes.Add(int64(n))
	}
	if err != nil && b.timedOut.Load() {
		return n, fmt.Errorf("%w after %s idle (read %d bytes): %v",
			errCCUpstreamStreamIdle, b.timeout, b.bytes.Load(), err)
	}
	return n, err
}

func (b *ccUpstreamIdleBody) Close() error {
	b.closeOnce.Do(func() { close(b.done) })
	return b.body.Close()
}
