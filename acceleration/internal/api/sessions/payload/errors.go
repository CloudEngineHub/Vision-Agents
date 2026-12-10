package payload

import "github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"

// ErrAnonymousConversation refuses conversation_id to a caller whose user id nobody checked.
var ErrAnonymousConversation = apierr.Forbidden("an anonymous caller cannot set conversation_id: " +
	"use the session ID to continue the conversation")
