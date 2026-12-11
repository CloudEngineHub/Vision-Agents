package controller

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
)

// refusal returns a 400 validation_failed for one body field. It is used when only the stored
// connector can say the field is wrong. path is the field's key in exception_fields.
func refusal(refused *field.Error, path string) apierr.APIError {
	return apierr.ValidationFailed(field.List(refused).Prefix("body").Error()).
		WithExceptionFields(map[string]string{path: refused.Message})
}
