package api

import (
	"context"
	stderrors "errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/usememos/memos/core/access"
	"github.com/usememos/memos/core/actionitem"
	"github.com/usememos/memos/internal/ratelimit"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

// loadActionItemMemo resolves the memo named by a request parent or resource
// name and requires the caller to be an active member of the Space the memo is
// placed in. Every action-item operation passes through this gate, so revoking
// Space membership blocks the next call immediately without any cached grant.
func (s *APIService) loadActionItemMemo(ctx context.Context, memoName string) (*store.Memo, *store.User, error) {
	user, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return nil, nil, status.Errorf(codes.Internal, "failed to get current user: %v", err)
	}
	if user == nil {
		return nil, nil, status.Error(codes.Unauthenticated, "user not authenticated")
	}

	memoUID, err := ExtractMemoUIDFromName(memoName)
	if err != nil {
		return nil, nil, status.Errorf(codes.InvalidArgument, "invalid memo name: %v", err)
	}
	memo, err := s.Store.GetMemo(ctx, &store.FindMemo{UID: &memoUID})
	if err != nil {
		return nil, nil, status.Errorf(codes.Internal, "failed to get memo: %v", err)
	}
	if memo == nil || memo.RowStatus != store.Normal {
		return nil, nil, status.Error(codes.NotFound, "memo not found")
	}
	if memo.SpaceID == nil {
		return nil, nil, status.Error(codes.FailedPrecondition, "action items are only available for memos placed in a Space")
	}
	if err := s.requireAssignedMemoWritable(ctx, memo, user); err != nil {
		return nil, nil, err
	}
	return memo, user, nil
}

// loadActionItem resolves an action item resource name and re-checks the Space
// membership of its memo. A name whose memo segment does not match the stored
// row is reported as not found to avoid cross-memo enumeration.
func (s *APIService) loadActionItem(ctx context.Context, name string) (*store.MemoActionItem, *store.Memo, *store.User, error) {
	memoUID, itemUID, err := ExtractMemoActionItemNameFromName(name)
	if err != nil {
		return nil, nil, nil, status.Errorf(codes.InvalidArgument, "invalid action item name: %v", err)
	}
	item, err := s.Store.GetMemoActionItem(ctx, &store.FindMemoActionItem{UID: &itemUID})
	if err != nil {
		return nil, nil, nil, status.Errorf(codes.Internal, "failed to get action item: %v", err)
	}
	if item == nil {
		return nil, nil, nil, status.Error(codes.NotFound, "action item not found")
	}
	memo, user, err := s.loadActionItemMemo(ctx, buildMemoName(memoUID))
	if err != nil {
		return nil, nil, nil, err
	}
	if item.MemoID != memo.ID {
		return nil, nil, nil, status.Error(codes.NotFound, "action item not found")
	}
	return item, memo, user, nil
}

// authorizeActionItemMutation checks the actor's role for an action-item
// mutation. The caller is already an active Space member from loadActionItem;
// this adds the resource-level rules. `assigneeMayAct` controls whether the
// assigned member may act without being creator or Space administrator (used
// for completion and confirmation).
func (s *APIService) authorizeActionItemMutation(
	ctx context.Context,
	item *store.MemoActionItem,
	actor *store.User,
	spaceID int32,
	assigneeMayAct bool,
) (*store.SpaceMember, error) {
	if access.IsInstanceAdmin(actor) {
		return nil, nil
	}
	membership, err := s.Store.GetSpaceMember(ctx, &store.FindSpaceMember{SpaceID: &spaceID, UserID: &actor.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to resolve space membership: %v", err)
	}
	if membership == nil || !membership.Role.IsActiveMember() {
		return nil, status.Error(codes.PermissionDenied, "active space membership is required")
	}
	if membership.Role == store.SpaceMemberRoleAdmin {
		return membership, nil
	}
	if actor.ID == item.CreatorID {
		return membership, nil
	}
	if assigneeMayAct && actor.ID == item.AssigneeID {
		return membership, nil
	}
	return nil, status.Error(codes.PermissionDenied, "permission denied")
}

// resolveSpaceAssignee validates that a users/{username} name identifies an
// active member of the given Space and returns the store user.
func (s *APIService) resolveSpaceAssignee(ctx context.Context, assigneeName string, spaceID int32) (*store.User, error) {
	username, err := parseUsernameFromName(assigneeName)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid assignee name: %v", err)
	}
	assignee, err := s.Store.GetUser(ctx, &store.FindUser{Username: &username})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get assignee: %v", err)
	}
	if assignee == nil || assignee.RowStatus != store.Normal {
		return nil, status.Error(codes.InvalidArgument, "assignee must be an active Space member")
	}
	membership, err := s.Store.GetSpaceMember(ctx, &store.FindSpaceMember{SpaceID: &spaceID, UserID: &assignee.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to resolve assignee membership: %v", err)
	}
	if membership == nil || !membership.Role.IsActiveMember() {
		return nil, status.Error(codes.InvalidArgument, "assignee must be an active member of the Space")
	}
	return assignee, nil
}

