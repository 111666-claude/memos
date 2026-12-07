package store

import (
	"context"
	stderrors "errors"

	"github.com/pkg/errors"
)

// ErrMemoActionItemNotFound indicates that an action item does not exist.
var ErrMemoActionItemNotFound = stderrors.New("memo action item not found")

// ErrMemoActionItemDuplicate indicates that an action item already binds the
// same memo checkbox anchor or UID.
var ErrMemoActionItemDuplicate = stderrors.New("memo action item already exists for this checkbox")

// MemoActionItem is an optional association between one Markdown task checkbox
// of a Space memo and the member responsible for it. The anchor fields capture
// the checkbox content version and stable structural position at bind time;
// completion state is owned by the association and never requires rewriting
// the memo body.
type MemoActionItem struct {
	ID         int32
	UID        string
	MemoID     int32
	SpaceID    int32
	CreatorID  int32
	AssigneeID int32
	// Completed is the assignee-controlled completion state.
	Completed bool
	// CompletedTs is the epoch second at which the item was last completed;
	// zero while open.
	CompletedTs int64
	// CompletedBy is the user that last changed completion.
	CompletedBy int32
	// AnchorPath is the PathKey of the bound checkbox's structural path.
	AnchorPath string
	// ContentHash is the bound checkbox label content version.
	ContentHash string
	// Label is the bound label snapshot.
	Label string
	// SameLabelOrdinal is the same-label ordinal captured at bind time.
	SameLabelOrdinal int32
	CreatedTs        int64
	UpdatedTs        int64
}

// FindMemoActionItem selects action items by the given predicates. Nil
// predicates are ignored.
type FindMemoActionItem struct {
	ID         *int32
	UID        *string
	MemoID     *int32
	MemoIDList []int32
	AssigneeID *int32
	SpaceID    *int32
}

// UpdateMemoActionItem carries the mutable fields of an action item. Every
// pointer field is optional; nil leaves the stored value unchanged.
type UpdateMemoActionItem struct {
	// ID identifies the row to update.
	ID int32
	// Completed sets completion when non-nil; completing stamps CompletedTs and
	// CompletedBy from ActorUserID, and clearing resets CompletedTs to zero.
	Completed *bool
	// ActorUserID records who changed completion.
	ActorUserID int32
	// AssigneeID reassigns the responsible member when non-nil.
	AssigneeID *int32
	// AnchorPath, ContentHash, Label and SameLabelOrdinal replace the binding
	// anchor when a pending link is explicitly confirmed. All four are set
	// together by the service.
	AnchorPath       *string
	ContentHash      *string
	Label            *string
	SameLabelOrdinal *int32
}

// DeleteMemoActionItem identifies an action item deletion by ID or UID, scoped
// to a memo when provided.
type DeleteMemoActionItem struct {
	ID     *int32
	UID    *string
	MemoID *int32
}

// CreateMemoActionItem persists a new association and returns the row with
// database-assigned ID and timestamps.
func (s *Store) CreateMemoActionItem(ctx context.Context, item *MemoActionItem) (*MemoActionItem, error) {
	if item == nil {
		return nil, errors.New("memo action item is required")
	}
	if item.UID == "" {
		return nil, errors.New("memo action item UID is required")
	}
	if item.MemoID <= 0 || item.SpaceID <= 0 || item.CreatorID <= 0 || item.AssigneeID <= 0 {
		return nil, errors.New("memo action item requires memo, space, creator and assignee")
	}
	if item.AnchorPath == "" || item.ContentHash == "" {
		return nil, errors.New("memo action item requires a checkbox anchor")
	}
	return s.driver.CreateMemoActionItem(ctx, item)
}

// ListMemoActionItems returns matching associations in creation order.
func (s *Store) ListMemoActionItems(ctx context.Context, find *FindMemoActionItem) ([]*MemoActionItem, error) {
	return s.driver.ListMemoActionItems(ctx, find)
}

// GetMemoActionItem returns the first matching association, or (nil, nil) when
// none matches.
func (s *Store) GetMemoActionItem(ctx context.Context, find *FindMemoActionItem) (*MemoActionItem, error) {
	return s.driver.GetMemoActionItem(ctx, find)
}

// UpdateMemoActionItem applies the partial update and returns the refreshed
// row. It returns ErrMemoActionItemNotFound when the row does not exist.
func (s *Store) UpdateMemoActionItem(ctx context.Context, update *UpdateMemoActionItem) (*MemoActionItem, error) {
	if update == nil || update.ID <= 0 {
		return nil, errors.New("memo action item update requires an ID")
	}
	return s.driver.UpdateMemoActionItem(ctx, update)
}

// DeleteMemoActionItem removes matching associations. It is idempotent when the
// row is already absent.
func (s *Store) DeleteMemoActionItem(ctx context.Context, delete *DeleteMemoActionItem) error {
	if delete == nil {
		return errors.New("memo action item deletion is required")
	}
	if delete.ID == nil && delete.UID == nil {
		return errors.New("memo action item deletion requires an ID or UID")
	}
	return s.driver.DeleteMemoActionItem(ctx, delete)
}
