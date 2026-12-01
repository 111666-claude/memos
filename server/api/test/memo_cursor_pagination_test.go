package test

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	apipb "github.com/usememos/memos/proto/gen/api"
)

// testMemoCursorPrefix mirrors the signed cursor format prefix produced by
// server/api. Black-box tests assert the wire-visible token generation.
const testMemoCursorPrefix = "memoc1."

func createCursorTestMemo(userCtx context.Context, t *testing.T, ts *TestService, content string, visibility apipb.Visibility, createSec int64) *apipb.Memo {
	t.Helper()
	memo := &apipb.Memo{Content: content, Visibility: visibility}
	if createSec != 0 {
		memo.CreateTime = &timestamppb.Timestamp{Seconds: createSec}
	}
	created, err := ts.Service.CreateMemo(userCtx, &apipb.CreateMemoRequest{Memo: memo})
	require.NoError(t, err)
	return created
}

func memoNamesToIDs(t *testing.T, ts *TestService, memos []*apipb.Memo) []int32 {
	t.Helper()
	ids := make([]int32, 0, len(memos))
	for _, memo := range memos {
		ids = append(ids, parseMemoIDFromNameForTest(t, ts, memo.Name))
	}
	return ids
}

func uniqueInt32IDs(ids []int32) []int32 {
	seen := make(map[int32]struct{}, len(ids))
	out := make([]int32, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// pageMemoList follows next_page_token until exhausted, resending the same
// filter/order/state with every cursor so the token binding stays valid. It
// returns all memos and every non-empty token observed.
func pageMemoList(ctx context.Context, t *testing.T, ts *TestService, first *apipb.ListMemosRequest) ([]*apipb.Memo, []string) {
	t.Helper()

	var memos []*apipb.Memo
	var tokens []string
	req := first
	for {
		resp, err := ts.Service.ListMemos(ctx, req)
		require.NoError(t, err)
		memos = append(memos, resp.Memos...)
		if resp.NextPageToken == "" {
			return memos, tokens
		}
		tokens = append(tokens, resp.NextPageToken)
		req = &apipb.ListMemosRequest{
			PageToken: resp.NextPageToken,
			Filter:    first.Filter,
			OrderBy:   first.OrderBy,
			State:     first.State,
		}
	}
}

// tamperCursorToken flips the first payload character to a different valid
// base64url character, so the HMAC no longer matches.
func tamperCursorToken(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(parts[1]) == 0 {
		return token + "tampered"
	}
	replacement := byte('B')
	if parts[1][0] == 'B' {
		replacement = 'C'
	}
	return parts[0] + "." + string(replacement) + parts[1][1:] + "." + parts[2]
}

// TestListMemosStableCursorSameSecondOrder verifies the default list (no
// order_by) pages with signed cursors and orders equal timestamps by unique ID
// descending: every item appears exactly once in the total order.
func TestListMemosStableCursorSameSecondOrder(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	user, err := ts.CreateRegularUser(ctx, "cursor-same-second")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	const sameSec int64 = 1700000000
	const count = 10
	created := make([]*apipb.Memo, 0, count)
	for i := range count {
		created = append(created, createCursorTestMemo(userCtx, t, ts,
			fmt.Sprintf("same-second-%02d", i), apipb.Visibility_PRIVATE, sameSec))
	}
	// Same created_ts: the unique ID tie-break orders by internal id DESC,
	// i.e. reverse creation order.
	wantIDs := make([]int32, 0, count)
	for i := count - 1; i >= 0; i-- {
		wantIDs = append(wantIDs, parseMemoIDFromNameForTest(t, ts, created[i].Name))
	}

	var gotIDs []int32
	pageSizes := []int{}
	pageToken := ""
	for page := 0; ; page++ {
		req := &apipb.ListMemosRequest{PageSize: 3}
		if pageToken != "" {
			req.PageToken = pageToken
		}
		resp, err := ts.Service.ListMemos(userCtx, req)
		require.NoError(t, err)
		pageSizes = append(pageSizes, len(resp.Memos))
		gotIDs = append(gotIDs, memoNamesToIDs(t, ts, resp.Memos)...)

		if resp.NextPageToken == "" {
			break
		}
		require.True(t, strings.HasPrefix(resp.NextPageToken, testMemoCursorPrefix),
			"the default create_time desc feed must issue signed stable cursors")
		pageToken = resp.NextPageToken
		require.Less(t, page, count, "cursor pagination must terminate")
	}

	require.Equal(t, []int{3, 3, 3, 1}, pageSizes)
	require.Equal(t, wantIDs, gotIDs)
	require.Len(t, uniqueInt32IDs(gotIDs), count, "no memo may repeat across cursor pages")
}

// TestListMemosExplicitCreateTimeDescUsesCursor mirrors the web main feed,
// which always sends order_by="create_time desc".
func TestListMemosExplicitCreateTimeDescUsesCursor(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	user, err := ts.CreateRegularUser(ctx, "cursor-explicit-desc")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	const count = 5
	const sameSec int64 = 1700000000
	created := make([]*apipb.Memo, 0, count)
	for i := range count {
		created = append(created, createCursorTestMemo(userCtx, t, ts,
			fmt.Sprintf("explicit-desc-%d", i), apipb.Visibility_PRIVATE, sameSec))
	}
	wantIDs := make([]int32, 0, count)
	for i := count - 1; i >= 0; i-- {
		wantIDs = append(wantIDs, parseMemoIDFromNameForTest(t, ts, created[i].Name))
	}

	memos, tokens := pageMemoList(userCtx, t, ts, &apipb.ListMemosRequest{
		PageSize: 2,
		OrderBy:  "create_time desc",
	})
	require.Len(t, memos, count)
	require.NotEmpty(t, tokens)
	for _, token := range tokens {
		require.True(t, strings.HasPrefix(token, testMemoCursorPrefix),
			"explicit create_time desc must use the stable cursor")
	}
	require.Equal(t, wantIDs, memoNamesToIDs(t, ts, memos))
}

// TestListMemosCursorStableAcrossNewWrites reproduces the reported race:
// records created while a paging walk is underway must not shift the pages the
// caller already started. The walk returns exactly the original feed in order.
func TestListMemosCursorStableAcrossNewWrites(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	user, err := ts.CreateRegularUser(ctx, "cursor-live-writes")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	const baseCount = 6
	baseSec := int64(1700000000)
	base := make([]*apipb.Memo, 0, baseCount)
	for i := range baseCount {
		base = append(base, createCursorTestMemo(userCtx, t, ts,
			fmt.Sprintf("base-feed-%d", i), apipb.Visibility_PRIVATE, baseSec+int64(i)))
	}
	wantBaseIDs := make([]int32, 0, baseCount)
	for i := baseCount - 1; i >= 0; i-- {
		wantBaseIDs = append(wantBaseIDs, parseMemoIDFromNameForTest(t, ts, base[i].Name))
	}

	first, err := ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, first.Memos, 2)
	collected := memoNamesToIDs(t, ts, first.Memos)
	pageToken := first.NextPageToken
	require.NotEmpty(t, pageToken)
	require.True(t, strings.HasPrefix(pageToken, testMemoCursorPrefix))

	// Concurrent writers add brand-new memos (current timestamps, same second
	// among themselves) while the walk is paused between pages.
	const writers, perWriter = 4, 4
	var wg sync.WaitGroup
	var mu sync.Mutex
	var createErrs []error
	for writer := range writers {
		wg.Go(func() {
			for j := range perWriter {
				_, createErr := ts.Service.CreateMemo(userCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
					Content:    fmt.Sprintf("live-write-%d-%d", writer, j),
					Visibility: apipb.Visibility_PRIVATE,
				}})
				if createErr != nil {
					mu.Lock()
					createErrs = append(createErrs, createErr)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	require.Empty(t, createErrs)

	// One more write lands between pages.
	createCursorTestMemo(userCtx, t, ts, "live-write-between-pages", apipb.Visibility_PRIVATE, 0)

	for pageToken != "" {
		resp, listErr := ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{PageToken: pageToken})
		require.NoError(t, listErr)
		collected = append(collected, memoNamesToIDs(t, ts, resp.Memos)...)
		pageToken = resp.NextPageToken
	}

	require.Equal(t, wantBaseIDs, collected,
		"new writes must not insert themselves into the already-started cursor walk")
	require.Len(t, uniqueInt32IDs(collected), baseCount)

	// A fresh first page sees the expanded feed with the new writes on top.
	fresh, err := ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{PageSize: 100})
	require.NoError(t, err)
	require.Len(t, fresh.Memos, baseCount+writers*perWriter+1)
}

// TestListMemosCursorBoundToFilterAndOrder verifies the cursor binding: a token
// cannot be reused with a different filter or ordering, and tampered/garbage
// tokens are rejected with InvalidArgument.
func TestListMemosCursorBoundToFilterAndOrder(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	user, err := ts.CreateRegularUser(ctx, "cursor-filter-binding")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	const baseSec int64 = 1700000000
	for i := range 4 {
		createCursorTestMemo(userCtx, t, ts,
			fmt.Sprintf("alphamarker note %d", i), apipb.Visibility_PRIVATE, baseSec+int64(i))
	}
	for i := range 4 {
		createCursorTestMemo(userCtx, t, ts,
			fmt.Sprintf("betamarker note %d", i), apipb.Visibility_PRIVATE, baseSec+100+int64(i))
	}

	filter := `content.contains("alphamarker")`
	alpha, tokens := pageMemoList(userCtx, t, ts, &apipb.ListMemosRequest{
		PageSize: 2,
		Filter:   filter,
	})
	require.Len(t, alpha, 4)
	for _, memo := range alpha {
		require.Contains(t, memo.Content, "alphamarker")
	}
	require.Len(t, tokens, 1)
	cursorToken := tokens[0]
	require.True(t, strings.HasPrefix(cursorToken, testMemoCursorPrefix))

	// Same cursor presented under a different filter: explicit rejection.
	_, err = ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{
		PageToken: cursorToken,
		Filter:    `content.contains("betamarker")`,
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// Same cursor presented under a different ordering: explicit rejection.
	_, err = ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{
		PageToken: cursorToken,
		OrderBy:   "update_time desc",
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// Tampered signature/payload: explicit rejection.
	_, err = ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{
		PageToken: tamperCursorToken(cursorToken),
		Filter:    filter,
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// Garbage token: the legacy decoder rejects it too.
	_, err = ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{PageToken: "not-a-valid-page-token!!!"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// The untouched cursor still works for the bound context.
	resp, err := ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{PageToken: cursorToken, Filter: filter})
	require.NoError(t, err)
	require.Len(t, resp.Memos, 2)
}

// TestListMemosCursorBoundToAccessContext verifies that a cursor issued in one
// caller context is rejected when reused by another authenticated user or by
// an anonymous caller, and that cursor pages keep the read-scope boundary.
func TestListMemosCursorBoundToAccessContext(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	owner, err := ts.CreateRegularUser(ctx, "cursor-scope-owner")
	require.NoError(t, err)
	ownerCtx := ts.CreateUserContext(ctx, owner.ID)
	other, err := ts.CreateRegularUser(ctx, "cursor-scope-other")
	require.NoError(t, err)
	otherCtx := ts.CreateUserContext(ctx, other.ID)

	for i := range 3 {
		createCursorTestMemo(ownerCtx, t, ts,
			fmt.Sprintf("owner-secret-marker-%d", i), apipb.Visibility_PRIVATE, 1700000000+int64(i))
	}
	var ownerPublic []*apipb.Memo
	for i := range 3 {
		ownerPublic = append(ownerPublic, createCursorTestMemo(ownerCtx, t, ts,
			fmt.Sprintf("owner-public-feed-%d", i), apipb.Visibility_PUBLIC, 1700000100+int64(i)))
	}

	// Owner starts a paged default feed (6 memos visible to themselves).
	ownerFirst, err := ts.Service.ListMemos(ownerCtx, &apipb.ListMemosRequest{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, ownerFirst.Memos, 2)
	ownerToken := ownerFirst.NextPageToken
	require.NotEmpty(t, ownerToken)

	// Another authenticated user reusing the owner's cursor is rejected.
	_, err = ts.Service.ListMemos(otherCtx, &apipb.ListMemosRequest{PageToken: ownerToken})
	require.Equal(t, codes.InvalidArgument, status.Code(err), "cross-user cursor reuse must be rejected")

	// An anonymous caller reusing the authenticated owner's cursor is rejected
	// (the test instance allows anonymous public reads by default).
	_, err = ts.Service.ListMemos(ctx, &apipb.ListMemosRequest{PageToken: ownerToken})
	require.Equal(t, codes.InvalidArgument, status.Code(err), "anonymous reuse of a user cursor must be rejected")

	// The owner's own walk completes and sees all six memos.
	ownerRest, tokens := pageMemoList(ownerCtx, t, ts, &apipb.ListMemosRequest{PageToken: ownerToken})
	require.Len(t, ownerRest, 4)
	for _, token := range tokens {
		require.True(t, strings.HasPrefix(token, testMemoCursorPrefix))
	}

	// Anonymous starts its own cursor over the three public memos.
	anonFirst, err := ts.Service.ListMemos(ctx, &apipb.ListMemosRequest{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, anonFirst.Memos, 2)
	anonToken := anonFirst.NextPageToken
	require.NotEmpty(t, anonToken)

	// An authenticated user reusing the anonymous cursor is rejected.
	_, err = ts.Service.ListMemos(ownerCtx, &apipb.ListMemosRequest{PageToken: anonToken})
	require.Equal(t, codes.InvalidArgument, status.Code(err), "user reuse of an anonymous cursor must be rejected")

	anonRest, err := ts.Service.ListMemos(ctx, &apipb.ListMemosRequest{PageToken: anonToken})
	require.NoError(t, err)
	require.Len(t, anonRest.Memos, 1)

	// Data boundary: the other user's feed includes the owner's public memos but
	// never the owner's private markers, across the whole (unpaged) feed.
	otherFeed, err := ts.Service.ListMemos(otherCtx, &apipb.ListMemosRequest{PageSize: 100})
	require.NoError(t, err)
	combinedContent := ""
	publicSeen := 0
	for _, memo := range otherFeed.Memos {
		combinedContent += memo.Content + "\n"
		if memo.Visibility == apipb.Visibility_PUBLIC && strings.HasPrefix(memo.Content, "owner-public-feed-") {
			publicSeen++
		}
	}
	require.NotContains(t, combinedContent, "owner-secret-marker")
	require.Equal(t, len(ownerPublic), publicSeen)
}

// TestListMemosCursorDeleteBetweenPages verifies that deleting the anchor and
// other rows between pages does not repeat returned items or skip survivors.
func TestListMemosCursorDeleteBetweenPages(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	owner, err := ts.CreateRegularUser(ctx, "cursor-delete-pages")
	require.NoError(t, err)
	ownerCtx := ts.CreateUserContext(ctx, owner.ID)

	const count = 7
	baseSec := int64(1700000000)
	memoses := make([]*apipb.Memo, 0, count)
	for i := range count {
		memoses = append(memoses, createCursorTestMemo(ownerCtx, t, ts,
			fmt.Sprintf("delete-cursor-%d", i), apipb.Visibility_PRIVATE, baseSec+int64(i)))
	}

	// Page size 2 over 7 rows: page 1 is creation indices 6,5; the anchor is
	// memos[5] (the last returned row).
	first, err := ts.Service.ListMemos(ownerCtx, &apipb.ListMemosRequest{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, first.Memos, 2)
	collectedNames := []string{first.Memos[0].Name, first.Memos[1].Name}
	pageToken := first.NextPageToken
	require.NotEmpty(t, pageToken)
	require.Equal(t, memoses[6].Name, first.Memos[0].Name)
	require.Equal(t, memoses[5].Name, first.Memos[1].Name)

	// Delete the anchor itself and a row that would have appeared later.
	_, err = ts.Service.DeleteMemo(ownerCtx, &apipb.DeleteMemoRequest{Name: memoses[5].Name})
	require.NoError(t, err)
	_, err = ts.Service.DeleteMemo(ownerCtx, &apipb.DeleteMemoRequest{Name: memoses[2].Name})
	require.NoError(t, err)

	for pageToken != "" {
		resp, listErr := ts.Service.ListMemos(ownerCtx, &apipb.ListMemosRequest{PageToken: pageToken})
		require.NoError(t, listErr)
		for _, memo := range resp.Memos {
			collectedNames = append(collectedNames, memo.Name)
		}
		pageToken = resp.NextPageToken
	}

	wantNames := []string{
		memoses[6].Name, memoses[5].Name, // page 1 (anchor deleted afterwards)
		memoses[4].Name, memoses[3].Name, // page 2
		memoses[1].Name, memoses[0].Name, // page 3 (index 2 deleted)
	}
	require.Equal(t, wantNames, collectedNames)
	seenNames := make(map[string]struct{}, len(collectedNames))
	for _, name := range collectedNames {
		_, repeated := seenNames[name]
		require.False(t, repeated, "a deleted anchor must not cause an old item to repeat")
		seenNames[name] = struct{}{}
	}
}

// TestListMemosArchivedCursorPaging verifies stable cursors work for the
// archived collection (scoped to the caller) and that a cursor bound to the
// ARCHIVED state is rejected when reused on the NORMAL feed.
func TestListMemosArchivedCursorPaging(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	user, err := ts.CreateRegularUser(ctx, "cursor-archived")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	const count = 5
	const baseSec int64 = 1700000000
	created := make([]*apipb.Memo, 0, count)
	for i := range count {
		created = append(created, createCursorTestMemo(userCtx, t, ts,
			fmt.Sprintf("archived-cursor-%d", i), apipb.Visibility_PRIVATE, baseSec+int64(i)))
	}
	// Archive the three newest memos (creation indices 4, 3, 2).
	for _, idx := range []int{4, 3, 2} {
		_, updateErr := ts.Service.UpdateMemo(userCtx, &apipb.UpdateMemoRequest{
			Memo:       &apipb.Memo{Name: created[idx].Name, State: apipb.State_ARCHIVED},
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"state"}},
		})
		require.NoError(t, updateErr)
	}

	archivedMemos, tokens := pageMemoList(userCtx, t, ts, &apipb.ListMemosRequest{
		PageSize: 2,
		State:    apipb.State_ARCHIVED,
	})
	require.Len(t, archivedMemos, 3)
	wantArchivedIDs := []int32{
		parseMemoIDFromNameForTest(t, ts, created[4].Name),
		parseMemoIDFromNameForTest(t, ts, created[3].Name),
		parseMemoIDFromNameForTest(t, ts, created[2].Name),
	}
	require.Equal(t, wantArchivedIDs, memoNamesToIDs(t, ts, archivedMemos))
	require.NotEmpty(t, tokens)
	for _, token := range tokens {
		require.True(t, strings.HasPrefix(token, testMemoCursorPrefix))
	}

	// Reusing an ARCHIVED cursor on the NORMAL feed breaks the state binding.
	_, err = ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{
		PageToken: tokens[0],
		State:     apipb.State_NORMAL,
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// The normal feed still lists only the two non-archived memos.
	normal, err := ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{PageSize: 50})
	require.NoError(t, err)
	require.ElementsMatch(t,
		[]int32{
			parseMemoIDFromNameForTest(t, ts, created[1].Name),
			parseMemoIDFromNameForTest(t, ts, created[0].Name),
		},
		memoNamesToIDs(t, ts, normal.Memos))
}

// TestListMemosNonDefaultSortKeepsOffsetToken verifies that orderings other
// than the default create-time desc keep the legacy offset PageToken format
// and still page through the full ordered result.
func TestListMemosNonDefaultSortKeepsOffsetToken(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	user, err := ts.CreateRegularUser(ctx, "cursor-legacy-sort")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	const count = 5
	baseSec := int64(1700000000)
	created := make([]*apipb.Memo, 0, count)
	for i := range count {
		memo := &apipb.Memo{
			Content:    fmt.Sprintf("update-sort-%d", i),
			Visibility: apipb.Visibility_PRIVATE,
			CreateTime: &timestamppb.Timestamp{Seconds: baseSec + int64(i)*100},
			UpdateTime: &timestamppb.Timestamp{Seconds: baseSec + int64(i)*100 + 50},
		}
		createdMemo, createErr := ts.Service.CreateMemo(userCtx, &apipb.CreateMemoRequest{Memo: memo})
		require.NoError(t, createErr)
		created = append(created, createdMemo)
	}

	// update_time desc is a non-default ordering and must keep offset tokens.
	memos, tokens := pageMemoList(userCtx, t, ts, &apipb.ListMemosRequest{
		PageSize: 2,
		OrderBy:  "update_time desc",
	})
	require.Len(t, memos, count)
	require.NotEmpty(t, tokens)
	for _, token := range tokens {
		require.False(t, strings.HasPrefix(token, testMemoCursorPrefix),
			"non-default orderings must keep issuing legacy offset tokens")
		raw, decodeErr := base64.StdEncoding.DecodeString(token)
		require.NoError(t, decodeErr)
		var pageToken apipb.PageToken
		require.NoError(t, proto.Unmarshal(raw, &pageToken))
		require.Greater(t, pageToken.Offset, int32(0), "legacy token carries the advancing offset")
	}
	// Update times increase with creation index, so desc order is reverse creation.
	wantUpdateOrder := make([]int32, 0, count)
	for i := count - 1; i >= 0; i-- {
		wantUpdateOrder = append(wantUpdateOrder, parseMemoIDFromNameForTest(t, ts, created[i].Name))
	}
	require.Equal(t, wantUpdateOrder, memoNamesToIDs(t, ts, memos))

	// create_time asc likewise stays on the legacy offset path.
	ascMemos, ascTokens := pageMemoList(userCtx, t, ts, &apipb.ListMemosRequest{
		PageSize: 2,
		OrderBy:  "create_time asc",
	})
	require.Len(t, ascMemos, count)
	require.NotEmpty(t, ascTokens)
	for _, token := range ascTokens {
		require.False(t, strings.HasPrefix(token, testMemoCursorPrefix))
	}
	wantAscOrder := make([]int32, 0, count)
	for i := range count {
		wantAscOrder = append(wantAscOrder, parseMemoIDFromNameForTest(t, ts, created[i].Name))
	}
	require.Equal(t, wantAscOrder, memoNamesToIDs(t, ts, ascMemos))
}
