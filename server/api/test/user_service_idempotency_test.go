package test

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/usememos/memos/internal/profile"
	"github.com/usememos/memos/markdown"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/server/api"
	"github.com/usememos/memos/store"
	teststore "github.com/usememos/memos/store/test"
)

// idemStrPtr returns a pointer to s for FindUser filters.
func idemStrPtr(s string) *string {
	return &s
}

// idemRequest builds a CreateUserRequest carrying a request_id. Values are
// deterministic so a second call with the same arguments is the same request.
func idemRequest(requestID, username string, mutate func(*apipb.CreateUserRequest)) *apipb.CreateUserRequest {
	req := &apipb.CreateUserRequest{
		RequestId: requestID,
		User: &apipb.User{
			Username:    username,
			Password:    "password123",
			Email:       username + "@example.com",
			DisplayName: "Display " + username,
			Role:        apipb.User_USER,
		},
	}
	if mutate != nil {
		mutate(req)
	}
	return req
}

// idemAdminContext creates an admin fixture and returns a context authenticated
// as that admin.
func idemAdminContext(ctx context.Context, t *testing.T, ts *TestService, username string) context.Context {
	t.Helper()
	admin, err := ts.CreateHostUser(ctx, username)
	require.NoError(t, err)
	return ts.CreateUserContext(ctx, admin.ID)
}

// idemLedger fetches the ledger row for an admin caller.
func idemLedger(ctx context.Context, t *testing.T, ts *TestService, adminID int32, requestID string) *store.UserCreateIdempotencyRecord {
	t.Helper()
	record, err := ts.Store.GetDriver().GetUserCreateIdempotency(ctx, "user:"+strconv.FormatInt(int64(adminID), 10), requestID)
	require.NoError(t, err)
	return record
}

// idemUserCount returns how many users carry the username.
func idemUserCount(ctx context.Context, t *testing.T, ts *TestService, username string) int {
	t.Helper()
	users, err := ts.Store.ListUsers(ctx, &store.FindUser{Username: &username})
	require.NoError(t, err)
	return len(users)
}

