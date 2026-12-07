package api

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/usememos/memos/core/actionitem"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

// convertMemoCheckbox maps the domain checkbox descriptor to the API message.
func convertMemoCheckbox(checkbox *actionitem.Checkbox) *apipb.MemoCheckbox {
	if checkbox == nil {
		return nil
	}
	return &apipb.MemoCheckbox{
		Path:             int32Slice(checkbox.Path),
		Index:            int32(checkbox.Index),
		SameLabelOrdinal: int32(checkbox.SameLabelOrdinal),
		ContentHash:      checkbox.ContentHash,
		Label:            checkbox.Label,
		Checked:          checkbox.Checked,
	}
}

func int32Slice(values []int) []int32 {
	result := make([]int32, 0, len(values))
	for _, value := range values {
		result = append(result, int32(value))
	}
	return result
}

func intSliceFromInt32(values []int32) []int {
	result := make([]int, 0, len(values))
	for _, value := range values {
		result = append(result, int(value))
	}
	return result
}

func actionItemStatusToProto(status actionitem.Status) apipb.MemoActionItemStatus {
	switch status {
	case actionitem.StatusActive:
		return apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_ACTIVE
	case actionitem.StatusPendingConfirmation:
		return apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_PENDING_CONFIRMATION
	default:
		return apipb.MemoActionItemStatus_MEMO_ACTION_ITEM_STATUS_UNSPECIFIED
	}
}

// actionItemAnchor converts the stored anchor columns back to the domain Anchor.
func actionItemAnchor(item *store.MemoActionItem) actionitem.Anchor {
	path, err := actionitem.ParsePathKey(item.AnchorPath)
	if err != nil {
		// Stored paths are always written by PathKey; a corrupt value fails
		// closed as an unresolvable anchor rather than panicking.
		path = nil
	}
	return actionitem.Anchor{
		Path:             path,
		ContentHash:      item.ContentHash,
		Label:            item.Label,
		SameLabelOrdinal: int(item.SameLabelOrdinal),
	}
}

// convertActionItem builds the API message for one stored association,
// resolving its anchor against the memo's current checkboxes.
func convertActionItem(
	item *store.MemoActionItem,
	memoUID string,
	checkboxes []actionitem.Checkbox,
	usersByID map[int32]*store.User,
	viewer *store.User,
) *apipb.MemoActionItem {
	anchor := actionItemAnchor(item)
	resolution := actionitem.Resolve(anchor, checkboxes)

	message := &apipb.MemoActionItem{
		Name:      buildActionItemName(memoUID, item.UID),
		Memo:      buildMemoName(memoUID),
		Completed: item.Completed,
		Status:    actionItemStatusToProto(resolution.Status),
		Anchor: convertMemoCheckbox(&actionitem.Checkbox{
			Path:             anchor.Path,
			ContentHash:      item.ContentHash,
			Label:            item.Label,
			SameLabelOrdinal: int(item.SameLabelOrdinal),
		}),
		CreateTime: timestamppb.New(time.Unix(item.CreatedTs, 0)),
		UpdateTime: timestamppb.New(time.Unix(item.UpdatedTs, 0)),
	}
	if item.CompletedTs > 0 {
		message.CompletedTime = timestamppb.New(time.Unix(item.CompletedTs, 0))
	}
	if resolution.Target != nil {
		message.ResolvedCheckbox = convertMemoCheckbox(resolution.Target)
	}
	if assignee := usersByID[item.AssigneeID]; assignee != nil {
		message.Assignee = BuildUserName(assignee.Username)
		message.AssigneeUser = convertUserFromStore(assignee, viewer)
	}
	if creator := usersByID[item.CreatorID]; creator != nil {
		message.Creator = BuildUserName(creator.Username)
	}
	return message
}

// convertActionItems loads the users referenced by the rows and converts a
// batch. The memo content is parsed once for all resolutions.
func (s *APIService) convertActionItems(
	ctx context.Context,
	items []*store.MemoActionItem,
	memo *store.Memo,
	viewer *store.User,
) ([]*apipb.MemoActionItem, error) {
	checkboxes, err := actionitem.ParseCheckboxes(memo.Content)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to parse memo checkboxes: %v", err)
	}

	userIDs := make([]int32, 0, len(items)*2)
	for _, item := range items {
		userIDs = append(userIDs, item.AssigneeID, item.CreatorID)
	}
	usersByID, err := s.listUsersByIDWithExisting(ctx, userIDs, nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to load action item users: %v", err)
	}

	messages := make([]*apipb.MemoActionItem, 0, len(items))
	for _, item := range items {
		messages = append(messages, convertActionItem(item, memo.UID, checkboxes, usersByID, viewer))
	}
	return messages, nil
}
