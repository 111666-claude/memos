package test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

// minutesContent is the meeting-minutes body from the task narrative: two
// checkboxes with the identical label "联系客户" separated by another item.
const minutesContent = "# 周会纪要\n\n- [ ] 联系客户\n- [ ] 整理会议记录\n- [ ] 联系客户\n"

// reorderedContent moves the middle item to the front. The two identical
// labels shift to structural paths [1,1] and [1,2]; the first link's anchored
// slot [1,0] now holds different content while its label still has two matches.
const reorderedContent = "# 周会纪要\n\n- [ ] 整理会议记录\n- [ ] 联系客户\n- [ ] 联系客户\n"

type actionItemEnv struct {
	ts         *TestService
	ctx        context.Context
	owner      *store.User
	alice      *store.User
	bob        *store.User
	outside    *store.User
	space      *store.Space
	ownerCtx   context.Context
	aliceCtx   context.Context
	bobCtx     context.Context
	outsideCtx context.Context
}

func newActionItemEnv(t *testing.T) *actionItemEnv {
	t.Helper()
	ctx := context.Background()
	ts := NewTestService(t)
	t.Cleanup(ts.Cleanup)

	owner, err := ts.CreateRegularUser(ctx, "ai-owner")
	require.NoError(t, err)
	alice, err := ts.CreateRegularUser(ctx, "ai-alice")
	require.NoError(t, err)
	bob, err := ts.CreateRegularUser(ctx, "ai-bob")
	require.NoError(t, err)
	outside, err := ts.CreateRegularUser(ctx, "ai-outsider")
	require.NoError(t, err)

	space, err := ts.Store.CreateSpace(ctx, &store.Space{UID: "ai-space", Title: "周会共享空间"}, owner.ID)
	require.NoError(t, err)
	_, err = ts.InviteAndAcceptSpaceMember(ctx, &store.SpaceMember{
		SpaceID: space.ID, UserID: alice.ID, Role: store.SpaceMemberRoleUser,
	}, owner.ID)
	require.NoError(t, err)
	_, err = ts.InviteAndAcceptSpaceMember(ctx, &store.SpaceMember{
		SpaceID: space.ID, UserID: bob.ID, Role: store.SpaceMemberRoleUser,
	}, owner.ID)
	require.NoError(t, err)

	return &actionItemEnv{
		ts: ts, ctx: ctx, owner: owner, alice: alice, bob: bob, outside: outside, space: space,
		ownerCtx:   ts.CreateUserContext(ctx, owner.ID),
		aliceCtx:   ts.CreateUserContext(ctx, alice.ID),
		bobCtx:     ts.CreateUserContext(ctx, bob.ID),
		outsideCtx: ts.CreateUserContext(ctx, outside.ID),
	}
}

func (e *actionItemEnv) createMinutesMemo(t *testing.T, content string) *apipb.Memo {
	t.Helper()
	spaceName := "spaces/" + e.space.UID
	memo, err := e.ts.Service.CreateMemo(e.ownerCtx, &apipb.CreateMemoRequest{
		MemoId: "ai-minutes",
		Memo: &apipb.Memo{
			Content:    content,
			Visibility: apipb.Visibility_SPACE,
			Space:      &spaceName,
		},
	})
	require.NoError(t, err)
	return memo
}

func (e *actionItemEnv) checkboxes(t *testing.T, memoName string) []*apipb.MemoCheckbox {
	t.Helper()
	resp, err := e.ts.Service.ListMemoActionCheckboxes(e.ownerCtx, &apipb.ListMemoActionCheckboxesRequest{Parent: memoName})
	require.NoError(t, err)
	return resp.GetCheckboxes()
}

func (e *actionItemEnv) createLink(t *testing.T, memoName string, assigneeUsername string, checkbox *apipb.MemoCheckbox) *apipb.MemoActionItem {
	t.Helper()
	item, err := e.ts.Service.CreateMemoActionItem(e.ownerCtx, &apipb.CreateMemoActionItemRequest{
		Parent: memoName,
		ActionItem: &apipb.MemoActionItem{
			Assignee: fmt.Sprintf("users/%s", assigneeUsername),
			Checkbox: checkbox,
		},
	})
	require.NoError(t, err)
	return item
}

func maskPaths(paths ...string) *fieldmaskpb.FieldMask {
	return &fieldmaskpb.FieldMask{Paths: paths}
}

