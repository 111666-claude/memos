package store

import (
	"context"

	"github.com/pkg/errors"
)

// ErrMemoCommentReviewConflict indicates that a comment review could not be
// applied because the comment is no longer PENDING or the caller's status
// version is stale. Drivers return it from the compare-and-set review path.
var ErrMemoCommentReviewConflict = errors.New("comment review state changed")

// MemoCommentReview is the author's decision on one pending comment. The
// transition is a compare-and-set on the comment's review status and version,
// so concurrent and duplicate requests linearize to exactly one transition.
type MemoCommentReview struct {
	// CommentID is the memo row of the comment being reviewed.
	CommentID int32
	// Decision is CommentReviewApproved or CommentReviewRejected.
	Decision CommentReviewStatus
	// ExpectedVersion is the comment_review_version the caller observed.
	ExpectedVersion int32
	// ActorUserID is the authenticated reviewer (the parent memo author or an
	// instance administrator). It is recorded for driver-side authorization
	// snapshots and diagnostics.
	ActorUserID int32
	// NowTs is the review timestamp in Unix seconds. Zero lets the driver use
	// the database clock.
	NowTs int64
}

// MemoCommentReviewResult is the state after a successful review transition.
type MemoCommentReviewResult struct {
	// Comment is the updated comment memo, including its new review state.
	Comment *Memo
	// Parent is the context memo the reviewed comment belongs to.
	Parent *Memo
}

// ReviewMemoComment atomically applies an approve/reject decision to a
// pending comment. It returns ErrMemoCommentReviewConflict when the expected
// version does not match or the comment is not pending; the caller maps that
// to a FAILED_PRECONDITION response and must reload the comment.
func (s *Store) ReviewMemoComment(ctx context.Context, review *MemoCommentReview) (*MemoCommentReviewResult, error) {
	if review == nil {
		return nil, errors.New("comment review is required")
	}
	if review.CommentID <= 0 || review.ActorUserID <= 0 {
		return nil, errors.New("comment review requires comment and actor")
	}
	if review.ExpectedVersion <= 0 {
		return nil, errors.New("comment review requires the current status version")
	}
	if review.Decision != CommentReviewApproved && review.Decision != CommentReviewRejected {
		return nil, errors.New("comment review decision must be APPROVED or REJECTED")
	}
	return s.driver.ReviewMemoComment(ctx, review)
}

// FindCommentParentRelation returns the immutable COMMENT relation that links
// the given comment memo to its context (parent) memo. A comment has at most
// one such relation because CreateMemoComment inserts a single COMMENT edge.
func (s *Store) FindCommentParentRelation(ctx context.Context, commentID int32) (*MemoRelation, error) {
	commentType := MemoRelationComment
	relations, err := s.ListMemoRelations(ctx, &FindMemoRelation{
		MemoID: &commentID,
		Type:   &commentType,
	})
	if err != nil {
		return nil, err
	}
	if len(relations) == 0 {
		return nil, nil
	}
	return relations[0], nil
}
