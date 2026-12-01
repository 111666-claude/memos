package api

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

func testCursorBinding(userID *int32) memoCursorBinding {
	return memoCursorBinding{
		Sort:           "create_time desc",
		Filter:         `content.contains("roadmap")`,
		State:          string(store.Normal),
		UserID:         userID,
		AllowPublic:    true,
		AllowProtected: userID != nil,
	}
}

func TestMemoCursorTokenRoundTrip(t *testing.T) {
	t.Parallel()

	userID := int32(7)
	binding := testCursorBinding(&userID)
	anchor := &store.Memo{ID: 42, CreatedTs: 1700000123}

	token, err := issueMemoCursorToken("test-secret", 25, anchor, binding)
	require.NoError(t, err)
	require.True(t, isMemoCursorToken(token))
	require.True(t, strings.HasPrefix(token, memoCursorTokenPrefix+"."))

	payload, err := verifyMemoCursorToken("test-secret", token, binding)
	require.NoError(t, err)
	require.Equal(t, memoCursorTokenVersion, payload.Version)
	require.Equal(t, int32(25), payload.Limit)
	require.Equal(t, int64(1700000123), payload.CreatedTs)
	require.Equal(t, int32(42), payload.MemoID)
	require.True(t, memoCursorBindingEqual(payload.Binding, binding))
}

func TestMemoCursorTokenAnonymousBinding(t *testing.T) {
	t.Parallel()

	binding := testCursorBinding(nil)
	binding.AllowProtected = false
	token, err := issueMemoCursorToken("test-secret", 10, &store.Memo{ID: 1, CreatedTs: 100}, binding)
	require.NoError(t, err)

	payload, err := verifyMemoCursorToken("test-secret", token, binding)
	require.NoError(t, err)
	require.Nil(t, payload.Binding.UserID)
}

func TestMemoCursorTokenRejectsTampering(t *testing.T) {
	t.Parallel()

	binding := testCursorBinding(nil)
	token, err := issueMemoCursorToken("secret", 10, &store.Memo{ID: 1, CreatedTs: 100}, binding)
	require.NoError(t, err)

	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)

	// Flip a character in the payload segment (re-encode a tampered JSON body
	// is unnecessary: mutating the base64 segment breaks the MAC).
	tamperedPayload := token[:len(memoCursorTokenPrefix)+1] + parts[1][:len(parts[1])-2] +
		"AA" + "." + parts[2]
	_, err = verifyMemoCursorToken("secret", tamperedPayload, binding)
	require.Error(t, err)
	require.Contains(t, err.Error(), "signature")

	// Tamper with the signature segment.
	tamperedSig := parts[0] + "." + parts[1] + "." + strings.Repeat("A", len(parts[2]))
	_, err = verifyMemoCursorToken("secret", tamperedSig, binding)
	require.Error(t, err)

	// Wrong signing secret.
	_, err = verifyMemoCursorToken("other-secret", token, binding)
	require.Error(t, err)

	// Garbage with the cursor prefix.
	_, err = verifyMemoCursorToken("secret", memoCursorTokenPrefix+".not-base64!!.%%%", binding)
	require.Error(t, err)

	// Completely malformed tokens are not cursor tokens.
	require.False(t, isMemoCursorToken("Zm9vYmFy"))
	_, err = verifyMemoCursorToken("secret", "Zm9vYmFy", binding)
	require.Error(t, err)
}

