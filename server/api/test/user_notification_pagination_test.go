package test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// notificationFixture pins a notification set so ordering and pagination are
// deterministic. Memos are created through the service so the notification
// payloads point at real, readable memos.
type notificationFixture struct {
	ts      *TestService
	owner   *store.User
	sender  *store.User
	memoIDs []int32
}

func newNotificationFixture(t *testing.T) *notificationFixture {
	t.Helper()
	ctx := context.Background()
	ts := NewTestService(t)
	owner, err := ts.CreateRegularUser(ctx, "pagination-owner")
	require.NoError(t, err)
	sender, err := ts.CreateRegularUser(ctx, "pagination-sender")
	require.NoError(t, err)
	ownerCtx := ts.CreateUserContext(ctx, owner.ID)

	fixture := &notificationFixture{ts: ts, owner: owner, sender: sender}
	for i := range 6 {
		memo, err := ts.Service.CreateMemo(ownerCtx, &apipb.CreateMemoRequest{
			Memo: &apipb.Memo{
				Content:    fmt.Sprintf("fixture memo %d", i),
				Visibility: apipb.Visibility_PUBLIC,
			},
		})
		require.NoError(t, err)
		stored, err := ts.Store.GetMemo(ctx, &store.FindMemo{UID: new(strings.TrimPrefix(memo.Name, "memos/"))})
		require.NoError(t, err)
		require.NotNil(t, stored)
		fixture.memoIDs = append(fixture.memoIDs, stored.ID)
	}
	return fixture
}

func (f *notificationFixture) close() {
	f.ts.Cleanup()
}

func (f *notificationFixture) name(inboxID int32) string {
	return fmt.Sprintf("users/%s/notifications/%d", f.owner.Username, inboxID)
}

// createComment inserts a MEMO_COMMENT inbox at a pinned timestamp.
func (f *notificationFixture) createComment(t *testing.T, createdTs int64, status store.InboxStatus, memoIndex, relatedIndex int) *store.Inbox {
	t.Helper()
	inbox, err := f.ts.Store.CreateInbox(context.Background(), &store.Inbox{
		SenderID:   f.sender.ID,
		ReceiverID: f.owner.ID,
		Status:     status,
		CreatedTs:  createdTs,
		Message: &storepb.InboxMessage{
			Type: storepb.InboxMessage_MEMO_COMMENT,
			Payload: &storepb.InboxMessage_MemoComment{
				MemoComment: &storepb.InboxMessage_MemoCommentPayload{
					MemoId:        f.memoIDs[memoIndex],
					RelatedMemoId: f.memoIDs[relatedIndex],
				},
			},
		},
	})
	require.NoError(t, err)
	return inbox
}

func (f *notificationFixture) createMention(t *testing.T, createdTs int64, status store.InboxStatus, memoIndex int) *store.Inbox {
	t.Helper()
	inbox, err := f.ts.Store.CreateInbox(context.Background(), &store.Inbox{
		SenderID:   f.sender.ID,
		ReceiverID: f.owner.ID,
		Status:     status,
		CreatedTs:  createdTs,
		Message: &storepb.InboxMessage{
			Type: storepb.InboxMessage_MEMO_MENTION,
			Payload: &storepb.InboxMessage_MemoMention{
				MemoMention: &storepb.InboxMessage_MemoMentionPayload{MemoId: f.memoIDs[memoIndex]},
			},
		},
	})
	require.NoError(t, err)
	return inbox
}

// createOrphanComment inserts a notification whose memo does not exist, so it
// can never be converted to a UserNotification.
func (f *notificationFixture) createOrphanComment(t *testing.T, createdTs int64) *store.Inbox {
	t.Helper()
	inbox, err := f.ts.Store.CreateInbox(context.Background(), &store.Inbox{
		SenderID:   f.sender.ID,
		ReceiverID: f.owner.ID,
		Status:     store.UNREAD,
		CreatedTs:  createdTs,
		Message: &storepb.InboxMessage{
			Type: storepb.InboxMessage_MEMO_COMMENT,
			Payload: &storepb.InboxMessage_MemoComment{
				MemoComment: &storepb.InboxMessage_MemoCommentPayload{MemoId: 999999, RelatedMemoId: 999998},
			},
		},
	})
	require.NoError(t, err)
	return inbox
}

