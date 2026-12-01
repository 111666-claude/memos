package test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

// keysetWalk pages through ListMemos with the stable keyset cursor. The anchor
// is the last row of each page, exactly as the API layer does when issuing
// next_page_token. A nil initial cursor starts at the first page.
func keysetWalk(ctx context.Context, t *testing.T, ts *store.Store, find *store.FindMemo, pageSize int, initial *store.MemoKeysetCursor) []*store.Memo {
	t.Helper()

	var walked []*store.Memo
	cursor := initial
	for {
		pageFind := *find
		limit := pageSize
		pageFind.Limit = &limit
		pageFind.KeysetCursor = cursor

		page, err := ts.ListMemos(ctx, &pageFind)
		require.NoError(t, err)
		walked = append(walked, page...)

		if len(page) < pageSize {
			return walked
		}
		last := page[len(page)-1]
		cursor = &store.MemoKeysetCursor{CreatedTs: last.CreatedTs, MemoID: last.ID}
	}
}

var keysetUIDCounter atomic.Int64

func createKeysetMemo(ctx context.Context, t *testing.T, ts *store.Store, creatorID int32, content string, visibility store.Visibility, createdTs int64) *store.Memo {
	t.Helper()
	uid := fmt.Sprintf("keyset-%d", keysetUIDCounter.Add(1))
	memo, err := ts.CreateMemo(ctx, &store.Memo{
		UID:        uid,
		CreatorID:  creatorID,
		Content:    content,
		Visibility: visibility,
		CreatedTs:  createdTs,
		UpdatedTs:  createdTs,
	})
	require.NoError(t, err)
	return memo
}

// TestMemoKeysetCursorSameSecondTieBreak verifies that memos sharing a
// second-resolution created_ts are fully ordered by the unique ID tie-breaker
// and that cursor pages never duplicate or skip a row for any page size.
func TestMemoKeysetCursorSameSecondTieBreak(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	user, err := createTestingHostUser(ctx, ts)
	require.NoError(t, err)

	const sameTs int64 = 1700000000
	const count = 12
	created := make([]*store.Memo, 0, count)
	for range count {
		created = append(created, createKeysetMemo(ctx, t, ts, user.ID, "same-second", store.Private, sameTs))
	}
	// Equal timestamps order by id DESC, which is the reverse creation order.
	wantOrder := memoIDs(created)
	for i, j := 0, len(wantOrder)-1; i < j; i, j = i+1, j-1 {
		wantOrder[i], wantOrder[j] = wantOrder[j], wantOrder[i]
	}

	normal := store.Normal
	baseFind := &store.FindMemo{CreatorID: &user.ID, RowStatus: &normal}

	for _, pageSize := range []int{1, 2, 3, 5, 7} {
		t.Run(fmt.Sprintf("page-size-%d", pageSize), func(t *testing.T) {
			walked := keysetWalk(ctx, t, ts, baseFind, pageSize, nil)
			gotIDs := memoIDs(walked)
			require.Len(t, gotIDs, count)
			require.Equal(t, wantOrder, gotIDs, "cursor order must be (created_ts DESC, id DESC)")

			seen := make(map[int32]struct{}, count)
			for _, id := range gotIDs {
				_, duplicate := seen[id]
				require.False(t, duplicate, "cursor walk returned memo %d twice", id)
				seen[id] = struct{}{}
			}
		})
	}
}

