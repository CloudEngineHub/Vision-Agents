//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/memory/mem0"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// extractionGrace is how long mem0 is given to turn a conversation into memories, which it
// does on its own side after the conversation has moved on.
const extractionGrace = time.Minute

// recallEvery is how often a test waiting on mem0 opens another session to ask.
const recallEvery = 3 * time.Second

// extractionBound is how long mem0 may take to finish an exchange it was handed. It starts an
// exchange its worker lost again ten minutes after queueing it: of 775 adds read back from
// mem0's events on 2026-10-28, four started 10m00s late and were done within 10m10s (AI-2162).
const extractionBound = 12 * time.Minute

// extractionBudget is how long the suite may spend in all its waits for mem0 together. A
// package that runs past go test -timeout 30m (integration.yml) panics every suite in it, and
// the rest of the package takes about three minutes, so the waits end well before that.
const extractionBudget = 22 * time.Minute

// mem0Event is where mem0 says what became of an exchange it queued, by the event's id.
const mem0Event = "https://api.mem0.ai/v1/event/"

// MemorySuite runs the router against mem0 rather than a stand-in: whose memories a session
// reads is decided by the filters mem0 applies, so a stand-in would only prove itself. The
// model is the echo stub, so what a session recalled is what it answers with.
//
// It writes real memories, so it runs only when asked: RUN_MEM0_SUITE=1 as well as
// MEM0_API_KEY. A key in the repo's .env alone is not asking.
type MemorySuite struct {
	RouterSuite

	// known is a user of the standard app who told the agent they are allergic to peanuts,
	// under the label company=acme. Tests read what is known about them and add nothing.
	known *testClient
	// noting and echoing are the standard app's configs, by the model a session under one is
	// answered by: a device names no model, so a session takes its config's.
	noting, echoing string
	// mem0Log is the mem0 client's log, which names the event each exchange was queued as.
	mem0Log *lockedLog
	// mem0 is the client sessions remember through, whose HTTP client asks mem0 about events.
	mem0 *mem0.Store
	// told are the sessions told something since a test last waited for mem0 to learn it.
	told []string
	// extractionBy is when every wait for mem0 must be over, whichever test makes it.
	extractionBy time.Time
}

func TestMemorySuite(t *testing.T) {
	// A sweep runs every guest memory move due in its database. GuestsSuite's sweeps would complete
	// this suite's moves, because their stand-in store finds nothing for them.
	runSuite(t, &MemorySuite{RouterSuite: RouterSuite{database: "memory"}})
}

