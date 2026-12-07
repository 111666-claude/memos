package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

type templateFixture struct {
	owner     *store.User
	member    *store.User
	outsider  *store.User
	space     *store.Space
	spaceName string
	ownerCtx  context.Context
	memberCtx context.Context
	outerCtx  context.Context
}

func setupTemplateFixture(ctx context.Context, t *testing.T, ts *TestService) templateFixture {
	t.Helper()
	owner, err := ts.CreateRegularUser(ctx, "tpl-owner")
	require.NoError(t, err)
	member, err := ts.CreateRegularUser(ctx, "tpl-member")
	require.NoError(t, err)
	outsider, err := ts.CreateRegularUser(ctx, "tpl-outsider")
	require.NoError(t, err)
	space, err := ts.Store.CreateSpace(ctx, &store.Space{UID: "duty-space", Title: "Duty"}, owner.ID)
	require.NoError(t, err)
	_, err = ts.InviteAndAcceptSpaceMember(ctx, &store.SpaceMember{
		SpaceID: space.ID, UserID: member.ID, Role: store.SpaceMemberRoleUser,
	}, owner.ID)
	require.NoError(t, err)
	return templateFixture{
		owner: owner, member: member, outsider: outsider, space: space,
		spaceName: "spaces/" + space.UID,
		ownerCtx:  ts.CreateUserContext(ctx, owner.ID),
		memberCtx: ts.CreateUserContext(ctx, member.ID),
		outerCtx:  ts.CreateUserContext(ctx, outsider.ID),
	}
}

func sampleTemplateProto() *apipb.MemoTemplate {
	return &apipb.MemoTemplate{
		Title: "Duty record",
		Fields: []*apipb.MemoTemplateField{
			{Key: "handover", Title: "Handover person", Kind: apipb.MemoTemplateField_TEXT, Required: true},
			{Key: "incident", Title: "Incident number", Kind: apipb.MemoTemplateField_TEXT, Required: false},
			{
				Key: "severity", Title: "Severity", Kind: apipb.MemoTemplateField_SINGLE_CHOICE,
				Required: true, Options: []string{"low", "high"},
			},
		},
	}
}

func validForm(version int64) *apipb.StructuredForm {
	return &apipb.StructuredForm{
		Version: version,
		Values:  map[string]string{"handover": "Ada", "severity": "high", "incident": "INC-9"},
	}
}