func TestMemoCursorTokenRejectsContextMismatch(t *testing.T) {
	t.Parallel()

	ownerID := int32(10)
	ownerBinding := testCursorBinding(&ownerID)
	token, err := issueMemoCursorToken("secret", 10, &store.Memo{ID: 1, CreatedTs: 100}, ownerBinding)
	require.NoError(t, err)

	otherID := int32(11)
	otherUserBinding := testCursorBinding(&otherID)
	_, err = verifyMemoCursorToken("secret", token, otherUserBinding)
	require.Error(t, err)
	require.Contains(t, err.Error(), "access context")

	// Anonymous context versus an authenticated token.
	anonBinding := testCursorBinding(nil)
	anonBinding.AllowProtected = false
	_, err = verifyMemoCursorToken("secret", token, anonBinding)
	require.Error(t, err)
	require.Contains(t, err.Error(), "access context")

	// Same caller but a changed filter.
	changedFilter := ownerBinding
	changedFilter.Filter = `content.contains("other")`
	_, err = verifyMemoCursorToken("secret", token, changedFilter)
	require.Error(t, err)

	// Same caller/filter but a different effective sort.
	changedSort := ownerBinding
	changedSort.Sort = "update_time desc"
	_, err = verifyMemoCursorToken("secret", token, changedSort)
	require.Error(t, err)

	// Same caller/filter/sort but archived state.
	changedState := ownerBinding
	changedState.State = string(store.Archived)
	_, err = verifyMemoCursorToken("secret", token, changedState)
	require.Error(t, err)

	// Scope flags changed independently of the user id.
	changedScope := ownerBinding
	changedScope.AllowProtected = false
	_, err = verifyMemoCursorToken("secret", token, changedScope)
	require.Error(t, err)
}

func TestMemoCursorTokenDoesNotCollideWithLegacyToken(t *testing.T) {
	t.Parallel()

	legacyBytes, err := proto.Marshal(&apipb.PageToken{Limit: 50, Offset: 100})
	require.NoError(t, err)
	legacyToken := base64.StdEncoding.EncodeToString(legacyBytes)

	require.False(t, isMemoCursorToken(legacyToken))
	// The legacy token must still decode through the old helper.
	var pageToken apipb.PageToken
	require.NoError(t, unmarshalPageToken(legacyToken, &pageToken))
	require.Equal(t, int32(50), pageToken.Limit)
	require.Equal(t, int32(100), pageToken.Offset)

	// A cursor token must never be accepted by the legacy decoder as a
	// PageToken (it is a JSON/HMAC envelope, not the protobuf wire format).
	cursorToken, err := issueMemoCursorToken("secret", 10, &store.Memo{ID: 1, CreatedTs: 100}, testCursorBinding(nil))
	require.NoError(t, err)
	require.True(t, isMemoCursorToken(cursorToken))
	require.Error(t, unmarshalPageToken(cursorToken, &apipb.PageToken{}))
}

func TestMemoListSortCursorEligibility(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		mut           func(*store.FindMemo)
		wantCanonical string
		wantCursor    bool
	}{
		{
			name:          "default create time desc",
			mut:           func(*store.FindMemo) {},
			wantCanonical: "create_time desc",
			wantCursor:    true,
		},
		{
			name:          "explicit create time desc",
			mut:           func(f *store.FindMemo) { f.OrderByTimeAsc = false },
			wantCanonical: "create_time desc",
			wantCursor:    true,
		},
		{
			name:          "create time asc stays offset",
			mut:           func(f *store.FindMemo) { f.OrderByTimeAsc = true },
			wantCanonical: "create_time asc",
			wantCursor:    false,
		},
		{
			name:          "update time desc stays offset",
			mut:           func(f *store.FindMemo) { f.OrderByUpdatedTs = true },
			wantCanonical: "update_time desc",
			wantCursor:    false,
		},
		{
			name: "pinned with create time stays offset",
			mut: func(f *store.FindMemo) {
				f.OrderByPinned = true
			},
			wantCanonical: "pinned desc, create_time desc",
			wantCursor:    false,
		},
		{
			name: "pinned with update time stays offset",
			mut: func(f *store.FindMemo) {
				f.OrderByPinned = true
				f.OrderByUpdatedTs = true
			},
			wantCanonical: "pinned desc, update_time desc",
			wantCursor:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			find := &store.FindMemo{}
			tt.mut(find)
			require.Equal(t, tt.wantCanonical, canonicalMemoListOrderBy(find))
			require.Equal(t, tt.wantCursor, memoListUsesStableCreateCursor(find))
		})
	}
}
