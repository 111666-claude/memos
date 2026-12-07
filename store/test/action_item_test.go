package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

func createActionItemFixture(ctx context.Context, t *testing.T, ts *store.Store) (owner, assignee *store.User, space *store.Space, memo *store.Memo) {
	t.Helper()
	owner, err := createTestingHostUser(ctx, ts)
	require.NoError(t, err)
	assignee, err = createTestingUserWithRole(ctx, ts, "action-item-assignee", store.RoleUser)
	require.NoError(t, err)

	space, err = ts.CreateSpace(ctx, &store.Space{
		UID:   "action-item-space",
		Title: "Action Item Space",
	}, owner.ID)
	require.NoError(t, err)
	memo, err = ts.CreateMemo(ctx, &store.Memo{
		UID:        "action-item-memo",
		CreatorID:  owner.ID,
		Content:    "- [ ] 联系客户\n- [ ] 联系客户\n",
		Visibility: store.SpaceAudience,
		SpaceID:    &space.ID,
	})
	require.NoError(t, err)
	return owner, assignee, space, memo
}

func TestMemoActionItemStoreCRUD(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, assignee, space, memo := createActionItemFixture(ctx, t, ts)

	first, err := ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID:              "action-item-one",
		MemoID:           memo.ID,
		SpaceID:          space.ID,
		CreatorID:        owner.ID,
		AssigneeID:       assignee.ID,
		AnchorPath:       "1/0",
		ContentHash:      "hash-contact",
		Label:            "联系客户",
		SameLabelOrdinal: 0,
	})
	require.NoError(t, err)
	require.NotZero(t, first.ID)
	require.NotZero(t, first.CreatedTs)
	require.Equal(t, first.CreatedTs, first.UpdatedTs)

	second, err := ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID:              "action-item-two",
		MemoID:           memo.ID,
		SpaceID:          space.ID,
		CreatorID:        owner.ID,
		AssigneeID:       assignee.ID,
		AnchorPath:       "1/1",
		ContentHash:      "hash-contact",
		Label:            "联系客户",
		SameLabelOrdinal: 1,
	})
	require.NoError(t, err)

	// List by memo returns both in creation order.
	items, err := ts.ListMemoActionItems(ctx, &store.FindMemoActionItem{MemoID: &memo.ID})
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.Equal(t, first.ID, items[0].ID)
	require.Equal(t, second.ID, items[1].ID)

	// Filters by space and assignee.
	bySpace, err := ts.ListMemoActionItems(ctx, &store.FindMemoActionItem{SpaceID: &space.ID})
	require.NoError(t, err)
	require.Len(t, bySpace, 2)
	byAssignee, err := ts.ListMemoActionItems(ctx, &store.FindMemoActionItem{AssigneeID: &assignee.ID})
	require.NoError(t, err)
	require.Len(t, byAssignee, 2)

	// Get by UID and by ID.
	got, err := ts.GetMemoActionItem(ctx, &store.FindMemoActionItem{UID: new("action-item-one")})
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, first.ID, got.ID)
	gotByID, err := ts.GetMemoActionItem(ctx, &store.FindMemoActionItem{ID: &second.ID})
	require.NoError(t, err)
	require.NotNil(t, gotByID)
	require.Equal(t, "action-item-two", gotByID.UID)

	// Completion update stamps state and actor.
	done := true
	updated, err := ts.UpdateMemoActionItem(ctx, &store.UpdateMemoActionItem{
		ID: first.ID, Completed: &done, ActorUserID: assignee.ID,
	})
	require.NoError(t, err)
	require.True(t, updated.Completed)
	require.Positive(t, updated.CompletedTs)
	require.Equal(t, assignee.ID, updated.CompletedBy)
	require.GreaterOrEqual(t, updated.UpdatedTs, updated.CreatedTs)

	// Clearing completion resets the completion timestamp.
	open := false
	updated, err = ts.UpdateMemoActionItem(ctx, &store.UpdateMemoActionItem{
		ID: first.ID, Completed: &open, ActorUserID: assignee.ID,
	})
	require.NoError(t, err)
	require.False(t, updated.Completed)
	require.Equal(t, int64(0), updated.CompletedTs)

	// Reassignment.
	newAssignee, err := createTestingUserWithRole(ctx, ts, "action-item-owner-two", store.RoleUser)
	require.NoError(t, err)
	reassigned := newAssignee.ID
	updated, err = ts.UpdateMemoActionItem(ctx, &store.UpdateMemoActionItem{ID: first.ID, AssigneeID: &reassigned})
	require.NoError(t, err)
	require.Equal(t, newAssignee.ID, updated.AssigneeID)

	// Explicit anchor confirmation replaces the binding.
	newPath, newHash, newLabel := "2/1", "hash-moved", "联系客户"
	newOrdinal := int32(1)
	updated, err = ts.UpdateMemoActionItem(ctx, &store.UpdateMemoActionItem{
		ID: second.ID, AnchorPath: &newPath, ContentHash: &newHash, Label: &newLabel, SameLabelOrdinal: &newOrdinal,
	})
	require.NoError(t, err)
	require.Equal(t, "2/1", updated.AnchorPath)
	require.Equal(t, "hash-moved", updated.ContentHash)
	require.Equal(t, int32(1), updated.SameLabelOrdinal)

	// The same memo + anchor path is rejected as a duplicate.
	_, err = ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID: "action-item-dup-path", MemoID: memo.ID, SpaceID: space.ID,
		CreatorID: owner.ID, AssigneeID: assignee.ID,
		AnchorPath: "2/1", ContentHash: "hash-moved", Label: "联系客户",
	})
	require.ErrorIs(t, err, store.ErrMemoActionItemDuplicate)

	// A duplicate UID is also rejected.
	_, err = ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID: "action-item-one", MemoID: memo.ID, SpaceID: space.ID,
		CreatorID: owner.ID, AssigneeID: assignee.ID,
		AnchorPath: "9/9", ContentHash: "hash-other", Label: "other",
	})
	require.ErrorIs(t, err, store.ErrMemoActionItemDuplicate)

	// Updating a missing row returns not found.
	missingID := int32(999999)
	_, err = ts.UpdateMemoActionItem(ctx, &store.UpdateMemoActionItem{ID: missingID})
	require.ErrorIs(t, err, store.ErrMemoActionItemNotFound)

	// Delete is idempotent.
	require.NoError(t, ts.DeleteMemoActionItem(ctx, &store.DeleteMemoActionItem{ID: &first.ID, MemoID: &memo.ID}))
	require.NoError(t, ts.DeleteMemoActionItem(ctx, &store.DeleteMemoActionItem{ID: &first.ID, MemoID: &memo.ID}))
	remaining, err := ts.ListMemoActionItems(ctx, &store.FindMemoActionItem{MemoID: &memo.ID})
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	require.Equal(t, second.ID, remaining[0].ID)
}