func (s *MemorySuite) SetupSuite() {
	if os.Getenv("RUN_MEM0_SUITE") != "1" {
		s.T().Skip("RUN_MEM0_SUITE=1 runs this suite against the real mem0")
	}
	if os.Getenv("MEM0_API_KEY") == "" {
		s.T().Skip("MEM0_API_KEY must be set")
	}
	s.extractionBy = time.Now().Add(extractionBudget)
	s.mem0Log = &lockedLog{}
	memories, err := mem0.New(mem0.Options{
		Logger:  slog.New(slog.NewJSONHandler(s.mem0Log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Pending: suiteExtractions{&s.RouterSuite},
	})
	s.Require().NoError(err)
	s.memoryStore = memories
	s.mem0 = memories
	s.RouterSuite.SetupSuite()

	s.useFixture("standard")
	s.noting, s.echoing = s.answeredBy(s.serverClient, "noted/noted-model"), s.answeredBy(s.serverClient, "echo/echo-model")
	s.known = s.data.createUser()
	s.tell(s.known, s.remembering(acme()), "I am allergic to peanuts.")
	s.learns(s.known, s.remembering(acme()), "peanut")
}

func (s *MemorySuite) SetupTest() {
	s.told = nil
	s.useFixture("standard")
}

func (s *MemorySuite) TestWhatAUserToldThreeSessionsIsKnownInTheFourth() {
	owner := s.data.createUser()

	s.tell(owner, s.remembering(nil), "I am allergic to peanuts.")
	s.tell(owner, s.remembering(nil), "I live in Amsterdam.")
	s.tell(owner, s.remembering(nil), "My dog is called Rex.")

	s.learns(owner, s.remembering(nil), "peanut", "amsterdam", "rex")
}

func (s *MemorySuite) TestNothingIsRememberedAboutAnAnonymousCaller() {
	// Refusing the session and keeping nothing from it are both an answer.
	opened, admitted := s.tries(s.anonymousClient, s.remembering(nil))
	if !admitted {
		return
	}
	s.Require().NotEmpty(s.ask(s.anonymousClient, opened, "I am allergic to peanuts."),
		"an exchange without an answer is not remembered")
	s.anonymousClient.stopSession(opened.Id)

	// The router hands an exchange over off the conversation's path, so it is given the
	// grace to do it. What it hands over is in the log, whether or not mem0 is late with it.
	handedOver := s.extraction()
	for deadline := time.Now().Add(extractionGrace); time.Now().Before(deadline); time.Sleep(recallEvery) {
		s.Require().Empty(handedOver.queuedAs(opened.Id), "the router handed an anonymous caller's exchange to mem0")
	}
}

func (s *MemorySuite) TestAnotherAppRecallsNothingAboutTheSameUser() {
	backend := s.data.backendOfAnotherApp()
	request := s.remembering(nil)
	request.Memory.UserId = &s.known.userID

	s.NotContains(s.recalledUnder(s.answeredBy(backend, "echo/echo-model"), backend.actingFor(s.known), request), "peanut")
}

func (s *MemorySuite) TestAUserCannotRecallAnotherUsersMemories() {
	stranger := s.data.createUser()

	request := s.remembering(nil)
	request.Memory.UserId = &s.known.userID

	// Refusing the session and opening it knowing nothing are both an answer.
	opened, admitted := s.tries(stranger, s.asking(request))
	if !admitted {
		return
	}
	defer stranger.stopSession(opened.Id)
	s.NotContains(s.ask(stranger, opened, "What do you know about me?"), "peanut")
}

func (s *MemorySuite) TestAFilterNarrowsWhatIsRecalled() {
	elsewhere := s.remembering(map[string]string{"company": "globex"})

	s.NotContains(s.recalled(s.known, elsewhere), "peanut")
}

func (s *MemorySuite) TestAFilterMatchingAnotherUsersLabelsRecallsNothingOfTheirs() {
	stranger := s.data.createUser()

	s.NotContains(s.recalled(stranger, s.remembering(acme())), "peanut")
}

func (s *MemorySuite) TestAFilterNamingAnotherUserRecallsNothingOfTheirs() {
	stranger := s.data.createUser()
	impersonating := map[string]string{"user_id": s.known.userID, "app_id": s.customerID()}

	s.NotContains(s.recalled(stranger, s.remembering(impersonating)), "peanut")
}

func (s *MemorySuite) TestAFilterNamingAnotherAppRecallsNothingOfItsMemories() {
	backend := s.data.backendOfAnotherApp()
	request := s.remembering(map[string]string{"app_id": s.customerID(), "company": "acme"})
	request.Memory.UserId, request.Memory.AppId = &s.known.userID, pointerTo(s.customerID())

	s.NotContains(s.recalledUnder(s.answeredBy(backend, "echo/echo-model"), backend.actingFor(s.known), request), "peanut")
}

func (s *MemorySuite) TestDeletingASessionForgetsWhatItLearnedAndNothingElse() {
	owner := s.data.createUser()
	first := s.tell(owner, s.remembering(nil), "I am allergic to peanuts.")
	s.tell(owner, s.remembering(nil), "My dog is called Rex.")
	s.learns(owner, s.remembering(nil), "peanut", "rex")

	owner.deleteSession(first)

	recalled := s.recalled(owner, s.remembering(nil))
	s.NotContains(recalled, "peanut")
	s.Contains(recalled, "rex")
}

// AI-4845: a session deleted the moment its exchange was handed over kept what mem0 extracted of
// it afterwards, and the user's next session recalled it. The deletion waits for the extraction.
func (s *MemorySuite) TestASessionDeletedRightAfterItsExchangeIsForgotten() {
	owner := s.data.createUser()
	told := s.tell(owner, s.remembering(nil), "I am allergic to peanuts.")

	owner.deleteSession(told)

	s.extracted()
	s.Zero(s.listed(owner.userID), "nothing the session taught is left")
	s.NotContains(s.recalled(owner, s.remembering(nil)), "peanut")
}

func (s *MemorySuite) TestAClaimedGuestsMemoriesMoveToTheUserWhoClaimedThem() {
	guest := s.data.createGuest()
	s.Require().NoError(s.store.Users.InsertGuest(context.Background(),
		&store.User{ID: guest.userID, CustomerID: s.customerID()}))
	// A guest's device may not turn memory on, because the suite enforces permissions.
	// The app's server remembers on the guest's behalf instead.
	told := s.remembering(nil)
	told.Memory.UserId = &guest.userID
	s.tell(s.serverClient.actingFor(guest), told, "I am allergic to peanuts.")
	account := s.data.createUser()

	// Claimed at once, before mem0 has extracted what the guest said: it lands under the guest
	// after the claim, and a later pass of the move takes it. The passes run as the suite waits,
	// as the routers' sweep runs them.
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest.userID, UserId: account.userID}, nil))
	s.movesMemories()
	s.extracted()
	deadline := time.Now().Add(extractionGrace)
	for s.listed(guest.userID) > 0 || s.listed(account.userID) == 0 {
		s.Require().True(time.Now().Before(deadline), "the move never filed the guest's memories under the account")
		s.movesMemories()
		time.Sleep(recallEvery)
	}

	s.learns(account, s.remembering(nil), "peanut")
	s.Zero(s.listed(guest.userID), "nothing is left under the guest")
}

