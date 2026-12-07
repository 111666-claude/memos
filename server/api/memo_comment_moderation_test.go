package api

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// This file verifies the author-optional comment review mode:
//
//   - memos created before the feature (and memos with the mode off) keep
//     immediate, publicly visible comments;
//   - on a moderation-enabled public memo, a comment by another signed-in user
//     starts PENDING at version 1 and is visible only to the commenter and the
//     parent memo author, in both the thread listing and direct name reads;
//   - approve/reject require the status version, concurrent duplicate
//     approvals linearize to exactly one transition, and approval emits the
//     comment notification exactly once;
//   - after the author withdraws the parent's public visibility, unreviewed and
//     rejected comments remain unreadable even when their resource name is
//     guessed, while the approved comment keeps its own audience.

func moderationTestUser(ctx context.Context, t *testing.T, svc *APIService, username string) *store.User {
	t.Helper()
	user, err := svc.Store.CreateUser(ctx, &store.User{
		Username: username,
		Role:     store.RoleUser,
		Email:    username + "@example.com",
	})
	require.NoError(t, err)
	return user
}

func moderationCreateMemo(ctx context.Context, t *testing.T, svc *APIService, memo *apipb.Memo) *apipb.Memo {
	t.Helper()
	created, err := svc.CreateMemo(ctx, &apipb.CreateMemoRequest{Memo: memo})
	require.NoError(t, err)
	return created
}

func moderationCreateComment(ctx context.Context, t *testing.T, svc *APIService, parentName, content string) *apipb.Memo {
	t.Helper()
	comment, err := svc.CreateMemo(ctx, &apipb.CreateMemoRequest{
		Memo: &apipb.Memo{
			Parent:     &parentName,
			Content:    content,
			Visibility: apipb.Visibility_PUBLIC,
		},
	})
	require.NoError(t, err)
	return comment
}

func moderationThreadNames(ctx context.Context, t *testing.T, svc *APIService, parentName string) []string {
	t.Helper()
	resp, err := svc.ListMemos(ctx, &apipb.ListMemosRequest{
		PageSize: 100,
		Filter:   fmt.Sprintf(`parent == "%s"`, parentName),
	})
	require.NoError(t, err)
	names := make([]string, 0, len(resp.Memos))
	for _, memo := range resp.Memos {
		names = append(names, memo.Name)
	}
	return names
}

func moderationAllMemoNames(ctx context.Context, t *testing.T, svc *APIService) []string {
	t.Helper()
	resp, err := svc.ListMemos(ctx, &apipb.ListMemosRequest{PageSize: 1000})
	require.NoError(t, err)
	names := make([]string, 0, len(resp.Memos))
	for _, memo := range resp.Memos {
		names = append(names, memo.Name)
	}
	return names
}

func moderationRequireReadable(ctx context.Context, t *testing.T, svc *APIService, name string) *apipb.Memo {
	t.Helper()
	memo, err := svc.GetMemo(ctx, &apipb.GetMemoRequest{Name: name})
	require.NoError(t, err, "expected %s to be readable", name)
	return memo
}

func moderationRequireHidden(ctx context.Context, t *testing.T, svc *APIService, name string) {
	t.Helper()
	_, err := svc.GetMemo(ctx, &apipb.GetMemoRequest{Name: name})
	require.Error(t, err, "expected %s to be hidden", name)
	require.Equal(t, codes.NotFound, status.Code(err),
		"a restricted comment guessed by name must look missing, got %v", err)
}

func moderationStoreID(ctx context.Context, t *testing.T, svc *APIService, name string) int32 {
	t.Helper()
	uid, err := ExtractMemoUIDFromName(name)
	require.NoError(t, err)
	memo, err := svc.Store.GetMemo(ctx, &store.FindMemo{UID: &uid})
	require.NoError(t, err)
	require.NotNil(t, memo)
	return memo.ID
}