func TestMemoActionItemsDeletedWithMemo(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, assignee, space, memo := createActionItemFixture(ctx, t, ts)
	item, err := ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID: "action-item-cascade-memo", MemoID: memo.ID, SpaceID: space.ID,
		CreatorID: owner.ID, AssigneeID: assignee.ID,
		AnchorPath: "1/0", ContentHash: "h", Label: "联系客户",
	})
	require.NoError(t, err)

	require.NoError(t, ts.DeleteMemo(ctx, &store.DeleteMemo{ID: memo.ID}))
	got, err := ts.GetMemoActionItem(ctx, &store.FindMemoActionItem{ID: &item.ID})
	require.NoError(t, err)
	require.Nil(t, got, "deleting the memo removes its action item associations")
}

func TestMemoActionItemsDeletedWithSpace(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, assignee, space, memo := createActionItemFixture(ctx, t, ts)
	item, err := ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID: "action-item-cascade-space", MemoID: memo.ID, SpaceID: space.ID,
		CreatorID: owner.ID, AssigneeID: assignee.ID,
		AnchorPath: "1/0", ContentHash: "h", Label: "联系客户",
	})
	require.NoError(t, err)

	_, err = ts.DeleteSpace(ctx, &store.DeleteSpace{ID: space.ID, ActorUserID: owner.ID})
	require.NoError(t, err)
	got, err := ts.GetMemoActionItem(ctx, &store.FindMemoActionItem{ID: &item.ID})
	require.NoError(t, err)
	require.Nil(t, got, "deleting the Space removes its memos and action item associations")

	// The actor must be a Space administrator; a random user is refused.
	other, err := createTestingUserWithRole(ctx, ts, "space-delete-outsider", store.RoleUser)
	require.NoError(t, err)
	_, err = ts.DeleteSpace(ctx, &store.DeleteSpace{ID: space.ID, ActorUserID: other.ID})
	require.Error(t, err)
}

func TestMemoActionItemsDeletedWithUser(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, assignee, space, memo := createActionItemFixture(ctx, t, ts)
	item, err := ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID: "action-item-cascade-user", MemoID: memo.ID, SpaceID: space.ID,
		CreatorID: owner.ID, AssigneeID: assignee.ID,
		AnchorPath: "1/0", ContentHash: "h", Label: "联系客户",
	})
	require.NoError(t, err)

	// The fixture assignee has no accepted Space membership, so account
	// deletion is allowed; the user sweep removes their assignment.
	result, err := ts.DeleteUser(ctx, &store.DeleteUser{ID: assignee.ID})
	require.NoError(t, err)
	require.NotNil(t, result)
	got, err := ts.GetMemoActionItem(ctx, &store.FindMemoActionItem{ID: &item.ID})
	require.NoError(t, err)
	require.Nil(t, got, "deleting the assignee removes action items assigned to them")
}

func TestMemoActionItemValidation(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	_, err := ts.CreateMemoActionItem(ctx, nil)
	require.Error(t, err)
	_, err = ts.CreateMemoActionItem(ctx, &store.MemoActionItem{UID: "x"})
	require.Error(t, err, "requires memo, space, creator and assignee")
	_, err = ts.CreateMemoActionItem(ctx, &store.MemoActionItem{
		UID: "x", MemoID: 1, SpaceID: 1, CreatorID: 1, AssigneeID: 1,
	})
	require.Error(t, err, "requires a checkbox anchor")
}