func (f *notificationFixture) list(t *testing.T, request *apipb.ListUserNotificationsRequest) *apipb.ListUserNotificationsResponse {
	t.Helper()
	if request.Parent == "" {
		request.Parent = "users/" + f.owner.Username
	}
	response, err := f.ts.Service.ListUserNotifications(f.ts.CreateUserContext(context.Background(), f.owner.ID), request)
	require.NoError(t, err)
	return response
}

// collectAll walks every page and returns the notification names in order.
func (f *notificationFixture) collectAll(t *testing.T, pageSize int32, filter string) []string {
	t.Helper()
	var names []string
	token := ""
	for page := 0; ; page++ {
		require.Less(t, page, 100, "pagination did not terminate")
		response := f.list(t, &apipb.ListUserNotificationsRequest{PageSize: pageSize, PageToken: token, Filter: filter})
		for _, notification := range response.Notifications {
			names = append(names, notification.Name)
		}
		if response.NextPageToken == "" {
			return names
		}
		token = response.NextPageToken
	}
}

func TestListUserNotificationsPaginatesInStableOrder(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	// Give the first two rows the same timestamp so the id tiebreaker is what
	// keeps the order total.
	first := fixture.createComment(t, 300, store.UNREAD, 0, 1)
	second := fixture.createMention(t, 300, store.UNREAD, 2)
	third := fixture.createComment(t, 200, store.ARCHIVED, 3, 4)
	fourth := fixture.createMention(t, 100, store.UNREAD, 5)

	want := []string{
		fixture.name(second.ID),
		fixture.name(first.ID),
		fixture.name(third.ID),
		fixture.name(fourth.ID),
	}

	for _, pageSize := range []int32{1, 2, 3, 4, 10} {
		got := fixture.collectAll(t, pageSize, "")
		require.Equal(t, want, got, "page size %d", pageSize)
	}
}

func TestListUserNotificationsLegacyCallReturnsEverything(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	for i := range 5 {
		if i%2 == 0 {
			fixture.createComment(t, int64(100+i), store.UNREAD, i, (i+1)%6)
		} else {
			fixture.createMention(t, int64(100+i), store.ARCHIVED, i)
		}
	}

	response := fixture.list(t, &apipb.ListUserNotificationsRequest{})
	require.Len(t, response.Notifications, 5)
	require.Empty(t, response.NextPageToken)
}

func TestListUserNotificationsFiltersByStatusAndType(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	unreadComment := fixture.createComment(t, 500, store.UNREAD, 0, 1)
	archivedComment := fixture.createComment(t, 400, store.ARCHIVED, 2, 3)
	unreadMention := fixture.createMention(t, 300, store.UNREAD, 4)
	archivedMention := fixture.createMention(t, 200, store.ARCHIVED, 5)

	unread := fixture.list(t, &apipb.ListUserNotificationsRequest{Filter: `status == "UNREAD"`})
	require.Equal(t, []string{fixture.name(unreadComment.ID), fixture.name(unreadMention.ID)}, notificationNames(unread.Notifications))

	archived := fixture.list(t, &apipb.ListUserNotificationsRequest{Filter: `status == "ARCHIVED"`})
	require.Equal(t, []string{fixture.name(archivedComment.ID), fixture.name(archivedMention.ID)}, notificationNames(archived.Notifications))

	comments := fixture.list(t, &apipb.ListUserNotificationsRequest{Filter: `type == "MEMO_COMMENT"`})
	require.Equal(t, []string{fixture.name(unreadComment.ID), fixture.name(archivedComment.ID)}, notificationNames(comments.Notifications))
	for _, notification := range comments.Notifications {
		require.Equal(t, apipb.UserNotification_MEMO_COMMENT, notification.Type)
	}

	archivedMentions := fixture.list(t, &apipb.ListUserNotificationsRequest{
		Filter: `status == "ARCHIVED" && type == "MEMO_MENTION"`,
	})
	require.Equal(t, []string{fixture.name(archivedMention.ID)}, notificationNames(archivedMentions.Notifications))
	require.Equal(t, apipb.UserNotification_MEMO_MENTION, archivedMentions.Notifications[0].Type)
}

func notificationNames(notifications []*apipb.UserNotification) []string {
	names := make([]string, 0, len(notifications))
	for _, notification := range notifications {
		names = append(names, notification.Name)
	}
	return names
}

