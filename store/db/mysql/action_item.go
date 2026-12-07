package mysql

import (
	"context"
	"database/sql"
	"strings"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

// memoActionItemColumns is the canonical SELECT order shared by every read.
const memoActionItemColumns = `
	id, uid, memo_id, space_id, creator_id, assignee_id,
	completed, completed_ts, completed_by,
	anchor_path, content_hash, label, same_label_ordinal,
	created_ts, updated_ts`

func scanMemoActionItem(scanner interface {
	Scan(dest ...any) error
}, item *store.MemoActionItem) error {
	var completed int64
	if err := scanner.Scan(
		&item.ID,
		&item.UID,
		&item.MemoID,
		&item.SpaceID,
		&item.CreatorID,
		&item.AssigneeID,
		&completed,
		&item.CompletedTs,
		&item.CompletedBy,
		&item.AnchorPath,
		&item.ContentHash,
		&item.Label,
		&item.SameLabelOrdinal,
		&item.CreatedTs,
		&item.UpdatedTs,
	); err != nil {
		return err
	}
	item.Completed = completed != 0
	return nil
}

func isMemoActionItemUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	return strings.Contains(message, "Error 1062") && strings.Contains(message, "memo_action_item")
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (d *DB) CreateMemoActionItem(ctx context.Context, create *store.MemoActionItem) (*store.MemoActionItem, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to begin memo action item create transaction")
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO memo_action_item (
			uid, memo_id, space_id, creator_id, assignee_id,
			completed, completed_ts, completed_by,
			anchor_path, content_hash, label, same_label_ordinal
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		create.UID,
		create.MemoID,
		create.SpaceID,
		create.CreatorID,
		create.AssigneeID,
		boolToInt(create.Completed),
		create.CompletedTs,
		create.CompletedBy,
		create.AnchorPath,
		create.ContentHash,
		create.Label,
		create.SameLabelOrdinal,
	)
	if err != nil {
		if isMemoActionItemUniqueViolation(err) {
			return nil, errors.Wrap(store.ErrMemoActionItemDuplicate, "failed to create memo action item")
		}
		return nil, errors.Wrap(err, "failed to create memo action item")
	}

	row := tx.QueryRowContext(ctx, `SELECT `+memoActionItemColumns+` FROM memo_action_item WHERE uid = ?`, create.UID)
	if err := scanMemoActionItem(row, create); err != nil {
		return nil, errors.Wrap(err, "failed to read back memo action item")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit memo action item create")
	}
	return create, nil
}

func (d *DB) ListMemoActionItems(ctx context.Context, find *store.FindMemoActionItem) ([]*store.MemoActionItem, error) {
	where, args := memoActionItemWhere(find)
	rows, err := d.db.QueryContext(ctx, `
		SELECT `+memoActionItemColumns+`
		FROM memo_action_item
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY id ASC`, args...)
	if err != nil {
		return nil, errors.Wrap(err, "failed to list memo action items")
	}
	defer rows.Close()

	items := make([]*store.MemoActionItem, 0)
	for rows.Next() {
		item := &store.MemoActionItem{}
		if err := scanMemoActionItem(rows, item); err != nil {
			return nil, errors.Wrap(err, "failed to scan memo action item")
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "failed to iterate memo action items")
	}
	return items, nil
}

func (d *DB) GetMemoActionItem(ctx context.Context, find *store.FindMemoActionItem) (*store.MemoActionItem, error) {
	items, err := d.ListMemoActionItems(ctx, find)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	return items[0], nil
}

func (d *DB) UpdateMemoActionItem(ctx context.Context, update *store.UpdateMemoActionItem) (*store.MemoActionItem, error) {
	setClauses := []string{"updated_ts = UNIX_TIMESTAMP()"}
	args := make([]any, 0, 8)

	if update.Completed != nil {
		if *update.Completed {
			setClauses = append(setClauses, "completed = 1", "completed_ts = UNIX_TIMESTAMP()")
		} else {
			setClauses = append(setClauses, "completed = 0", "completed_ts = 0")
		}
		setClauses = append(setClauses, "completed_by = ?")
		args = append(args, update.ActorUserID)
	}
	if update.AssigneeID != nil {
		setClauses = append(setClauses, "assignee_id = ?")
		args = append(args, *update.AssigneeID)
	}
	if update.AnchorPath != nil {
		setClauses = append(setClauses, "anchor_path = ?")
		args = append(args, *update.AnchorPath)
	}
	if update.ContentHash != nil {
		setClauses = append(setClauses, "content_hash = ?")
		args = append(args, *update.ContentHash)
	}
	if update.Label != nil {
		setClauses = append(setClauses, "label = ?")
		args = append(args, *update.Label)
	}
	if update.SameLabelOrdinal != nil {
		setClauses = append(setClauses, "same_label_ordinal = ?")
		args = append(args, *update.SameLabelOrdinal)
	}

	args = append(args, update.ID)
	result, err := d.db.ExecContext(ctx, `
		UPDATE memo_action_item
		SET `+strings.Join(setClauses, ", ")+`
		WHERE id = ?`, args...)
	if err != nil {
		if isMemoActionItemUniqueViolation(err) {
			return nil, errors.Wrap(store.ErrMemoActionItemDuplicate, "failed to update memo action item anchor")
		}
		return nil, errors.Wrap(err, "failed to update memo action item")
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, errors.Wrap(err, "failed to read update result")
	}
	if affected == 0 {
		return nil, errors.Wrap(store.ErrMemoActionItemNotFound, "failed to update memo action item")
	}

	item := &store.MemoActionItem{}
	row := d.db.QueryRowContext(ctx, `SELECT `+memoActionItemColumns+` FROM memo_action_item WHERE id = ?`, update.ID)
	if err := scanMemoActionItem(row, item); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.Wrap(store.ErrMemoActionItemNotFound, "failed to read updated memo action item")
		}
		return nil, errors.Wrap(err, "failed to read updated memo action item")
	}
	return item, nil
}

