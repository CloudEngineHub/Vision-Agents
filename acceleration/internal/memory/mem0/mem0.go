// Package mem0 stores an agent's memories in mem0's hosted platform.
//
// mem0 publishes no Go SDK, so this speaks its REST API directly: one call to hand a
// conversation over, one to ask what is known, and a list and a batch delete to forget.
// Extraction is asynchronous on mem0's side, so adding returns an event id rather than the
// memories it will produce.
package mem0

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tracing"
)

const apiKeyEnvVar = "MEM0_API_KEY"

const (
	defaultBaseURL = "https://api.mem0.ai"
	defaultTopK    = 5
	defaultTimeout = 10 * time.Second
)

// errorBodyLimit caps how much of a failed response is read into an error message.
const errorBodyLimit = 2048

// deletePageSize is how many memories are deleted per batch, well under mem0's 1000.
const deletePageSize = 100

// listPageSize is how many memories a listing that deletes nothing reads per page, mem0's most.
const listPageSize = 200

// movedLabel is the metadata a moved memory's copy names its original under, so a move run
// again copies only what is not copied yet.
const movedLabel = memory.MovedFromLabel

// addSucceeded is the status of an add mem0 has stored.
const addSucceeded = "SUCCEEDED"

// addFailed is the status of an add mem0 gave up on, which writes nothing.
const addFailed = "FAILED"

// settleWithin bounds how long forgetting a run waits for its adds to be extracted. An
// extraction usually ends within seconds: the session deleted about 15 s after its last
// exchange in AI-4845 had none left. A run forgotten on a context with a deadline waits less, so
// the listing and the deletion after it still fit (forgetReserve).
const settleWithin = 10 * time.Second

// forgetReserve is what a deadline keeps for listing and deleting a run's memories once the
// wait for its adds is over.
const forgetReserve = 5 * time.Second

// settlePoll is how often a queued add's event is read while forgetting waits for it.
const settlePoll = time.Second

// settleReads bounds how many events are read at once. A long session can leave many: each is
// one request, and read one after another they would outlast the wait.
const settleReads = 8

// noteWait bounds each call to Pending. The notes are shared Redis, which answers in a
// millisecond or two; one that takes this long is down or cut off, and neither an add nor a
// deletion waits on it longer.
const noteWait = time.Second

// addingFor is how long a note of an add mem0 has not answered yet is waited for. The add
// itself is bounded by the client's timeout (defaultTimeout); a note older than this is of a
// router that stopped before it could swap the note for the event.
const addingFor = 3 * defaultTimeout

// addingPrefix marks the note of an add in flight, which names no event yet.
const addingPrefix = "adding:"

// ErrStillExtracting is a deletion while mem0 was still extracting an exchange it covers, which
// would be written after the deletion. ForgetRun and Truncate delete nothing then, and asking
// again later does. ForgetTurns deletes what it found and does not return it.
var ErrStillExtracting = errors.New("mem0: an exchange of the session is still being extracted")

// Pending keeps the adds that mem0 has not said it extracted, where every router reads them: the
// router that ran a session made its adds, and the deletion of the session or of its user may
// reach another. Each add is noted under its run and under its user (notesOfRun, notesOfUser),
// each note with when it was written, and a note is of no use once mem0 would have started its
// add (store.MemoryExtractions keeps them for that long).
type Pending interface {
	// Adding notes an add about to be sent under marker, before mem0 names its event, under each
	// of of.
	Adding(ctx context.Context, appID string, of []string, marker string) error
	// Queued swaps the note marker for the add's event under each of of, or drops it when eventID
	// is empty: an add that failed, or that mem0 already finished.
	Queued(ctx context.Context, appID string, of []string, marker, eventID string) error
	// Of are the notes under of, events and markers, with when each was written.
	Of(ctx context.Context, appID, of string) (map[string]time.Time, error)
	// Settled drops notes under of, and under what else their adds are of: events mem0 finished,
	// and markers of adds that never answered. A note is settled once, by the wait that found it
	// so, and not read again under the add's run or its user.
	Settled(ctx context.Context, appID, of string, notes []string) error
}

// notesOfRun and notesOfUser are what Pending notes an add under: the run its deletion waits
// for, and the user Truncate waits for.
func notesOfRun(runID string) string   { return "run:" + runID }
func notesOfUser(userID string) string { return "user:" + userID }

// The calls this store makes, as its metrics, spans and log name them.
const (
	opSearch = "search"
	opAdd    = "add"
	opList   = "list"
	opDelete = "delete"
	opEvent  = "event"
)

// How a call ended, as its metrics name it.
const (
	outcomeOK        = "ok"
	outcomeHTTPError = "http_error"
	outcomeTransport = "transport_error"
	outcomeDecode    = "decode_error"
)

// tracer records each call to mem0 under the caller's span.
var tracer = tracing.Tracer("memory/mem0")

// Options configures a Store. The key falls back to the environment, the way every other
// provider in this service is configured.
type Options struct {
	// APIKey defaults to MEM0_API_KEY. It is one key, not a keypool: a mem0 key is scoped to
	// one project, so keys taken in turn would spread a user's memories across projects, and
	// mem0 counts its quota per workspace rather than per key.
	APIKey string
	// BaseURL defaults to the hosted platform. A self-hosted deployment overrides it.
	BaseURL string
	// Timeout bounds one call. Recall is on the join path, so it cannot hang a call.
	Timeout time.Duration
	// HTTPClient replaces the one built from Timeout.
	HTTPClient *http.Client
	Logger     *slog.Logger
	// Pending notes each add mem0 queued, so forgetting its run waits for its extraction. Left
	// out, a run is forgotten at once, and what mem0 extracts of it afterwards is kept.
	Pending Pending
}

