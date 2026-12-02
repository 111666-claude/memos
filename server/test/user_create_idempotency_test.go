package test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

// TestStartupCreateUserIdempotencyHTTP drives the real gRPC-gateway route for
// admin user creation with a request_id query parameter. It reproduces the
// lost-response scenario over HTTP: an identical retry returns the first user,
// a changed request under the same token is rejected, and the durable binding
// survives a full server restart against the same data directory.
func TestStartupCreateUserIdempotencyHTTP(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	adminUsername := testAdminUsername

	first := bootInstance(ctx, t, instanceOptions{
		instanceURL: "http://localhost",
		dataDir:     dataDir,
	})
	first.createAdmin(t)
	token := first.signIn(t)

	const requestID = "http-idem-token-1"
	const path = "/api/users?requestId=" + requestID
	createBody := map[string]any{
		"username":    "http-idem-bob",
		"password":    "password123",
		"email":       "http-idem-bob@example.test",
		"displayName": "HTTP Idempotent Bob",
		"role":        "USER",
	}

	username := "http-idem-bob"
	countBob := func(ts *store.Store) int {
		users, err := ts.ListUsers(ctx, &store.FindUser{Username: &username})
		require.NoError(t, err)
		return len(users)
	}

	// First creation over HTTP as the admin.
	status, body := first.do(t, http.MethodPost, path, token, createBody)
	require.Equal(t, http.StatusOK, status, "first create should succeed: %s", body)
	var created struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(body, &created))
	require.Equal(t, "users/http-idem-bob", created.Name)
	require.Equal(t, 1, countBob(first.server.Store))

	admin, err := first.server.Store.GetUser(ctx, &store.FindUser{Username: &adminUsername})
	require.NoError(t, err)
	ledger, err := first.server.Store.GetDriver().GetUserCreateIdempotency(
		ctx, "user:"+strconv.Itoa(int(admin.ID)), requestID)
	require.NoError(t, err)
	require.NotNil(t, ledger, "the ledger row is persisted with the first create")
	bob, err := first.server.Store.GetUser(ctx, &store.FindUser{Username: &username})
	require.NoError(t, err)
	require.Equal(t, bob.ID, ledger.UserID)

	// The success response was lost in the network; the client retries the
	// exact same HTTP request with the same request_id.
	status, retryBody := first.do(t, http.MethodPost, path, token, createBody)
	require.Equal(t, http.StatusOK, status, "identical retry should replay: %s", retryBody)
	var replayed struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(retryBody, &replayed))
	require.Equal(t, created.Name, replayed.Name)
	require.Equal(t, 1, countBob(first.server.Store), "the retry creates no duplicate")

	// Reusing the token with a changed profile is rejected. The gateway maps
	// FailedPrecondition to HTTP 400.
	changedBody := map[string]any{
		"username":    "http-idem-bob",
		"password":    "password123",
		"email":       "http-idem-bob@example.test",
		"displayName": "Changed Profile",
		"role":        "ADMIN",
	}
	status, mismatchBody := first.do(t, http.MethodPost, path, token, changedBody)
	require.Equal(t, http.StatusBadRequest, status, "mismatched token reuse should be rejected: %s", mismatchBody)
	require.True(t, strings.Contains(string(mismatchBody), "different create-user request"),
		"error should explain the key reuse: %s", mismatchBody)
	require.Equal(t, 1, countBob(first.server.Store))
	bob, err = first.server.Store.GetUser(ctx, &store.FindUser{Username: &username})
	require.NoError(t, err)
	require.Equal(t, store.RoleUser, bob.Role, "the first role stands after the rejected reuse")
	require.Equal(t, "HTTP Idempotent Bob", bob.Nickname)

	// Full restart: shut the server down (its Shutdown closes the store) and
	// boot a new one against the same data directory, as an upgrade would.
	first.shutdown(ctx)
	second := bootInstance(ctx, t, instanceOptions{
		instanceURL: "http://localhost",
		dataDir:     dataDir,
	})
	restartToken := second.signIn(t)

	// The retry after restart still returns the persisted first result.
	status, restartBody := second.do(t, http.MethodPost, path, restartToken, createBody)
	require.Equal(t, http.StatusOK, status, "post-restart retry should replay: %s", restartBody)
	var restarted struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(restartBody, &restarted))
	require.Equal(t, created.Name, restarted.Name)
	require.Equal(t, 1, countBob(second.server.Store), "restart replay creates no duplicate")

	adminAfter, err := second.server.Store.GetUser(ctx, &store.FindUser{Username: &adminUsername})
	require.NoError(t, err)
	ledgerAfter, err := second.server.Store.GetDriver().GetUserCreateIdempotency(
		ctx, "user:"+strconv.Itoa(int(adminAfter.ID)), requestID)
	require.NoError(t, err)
	require.NotNil(t, ledgerAfter, "the ledger survives the restart")
	require.Equal(t, ledger.UserID, ledgerAfter.UserID)
}