func (d *DB) DeleteMemoActionItem(ctx context.Context, delete *store.DeleteMemoActionItem) error {
	where, args := memoActionItemDeleteWhere(delete)
	if len(where) == 0 {
		return nil
	}
	if _, err := d.db.ExecContext(ctx, "DELETE FROM `memo_action_item` WHERE "+strings.Join(where, " AND "), args...); err != nil {
		return errors.Wrap(err, "failed to delete memo action item")
	}
	return nil
}

// deleteMemoActionItemsByMemoIDsTx removes associations of a memo set inside a
// deletion transaction.
func deleteMemoActionItemsByMemoIDsTx(ctx context.Context, tx *sql.Tx, memoIDs []int32) error {
	for _, batch := range deleteUserBatches(memoIDs, deleteUserBatchSize) {
		clause, args := deleteUserInClause(1, batch)
		if _, err := tx.ExecContext(ctx, "DELETE FROM memo_action_item WHERE memo_id IN "+clause, args...); err != nil {
			return err
		}
	}
	return nil
}

// deleteMemoActionItemsByUserTx removes associations created by or assigned to a
// deleted user, including links on memos the user does not own.
func deleteMemoActionItemsByUserTx(ctx context.Context, tx *sql.Tx, userID int32) error {
	_, err := tx.ExecContext(ctx,
		"DELETE FROM `memo_action_item` WHERE `creator_id` = ? OR `assignee_id` = ?", userID, userID)
	return err
}

func memoActionItemWhere(find *store.FindMemoActionItem) ([]string, []any) {
	where, args := []string{"1 = 1"}, []any{}
	if find == nil {
		return where, args
	}
	if find.ID != nil {
		where = append(where, "`id` = ?")
		args = append(args, *find.ID)
	}
	if find.UID != nil {
		where = append(where, "`uid` = ?")
		args = append(args, *find.UID)
	}
	if find.MemoID != nil {
		where = append(where, "`memo_id` = ?")
		args = append(args, *find.MemoID)
	}
	if find.AssigneeID != nil {
		where = append(where, "`assignee_id` = ?")
		args = append(args, *find.AssigneeID)
	}
	if find.SpaceID != nil {
		where = append(where, "`space_id` = ?")
		args = append(args, *find.SpaceID)
	}
	if len(find.MemoIDList) > 0 {
		placeholders := make([]string, 0, len(find.MemoIDList))
		for _, id := range find.MemoIDList {
			placeholders = append(placeholders, "?")
			args = append(args, id)
		}
		where = append(where, "`memo_id` IN ("+strings.Join(placeholders, ",")+")")
	}
	return where, args
}

func memoActionItemDeleteWhere(delete *store.DeleteMemoActionItem) ([]string, []any) {
	where, args := []string{}, []any{}
	if delete == nil {
		return where, args
	}
	if delete.ID != nil {
		where = append(where, "`id` = ?")
		args = append(args, *delete.ID)
	}
	if delete.UID != nil {
		where = append(where, "`uid` = ?")
		args = append(args, *delete.UID)
	}
	if delete.MemoID != nil {
		where = append(where, "`memo_id` = ?")
		args = append(args, *delete.MemoID)
	}
	return where, args
}