// Store is a mem0 memory store. It satisfies memory.Backend: mem0 bills by request, so every
// call says how many it made.
type Store struct {
	apiKey  string
	baseURL string
	client  *http.Client
	logger  *slog.Logger
	pending Pending
	// settleWithin, settlePoll, forgetReserve and noteWait are the constants, shortened by tests.
	settleWithin, settlePoll, forgetReserve, noteWait time.Duration
}

// New validates the options and returns a Store.
func New(options Options) (*Store, error) {
	if options.APIKey == "" {
		options.APIKey = os.Getenv(apiKeyEnvVar)
	}
	if options.APIKey == "" {
		return nil, errors.New("mem0: " + apiKeyEnvVar + " is required")
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultBaseURL
	}
	if options.Timeout <= 0 {
		options.Timeout = defaultTimeout
	}
	if options.HTTPClient == nil {
		options.HTTPClient = &http.Client{Timeout: options.Timeout}
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}

	return &Store{
		apiKey:  options.APIKey,
		baseURL: strings.TrimSuffix(options.BaseURL, "/"),
		client:  options.HTTPClient,
		logger:  options.Logger,
		pending: options.Pending,

		settleWithin:  settleWithin,
		settlePoll:    settlePoll,
		forgetReserve: forgetReserve,
		noteWait:      noteWait,
	}, nil
}

// Recall returns what mem0 knows that bears on the query, most relevant first.
func (s *Store) Recall(ctx context.Context, query memory.Query) (memory.Recalled, error) {
	if err := query.Scope.Validate(); err != nil {
		return memory.Recalled{}, err
	}

	limit := query.Limit
	if limit <= 0 {
		limit = defaultTopK
	}
	text := query.Text
	if strings.TrimSpace(text) == "" {
		// Joining recalls context before the first question; v3 rejects a blank query.
		text = "Relevant facts, preferences, and context from previous conversations."
	}

	// v3 wants the entity ids inside filters; at the top level they are rejected.
	body := searchRequest{
		Query:   text,
		Filters: filtersFor(query.Scope),
		TopK:    limit,
	}

	var response searchResponse
	if err := s.call(ctx, opSearch, query.Scope, http.MethodPost, "/v3/memories/search/", body, &response); err != nil {
		return memory.Recalled{}, err
	}

	recalled := memory.Recalled{Memories: make([]memory.Memory, 0, len(response.Results)), Billed: memory.Billed{Requests: 1}}
	for _, result := range response.Results {
		if result.Memory == "" {
			continue
		}
		// A memory stored before card data was taken out of what is written may still hold it, so
		// it is taken out of what is read too.
		recalled.Memories = append(recalled.Memories, memory.Memory{ID: result.ID, Text: memory.Redact(result.Memory), Score: result.Score})
	}
	return recalled, nil
}

// Remember hands a conversation to mem0 to learn from, without its payment card data
// (memory.Redact). Extraction runs on mem0's side, so this returns as soon as the work is queued
// rather than when memories exist.
func (s *Store) Remember(ctx context.Context, scope memory.Scope, messages []llm.Message) (memory.Billed, error) {
	if err := scope.Validate(); err != nil {
		return memory.Billed{}, err
	}
	if len(messages) == 0 {
		return memory.Billed{}, nil
	}

	body := addRequest{
		Messages: make([]message, 0, len(messages)),
		UserID:   scope.UserID,
		AppID:    scope.AppID,
		AgentID:  scope.AgentID,
		RunID:    scope.RunID,
		// The caller's labels are written as metadata, which is the only place a search
		// can later filter on them.
		Metadata: metadataFor(scope),
	}
	for _, said := range messages {
		if said.Content == "" {
			continue
		}
		body.Messages = append(body.Messages, message{Role: string(said.Role), Content: memory.Redact(said.Content)})
	}
	if len(body.Messages) == 0 {
		return memory.Billed{}, nil
	}

	// The add is noted before it is sent: a session that ends on its own is let go of before its
	// writer has sent its last exchange, and a deletion that reached another router meanwhile
	// waits for the add rather than missing it.
	marker := s.noteAdding(ctx, scope)
	var response addResponse
	err := s.call(ctx, opAdd, scope, http.MethodPost, "/v3/memories/add/", body, &response)
	queued := ""
	if err == nil && response.EventID != "" && response.Status != addSucceeded && response.Status != addFailed {
		queued = response.EventID
	}
	if err != nil && mayHaveQueued(err) {
		// Why: an add whose answer timed out or was cut off may still have been queued, and
		// dropping its marker would let a deletion right after miss what mem0 then writes. The
		// marker is kept and waited on for addingFor, as for a router that stopped mid-add.
		return memory.Billed{}, err
	}
	s.noteQueued(ctx, scope, marker, queued)
	if err != nil {
		return memory.Billed{}, err
	}
	// The run names the session whose exchange the event holds: mem0 may start an event long
	// after queueing it, and the event is how to ask it what became of the exchange.
	s.logger.Debug("queued a conversation to remember", "event", response.EventID, "status", response.Status, "run_id", scope.RunID)
	return memory.Billed{Requests: 1}, nil
}

