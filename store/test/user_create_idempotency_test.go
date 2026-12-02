package test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

// idemUserDraft builds a valid store user draft for idempotency tests. The
// password hash is a fixture value; these tests exercise persistence, not
// hashing.
func idemUserDraft(username string) *store.User {
	return &store.User{
		Username:     username,
		Role:         store.RoleUser,
		Email:        username + "@example.com",
		Nickname:     "Display " + username,
		PasswordHash: "fixture-hash-" + username,
	}
}

// TestUserCreateIdempotencyReplay verifies the core contract at the SQLite
// store boundary: the first key creates, an identical retry replays the same
// user and never inserts a second account or ledger row.
func TestUserCreateIdempotencyReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	t.Cleanup(func() { require.NoError(t, ts.Close()) })

	key := store.UserCreateIdempotencyKey{
		CallerKey:   "user:1",
		RequestID:   "req-replay",
		Fingerprint: "fingerprint-v1",
	}

	first, replay, err := ts.CreateUserIdempotent(ctx, key, idemUserDraft("idem-replay"))
	require.NoError(t, err)
	require.False(t, replay, "the first call creates")
	require.NotZero(t, first.ID)

	second, replay, err := ts.CreateUserIdempotent(ctx, key, idemUserDraft("idem-replay"))
	require.NoError(t, err)
	require.True(t, replay, "the identical retry replays the first result")
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, first.Username, second.Username)
	require.Equal(t, first.Role, second.Role)

	username := "idem-replay"
	users, err := ts.ListUsers(ctx, &store.FindUser{Username: &username})
	require.NoError(t, err)
	require.Len(t, users, 1, "no duplicate user is created")

	record, err := ts.GetDriver().GetUserCreateIdempotency(ctx, key.CallerKey, key.RequestID)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.Equal(t, key.Fingerprint, record.RequestFingerprint)
	require.Equal(t, first.ID, record.UserID)
	require.NotZero(t, record.CreatedTs)
}

// TestUserCreateIdempotencyMismatch verifies that reusing a key with a
// different fingerprint is rejected and leaves the first result untouched.
func TestUserCreateIdempotencyMismatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	t.Cleanup(func() { require.NoError(t, ts.Close()) })

	key := store.UserCreateIdempotencyKey{
		CallerKey:   "user:2",
		RequestID:   "req-mismatch",
		Fingerprint: "fingerprint-a",
	}
	first, _, err := ts.CreateUserIdempotent(ctx, key, idemUserDraft("idem-mismatch"))
	require.NoError(t, err)

	changed := key
	changed.Fingerprint = "fingerprint-b"
	_, _, err = ts.CreateUserIdempotent(ctx, changed, idemUserDraft("idem-mismatch"))
	require.ErrorIs(t, err, store.ErrUserCreateIdempotencyMismatch)

	// The first ledger binding and the first user are unchanged.
	record, err := ts.GetDriver().GetUserCreateIdempotency(ctx, key.CallerKey, key.RequestID)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.Equal(t, "fingerprint-a", record.RequestFingerprint)
	require.Equal(t, first.ID, record.UserID)

	username := "idem-mismatch"
	users, err := ts.ListUsers(ctx, &store.FindUser{Username: &username})
	require.NoError(t, err)
	require.Len(t, users, 1)
	require.Equal(t, "Display idem-mismatch", users[0].Nickname)
}

// TestUserCreateIdempotencyCallerNamespaces verifies that the same request_id
// under different caller keys is an independent sequence.
func TestUserCreateIdempotencyCallerNamespaces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	t.Cleanup(func() { require.NoError(t, ts.Close()) })

	const requestID = "shared-request-id"

	first, replay, err := ts.CreateUserIdempotent(ctx, store.UserCreateIdempotencyKey{
		CallerKey: "user:10", RequestID: requestID, Fingerprint: "fp",
	}, idemUserDraft("ns-user-a"))
	require.NoError(t, err)
	require.False(t, replay)

	second, replay, err := ts.CreateUserIdempotent(ctx, store.UserCreateIdempotencyKey{
		CallerKey: "user:20", RequestID: requestID, Fingerprint: "fp",
	}, idemUserDraft("ns-user-b"))
	require.NoError(t, err)
	require.False(t, replay, "a different caller owns a separate key namespace")
	require.NotEqual(t, first.ID, second.ID)

	recordA, err := ts.GetDriver().GetUserCreateIdempotency(ctx, "user:10", requestID)
	require.NoError(t, err)
	require.NotNil(t, recordA)
	require.Equal(t, first.ID, recordA.UserID)

	recordB, err := ts.GetDriver().GetUserCreateIdempotency(ctx, "user:20", requestID)
	require.NoError(t, err)
	require.NotNil(t, recordB)
	require.Equal(t, second.ID, recordB.UserID)
}

