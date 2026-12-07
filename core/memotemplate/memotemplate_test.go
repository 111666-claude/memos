package memotemplate

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

func sampleTemplate(version int64) *store.SpaceMemoTemplate {
	return &store.SpaceMemoTemplate{
		SpaceID: 1,
		UID:     "tpl-uid",
		Version: version,
		Payload: &storepb.SpaceMemoTemplatePayload{
			Title: "Duty record",
			Fields: []*storepb.SpaceMemoTemplatePayload_Field{
				{Key: "handover", Title: "Handover person", Kind: storepb.SpaceMemoTemplatePayload_Field_TEXT, Required: true},
				{Key: "incident", Title: "Incident number", Kind: storepb.SpaceMemoTemplatePayload_Field_TEXT, Required: false},
				{
					Key: "severity", Title: "Severity", Kind: storepb.SpaceMemoTemplatePayload_Field_SINGLE_CHOICE,
					Required: true, Options: []string{"low", "high"},
				},
			},
		},
	}
}

func TestValidateTemplate(t *testing.T) {
	t.Parallel()

	valid := sampleTemplate(1).Payload
	require.NoError(t, ValidateTemplate(valid))

	t.Run("empty template", func(t *testing.T) {
		require.ErrorIs(t, ValidateTemplate(nil), ErrEmptyTemplate)
		require.ErrorIs(t, ValidateTemplate(&storepb.SpaceMemoTemplatePayload{}), ErrEmptyTemplate)
	})

	t.Run("no required field", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		for _, field := range payload.Fields {
			field.Required = false
		}
		require.ErrorIs(t, ValidateTemplate(payload), ErrNoRequiredField)
	})

	t.Run("bad key", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		payload.Fields[0].Key = "Bad-Key"
		require.ErrorIs(t, ValidateTemplate(payload), ErrInvalidFieldKey)
	})

	t.Run("duplicate key", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		payload.Fields[1].Key = payload.Fields[0].Key
		require.ErrorIs(t, ValidateTemplate(payload), ErrDuplicateFieldKey)
	})

	t.Run("bad title", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		payload.Fields[0].Title = "   "
		require.ErrorIs(t, ValidateTemplate(payload), ErrInvalidFieldTitle)
	})

	t.Run("bad kind", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		payload.Fields[0].Kind = storepb.SpaceMemoTemplatePayload_Field_KIND_UNSPECIFIED
		require.ErrorIs(t, ValidateTemplate(payload), ErrInvalidKind)
	})

	t.Run("choice without options", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		payload.Fields[2].Options = nil
		require.ErrorIs(t, ValidateTemplate(payload), ErrInvalidOptions)
	})

	t.Run("text with options", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		payload.Fields[0].Options = []string{"x"}
		require.ErrorIs(t, ValidateTemplate(payload), ErrInvalidOptions)
	})

	t.Run("duplicate options", func(t *testing.T) {
		payload := sampleTemplate(1).Payload
		payload.Fields[2].Options = []string{"low", "low"}
		require.ErrorIs(t, ValidateTemplate(payload), ErrInvalidOptions)
	})

	t.Run("too many fields", func(t *testing.T) {
		payload := &storepb.SpaceMemoTemplatePayload{Title: "big"}
		for i := range MaxFields + 1 {
			payload.Fields = append(payload.Fields, &storepb.SpaceMemoTemplatePayload_Field{
				Key: fmt.Sprintf("k%02d", i), Title: "T",
				Kind: storepb.SpaceMemoTemplatePayload_Field_TEXT, Required: i == 0,
			})
		}
		require.ErrorIs(t, ValidateTemplate(payload), ErrTooManyFields)
	})
}

func TestValidateForm(t *testing.T) {
	t.Parallel()
	template := sampleTemplate(3)

	valid := &storepb.MemoPayload_StructuredForm{
		TemplateUid: "tpl-uid", Version: 3,
		Values: map[string]string{"handover": "Ada", "severity": "high", "incident": "  INC-9 "},
	}
	require.NoError(t, ValidateForm(valid, template))

	t.Run("missing required field", func(t *testing.T) {
		form := &storepb.MemoPayload_StructuredForm{Version: 3, Values: map[string]string{"severity": "high"}}
		require.ErrorIs(t, ValidateForm(form, template), ErrMissingRequiredField)
	})

	t.Run("blank required field", func(t *testing.T) {
		form := &storepb.MemoPayload_StructuredForm{
			Version: 3, Values: map[string]string{"handover": "  ", "severity": "low"},
		}
		require.ErrorIs(t, ValidateForm(form, template), ErrMissingRequiredField)
	})

	t.Run("illegal option", func(t *testing.T) {
		form := &storepb.MemoPayload_StructuredForm{
			Version: 3, Values: map[string]string{"handover": "Ada", "severity": "urgent"},
		}
		require.ErrorIs(t, ValidateForm(form, template), ErrIllegalOption)
	})

	t.Run("unknown key", func(t *testing.T) {
		form := &storepb.MemoPayload_StructuredForm{
			Version: 3, Values: map[string]string{"handover": "Ada", "severity": "low", "mystery": "x"},
		}
		require.ErrorIs(t, ValidateForm(form, template), ErrUnknownField)
	})

	t.Run("stale version", func(t *testing.T) {
		form := &storepb.MemoPayload_StructuredForm{
			Version: 2, Values: map[string]string{"handover": "Ada", "severity": "low"},
		}
		require.ErrorIs(t, ValidateForm(form, template), ErrStaleVersion)
	})

	t.Run("nil form", func(t *testing.T) {
		require.ErrorIs(t, ValidateForm(nil, template), ErrMissingRequiredField)
	})

	t.Run("optional empty is allowed", func(t *testing.T) {
		form := &storepb.MemoPayload_StructuredForm{
			Version: 3, Values: map[string]string{"handover": "Ada", "severity": "low"},
		}
		require.NoError(t, ValidateForm(form, template))
	})
}

func TestNormalizeValues(t *testing.T) {
	t.Parallel()
	got := NormalizeValues(map[string]string{"a": "  x ", "b": "", "c": "y"})
	require.Equal(t, map[string]string{"a": "x", "c": "y"}, got)
	require.Empty(t, NormalizeValues(nil))
}
