// Package memotemplate holds the transport-independent rules for Space memo
// templates: what a well-formed template version looks like and how a memo's
// structured form is checked against one version. The service layer maps the
// sentinel errors here to gRPC status codes.
package memotemplate

import (
	"regexp"
	"slices"
	"strings"

	"github.com/pkg/errors"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// Limits enforced on every template version.
const (
	// MaxFields bounds how many fields one version may declare.
	MaxFields = 20
	// MaxFieldTitleRunes bounds the display length of a field title.
	MaxFieldTitleRunes = 100
	// MaxOptionRunes bounds the length of a single choice option.
	MaxOptionRunes = 50
)

// Sentinel errors. Callers use errors.Is to map them onto transport codes.
var (
	// ErrEmptyTemplate means a version declares no usable fields.
	ErrEmptyTemplate = errors.New("memo template must declare at least one field")
	// ErrNoRequiredField means none of the declared fields is required.
	ErrNoRequiredField = errors.New("memo template must require at least one field")
	// ErrTooManyFields means the field count exceeds MaxFields.
	ErrTooManyFields = errors.New("memo template declares too many fields")
	// ErrInvalidFieldKey means a field key is missing or malformed.
	ErrInvalidFieldKey = errors.New("memo template field key must match ^[a-z][a-z0-9_]{0,31}$")
	// ErrDuplicateFieldKey means two fields share one key.
	ErrDuplicateFieldKey = errors.New("memo template field keys must be unique")
	// ErrInvalidFieldTitle means a field title is empty or too long.
	ErrInvalidFieldTitle = errors.New("memo template field title is required and at most 100 characters")
	// ErrInvalidKind means a field declares an unsupported kind.
	ErrInvalidKind = errors.New("memo template field kind must be TEXT or SINGLE_CHOICE")
	// ErrInvalidOptions means a choice field has no distinct options, or a text
	// field carries options, or an option is empty or too long.
	ErrInvalidOptions = errors.New("SINGLE_CHOICE fields need distinct non-empty options of at most 50 characters; TEXT fields carry none")
	// ErrStaleVersion means the form names a version other than the one being
	// validated against.
	ErrStaleVersion = errors.New("structured form targets an unexpected template version")
	// ErrMissingRequiredField means a required field has no non-empty value.
	ErrMissingRequiredField = errors.New("structured form is missing a required template field")
	// ErrUnknownField means the form names a key the version does not declare.
	ErrUnknownField = errors.New("structured form contains an unknown template field")
	// ErrIllegalOption means a choice value is not one of the field options.
	ErrIllegalOption = errors.New("structured form value is not one of the field options")
)

var fieldKeyMatcher = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ValidateTemplate checks a full template version definition. It returns the
// first problem it finds, or nil when the definition is valid.
func ValidateTemplate(payload *storepb.SpaceMemoTemplatePayload) error {
	if payload == nil || len(payload.Fields) == 0 {
		return ErrEmptyTemplate
	}
	if len(payload.Fields) > MaxFields {
		return ErrTooManyFields
	}

	seenKeys := make(map[string]struct{}, len(payload.Fields))
	hasRequired := false
	for _, field := range payload.Fields {
		if field == nil || !fieldKeyMatcher.MatchString(field.Key) {
			return ErrInvalidFieldKey
		}
		if _, exists := seenKeys[field.Key]; exists {
			return ErrDuplicateFieldKey
		}
		seenKeys[field.Key] = struct{}{}

		title := strings.TrimSpace(field.Title)
		if title == "" || len([]rune(title)) > MaxFieldTitleRunes {
			return ErrInvalidFieldTitle
		}

		if field.Required {
			hasRequired = true
		}

		switch field.Kind {
		case storepb.SpaceMemoTemplatePayload_Field_TEXT:
			if len(field.Options) != 0 {
				return ErrInvalidOptions
			}
		case storepb.SpaceMemoTemplatePayload_Field_SINGLE_CHOICE:
			if err := validateOptions(field.Options); err != nil {
				return err
			}
		default:
			return ErrInvalidKind
		}
	}
	if !hasRequired {
		return ErrNoRequiredField
	}
	return nil
}

func validateOptions(options []string) error {
	if len(options) == 0 {
		return ErrInvalidOptions
	}
	seen := make(map[string]struct{}, len(options))
	for _, option := range options {
		trimmed := strings.TrimSpace(option)
		if trimmed == "" || len([]rune(trimmed)) > MaxOptionRunes {
			return ErrInvalidOptions
		}
		if _, exists := seen[trimmed]; exists {
			return ErrInvalidOptions
		}
		seen[trimmed] = struct{}{}
	}
	return nil
}

// ValidateForm checks submitted values against one concrete template version.
// expectedVersion is the version the resolved template row carries; the form
// must name that exact version. Values are matched on the trimmed form.
func ValidateForm(form *storepb.MemoPayload_StructuredForm, template *store.SpaceMemoTemplate) error {
	if form == nil {
		return ErrMissingRequiredField
	}
	if template == nil {
		return ErrStaleVersion
	}
	if form.Version != template.Version {
		return ErrStaleVersion
	}
	payload := template.Payload
	if payload == nil {
		return ErrStaleVersion
	}

	values := form.Values
	for key := range values {
		if !slices.ContainsFunc(payload.Fields, func(field *storepb.SpaceMemoTemplatePayload_Field) bool {
			return field != nil && field.Key == key
		}) {
			return ErrUnknownField
		}
	}

	for _, field := range payload.Fields {
		value := strings.TrimSpace(values[field.Key])
		if field.Required && value == "" {
			return errors.Wrapf(ErrMissingRequiredField, "field %q", field.Key)
		}
		if value == "" {
			continue
		}
		if field.Kind == storepb.SpaceMemoTemplatePayload_Field_SINGLE_CHOICE && !slices.Contains(field.Options, value) {
			return errors.Wrapf(ErrIllegalOption, "field %q", field.Key)
		}
	}
	return nil
}

// NormalizeValues trims every submitted value and drops empty optional
// entries, returning a new map ready to persist. It assumes the form already
// passed ValidateForm.
func NormalizeValues(values map[string]string) map[string]string {
	if len(values) == 0 {
		return map[string]string{}
	}
	normalized := make(map[string]string, len(values))
	for key, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			normalized[key] = trimmed
		}
	}
	return normalized
}