// noteAdding notes an add of scope's run about to be sent, and returns its marker, empty when
// there is no Pending or the note was not written. A failure is not the add's, which goes ahead:
// a deletion of the session meanwhile may then keep what it extracts.
func (s *Store) noteAdding(ctx context.Context, scope memory.Scope) string {
	if s.pending == nil {
		return ""
	}
	raw := make([]byte, 8)
	// crypto/rand's Read never returns an error.
	_, _ = rand.Read(raw)
	marker := addingPrefix + hex.EncodeToString(raw)
	ctx, cancel := context.WithTimeout(ctx, s.noteWait)
	defer cancel()
	if err := s.pending.Adding(ctx, scope.AppID, notesOf(scope), marker); err != nil {
		s.logger.Warn("could not note an add; deleting its session while it is extracted keeps what it extracts",
			"run_id", scope.RunID, "error", err)
		return ""
	}
	return marker
}

// mayHaveQueued is whether an add that failed may still have been queued by mem0: one whose
// answer never came or could not be read, or a server error, which a gateway answers for an add
// it may have passed on. One mem0 refused (4xx) queued nothing.
func mayHaveQueued(err error) bool {
	var refused *statusError
	return !errors.As(err, &refused) || refused.status >= http.StatusInternalServerError
}

// notesOf are what an add of scope is noted under.
func notesOf(scope memory.Scope) []string {
	return []string{notesOfRun(scope.RunID), notesOfUser(scope.UserID)}
}

// noteQueued swaps an add's marker for the event mem0 is still working on, or drops it.
func (s *Store) noteQueued(ctx context.Context, scope memory.Scope, marker, eventID string) {
	if marker == "" {
		return
	}
	// The add was sent and maybe billed whatever happens here, so the note is written even if
	// the writer's context ended with the add.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.noteWait)
	defer cancel()
	if err := s.pending.Queued(ctx, scope.AppID, notesOf(scope), marker, eventID); err != nil {
		s.logger.Warn("could not note a queued add; deleting its session while it is extracted keeps what it extracts",
			"event", eventID, "run_id", scope.RunID, "error", err)
	}
}

// Truncate deletes everything mem0 knows about one user of one app.
//
// What mem0 filed under the agent instead, what the agent said in the user's sessions, has no
// user id and is left: it is never recalled, and ForgetRun deletes it with its session.
//
// Like ForgetRun, it first waits for the user's adds mem0 is still extracting, in any session.
func (s *Store) Truncate(ctx context.Context, appID, userID string) (memory.Forgot, error) {
	if appID == "" || userID == "" {
		return memory.Forgot{}, stack.Wrap(errors.New("mem0: truncating needs an app id and a user id"))
	}
	who := memory.Scope{AppID: appID, UserID: userID}
	settling, err := s.settle(ctx, who, notesOfUser(userID))
	if err != nil {
		return memory.Forgot{Billed: settling}, err
	}
	deleting, err := s.deleteMatching(ctx, who, map[string]any{"app_id": appID, "user_id": userID})
	deleting.Requests += settling.Requests
	return deleting, err
}

// ForgetRun deletes what one session of one app taught mem0. It first waits for the adds of the
// session that mem0 is still extracting (settle): one written after the deletion listed the
// session's memories would be kept, and recalled by the user's next session.
func (s *Store) ForgetRun(ctx context.Context, appID, runID string) (memory.Forgot, error) {
	if appID == "" || runID == "" {
		return memory.Forgot{}, stack.Wrap(errors.New("mem0: forgetting a session needs an app id and a run id"))
	}
	who := memory.Scope{AppID: appID, RunID: runID}
	settling, err := s.settle(ctx, who, notesOfRun(runID))
	if err != nil {
		return memory.Forgot{Billed: settling}, err
	}
	deleting, err := s.deleteMatching(ctx, who, map[string]any{"app_id": appID, "run_id": runID})
	deleting.Requests += settling.Requests
	return deleting, err
}

// List reads one page of what mem0 knows about one user of one app, of what one session of it
// learned, or of what one session learned about one user, as mem0 orders it. Only the app's own memories are read: the app id is always
// in the filter.
func (s *Store) List(ctx context.Context, appID string, of memory.Of, page memory.Page) (memory.Listed, error) {
	filters := map[string]any{"app_id": appID}
	who := memory.Scope{AppID: appID, UserID: of.UserID, RunID: of.RunID}
	if appID == "" || (of.UserID == "" && of.RunID == "") {
		return memory.Listed{}, stack.Wrap(errors.New("mem0: listing needs an app id and a user id or a run id"))
	}
	if of.UserID != "" {
		filters["user_id"] = of.UserID
	}
	if of.RunID != "" {
		filters["run_id"] = of.RunID
	}
	var listed keptResponse
	path := fmt.Sprintf("/v3/memories/?page=%d&page_size=%d", max(page.Number, 1), min(max(page.Size, 1), listPageSize))
	if err := s.call(ctx, opList, who, http.MethodPost, path, listRequest{Filters: filters}, &listed); err != nil {
		return memory.Listed{}, err
	}
	answer := memory.Listed{
		Memories: make([]memory.Kept, 0, len(listed.Results)),
		More:     listed.Next != nil && *listed.Next != "" && len(listed.Results) > 0,
		Billed:   memory.Billed{Requests: 1},
	}
	for _, kept := range listed.Results {
		answer.Memories = append(answer.Memories, memory.Kept{
			ID: kept.ID, Text: memory.Redact(kept.Memory), UserID: kept.UserID, RunID: kept.SessionID, AgentID: kept.AgentID,
			CreatedAt: kept.CreatedAt, UpdatedAt: kept.UpdatedAt,
		})
	}
	return answer, nil
}

