package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// behind reports whether high is below after in a range both name: the log history went back.
func behind(high, after store.AgentLogMark) bool {
	for part, id := range after {
		if top, ok := high[part]; ok && top < id {
			return true
		}
	}
	return false
}

func (s *Server) logFilter(w http.ResponseWriter, r *http.Request) (string, store.AgentLogFilter, bool) {
	customer, ok := CustomerFrom(r.Context())
	if !ok {
		writeError(w, errMissingCustomer)
		return "", store.AgentLogFilter{}, false
	}
	if s.refuseClientSide(w, r) {
		return "", store.AgentLogFilter{}, false
	}
	if s.store == nil {
		writeError(w, unavailable("this deployment cannot store logs"))
		return "", store.AgentLogFilter{}, false
	}
	q := r.URL.Query()
	f := store.AgentLogFilter{ConfigID: q.Get("config_id"), SessionID: q.Get("session_id"), UserID: q.Get("user_id"), Search: q.Get("q"), Severity: q.Get("severity"), Limit: 250}
	// The least serious level to show, not the only one: `warn` is how a reader
	// asks for the problems without the running commentary.
	if f.Severity != "" && f.Severity != "error" && f.Severity != "warn" && f.Severity != "info" {
		writeError(w, invalidRequest(`severity must be "error", "warn" or "info"`))
		return customer, f, false
	}
	if len(f.Search) > 256 {
		writeError(w, invalidRequest("q must have 256 bytes or fewer"))
		return customer, f, false
	}
	if q.Get("source") != "" {
		for _, v := range strings.Split(q.Get("source"), ",") {
			if v != "user" && v != "agent" && v != "tool" && v != "system" {
				writeError(w, invalidRequest(`each source must be "user", "agent", "tool" or "system"`))
				return customer, f, false
			}
			f.Sources = append(f.Sources, v)
		}
	}
	for key, target := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if q.Get(key) != "" {
			v, err := time.Parse(time.RFC3339Nano, q.Get(key))
			if err != nil {
				writeError(w, invalidRequest(key+" must be an RFC 3339 time"))
				return customer, f, false
			}
			*target = v
		}
	}
	if !f.To.IsZero() && !f.From.IsZero() && !f.To.After(f.From) {
		writeError(w, invalidRequest("to must be after from"))
		return customer, f, false
	}
	if q.Get("limit") != "" {
		v, err := strconv.Atoi(q.Get("limit"))
		if err != nil || v < 1 || v > 250 {
			writeError(w, invalidRequest("limit must be between 1 and 250"))
			return customer, f, false
		}
		f.Limit = v
	}
	if shard := s.answeringShard(); shard != "" {
		w.Header().Set(shardHeader, shard)
	}
	return customer, f, true
}
func logJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(value)
}
func (s *Server) listAgentLogs(w http.ResponseWriter, r *http.Request) {
	customer, f, ok := s.logFilter(w, r)
	if !ok {
		return
	}
	before, err := store.ParseAgentLogCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		writeError(w, invalidRequest("cursor must be the next_cursor of a page of this list"))
		return
	}
	high, err := s.store.AgentLogs.HighWater(r.Context(), customer)
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	f.Before = high.Above()
	for part, id := range before {
		if bound, ok := f.Before[part]; ok && id > 0 && id < bound {
			f.Before[part] = id
		}
	}
	limit := f.Limit
	f.Limit++
	rows, err := s.store.AgentLogs.Select(r.Context(), customer, f)
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	next := ""
	if more {
		next = rows[len(rows)-1].Cursor
	}
	logJSON(w, map[string]any{"items": rows, "has_more": more, "next_cursor": next, "resume_cursor": high.Cursor(), "dropped_logs": s.store.LogDrops.Load(), "coverage": "The router records logs only from the release that added them. The history of an earlier session can have more events."})
}

func agentLogNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the log with ID %q does not exist", quote.Value(id)))
}

func (s *Server) getAgentLog(w http.ResponseWriter, r *http.Request) {
	customer, _, ok := s.logFilter(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, invalidRequest("id must be an integer, 1 or higher"))
		return
	}
	entry, err := s.store.AgentLogs.Get(r.Context(), customer, id)
	if errors.Is(err, store.ErrNoAgentLog) {
		writeError(w, agentLogNotFound(r.PathValue("id")))
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	logJSON(w, publicLog(entry))
}

// checksFailed is what a failed request of the decision model says in place of the
// provider's own error, which names the provider and can name the model.
const checksFailed = "the guardrail and turn-taking checks failed: to know why, give the request_id to Stream support"

// publicLog is a log row as its app reads it. A request of the decision model is named by
// checksLabel instead of its provider and model, which the router picks for its own checks,
// and its failure by checksFailed; the stored row keeps them for support, as a turn's
// guardrail check does.
func publicLog(entry store.AgentLog) store.AgentLog {
	label := checksLabelFor(store.RequestLogModality(entry))
	if label == "" || entry.Details == nil {
		return entry
	}
	delete(entry.Details, "provider")
	delete(entry.Details, "model")
	entry.Details["label"] = label
	if message, _ := entry.Details["error_message"].(string); message != "" {
		entry.Details["error_message"] = checksFailed
	}
	return entry
}
func (s *Server) streamAgentLogs(w http.ResponseWriter, r *http.Request) {
	customer, f, ok := s.logFilter(w, r)
	if !ok {
		return
	}
	cursor := r.Header.Get("Last-Event-ID")
	if cursor == "" {
		cursor = r.URL.Query().Get("cursor")
	}
	after, err := store.ParseAgentLogCursor(cursor)
	if err != nil || cursor == "" {
		writeError(w, invalidRequest("the request must have a resume_cursor in the Last-Event-ID header or in the cursor query parameter"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	send := func(event string, mark store.AgentLogMark, data any) error {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		raw, _ := json.Marshal(data)
		if _, err := fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", mark.Cursor(), event, raw); err != nil {
			return err
		}
		return controller.Flush()
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		high, err := s.store.AgentLogs.HighWater(r.Context(), customer)
		if err != nil {
			// A reader that left ends it; anything else is the database's, for the access line.
			if r.Context().Err() == nil {
				recordFailure(r.Context(), err, stack.Trace(err))
			}
			return
		}
		if behind(high, after) {
			_ = send("reset", high, map[string]string{"message": "The log history changed. Load the logs again."})
			return
		}
		f.After = after
		f.Before = high.Above()
		f.Forward = true
		f.Limit = 250
		rows, err := s.store.AgentLogs.Select(r.Context(), customer, f)
		if err != nil {
			// A reader that left ends it; anything else is the database's, for the access line.
			if r.Context().Err() == nil {
				recordFailure(r.Context(), err, stack.Trace(err))
			}
			return
		}
		if len(rows) > 0 {
			after = rows[len(rows)-1].Mark
			if err := send("logs", after, rows); err != nil {
				return
			}
		}
		if len(rows) == 250 {
			continue
		}
		after = high
		if err := send("checkpoint", after, map[string]any{"dropped_logs": s.store.LogDrops.Load()}); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}
