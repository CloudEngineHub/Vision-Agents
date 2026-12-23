package agentconfig

import (
	"errors"
	"fmt"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// ModelSource is where the stt or tts that a refusal is about came from. It decides what the
// message tells the caller to change.
type ModelSource int

const (
	// ModelOfRequest is a model that the field of the request holds.
	ModelOfRequest ModelSource = iota
	// ModelOfConfig is the model of the agent config that the field of the request names.
	ModelOfConfig
	// ModelOfSession is the model that a running session holds, from its agent config or set on
	// the session itself. The field of the request can replace it.
	ModelOfSession
)

// ModelRefusal returns the 400 `validation_failed` for an stt or a tts that names no model or
// shortcut of this deployment (`agent.UnknownModelError`), and false for any other error. `at` is
// the request field that set the model, and from says where the model came from.
func ModelRefusal(err error, at string, from ModelSource) (apierr.APIError, bool) {
	refused, ok := errors.AsType[*agent.UnknownModelError](err)
	unknown, named := errors.AsType[*routing.UnknownTargetError](err)
	if !ok || !named {
		return apierr.APIError{}, false
	}
	model := refused.Model
	message := unknown.Error()
	switch from {
	case ModelOfConfig:
		change := fmt.Sprintf("change %s in the agent config", model)
		message = modelMessage(model, "agent config", *unknown, change,
			func(instead string) string { return fmt.Sprintf("%s to %q", change, instead) })
	case ModelOfSession:
		message = modelMessage(model, "session", *unknown, "send "+model,
			func(instead string) string { return fmt.Sprintf("send %q as %s", instead, model) })
	}
	return apierr.ValidationFailed(field.List(field.Invalid(at, message, nil)).Prefix("body").Error()).
		WithExceptionFields(map[string]string{at: message}), true
}

// modelMessage tells the caller that the model of the agent config or of the session (holder)
// is unknown, and what to do. change is the instruction. changeTo builds the instruction for the
// model that replaces a retired one.
func modelMessage(model, holder string, unknown routing.UnknownTargetError, change string, changeTo func(instead string) string) string {
	if unknown.Instead != "" {
		return fmt.Sprintf("the %s model %q of the %s is retired: %s", model, unknown.Target, holder, changeTo(unknown.Instead))
	}
	return fmt.Sprintf("the %s model %q of the %s does not exist: %s", model, quote.Value(unknown.Target), holder, change)
}
