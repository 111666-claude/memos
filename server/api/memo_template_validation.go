package api

import (
	"context"

	"github.com/pkg/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/core/memotemplate"
	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// validateMemoStructuredFormOnCreate applies the Space memo template rules to
// a memo being created. A comment never carries a structured form. A top-level
// memo placed in a Space with a template must satisfy the current template
// version; memos elsewhere must not send one at all.
func (s *APIService) validateMemoStructuredFormOnCreate(ctx context.Context, input *apipb.Memo, spaceID *int32, isComment bool) (*storepb.MemoPayload_StructuredForm, error) {
	submitted := input.GetStructuredForm()

	if isComment {
		if submitted != nil {
			return nil, status.Error(codes.InvalidArgument, "comments cannot carry a structured form")
		}
		return nil, nil
	}
	if spaceID == nil {
		if submitted != nil {
			return nil, status.Error(codes.InvalidArgument, "structured form requires a space with a memo template")
		}
		return nil, nil
	}

	template, err := s.Store.GetSpaceMemoTemplate(ctx, &store.FindSpaceMemoTemplate{SpaceID: spaceID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get space memo template: %v", err)
	}
	if template == nil {
		if submitted != nil {
			return nil, status.Error(codes.InvalidArgument, "the space has no memo template")
		}
		return nil, nil
	}
	if submitted == nil {
		return nil, status.Error(codes.InvalidArgument, "structured form is required by the space memo template")
	}

	if err := memotemplate.ValidateForm(convertStructuredFormToStore(submitted, template.UID), template); err != nil {
		return nil, mapStructuredFormError(err)
	}
	return &storepb.MemoPayload_StructuredForm{
		TemplateUid: template.UID,
		Version:     template.Version,
		Values:      memotemplate.NormalizeValues(submitted.Values),
	}, nil
}

// validateMemoStructuredFormOnUpdate re-validates a replacement structured
// form. The version it names must be the one currently current for the Space;
// naming a historical or unknown version fails as a version race.
func (s *APIService) validateMemoStructuredFormOnUpdate(ctx context.Context, spaceID *int32, submitted *apipb.StructuredForm) (*storepb.MemoPayload_StructuredForm, error) {
	if spaceID == nil {
		return nil, status.Error(codes.InvalidArgument, "structured form requires a space with a memo template")
	}
	if submitted == nil {
		return nil, status.Error(codes.InvalidArgument, "structured form is required by the space memo template")
	}
	// An edit always targets the template version that is current now; naming
	// a historical or unknown version is a version race and fails Aborted.
	template, err := s.Store.GetSpaceMemoTemplate(ctx, &store.FindSpaceMemoTemplate{SpaceID: spaceID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get current memo template: %v", err)
	}
	if template == nil {
		return nil, status.Error(codes.Aborted, "the space no longer has a memo template")
	}
	if submitted.Version != template.Version {
		return nil, status.Error(codes.Aborted, "the memo template changed; refetch the current version and retry")
	}
	stored := convertStructuredFormToStore(submitted, template.UID)
	if err := memotemplate.ValidateForm(stored, template); err != nil {
		return nil, mapStructuredFormError(err)
	}
	stored.Values = memotemplate.NormalizeValues(stored.Values)
	return stored, nil
}

func mapStructuredFormError(err error) error {
	switch {
	case errors.Is(err, memotemplate.ErrStaleVersion):
		return status.Error(codes.Aborted, "the memo template changed; refetch the current version and retry")
	case errors.Is(err, memotemplate.ErrMissingRequiredField):
		return status.Errorf(codes.InvalidArgument, "%v", err)
	case errors.Is(err, memotemplate.ErrUnknownField):
		return status.Errorf(codes.InvalidArgument, "%v", err)
	case errors.Is(err, memotemplate.ErrIllegalOption):
		return status.Errorf(codes.InvalidArgument, "%v", err)
	default:
		return status.Errorf(codes.InvalidArgument, "invalid structured form: %v", err)
	}
}
