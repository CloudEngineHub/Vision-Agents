package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
)

// UpdateSessionRequest is what changes about one session. A field left out is left as it is.
type UpdateSessionRequest struct {
	Title              *string         `json:"title,omitempty"`
	Description        *string         `json:"description,omitempty"`
	Custom             *map[string]any `json:"custom,omitempty" doc:"Your own data about the session. It replaces all stored data. With an empty object, the session has no custom data."`
	Pinned             *bool           `json:"pinned,omitempty" doc:"The pin state of the session: true pins it, and false unpins it. A second pin does not change the time of the first pin. A pin does not change the place of the session in a last_message_at sort. An incognito session cannot be pinned."`
	Llm                *string         `json:"llm,omitempty" doc:"The LLM, as provider/model or a capability shortcut." serverside:"true"`
	Stt                *string         `json:"stt,omitempty" serverside:"true"`
	Tts                *string         `json:"tts,omitempty" serverside:"true"`
	Sts                *string         `json:"sts,omitempty" doc:"The speech-to-speech model. If you set it, the session is native and uses no stt, llm or tts, even if the agent config sets them. With an empty string, the session uses stt, llm and tts again." serverside:"true"`
	Voice              *string         `json:"voice,omitempty" doc:"The voice of the agent: the voice ID of a provider, or the ID or name of one of your own voices. Add the prefix \"custom:\" to use only your own voices. A speech-to-speech session uses the voice name of the vendor, for example marin at OpenAI. With an empty string, the session uses the default voice of the provider." serverside:"true"`
	Thinking           *string         `json:"thinking,omitempty" enum:"none,minimal,low,medium,high,max" serverside:"true"`
	Temperature        *float64        `json:"temperature,omitempty" serverside:"true"`
	MaxOutputTokens    *int            `json:"max_output_tokens,omitempty" serverside:"true"`
	Verbosity          *string         `json:"verbosity,omitempty" enum:"low,medium,high" serverside:"true"`
	MaxDurationSeconds *int            `json:"max_duration_seconds,omitempty" minimum:"0" doc:"Maximum duration of a voice call on this session in seconds, measured from when voice started. 0 means unlimited and cancels any active duration timer. Server-side only: a device sending it is refused with a 403." serverside:"true"`
}

func (*UpdateSessionRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The fields to change in a session. If you do not set a field, its stored value does not change."
	// Rendered as a plain integer, as it was always declared, so the clients keep the type they had.
	schema.Properties["max_output_tokens"].Format = ""
	schema.Properties["max_duration_seconds"].Format = ""
	return schema
}

type updateSessionRequest struct {
	ID   string `path:"id" doc:"The ID of the session."`
	Body UpdateSessionRequest
}

type sessionResponse struct {
	Body Session
}

func (s *Server) registerSessionUpdate(route *apirouting.Router) {
	route.Patch("/agents/sessions/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateSession",
		Summary:     "Update a session",
		Description: "Changes the title, description, custom data, pinned state, models or voice of the session. " +
			"The agent config does not change. For a session that ended, and for a client device, only title, " +
			"description, custom and pinned can change. If a client device sets models or voice, the response " +
			"is a 403. New models apply from the next turn. If a new model does not route, " +
			"the request fails and nothing changes. If the session has episode cards and you set a " +
			"speech-to-speech model, the response is a 400 carded_session_to_native. If you set title or description, the router " +
			"does not make a title for the conversation. With the prefix \"custom:\" in voice, the router refuses a name that is not one of your voices. " +
			"Without the prefix, the router passes such a name to the voice library of the provider. A client device can call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The updated session"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.updateSession))
}

