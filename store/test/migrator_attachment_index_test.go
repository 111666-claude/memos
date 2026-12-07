package test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

func attachmentLookupIndex(driver string) string {
	if driver == "postgres" {
		return "idx_attachment_memo_id"
	}
	return "idx_attachment_memo_id_type"
}

// dropCommentModerationColumnsForReplay removes the columns introduced by the
// 26.12 comment-moderation migration. These upgrade tests build the database
// from the current LATEST.sql (which already contains the columns) and then
// rewind the schema marker to replay incremental migrations; dropping the
// columns lets the 26.12 ALTER scripts replay exactly as they would on a real
// 26.11.1 database.
func dropCommentModerationColumnsForReplay(ctx context.Context, t *testing.T, ts *store.Store, driver string) {
	t.Helper()
	columns := []string{"comment_moderation_enabled", "comment_review_status", "comment_review_version"}
	switch driver {
	case "sqlite":
		for _, column := range columns {
			_, err := ts.GetDriver().GetDB().ExecContext(ctx, "ALTER TABLE memo DROP COLUMN "+column)
			require.NoError(t, err)
		}
	case "mysql", "postgres":
		statements := make([]string, 0, len(columns))
		for _, column := range columns {
			statements = append(statements, "DROP COLUMN "+column)
		}
		_, err := ts.GetDriver().GetDB().ExecContext(ctx, "ALTER TABLE memo "+strings.Join(statements, ", "))
		require.NoError(t, err)
	default:
		t.Fatalf("unsupported driver: %s", driver)
	}
}

// TestMigrationAttachmentIndex preserves attachment data through the index upgrade and a restart.
func TestMigrationAttachmentIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	t.Cleanup(func() { require.NoError(t, ts.Close()) })
	driver := getDriverFromEnv()
	user, err := createTestingHostUser(ctx, ts)
	require.NoError(t, err)
	memo, err := ts.CreateMemo(ctx, &store.Memo{UID: "index-upgrade", CreatorID: user.ID, Content: "preserved", Visibility: store.Private})
	require.NoError(t, err)
	attachment, err := ts.CreateAttachment(ctx, &store.Attachment{
		UID: "index-attachment", CreatorID: user.ID, MemoID: &memo.ID,
		Type: "image/png", Blob: []byte("preserved blob"), Size: 14, StorageType: storepb.AttachmentStorageType_ATTACHMENT_STORAGE_TYPE_UNSPECIFIED,
	})
	require.NoError(t, err)

	query := "DROP INDEX " + attachmentLookupIndex(driver)
	if driver == "mysql" {
		query += " ON attachment"
	}
	_, err = ts.GetDriver().GetDB().ExecContext(ctx, query)
	require.NoError(t, err)
	dropCommentModerationColumnsForReplay(ctx, t, ts, driver)
	setSchemaVersion(ctx, t, ts, "26.10.1")
	require.NoError(t, ts.Migrate(ctx))
	requireLookupIndexes(ctx, t, ts, driver)
	require.NoError(t, ts.Migrate(ctx), "a completed upgrade can restart")
	setting, err := ts.GetUncachedInstanceSetting(ctx, &store.FindInstanceSetting{Name: "BASIC"})
	require.NoError(t, err)
	require.Equal(t, "26.12.1", setting.GetBasicSetting().SchemaVersion)
	stored, err := ts.GetAttachment(ctx, &store.FindAttachment{ID: &attachment.ID, GetBlob: true})
	require.NoError(t, err)
	require.Equal(t, []byte("preserved blob"), stored.Blob)
	require.Equal(t, attachment.MemoID, stored.MemoID)
}

// TestMigrationAttachmentLongType preserves PostgreSQL's unbounded MIME field
// on both fresh installations and upgrades, without a B-tree entry-size failure.
func TestMigrationAttachmentLongType(t *testing.T) {
	if getDriverFromEnv() != "postgres" {
		t.Skip("PostgreSQL stores the attachment type as unbounded text")
	}
	var mime strings.Builder
	mime.WriteString("application/")
	for i := range 256 {
		fmt.Fprintf(&mime, "%x", sha256.Sum256([]byte(fmt.Sprint(i))))
	}
	for _, upgrade := range []bool{false, true} {
		t.Run(fmt.Sprintf("upgrade=%t", upgrade), func(t *testing.T) {
			ctx := context.Background()
			ts := NewTestingStore(ctx, t)
			t.Cleanup(func() { require.NoError(t, ts.Close()) })
			user, err := createTestingHostUser(ctx, ts)
			require.NoError(t, err)
			if upgrade {
				_, err := ts.GetDriver().GetDB().ExecContext(ctx, "DROP INDEX "+attachmentLookupIndex("postgres"))
				require.NoError(t, err)
				dropCommentModerationColumnsForReplay(ctx, t, ts, "postgres")
				setSchemaVersion(ctx, t, ts, "26.10.1")
			}
			attachment, err := ts.CreateAttachment(ctx, &store.Attachment{UID: "long-type", CreatorID: user.ID, Type: mime.String()})
			require.NoError(t, err)
			require.NoError(t, ts.Migrate(ctx))
			requireLookupIndexes(ctx, t, ts, "postgres")
			stored, err := ts.GetAttachment(ctx, &store.FindAttachment{ID: &attachment.ID})
			require.NoError(t, err)
			require.Equal(t, mime.String(), stored.Type)
		})
	}
}
