package test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/server/api"
	"github.com/usememos/memos/store"
)

// png1x1 is a fixed, valid 1x1 PNG. Every preview test reads these exact bytes,
// so the fingerprint and the recorded request bodies stay deterministic.
var png1x1 = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4, 0x89, 0x00, 0x00, 0x00,
	0x0D, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9C, 0x62, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00, 0x00, 0x00, 0x00, 0x49,
	0x45, 0x4E, 0x44, 0xAE, 0x42, 0x60, 0x82,
}

func configureImageExtractionProvider(ctx context.Context, t *testing.T, ts *TestService, upstream *httptest.Server) {
	t.Helper()
	_, err := ts.Store.UpsertInstanceSetting(ctx, &storepb.InstanceSetting{
		Key: storepb.InstanceSettingKey_AI,
		Value: &storepb.InstanceSetting_AiSetting{
			AiSetting: &storepb.InstanceAISetting{
				Providers: []*storepb.AIProviderConfig{
					{
						Id:       "vision-main",
						Title:    "Vision",
						Type:     storepb.AIProviderType_OPENAI_COMPATIBLE,
						Endpoint: upstream.URL,
					},
				},
				ImageExtraction: &storepb.ImageExtractionConfig{
					ProviderId: "vision-main",
					Model:      "vision-model",
				},
			},
		},
	})
	require.NoError(t, err)
}

func createBoundImageAttachment(userCtx context.Context, t *testing.T, ts *TestService) (*apipb.Memo, *apipb.Attachment) {
	t.Helper()
	memo, err := ts.Service.CreateMemo(userCtx, &apipb.CreateMemoRequest{
		Memo: &apipb.Memo{Content: "whiteboard meeting", Visibility: apipb.Visibility_PRIVATE},
	})
	require.NoError(t, err)
	attachment, err := ts.Service.CreateAttachment(userCtx, &apipb.CreateAttachmentRequest{
		Attachment: &apipb.Attachment{
			Filename: "board.png",
			Type:     "image/png",
			Content:  png1x1,
			Memo:     &memo.Name,
		},
	})
	require.NoError(t, err)
	return memo, attachment
}

// recordedExtractionResponse is the normal, well-formed provider reply.
func recordedExtractionResponse() map[string]any {
	return map[string]any{
		"blocks": []map[string]any{
			{"text": "ship Q3", "minX": 0.1, "minY": 0.2, "maxX": 0.8, "maxY": 0.3},
			{"text": "review budget", "minX": 0, "minY": 0, "maxX": 0, "maxY": 0},
		},
	}
}