func TestListUserNotificationPageOnlyCountsConvertibleNotifications(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	// A notification whose memo was never created cannot be converted and must
	// not consume a page slot.
	fixture.createOrphanComment(t, 900)
	first := fixture.createComment(t, 800, store.UNREAD, 0, 1)
	second := fixture.createComment(t, 700, store.UNREAD, 2, 3)
	third := fixture.createComment(t, 600, store.UNREAD, 4, 5)

	response := fixture.list(t, &apipb.ListUserNotificationsRequest{PageSize: 2})
	require.Equal(t, []string{fixture.name(first.ID), fixture.name(second.ID)}, notificationNames(response.Notifications),
		"the missing memo row is skipped, so two real notifications fit")
	require.NotEmpty(t, response.NextPageToken, "a third convertible notification remains")

	next := fixture.list(t, &apipb.ListUserNotificationsRequest{PageToken: response.NextPageToken})
	require.Equal(t, []string{fixture.name(third.ID)}, notificationNames(next.Notifications))
	require.Empty(t, next.NextPageToken)
}

func TestListUserNotificationSkippedRowsDoNotRepeatAcrossPages(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	// Interleave orphaned rows with convertible ones so every page boundary is
	// crossed by a row the service must skip.
	fixture.createOrphanComment(t, 900)
	first := fixture.createComment(t, 800, store.UNREAD, 0, 1)
	second := fixture.createComment(t, 700, store.UNREAD, 2, 3)
	fixture.createOrphanComment(t, 650)
	third := fixture.createComment(t, 600, store.UNREAD, 4, 5)
	fixture.createOrphanComment(t, 500)
	fourth := fixture.createComment(t, 400, store.UNREAD, 0, 2)

	for _, pageSize := range []int32{1, 2, 3} {
		require.Equal(t,
			[]string{fixture.name(first.ID), fixture.name(second.ID), fixture.name(third.ID), fixture.name(fourth.ID)},
			fixture.collectAll(t, pageSize, ""),
			"page size %d", pageSize,
		)
	}
}

func TestListUserNotificationExactPageHasNoNextToken(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	fixture.createComment(t, 200, store.UNREAD, 0, 1)
	fixture.createComment(t, 100, store.UNREAD, 2, 3)

	response := fixture.list(t, &apipb.ListUserNotificationsRequest{PageSize: 2})
	require.Len(t, response.Notifications, 2)
	require.Empty(t, response.NextPageToken, "an exact full page that is also the last page must not advertise a next page")
}

func TestListUserNotificationsRejectsInvalidFilter(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	for _, filter := range []string{`status == `, `unknown_field == "x"`, `status == 1`} {
		_, err := fixture.ts.Service.ListUserNotifications(
			fixture.ts.CreateUserContext(context.Background(), fixture.owner.ID),
			&apipb.ListUserNotificationsRequest{Parent: "users/" + fixture.owner.Username, Filter: filter},
		)
		require.Equal(t, codes.InvalidArgument, status.Code(err), filter)
	}
}

