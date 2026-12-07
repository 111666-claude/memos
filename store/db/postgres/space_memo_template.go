package postgres

import (
	"context"
	"database/sql"
	stderrors "errors"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/pkg/errors"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// CreateSpaceMemoTemplate inserts version 1 of a Space's memo template. It
// fails when the Space already has a template.
func (d *DB) CreateSpaceMemoTemplate(ctx context.Context, create *store.SpaceMemoTemplate) (*store.SpaceMemoTemplate, error) {
	payload, err := marshalSpaceMemoTemplatePayload(create.Payload)
	if err != nil {
		return nil, err
	}

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to begin memo template create transaction")
	}
	defer func() { _ = tx.Rollback() }()

	var existing int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(1) FROM space_memo_template WHERE space_id = $1", create.SpaceID).Scan(&existing); err != nil {
		return nil, errors.Wrap(err, "failed to check existing memo template")
	}
	if existing > 0 {
		return nil, store.ErrMemoTemplateAlreadyExists
	}

	create.Version = 1
	if err := tx.QueryRowContext(
		ctx,
		"INSERT INTO space_memo_template (space_id, uid, version, payload) VALUES ($1, $2, $3, $4) RETURNING id, created_ts, updated_ts",
		create.SpaceID, create.UID, create.Version, payload,
	).Scan(&create.ID, &create.CreatedTs, &create.UpdatedTs); err != nil {
		if isPostgresUniqueViolation(err) {
			return nil, store.ErrMemoTemplateAlreadyExists
		}
		return nil, errors.Wrap(err, "failed to create memo template")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit memo template creation")
	}
	return create, nil
}

// AddSpaceMemoTemplateVersion appends a version only while the template's
// current version still equals expectedVersion.
func (d *DB) AddSpaceMemoTemplateVersion(ctx context.Context, create *store.SpaceMemoTemplate, expectedVersion int64) (*store.SpaceMemoTemplate, error) {
	payload, err := marshalSpaceMemoTemplatePayload(create.Payload)
	if err != nil {
		return nil, err
	}

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to begin memo template version transaction")
	}
	defer func() { _ = tx.Rollback() }()

	var templateUID string
	var currentVersion int64
	err = tx.QueryRowContext(
		ctx,
		"SELECT uid, version FROM space_memo_template WHERE space_id = $1 ORDER BY version DESC LIMIT 1",
		create.SpaceID,
	).Scan(&templateUID, &currentVersion)
	if stderrors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrMemoTemplateNotFound
	} else if err != nil {
		return nil, errors.Wrap(err, "failed to read current memo template version")
	}
	if currentVersion != expectedVersion {
		return nil, store.ErrMemoTemplateVersionConflict
	}

	create.UID = templateUID
	create.Version = expectedVersion + 1
	if err := tx.QueryRowContext(
		ctx,
		"INSERT INTO space_memo_template (space_id, uid, version, payload) VALUES ($1, $2, $3, $4) RETURNING id, created_ts, updated_ts",
		create.SpaceID, create.UID, create.Version, payload,
	).Scan(&create.ID, &create.CreatedTs, &create.UpdatedTs); err != nil {
		if isPostgresUniqueViolation(err) {
			return nil, store.ErrMemoTemplateVersionConflict
		}
		return nil, errors.Wrap(err, "failed to add memo template version")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit memo template version")
	}
	return create, nil
}

// ListSpaceMemoTemplates returns every template version of a Space, newest
// first.
func (d *DB) ListSpaceMemoTemplates(ctx context.Context, find *store.FindSpaceMemoTemplate) ([]*store.SpaceMemoTemplate, error) {
	where, args := buildSpaceMemoTemplateWhere(find)
	rows, err := d.db.QueryContext(ctx, `
		SELECT
			id,
			space_id,
			uid,
			version,
			payload,
			created_ts,
			updated_ts
		FROM space_memo_template
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY version DESC, id DESC`,
		args...,
	)
	if err != nil {
		return nil, errors.Wrap(err, "failed to list memo templates")
	}
	defer rows.Close()

	list := []*store.SpaceMemoTemplate{}
	for rows.Next() {
		template, err := scanSpaceMemoTemplate(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, template)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "failed to iterate memo templates")
	}
	return list, nil
}

// GetSpaceMemoTemplate returns one template version, or nil when none matches.
func (d *DB) GetSpaceMemoTemplate(ctx context.Context, find *store.FindSpaceMemoTemplate) (*store.SpaceMemoTemplate, error) {
	where, args := buildSpaceMemoTemplateWhere(find)
	order := "ORDER BY version DESC LIMIT 1"
	if find.Version != nil {
		order = "LIMIT 1"
	}
	template, err := scanSpaceMemoTemplate(d.db.QueryRowContext(ctx, `
		SELECT
			id,
			space_id,
			uid,
			version,
			payload,
			created_ts,
			updated_ts
		FROM space_memo_template
		WHERE `+strings.Join(where, " AND ")+`
		`+order,
		args...,
	))
	if stderrors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return template, nil
}

type spaceMemoTemplateRowScanner interface {
	Scan(dest ...any) error
}

func scanSpaceMemoTemplate(scanner spaceMemoTemplateRowScanner) (*store.SpaceMemoTemplate, error) {
	template := &store.SpaceMemoTemplate{Payload: &storepb.SpaceMemoTemplatePayload{}}
	var payloadBytes []byte
	if err := scanner.Scan(
		&template.ID,
		&template.SpaceID,
		&template.UID,
		&template.Version,
		&payloadBytes,
		&template.CreatedTs,
		&template.UpdatedTs,
	); err != nil {
		return nil, err
	}
	if err := protojsonUnmarshaler.Unmarshal(payloadBytes, template.Payload); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal memo template payload")
	}
	return template, nil
}

func buildSpaceMemoTemplateWhere(find *store.FindSpaceMemoTemplate) ([]string, []any) {
	where, args := []string{"1 = 1"}, []any{}
	if find.SpaceID != nil {
		where = append(where, "space_id = "+placeholder(len(args)+1))
		args = append(args, *find.SpaceID)
	}
	if find.UID != nil {
		where = append(where, "uid = "+placeholder(len(args)+1))
		args = append(args, *find.UID)
	}
	if find.Version != nil {
		where = append(where, "version = "+placeholder(len(args)+1))
		args = append(args, *find.Version)
	}
	return where, args
}

func marshalSpaceMemoTemplatePayload(payload *storepb.SpaceMemoTemplatePayload) (string, error) {
	data, err := protojson.Marshal(payload)
	if err != nil {
		return "", errors.Wrap(err, "failed to marshal memo template payload")
	}
	return string(data), nil
}
