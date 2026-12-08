package ai

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

const testPNG = "image/png"

func openAICompatibleVisionServer(t *testing.T, reply string, record *[]map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		if record != nil {
			*record = append(*record, body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
}

func TestExtractImageTextOpenAI(t *testing.T) {
	var requests []map[string]any
	reply := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"blocks\":[{\"text\":\"TODO\",\"minX\":0.1,\"minY\":0.2,\"maxX\":0.3,\"maxY\":0.4}]}"}}]}`
	upstream := openAICompatibleVisionServer(t, reply, &requests)
	defer upstream.Close()

	blocks, err := ExtractImageText(t.Context(), ProviderConfig{Type: ProviderOpenAICompatible, Endpoint: upstream.URL}, "vision", testPNG, []byte("png-bytes"))
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	require.Equal(t, "TODO", blocks[0].Text)
	require.InDelta(t, 0.1, blocks[0].MinX, 1e-9)

	require.Len(t, requests, 1)
	// The image is sent inline as a base64 data URL, never as an attachment URL the server could fetch.
	messages, ok := requests[0]["messages"].([]any)
	require.True(t, ok)
	userMessage, ok := messages[1].(map[string]any)
	require.True(t, ok)
	contentParts, ok := userMessage["content"].([]any)
	require.True(t, ok)
	firstPart, ok := contentParts[0].(map[string]any)
	require.True(t, ok)
	imagePart, ok := firstPart["image_url"].(map[string]any)
	require.True(t, ok)
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("png-bytes"))
	require.Equal(t, wantURL, imagePart["url"])
}

func TestExtractImageTextAcceptsEmptyResult(t *testing.T) {
	reply := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"blocks\":[]}"}}]}`
	upstream := openAICompatibleVisionServer(t, reply, nil)
	defer upstream.Close()

	blocks, err := ExtractImageText(t.Context(), ProviderConfig{Type: ProviderOpenAICompatible, Endpoint: upstream.URL}, "vision", testPNG, []byte("x"))
	require.NoError(t, err)
	require.Empty(t, blocks)
}

func TestExtractImageTextRejectsMalformedResponse(t *testing.T) {
	// A "blocks" value with the wrong type is an unusable response, not an empty result.
	reply := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"blocks\":\"not-a-list\"}"}}]}`
	upstream := openAICompatibleVisionServer(t, reply, nil)
	defer upstream.Close()

	_, err := ExtractImageText(t.Context(), ProviderConfig{Type: ProviderOpenAICompatible, Endpoint: upstream.URL}, "vision", testPNG, []byte("x"))
	require.ErrorIs(t, err, ErrUnusableResponse)
}

func TestExtractImageTextNormalizesBadPositions(t *testing.T) {
	reply := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"blocks\":[{\"text\":\"unplaced\"},{\"text\":\"reversed\",\"minX\":0.9,\"minY\":0.9,\"maxX\":0.1,\"maxY\":0.1},{\"text\":\"ok\",\"minX\":0,\"minY\":0,\"maxX\":1,\"maxY\":1}]}"}}]}`
	upstream := openAICompatibleVisionServer(t, reply, nil)
	defer upstream.Close()

	blocks, err := ExtractImageText(t.Context(), ProviderConfig{Type: ProviderOpenAICompatible, Endpoint: upstream.URL}, "vision", testPNG, []byte("x"))
	require.NoError(t, err)
	require.Len(t, blocks, 3)
	require.Equal(t, [4]float64{}, [4]float64{blocks[0].MinX, blocks[0].MinY, blocks[0].MaxX, blocks[0].MaxY}, "missing coordinates become an unplaced zero box")
	require.Equal(t, [4]float64{}, [4]float64{blocks[1].MinX, blocks[1].MinY, blocks[1].MaxX, blocks[1].MaxY}, "a reversed box is kept but unplaced")
	require.Equal(t, [4]float64{0, 0, 1, 1}, [4]float64{blocks[2].MinX, blocks[2].MinY, blocks[2].MaxX, blocks[2].MaxY})
}

func TestExtractImageTextAnthropic(t *testing.T) {
	var requests []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/messages", r.URL.Path)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		requests = append(requests, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude","stop_reason":"end_turn",
			"content":[{"type":"text","text":"{\"blocks\":[{\"text\":\"ship\",\"minX\":0,\"minY\":0,\"maxX\":1,\"maxY\":1}]}"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer upstream.Close()

	blocks, err := ExtractImageText(t.Context(), ProviderConfig{Type: ProviderAnthropicCompatible, Endpoint: upstream.URL, APIKey: "key"}, "claude", testPNG, []byte("x"))
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	require.Equal(t, "ship", blocks[0].Text)
	require.Len(t, requests, 1, "a successful structured call is not retried")
}

func TestExtractImageTextGemini(t *testing.T) {
	var requests []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		requests = append(requests, body)
		w.Header().Set("Content-Type", "application/json")
		inner, err := json.Marshal(map[string]any{"blocks": []map[string]any{{"text": "board"}}})
		require.NoError(t, err)
		outer, err := json.Marshal(map[string]any{
			"candidates": []map[string]any{
				{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"text": string(inner)}}}},
			},
		})
		require.NoError(t, err)
		_, _ = w.Write(outer)
	}))
	defer upstream.Close()

	blocks, err := ExtractImageText(t.Context(), ProviderConfig{Type: ProviderGemini, Endpoint: upstream.URL + "/v1beta", APIKey: "key"}, "gemini-flash", testPNG, []byte("x"))
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	require.Equal(t, "board", blocks[0].Text)
	require.Len(t, requests, 1)
	contents, ok := requests[0]["contents"].([]any)
	require.True(t, ok)
	firstContent, ok := contents[0].(map[string]any)
	require.True(t, ok)
	parts, ok := firstContent["parts"].([]any)
	require.True(t, ok)
	require.Len(t, parts, 2, "an image part and a text part")
}

func TestExtractImageTextUnsupportedProtocol(t *testing.T) {
	// An unknown provider type has an empty spec, whose default protocol supports nothing.
	_, err := ExtractImageText(t.Context(), ProviderConfig{Type: "UNKNOWN_MAKER", Endpoint: "http://127.0.0.1:1"}, "model", testPNG, []byte("x"))
	require.ErrorIs(t, err, ErrCapabilityUnsupported)
}
