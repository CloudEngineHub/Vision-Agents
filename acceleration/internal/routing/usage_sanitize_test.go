package routing

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

func TestTagsValidateRejectsNUL(t *testing.T) {
	err := (Tags{"env": "prod\x00drop"}).Validate()
	if err == nil {
		t.Fatal("expected Tags.Validate to reject NUL byte in tag value")
	}
	if !strings.Contains(err.Error(), `the value of the tag "env" cannot contain a NUL character`) {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := (Tags{"env": "prod"}).Validate(); err != nil {
		t.Fatalf("expected clean tags to pass, got %v", err)
	}
}

func TestEventOfDropsInvalidStoredUserID(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := store.Request{
		UsageID:        uuid.New(),
		Modality:       "llm",
		CustomerID:     "app-1",
		OrganizationID: "org-1",
		APIKey:         "key-1",
		UserID:         "auth0|legacy-user",
		AgentID:        "agent-1",
		CallID:         "call-1",
		SessionID:      "sess-1",
		Provider:       "openai",
		Model:          "gpt-4o",
		StartedAt:      now,
		InputTokens:    100,
		Billable:       true,
		Success:        true,
		Tags:           map[string]string{"env": "prod"},
	}

	ev := eventOf(row, "router:test")
	if err := ev.Check(now); err != nil {
		t.Fatalf("expected event to pass usage.Event.Check, got %v", err)
	}
	if ev.UserID != "" {
		t.Fatalf("expected invalid stored user_id to be dropped on event, got %q", ev.UserID)
	}

	row.UserID = strings.Repeat("u", usage.MaxIDLength+1)
	ev = eventOf(row, "router:test")
	if err := ev.Check(now); err != nil {
		t.Fatalf("expected event with overlong stored user_id to pass usage.Event.Check, got %v", err)
	}
	if ev.UserID != "" {
		t.Fatalf("expected overlong stored user_id to be dropped on event, got %q", ev.UserID)
	}
}