// settle waits until mem0 has finished every add Pending notes under of, and drops the notes of
// those it finished, under its run and its user both, so no later deletion reads them again. It waits settleWithin at most, less on a ctx whose deadline must
// leave forgetReserve for the deletion. Every settlePoll it reads the notes again, so an add sent
// meanwhile is waited for too, and the event of each, settleReads at a time. An event that
// succeeded, failed or that mem0 no longer knows (404) writes nothing more, nor does an add whose
// note is older than addingFor and still names no event. One still pending or running when the
// wait ends, or that mem0 did not answer for, is ErrStillExtracting: a read that failed is read
// again, as mem0 may answer the next. Each answered read is billed.
func (s *Store) settle(ctx context.Context, who memory.Scope, of string) (memory.Billed, error) {
	var billed memory.Billed
	if s.pending == nil {
		return billed, nil
	}
	within := s.settleWithin
	if deadline, ok := ctx.Deadline(); ok {
		// A deadline that leaves less than forgetReserve still gives the wait noteWait, or half
		// of what is left if less, so the events are read once rather than finished ones being
		// reported as still extracting; the other half is left for the deletion.
		left := time.Until(deadline)
		within = min(within, max(left-s.forgetReserve, min(s.noteWait, left/2)))
	}
	// The events are dropped on ctx, not within the wait: one found finished as the wait ends
	// is still dropped, and not read and billed again by the next deletion.
	reading, cancel := context.WithTimeout(ctx, max(within, 0))
	defer cancel()
	poll := time.NewTicker(s.settlePoll)
	defer poll.Stop()
	var unanswered error
	// Why: notes whose drop failed are read again at the next poll, and an event found finished
	// is not read, and billed, again for it.
	finished := map[string]bool{}
	for {
		notes, err := s.notesUnder(ctx, who, of)
		if err != nil && ctx.Err() != nil {
			// The deletion has run out of time too, and fails on its own: not forgetting at once.
			return billed, stack.Wrap(err)
		}
		if err != nil {
			// Why: the notes are a shared Redis, and one that is down would otherwise refuse
			// every deletion of a session with memories. Forgetting at once is what deleting
			// did before the notes, and keeps only what mem0 writes after the deletion.
			s.logger.Warn("could not read the adds to wait for; forgetting at once, and what mem0 extracts later is kept",
				"of", of, "error", err)
			return billed, nil
		}
		waiting, settled := 0, []string{}
		var events []string
		for note, at := range notes {
			switch {
			case finished[note]:
				settled = append(settled, note)
			case !strings.HasPrefix(note, addingPrefix):
				events = append(events, note)
			case time.Since(at) < addingFor:
				waiting++
			default:
				settled = append(settled, note)
			}
		}
		read := s.readEvents(reading, who, events)
		billed.Requests += read.answered
		settled = append(settled, read.finished...)
		for _, event := range read.finished {
			finished[event] = true
		}
		waiting += len(events) - len(read.finished)
		if read.unanswered != nil {
			unanswered = read.unanswered
		}
		if len(settled) > 0 {
			if err := s.dropNotes(ctx, who, of, settled); err != nil {
				s.logger.Warn("could not drop the notes of finished adds; the next deletion reads them again",
					"of", of, "error", err)
			}
		}
		if waiting == 0 {
			return billed, nil
		}
		select {
		case <-poll.C:
		case <-reading.Done():
			still := fmt.Errorf("%w: %d of its adds", ErrStillExtracting, waiting)
			if unanswered != nil {
				return billed, stack.Wrap(fmt.Errorf("%w, the last read failing: %w", still, unanswered))
			}
			return billed, stack.Wrap(still)
		}
	}
}

// notesUnder is Pending.Of within noteWait.
func (s *Store) notesUnder(ctx context.Context, who memory.Scope, of string) (map[string]time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, s.noteWait)
	defer cancel()
	return s.pending.Of(ctx, who.AppID, of)
}

// dropNotes is Pending.Settled within noteWait.
func (s *Store) dropNotes(ctx context.Context, who memory.Scope, of string, notes []string) error {
	ctx, cancel := context.WithTimeout(ctx, s.noteWait)
	defer cancel()
	return s.pending.Settled(ctx, who.AppID, of, notes)
}

// eventsRead is what one pass over a run's events found.
type eventsRead struct {
	// finished are the events that write nothing more.
	finished []string
	// answered is how many reads mem0 answered, which are billed.
	answered int64
	// unanswered is the last read that failed.
	unanswered error
}