func TestPreviewImageTextExtraction(t *testing.T) {
	ctx := context.Background()

	t.Run("requires authentication", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		_, err := ts.Service.PreviewImageTextExtraction(ctx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: "attachments/abc",
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "user not authenticated")
	})

	t.Run("previews structured text and positions without writing", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "alice")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		memo, attachment := createBoundImageAttachment(userCtx, t, ts)

		var requestBodies []map[string]any
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.True(t, strings.HasSuffix(r.URL.Path, "/chat/completions"))
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			requestBodies = append(requestBodies, parsed)
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{
						"finish_reason": "stop",
						"message": map[string]any{
							"role":    "assistant",
							"content": mustJSON(t, recordedExtractionResponse()),
						},
					},
				},
			}))
		}))
		defer upstream.Close()
		configureImageExtractionProvider(ctx, t, ts, upstream)

		resp, err := ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.NoError(t, err)
		require.Equal(t, attachment.Name, resp.Attachment)
		require.NotEmpty(t, resp.ContentFingerprint)
		require.Len(t, resp.Extraction.GetBlocks(), 2)
		require.Equal(t, "ship Q3", resp.Extraction.GetBlocks()[0].GetText())
		require.InDelta(t, 0.1, resp.Extraction.GetBlocks()[0].GetMinX(), 1e-9)
		require.Equal(t, "review budget", resp.Extraction.GetBlocks()[1].GetText())

		// The image must travel inline as a data URL, not as an attachment URL.
		require.Len(t, requestBodies, 1)
		messages, ok := requestBodies[0]["messages"].([]any)
		require.True(t, ok)
		userMessage, ok := messages[1].(map[string]any)
		require.True(t, ok)
		parts, ok := userMessage["content"].([]any)
		require.True(t, ok)
		firstPart, ok := parts[0].(map[string]any)
		require.True(t, ok)
		imagePart, ok := firstPart["image_url"].(map[string]any)
		require.True(t, ok)
		require.Contains(t, imagePart["url"], "data:image/png;base64,")

		// Preview writes nothing: the memo still has no extraction layer.
		reloaded, err := ts.Store.GetMemo(ctx, &store.FindMemo{UID: new(memoUID(t, memo.Name))})
		require.NoError(t, err)
		require.Nil(t, reloaded.Payload.GetImageTextExtraction())
	})

	t.Run("an empty blocks reply is a valid no-text preview", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "bob")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		_, attachment := createBoundImageAttachment(userCtx, t, ts)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": `{"blocks":[]}`}},
				},
			}))
		}))
		defer upstream.Close()
		configureImageExtractionProvider(ctx, t, ts, upstream)

		resp, err := ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.NoError(t, err)
		require.Empty(t, resp.Extraction.GetBlocks())
	})

	t.Run("a malformed reply is reported as an AI failure, not stored", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "carol")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		_, attachment := createBoundImageAttachment(userCtx, t, ts)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			// Deliberately misaligned: blocks is not an array.
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"blocks\":\"nonsense\"}"}}]}`)
		}))
		defer upstream.Close()
		configureImageExtractionProvider(ctx, t, ts, upstream)

		_, err = ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.Unavailable, st.Code(), "an unusable response maps to the AI failure code")
	})

	t.Run("rejects a non-image attachment", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "dave")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		attachment, err := ts.Service.CreateAttachment(userCtx, &apipb.CreateAttachmentRequest{
			Attachment: &apipb.Attachment{Filename: "notes.txt", Type: "text/plain", Content: []byte("todo")},
		})
		require.NoError(t, err)
		_, err = ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.Error(t, err)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("refuses when extraction is not configured", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "erin")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		_, attachment := createBoundImageAttachment(userCtx, t, ts)
		_, err = ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.Error(t, err)
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
	})
}

func TestConfirmImageTextExtraction(t *testing.T) {
	ctx := context.Background()

	t.Run("writes the independent layer without changing content", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "frank")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		memo, attachment := createBoundImageAttachment(userCtx, t, ts)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": mustJSON(t, recordedExtractionResponse())}},
				},
			}))
		}))
		defer upstream.Close()
		configureImageExtractionProvider(ctx, t, ts, upstream)

		preview, err := ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.NoError(t, err)

		confirm, err := ts.Service.ConfirmImageTextExtraction(userCtx, &apipb.ConfirmImageTextExtractionRequest{
			Memo:               memo.Name,
			Attachment:         attachment.Name,
			ContentFingerprint: preview.ContentFingerprint,
			Extraction:         preview.Extraction,
		})
		require.NoError(t, err)
		require.Len(t, confirm.Memo.GetImageTextExtraction().GetAttachments(), 1)
		entry := confirm.Memo.GetImageTextExtraction().GetAttachments()[0]
		require.Equal(t, attachment.Name, entry.GetAttachment())
		require.Len(t, entry.GetBlocks(), 2)
		require.Equal(t, "whiteboard meeting", confirm.Memo.GetContent(), "the original content is untouched")

		// The stored search text makes the layer discoverable through the CEL filter.
		found, err := ts.Store.ListMemos(ctx, &store.FindMemo{
			CreatorID: &user.ID,
			Filters:   []string{`image_text.contains("budget")`},
		})
		require.NoError(t, err)
		require.Len(t, found, 1)
		require.Equal(t, memo.Name, "memos/"+found[0].UID)
	})

	t.Run("rejects a stale fingerprint after the attachment is replaced", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "grace")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		memo, attachment := createBoundImageAttachment(userCtx, t, ts)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": mustJSON(t, recordedExtractionResponse())}},
				},
			}))
		}))
		defer upstream.Close()
		configureImageExtractionProvider(ctx, t, ts, upstream)

		preview, err := ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.NoError(t, err)

		// Replace the stored bytes while keeping the attachment identity, the way
		// the replacement flow does: the row keeps its UID and the local object
		// changes underneath it.
		uid, err := api.ExtractAttachmentUIDFromName(attachment.Name)
		require.NoError(t, err)
		stored, err := ts.Store.GetAttachment(ctx, &store.FindAttachment{UID: &uid})
		require.NoError(t, err)
		require.Equal(t, storepb.AttachmentStorageType_LOCAL, stored.StorageType)
		replacement := append(append([]byte(nil), png1x1...), 0xAA)
		objectPath := stored.Reference
		if !filepath.IsAbs(objectPath) {
			objectPath = filepath.Join(ts.Profile.Data, objectPath)
		}
		require.NoError(t, os.WriteFile(objectPath, replacement, 0o600))

		_, err = ts.Service.ConfirmImageTextExtraction(userCtx, &apipb.ConfirmImageTextExtractionRequest{
			Memo:               memo.Name,
			Attachment:         attachment.Name,
			ContentFingerprint: preview.ContentFingerprint,
			Extraction:         preview.Extraction,
		})
		require.Error(t, err)
		require.Equal(t, codes.FailedPrecondition, status.Code(err))

		reloaded, err := ts.Store.GetMemo(ctx, &store.FindMemo{UID: new(memoUID(t, memo.Name))})
		require.NoError(t, err)
		require.Nil(t, reloaded.Payload.GetImageTextExtraction(), "stale text must never be persisted")
	})

	t.Run("refuses when the attachment is deleted concurrently", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "heidi")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		memo, attachment := createBoundImageAttachment(userCtx, t, ts)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": mustJSON(t, recordedExtractionResponse())}},
				},
			}))
		}))
		defer upstream.Close()
		configureImageExtractionProvider(ctx, t, ts, upstream)

		preview, err := ts.Service.PreviewImageTextExtraction(userCtx, &apipb.PreviewImageTextExtractionRequest{
			Attachment: attachment.Name,
		})
		require.NoError(t, err)

		_, err = ts.Service.DeleteAttachment(userCtx, &apipb.DeleteAttachmentRequest{Name: attachment.Name})
		require.NoError(t, err)

		_, err = ts.Service.ConfirmImageTextExtraction(userCtx, &apipb.ConfirmImageTextExtractionRequest{
			Memo:               memo.Name,
			Attachment:         attachment.Name,
			ContentFingerprint: preview.ContentFingerprint,
			Extraction:         preview.Extraction,
		})
		require.Error(t, err)
		require.Equal(t, codes.NotFound, status.Code(err))
	})

	t.Run("refuses an empty extraction and a fabricated fingerprint", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		user, err := ts.CreateRegularUser(ctx, "ivan")
		require.NoError(t, err)
		userCtx := ts.CreateUserContext(ctx, user.ID)
		memo, attachment := createBoundImageAttachment(userCtx, t, ts)

		_, err = ts.Service.ConfirmImageTextExtraction(userCtx, &apipb.ConfirmImageTextExtractionRequest{
			Memo:               memo.Name,
			Attachment:         attachment.Name,
			ContentFingerprint: "sha256:fabricated",
			Extraction:         &apipb.ImageTextExtraction{},
		})
		require.Error(t, err)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("a non-manager cannot write the layer", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		owner, err := ts.CreateRegularUser(ctx, "judy")
		require.NoError(t, err)
		ownerCtx := ts.CreateUserContext(ctx, owner.ID)
		memo, attachment := createBoundImageAttachment(ownerCtx, t, ts)

		other, err := ts.CreateRegularUser(ctx, "judy-friend")
		require.NoError(t, err)
		otherCtx := ts.CreateUserContext(ctx, other.ID)

		_, err = ts.Service.ConfirmImageTextExtraction(otherCtx, &apipb.ConfirmImageTextExtractionRequest{
			Memo:               memo.Name,
			Attachment:         attachment.Name,
			ContentFingerprint: "sha256:whatever",
			Extraction:         &apipb.ImageTextExtraction{Blocks: []*apipb.TextBlock{{Text: "x"}}},
		})
		require.Error(t, err)
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	})
}

func mustJSON(t *testing.T, value map[string]any) string {
	t.Helper()
	bytes, err := json.Marshal(value)
	require.NoError(t, err)
	return string(bytes)
}

func memoUID(t *testing.T, name string) string {
	t.Helper()
	uid, err := api.ExtractMemoUIDFromName(name)
	require.NoError(t, err)
	return uid
}