// updateSession renames, relabels or moves one session onto other models. A session that
// ended can only be renamed and relabelled, and a device can only rename and relabel.
func (s *Server) updateSession(ctx context.Context, request *updateSessionRequest) (*sessionResponse, error) {
	found, failure := s.storedOrLiveSession(ctx, request.ID)
	if failure == nil && found.Live != nil && !canReadSession(ctx, found.Live.Spec()) {
		failure = sessionNotFound(request.ID)
	}
	if failure != nil {
		return nil, failure
	}

	body := request.Body
	settings, moving := toSessionSettings(body)
	// Refused before anything is changed, so a request that cannot be pinned changes nothing.
	if body.Pinned != nil && found.Live != nil && (s.store == nil || !found.Live.Recorded()) {
		return nil, errUnrecordedPin
	}
	labels := session.Labels{Title: body.Title, Description: body.Description, Custom: body.Custom}

	if found.Live == nil {
		if moving || body.MaxDurationSeconds != nil {
			return nil, invalidRequest(fmt.Sprintf(
				"the session with ID %q ended: change only title, description, custom and pinned", quote.Value(request.ID)))
		}
		row := *found.Stored
		// A pin alone is not a change to the conversation, so it leaves the row's
		// updated_at where it was: only a label moves it.
		if labels.Title != nil || labels.Description != nil || labels.Custom != nil {
			row.Title = override(row.Title, body.Title)
			row.Description = override(row.Description, body.Description)
			row.Custom = override(row.Custom, body.Custom)
			if err := s.store.Sessions.Describe(ctx, row.CustomerID, row.ID, row.Title, row.Description,
				value(body.Custom)); err != nil {
				return nil, err
			}
		}
		if body.Pinned != nil {
			pinnedAt, err := s.store.Sessions.Pin(ctx, row.CustomerID, row.ID, *body.Pinned, time.Now().UTC())
			if err != nil {
				return nil, err
			}
			row.PinnedAt = pinnedAt
		}
		call, err := s.latestCall(ctx, row)
		if err != nil {
			return nil, err
		}
		return &sessionResponse{Body: renderStoredSession(ctx, row, call)}, nil
	}

	live := found.Live
	if moving {
		if err := live.SetSettings(ctx, settings); err != nil {
			return nil, settingsRefused(ctx, err, body.Stt, body.Tts)
		}
	}
	if body.MaxDurationSeconds != nil {
		live.SetMaxDuration(time.Duration(*body.MaxDurationSeconds) * time.Second)
	}
	if labels.Title != nil || labels.Description != nil || labels.Custom != nil {
		live.Describe(ctx, labels)
	}
	rendered := renderSession(ctx, live)
	if body.Pinned != nil {
		pinnedAt, err := s.sessions.Pin(ctx, live, *body.Pinned)
		if errors.Is(err, session.ErrNotRecorded) {
			return nil, errUnrecordedPin
		}
		if err != nil {
			return nil, err
		}
		rendered.PinnedAt = pinnedAt
	} else {
		rendered.PinnedAt = s.livePinnedAt(ctx, live)
	}
	return &sessionResponse{Body: rendered}, nil
}

// errUnrecordedPin refuses to pin a session nothing records: a pin is kept on the session's
// row, and an incognito session has none.
var errUnrecordedPin = invalidRequest("a session that is not stored cannot be pinned")

// livePinnedAt is when a running session was pinned, nil for one that is not. A pin is kept
// on the session's row, which a running session does not carry, so it is read from there. A
// row not written yet is a session nobody has pinned.
func (s *Server) livePinnedAt(ctx context.Context, live *session.Session) *time.Time {
	if s.store == nil || !live.Recorded() {
		return nil
	}
	row, err := s.store.Sessions.Get(ctx, live.Spec().CustomerID, live.ID())
	if err != nil {
		return nil
	}
	return row.PinnedAt
}

// toSessionSettings reads the models and voice an update asks for, and reports whether it asks
// for any.
func toSessionSettings(body UpdateSessionRequest) (session.Settings, bool) {
	settings := session.Settings{
		LLM: body.Llm, STT: body.Stt, TTS: body.Tts, STS: body.Sts,
		Voice: body.Voice, Temperature: body.Temperature, MaxOutputTokens: body.MaxOutputTokens,
		Thinking: body.Thinking, Verbosity: body.Verbosity,
	}
	return settings, settings != session.Settings{}
}