func TestMemoTemplateGovernanceAndVersioning(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()
	fx := setupTemplateFixture(ctx, t, ts)

	// Getting a missing template is NotFound for a member.
	_, err := ts.Service.GetMemoTemplate(fx.ownerCtx, &apipb.GetMemoTemplateRequest{Parent: fx.spaceName})
	require.Equal(t, codes.NotFound, status.Code(err))

	// A regular member cannot create the template.
	_, err = ts.Service.CreateMemoTemplate(fx.memberCtx, &apipb.CreateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: sampleTemplateProto(),
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// A non-member cannot see the space at all.
	_, err = ts.Service.GetMemoTemplate(fx.outerCtx, &apipb.GetMemoTemplateRequest{Parent: fx.spaceName})
	require.Equal(t, codes.NotFound, status.Code(err))

	// The admin creates version 1.
	created, err := ts.Service.CreateMemoTemplate(fx.ownerCtx, &apipb.CreateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: sampleTemplateProto(),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), created.Version)
	require.NotEmpty(t, created.Uid)
	require.Equal(t, fx.spaceName+"/memoTemplate/versions/1", created.Name)

	// A second create is rejected: one template per space.
	_, err = ts.Service.CreateMemoTemplate(fx.ownerCtx, &apipb.CreateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: sampleTemplateProto(),
	})
	require.Equal(t, codes.AlreadyExists, status.Code(err))

	// The admin appends version 2.
	updated := sampleTemplateProto()
	updated.Fields[1].Required = true
	v2, err := ts.Service.UpdateMemoTemplate(fx.ownerCtx, &apipb.UpdateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: updated, ExpectedVersion: 1,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), v2.Version)
	require.Equal(t, created.Uid, v2.Uid)

	// An update based on the stale version loses the race.
	_, err = ts.Service.UpdateMemoTemplate(fx.ownerCtx, &apipb.UpdateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: sampleTemplateProto(), ExpectedVersion: 1,
	})
	require.Equal(t, codes.Aborted, status.Code(err))

	// Members can read every version, newest first.
	listed, err := ts.Service.ListMemoTemplateVersions(fx.memberCtx, &apipb.ListMemoTemplateVersionsRequest{Parent: fx.spaceName})
	require.NoError(t, err)
	require.Len(t, listed.MemoTemplates, 2)
	require.Equal(t, int64(2), listed.MemoTemplates[0].Version)
	require.Equal(t, int64(1), listed.MemoTemplates[1].Version)

	// Members still cannot write versions.
	_, err = ts.Service.UpdateMemoTemplate(fx.memberCtx, &apipb.UpdateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: sampleTemplateProto(), ExpectedVersion: 2,
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestMemoTemplateInvalidDefinitions(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()
	fx := setupTemplateFixture(ctx, t, ts)

	cases := []struct {
		name     string
		template *apipb.MemoTemplate
	}{
		{"no fields", &apipb.MemoTemplate{Title: "t", Fields: nil}},
		{
			"bad key", &apipb.MemoTemplate{Title: "t", Fields: []*apipb.MemoTemplateField{
				{Key: "Bad Key", Title: "T", Kind: apipb.MemoTemplateField_TEXT, Required: true},
			}},
		},
		{
			"no required field", &apipb.MemoTemplate{Title: "t", Fields: []*apipb.MemoTemplateField{
				{Key: "a", Title: "T", Kind: apipb.MemoTemplateField_TEXT, Required: false},
			}},
		},
		{
			"choice without options", &apipb.MemoTemplate{Title: "t", Fields: []*apipb.MemoTemplateField{
				{Key: "a", Title: "T", Kind: apipb.MemoTemplateField_SINGLE_CHOICE, Required: true},
			}},
		},
		{
			"text with options", &apipb.MemoTemplate{Title: "t", Fields: []*apipb.MemoTemplateField{
				{Key: "a", Title: "T", Kind: apipb.MemoTemplateField_TEXT, Required: true, Options: []string{"x"}},
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ts.Service.CreateMemoTemplate(fx.ownerCtx, &apipb.CreateMemoTemplateRequest{
				Parent: fx.spaceName, MemoTemplate: tc.template,
			})
			require.Equal(t, codes.InvalidArgument, status.Code(err))
		})
	}
}

func TestStructuredFormValidationOnCreate(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()
	fx := setupTemplateFixture(ctx, t, ts)

	// Before any template exists, spaces behave exactly as before: a memo
	// without a structured form is created fine.
	plain, err := ts.Service.CreateMemo(fx.memberCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "no template yet", Space: &fx.spaceName, Visibility: apipb.Visibility_SPACE,
	}})
	require.NoError(t, err)
	require.Nil(t, plain.StructuredForm)

	_, err = ts.Service.CreateMemoTemplate(fx.ownerCtx, &apipb.CreateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: sampleTemplateProto(),
	})
	require.NoError(t, err)

	createInSpace := func(form *apipb.StructuredForm) (*apipb.Memo, error) {
		return ts.Service.CreateMemo(fx.memberCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
			Content: "duty entry", Space: &fx.spaceName, Visibility: apipb.Visibility_SPACE, StructuredForm: form,
		}})
	}

	// Once the template exists, a missing form is rejected.
	_, err = createInSpace(nil)
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// A missing required field is rejected.
	_, err = createInSpace(&apipb.StructuredForm{
		Version: 1, Values: map[string]string{"severity": "high"},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// An illegal option is rejected.
	_, err = createInSpace(&apipb.StructuredForm{
		Version: 1, Values: map[string]string{"handover": "Ada", "severity": "urgent"},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// An unknown key is rejected.
	bad := validForm(1)
	bad.Values["mystery"] = "x"
	_, err = createInSpace(bad)
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// A stale version is rejected with Aborted before anything is written.
	stale := validForm(2)
	_, err = createInSpace(stale)
	require.Equal(t, codes.Aborted, status.Code(err))

	// A valid form is saved together with the content and echoed back.
	memo, err := createInSpace(validForm(1))
	require.NoError(t, err)
	require.NotNil(t, memo.StructuredForm)
	require.Equal(t, int64(1), memo.StructuredForm.Version)
	require.Equal(t, "Ada", memo.StructuredForm.Values["handover"])
	require.Equal(t, "high", memo.StructuredForm.Values["severity"])

	// Comments cannot carry a structured form.
	_, err = ts.Service.CreateMemo(fx.memberCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Parent: new(memo.Name), Content: "a comment", Space: &fx.spaceName,
		Visibility: apipb.Visibility_SPACE, StructuredForm: validForm(1),
	}})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestStructuredFormSnapshotSurvivesTemplateUpdate(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()
	fx := setupTemplateFixture(ctx, t, ts)

	created, err := ts.Service.CreateMemoTemplate(fx.ownerCtx, &apipb.CreateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: sampleTemplateProto(),
	})
	require.NoError(t, err)

	memo, err := ts.Service.CreateMemo(fx.memberCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "duty entry", Space: &fx.spaceName, Visibility: apipb.Visibility_SPACE, StructuredForm: validForm(created.Version),
	}})
	require.NoError(t, err)

	// The admin changes the template; the old memo must keep its v1 snapshot.
	v2 := sampleTemplateProto()
	v2.Fields[1].Required = true
	_, err = ts.Service.UpdateMemoTemplate(fx.ownerCtx, &apipb.UpdateMemoTemplateRequest{
		Parent: fx.spaceName, MemoTemplate: v2, ExpectedVersion: created.Version,
	})
	require.NoError(t, err)

	got, err := ts.Service.GetMemo(fx.memberCtx, &apipb.GetMemoRequest{Name: memo.Name})
	require.NoError(t, err)
	require.NotNil(t, got.StructuredForm)
	require.Equal(t, int64(1), got.StructuredForm.Version)
	require.Equal(t, "Ada", got.StructuredForm.Values["handover"])

	// A content-only edit leaves the snapshot untouched.
	edited, err := ts.Service.UpdateMemo(fx.memberCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memo.Name, Content: "duty entry edited"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"content"}},
	})
	require.NoError(t, err)
	require.NotNil(t, edited.StructuredForm)
	require.Equal(t, int64(1), edited.StructuredForm.Version)

	// Replacing the snapshot requires the current version; v1 is now stale.
	_, err = ts.Service.UpdateMemo(fx.memberCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memo.Name, StructuredForm: validForm(1)},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"structured_form"}},
	})
	require.Equal(t, codes.Aborted, status.Code(err))

	// Against v2 the replacement succeeds, including the newly required field.
	formV2 := validForm(2)
	formV2.Values["incident"] = "INC-10"
	replaced, err := ts.Service.UpdateMemo(fx.memberCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memo.Name, StructuredForm: formV2},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"structured_form"}},
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), replaced.StructuredForm.Version)
	require.Equal(t, "INC-10", replaced.StructuredForm.Values["incident"])
}

func TestNoTemplateSpaceUnaffected(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()
	fx := setupTemplateFixture(ctx, t, ts)

	// A structured form sent where no template exists is rejected, but ordinary
	// memos in the space keep working.
	_, err := ts.Service.CreateMemo(fx.memberCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "ordinary", Space: &fx.spaceName, Visibility: apipb.Visibility_SPACE,
	}})
	require.NoError(t, err)
	_, err = ts.Service.CreateMemo(fx.memberCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "with form", Space: &fx.spaceName, Visibility: apipb.Visibility_SPACE,
		StructuredForm: validForm(1),
	}})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// An unassigned memo never needs a form even though the user is in a space.
	_, err = ts.Service.CreateMemo(fx.memberCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "personal note", Visibility: apipb.Visibility_PRIVATE,
	}})
	require.NoError(t, err)
}
