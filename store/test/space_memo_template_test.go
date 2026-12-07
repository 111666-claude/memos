package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

func templatePayload(title string) *storepb.SpaceMemoTemplatePayload {
	return &storepb.SpaceMemoTemplatePayload{
		Title: title,
		Fields: []*storepb.SpaceMemoTemplatePayload_Field{
			{Key: "handover", Title: "Handover person", Kind: storepb.SpaceMemoTemplatePayload_Field_TEXT, Required: true},
			{
				Key: "severity", Title: "Severity", Kind: storepb.SpaceMemoTemplatePayload_Field_SINGLE_CHOICE,
				Required: true, Options: []string{"low", "high"},
			},
		},
	}
}

func TestSpaceMemoTemplateVersioning(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, err := ts.CreateUser(ctx, &store.User{Username: "tpl-owner", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)
	space, err := ts.CreateSpace(ctx, &store.Space{UID: "tpl-space", Title: "Template Space"}, owner.ID)
	require.NoError(t, err)

	// No template yet: get is nil and list is empty.
	missing, err := ts.GetSpaceMemoTemplate(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID})
	require.NoError(t, err)
	require.Nil(t, missing)
	versions, err := ts.ListSpaceMemoTemplates(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID})
	require.NoError(t, err)
	require.Empty(t, versions)

	first, err := ts.CreateSpaceMemoTemplate(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, UID: "tpl-uid-1", Payload: templatePayload("Duty v1"),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), first.Version)
	require.Equal(t, "tpl-uid-1", first.UID)
	require.Equal(t, "Duty v1", first.Payload.Title)

	// A second create is rejected: one template per space.
	_, err = ts.CreateSpaceMemoTemplate(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, UID: "tpl-uid-2", Payload: templatePayload("Duty dup"),
	})
	require.ErrorIs(t, err, store.ErrMemoTemplateAlreadyExists)

	second, err := ts.AddSpaceMemoTemplateVersion(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, Payload: templatePayload("Duty v2"),
	}, 1)
	require.NoError(t, err)
	require.Equal(t, int64(2), second.Version)
	// The UID stays stable across versions.
	require.Equal(t, "tpl-uid-1", second.UID)
	require.Equal(t, "Duty v2", second.Payload.Title)

	// Current version is the highest; exact versions remain readable.
	current, err := ts.GetSpaceMemoTemplate(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID})
	require.NoError(t, err)
	require.Equal(t, int64(2), current.Version)
	firstVersion := int64(1)
	old, err := ts.GetSpaceMemoTemplate(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID, Version: &firstVersion})
	require.NoError(t, err)
	require.Equal(t, "Duty v1", old.Payload.Title)

	all, err := ts.ListSpaceMemoTemplates(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID})
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.Equal(t, int64(2), all[0].Version)
	require.Equal(t, int64(1), all[1].Version)
}

func TestSpaceMemoTemplateOptimisticConflict(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, err := ts.CreateUser(ctx, &store.User{Username: "tpl-race", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)
	space, err := ts.CreateSpace(ctx, &store.Space{UID: "tpl-race-space", Title: "Race Space"}, owner.ID)
	require.NoError(t, err)

	_, err = ts.CreateSpaceMemoTemplate(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, UID: "race-uid", Payload: templatePayload("v1"),
	})
	require.NoError(t, err)

	// One update advances the version; a second caller basing its edit on the
	// same version must lose.
	_, err = ts.AddSpaceMemoTemplateVersion(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, Payload: templatePayload("v2"),
	}, 1)
	require.NoError(t, err)
	_, err = ts.AddSpaceMemoTemplateVersion(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, Payload: templatePayload("v2-loser"),
	}, 1)
	require.ErrorIs(t, err, store.ErrMemoTemplateVersionConflict)

	// Retrying against the new current version succeeds.
	third, err := ts.AddSpaceMemoTemplateVersion(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, Payload: templatePayload("v3"),
	}, 2)
	require.NoError(t, err)
	require.Equal(t, int64(3), third.Version)

	// Updating a space that never had a template reports not found.
	otherSpace, err := ts.CreateSpace(ctx, &store.Space{UID: "tpl-other-space", Title: "Other"}, owner.ID)
	require.NoError(t, err)
	_, err = ts.AddSpaceMemoTemplateVersion(ctx, &store.SpaceMemoTemplate{
		SpaceID: otherSpace.ID, Payload: templatePayload("x"),
	}, 1)
	require.ErrorIs(t, err, store.ErrMemoTemplateNotFound)
}

func TestSpaceMemoTemplateDeletedWithSpace(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, err := ts.CreateUser(ctx, &store.User{Username: "tpl-del", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)
	space, err := ts.CreateSpace(ctx, &store.Space{UID: "tpl-del-space", Title: "Delete Space"}, owner.ID)
	require.NoError(t, err)
	_, err = ts.CreateSpaceMemoTemplate(ctx, &store.SpaceMemoTemplate{
		SpaceID: space.ID, UID: "del-uid", Payload: templatePayload("v1"),
	})
	require.NoError(t, err)

	_, err = ts.DeleteSpace(ctx, &store.DeleteSpace{ID: space.ID, ActorUserID: owner.ID})
	require.NoError(t, err)

	versions, err := ts.ListSpaceMemoTemplates(ctx, &store.FindSpaceMemoTemplate{SpaceID: &space.ID})
	require.NoError(t, err)
	require.Empty(t, versions)
}