// TestMemoActionItemTwoSameNameReorderAndConcurrentCompletion is the acceptance
// narrative from the task: two identically named checkboxes are bound to two
// members with distinct anchors; a reorder makes one link ambiguous and pending
// without attaching it to the other same-named item; the two assignees
// complete their own items concurrently; ownership and the body stay intact.
func TestMemoActionItemTwoSameNameReorderAndConcurrentCompletion(t *testing.T) {
	env := newActionItemEnv(t)
	memo := env.createMinutesMemo(t, minutesContent)
	memoName := memo.Name

	boxes := env.checkboxes(t, memoName)
	require.Len(t, boxes, 3)
	contactAlice := boxes[0]
	organize := boxes[1]
	contactBob := boxes[2]
	require.Equal(t, "联系客户", contactAlice.GetLabel())
	require.Equal(t, "整理会议记录", organize.GetLabel())
	require.Equal(t, "联系客户", contactBob.GetLabel())
	require.Equal(t, contactAlice.GetContentHash(), contactBob.GetContentHash(), "same label has one content version")
	require.Equal(t, []int32{1, 0}, contactAlice.GetPath())
	require.Equal(t, []int32{1, 2}, contactBob.GetPath())
	require.Equal(t, int32(0), contactAlice.GetSameLabelOrdinal())
	require.Equal(t, int32(1), contactBob.GetSameLabelOrdinal())
	require.Empty(t, contactAlice.GetActionItem(), "checkboxes start unassociated")

	// Bind each same-named checkbox to a different member.
	itemA := env.createLink(t, memoName, env.alice.Username, contactAlice)
	itemB := env.createLink(t, memoName, env.bob.Username, contactBob)
	require.Contains(t, itemA.GetName(), memoName+"/actionItems/")
	require.NotEqual(t, itemA.GetName(), itemB.GetName())
	require.Equal(t, "users/"+env.alice.Username, itemA.GetAssignee())
	require.Equal(t, env.alice.Username, itemA.GetAssigneeUser().GetUsername())
	require.Equal(t, apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_ACTIVE, itemA.GetStatus())
	require.Equal(t, []int32{1, 0}, itemA.GetResolvedCheckbox().GetPath())
	require.Equal(t, int32(0), itemA.GetResolvedCheckbox().GetSameLabelOrdinal())
	require.Equal(t, apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_ACTIVE, itemB.GetStatus())
	require.Equal(t, []int32{1, 2}, itemB.GetResolvedCheckbox().GetPath())
	require.Equal(t, int32(1), itemB.GetResolvedCheckbox().GetSameLabelOrdinal())

	// The checkbox discovery view now marks exactly the two linked boxes.
	boxes = env.checkboxes(t, memoName)
	require.Equal(t, itemA.GetName(), boxes[0].GetActionItem())
	require.Empty(t, boxes[1].GetActionItem(), "the unrelated middle checkbox stays unassociated")
	require.Equal(t, itemB.GetName(), boxes[2].GetActionItem())

	// Creating links never rewrites the memo body.
	fetched, err := env.ts.Service.GetMemo(env.ownerCtx, &apipb.GetMemoRequest{Name: memoName})
	require.NoError(t, err)
	require.Equal(t, minutesContent, fetched.GetContent())

	// Rearrange the body so the first link's stable slot changes content while
	// its label still occurs twice.
	_, err = env.ts.Service.UpdateMemo(env.ownerCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memoName, Content: reorderedContent},
		UpdateMask: maskPaths("content"),
	})
	require.NoError(t, err)

	items, err := env.ts.Service.ListMemoActionItems(env.ownerCtx, &apipb.ListMemoActionItemsRequest{Parent: memoName})
	require.NoError(t, err)
	require.Len(t, items.GetActionItems(), 2)
	byName := map[string]*apipb.MemoActionItem{}
	for _, item := range items.GetActionItems() {
		byName[item.GetName()] = item
	}
	pendingA := byName[itemA.GetName()]
	activeB := byName[itemB.GetName()]

	require.Equal(t, apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_PENDING_CONFIRMATION, pendingA.GetStatus(),
		"the moved, duplicated link must be marked pending confirmation")
	require.Nil(t, pendingA.GetResolvedCheckbox(), "a pending link must not point at a guessed same-named checkbox")
	require.Equal(t, []int32{1, 0}, pendingA.GetAnchor().GetPath(), "the original stable anchor is retained")

	require.Equal(t, apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_ACTIVE, activeB.GetStatus(),
		"the link whose stable slot still holds the same content stays active")
	require.NotNil(t, activeB.GetResolvedCheckbox())
	require.Equal(t, []int32{1, 2}, activeB.GetResolvedCheckbox().GetPath())
	require.Equal(t, int32(1), activeB.GetResolvedCheckbox().GetSameLabelOrdinal())

	// The pending link marks no checkbox in the discovery view; the active link
	// still marks its own slot and never the other same-named item.
	boxes = env.checkboxes(t, memoName)
	require.Empty(t, boxes[0].GetActionItem(), "path [1,0] now holds the moved middle item")
	require.Empty(t, boxes[1].GetActionItem(), "the first 联系客户 after reorder is not claimed by the pending link")
	require.Equal(t, itemB.GetName(), boxes[2].GetActionItem())

	// Two assignees complete their own items concurrently.
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Go(func() {
		_, e := env.ts.Service.UpdateMemoActionItem(env.aliceCtx, &apipb.UpdateMemoActionItemRequest{
			ActionItem: &apipb.MemoActionItem{Name: itemA.GetName(), Completed: true},
			UpdateMask: maskPaths("completed"),
		})
		errCh <- e
	})
	wg.Go(func() {
		_, e := env.ts.Service.UpdateMemoActionItem(env.bobCtx, &apipb.UpdateMemoActionItemRequest{
			ActionItem: &apipb.MemoActionItem{Name: itemB.GetName(), Completed: true},
			UpdateMask: maskPaths("completed"),
		})
		errCh <- e
	})
	wg.Wait()
	close(errCh)
	for e := range errCh {
		require.NoError(t, e, "both assignees update their own completion independently")
	}

	// Read back through each assignee's own context.
	doneA, err := env.ts.Service.GetMemoActionItem(env.aliceCtx, &apipb.GetMemoActionItemRequest{Name: itemA.GetName()})
	require.NoError(t, err)
	require.True(t, doneA.GetCompleted(), "alice's item is completed")
	require.NotNil(t, doneA.GetCompletedTime())
	doneB, err := env.ts.Service.GetMemoActionItem(env.bobCtx, &apipb.GetMemoActionItemRequest{Name: itemB.GetName()})
	require.NoError(t, err)
	require.True(t, doneB.GetCompleted(), "bob's item is completed")
	require.NotNil(t, doneB.GetCompletedTime())

	// Persisted rows keep the original ownership attribution; concurrent
	// completion never swaps the two same-named links.
	memoUID := strings.TrimPrefix(memo.GetName(), "memos/")
	storeMemo, err := env.ts.Store.GetMemo(env.ctx, &store.FindMemo{UID: &memoUID})
	require.NoError(t, err)
	require.NotNil(t, storeMemo)
	stored, err := env.ts.Store.ListMemoActionItems(env.ctx, &store.FindMemoActionItem{MemoID: &storeMemo.ID})
	require.NoError(t, err)
	require.Len(t, stored, 2)
	storedByUID := map[string]*store.MemoActionItem{}
	for _, row := range stored {
		storedByUID[row.UID] = row
	}
	rowA := storedByUID[itemA.GetName()[len(memoName)+len("/actionItems/"):]]
	rowB := storedByUID[itemB.GetName()[len(memoName)+len("/actionItems/"):]]
	require.Equal(t, env.alice.ID, rowA.AssigneeID, "link A stays owned by alice")
	require.Equal(t, env.bob.ID, rowB.AssigneeID, "link B stays owned by bob")
	require.True(t, rowA.Completed)
	require.True(t, rowB.Completed)
	require.Equal(t, env.alice.ID, rowA.CompletedBy, "completion actor is recorded per row")
	require.Equal(t, env.bob.ID, rowB.CompletedBy)
	require.Equal(t, "1/0", rowA.AnchorPath, "A keeps its original stable position")
	require.Equal(t, "1/2", rowB.AnchorPath, "B keeps its original stable position")

	// Completion updates never rewrite the memo body: the reordered markdown is
	// byte-identical and both raw checkboxes remain unchecked markers.
	fetched, err = env.ts.Service.GetMemo(env.ownerCtx, &apipb.GetMemoRequest{Name: memoName})
	require.NoError(t, err)
	require.Equal(t, reorderedContent, fetched.GetContent(), "independent completion must not edit the memo body")
	boxes = env.checkboxes(t, memoName)
	for _, box := range boxes {
		require.False(t, box.GetChecked(), "the Markdown checkbox markers are untouched by action completion")
	}
}