// moderationCommentNotifications counts MEMO_COMMENT inbox items for receiver
// that reference the given comment memo.
func moderationCommentNotifications(ctx context.Context, t *testing.T, svc *APIService, receiverID, commentID int32) int {
	t.Helper()
	inboxes, err := svc.Store.ListInboxes(ctx, &store.FindInbox{ReceiverID: &receiverID})
	require.NoError(t, err)
	count := 0
	for _, inbox := range inboxes {
		if inbox.Message == nil || inbox.Message.GetType() != storepb.InboxMessage_MEMO_COMMENT {
			continue
		}
		payload := inbox.Message.GetMemoComment()
		if payload != nil && payload.GetMemoId() == commentID {
			count++
		}
	}
	return count
}

func moderationReviewRequest(name string, decision apipb.CommentReviewDecision, version int32) *apipb.ReviewMemoCommentRequest {
	return &apipb.ReviewMemoCommentRequest{
		Name:            name,
		Decision:        decision,
		ExpectedVersion: version,
	}
}

// TestMemoCommentModerationScenario runs the full two-commenter, concurrent
// approval, permission-withdrawal verification of the visible set.
func TestMemoCommentModerationScenario(t *testing.T) {
	ctx := context.Background()
	svc := newIntegrationService(t)

	// Allow anonymous list reads so the anonymous visibility gate is exercised
	// against a genuinely public instance policy.
	_, err := svc.Store.UpsertInstanceSetting(ctx, &storepb.InstanceSetting{
		Key: storepb.InstanceSettingKey_ACCESS,
		Value: &storepb.InstanceSetting_AccessSetting{
			AccessSetting: &storepb.InstanceAccessSetting{
				AccessMode: storepb.InstanceAccessMode_INSTANCE_ACCESS_MODE_PUBLIC,
			},
		},
	})
	require.NoError(t, err)

	author := moderationTestUser(ctx, t, svc, "mod-author")
	bob := moderationTestUser(ctx, t, svc, "mod-bob")
	carol := moderationTestUser(ctx, t, svc, "mod-carol")
	dave := moderationTestUser(ctx, t, svc, "mod-dave")
	authorCtx := userCtx(ctx, author.ID)
	bobCtx := userCtx(ctx, bob.ID)
	carolCtx := userCtx(ctx, carol.ID)
	daveCtx := userCtx(ctx, dave.ID)
	anonCtx := ctx

	// ---- Old memo: moderation defaults off and comments are immediate ----
	legacy := moderationCreateMemo(authorCtx, t, svc, &apipb.Memo{
		Content:    "legacy public memo",
		Visibility: apipb.Visibility_PUBLIC,
	})
	assert.False(t, legacy.GetCommentModerationEnabled())
	legacyBob := moderationCreateComment(bobCtx, t, svc, legacy.Name, "legacy instant comment")
	assert.Equal(t, apipb.CommentReviewStatus_NONE, legacyBob.GetCommentReviewStatus())
	assert.EqualValues(t, 0, legacyBob.GetCommentReviewVersion())
	assert.Contains(t, moderationThreadNames(daveCtx, t, svc, legacy.Name), legacyBob.Name)
	moderationRequireReadable(anonCtx, t, svc, legacyBob.Name)

	// ---- The author opts into review on a new public memo ----
	parent := moderationCreateMemo(authorCtx, t, svc, &apipb.Memo{
		Content:                  "moderated public memo",
		Visibility:               apipb.Visibility_PUBLIC,
		CommentModerationEnabled: true,
	})
	require.True(t, parent.GetCommentModerationEnabled())

	// Two distinct commenters submit pending comments.
	bobComment := moderationCreateComment(bobCtx, t, svc, parent.Name, "bob pending comment")
	carolComment := moderationCreateComment(carolCtx, t, svc, parent.Name, "carol pending comment")
	assert.Equal(t, apipb.CommentReviewStatus_PENDING, bobComment.GetCommentReviewStatus())
	assert.EqualValues(t, 1, bobComment.GetCommentReviewVersion())
	assert.Equal(t, apipb.CommentReviewStatus_PENDING, carolComment.GetCommentReviewStatus())
	assert.EqualValues(t, 1, carolComment.GetCommentReviewVersion())

	bobCommentID := moderationStoreID(ctx, t, svc, bobComment.Name)
	carolCommentID := moderationStoreID(ctx, t, svc, carolComment.Name)
	assert.Equal(t, 0, moderationCommentNotifications(ctx, t, svc, author.ID, bobCommentID),
		"pending comments must not fire the comment notification")
	assert.Equal(t, 0, moderationCommentNotifications(ctx, t, svc, author.ID, carolCommentID))

	// ---- Visible set while both comments are pending ----
	assert.ElementsMatch(t, []string{bobComment.Name, carolComment.Name},
		moderationThreadNames(authorCtx, t, svc, parent.Name), "author sees both pending comments")
	assert.ElementsMatch(t, []string{bobComment.Name},
		moderationThreadNames(bobCtx, t, svc, parent.Name), "commenter Bob sees only his own pending comment")
	assert.ElementsMatch(t, []string{carolComment.Name},
		moderationThreadNames(carolCtx, t, svc, parent.Name), "commenter Carol sees only her own pending comment")
	assert.Empty(t, moderationThreadNames(daveCtx, t, svc, parent.Name), "an outsider sees no pending comments in the thread")
	assert.Empty(t, moderationThreadNames(anonCtx, t, svc, parent.Name), "anonymous callers see no pending comments")

	// Direct name reads enforce the same set, including guessed names.
	moderationRequireReadable(authorCtx, t, svc, bobComment.Name)
	moderationRequireReadable(authorCtx, t, svc, carolComment.Name)
	moderationRequireReadable(bobCtx, t, svc, bobComment.Name)
	moderationRequireReadable(carolCtx, t, svc, carolComment.Name)
	moderationRequireHidden(bobCtx, t, svc, carolComment.Name)
	moderationRequireHidden(carolCtx, t, svc, bobComment.Name)
	moderationRequireHidden(daveCtx, t, svc, bobComment.Name)
	moderationRequireHidden(daveCtx, t, svc, carolComment.Name)
	moderationRequireHidden(anonCtx, t, svc, bobComment.Name)
	moderationRequireHidden(anonCtx, t, svc, carolComment.Name)

	// The general memo feed must not leak pending comments either.
	daveFeed := moderationAllMemoNames(daveCtx, t, svc)
	assert.NotContains(t, daveFeed, bobComment.Name)
	assert.NotContains(t, daveFeed, carolComment.Name)
	anonFeed := moderationAllMemoNames(anonCtx, t, svc)
	assert.NotContains(t, anonFeed, bobComment.Name)
	assert.NotContains(t, anonFeed, carolComment.Name)

	// ---- Review authorization: only the parent memo author (or admin) ----
	_, err = svc.ReviewMemoComment(daveCtx, moderationReviewRequest(bobComment.Name, apipb.CommentReviewDecision_APPROVE, 1))
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "outsider cannot review")
	_, err = svc.ReviewMemoComment(bobCtx, moderationReviewRequest(bobComment.Name, apipb.CommentReviewDecision_APPROVE, 1))
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "the commenter cannot self-approve")

	// ---- Concurrent approvals of Bob's comment carrying the same version ----
	const concurrentReviewers = 16
	var wg sync.WaitGroup
	reviewErrs := make([]error, concurrentReviewers)
	for i := 0; i < concurrentReviewers; i++ {
		index := i
		wg.Go(func() {
			_, reviewErrs[index] = svc.ReviewMemoComment(authorCtx,
				moderationReviewRequest(bobComment.Name, apipb.CommentReviewDecision_APPROVE, 1))
		})
	}
	wg.Wait()

	successes, conflicts, unexpected := 0, 0, []error{}
	for _, reviewErr := range reviewErrs {
		switch {
		case reviewErr == nil:
			successes++
		case status.Code(reviewErr) == codes.FailedPrecondition:
			conflicts++
		default:
			unexpected = append(unexpected, reviewErr)
		}
	}
	require.Empty(t, unexpected, "concurrent reviews must only win or hit the version conflict: %v", unexpected)
	assert.Equal(t, 1, successes, "exactly one concurrent approval performs the transition")
	assert.Equal(t, concurrentReviewers-1, conflicts, "every stale concurrent approval is rejected")

	bobApproved := moderationRequireReadable(authorCtx, t, svc, bobComment.Name)
	assert.Equal(t, apipb.CommentReviewStatus_APPROVED, bobApproved.GetCommentReviewStatus())
	assert.EqualValues(t, 2, bobApproved.GetCommentReviewVersion())
	// The winning transition is the only one that notifies.
	assert.Equal(t, 1, moderationCommentNotifications(ctx, t, svc, author.ID, bobCommentID),
		"approval notifies exactly once despite concurrent reviewers")
	bobView := moderationRequireReadable(bobCtx, t, svc, bobComment.Name)
	assert.Equal(t, apipb.CommentReviewStatus_APPROVED, bobView.GetCommentReviewStatus())
	assert.EqualValues(t, 2, bobView.GetCommentReviewVersion())

	// Replaying the old version, or reviewing the now-approved row at the new
	// version, is a version/state conflict and adds no notification.
	_, err = svc.ReviewMemoComment(authorCtx, moderationReviewRequest(bobComment.Name, apipb.CommentReviewDecision_APPROVE, 1))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = svc.ReviewMemoComment(authorCtx, moderationReviewRequest(bobComment.Name, apipb.CommentReviewDecision_REJECT, 2))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, moderationCommentNotifications(ctx, t, svc, author.ID, bobCommentID))

	// ---- Carol's second comment is rejected with the version guard ----
	carolRejected := moderationCreateComment(carolCtx, t, svc, parent.Name, "carol rejected comment")
	require.Equal(t, apipb.CommentReviewStatus_PENDING, carolRejected.GetCommentReviewStatus())
	carolRejectedID := moderationStoreID(ctx, t, svc, carolRejected.Name)
	rejectedResp, err := svc.ReviewMemoComment(authorCtx,
		moderationReviewRequest(carolRejected.Name, apipb.CommentReviewDecision_REJECT, 1))
	require.NoError(t, err)
	assert.Equal(t, apipb.CommentReviewStatus_REJECTED, rejectedResp.GetCommentReviewStatus())
	assert.EqualValues(t, 2, rejectedResp.GetCommentReviewVersion())
	assert.Equal(t, 0, moderationCommentNotifications(ctx, t, svc, author.ID, carolRejectedID),
		"rejection does not send the comment notification")
	moderationRequireReadable(carolCtx, t, svc, carolRejected.Name)
	moderationRequireReadable(authorCtx, t, svc, carolRejected.Name)
	moderationRequireHidden(daveCtx, t, svc, carolRejected.Name)

	// Carol's first comment stays PENDING: it is the unreviewed comment that
	// must survive the permission withdrawal hidden.

	// ---- One permission withdrawal: the parent becomes PRIVATE ----
	_, err = svc.UpdateMemo(authorCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: parent.Name, Visibility: apipb.Visibility_PRIVATE},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"visibility"}},
	})
	require.NoError(t, err)
	_, err = svc.GetMemo(daveCtx, &apipb.GetMemoRequest{Name: parent.Name})
	require.Error(t, err, "the withdrawn parent is no longer readable by an outsider")

	// ---- Visible set after the withdrawal ----
	// Dave (outsider) sees only Bob's approved comment; Carol's pending and
	// rejected comments stay hidden even by guessed resource names.
	assert.ElementsMatch(t, []string{bobComment.Name},
		moderationThreadNames(daveCtx, t, svc, parent.Name))
	moderationRequireHidden(daveCtx, t, svc, carolComment.Name)
	moderationRequireHidden(daveCtx, t, svc, carolRejected.Name)
	moderationRequireReadable(daveCtx, t, svc, bobComment.Name) // approved keeps its own PUBLIC audience

	// Anonymous callers see the same set.
	assert.ElementsMatch(t, []string{bobComment.Name},
		moderationThreadNames(anonCtx, t, svc, parent.Name))
	moderationRequireHidden(anonCtx, t, svc, carolComment.Name)
	moderationRequireHidden(anonCtx, t, svc, carolRejected.Name)

	// The author keeps the full moderation queue and thread after withdrawing.
	assert.ElementsMatch(t,
		[]string{bobComment.Name, carolComment.Name, carolRejected.Name},
		moderationThreadNames(authorCtx, t, svc, parent.Name))
	// Carol sees her pending and rejected comments plus Bob's approved one.
	assert.ElementsMatch(t,
		[]string{bobComment.Name, carolComment.Name, carolRejected.Name},
		moderationThreadNames(carolCtx, t, svc, parent.Name))
	// Bob sees the approved comment only; Carol's restricted comments are excluded.
	assert.ElementsMatch(t, []string{bobComment.Name},
		moderationThreadNames(bobCtx, t, svc, parent.Name))

	// The author's comment count counts the comments the author can read.
	parentAfterWithdrawal := moderationRequireReadable(authorCtx, t, svc, parent.Name)
	assert.EqualValues(t, 3, parentAfterWithdrawal.GetCommentCount())
}

