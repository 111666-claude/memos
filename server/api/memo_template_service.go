package api

import (
	"context"

	"github.com/lithammer/shortuuid/v4"
	stderrors "github.com/pkg/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/core/memotemplate"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

// GetMemoTemplate returns the current (highest-version) memo template of the
// Space, or NotFound when the Space has none.
func (s *APIService) GetMemoTemplate(ctx context.Context, request *apipb.GetMemoTemplateRequest) (*apipb.MemoTemplate, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, _, err := s.resolveMemberSpace(ctx, request.GetParent(), currentUser)
	if err != nil {
		return nil, err
	}
	template, err := s.Store.GetSpaceMemoTemplate(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get memo template: %v", err)
	}
	if template == nil {
		return nil, status.Error(codes.NotFound, "memo template not found")
	}
	return convertMemoTemplateFromStore(space.UID, template), nil
}

// ListMemoTemplateVersions returns every stored version, newest first.
func (s *APIService) ListMemoTemplateVersions(ctx context.Context, request *apipb.ListMemoTemplateVersionsRequest) (*apipb.ListMemoTemplateVersionsResponse, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, _, err := s.resolveMemberSpace(ctx, request.GetParent(), currentUser)
	if err != nil {
		return nil, err
	}
	templates, err := s.Store.ListSpaceMemoTemplates(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list memo template versions: %v", err)
	}
	converted := make([]*apipb.MemoTemplate, 0, len(templates))
	for _, template := range templates {
		converted = append(converted, convertMemoTemplateFromStore(space.UID, template))
	}
	return &apipb.ListMemoTemplateVersionsResponse{MemoTemplates: converted}, nil
}

// CreateMemoTemplate creates version 1. Only a Space administrator can.
func (s *APIService) CreateMemoTemplate(ctx context.Context, request *apipb.CreateMemoTemplateRequest) (*apipb.MemoTemplate, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, membership, err := s.resolveMemberSpace(ctx, request.GetParent(), currentUser)
	if err != nil {
		return nil, err
	}
	if err := requireSpaceAdministrator(membership); err != nil {
		return nil, err
	}
	payload := convertMemoTemplatePayloadToStore(request.GetMemoTemplate())
	if err := memotemplate.ValidateTemplate(payload); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid memo template: %v", err)
	}
	created, err := s.Store.CreateSpaceMemoTemplate(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID,
		UID:     shortuuid.New(),
		Payload: payload,
	})
	if err != nil {
		return nil, mapMemoTemplateMutationError(err, "failed to create memo template")
	}
	s.SSEHub.publishSpaceChanged()
	return convertMemoTemplateFromStore(space.UID, created), nil
}

// UpdateMemoTemplate appends a new version under optimistic concurrency.
func (s *APIService) UpdateMemoTemplate(ctx context.Context, request *apipb.UpdateMemoTemplateRequest) (*apipb.MemoTemplate, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, membership, err := s.resolveMemberSpace(ctx, request.GetParent(), currentUser)
	if err != nil {
		return nil, err
	}
	if err := requireSpaceAdministrator(membership); err != nil {
		return nil, err
	}
	if request.ExpectedVersion <= 0 {
		return nil, status.Error(codes.InvalidArgument, "expected_version must be positive")
	}
	payload := convertMemoTemplatePayloadToStore(request.GetMemoTemplate())
	if err := memotemplate.ValidateTemplate(payload); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid memo template: %v", err)
	}
	created, err := s.Store.AddSpaceMemoTemplateVersion(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID,
		Payload: payload,
	}, request.ExpectedVersion)
	if err != nil {
		return nil, mapMemoTemplateMutationError(err, "failed to update memo template")
	}
	s.SSEHub.publishSpaceChanged()
	return convertMemoTemplateFromStore(space.UID, created), nil
}

func mapMemoTemplateMutationError(err error, operation string) error {
	switch {
	case stderrors.Is(err, store.ErrMemoTemplateAlreadyExists):
		return status.Error(codes.AlreadyExists, "memo template already exists")
	case stderrors.Is(err, store.ErrMemoTemplateVersionConflict):
		return status.Error(codes.Aborted, "memo template changed concurrently; retry against the current version")
	case stderrors.Is(err, store.ErrMemoTemplateNotFound):
		return status.Error(codes.NotFound, "memo template not found")
	default:
		return status.Errorf(codes.Internal, "%s: %v", operation, err)
	}
}