// TestMemoActionItemRevocationBlocksImmediately verifies that removing Space
// membership denies every action-item operation on the next call and that a
// denied mutation does not persist.
func TestMemoActionItemRevocationBlocksImmediately(t *testing.T) {
	env := newActionItemEnv(t)
	memo := env.createMinutesMemo(t, minutesContent)
	boxes := env.checkboxes(t, memo.Name)
	item := env.createLink(t, memo.Name, env.alice.Username, boxes[0])

	// The assignee can use the feature while membership is active.
	_, err := env.ts.Service.UpdateMemoActionItem(env.aliceCtx, &apipb.UpdateMemoActionItemRequest{
		ActionItem: &apipb.MemoActionItem{Name: item.GetName(), Completed: true},
		UpdateMask: maskPaths("completed"),
	})
	require.NoError(t, err)
	_, err = env.ts.Service.ListMemoActionItems(env.aliceCtx, &apipb.ListMemoActionItemsRequest{Parent: memo.Name})
	require.NoError(t, err)

	// Revoke alice's Space membership.
	require.NoError(t, env.ts.Store.DeleteSpaceMember(env.ctx, &store.DeleteSpaceMember{
		SpaceID: env.space.ID, UserID: env.alice.ID,
	}, env.owner.ID))

	denied := func(t *testing.T, err error) {
		t.Helper()
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	}

	_, err = env.ts.Service.ListMemoActionCheckboxes(env.aliceCtx, &apipb.ListMemoActionCheckboxesRequest{Parent: memo.Name})
	denied(t, err)
	_, err = env.ts.Service.ListMemoActionItems(env.aliceCtx, &apipb.ListMemoActionItemsRequest{Parent: memo.Name})
	denied(t, err)
	_, err = env.ts.Service.GetMemoActionItem(env.aliceCtx, &apipb.GetMemoActionItemRequest{Name: item.GetName()})
	denied(t, err)
	_, err = env.ts.Service.UpdateMemoActionItem(env.aliceCtx, &apipb.UpdateMemoActionItemRequest{
		ActionItem: &apipb.MemoActionItem{Name: item.GetName(), Completed: false},
		UpdateMask: maskPaths("completed"),
	})
	denied(t, err)
	_, err = env.ts.Service.ConfirmMemoActionItem(env.aliceCtx, &apipb.ConfirmMemoActionItemRequest{
		Name: item.GetName(), Checkbox: boxes[1],
	})
	denied(t, err)
	_, err = env.ts.Service.DeleteMemoActionItem(env.aliceCtx, &apipb.DeleteMemoActionItemRequest{Name: item.GetName()})
	denied(t, err)
	_, err = env.ts.Service.CreateMemoActionItem(env.aliceCtx, &apipb.CreateMemoActionItemRequest{
		Parent:     memo.Name,
		ActionItem: &apipb.MemoActionItem{Assignee: "users/" + env.alice.Username, Checkbox: boxes[1]},
	})
	denied(t, err)

	// The denied un-complete did not write: the item stays completed. The owner
	// (Space administrator) retains access.
	got, err := env.ts.Service.GetMemoActionItem(env.ownerCtx, &apipb.GetMemoActionItemRequest{Name: item.GetName()})
	require.NoError(t, err)
	require.True(t, got.GetCompleted(), "a revoked member's denied update must not change stored state")
	listed, err := env.ts.Service.ListMemoActionItems(env.ownerCtx, &apipb.ListMemoActionItemsRequest{Parent: memo.Name})
	require.NoError(t, err)
	require.Len(t, listed.GetActionItems(), 1)
}