// parseMemoCheckboxes parses the current memo body into anchor descriptors.
func parseMemoCheckboxes(content string) ([]actionitem.Checkbox, error) {
	return actionitem.ParseCheckboxes(content)
}

func mapActionItemStoreError(err error, operation string) error {
	switch {
	case stderrors.Is(err, store.ErrMemoActionItemDuplicate):
		return status.Error(codes.AlreadyExists, "an action item is already linked to this checkbox")
	case stderrors.Is(err, store.ErrMemoActionItemNotFound):
		return status.Error(codes.NotFound, "action item not found")
	default:
		return status.Errorf(codes.Internal, "%s: %v", operation, err)
	}
}

// ListMemoActionCheckboxes returns every task checkbox in the memo's current
// body with its stable anchor descriptor and the action item bound to it.
func (s *APIService) ListMemoActionCheckboxes(ctx context.Context, request *apipb.ListMemoActionCheckboxesRequest) (*apipb.ListMemoActionCheckboxesResponse, error) {
	memo, _, err := s.loadActionItemMemo(ctx, request.GetParent())
	if err != nil {
		return nil, err
	}
	checkboxes, err := parseMemoCheckboxes(memo.Content)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to parse memo checkboxes: %v", err)
	}

	items, err := s.Store.ListMemoActionItems(ctx, &store.FindMemoActionItem{MemoID: &memo.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list action items: %v", err)
	}

	// Mark the current checkbox each active link resolves to. Pending links
	// have no target and therefore mark no checkbox, so an ambiguous link is
	// never visually attached to a same-named sibling.
	linkedPathByName := make(map[string]string, len(items))
	for _, item := range items {
		resolution := actionitem.Resolve(actionItemAnchor(item), checkboxes)
		if resolution.Status == actionitem.StatusActive && resolution.Target != nil {
			linkedPathByName[actionitem.PathKey(resolution.Target.Path)] = buildActionItemName(memo.UID, item.UID)
		}
	}

	response := &apipb.ListMemoActionCheckboxesResponse{
		Checkboxes: make([]*apipb.MemoCheckbox, 0, len(checkboxes)),
	}
	for i := range checkboxes {
		checkbox := convertMemoCheckbox(&checkboxes[i])
		if actionItemName, ok := linkedPathByName[actionitem.PathKey(checkboxes[i].Path)]; ok {
			checkbox.ActionItem = actionItemName
		}
		response.Checkboxes = append(response.Checkboxes, checkbox)
	}
	return response, nil
}

