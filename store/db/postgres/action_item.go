package postgres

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
	var completed bool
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
	item.Completed = completed
	return nil
}

func isMemoActionItemUniqueViolation(err error) bool {
	return err != nil &&
		strings.Contains(err.Error(), "duplicate key value violates unique constraint") &&
		strings.Contains(err.Error(), "memo_action_item")
}

func (d *DB) CreateMemoActionItem(ctx context.Context, create *store.MemoActionItem) (*store.MemoActionItem, error) {
	query := `
		INSERT INTO memo_action_item (
			uid, memo_id, space_id, creator_id, assignee_id,
			completed, completed_ts, completed_by,
			anchor_path, content_hash, label, same_label_ordinal
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING ` + memoActionItemColumns
	row := d.db.QueryRowContext(ctx, query,
		create.UID,
		create.MemoID,
		create.SpaceID,
		create.CreatorID,
		create.AssigneeID,
		create.Completed,
		create.CompletedTs,
		create.CompletedBy,
		create.AnchorPath,
		create.ContentHash,
		create.Label,
		create.SameLabelOrdinal,
	)
	if err := scanMemoActionItem(row, create); err != nil {
		if isMemoActionItemUniqueViolation(err) {
			return nil, errors.Wrap(store.ErrMemoActionItemDuplicate, "failed to create memo action item")
		}
		return nil, errors.Wrap(err, "failed to create memo action item")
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
	setClauses := []string{"updated_ts = EXTRACT(EPOCH FROM NOW())"}
	args := make([]any, 0, 8)
	addArg := func(value any) string {
		args = append(args, value)
		return placeholder(len(args))
	}

	if update.Completed != nil {
		if *update.Completed {
			setClauses = append(setClauses, "completed = TRUE", "completed_ts = EXTRACT(EPOCH FROM NOW())")
		} else {
			setClauses = append(setClauses, "completed = FALSE", "completed_ts = 0")
		}
		setClauses = append(setClauses, "completed_by = "+addArg(update.ActorUserID))
	}
	if update.AssigneeID != nil {
		setClauses = append(setClauses, "assignee_id = "+addArg(*update.AssigneeID))
	}
	if update.AnchorPath != nil {
		setClauses = append(setClauses, "anchor_path = "+addArg(*update.AnchorPath))
	}
	if update.ContentHash != nil {
		setClauses = append(setClauses, "content_hash = "+addArg(*update.ContentHash))
	}
	if update.Label != nil {
		setClauses = append(setClauses, "label = "+addArg(*update.Label))
	}
	if update.SameLabelOrdinal != nil {
		setClauses = append(setClauses, "same_label_ordinal = "+addArg(*update.SameLabelOrdinal))
	}

	args = append(args, update.ID)
	query := `
		UPDATE memo_action_item
		SET ` + strings.Join(setClauses, ", ") + `
		WHERE id = ` + placeholder(len(args)) + `
		RETURNING ` + memoActionItemColumns
	item := &store.MemoActionItem{}
	err := scanMemoActionItem(d.db.QueryRowContext(ctx, query, args...), item)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.Wrap(store.ErrMemoActionItemNotFound, "failed to update memo action item")
		}
		if isMemoActionItemUniqueViolation(err) {
			return nil, errors.Wrap(store.ErrMemoActionItemDuplicate, "failed to update memo action item anchor")
		}
		return nil, errors.Wrap(err, "failed to update memo action item")
	}
	return item, nil
}

func (d *DB) DeleteMemoActionItem(ctx context.Context, delete *store.DeleteMemoActionItem) error {
	where, args := memoActionItemDeleteWhere(delete)
	if len(where) == 0 {
		return nil
	}
	if _, err := d.db.ExecContext(ctx, "DELETE FROM memo_action_item WHERE "+strings.Join(where, " AND "), args...); err != nil {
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
		"DELETE FROM memo_action_item WHERE creator_id = $1 OR assignee_id = $2", userID, userID)
	return err
}

func memoActionItemWhere(find *store.FindMemoActionItem) ([]string, []any) {
	where, args := []string{"1 = 1"}, []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, condition+" = "+placeholder(len(args)))
	}
	if find == nil {
		return where, args
	}
	if find.ID != nil {
		add("id", *find.ID)
	}
	if find.UID != nil {
		add("uid", *find.UID)
	}
	if find.MemoID != nil {
		add("memo_id", *find.MemoID)
	}
	if find.AssigneeID != nil {
		add("assignee_id", *find.AssigneeID)
	}
	if find.SpaceID != nil {
		add("space_id", *find.SpaceID)
	}
	if len(find.MemoIDList) > 0 {
		clause, listArgs := deleteUserInClause(len(args)+1, find.MemoIDList)
		where = append(where, "memo_id IN "+clause)
		args = append(args, listArgs...)
	}
	return where, args
}

func memoActionItemDeleteWhere(delete *store.DeleteMemoActionItem) ([]string, []any) {
	where, args := []string{}, []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, condition+" = "+placeholder(len(args)))
	}
	if delete == nil {
		return where, args
	}
	if delete.ID != nil {
		add("id", *delete.ID)
	}
	if delete.UID != nil {
		add("uid", *delete.UID)
	}
	if delete.MemoID != nil {
		add("memo_id", *delete.MemoID)
	}
	return where, args
}