// TestUserServiceCreateUserIdempotency covers the service-level contract of
// persisted CreateUser request_id idempotency.
func TestUserServiceCreateUserIdempotency(t *testing.T) {
	ctx := context.Background()

	t.Run("same request_id and request replays the first user", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-1")
		admin, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-admin-1")})
		require.NoError(t, err)

		firstReq := idemRequest("idem-retry-token", "idem-retry-bob", nil)
		first, err := ts.Service.CreateUser(adminCtx, firstReq)
		require.NoError(t, err)
		require.Equal(t, "users/idem-retry-bob", first.Name)
		require.Equal(t, apipb.User_USER, first.Role)

		// The response was lost on the network; the client retries with the
		// same token and byte-identical request values.
		second, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-retry-token", "idem-retry-bob", nil))
		require.NoError(t, err)
		require.True(t, proto.Equal(first, second), "retry returns the first result")

		require.Equal(t, 1, idemUserCount(ctx, t, ts, "idem-retry-bob"))
		record := idemLedger(ctx, t, ts, admin.ID, "idem-retry-token")
		require.NotNil(t, record)
		created, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-retry-bob")})
		require.NoError(t, err)
		require.Equal(t, created.ID, record.UserID)
	})

	t.Run("same request_id with a changed role is rejected", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-2")

		_, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-role-token", "idem-role-bob", nil))
		require.NoError(t, err)

		changedRole := idemRequest("idem-role-token", "idem-role-bob", func(req *apipb.CreateUserRequest) {
			req.User.Role = apipb.User_ADMIN
		})
		_, err = ts.Service.CreateUser(adminCtx, changedRole)
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "key reuse with changed permissions is rejected")

		user, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-role-bob")})
		require.NoError(t, err)
		require.Equal(t, store.RoleUser, user.Role, "the first role stands")
		require.Equal(t, 1, idemUserCount(ctx, t, ts, "idem-role-bob"))
	})

	t.Run("same request_id with a changed profile is rejected", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-3")

		_, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-profile-token", "idem-profile-bob", nil))
		require.NoError(t, err)

		changed := idemRequest("idem-profile-token", "idem-profile-bob", func(req *apipb.CreateUserRequest) {
			req.User.DisplayName = "A Different Display Name"
			req.User.Email = "changed-profile@example.com"
		})
		_, err = ts.Service.CreateUser(adminCtx, changed)
		require.Equal(t, codes.FailedPrecondition, status.Code(err))

		user, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-profile-bob")})
		require.NoError(t, err)
		require.Equal(t, "Display idem-profile-bob", user.Nickname)
		require.Equal(t, "idem-profile-bob@example.com", user.Email)
	})

	t.Run("same request_id with a changed username is rejected and creates nothing", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-4")

		_, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-name-token", "idem-name-a", nil))
		require.NoError(t, err)

		_, err = ts.Service.CreateUser(adminCtx, idemRequest("idem-name-token", "idem-name-b", nil))
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
		require.Equal(t, 1, idemUserCount(ctx, t, ts, "idem-name-a"))
		require.Equal(t, 0, idemUserCount(ctx, t, ts, "idem-name-b"))
	})

	t.Run("different callers with the same request_id are isolated", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminA := idemAdminContext(ctx, t, ts, "idem-admin-a")
		adminB := idemAdminContext(ctx, t, ts, "idem-admin-b")
		adminARecord, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-admin-a")})
		require.NoError(t, err)
		adminBRecord, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-admin-b")})
		require.NoError(t, err)

		// Two admins use the same token value for their own distinct users.
		createdA, err := ts.Service.CreateUser(adminA, idemRequest("shared-caller-token", "caller-user-a", nil))
		require.NoError(t, err)
		createdB, err := ts.Service.CreateUser(adminB, idemRequest("shared-caller-token", "caller-user-b", nil))
		require.NoError(t, err)
		require.NotEqual(t, createdA.Name, createdB.Name)

		require.NotNil(t, idemLedger(ctx, t, ts, adminARecord.ID, "shared-caller-token"))
		require.NotNil(t, idemLedger(ctx, t, ts, adminBRecord.ID, "shared-caller-token"))

		// A third admin reuses A's token together with A's exact request as
		// its own first use of that token. Its namespace has no ledger row,
		// so it cannot replay A's result; the occupied username surfaces as
		// the usual AlreadyExists conflict and no ledger row is written.
		adminC := idemAdminContext(ctx, t, ts, "idem-admin-c")
		adminCRecord, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-admin-c")})
		require.NoError(t, err)
		_, err = ts.Service.CreateUser(adminC, idemRequest("shared-caller-token", "caller-user-a", nil))
		require.Equal(t, codes.AlreadyExists, status.Code(err))
		require.Nil(t, idemLedger(ctx, t, ts, adminCRecord.ID, "shared-caller-token"))
		require.Equal(t, 1, idemUserCount(ctx, t, ts, "caller-user-a"))

		// A's own retry still replays A's first result, unaffected by C.
		replayedA, err := ts.Service.CreateUser(adminA, idemRequest("shared-caller-token", "caller-user-a", nil))
		require.NoError(t, err)
		require.Equal(t, createdA.Name, replayedA.Name)
	})

	t.Run("concurrent identical requests return one user", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-concurrent")

		const workers = 16
		var wg sync.WaitGroup
		results := make([]*apipb.User, workers)
		errs := make([]error, workers)
		start := make(chan struct{})
		for i := range workers {
			wg.Go(func() {
				<-start
				results[i], errs[i] = ts.Service.CreateUser(adminCtx, idemRequest("idem-concurrent-token", "idem-concurrent-bob", nil))
			})
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			require.NoError(t, err, "concurrent worker %d", i)
			require.NotNil(t, results[i])
			require.Equal(t, "users/idem-concurrent-bob", results[i].Name)
		}
		require.Equal(t, 1, idemUserCount(ctx, t, ts, "idem-concurrent-bob"))

		admin, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-admin-concurrent")})
		require.NoError(t, err)
		record := idemLedger(ctx, t, ts, admin.ID, "idem-concurrent-token")
		require.NotNil(t, record)
	})

	t.Run("request_id survives a service restart", func(t *testing.T) {
		// A file-backed SQLite store reopened by a brand-new APIService is the
		// in-test equivalent of restarting the Memos process.
		dsn := filepath.Join(t.TempDir(), "service-idem-restart.db")
		storeOne := teststore.NewTestingStoreWithDSN(ctx, t, "sqlite", dsn)
		require.NoError(t, storeOne.Migrate(ctx))
		tsOne := newIdempotencyTestService(t, storeOne)

		adminCtxOne := idemAdminContext(ctx, t, tsOne, "idem-restart-admin")
		first, err := tsOne.Service.CreateUser(adminCtxOne, idemRequest("idem-restart-token", "idem-restart-bob", nil))
		require.NoError(t, err)
		require.Equal(t, "users/idem-restart-bob", first.Name)
		require.NoError(t, storeOne.Close())

		storeTwo := teststore.NewTestingStoreWithDSN(ctx, t, "sqlite", dsn)
		require.NoError(t, storeTwo.Migrate(ctx))
		tsTwo := newIdempotencyTestService(t, storeTwo)
		defer func() { require.NoError(t, storeTwo.Close()) }()

		admin, err := tsTwo.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-restart-admin")})
		require.NoError(t, err)
		adminCtxTwo := tsTwo.CreateUserContext(ctx, admin.ID)

		replayed, err := tsTwo.Service.CreateUser(adminCtxTwo, idemRequest("idem-restart-token", "idem-restart-bob", nil))
		require.NoError(t, err)
		require.True(t, proto.Equal(first, replayed), "restarted service returns the persisted first result")
		require.Equal(t, 1, idemUserCount(ctx, t, tsTwo, "idem-restart-bob"))

		record := idemLedger(ctx, t, tsTwo, admin.ID, "idem-restart-token")
		require.NotNil(t, record)
		created, err := tsTwo.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-restart-bob")})
		require.NoError(t, err)
		require.Equal(t, created.ID, record.UserID)
	})

	t.Run("validate_only never records or consumes the token", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-validate")
		admin, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-admin-validate")})
		require.NoError(t, err)

		// A validate-only call with a request_id validates but creates
		// neither the user nor a ledger row.
		validated, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-validate-token", "idem-validate-bob", func(req *apipb.CreateUserRequest) {
			req.ValidateOnly = true
		}))
		require.NoError(t, err)
		require.Equal(t, "idem-validate-bob", validated.Username)
		require.Equal(t, 0, idemUserCount(ctx, t, ts, "idem-validate-bob"))
		require.Nil(t, idemLedger(ctx, t, ts, admin.ID, "idem-validate-token"))

		// The same token on the real create proceeds and deduplicates retries.
		created, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-validate-token", "idem-validate-bob", nil))
		require.NoError(t, err)
		require.Equal(t, "users/idem-validate-bob", created.Name)
		retried, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-validate-token", "idem-validate-bob", nil))
		require.NoError(t, err)
		require.True(t, proto.Equal(created, retried))
		require.Equal(t, 1, idemUserCount(ctx, t, ts, "idem-validate-bob"))

		// A validate-only call against the now-occupied email is ordinary
		// current-state validation (AlreadyExists). The dry run neither reads
		// nor writes the ledger, so the settled binding still replays.
		_, err = ts.Service.CreateUser(adminCtx, idemRequest("idem-validate-token", "idem-validate-bob", func(req *apipb.CreateUserRequest) {
			req.ValidateOnly = true
		}))
		require.Equal(t, codes.AlreadyExists, status.Code(err), "validate_only still checks current uniqueness")
		record := idemLedger(ctx, t, ts, admin.ID, "idem-validate-token")
		require.NotNil(t, record)
		require.Equal(t, created.GetName(), "users/idem-validate-bob")

		retriedAgain, err := ts.Service.CreateUser(adminCtx, idemRequest("idem-validate-token", "idem-validate-bob", nil))
		require.NoError(t, err)
		require.True(t, proto.Equal(created, retriedAgain))
	})

	t.Run("invalid request with request_id writes no ledger", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-invalid")
		admin, err := ts.Store.GetUser(ctx, &store.FindUser{Username: idemStrPtr("idem-admin-invalid")})
		require.NoError(t, err)

		_, err = ts.Service.CreateUser(adminCtx, idemRequest("idem-invalid-token", "bad username!", nil))
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.Nil(t, idemLedger(ctx, t, ts, admin.ID, "idem-invalid-token"))
	})

	t.Run("requests without request_id keep the old non-idempotent semantics", func(t *testing.T) {
		ts := NewTestService(t)
		defer ts.Cleanup()
		adminCtx := idemAdminContext(ctx, t, ts, "idem-admin-legacy")

		first, err := ts.Service.CreateUser(adminCtx, &apipb.CreateUserRequest{
			User: &apipb.User{
				Username: "idem-legacy-bob",
				Password: "password123",
				Email:    "idem-legacy-bob@example.com",
			},
		})
		require.NoError(t, err)
		require.Equal(t, "users/idem-legacy-bob", first.Name)

		// A plain retry without a token hits the username unique constraint
		// exactly as before this feature.
		_, err = ts.Service.CreateUser(adminCtx, &apipb.CreateUserRequest{
			User: &apipb.User{
				Username: "idem-legacy-bob",
				Password: "password123",
				Email:    "idem-legacy-bob@example.com",
			},
		})
		require.Equal(t, codes.AlreadyExists, status.Code(err))
		require.Equal(t, 1, idemUserCount(ctx, t, ts, "idem-legacy-bob"))
	})
}

// newIdempotencyTestService builds a TestService around an externally created
// store (used by the restart test so the database file can be reopened).
func newIdempotencyTestService(t *testing.T, st *store.Store) *TestService {
	t.Helper()
	markdownService := markdown.NewService(
		markdown.WithTagExtension(),
		markdown.WithMentionExtension(),
	)
	service := &api.APIService{
		Secret:          "test-secret",
		Profile:         &profile.Profile{Driver: "sqlite", Data: t.TempDir()},
		Store:           st,
		MarkdownService: markdownService,
		SSEHub:          api.NewSSEHub(),
	}
	return &TestService{
		Service: service,
		Store:   st,
		Profile: service.Profile,
		Secret:  "test-secret",
	}
}