// readEvents reads each event once, settleReads at a time.
func (s *Store) readEvents(ctx context.Context, who memory.Scope, events []string) eventsRead {
	var (
		mu   sync.Mutex
		read eventsRead
		pass errgroup.Group
	)
	pass.SetLimit(settleReads)
	for _, id := range events {
		pass.Go(func() error {
			var event eventResponse
			err := s.call(ctx, opEvent, who, http.MethodGet, "/v1/event/"+url.PathEscape(id)+"/", nil, &event)
			var refused *statusError
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.As(err, &refused) && refused.status == http.StatusNotFound:
				read.finished = append(read.finished, id)
			case err != nil:
				read.unanswered = err
			default:
				read.answered++
				if event.Status == addSucceeded || event.Status == addFailed {
					read.finished = append(read.finished, id)
				}
			}
			return nil
		})
	}
	// Every read reports into read, and none returns an error.
	_ = pass.Wait()
	return read
}

// ForgetTurns deletes what some turns of one session of one app taught mem0. The session's
// memories are listed once and matched to the turns here, by the turn each was written under,
// rather than by a metadata filter per turn: one listing whatever the number of turns, and a
// memory is deleted only when it names one of them, whatever mem0 makes of a filter. A batch
// that fails does not stop the others; their errors are joined. It first waits for the session's
// adds mem0 is still extracting, as ForgetRun does, but forgets the turns whether or not the
// wait ends.
func (s *Store) ForgetTurns(ctx context.Context, appID, runID string, turnIDs []string) (memory.Billed, error) {
	if appID == "" || runID == "" {
		return memory.Billed{}, stack.Wrap(errors.New("mem0: forgetting turns needs an app id and a run id"))
	}
	forgetting := map[string]bool{}
	for _, turnID := range turnIDs {
		if turnID != "" {
			forgetting[turnID] = true
		}
	}
	if len(forgetting) == 0 {
		return memory.Billed{}, nil
	}
	who := memory.Scope{AppID: appID, RunID: runID}
	// The turns are forgotten whether or not the wait ends: unlike a session's deletion, nothing
	// asks again soon (internal/agent's second pass is minutes later), and while the session
	// runs its newer exchanges may keep the wait from ending.
	billed, settling := s.settle(ctx, who, notesOfRun(runID))
	if errors.Is(settling, ErrStillExtracting) {
		// Routine in a live session, and not a failure: what it extracts later is the second
		// pass's.
		s.logger.Info("forgetting turns while an exchange of their session is still extracted",
			"run_id", runID, "turns", len(forgetting), "error", settling)
		settling = nil
	}
	var taught []batchMemory
	for page := 1; ; page++ {
		var listed listResponse
		path := fmt.Sprintf("/v3/memories/?page=%d&page_size=%d", page, listPageSize)
		if err := s.call(ctx, opList, who, http.MethodPost, path, listRequest{Filters: map[string]any{"app_id": appID, "run_id": runID}}, &listed); err != nil {
			return billed, errors.Join(settling, err)
		}
		billed.Requests++
		for _, found := range listed.Results {
			if turn, ok := found.Metadata[turnLabel].(string); ok && forgetting[turn] {
				taught = append(taught, batchMemory{MemoryID: found.ID})
			}
		}
		if listed.Next == nil || *listed.Next == "" || len(listed.Results) == 0 {
			break
		}
	}
	var failed []error
	for batch := range slices.Chunk(taught, deletePageSize) {
		var response batchDeleteResponse
		if err := s.call(ctx, opDelete, who, http.MethodDelete, "/v1/batch/", batchDeleteRequest{Memories: batch}, &response); err != nil {
			failed = append(failed, err)
			continue
		}
		billed.Requests++
	}
	return billed, errors.Join(append(failed, settling)...)
}

// MoveUser runs one pass of filing what mem0 knows about one user of one app under another,
// as a guest claimed by an account becomes that account. mem0 cannot change a memory's user id,
// so each memory is added under the account as it is, without being extracted again, and the
// original is deleted once mem0 says it stored the copy: an add without extraction is stored
// before mem0 answers. Each copy names its original, so a pass run again copies only what has
// no copy yet and deletes the originals of copies already there. What mem0 filed under the
// agent has no user id and is not moved: it goes with its session.
//
// It is billed for the copies it adds, and reports how many originals it left under the first
// user: one whose copy mem0 has not confirmed yet, and any after a failure once copies were
// added, which the next pass moves. A pass that stopped part way after adding copies logs why
// and answers with no error, so the copies it added are billed.
func (s *Store) MoveUser(ctx context.Context, appID, fromUserID, toUserID string, held func(context.Context) error) (memory.Moved, error) {
	if appID == "" || fromUserID == "" || toUserID == "" {
		return memory.Moved{}, stack.Wrap(errors.New("mem0: moving memories needs an app id and both user ids"))
	}
	if fromUserID == toUserID {
		return memory.Moved{}, nil
	}
	from := memory.Scope{AppID: appID, UserID: fromUserID}
	to := memory.Scope{AppID: appID, UserID: toUserID}

	originals, err := s.listAll(ctx, from, map[string]any{"app_id": appID, "user_id": fromUserID})
	if err != nil {
		return memory.Moved{}, err
	}
	// An original with no text has nothing to copy, and is left where it is.
	originals = slices.DeleteFunc(originals, func(original listedMemory) bool { return original.Memory == "" })
	if len(originals) == 0 {
		return memory.Moved{}, nil
	}
	moved := memory.Moved{Found: len(originals), Left: len(originals)}
	copied, err := s.copiesOf(ctx, to)
	if err != nil {
		return moved, err
	}

	// Once a copy is added mem0 keeps it, and it is billed: a failure after that is logged here
	// and the pass answers with what it added and what it left, since a failed call bills
	// nothing and the next pass skips what has a copy. A move no longer held is the caller's
	// to settle, with the copies made so far.
	stopped := func(err error) (memory.Moved, error) {
		if moved.Requests == 0 || errors.Is(err, memory.ErrMoveLost) {
			return moved, err
		}
		s.logger.Error("stopped moving memories after copying some; the next pass moves the rest",
			"app_id", appID, "from", fromUserID, "to", toUserID, "copied", moved.Requests, "error", err)
		return moved, nil
	}
	if err := held(ctx); err != nil {
		return stopped(err)
	}
	var deleting []batchMemory
	for _, original := range originals {
		if !copied[original.ID] {
			stored, id, err := s.copy(ctx, to, original)
			if err != nil {
				return stopped(err)
			}
			moved.Requests++
			if id != "" {
				moved.Copies = append(moved.Copies, id)
			}
			if !stored {
				continue
			}
		}
		deleting = append(deleting, batchMemory{MemoryID: original.ID})
	}
	for batch := range slices.Chunk(deleting, deletePageSize) {
		if err := held(ctx); err != nil {
			return stopped(err)
		}
		var response batchDeleteResponse
		if err := s.call(ctx, opDelete, from, http.MethodDelete, "/v1/batch/", batchDeleteRequest{Memories: batch}, &response); err != nil {
			return stopped(err)
		}
		moved.Left -= len(batch)
	}
	return moved, nil
}