func TestListUserNotificationsRejectsDamagedAndCrossUserTokens(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	for i := range 3 {
		fixture.createComment(t, int64(300-i*100), store.UNREAD, i, i+1)
	}

	first := fixture.list(t, &apipb.ListUserNotificationsRequest{PageSize: 1})
	require.NotEmpty(t, first.NextPageToken)

	ownerCtx := fixture.ts.CreateUserContext(context.Background(), fixture.owner.ID)
	for _, token := range []string{"not-base64!", "aGVsbG8="} {
		_, err := fixture.ts.Service.ListUserNotifications(ownerCtx, &apipb.ListUserNotificationsRequest{
			Parent:    "users/" + fixture.owner.Username,
			PageToken: token,
		})
		require.Equal(t, codes.InvalidArgument, status.Code(err), token)
	}

	// A token issued under one filter is not valid under another.
	_, err := fixture.ts.Service.ListUserNotifications(ownerCtx, &apipb.ListUserNotificationsRequest{
		Parent:    "users/" + fixture.owner.Username,
		PageToken: first.NextPageToken,
		Filter:    `status == "ARCHIVED"`,
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// A token issued to one user cannot be replayed by another.
	other, err := fixture.ts.CreateRegularUser(context.Background(), "pagination-other")
	require.NoError(t, err)
	_, err = fixture.ts.Service.ListUserNotifications(
		fixture.ts.CreateUserContext(context.Background(), other.ID),
		&apipb.ListUserNotificationsRequest{Parent: "users/" + other.Username, PageToken: first.NextPageToken},
	)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestListUserNotificationsRequiresTheOwner(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()
	fixture.createComment(t, 100, store.UNREAD, 0, 1)

	intruder, err := fixture.ts.CreateRegularUser(context.Background(), "pagination-intruder")
	require.NoError(t, err)

	_, err = fixture.ts.Service.ListUserNotifications(
		fixture.ts.CreateUserContext(context.Background(), intruder.ID),
		&apipb.ListUserNotificationsRequest{Parent: "users/" + fixture.owner.Username},
	)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestListUserNotificationsOmitsDeletedMemoSubject(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	first := fixture.createComment(t, 400, store.UNREAD, 0, 1)
	// Deleting a memo leaves the inbox row behind; conversion must skip it.
	fixture.createComment(t, 300, store.UNREAD, 2, 3)
	require.NoError(t, fixture.ts.Store.DeleteMemo(context.Background(), &store.DeleteMemo{ID: fixture.memoIDs[2]}))
	survivor := fixture.createComment(t, 200, store.UNREAD, 4, 5)

	response := fixture.list(t, &apipb.ListUserNotificationsRequest{PageSize: 2})
	require.Equal(t, []string{fixture.name(first.ID), fixture.name(survivor.ID)}, notificationNames(response.Notifications))
	require.Empty(t, response.NextPageToken)
}

func TestListUserNotificationPageBoundaryOnSkippedRows(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	// Layout, newest first: orphan, A, orphan, B. A page of one returns A and
	// must resume below the orphan that follows it, so B is next and neither
	// the orphan nor A resurfaces.
	fixture.createOrphanComment(t, 500)
	first := fixture.createComment(t, 400, store.UNREAD, 0, 1)
	fixture.createOrphanComment(t, 300)
	second := fixture.createComment(t, 200, store.UNREAD, 2, 3)

	page1 := fixture.list(t, &apipb.ListUserNotificationsRequest{PageSize: 1})
	require.Equal(t, []string{fixture.name(first.ID)}, notificationNames(page1.Notifications))
	require.NotEmpty(t, page1.NextPageToken)

	page2 := fixture.list(t, &apipb.ListUserNotificationsRequest{PageToken: page1.NextPageToken})
	require.Equal(t, []string{fixture.name(second.ID)}, notificationNames(page2.Notifications))
	require.Empty(t, page2.NextPageToken)
}

func TestListUserNotificationsRejectsNegativePageSize(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	_, err := fixture.ts.Service.ListUserNotifications(
		fixture.ts.CreateUserContext(context.Background(), fixture.owner.ID),
		&apipb.ListUserNotificationsRequest{Parent: "users/" + fixture.owner.Username, PageSize: -1},
	)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestListUserNotificationsFilterWithNoMatchesEndsCleanly(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	for i := range 3 {
		fixture.createComment(t, int64(300-i*100), store.UNREAD, i, i+1)
	}

	page := fixture.list(t, &apipb.ListUserNotificationsRequest{PageSize: 2, Filter: `status == "ARCHIVED"`})
	require.Empty(t, page.Notifications)
	require.Empty(t, page.NextPageToken)
}

func TestListUserNotificationsFilteredPaginationSkipsUnmatchedRows(t *testing.T) {
	fixture := newNotificationFixture(t)
	defer fixture.close()

	// Alternate statuses so the filtered listing crosses many raw rows.
	var want []string
	for i := range 6 {
		status := store.UNREAD
		if i%2 == 1 {
			status = store.ARCHIVED
		}
		inbox := fixture.createComment(t, int64(600-i*100), status, i, (i+1)%6)
		if status == store.ARCHIVED {
			want = append(want, fixture.name(inbox.ID))
		}
	}

	for _, pageSize := range []int32{1, 2, 3, 10} {
		require.Equal(t, want, fixture.collectAll(t, pageSize, `status == "ARCHIVED"`), "page size %d", pageSize)
	}
}