// CreateMemoActionItem binds one current checkbox to a Space member.
func (s *APIService) CreateMemoActionItem(ctx context.Context, request *apipb.CreateMemoActionItemRequest) (*apipb.MemoActionItem, error) {
	memo, user, err := s.loadActionItemMemo(ctx, request.GetParent())
	if err != nil {
		return nil, err
	}
	if request.GetActionItem() == nil {
		return nil, status.Error(codes.InvalidArgument, "action_item is required")
	}
	if err := s.throttleAndCharge(ratelimit.ScopeWriteUser, userKey(user.ID), 1); err != nil {
		return nil, err
	}

	input := request.GetActionItem()
	assignee, err := s.resolveSpaceAssignee(ctx, input.GetAssignee(), *memo.SpaceID)
	if err != nil {
		return nil, err
	}
	selector := input.GetCheckbox()
	if selector == nil {
		return nil, status.Error(codes.InvalidArgument, "checkbox selector is required")
	}

	checkboxes, err := parseMemoCheckboxes(memo.Content)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to parse memo checkboxes: %v", err)
	}
	// Validate the selector against the live body and store the server-computed
	// anchor rather than trusting the client's label or ordinal.
	target := actionitem.MatchSelector(checkboxes, intSliceFromInt32(selector.GetPath()), selector.GetContentHash())
	if target == nil {
		return nil, status.Error(codes.InvalidArgument, "checkbox no longer matches the memo content; refresh the checkbox list and try again")
	}

	uid, err := ValidateAndGenerateUID(request.GetActionItemId())
	if err != nil {
		return nil, err
	}
	item := &store.MemoActionItem{
		UID:              uid,
		MemoID:           memo.ID,
		SpaceID:          *memo.SpaceID,
		CreatorID:        user.ID,
		AssigneeID:       assignee.ID,
		AnchorPath:       actionitem.PathKey(target.Path),
		ContentHash:      target.ContentHash,
		Label:            target.Label,
		SameLabelOrdinal: int32(target.SameLabelOrdinal),
	}
	created, err := s.Store.CreateMemoActionItem(ctx, item)
	if err != nil {
		return nil, mapActionItemStoreError(err, "failed to create action item")
	}

	s.SSEHub.publishMemoChanged()
	messages, err := s.convertActionItems(ctx, []*store.MemoActionItem{created}, memo, user)
	if err != nil {
		return nil, err
	}
	return messages[0], nil
}

// ListMemoActionItems returns all associations of a memo with their current
// resolution state.
func (s *APIService) ListMemoActionItems(ctx context.Context, request *apipb.ListMemoActionItemsRequest) (*apipb.ListMemoActionItemsResponse, error) {
	memo, user, err := s.loadActionItemMemo(ctx, request.GetParent())
	if err != nil {
		return nil, err
	}
	items, err := s.Store.ListMemoActionItems(ctx, &store.FindMemoActionItem{MemoID: &memo.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list action items: %v", err)
	}
	messages, err := s.convertActionItems(ctx, items, memo, user)
	if err != nil {
		return nil, err
	}
	return &apipb.ListMemoActionItemsResponse{ActionItems: messages}, nil
}

// GetMemoActionItem returns one association with its resolution.
func (s *APIService) GetMemoActionItem(ctx context.Context, request *apipb.GetMemoActionItemRequest) (*apipb.MemoActionItem, error) {
	item, memo, user, err := s.loadActionItem(ctx, request.GetName())
	if err != nil {
		return nil, err
	}
	messages, err := s.convertActionItems(ctx, []*store.MemoActionItem{item}, memo, user)
	if err != nil {
		return nil, err
	}
	return messages[0], nil
}

// UpdateMemoActionItem applies a field mask to an association. The supported
// paths are `completed` (the assignee's independent completion update) and
// `assignee` (reassignment by a organizer).
func (s *APIService) UpdateMemoActionItem(ctx context.Context, request *apipb.UpdateMemoActionItemRequest) (*apipb.MemoActionItem, error) {
	if request.GetActionItem() == nil {
		return nil, status.Error(codes.InvalidArgument, "action_item is required")
	}
	mask := request.GetUpdateMask()
	if mask == nil || len(mask.GetPaths()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "update_mask is required")
	}

	item, memo, actor, err := s.loadActionItem(ctx, request.GetActionItem().GetName())
	if err != nil {
		return nil, err
	}
	if err := s.throttleAndCharge(ratelimit.ScopeWriteUser, userKey(actor.ID), 1); err != nil {
		return nil, err
	}

	update := &store.UpdateMemoActionItem{ID: item.ID, ActorUserID: actor.ID}
	// Reassignment is an organizing action; completion may be done by the
	// assignee. A mask mixing both requires the stronger organizer permission.
	includesAssignee := false
	for _, path := range mask.GetPaths() {
		if path == "assignee" {
			includesAssignee = true
		}
	}
	if _, err := s.authorizeActionItemMutation(ctx, item, actor, *memo.SpaceID, !includesAssignee); err != nil {
		return nil, err
	}

	for _, path := range mask.GetPaths() {
		switch path {
		case "completed":
			completed := request.GetActionItem().GetCompleted()
			update.Completed = &completed
		case "assignee":
			assignee, err := s.resolveSpaceAssignee(ctx, request.GetActionItem().GetAssignee(), *memo.SpaceID)
			if err != nil {
				return nil, err
			}
			update.AssigneeID = &assignee.ID
		default:
			return nil, status.Errorf(codes.InvalidArgument, "unsupported update_mask path %q; supported paths: completed, assignee", path)
		}
	}

	updated, err := s.Store.UpdateMemoActionItem(ctx, update)
	if err != nil {
		return nil, mapActionItemStoreError(err, "failed to update action item")
	}
	s.SSEHub.publishMemoChanged()

	messages, err := s.convertActionItems(ctx, []*store.MemoActionItem{updated}, memo, actor)
	if err != nil {
		return nil, err
	}
	return messages[0], nil
}