// suiteExtractions is the suite's store's MemoryExtractions, read once the router's store exists:
// the mem0 client sessions use is built before it.
type suiteExtractions struct{ suite *RouterSuite }

func (e suiteExtractions) Adding(ctx context.Context, appID string, of []string, marker string) error {
	return e.suite.store.MemoryExtractions.Adding(ctx, appID, of, marker)
}

func (e suiteExtractions) Queued(ctx context.Context, appID string, of []string, marker, eventID string) error {
	return e.suite.store.MemoryExtractions.Queued(ctx, appID, of, marker, eventID)
}

func (e suiteExtractions) Of(ctx context.Context, appID, of string) (map[string]time.Time, error) {
	return e.suite.store.MemoryExtractions.Of(ctx, appID, of)
}

func (e suiteExtractions) Settled(ctx context.Context, appID, of string, notes []string) error {
	return e.suite.store.MemoryExtractions.Settled(ctx, appID, of, notes)
}

// listed is how many memories mem0 lists under a user of the suite's app, by listing rather than
// a search, which ranks and may leave a memory out.
func (s *MemorySuite) listed(userID string) int {
	body, err := json.Marshal(map[string]any{"filters": map[string]any{"app_id": s.customerID(), "user_id": userID}})
	s.Require().NoError(err)
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"https://api.mem0.ai/v3/memories/?page=1&page_size=200", bytes.NewReader(body))
	s.Require().NoError(err)
	request.Header.Set("Authorization", "Token "+os.Getenv("MEM0_API_KEY"))
	request.Header.Set("Content-Type", "application/json")
	response, err := s.mem0.Client().Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	s.Require().Equal(http.StatusOK, response.StatusCode)
	var page struct {
		Results []json.RawMessage `json:"results"`
	}
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&page))
	return len(page.Results)
}

// movesMemories runs a pass of every guest memory move due, as a router's sweep does.
func (s *MemorySuite) movesMemories() {
	_, err := s.manager.MoveGuestMemories(context.Background())
	s.Require().NoError(err)
}

// tell says something in a session of its own and ends it, returning the session's id.
// What was said is handed to mem0 once the agent has answered.
func (s *MemorySuite) tell(as *testClient, request CreateSessionRequest, said string) string {
	opened := as.createSession(request)
	s.Require().NotEmpty(s.ask(as, opened, said), "an exchange without an answer is not remembered")
	as.stopSession(opened.Id)
	s.told = append(s.told, opened.Id)
	return opened.Id
}

// learns waits until a session opened with request knows every fact, since mem0 extracts
// what it was told after the conversation has moved on.
func (s *MemorySuite) learns(as *testClient, request CreateSessionRequest, facts ...string) {
	s.extracted()
	deadline := time.Now().Add(extractionGrace)
	for {
		recalled := s.recalled(as, request)
		missing := false
		for _, fact := range facts {
			missing = missing || !strings.Contains(recalled, fact)
		}
		if !missing {
			return
		}
		s.Require().True(time.Now().Before(deadline),
			"the agent never learned %v, though mem0 had extracted it; it knew %q", facts, recalled)
		time.Sleep(recallEvery)
	}
}