// TestMemoCommentModerationToggle verifies the author can turn the mode on
// and off through UpdateMemo with the field mask, and that the switch only
// affects comments created afterwards; old pending comments stay pending.
func TestMemoCommentModerationToggle(t *testing.T) {
	ctx := context.Background()
	svc := newIntegrationService(t)

	author := moderationTestUser(ctx, t, svc, "toggle-author")
	bob := moderationTestUser(ctx, t, svc, "toggle-bob")
	carol := moderationTestUser(ctx, t, svc, "toggle-carol")
	dave := moderationTestUser(ctx, t, svc, "toggle-dave")
	authorCtx := userCtx(ctx, author.ID)
	bobCtx := userCtx(ctx, bob.ID)
	carolCtx := userCtx(ctx, carol.ID)
	daveCtx := userCtx(ctx, dave.ID)

	parent := moderationCreateMemo(authorCtx, t, svc, &apipb.Memo{
		Content:    "toggle moderation",
		Visibility: apipb.Visibility_PUBLIC,
	})
	assert.False(t, parent.GetCommentModerationEnabled())

	enabled, err := svc.UpdateMemo(authorCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: parent.Name, CommentModerationEnabled: true},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"comment_moderation_enabled"}},
	})
	require.NoError(t, err)
	assert.True(t, enabled.GetCommentModerationEnabled())

	pending := moderationCreateComment(bobCtx, t, svc, parent.Name, "still pending after toggle")
	require.Equal(t, apipb.CommentReviewStatus_PENDING, pending.GetCommentReviewStatus())
	require.EqualValues(t, 1, pending.GetCommentReviewVersion())

	// Turning the mode off restores instant comments for new submissions.
	disabled, err := svc.UpdateMemo(authorCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: parent.Name, CommentModerationEnabled: false},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"comment_moderation_enabled"}},
	})
	require.NoError(t, err)
	assert.False(t, disabled.GetCommentModerationEnabled())

	instant := moderationCreateComment(carolCtx, t, svc, parent.Name, "instant after disable")
	assert.Equal(t, apipb.CommentReviewStatus_NONE, instant.GetCommentReviewStatus())
	assert.EqualValues(t, 0, instant.GetCommentReviewVersion())

	// Dave sees the instant comment but not the earlier pending one.
	assert.ElementsMatch(t, []string{instant.Name},
		moderationThreadNames(daveCtx, t, svc, parent.Name))
	// The author sees both.
	assert.ElementsMatch(t, []string{pending.Name, instant.Name},
		moderationThreadNames(authorCtx, t, svc, parent.Name))

	// Re-enabling holds new comments again.
	_, err = svc.UpdateMemo(authorCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: parent.Name, CommentModerationEnabled: true},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"comment_moderation_enabled"}},
	})
	require.NoError(t, err)
	rePending := moderationCreateComment(carolCtx, t, svc, parent.Name, "pending after re-enable")
	assert.Equal(t, apipb.CommentReviewStatus_PENDING, rePending.GetCommentReviewStatus())
}
