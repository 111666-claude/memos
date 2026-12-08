package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// TestListMemosImageTextFilter pins the independent extraction layer as a
// search target: a keyword found only in the layer matches, while the same
// keyword in memo content does not make an image_text predicate match.
func TestListMemosImageTextFilter(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()
	owner, err := ts.CreateRegularUser(ctx, "image-text-filter")
	require.NoError(t, err)
	ownerCtx := ts.CreateUserContext(ctx, owner.ID)

	withLayer, err := ts.Store.CreateMemo(ctx, &store.Memo{
		UID:        "image-text-hit",
		CreatorID:  owner.ID,
		Content:    "ordinary notes",
		Visibility: store.Private,
		Payload: &storepb.MemoPayload{
			ImageTextExtraction: &storepb.MemoPayload_ImageTextExtraction{
				SearchText: "review budget Q3",
				Attachments: []*storepb.MemoPayload_AttachmentExtraction{
					{AttachmentUid: "board", SearchText: "review budget Q3"},
				},
			},
		},
	})
	require.NoError(t, err)

	_, err = ts.Store.CreateMemo(ctx, &store.Memo{
		UID:        "image-text-miss",
		CreatorID:  owner.ID,
		Content:    "the word budget appears only in this memo's content",
		Visibility: store.Private,
	})
	require.NoError(t, err)

	t.Run("matches the extraction layer only", func(t *testing.T) {
		resp, err := ts.Service.ListMemos(ownerCtx, &apipb.ListMemosRequest{
			Filter:   `image_text.contains("budget")`,
			PageSize: 50,
		})
		require.NoError(t, err)
		require.Len(t, resp.Memos, 1)
		require.Equal(t, "memos/image-text-hit", resp.Memos[0].Name)
	})

	t.Run("exposes the layer on read", func(t *testing.T) {
		resp, err := ts.Service.GetMemo(ownerCtx, &apipb.GetMemoRequest{Name: "memos/image-text-hit"})
		require.NoError(t, err)
		layer := resp.GetImageTextExtraction()
		require.NotNil(t, layer)
		require.Len(t, layer.GetAttachments(), 1)
		require.Equal(t, "attachments/board", layer.GetAttachments()[0].GetAttachment())
	})

	t.Run("a missing layer never equals an empty string", func(t *testing.T) {
		resp, err := ts.Service.ListMemos(ownerCtx, &apipb.ListMemosRequest{
			Filter:   `image_text == ""`,
			PageSize: 50,
		})
		require.NoError(t, err)
		require.Empty(t, resp.Memos)
	})

	_ = withLayer
}
