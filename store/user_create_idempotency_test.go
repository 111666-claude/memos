package store

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsUserCreateIdempotencyUniqueViolation(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    bool
	}{
		{
			name:    "sqlite ledger key",
			message: "UNIQUE constraint failed: user_create_idempotency.caller_key, user_create_idempotency.request_id",
			want:    true,
		},
		{
			name:    "mysql ledger unique key",
			message: "Error 1062 (23000): Duplicate entry 'user:1-req' for key 'user_create_idempotency.uk_user_create_idempotency_caller_request'",
			want:    true,
		},
		{
			name:    "postgres ledger constraint",
			message: `pq: duplicate key value violates unique constraint "uk_user_create_idempotency_caller_request"`,
			want:    true,
		},
		{
			name:    "wrapped driver error",
			message: "failed to create user create idempotency record: UNIQUE constraint failed: user_create_idempotency.caller_key, user_create_idempotency.request_id",
			want:    true,
		},
		{
			name:    "sqlite user username",
			message: "UNIQUE constraint failed: user.username",
			want:    false,
		},
		{
			name:    "mysql user username key",
			message: "Error 1062 (23000): Duplicate entry 'alice' for key 'user.username'",
			want:    false,
		},
		{
			name:    "postgres user email index",
			message: `pq: duplicate key value violates unique constraint "idx_user_email"`,
			want:    false,
		},
		{
			name:    "unrelated locked database",
			message: "database is locked",
			want:    false,
		},
		{
			name:    "plain error",
			message: "connection refused",
			want:    false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isUserCreateIdempotencyUniqueViolation(errors.New(tc.message)))
		})
	}
	require.False(t, isUserCreateIdempotencyUniqueViolation(nil))
}
