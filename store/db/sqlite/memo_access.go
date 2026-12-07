package sqlite

import (
	"fmt"
	"strings"

	"github.com/usememos/memos/store"
)

// sqliteCommentReviewPartySQL returns the party predicate with two ?
// placeholders (comment creator, parent creator). Callers append the viewer
// ID twice in placeholder order.
func sqliteCommentReviewPartySQL(memoAlias string) string {
	return "(" + memoAlias + ".`comment_review_status` IN ('PENDING', 'REJECTED') AND (" +
		memoAlias + ".`creator_id` = ? OR EXISTS (" +
		"SELECT 1 FROM `memo_relation` AS `review_relation` " +
		"JOIN `memo` AS `review_parent` ON `review_parent`.`id` = `review_relation`.`related_memo_id` " +
		"WHERE `review_relation`.`memo_id` = " + memoAlias + ".`id` " +
		"AND `review_relation`.`type` = 'COMMENT' AND `review_parent`.`creator_id` = ?)))"
}

// sqliteCommentReviewGate is the final fail-closed moderation gate applied to
// every memo list row. NONE/APPROVED comments follow the ordinary audience
// predicate; PENDING/REJECTED comments pass only for the two parties (or an
// instance administrator).
func sqliteCommentReviewGate(access *store.MemoAccessScope, memoAlias string, args *[]any) string {
	open := memoAlias + ".`comment_review_status` IN ('NONE', 'APPROVED')"
	if access.IsAdmin {
		return "(" + open + " OR 1 = 1)"
	}
	if access.UserID == nil {
		return "(" + open + ")"
	}
	*args = append(*args, *access.UserID, *access.UserID)
	return "(" + open + " OR " +
		"(" + memoAlias + ".`creator_id` = ? OR EXISTS (" +
		"SELECT 1 FROM `memo_relation` AS `review_relation_gate` " +
		"JOIN `memo` AS `review_parent_gate` ON `review_parent_gate`.`id` = `review_relation_gate`.`related_memo_id` " +
		"WHERE `review_relation_gate`.`memo_id` = " + memoAlias + ".`id` " +
		"AND `review_relation_gate`.`type` = 'COMMENT' AND `review_parent_gate`.`creator_id` = ?)))"
}

// sqliteMemoAccessPredicate builds the canonical memo-local read predicate for
// memoAlias and appends its bind values to args.
func sqliteMemoAccessPredicate(access *store.MemoAccessScope, memoAlias, memberAlias string, args *[]any) string {
	clauses := []string{}
	if access.AllowPublic {
		clauses = append(clauses, memoAlias+".`visibility` = 'PUBLIC'")
	}
	if access.UserID != nil {
		*args = append(*args, *access.UserID)
		authenticatedClauses := []string{}

		*args = append(*args, *access.UserID)
		authenticatedClauses = append(authenticatedClauses, "("+memoAlias+".`visibility` = 'PRIVATE' AND "+memoAlias+".`creator_id` = ?)")
		if access.AllowProtected {
			authenticatedClauses = append(authenticatedClauses, memoAlias+".`visibility` = 'PROTECTED'")
		}
		*args = append(*args, *access.UserID)
		authenticatedClauses = append(authenticatedClauses, "("+memoAlias+".`visibility` = 'SPACE' AND EXISTS (SELECT 1 FROM `space_member` AS "+memberAlias+" WHERE "+memberAlias+".`space_id` = "+memoAlias+".`space_id` AND "+memberAlias+".`user_id` = ? AND "+memberAlias+".`status` = 'ACTIVE' AND "+memberAlias+".`role` IN ('ADMIN', 'USER')))")

		clauses = append(clauses, "(EXISTS (SELECT 1 FROM `user` AS `access_user` WHERE `access_user`.`id` = ? AND `access_user`.`row_status` = 'NORMAL') AND ("+strings.Join(authenticatedClauses, " OR ")+"))")

		// Moderation party branch lets a restricted comment's creator and the
		// parent author past the audience group even when the comment's own
		// visibility is narrower than PUBLIC.
		*args = append(*args, *access.UserID, *access.UserID)
		clauses = append(clauses, sqliteCommentReviewPartySQL(memoAlias))
	}
	if len(clauses) == 0 {
		return "1 = 0"
	}

	validMemo := "(" + memoAlias + ".`visibility` IN ('PUBLIC', 'PROTECTED', 'PRIVATE', 'SPACE')" +
		" AND EXISTS (SELECT 1 FROM `user` AS `valid_creator` WHERE `valid_creator`.`id` = " + memoAlias + ".`creator_id` AND `valid_creator`.`row_status` IN ('NORMAL', 'ARCHIVED'))" +
		" AND (" + memoAlias + ".`visibility` <> 'SPACE' OR (" + memoAlias + ".`space_id` IS NOT NULL" +
		" AND EXISTS (SELECT 1 FROM `space` AS `valid_space` WHERE `valid_space`.`id` = " + memoAlias + ".`space_id`))))"
	validState := memoAlias + ".`row_status` = 'NORMAL'"
	if access.UserID != nil {
		*args = append(*args, *access.UserID)
		validState = fmt.Sprintf("(%s.`row_status` = 'NORMAL' OR (%s.`row_status` = 'ARCHIVED' AND %s.`creator_id` = ?))", memoAlias, memoAlias, memoAlias)
	}
	reviewGate := sqliteCommentReviewGate(access, memoAlias, args)
	return "(" + strings.Join(clauses, " OR ") + ") AND " + validMemo + " AND " + validState + " AND " + reviewGate
}