// DeleteMemories deletes memories of one app by id, a batch at a time.
func (s *Store) DeleteMemories(ctx context.Context, appID string, ids []string) (memory.Billed, error) {
	if appID == "" {
		return memory.Billed{}, stack.Wrap(errors.New("mem0: deleting memories needs an app id"))
	}
	var billed memory.Billed
	batch := make([]batchMemory, 0, len(ids))
	for _, id := range ids {
		batch = append(batch, batchMemory{MemoryID: id})
	}
	for chunk := range slices.Chunk(batch, deletePageSize) {
		var response batchDeleteResponse
		if err := s.call(ctx, opDelete, memory.Scope{AppID: appID}, http.MethodDelete, "/v1/batch/", batchDeleteRequest{Memories: chunk}, &response); err != nil {
			return billed, err
		}
		billed.Requests++
	}
	return billed, nil
}

// copy adds original under to's user as it is but for payment card data, and reports whether
// mem0 stored it, with the copy's id when mem0 named one: an add without extraction answers
// SUCCEEDED once the memory is written, or once mem0 found the same memory already there.
func (s *Store) copy(ctx context.Context, to memory.Scope, original listedMemory) (bool, string, error) {
	metadata := maps.Clone(original.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata[movedLabel] = original.ID
	body := copyRequest{
		Messages: []message{{Role: string(llm.User), Content: memory.Redact(original.Memory)}},
		UserID:   to.UserID, AppID: to.AppID, AgentID: original.AgentID, RunID: original.SessionID,
		Metadata: metadata, ExpirationDate: dateOf(original.ExpirationDate),
	}
	var response addResponse
	if err := s.call(ctx, opAdd, to, http.MethodPost, "/v3/memories/add/", body, &response); err != nil {
		return false, "", err
	}
	var id string
	for _, added := range response.Results {
		if added.ID != "" {
			id = added.ID
		}
	}
	return response.Status == addSucceeded, id, nil
}

// dateOf is an expiry as the add endpoint takes it, YYYY-MM-DD, from a listing's date or
// timestamp. One it cannot read is dropped rather than refused, and the copy does not expire.
func dateOf(expires string) string {
	if expires == "" {
		return ""
	}
	for _, layout := range []string{time.DateOnly, time.RFC3339Nano} {
		if at, err := time.Parse(layout, expires); err == nil {
			return at.Format(time.DateOnly)
		}
	}
	return ""
}

// copiesOf is the originals already copied to scope's user, by the original's id.
func (s *Store) copiesOf(ctx context.Context, scope memory.Scope) (map[string]bool, error) {
	kept, err := s.listAll(ctx, scope, map[string]any{"app_id": scope.AppID, "user_id": scope.UserID})
	if err != nil {
		return nil, err
	}
	copied := map[string]bool{}
	for _, held := range kept {
		if original, ok := held.Metadata[movedLabel].(string); ok && original != "" {
			copied[original] = true
		}
	}
	return copied, nil
}

// listAll is every memory the filters match, a page at a time until mem0 names no next page.
func (s *Store) listAll(ctx context.Context, who memory.Scope, filters map[string]any) ([]listedMemory, error) {
	var all []listedMemory
	for page := 1; ; page++ {
		var listed listResponse
		path := fmt.Sprintf("/v3/memories/?page=%d&page_size=%d", page, listPageSize)
		if err := s.call(ctx, opList, who, http.MethodPost, path, listRequest{Filters: filters}, &listed); err != nil {
			return nil, err
		}
		all = append(all, listed.Results...)
		if listed.Next == nil || *listed.Next == "" || len(listed.Results) == 0 {
			return all, nil
		}
	}
}

// deleteMatching deletes every memory the filters match, a page at a time, and counts the
// requests it made: each listing and each batch delete. who is whose memories they are, for
// the log.
//
// mem0's delete-all endpoint takes one entity and ignores the rest, so asked for an app and
// a run it deletes the whole app. Listing by filter and deleting by id is the only way to
// delete exactly what was asked for.
func (s *Store) deleteMatching(ctx context.Context, who memory.Scope, filters map[string]any) (memory.Forgot, error) {
	var billed memory.Forgot
	deleted := map[string]bool{}
	for {
		var page listResponse
		path := fmt.Sprintf("/v3/memories/?page=1&page_size=%d", deletePageSize)
		if err := s.call(ctx, opList, who, http.MethodPost, path, listRequest{Filters: filters}, &page); err != nil {
			return billed, err
		}
		billed.Requests++
		if len(page.Results) == 0 {
			if len(deleted) == 0 {
				emptyLists.Inc()
			}
			return billed, nil
		}

		batch := batchDeleteRequest{Memories: make([]batchMemory, 0, len(page.Results))}
		for _, found := range page.Results {
			// A memory listed again after being deleted would loop here for ever.
			if deleted[found.ID] {
				return billed, stack.Wrap(fmt.Errorf("mem0: memory %s is still listed after being deleted", found.ID))
			}
			deleted[found.ID] = true
			batch.Memories = append(batch.Memories, batchMemory{MemoryID: found.ID})
		}
		var response batchDeleteResponse
		if err := s.call(ctx, opDelete, who, http.MethodDelete, "/v1/batch/", batch, &response); err != nil {
			return billed, err
		}
		billed.Requests++
		billed.Deleted += len(batch.Memories)
	}
}

// Provider is the name this store is recorded under.
func (s *Store) Provider() string { return "mem0" }

// Client exposes the HTTP client, so a caller can reach parts of mem0's API this does not
// wrap without building a second client.
func (s *Store) Client() *http.Client { return s.client }

// Close releases nothing: the store holds no connection of its own.
func (s *Store) Close() error { return nil }

// call sends one request to mem0 and records it as a metric, a span and a debug line. A
// failure is not logged here: every caller logs the error returned, which carries what mem0
// answered.
func (s *Store) call(ctx context.Context, op string, who memory.Scope, method, path string, body, into any) error {
	// Why: mem0's filters read "*" as any value, so an id holding one, such as a user id an
	// app or a caller chose, would reach every user's memories, to list or to delete.
	var filters map[string]any
	switch request := body.(type) {
	case listRequest:
		filters = request.Filters
	case searchRequest:
		filters = request.Filters
	}
	if err := refuseWildcards(filters); err != nil {
		return err
	}

	// A read sends no body.
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return stack.Wrap(fmt.Errorf("mem0: encode %s: %w", path, err))
		}
	}

	ctx, span := tracer.Start(ctx, "mem0."+op, trace.WithAttributes(attribute.String("mem0.op", op)))
	defer span.End()
	started := time.Now()
	status, outcome, err := s.send(ctx, method, path, encoded, into)
	elapsed := time.Since(started)

	statusLabel := "none"
	if status != 0 {
		statusLabel = strconv.Itoa(status)
		span.SetAttributes(attribute.Int("http.response.status_code", status))
	}
	calls.WithLabelValues(op, statusLabel, outcome).Inc()
	callSeconds.WithLabelValues(op, outcome).Observe(elapsed.Seconds())

	fields := []any{"op", op, "app_id", who.AppID}
	if who.UserID != "" {
		fields = append(fields, "user_id", who.UserID)
	}
	if who.RunID != "" {
		fields = append(fields, "run_id", who.RunID)
	}
	fields = append(fields, "status", statusLabel, "outcome", outcome, "latency_ms", elapsed.Milliseconds())

	switch {
	case outcome == outcomeHTTPError:
		// The status alone, not the error: mem0's body may repeat what it was sent.
		span.SetStatus(codes.Error, http.StatusText(status))
	case err != nil:
		tracing.Fail(span, err)
	default:
		if count, counted := resultCount(into); counted {
			span.SetAttributes(attribute.Int("mem0.results", count))
			fields = append(fields, "results", count)
		}
	}
	s.logger.Debug("called mem0", fields...)
	return err
}