// DeleteMemoActionItem removes an association without touching the Markdown
// checkbox.
func (s *APIService) DeleteMemoActionItem(ctx context.Context, request *apipb.DeleteMemoActionItemRequest) (*emptypb.Empty, error) {
	item, memo, actor, err := s.loadActionItem(ctx, request.GetName())
	if err != nil {
		return nil, err
	}
	if err := s.throttleAndCharge(ratelimit.ScopeWriteUser, userKey(actor.ID), 1); err != nil {
		return nil, err
	}
	if _, err := s.authorizeActionItemMutation(ctx, item, actor, *memo.SpaceID, true); err != nil {
		return nil, err
	}
	if err := s.Store.DeleteMemoActionItem(ctx, &store.DeleteMemoActionItem{ID: &item.ID, MemoID: &memo.ID}); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to delete action item: %v", err)
	}
	s.SSEHub.publishMemoChanged()
	return &emptypb.Empty{}, nil
}

// ConfirmMemoActionItem re-binds a pending association to an explicitly chosen
// current checkbox after a rearrangement. The selector is validated against the
// live body; the server never resolves by label alone.
func (s *APIService) ConfirmMemoActionItem(ctx context.Context, request *apipb.ConfirmMemoActionItemRequest) (*apipb.MemoActionItem, error) {
	item, memo, actor, err := s.loadActionItem(ctx, request.GetName())
	if err != nil {
		return nil, err
	}
	if err := s.throttleAndCharge(ratelimit.ScopeWriteUser, userKey(actor.ID), 1); err != nil {
		return nil, err
	}
	if _, err := s.authorizeActionItemMutation(ctx, item, actor, *memo.SpaceID, true); err != nil {
		return nil, err
	}
	selector := request.GetCheckbox()
	if selector == nil {
		return nil, status.Error(codes.InvalidArgument, "checkbox selector is required")
	}
	checkboxes, err := parseMemoCheckboxes(memo.Content)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to parse memo checkboxes: %v", err)
	}
	target := actionitem.MatchSelector(checkboxes, intSliceFromInt32(selector.GetPath()), selector.GetContentHash())
	if target == nil {
		return nil, status.Error(codes.InvalidArgument, "checkbox does not match the memo's current content")
	}

	anchorPath := actionitem.PathKey(target.Path)
	contentHash := target.ContentHash
	label := target.Label
	sameLabelOrdinal := int32(target.SameLabelOrdinal)
	updated, err := s.Store.UpdateMemoActionItem(ctx, &store.UpdateMemoActionItem{
		ID:               item.ID,
		ActorUserID:      actor.ID,
		AnchorPath:       &anchorPath,
		ContentHash:      &contentHash,
		Label:            &label,
		SameLabelOrdinal: &sameLabelOrdinal,
	})
	if err != nil {
		return nil, mapActionItemStoreError(err, "failed to confirm action item")
	}
	s.SSEHub.publishMemoChanged()

	messages, err := s.convertActionItems(ctx, []*store.MemoActionItem{updated}, memo, actor)
	if err != nil {
		return nil, err
	}
	return messages[0], nil
}
