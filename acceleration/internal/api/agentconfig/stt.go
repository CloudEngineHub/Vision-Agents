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

// STTSource is where the stt that a refusal is about came from. It decides what the message tells
// the caller to change.
type STTSource int

const (
	// STTOfRequest is an stt that the field of the request holds.
	STTOfRequest STTSource = iota
	// STTOfConfig is the stt of the agent config that the field of the request names.
	STTOfConfig
	// STTOfSessionConfig is the stt of the agent config that a running session started from. The
	// field of the request can replace it.
	STTOfSessionConfig
)

// STTRefusal returns the 400 `validation_failed` for an stt that names no model or shortcut of this
// deployment (`agent.UnknownSTTError`), and false for any other error. `at` is the request field
// that set the stt, and from says where the stt came from.
func STTRefusal(err error, at string, from STTSource) (apierr.APIError, bool) {
	_, refused := errors.AsType[*agent.UnknownSTTError](err)
	unknown, named := errors.AsType[*routing.UnknownTargetError](err)
	if !refused || !named {
		return apierr.APIError{}, false
	}
	message := unknown.Error()
	switch from {
	case STTOfConfig:
		const change = "change stt in the agent config"
		message = configSTTMessage(*unknown, change,
			func(instead string) string { return fmt.Sprintf("%s to %q", change, instead) })
	case STTOfSessionConfig:
		message = configSTTMessage(*unknown, "send stt",
			func(instead string) string { return fmt.Sprintf("send %q as stt", instead) })
	}
	return apierr.ValidationFailed(field.List(field.Invalid(at, message, nil)).Prefix("body").Error()).
		WithExceptionFields(map[string]string{at: message}), true
}

// configSTTMessage tells the caller that the stt of the agent config is unknown, and what to do:
// change says it, and changeTo says it for the model that replaces a retired one.
func configSTTMessage(unknown routing.UnknownTargetError, change string, changeTo func(instead string) string) string {
	if unknown.Instead != "" {
		return fmt.Sprintf("the stt model %q of the agent config is retired: %s", unknown.Target, changeTo(unknown.Instead))
	}
	return fmt.Sprintf("the stt model %q of the agent config does not exist: %s", quote.Value(unknown.Target), change)
}
