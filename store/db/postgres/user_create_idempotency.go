package postgres

import (
	"context"
	"database/sql"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

func (d *DB) GetUserCreateIdempotency(ctx context.Context, callerKey, requestID string) (*store.UserCreateIdempotencyRecord, error) {
	return getUserCreateIdempotency(ctx, d.db, callerKey, requestID)
}

// GetUserCreateIdempotencyTx reads the ledger row within tx.
func (*DB) GetUserCreateIdempotencyTx(ctx context.Context, tx *sql.Tx, callerKey, requestID string) (*store.UserCreateIdempotencyRecord, error) {
	return getUserCreateIdempotency(ctx, tx, callerKey, requestID)
}

func getUserCreateIdempotency(ctx context.Context, q rowQuerier, callerKey, requestID string) (*store.UserCreateIdempotencyRecord, error) {
	record := &store.UserCreateIdempotencyRecord{}
	err := q.QueryRowContext(ctx, `
		SELECT caller_key, request_id, request_fingerprint, user_id, created_ts
		FROM user_create_idempotency
		WHERE caller_key = $1 AND request_id = $2
	`, callerKey, requestID).Scan(
		&record.CallerKey,
		&record.RequestID,
		&record.RequestFingerprint,
		&record.UserID,
		&record.CreatedTs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Wrap(err, "failed to get user create idempotency record")
	}
	return record, nil
}

// CreateUserCreateIdempotencyTx inserts the ledger row within tx. The unique
// (caller_key, request_id) constraint is the concurrent-claim guard.
func (*DB) CreateUserCreateIdempotencyTx(ctx context.Context, tx *sql.Tx, record *store.UserCreateIdempotencyRecord) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO user_create_idempotency
			(caller_key, request_id, request_fingerprint, user_id, created_ts)
		VALUES ($1, $2, $3, $4, $5)
	`, record.CallerKey, record.RequestID, record.RequestFingerprint, record.UserID, record.CreatedTs)
	if err != nil {
		return errors.Wrap(err, "failed to create user create idempotency record")
	}
	return nil
}