// TestMemoActionItemConfirmRelinksPending verifies the explicit confirmation
// workflow and its input validation.
func TestMemoActionItemConfirmRelinksPending(t *testing.T) {
	env := newActionItemEnv(t)
	memo := env.createMinutesMemo(t, minutesContent)
	boxes := env.checkboxes(t, memo.Name)
	pending := env.createLink(t, memo.Name, env.alice.Username, boxes[0])

	_, err := env.ts.Service.UpdateMemo(env.ownerCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memo.Name, Content: reorderedContent},
		UpdateMask: maskPaths("content"),
	})
	require.NoError(t, err)

	items, err := env.ts.Service.ListMemoActionItems(env.ownerCtx, &apipb.ListMemoActionItemsRequest{Parent: memo.Name})
	require.NoError(t, err)
	require.Equal(t, apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_PENDING_CONFIRMATION, items.GetActionItems()[0].GetStatus())

	// Refresh descriptors against the reordered body and explicitly pick the
	// first current "联系客户" (path [1,1]).
	boxes = env.checkboxes(t, memo.Name)
	var chosen *apipb.MemoCheckbox
	for _, box := range boxes {
		if box.GetPath()[0] == 1 && box.GetPath()[1] == 1 && box.GetLabel() == "联系客户" {
			chosen = box
		}
	}
	require.NotNil(t, chosen)

	confirmed, err := env.ts.Service.ConfirmMemoActionItem(env.ownerCtx, &apipb.ConfirmMemoActionItemRequest{
		Name: pending.GetName(), Checkbox: chosen,
	})
	require.NoError(t, err)
	require.Equal(t, apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_ACTIVE, confirmed.GetStatus())
	require.Equal(t, []int32{1, 1}, confirmed.GetResolvedCheckbox().GetPath())
	require.Equal(t, []int32{1, 1}, confirmed.GetAnchor().GetPath())

	// A selector that does not match the current body is rejected.
	_, err = env.ts.Service.ConfirmMemoActionItem(env.ownerCtx, &apipb.ConfirmMemoActionItemRequest{
		Name: pending.GetName(),
		Checkbox: &apipb.MemoCheckbox{
			Path:        []int32{1, 0},
			ContentHash: chosen.GetContentHash(), // path [1,0] now holds a different label
		},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// A fabricated hash is rejected too.
	_, err = env.ts.Service.ConfirmMemoActionItem(env.ownerCtx, &apipb.ConfirmMemoActionItemRequest{
		Name:     pending.GetName(),
		Checkbox: &apipb.MemoCheckbox{Path: chosen.GetPath(), ContentHash: "0000000000000000000000000000000000000000000000000000000000000000"},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

// TestMemoActionItemAuthorizationAndValidation covers membership, role rules,
// assignee validation, mask validation and the Space-only placement gate.
func TestMemoActionItemAuthorizationAndValidation(t *testing.T) {
	env := newActionItemEnv(t)
	memo := env.createMinutesMemo(t, minutesContent)
	boxes := env.checkboxes(t, memo.Name)

	// An outsider cannot read the checkbox list or create links.
	_, err := env.ts.Service.ListMemoActionCheckboxes(env.outsideCtx, &apipb.ListMemoActionCheckboxesRequest{Parent: memo.Name})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = env.ts.Service.CreateMemoActionItem(env.outsideCtx, &apipb.CreateMemoActionItemRequest{
		Parent:     memo.Name,
		ActionItem: &apipb.MemoActionItem{Assignee: "users/" + env.alice.Username, Checkbox: boxes[0]},
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// The assignee must be an active member of the same Space.
	stranger, err := env.ts.CreateRegularUser(ctx0(), "ai-stranger")
	require.NoError(t, err)
	_, err = env.ts.Service.CreateMemoActionItem(env.ownerCtx, &apipb.CreateMemoActionItemRequest{
		Parent:     memo.Name,
		ActionItem: &apipb.MemoActionItem{Assignee: "users/" + stranger.Username, Checkbox: boxes[0]},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// A selector stale relative to the body is rejected.
	_, err = env.ts.Service.CreateMemoActionItem(env.ownerCtx, &apipb.CreateMemoActionItemRequest{
		Parent: memo.Name,
		ActionItem: &apipb.MemoActionItem{
			Assignee: "users/" + env.alice.Username,
			Checkbox: &apipb.MemoCheckbox{Path: boxes[0].GetPath(), ContentHash: "stale-hash"},
		},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// Missing checkbox / assignee / mask are argument errors.
	_, err = env.ts.Service.CreateMemoActionItem(env.ownerCtx, &apipb.CreateMemoActionItemRequest{
		Parent:     memo.Name,
		ActionItem: &apipb.MemoActionItem{Assignee: "users/" + env.alice.Username},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	item := env.createLink(t, memo.Name, env.alice.Username, boxes[0])
	_, err = env.ts.Service.UpdateMemoActionItem(env.aliceCtx, &apipb.UpdateMemoActionItemRequest{
		ActionItem: &apipb.MemoActionItem{Name: item.GetName(), Completed: true},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err), "update_mask is required")
	_, err = env.ts.Service.UpdateMemoActionItem(env.ownerCtx, &apipb.UpdateMemoActionItemRequest{
		ActionItem: &apipb.MemoActionItem{Name: item.GetName()},
		UpdateMask: maskPaths("unknown_field"),
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// A regular member who is neither creator nor assignee cannot complete or
	// delete the link. Bob is a Space USER, not an administrator.
	_, err = env.ts.Service.UpdateMemoActionItem(env.bobCtx, &apipb.UpdateMemoActionItemRequest{
		ActionItem: &apipb.MemoActionItem{Name: item.GetName(), Completed: true},
		UpdateMask: maskPaths("completed"),
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = env.ts.Service.DeleteMemoActionItem(env.bobCtx, &apipb.DeleteMemoActionItemRequest{Name: item.GetName()})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// The assignee may delete their own link.
	_, err = env.ts.Service.DeleteMemoActionItem(env.aliceCtx, &apipb.DeleteMemoActionItemRequest{Name: item.GetName()})
	require.NoError(t, err)
	_, err = env.ts.Service.GetMemoActionItem(env.ownerCtx, &apipb.GetMemoActionItemRequest{Name: item.GetName()})
	require.Equal(t, codes.NotFound, status.Code(err))

	// An instance administrator participates without Space membership.
	admin, err := env.ts.CreateHostUser(env.ctx, "ai-instance-admin")
	require.NoError(t, err)
	adminCtx := env.ts.CreateUserContext(env.ctx, admin.ID)
	listed, err := env.ts.Service.ListMemoActionItems(adminCtx, &apipb.ListMemoActionItemsRequest{Parent: memo.Name})
	require.NoError(t, err)
	require.Empty(t, listed.GetActionItems(), "the deleted link leaves an empty list")
	_, err = env.ts.Service.ListMemoActionCheckboxes(adminCtx, &apipb.ListMemoActionCheckboxesRequest{Parent: memo.Name})
	require.NoError(t, err)

	// Action items are rejected on memos not placed in a Space.
	privateMemo, err := env.ts.Service.CreateMemo(env.ownerCtx, &apipb.CreateMemoRequest{
		MemoId: "ai-private-memo",
		Memo:   &apipb.Memo{Content: "- [ ] 个人待办\n", Visibility: apipb.Visibility_PRIVATE},
	})
	require.NoError(t, err)
	_, err = env.ts.Service.CreateMemoActionItem(env.ownerCtx, &apipb.CreateMemoActionItemRequest{
		Parent:     privateMemo.GetName(),
		ActionItem: &apipb.MemoActionItem{Assignee: "users/" + env.alice.Username, Checkbox: &apipb.MemoCheckbox{Path: []int32{0, 0}, ContentHash: "x"}},
	})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// TestMemoActionItemsOptionalAndUnlinkedCheckboxesUnaffected verifies that a
// Space memo without associations keeps working exactly as before and that
// ordinary checkbox toggling through a whole-memo edit still works.
func TestMemoActionItemsOptionalAndUnlinkedCheckboxesUnaffected(t *testing.T) {
	env := newActionItemEnv(t)
	memo := env.createMinutesMemo(t, "- [ ] 普通复选框\n- [ ] 另一个普通复选框\n")

	items, err := env.ts.Service.ListMemoActionItems(env.ownerCtx, &apipb.ListMemoActionItemsRequest{Parent: memo.Name})
	require.NoError(t, err)
	require.Empty(t, items.GetActionItems())

	boxes := env.checkboxes(t, memo.Name)
	require.Len(t, boxes, 2)
	for _, box := range boxes {
		require.Empty(t, box.GetActionItem())
		require.False(t, box.GetChecked())
	}

	// The original path of toggling a checkbox by editing the whole body works.
	toggled := "- [x] 普通复选框\n- [ ] 另一个普通复选框\n"
	updated, err := env.ts.Service.UpdateMemo(env.ownerCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memo.Name, Content: toggled},
		UpdateMask: maskPaths("content"),
	})
	require.NoError(t, err)
	require.Equal(t, toggled, updated.GetContent())
	boxes = env.checkboxes(t, memo.Name)
	require.True(t, boxes[0].GetChecked())
	require.False(t, boxes[1].GetChecked())

	// The feature remains opt-in: still no action items after the manual edit.
	items, err = env.ts.Service.ListMemoActionItems(env.ownerCtx, &apipb.ListMemoActionItemsRequest{Parent: memo.Name})
	require.NoError(t, err)
	require.Empty(t, items.GetActionItems())
}

// ctx0 returns a fresh background context for one-off fixture users.
func ctx0() context.Context { return context.Background() }
