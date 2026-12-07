package sqlite

import (
	"context"
	"database/sql"
	"time"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

// ReviewMemoComment transitions a pending comment with a compare-and-set on
// (comment_review_status, comment_review_version). The conditional UPDATE is
// the linearization point: concurrent or duplicate reviewers match zero rows
// once the winning transition has advanced the version.
func (d *DB) ReviewMemoComment(ctx context.Context, review *store.MemoCommentReview) (*store.MemoCommentReviewResult, error) {
	nowSec := review.NowTs
	if nowSec <= 0 {
		nowSec = time.Now().Unix()
	}
	result, err := d.db.ExecContext(ctx, `
		UPDATE memo
		SET comment_review_status = ?,
		    comment_review_version = comment_review_version + 1,
		    updated_ts = ?
		WHERE id = ?
		  AND comment_review_status = 'PENDING'
		  AND comment_review_version = ?`,
		review.Decision.String(), nowSec, review.CommentID, review.ExpectedVersion,
	)
	if err != nil {
		return nil, errors.Wrap(err, "failed to apply comment review")
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return nil, errors.Wrap(err, "failed to count comment review update")
	}
	if rowsAffected != 1 {
		return nil, d.commentReviewConflict(ctx, review.CommentID, review.ExpectedVersion)
	}

	comment, err := d.getReviewMemoByID(ctx, review.CommentID)
	if err != nil {
		return nil, errors.Wrap(err, "failed to reload reviewed comment")
	}
	parent, err := d.loadCommentReviewParent(ctx, review.CommentID)
	if err != nil {
		return nil, err
	}
	return &store.MemoCommentReviewResult{Comment: comment, Parent: parent}, nil
}

// commentReviewConflict reads the current state to distinguish a missing
// comment from a stale version or an already-decided comment.
func (d *DB) commentReviewConflict(ctx context.Context, commentID, expectedVersion int32) error {
	var status string
	var version int32
	err := d.db.QueryRowContext(ctx,
		"SELECT comment_review_status, comment_review_version FROM memo WHERE id = ?", commentID,
	).Scan(&status, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.Wrap(store.ErrMemoCommentReviewConflict, "comment no longer exists")
	}
	if err != nil {
		return errors.Wrap(err, "failed to read comment review state")
	}
	return errors.Wrapf(store.ErrMemoCommentReviewConflict,
		"comment %d is %s at version %d (expected PENDING at version %d)",
		commentID, status, version, expectedVersion)
}

func (d *DB) loadCommentReviewParent(ctx context.Context, commentID int32) (*store.Memo, error) {
	commentType := store.MemoRelationComment
	relations, err := d.ListMemoRelations(ctx, &store.FindMemoRelation{
		MemoID: &commentID,
		Type:   &commentType,
	})
	if err != nil {
		return nil, errors.Wrap(err, "failed to load comment relation")
	}
	if len(relations) == 0 {
		return nil, errors.Wrap(store.ErrMemoCommentReviewConflict, "reviewed memo is not a comment")
	}
	parent, err := d.getReviewMemoByID(ctx, relations[0].RelatedMemoID)
	if err != nil {
		return nil, errors.Wrap(err, "failed to reload parent memo")
	}
	if parent == nil {
		return nil, errors.Wrap(store.ErrMemoCommentReviewConflict, "parent memo no longer exists")
	}
	return parent, nil
}

// getReviewMemoByID loads one memo through the canonical ListMemos mapping so
// the new moderation columns are populated.
func (d *DB) getReviewMemoByID(ctx context.Context, memoID int32) (*store.Memo, error) {
	meminos, err := d.ListMemos(ctx, &store.FindMemo{ID: &memoID})
	if err != nil {
		return nil, err
	}
	if len(meminos) == 0 {
		return nil, nil
	}
	return meminos[0], nil
}
