//go:build unit

package apicompat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEnsureResponsesCachedTokensEmitsZeroInteger(t *testing.T) {
	usage := ChatUsageToResponsesUsage(&ChatUsage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12})
	require.Nil(t, usage.InputTokensDetails, "default conversion keeps unknown cache omitted")

	EnsureResponsesCachedTokens(usage)
	require.NotNil(t, usage.InputTokensDetails)
	blob, err := json.Marshal(usage)
	require.NoError(t, err)
	require.Contains(t, string(blob), `"cached_tokens":0`)

	// 明确命中值原样透传。
	hit := ChatUsageToResponsesUsage(&ChatUsage{
		PromptTokens: 100, CompletionTokens: 2, TotalTokens: 102,
		PromptTokensDetails: &ChatTokenDetails{CachedTokens: 40},
	})
	EnsureResponsesCachedTokens(hit)
	blob, err = json.Marshal(hit)
	require.NoError(t, err)
	require.Contains(t, string(blob), `"cached_tokens":40`)
	require.NotContains(t, string(blob), `"cached_tokens":0`)

	// 未设置标志时保持旧行为（缺键）。
	raw, err := json.Marshal(usage)
	require.NoError(t, err)
	_ = raw
	plain := ChatUsageToResponsesUsage(&ChatUsage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12})
	plainBlob, err := json.Marshal(plain)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(plainBlob), "cached_tokens"))
}

func TestStreamStateEnsureCachedTokensFlag(t *testing.T) {
	state := NewChatCompletionsToResponsesStreamState("m")
	state.EnsureCachedTokens = true
	ChatCompletionsChunkToResponsesEvents(&ChatCompletionsChunk{
		ID: "c1", Model: "m",
		Usage: &ChatUsage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
	}, state)
	require.NotNil(t, state.Usage)
	blob, err := json.Marshal(state.Usage)
	require.NoError(t, err)
	require.Contains(t, string(blob), `"cached_tokens":0`)

	plainState := NewChatCompletionsToResponsesStreamState("m")
	ChatCompletionsChunkToResponsesEvents(&ChatCompletionsChunk{
		ID: "c1", Model: "m",
		Usage: &ChatUsage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
	}, plainState)
	require.NotNil(t, plainState.Usage)
	plainBlob, err := json.Marshal(plainState.Usage)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(plainBlob), "cached_tokens"))
}
