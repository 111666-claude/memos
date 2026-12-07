package store

import (
	"context"

	"github.com/pkg/errors"

	"github.com/usememos/memos/internal/identifier"
	storepb "github.com/usememos/memos/proto/gen/store"
)

// ErrMemoTemplateNotFound indicates that a Space has no memo template or that
// the requested template version does not exist.
var ErrMemoTemplateNotFound = errors.New("memo template not found")

// ErrMemoTemplateVersionConflict indicates that an optimistic template update
// named a version that is no longer the current one.
var ErrMemoTemplateVersionConflict = errors.New("memo template version conflict")

// ErrMemoTemplateAlreadyExists indicates that a Space already has a memo
// template.
var ErrMemoTemplateAlreadyExists = errors.New("memo template already exists")

// SpaceMemoTemplate is one immutable version row of a Space's memo template.
type SpaceMemoTemplate struct {
	ID        int32
	SpaceID   int32
	UID       string
	Version   int64
	Payload   *storepb.SpaceMemoTemplatePayload
	CreatedTs int64
	UpdatedTs int64
}

// FindSpaceMemoTemplate filters template lookups. When Version is nil the
// current (highest-version) row is selected; otherwise the exact version is.
type FindSpaceMemoTemplate struct {
	SpaceID *int32
	UID     *string
	Version *int64
}

// CreateSpaceMemoTemplate inserts version 1 of a Space's memo template.
func (s *Store) CreateSpaceMemoTemplate(ctx context.Context, create *SpaceMemoTemplate) (*SpaceMemoTemplate, error) {
	if create == nil {
		return nil, errors.New("memo template is required")
	}
	if create.SpaceID <= 0 {
		return nil, errors.New("memo template requires a space")
	}
	if !identifier.UIDMatcher.MatchString(create.UID) {
		return nil, errors.New("invalid memo template uid")
	}
	if create.Payload == nil {
		return nil, errors.New("memo template payload is required")
	}
	return s.driver.CreateSpaceMemoTemplate(ctx, create)
}

// AddSpaceMemoTemplateVersion appends the next template version inside a
// transaction, failing with ErrMemoTemplateVersionConflict when the template
// advanced past expectedVersion concurrently.
func (s *Store) AddSpaceMemoTemplateVersion(ctx context.Context, create *SpaceMemoTemplate, expectedVersion int64) (*SpaceMemoTemplate, error) {
	if create == nil {
		return nil, errors.New("memo template is required")
	}
	if create.SpaceID <= 0 {
		return nil, errors.New("memo template requires a space")
	}
	// The UID is inherited from the current version row by the driver, so an
	// append call may leave it empty.
	if create.UID != "" && !identifier.UIDMatcher.MatchString(create.UID) {
		return nil, errors.New("invalid memo template uid")
	}
	if create.Payload == nil {
		return nil, errors.New("memo template payload is required")
	}
	if expectedVersion <= 0 {
		return nil, errors.New("expected version must be positive")
	}
	return s.driver.AddSpaceMemoTemplateVersion(ctx, create, expectedVersion)
}

// ListSpaceMemoTemplates returns every version of a Space's template, newest
// first. It returns an empty slice when the Space has no template.
func (s *Store) ListSpaceMemoTemplates(ctx context.Context, find *FindSpaceMemoTemplate) ([]*SpaceMemoTemplate, error) {
	if find == nil || find.SpaceID == nil || *find.SpaceID <= 0 {
		return nil, errors.New("memo template lookup requires a space")
	}
	return s.driver.ListSpaceMemoTemplates(ctx, find)
}

// GetSpaceMemoTemplate returns the template version matching the filter, or
// nil with no error when none exists.
func (s *Store) GetSpaceMemoTemplate(ctx context.Context, find *FindSpaceMemoTemplate) (*SpaceMemoTemplate, error) {
	if find == nil || find.SpaceID == nil || *find.SpaceID <= 0 {
		return nil, errors.New("memo template lookup requires a space")
	}
	return s.driver.GetSpaceMemoTemplate(ctx, find)
}
