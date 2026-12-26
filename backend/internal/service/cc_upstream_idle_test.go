//go:build unit

package service

import (
	"errors"
	"io"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// TestCCUpstreamIdleBodyTimesOut 上游静默不动时，读必须被 idle watchdog 打断并
// 返回可识别的错误（workbuddy2api-panel ab1ded7）。
func TestCCUpstreamIdleBodyTimesOut(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	body := newCCUpstreamIdleBody(pr, 80*time.Millisecond)

	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 16)
		_, err := body.Read(buf)
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, errCCUpstreamStreamIdle) {
			t.Fatalf("err=%v want idle timeout", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle read did not unblock")
	}
	_ = body.Close()
}

// TestCCUpstreamIdleBodyKeepsActiveStream 持续有数据时不触发超时。
func TestCCUpstreamIdleBodyKeepsActiveStream(t *testing.T) {
	pr, pw := io.Pipe()
	body := newCCUpstreamIdleBody(pr, 250*time.Millisecond)

	go func() {
		for i := 0; i < 5; i++ {
			_, _ = pw.Write([]byte("chunk"))
			time.Sleep(40 * time.Millisecond)
		}
		_ = pw.Close()
	}()

	var got int
	buf := make([]byte, 64)
	deadline := time.After(2 * time.Second)
	for {
		n, err := body.Read(buf)
		got += n
		if err != nil {
			if errors.Is(err, errCCUpstreamStreamIdle) {
				t.Fatalf("active stream hit idle timeout after %d bytes", got)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("stream did not finish")
		default:
		}
	}
	if got != 25 {
		t.Fatalf("read %d bytes want 25", got)
	}
}

// TestCCUpstreamStreamIdlePolicy workbuddy 默认 60s、环境变量可覆盖；其余平台
// 沿用 gateway.stream_data_interval_timeout。
func TestCCUpstreamStreamIdlePolicy(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 180}}}
	wb := &Account{Platform: PlatformWorkbuddy}
	if got := svc.ccUpstreamStreamIdle(wb); got != 60*time.Second {
		t.Fatalf("workbuddy CN default=%s want 60s", got)
	}
	// panel 只为 CN 加 60s 闸门；global 回落通用配置。
	global := &Account{Platform: PlatformWorkbuddy, Credentials: map[string]any{"access_token": "at", "realm": "global"}}
	if got := svc.ccUpstreamStreamIdle(global); got != 180*time.Second {
		t.Fatalf("workbuddy global default=%s want configured 180s", got)
	}
	t.Setenv("WB_STREAM_IDLE_TIMEOUT_SECS", "25")
	if got := svc.ccUpstreamStreamIdle(wb); got != 25*time.Second {
		t.Fatalf("workbuddy override=%s want 25s", got)
	}
	t.Setenv("WB_STREAM_IDLE_TIMEOUT_SECS", "0")
	if got := svc.ccUpstreamStreamIdle(wb); got != 0 {
		t.Fatalf("workbuddy disabled=%s want 0", got)
	}
	qd := &Account{Platform: PlatformQoder}
	if got := svc.ccUpstreamStreamIdle(qd); got != 180*time.Second {
		t.Fatalf("qoder configured=%s want 180s", got)
	}
	if got := (&OpenAIGatewayService{}).ccUpstreamStreamIdle(qd); got != 0 {
		t.Fatalf("nil cfg must disable, got %s", got)
	}
}

// TestCCUpstreamStreamIdleForModel B9：按 model / model|effort 覆盖 WorkBuddy 空闲超时，
// Extra 优先于 env，非法秒数忽略，非 WorkBuddy 平台回落原默认。
func TestCCUpstreamStreamIdleForModel(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 180}}}
	t.Setenv("WB_MODEL_IDLE_TIMEOUT_SECONDS", `{"claude-sonnet":500,"env-only|low":90,"bad-env":0}`)

	wb := &Account{
		Platform: PlatformWorkbuddy,
		Extra: map[string]any{
			"wb_model_idle_timeout_seconds": map[string]any{
				"DeepSeek-V4|High": 600,
				"deepseek-v4":      200,
				"claude-sonnet":    300,
				"bad-zero":         0,
				"bad-over":         3601,
				"bad-str":          "abc",
			},
		},
	}
	if got := svc.ccUpstreamStreamIdleFor(wb, " DEEPSEEK-v4 ", " high "); got != 600*time.Second {
		t.Fatalf("model|effort priority got %s want 600s", got)
	}
	if got := svc.ccUpstreamStreamIdleFor(wb, "deepseek-v4", "low"); got != 200*time.Second {
		t.Fatalf("model key fallback got %s want 200s", got)
	}
	if got := svc.ccUpstreamStreamIdleFor(wb, "claude-sonnet", ""); got != 300*time.Second {
		t.Fatalf("Extra should override env got %s want 300s", got)
	}
	if got := svc.ccUpstreamStreamIdleFor(wb, "env-only", "LOW"); got != 90*time.Second {
		t.Fatalf("env merged entry got %s want 90s", got)
	}
	for _, m := range []string{"bad-zero", "bad-over", "bad-str", "unmapped"} {
		if got := svc.ccUpstreamStreamIdleFor(wb, m, ""); got != 60*time.Second {
			t.Fatalf("invalid/unmapped %s should fall back to CN 60s, got %s", m, got)
		}
	}
	if got := ccUpstreamStreamIdleFor(wb, "deepseek-v4", "high"); got != 600*time.Second {
		t.Fatalf("package-level ccUpstreamStreamIdleFor got %s want 600s", got)
	}

	// 字符串编码的 JSON map。
	wbStr := &Account{
		Platform: PlatformWorkbuddy,
		Extra: map[string]any{
			"wb_model_idle_timeout_seconds": `{"gpt-x":45}`,
		},
	}
	if got := svc.ccUpstreamStreamIdleFor(wbStr, "GPT-X", ""); got != 45*time.Second {
		t.Fatalf("string-encoded Extra map got %s want 45s", got)
	}

	// 其他平台：即使 Extra 有配置也忽略，回落原默认。
	qd := &Account{Platform: PlatformQoder, Extra: wb.Extra}
	if got := svc.ccUpstreamStreamIdleFor(qd, "deepseek-v4", "high"); got != 180*time.Second {
		t.Fatalf("non-workbuddy must ignore overrides, got %s want 180s", got)
	}

	// 原函数签名与行为不变。
	if got := svc.ccUpstreamStreamIdle(wb); got != 60*time.Second {
		t.Fatalf("original ccUpstreamStreamIdle changed: got %s want 60s", got)
	}
	model, effort := ccUpstreamModelEffort([]byte(`{"model":"m1","reasoning_effort":"high"}`))
	if model != "m1" || effort != "high" {
		t.Fatalf("ccUpstreamModelEffort got (%q,%q)", model, effort)
	}
}