// TestMemoKeysetCursorConcurrentInserts verifies that rows inserted while a
// paging walk is in flight all sort ahead of the cursor anchors (they are newer
// writes) and therefore never shift the pages the caller already started.
func TestMemoKeysetCursorConcurrentInserts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	user, err := createTestingHostUser(ctx, ts)
	require.NoError(t, err)

	// A fixed old base feed with distinct timestamps so the expected walk order
	// is deterministic.
	const baseCount = 9
	baseTs := int64(1700000000)
	baseMemos := make([]*store.Memo, 0, baseCount)
	for i := range baseCount {
		baseMemos = append(baseMemos, createKeysetMemo(ctx, t, ts, user.ID,
			fmt.Sprintf("base-%02d", i), store.Private, baseTs+int64(i)))
	}
	wantBase := memoIDs(baseMemos)
	for i, j := 0, len(wantBase)-1; i < j; i, j = i+1, j-1 {
		wantBase[i], wantBase[j] = wantBase[j], wantBase[i]
	}

	normal := store.Normal
	baseFind := &store.FindMemo{CreatorID: &user.ID, RowStatus: &normal}
	pageSize := 3

	// Read the first page before the concurrent writes.
	firstFind := *baseFind
	firstLimit := pageSize
	firstFind.Limit = &firstLimit
	firstPage, err := ts.ListMemos(ctx, &firstFind)
	require.NoError(t, err)
	require.Len(t, firstPage, pageSize)
	require.Equal(t, wantBase[:pageSize], memoIDs(firstPage))
	anchor := &store.MemoKeysetCursor{CreatedTs: firstPage[len(firstPage)-1].CreatedTs, MemoID: firstPage[len(firstPage)-1].ID}

	// Concurrently insert a newer batch. Every writer uses the same current
	// second, so the batch also exercises same-second ID tie-breaking under
	// concurrent writes.
	const writers, perWriter = 8, 5
	newInsertSec := time.Now().Unix()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var insertErrs []error
	for writer := range writers {
		wg.Go(func() {
			for j := range perWriter {
				uid := fmt.Sprintf("keyset-conc-%d", keysetUIDCounter.Add(1))
				_, createErr := ts.CreateMemo(ctx, &store.Memo{
					UID:        uid,
					CreatorID:  user.ID,
					Content:    fmt.Sprintf("concurrent insert %d-%d", writer, j),
					Visibility: store.Private,
					CreatedTs:  newInsertSec,
					UpdatedTs:  newInsertSec,
				})
				if createErr != nil {
					mu.Lock()
					insertErrs = append(insertErrs, createErr)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	require.Empty(t, insertErrs, "concurrent inserts must succeed under SQLite WAL busy timeout")

	// Continue the walk from the page-1 anchor. The new rows are strictly newer
	// than every base anchor and must not appear in this walk at all.
	rest := keysetWalk(ctx, t, ts, baseFind, pageSize, anchor)
	walkedIDs := append(memoIDs(firstPage), memoIDs(rest)...)
	require.Equal(t, wantBase, walkedIDs, "in-flight pagination must stay anchored to the base feed")
	require.Len(t, uniqueInt32s(walkedIDs), baseCount)

	// Every concurrent row is durable and forms its own newer prefix.
	allLimit := 1000
	all, err := ts.ListMemos(ctx, &store.FindMemo{CreatorID: &user.ID, RowStatus: &normal, Limit: &allLimit})
	require.NoError(t, err)
	require.Len(t, all, baseCount+writers*perWriter)
	for _, memo := range all {
		if memo.CreatedTs == newInsertSec {
			require.GreaterOrEqual(t, memo.ID, baseMemos[len(baseMemos)-1].ID)
		}
	}
}

// TestMemoKeysetCursorWithFilter verifies that the seek predicate composes
// with CEL filters: a filtered cursor walk returns exactly the matching rows in
// the stable order with no duplicates.
func TestMemoKeysetCursorWithFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	user, err := createTestingHostUser(ctx, ts)
	require.NoError(t, err)

	baseTs := int64(1700000000)
	var matching []*store.Memo
	for i := range 5 {
		matching = append(matching, createKeysetMemo(ctx, t, ts, user.ID,
			fmt.Sprintf("cursorfilter match %d", i), store.Private, baseTs+int64(i)))
	}
	for i := range 5 {
		createKeysetMemo(ctx, t, ts, user.ID,
			fmt.Sprintf("unrelated note %d", i), store.Private, baseTs+100+int64(i))
	}

	wantMatching := memoIDs(matching)
	for i, j := 0, len(wantMatching)-1; i < j; i, j = i+1, j-1 {
		wantMatching[i], wantMatching[j] = wantMatching[j], wantMatching[i]
	}

	normal := store.Normal
	find := &store.FindMemo{
		CreatorID: &user.ID,
		RowStatus: &normal,
		Filters:   []string{`content.contains("cursorfilter")`},
	}
	walked := keysetWalk(ctx, t, ts, find, 2, nil)
	require.Len(t, walked, len(matching))
	require.Equal(t, wantMatching, memoIDs(walked))
	for _, memo := range walked {
		require.Contains(t, memo.Content, "cursorfilter")
	}
}

// TestMemoKeysetCursorAppliesAccessScope verifies that the access predicate is
// applied on every cursor page: a cursor walk for one caller never returns
// another user's private memos, and the caller still sees their own private and
// everyone's public memos.
func TestMemoKeysetCursorAppliesAccessScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, err := ts.CreateUser(ctx, &store.User{Username: "keyset-owner", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)
	other, err := ts.CreateUser(ctx, &store.User{Username: "keyset-other", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)

	var ownerPrivate []*store.Memo
	for i := range 3 {
		ownerPrivate = append(ownerPrivate, createKeysetMemo(ctx, t, ts, owner.ID,
			fmt.Sprintf("owner-secret-%d", i), store.Private, 1700000000+int64(i)))
	}
	ownerPublic := createKeysetMemo(ctx, t, ts, owner.ID, "owner-public", store.Public, 1700000100)
	var otherPrivate []*store.Memo
	for i := range 2 {
		otherPrivate = append(otherPrivate, createKeysetMemo(ctx, t, ts, other.ID,
			fmt.Sprintf("other-secret-%d", i), store.Private, 1700000200+int64(i)))
	}

	normal := store.Normal
	ownerScope := &store.MemoAccessScope{UserID: &owner.ID, AllowPublic: true, AllowProtected: true}
	otherScope := &store.MemoAccessScope{UserID: &other.ID, AllowPublic: true, AllowProtected: true}

	ownerWalk := keysetWalk(ctx, t, ts, &store.FindMemo{RowStatus: &normal, Access: ownerScope}, 2, nil)
	ownerVisibleIDs := memoIDs(ownerWalk)
	require.ElementsMatch(t, append(memoIDs(ownerPrivate), ownerPublic.ID), ownerVisibleIDs)
	for _, id := range memoIDs(otherPrivate) {
		require.NotContains(t, ownerVisibleIDs, id, "owner scope must not see other user's private memos")
	}

	otherWalk := keysetWalk(ctx, t, ts, &store.FindMemo{RowStatus: &normal, Access: otherScope}, 2, nil)
	otherVisibleIDs := memoIDs(otherWalk)
	// The other caller sees their own two private memos plus the owner's public
	// memo, and never the owner's private memos.
	require.ElementsMatch(t, append(memoIDs(otherPrivate), ownerPublic.ID), otherVisibleIDs)
	for _, id := range memoIDs(ownerPrivate) {
		require.NotContains(t, otherVisibleIDs, id, "cursor pages must keep the access boundary")
	}
	for _, memo := range otherWalk {
		if memo.CreatorID == owner.ID {
			require.Equal(t, store.Public, memo.Visibility)
		}
	}
}

// TestMemoKeysetCursorDeletionDoesNotRepeat verifies that deleting the anchor
// row and other rows between pages does not cause old items to repeat or the
// walk to skip surviving rows: the cursor is a value position, not an offset.
func TestMemoKeysetCursorDeletionDoesNotRepeat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	user, err := createTestingHostUser(ctx, ts)
	require.NoError(t, err)

	const count = 9
	baseTs := int64(1700000000)
	memoses := make([]*store.Memo, 0, count)
	for i := range count {
		memoses = append(memoses, createKeysetMemo(ctx, t, ts, user.ID,
			fmt.Sprintf("delete-%d", i), store.Private, baseTs+int64(i)))
	}
	// Desc order is index 8..0. Page size 3: page 1 is indices 8,7,6 and the
	// anchor is the memo at index 6.
	pageSize := 3
	normal := store.Normal
	find := &store.FindMemo{CreatorID: &user.ID, RowStatus: &normal}

	firstFind := *find
	firstLimit := pageSize
	firstFind.Limit = &firstLimit
	page1, err := ts.ListMemos(ctx, &firstFind)
	require.NoError(t, err)
	require.Equal(t, memoIDs([]*store.Memo{memoses[8], memoses[7], memoses[6]}), memoIDs(page1))
	anchor := &store.MemoKeysetCursor{CreatedTs: page1[len(page1)-1].CreatedTs, MemoID: page1[len(page1)-1].ID}

	// Delete the anchor itself, a row later in the walk (index 4), and the
	// oldest row (index 0).
	for _, index := range []int{6, 4, 0} {
		require.NoError(t, ts.DeleteMemo(ctx, &store.DeleteMemo{ID: memoses[index].ID}))
	}

	rest := keysetWalk(ctx, t, ts, find, pageSize, anchor)
	walkedIDs := append(memoIDs(page1), memoIDs(rest)...)

	// Expected surviving walk: page 1 (8,7,6) then below the anchor indices
	// 5,3,2,1 (4 and 0 deleted).
	want := []int32{memoses[8].ID, memoses[7].ID, memoses[6].ID,
		memoses[5].ID, memoses[3].ID, memoses[2].ID, memoses[1].ID}
	require.Equal(t, want, walkedIDs)
	require.Len(t, uniqueInt32s(walkedIDs), len(walkedIDs), "deleted rows must not make old items repeat")
}

func uniqueInt32s(values []int32) []int32 {
	seen := make(map[int32]struct{}, len(values))
	out := make([]int32, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
