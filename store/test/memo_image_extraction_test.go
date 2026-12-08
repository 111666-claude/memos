package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// TestSetMemoImageTextExtraction pins the independent extraction layer: the
// write changes only payload.imageTextExtraction while the content is
// unchanged, preserves every other payload key, and refuses to land when the
// memo was edited or deleted concurrently.
func TestSetMemoImageTextExtraction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	user, err := createTestingHostUser(ctx, ts)
	require.NoError(t, err)

	location := &storepb.MemoPayload_Location{Placeholder: "Boardroom", Latitude: 3.0, Longitude: 4.0}
	memo, err := ts.CreateMemo(ctx, &store.Memo{
		UID:        "extraction-layer",
		CreatorID:  user.ID,
		Content:    "whiteboard photo ![board](attachments/abc)",
		Visibility: store.Private,
		CreatedTs:  1700000000,
		UpdatedTs:  1700000100,
		Payload: &storepb.MemoPayload{
			Tags:     []string{"meeting"},
			Property: &storepb.MemoPayload_Property{HasInlineImage: true},
			Location: location,
		},
	})
	require.NoError(t, err)

	extraction := &storepb.MemoPayload_ImageTextExtraction{
		Attachments: []*storepb.MemoPayload_AttachmentExtraction{
			{
				AttachmentUid:      "abc",
				ConfirmedTs:        1700000200,
				ContentFingerprint: "sha256:deadbeef",
				SearchText:         "ship Q3\nreview budget",
				Blocks: []*storepb.MemoPayload_TextBlock{
					{Text: "ship Q3", MinX: 0.1, MinY: 0.2, MaxX: 0.8, MaxY: 0.3},
					{Text: "review budget", MinX: 0, MinY: 0, MaxX: 0, MaxY: 0},
				},
			},
		},
	}

	matched, err := ts.SetMemoImageTextExtraction(ctx, &store.ImageExtractionUpdate{
		ID:              memo.ID,
		ExpectedContent: memo.Content,
		Extraction:      extraction,
	})
	require.NoError(t, err)
	require.True(t, matched)

	got, err := ts.GetMemo(ctx, &store.FindMemo{ID: &memo.ID})
	require.NoError(t, err)
	require.Equal(t, "whiteboard photo ![board](attachments/abc)", got.Content, "the original content must never change")
	require.Equal(t, []string{"meeting"}, got.Payload.Tags, "other payload keys stay intact")
	require.True(t, got.Payload.Property.HasInlineImage)
	require.Equal(t, "Boardroom", got.Payload.Location.GetPlaceholder())
	require.Equal(t, int64(1700000100), got.UpdatedTs, "the layer write does not stamp updated_ts")

	stored := got.Payload.GetImageTextExtraction()
	require.Len(t, stored.GetAttachments(), 1)
	entry := stored.GetAttachments()[0]
	require.Equal(t, "abc", entry.GetAttachmentUid())
	require.Equal(t, "sha256:deadbeef", entry.GetContentFingerprint())
	require.Equal(t, "ship Q3\nreview budget", entry.GetSearchText())
	require.Len(t, entry.GetBlocks(), 2)
	require.Equal(t, 0.1, entry.GetBlocks()[0].GetMinX())

	t.Run("a stale content snapshot does not overwrite the layer", func(t *testing.T) {
		other := &storepb.MemoPayload_ImageTextExtraction{
			Attachments: []*storepb.MemoPayload_AttachmentExtraction{{AttachmentUid: "abc", SearchText: "stale"}},
		}
		matched, err := ts.SetMemoImageTextExtraction(ctx, &store.ImageExtractionUpdate{
			ID:              memo.ID,
			ExpectedContent: "whiteboard photo ![board](attachments/abc) edited",
			Extraction:      other,
		})
		require.NoError(t, err)
		require.False(t, matched, "no row matches an edited or deleted memo")

		reloaded, err := ts.GetMemo(ctx, &store.FindMemo{ID: &memo.ID})
		require.NoError(t, err)
		require.Equal(t, "ship Q3\nreview budget", reloaded.Payload.GetImageTextExtraction().GetAttachments()[0].GetSearchText())
	})

	t.Run("replacing the layer keeps its independence from content", func(t *testing.T) {
		replacement := &storepb.MemoPayload_ImageTextExtraction{
			Attachments: []*storepb.MemoPayload_AttachmentExtraction{{AttachmentUid: "abc", SearchText: "fresh text"}},
		}
		matched, err := ts.SetMemoImageTextExtraction(ctx, &store.ImageExtractionUpdate{
			ID:              memo.ID,
			ExpectedContent: got.Content,
			Extraction:      replacement,
		})
		require.NoError(t, err)
		require.True(t, matched)
		reloaded, err := ts.GetMemo(ctx, &store.FindMemo{ID: &memo.ID})
		require.NoError(t, err)
		require.Equal(t, "fresh text", reloaded.Payload.GetImageTextExtraction().GetAttachments()[0].GetSearchText())
		require.Equal(t, []string{"meeting"}, reloaded.Payload.Tags)
	})
}
