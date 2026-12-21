package llm

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// Capabilities is what one model accepts.
//
// Reasoning levels are the reason this exists. They differ per model and do not map onto
// each other -- one model's minimal is another's none, and only the newest take max -- so
// rather than invent a common scale that would be wrong everywhere, each model declares
// the words it answers to and a request naming anything else is refused.
type Capabilities struct {
	// ReasoningEfforts are the efforts this model accepts. Empty means it does not
	// reason, and a request asking it to is refused.
	ReasoningEfforts []string
	// DefaultEffort is what the provider uses when a request names none.
	DefaultEffort string
	// ThinksOnlyWhenAsked reports that the model is not thinking and a request naming an
	// effort switches thinking on for itself. Without a ladder that is thinking in full,
	// whatever rung was named.
	ThinksOnlyWhenAsked bool
	// StreamsReasoning reports whether the model emits ReasoningTextDelta events before
	// its answer. A caller on the live path uses it to decide whether to wait for the
	// first OutputTextDelta or to show thinking in the meantime.
	StreamsReasoning bool
	// Verbosities are the text verbosity levels this model accepts. Empty means it takes
	// none and the field is dropped.
	Verbosities []string
	// ToolChoices are the tool choices this model honours. Empty means it honours them all.
	// A provider that would quietly answer required as auto lists only what it keeps, so
	// a request that depends on the rest is refused rather than weakened.
	ToolChoices []string
	// Store reports whether the provider keeps a response for a later one to continue
	// from, which is what makes PreviousResponseID mean anything.
	Store bool
	// Conversations reports whether the provider holds conversations of its own.
	Conversations bool
	// PromptCacheKey reports whether the provider buckets its cache by a key the caller
	// chooses.
	PromptCacheKey bool
	// CacheTTLs are the cache lifetimes the provider accepts. Empty means it caches on
	// its own terms or not at all, and a requested TTL is dropped.
	CacheTTLs []time.Duration
	// InputModalities are the input kinds this model accepts besides text, e.g. "image".
	// Empty means text-only, and input carrying anything else is refused.
	InputModalities []string
	// JSONSchema reports whether the model holds its answer to a strict JSON Schema.
	// Without it a schema is dropped and the answer is asked for as a JSON object, which
	// is what every JSON caller had before schemas and what it still checks for itself.
	JSONSchema bool
}

// Validate reports whether a request asks for something this model does not do.
//
// It is checked before the request goes out rather than after it comes back, because a
// provider's own answer to an unknown reasoning effort is a 400 halfway through a phone
// call.
func (c Capabilities) Validate(params ResponseParams) error {
	if effort := params.Reasoning.Effort; effort != "" {
		if len(c.ReasoningEfforts) == 0 {
			return stack.Wrap(fmt.Errorf("reasoning_effort %q must not be set for a model that does not reason", quote.Value(effort)))
		}
		if !slices.Contains(c.ReasoningEfforts, effort) {
			return stack.Wrap(fmt.Errorf("reasoning_effort %q must be one of %q", quote.Value(effort), c.ReasoningEfforts))
		}
	}
	if verbosity := params.Text.Verbosity; verbosity != "" && len(c.Verbosities) > 0 {
		if !slices.Contains(c.Verbosities, verbosity) {
			return stack.Wrap(fmt.Errorf("verbosity %q must be one of %q", quote.Value(verbosity), c.Verbosities))
		}
	}
	if choice := params.ToolChoice; choice != "" && len(c.ToolChoices) > 0 && !slices.Contains(c.ToolChoices, choice) {
		return stack.Wrap(fmt.Errorf("tool_choice %q must be one of %q", quote.Value(choice), c.ToolChoices))
	}
	if params.Conversation != "" && params.PreviousResponseID != "" {
		return stack.Wrap(errors.New("you cannot set both conversation and previous_response_id"))
	}
	// A provider that keeps nothing would answer from only the messages sent with the request.
	if params.PreviousResponseID != "" && !c.Store {
		return stack.Wrap(errors.New("previous_response_id must not be set for this model: include the whole conversation in the request"))
	}
	if params.Conversation != "" && !c.Conversations {
		return stack.Wrap(errors.New("conversation must not be set for this model: include the whole conversation in the request"))
	}
	for _, message := range params.Input {
		if message.Content != "" && len(message.Parts) > 0 {
			return stack.Wrap(errors.New("a message must not have both content and parts"))
		}
		if message.HasImage() && message.Role != User && message.Role != ToolResult {
			return stack.Wrap(errors.New("an image must be in a user message or a tool message"))
		}
		for _, part := range message.Parts {
			if part.Image != nil {
				if part.Text != "" {
					return stack.Wrap(errors.New("a content part must not have both text and an image"))
				}
				if err := part.Image.Validate(); err != nil {
					return err
				}
			}
		}
	}
	if params.HasImage() && !c.Accepts(ModalityImage) {
		return stack.Wrap(fmt.Errorf("the model does not accept %s input", ModalityImage))
	}
	return nil
}

// Schema is the schema to send with a request, or nil when it asked for none or this model
// takes none.
func (c Capabilities) Schema(text TextParams) *JSONSchema {
	if text.Format != FormatJSONSchema || !c.JSONSchema {
		return nil
	}
	return text.Schema
}

// Accepts reports whether this model takes that input kind. Text is implicit.
func (c Capabilities) Accepts(modality string) bool {
	if modality == "" || modality == "text" {
		return true
	}
	return slices.Contains(c.InputModalities, modality)
}

// Effort is the reasoning effort to send, which is the request's when it named one and the
// model's own default otherwise. It is empty for a model that does not reason.
func (c Capabilities) Effort(params ResponseParams) string {
	if len(c.ReasoningEfforts) == 0 {
		return ""
	}
	if params.Reasoning.Effort != "" {
		return params.Reasoning.Effort
	}
	return c.DefaultEffort
}

// OutputCaps is the most each model writes to one response that sets no cap, by model name.
type OutputCaps map[string]int64

// For is the cap of model. A model the table does not name gets the largest cap in it, so a
// reservation made from it still covers whatever that model writes.
func (caps OutputCaps) For(model string) int64 {
	if most, ok := caps[model]; ok {
		return most
	}
	return slices.Max(slices.Collect(maps.Values(caps)))
}