// send makes one request and decodes mem0's answer into into. The status is mem0's, zero
// when it never answered.
func (s *Store) send(ctx context.Context, method, path string, encoded []byte, into any) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, bytes.NewReader(encoded))
	if err != nil {
		return 0, outcomeTransport, stack.Wrap(fmt.Errorf("mem0: %s: %w", path, err))
	}
	request.Header.Set("Authorization", "Token "+s.apiKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")

	response, err := s.client.Do(request)
	if err != nil {
		return 0, outcomeTransport, stack.Wrap(fmt.Errorf("mem0: %s: %w", path, err))
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, errorBodyLimit))
		// mem0 answers a spent billing-period quota with 429 as well as a burst, so the
		// error names both.
		limited := ""
		if response.StatusCode == http.StatusTooManyRequests {
			limited = " (mem0 quota or rate limit)"
		}
		return response.StatusCode, outcomeHTTPError, stack.Wrap(&statusError{status: response.StatusCode,
			err: fmt.Errorf("mem0: %s: %s%s: %s", path, response.Status, limited, strings.TrimSpace(string(detail)))})
	}

	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		return response.StatusCode, outcomeDecode, stack.Wrap(fmt.Errorf("mem0: decode %s: %w", path, err))
	}
	return response.StatusCode, outcomeOK, nil
}

