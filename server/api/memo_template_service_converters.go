package api

import (
	"maps"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

func convertMemoTemplateFromStore(spaceUID string, template *store.SpaceMemoTemplate) *apipb.MemoTemplate {
	if template == nil {
		return nil
	}
	return &apipb.MemoTemplate{
		Name:       buildMemoTemplateName(spaceUID, template.Version),
		Parent:     SpaceNamePrefix + spaceUID,
		Uid:        template.UID,
		Version:    template.Version,
		Title:      template.Payload.GetTitle(),
		Fields:     convertMemoTemplateFieldsFromStore(template.Payload.GetFields()),
		CreateTime: timestamppb.New(time.Unix(template.CreatedTs, 0)),
	}
}

func convertMemoTemplateFieldsFromStore(fields []*storepb.SpaceMemoTemplatePayload_Field) []*apipb.MemoTemplateField {
	converted := make([]*apipb.MemoTemplateField, 0, len(fields))
	for _, field := range fields {
		if field == nil {
			continue
		}
		converted = append(converted, &apipb.MemoTemplateField{
			Key:      field.Key,
			Title:    field.Title,
			Kind:     convertMemoTemplateFieldKindFromStore(field.Kind),
			Required: field.Required,
			Options:  field.Options,
		})
	}
	return converted
}

func convertMemoTemplateFieldKindFromStore(kind storepb.SpaceMemoTemplatePayload_Field_Kind) apipb.MemoTemplateField_Kind {
	switch kind {
	case storepb.SpaceMemoTemplatePayload_Field_TEXT:
		return apipb.MemoTemplateField_TEXT
	case storepb.SpaceMemoTemplatePayload_Field_SINGLE_CHOICE:
		return apipb.MemoTemplateField_SINGLE_CHOICE
	default:
		return apipb.MemoTemplateField_KIND_UNSPECIFIED
	}
}

func convertMemoTemplatePayloadToStore(input *apipb.MemoTemplate) *storepb.SpaceMemoTemplatePayload {
	if input == nil {
		return nil
	}
	payload := &storepb.SpaceMemoTemplatePayload{Title: input.Title}
	for _, field := range input.Fields {
		if field == nil {
			continue
		}
		payload.Fields = append(payload.Fields, &storepb.SpaceMemoTemplatePayload_Field{
			Key:      field.Key,
			Title:    field.Title,
			Kind:     convertMemoTemplateFieldKindToStore(field.Kind),
			Required: field.Required,
			Options:  field.Options,
		})
	}
	return payload
}

func convertMemoTemplateFieldKindToStore(kind apipb.MemoTemplateField_Kind) storepb.SpaceMemoTemplatePayload_Field_Kind {
	switch kind {
	case apipb.MemoTemplateField_TEXT:
		return storepb.SpaceMemoTemplatePayload_Field_TEXT
	case apipb.MemoTemplateField_SINGLE_CHOICE:
		return storepb.SpaceMemoTemplatePayload_Field_SINGLE_CHOICE
	default:
		return storepb.SpaceMemoTemplatePayload_Field_KIND_UNSPECIFIED
	}
}

func convertStructuredFormFromStore(form *storepb.MemoPayload_StructuredForm) *apipb.StructuredForm {
	if form == nil {
		return nil
	}
	return &apipb.StructuredForm{
		Version: form.Version,
		Values:  form.Values,
	}
}

func convertStructuredFormToStore(form *apipb.StructuredForm, templateUID string) *storepb.MemoPayload_StructuredForm {
	if form == nil {
		return nil
	}
	values := make(map[string]string, len(form.Values))
	maps.Copy(values, form.Values)
	return &storepb.MemoPayload_StructuredForm{
		TemplateUid: templateUID,
		Version:     form.Version,
		Values:      values,
	}
}