// TestUserCreateIdempotencyConcurrentSameKey fans out identical concurrent
// calls and asserts exactly one creation with everyone receiving that user.
func TestUserCreateIdempotencyConcurrentSameKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	t.Cleanup(func() { require.NoError(t, ts.Close()) })

	key := store.UserCreateIdempotencyKey{
		CallerKey:   "user:30",
		RequestID:   "req-concurrent",
		Fingerprint: "fingerprint-concurrent",
	}

	const workers = 16
	var wg sync.WaitGroup
	results := make([]*store.User, workers)
	replays := make([]bool, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	for i := range workers {
		wg.Go(func() {
			<-start
			user, replay, err := ts.CreateUserIdempotent(ctx, key, idemUserDraft("idem-concurrent"))
			errs[i] = err
			replays[i] = replay
			results[i] = user
		})
	}
	close(start)
	wg.Wait()

	created := 0
	for i, err := range errs {
		require.NoError(t, err, "worker %d failed", i)
		if !replays[i] {
			created++
		}
		require.NotNil(t, results[i])
		require.Equal(t, results[0].ID, results[i].ID, "worker %d got a different user", i)
	}
	require.Equal(t, 1, created, "exactly one concurrent call creates")

	username := "idem-concurrent"
	users, err := ts.ListUsers(ctx, &store.FindUser{Username: &username})
	require.NoError(t, err)
	require.Len(t, users, 1)

	record, err := ts.GetDriver().GetUserCreateIdempotency(ctx, key.CallerKey, key.RequestID)
	require.NoError(t, err)
	require.NotNil(t, record)
}

// TestUserCreateIdempotencySurvivesRestart reopens the same SQLite database
// (the store-level equivalent of a server restart) and retries the token:
// the persisted ledger replays the first user instead of creating another.
func TestUserCreateIdempotencySurvivesRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "idem-restart.db")

	firstStore := NewTestingStoreWithDSN(ctx, t, "sqlite", dsn)
	require.NoError(t, firstStore.Migrate(ctx))

	key := store.UserCreateIdempotencyKey{
		CallerKey:   "user:40",
		RequestID:   "req-restart",
		Fingerprint: "fingerprint-restart",
	}
	first, replay, err := firstStore.CreateUserIdempotent(ctx, key, idemUserDraft("idem-restart"))
	require.NoError(t, err)
	require.False(t, replay)
	require.NoError(t, firstStore.Close())

	restartedStore := NewTestingStoreWithDSN(ctx, t, "sqlite", dsn)
	require.NoError(t, restartedStore.Migrate(ctx))
	t.Cleanup(func() { require.NoError(t, restartedStore.Close()) })

	second, replay, err := restartedStore.CreateUserIdempotent(ctx, key, idemUserDraft("idem-restart"))
	require.NoError(t, err)
	require.True(t, replay, "a retry after restart replays the durable result")
	require.Equal(t, first.ID, second.ID)

	username := "idem-restart"
	users, err := restartedStore.ListUsers(ctx, &store.FindUser{Username: &username})
	require.NoError(t, err)
	require.Len(t, users, 1)

	record, err := restartedStore.GetDriver().GetUserCreateIdempotency(ctx, key.CallerKey, key.RequestID)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.Equal(t, first.ID, record.UserID)
}

// TestUserCreateIdempotencyRequiresKeyParts rejects a key missing its caller or
// token rather than silently writing an unnamespaced ledger row.
func TestUserCreateIdempotencyRequiresKeyParts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	t.Cleanup(func() { require.NoError(t, ts.Close()) })

	_, _, err := ts.CreateUserIdempotent(ctx, store.UserCreateIdempotencyKey{
		CallerKey: "", RequestID: "req", Fingerprint: "fp",
	}, idemUserDraft("idem-no-caller"))
	require.Error(t, err)

	_, _, err = ts.CreateUserIdempotent(ctx, store.UserCreateIdempotencyKey{
		CallerKey: "user:1", RequestID: "", Fingerprint: "fp",
	}, idemUserDraft("idem-no-request"))
	require.Error(t, err)

	users, err := ts.ListUsers(ctx, &store.FindUser{})
	require.NoError(t, err)
	require.Empty(t, users)
}