// statusError is mem0 answering with a status other than 2xx, for a caller that tells one
// status from another.
type statusError struct {
	status int
	err    error
}

func (e *statusError) Error() string { return e.err.Error() }

// StatusCode is the status mem0 answered with, for a caller that logs it without the answer.
func (e *statusError) StatusCode() int { return e.status }

// resultCount is how many memories a search or a list answered with. Other answers hold
// none, and say so.
func resultCount(into any) (int, bool) {
	switch decoded := into.(type) {
	case *searchResponse:
		return len(decoded.Results), true
	case *listResponse:
		return len(decoded.Results), true
	case *keptResponse:
		return len(decoded.Results), true
	}
	return 0, false
}

// turnLabel is the metadata key a memory's turn is written under, which a caller's labels may
// not name (memory.Reserved).
const turnLabel = memory.TurnLabel

// metadataFor is what a memory is written with: the caller's labels, which recall filters
// on, and its turn, which recall never does. A filter names only the keys it asks for, so
// the turn narrows nothing a recall finds.
func metadataFor(scope memory.Scope) map[string]string {
	if scope.TurnID == "" {
		return scope.Extra
	}
	metadata := maps.Clone(scope.Extra)
	if metadata == nil {
		metadata = map[string]string{}
	}
	metadata[turnLabel] = scope.TurnID
	return metadata
}

// filtersFor scopes a search to who the memories belong to. An app id narrows it further,
// which is what keeps two deployments sharing one mem0 account apart.
//
// The agent and run ids are left out. mem0 files what it learns about the user with no
// agent id, so filtering on one finds nothing, and filtering on the run would recall only
// what this session already knows.
func filtersFor(scope memory.Scope) map[string]any {
	filters := map[string]any{
		"user_id": scope.UserID,
		"app_id":  scope.AppID,
	}
	// v3 refuses unknown keys at the top level, so the caller's labels can only ever
	// narrow the search through metadata, never rewrite the ids above.
	if len(scope.Extra) > 0 {
		filters["metadata"] = scope.Extra
	}
	return filters
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type addRequest struct {
	Messages []message         `json:"messages"`
	UserID   string            `json:"user_id"`
	AppID    string            `json:"app_id"`
	AgentID  string            `json:"agent_id"`
	RunID    string            `json:"run_id"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// eventResponse is what mem0 says of an add it queued: PENDING, RUNNING, SUCCEEDED or FAILED.
type eventResponse struct {
	Status string `json:"status"`
}

type addResponse struct {
	EventID string `json:"event_id"`
	Status  string `json:"status"`
	// Results are the memories an add without extraction stored.
	Results []struct {
		ID string `json:"id"`
	} `json:"results"`
}

type searchRequest struct {
	Query   string         `json:"query"`
	Filters map[string]any `json:"filters"`
	TopK    int            `json:"top_k,omitempty"`
}

type searchResponse struct {
	Results []struct {
		ID     string  `json:"id"`
		Memory string  `json:"memory"`
		Score  float64 `json:"score"`
	} `json:"results"`
}

// refuseWildcards refuses filters with an id holding mem0's wildcard, "*".
func refuseWildcards(filters map[string]any) error {
	for key, value := range filters {
		if id, ok := value.(string); ok && strings.Contains(id, memory.Wildcard) {
			return stack.Wrap(fmt.Errorf("mem0: %s %q holds the wildcard %q, which would match every id", key, id, memory.Wildcard))
		}
	}
	return nil
}

type listRequest struct {
	Filters map[string]any `json:"filters"`
}

type listResponse struct {
	Results []listedMemory `json:"results"`
	// Next is the next page's url, null on the last page.
	Next *string `json:"next"`
}

// listedMemory is a memory as a listing returns it, with what a copy of it has to carry.
type listedMemory struct {
	ID       string         `json:"id"`
	Memory   string         `json:"memory"`
	UserID   string         `json:"user_id"`
	AgentID  string         `json:"agent_id"`
	Metadata map[string]any `json:"metadata"`
	// SessionID is the run the memory was learned in, which mem0 returns under this name.
	SessionID      string `json:"session_id"`
	ExpirationDate string `json:"expiration_date"`
}

// keptResponse is a page of a listing List answers with, its memories with when they were
// stored. It is decoded apart from listResponse so a timestamp mem0 writes in another form
// fails the listing, not a deletion or a move.
type keptResponse struct {
	Results []struct {
		listedMemory
		// CreatedAt is when mem0 stored it, and UpdatedAt when it last rewrote it.
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"results"`
	Next *string `json:"next"`
}

// copyRequest adds a memory as it is, under another user: infer off stores the text without
// extracting from it again.
type copyRequest struct {
	Messages       []message      `json:"messages"`
	UserID         string         `json:"user_id"`
	AppID          string         `json:"app_id"`
	AgentID        string         `json:"agent_id,omitempty"`
	RunID          string         `json:"run_id,omitempty"`
	Metadata       map[string]any `json:"metadata"`
	ExpirationDate string         `json:"expiration_date,omitempty"`
	Infer          bool           `json:"infer"`
}

type batchMemory struct {
	MemoryID string `json:"memory_id"`
}

type batchDeleteRequest struct {
	Memories []batchMemory `json:"memories"`
}

type batchDeleteResponse struct {
	Message string `json:"message"`
}
