package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
)

// recordedStream is the canned model replay: each entry is one delta content
// fragment delivered as its own SSE chunk, possibly splitting a marker.
type recordedStream struct {
	deltas []string
}

func (r recordedStream) write(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	var flusher http.Flusher
	if f, ok := w.(http.Flusher); ok {
		flusher = f
	}
	for _, delta := range r.deltas {
		chunk := map[string]any{
			"id":      "chatcmpl-recorded",
			"object":  "chat.completion.chunk",
			"created": 1765000000,
			"model":   "qa-recorded",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"content": delta},
				"finish_reason": nil,
			}},
		}
		payload, err := json.Marshal(chunk)
		require.NoError(t, err)
		_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
		require.NoError(t, err)
		if flusher != nil {
			flusher.Flush()
		}
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func TestStreamChatCompletionReplaysRecordedSSE(t *testing.T) {
	recording := recordedStream{deltas: []string{
		"上周的决定有两项",
		"。[1]",
		" 离线优先；[2",
		"] 周六迁移。",
	}}
	var requestBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/chat/completions", r.URL.Path)
		require.Equal(t, "Bearer sk-recorded", r.Header.Get("Authorization"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&requestBody))
		require.Equal(t, true, requestBody["stream"])
		require.Equal(t, "qa-recorded", requestBody["model"])
		messages, ok := requestBody["messages"].([]any)
		require.True(t, ok)
		require.Len(t, messages, 2)
		first, ok := messages[0].(map[string]any)
		require.True(t, ok)
		second, ok := messages[1].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "system", first["role"])
		require.Contains(t, first["content"], "Citation rules")
		require.Equal(t, "user", second["role"])
		require.Contains(t, second["content"], "Question: 上周决定了什么")
		recording.write(t, w)
	}))
	defer upstream.Close()

	var answer strings.Builder
	systemPrompt := "You are the QA assistant. Citation rules: cite only listed markers [n]."
	userPrompt := "Question: 上周决定了什么\n\nAuthorized fragments: [1] ..."
	err := StreamChatCompletion(context.Background(), ProviderConfig{
		ID:       "compat",
		Type:     ProviderOpenAICompatible,
		Endpoint: upstream.URL + "/v1",
		APIKey:   "sk-recorded",
	}, "qa-recorded", systemPrompt, userPrompt, func(delta string) {
		answer.WriteString(delta)
	})
	require.NoError(t, err)
	require.Equal(t, strings.Join(recording.deltas, ""), answer.String())
	require.Contains(t, answer.String(), "[1]")
	require.Contains(t, answer.String(), "[2]")
}

func TestStreamChatCompletionClassifiesProviderError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"invalid_api_key","message":"bad key","type":"authentication_error"}}`)
	}))
	defer upstream.Close()

	err := StreamChatCompletion(context.Background(), ProviderConfig{
		Type:     ProviderOpenAI,
		Endpoint: upstream.URL, // ResolveEndpoint would add /v1 in the API layer; here the raw client posts to /chat/completions
		APIKey:   "bad",
	}, "m", "sys", "user", func(string) {})
	require.Error(t, err)
	failure := ClassifyFailure(err)
	require.Equal(t, FailureAuth, failure.Kind)
	require.Equal(t, http.StatusUnauthorized, failure.Status)
}

func TestStreamChatCompletionRejectsNonOpenAIProtocol(t *testing.T) {
	err := StreamChatCompletion(context.Background(), ProviderConfig{
		Type:     ProviderAnthropic,
		Endpoint: "http://127.0.0.1:9/v1",
		APIKey:   "k",
	}, "claude", "sys", "user", func(string) {})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrCapabilityUnsupported))
}
