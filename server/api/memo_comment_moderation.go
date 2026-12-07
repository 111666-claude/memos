package api

import (
	"context"
	"log/slog"

	"github.com/pkg/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/core/access"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

// applyCommentModerationStart assigns the initial review state of a newly
// created comment on a moderation-enabled parent memo. Comments by the parent
// author skip review because the author is the moderator; every other
// commenter starts PENDING at version 1. Memos on moderation-disabled parents
// (including every legacy memo) stay NONE and keep immediate visibility.
func applyCommentModerationStart(comment, parent *store.Memo, commenterID int32) {
	if parent != nil && parent.CommentModerationEnabled && commenterID != parent.CreatorID {
		comment.CommentReviewStatus = store.CommentReviewPending
		comment.CommentReviewVersion = 1
		return
	}
	comment.CommentReviewStatus = store.CommentReviewNone
	comment.CommentReviewVersion = 0
}

// commentIsRestrictedReview reports whether a comment memo is in a review
// state whose content is limited to the commenter and the parent author.
func commentIsRestrictedReview(memo *store.Memo) bool {
	return memo.CommentReviewStatus == store.CommentReviewPending ||
		memo.CommentReviewStatus == store.CommentReviewRejected
}

// findCommentParentMemo resolves the context (parent) memo of a comment memo
// through its immutable COMMENT relation. It returns nil without an error
// when the memo has no COMMENT relation.
func (s *APIService) findCommentParentMemo(ctx context.Context, commentID int32) (*store.Memo, error) {
	relation, err := s.Store.FindCommentParentRelation(ctx, commentID)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load comment relation")
	}
	if relation == nil {
		return nil, nil
	}
	parent, err := s.Store.GetMemo(ctx, &store.FindMemo{ID: &relation.RelatedMemoID})
	if err != nil {
		return nil, errors.Wrap(err, "failed to load comment parent memo")
	}
	return parent, nil
}

// checkMemoCommentModerationRead is the single-resource read gate for comments
// under moderation. Restricted (PENDING/REJECTED) comments are visible only
// to their creator and the parent memo's creator (plus active instance
// administrators, matching the repo-wide admin convention). The moderation
// grant is evaluated instead of the comment's own audience because the
// parent author must read a pending comment even when the comment was created
// with a narrower visibility. Everyone else receives NotFound so guessing a
// comment name or ID cannot distinguish a restricted comment from a missing
// one. Non-restricted memos fall through to the ordinary memo read policy.
func (s *APIService) checkMemoCommentModerationRead(ctx context.Context, memo *store.Memo) error {
	if memo == nil {
		return status.Error(codes.NotFound, "memo not found")
	}
	if !commentIsRestrictedReview(memo) {
		return s.checkMemoReadAccess(ctx, memo)
	}

	viewer, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to get current user")
	}
	if access.IsInstanceAdmin(viewer) {
		return nil
	}
	if viewer != nil && viewer.ID == memo.CreatorID {
		return nil
	}
	parent, err := s.findCommentParentMemo(ctx, memo.ID)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to resolve comment context")
	}
	if parent != nil && viewer != nil && parent.CreatorID == viewer.ID {
		return nil
	}
	return status.Error(codes.NotFound, "memo not found")
}

// ReviewMemoComment applies the parent author's approve/reject decision to a
// pending comment. The store performs the compare-and-set on
// (review status, version); only the winning transition proceeds to the
// approval side effects, so the comment notification is emitted exactly once
// even when review requests run concurrently or are retried with the same
// version.
func (s *APIService) ReviewMemoComment(ctx context.Context, request *apipb.ReviewMemoCommentRequest) (*apipb.Memo, error) {
	user, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get current user")
	}
	if user == nil {
		return nil, status.Error(codes.Unauthenticated, "user not authenticated")
	}
	if request == nil || request.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "name is required")
	}
	commentUID, err := ExtractMemoUIDFromName(request.GetName())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid comment name: %v", err)
	}
	comment, err := s.Store.GetMemo(ctx, &store.FindMemo{UID: &commentUID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get memo")
	}
	if comment == nil {
		return nil, status.Error(codes.NotFound, "memo not found")
	}
	parent, err := s.findCommentParentMemo(ctx, comment.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to resolve comment context")
	}
	if parent == nil {
		return nil, status.Error(codes.FailedPrecondition, "memo is not a comment")
	}
	// Only the parent memo's author (or an instance administrator) may review
	// the comments on their memo.
	if !access.CanManageMemo(user, parent) {
		return nil, status.Error(codes.PermissionDenied, "permission denied")
	}

	var decision store.CommentReviewStatus
	switch request.GetDecision() {
	case apipb.CommentReviewDecision_APPROVE:
		decision = store.CommentReviewApproved
	case apipb.CommentReviewDecision_REJECT:
		decision = store.CommentReviewRejected
	default:
		return nil, status.Error(codes.InvalidArgument, "decision must be APPROVE or REJECT")
	}
	if request.GetExpectedVersion() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "expected_version is required")
	}

	result, err := s.Store.ReviewMemoComment(ctx, &store.MemoCommentReview{
		CommentID:       comment.ID,
		Decision:        decision,
		ExpectedVersion: request.GetExpectedVersion(),
		ActorUserID:     user.ID,
	})
	if err != nil {
		if errors.Is(err, store.ErrMemoCommentReviewConflict) {
			return nil, status.Errorf(codes.FailedPrecondition, "comment review state changed: %v", err)
		}
		return nil, status.Errorf(codes.Internal, "failed to review comment: %v", err)
	}
	reviewedComment := result.Comment
	reviewedParent := result.Parent
	if reviewedComment == nil {
		reviewedComment = comment
	}
	if reviewedParent == nil {
		reviewedParent = parent
	}

	if decision == store.CommentReviewApproved {
		// This code runs only for the single compare-and-set winner, so the
		// deferred comment notification (and webhook/mention fan-out) fires
		// exactly once per approved comment.
		s.createMemoCommentNotification(ctx, reviewedComment.CreatorID, reviewedComment, reviewedParent)
		if err := s.DispatchMemoCommentCreatedWebhook(ctx, reviewedComment, reviewedParent, reviewedParent.CreatorID); err != nil {
			slog.Warn("Failed to dispatch memo comment created webhook after review",
				slog.Any("err", err),
				slog.Int64("comment_id", int64(reviewedComment.ID)))
		}
		s.dispatchMemoMentionNotificationsBestEffort(ctx, reviewedComment, reviewedParent, "")
	}

	s.SSEHub.publishMemoChanged()

	reactions, err := s.Store.ListReactions(ctx, &store.FindReaction{MemoID: &reviewedComment.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list reactions")
	}
	attachments, err := s.Store.ListAttachments(ctx, &store.FindAttachment{MemoID: &reviewedComment.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list attachments")
	}
	relations, err := s.loadMemoRelations(ctx, reviewedComment)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load memo relations")
	}
	memoMessage, err := s.convertMemoFromStore(ctx, reviewedComment, reactions, attachments, relations)
	if err != nil {
		return nil, errors.Wrap(err, "failed to convert memo")
	}
	return memoMessage, nil
}