// extracted waits until mem0 has finished every exchange told since the last wait, within what
// is left of the suite's extraction time. It forgets those sessions first, so a session that
// failed its wait is not waited for again by the next test, whose failure it would blame.
func (s *MemorySuite) extracted() {
	told := s.told
	s.told = nil
	s.Require().NoError(s.extraction().until(told, s.extractionBy))
}

// extraction is the wait for mem0, over the mem0 client's log.
func (s *MemorySuite) extraction() mem0Extraction {
	return mem0Extraction{
		client: s.mem0.Client(), baseURL: mem0Event, apiKey: os.Getenv("MEM0_API_KEY"),
		log: s.mem0Log.String, grace: extractionGrace, bound: extractionBound, every: recallEvery,
	}
}

// recalled is what a session opened with request knew about the person before they said
// anything. The session writes nothing down, so asking does not teach mem0 the answer.
func (s *MemorySuite) recalled(as *testClient, request CreateSessionRequest) string {
	return s.recalledUnder(s.echoing, as, request)
}

// recalledUnder is recalled in a session under the config given, which is the echo stub's in
// an app other than the standard one.
func (s *MemorySuite) recalledUnder(config string, as *testClient, request CreateSessionRequest) string {
	request = s.asking(request)
	request.ConfigId = &config
	opened := as.createSession(request)
	defer as.stopSession(opened.Id)
	return s.ask(as, opened, "What do you know about me?")
}

// tries opens a session the router may refuse for the memory it asks for, reporting whether it
// was opened. A refusal of anything else is not an answer about memory.
func (s *MemorySuite) tries(as *testClient, request CreateSessionRequest) (Session, bool) {
	var opened Session
	status, body := as.call(http.MethodPost, "/v1/agents/sessions", request)
	if status == http.StatusBadRequest || status == http.StatusForbidden {
		s.Require().Contains(answered(s.T(), body).Message, "memory")
		return opened, false
	}
	s.Require().Equal(http.StatusCreated, status, string(body))
	s.Require().NoError(json.Unmarshal(body, &opened))
	return opened, true
}

// answeredBy is the id of an agent config of the backend's app answered by model.
func (s *MemorySuite) answeredBy(backend *testClient, model string) string {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, backend.do(http.MethodPost, "/v1/agents/configs",
		AgentConfigRequest{Name: "agent-" + s.utils.uuid(), Llm: &model}, &created))
	return created.Id
}

// ask says something in a session over its socket, the way a device does, and returns what
// the agent answered, in lower case.
func (s *MemorySuite) ask(as *testClient, opened Session, text string) string {
	connection := as.opens("/v1/agents/sessions/" + opened.Id + "/events")
	command := frame{"type": "respond", "text": text}
	// A conversation kept in Stream Chat takes each message once, by the id it is sent with.
	if value(opened.ConversationId) != "" {
		command["request_id"] = s.utils.uuid()
	}
	s.Require().NoError(connection.WriteJSON(command))

	for {
		s.Require().NoError(connection.SetReadDeadline(time.Now().Add(settleFor)))
		var received frame
		s.Require().NoError(connection.ReadJSON(&received))
		s.Require().NotEqual("error", received["type"], "the session reported %v", received)
		if received["type"] == "responded" && received["pending_work"] == false {
			answer, _ := received["text"].(string)
			return strings.ToLower(answer)
		}
	}
}

// remembering is a conversation in writing with memory on, narrowed by filter. A device's session remembers for the
// user in its token, and a backend's names the user in Memory.UserId. Its model answers every turn, since only an
// exchange with an answer is kept.
func (s *MemorySuite) remembering(filter map[string]string) CreateSessionRequest {
	request := textSession(nil)
	request.ConfigId = &s.noting
	request.Memory = &SessionMemory{Enabled: true}
	if filter != nil {
		request.Memory.Filter = &filter
	}
	return request
}

// asking is request as a session that recalls and keeps nothing, answered by the echo
// stub, which says what it was told before the conversation started.
func (s *MemorySuite) asking(request CreateSessionRequest) CreateSessionRequest {
	request.ConfigId = &s.echoing
	request.Incognito = pointerTo(true)
	return request
}

// acme is the label the known user's memories were written under.
func acme() map[string]string {
	return map[string]string{"company": "acme"}
}
