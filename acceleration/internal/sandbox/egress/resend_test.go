package egress

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/suite"
)

// sandboxA and sandboxB are two sandboxes, keyed as Record.owner keys them.
const sandboxA, sandboxB = "sandbox-a", "sandbox-b"

type ResendSuite struct {
	suite.Suite
}

func TestResendSuite(t *testing.T) {
	suite.Run(t, new(ResendSuite))
}

// post is a POST whose body has a declared length.
func (s *ResendSuite) post(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
}

// TestARequestWithNoBodyReservesNothing: an empty GET has nothing to keep.
func (s *ResendSuite) TestARequestWithNoBodyReservesNothing() {
	p := &Proxy{bodies: newKeptBudget(maxKeptBodies, maxKeptBodies)}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	release := p.resendable(r, sandboxA)
	s.Zero(p.bodies.taken())
	s.NotNil(r.GetBody)
	release()
	s.Zero(p.bodies.taken())
}

// TestADeclaredBodyReservesItsLengthAndGivesItBack: the budget counts the declared length, not the kept maximum.
func (s *ResendSuite) TestADeclaredBodyReservesItsLengthAndGivesItBack() {
	p := &Proxy{bodies: newKeptBudget(maxKeptBodies, maxKeptBodies)}
	r := s.post("0123456789")
	release := p.resendable(r, sandboxA)
	s.EqualValues(10, p.bodies.taken())
	s.NotNil(r.GetBody)
	release()
	s.Zero(p.bodies.taken())
}

// TestABodyWithNoLengthReservesTheMostKept: a chunked body may grow to maxResentBody before it is known.
func (s *ResendSuite) TestABodyWithNoLengthReservesTheMostKept() {
	p := &Proxy{bodies: newKeptBudget(maxKeptBodies, maxKeptBodies)}
	r := httptest.NewRequest(http.MethodPost, "/", io.NopCloser(strings.NewReader("abc")))
	r.ContentLength = -1
	release := p.resendable(r, sandboxA)
	s.EqualValues(maxResentBody, p.bodies.taken())
	s.NotNil(r.GetBody)
	release()
	s.Zero(p.bodies.taken())
}

// TestABodyOverTheKeptSizeReservesNothingAndGetsNoGetBody: it streams as before.
func (s *ResendSuite) TestABodyOverTheKeptSizeReservesNothingAndGetsNoGetBody() {
	p := &Proxy{bodies: newKeptBudget(maxKeptBodies, maxKeptBodies)}
	r := s.post(strings.Repeat("x", maxResentBody+1))
	release := p.resendable(r, sandboxA)
	s.Zero(p.bodies.taken())
	s.Nil(r.GetBody)
	release()
	s.Zero(p.bodies.taken())
}

// TestARequestACheckKeptReservesNothing: its body is kept already, a second reservation would be spent for nothing.
func (s *ResendSuite) TestARequestACheckKeptReservesNothing() {
	p := &Proxy{bodies: newKeptBudget(maxKeptBodies, maxKeptBodies)}
	r := s.post("abc")
	kept := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("abc")), nil }
	r.GetBody = kept
	release := p.resendable(r, sandboxA)
	s.Zero(p.bodies.taken())
	s.NotNil(r.GetBody)
	again, err := r.GetBody()
	s.Require().NoError(err)
	got, err := io.ReadAll(again)
	s.Require().NoError(err)
	s.Equal("abc", string(got))
	release()
	s.Zero(p.bodies.taken())
}

// TestABodyTheBudgetHasNoRoomForStreamsAsBefore: one byte short of its length.
func (s *ResendSuite) TestABodyTheBudgetHasNoRoomForStreamsAsBefore() {
	p := &Proxy{bodies: newKeptBudget(9, 9)}
	r := s.post("0123456789")
	release := p.resendable(r, sandboxA)
	s.Zero(p.bodies.taken())
	s.Nil(r.GetBody)
	release()
	s.Zero(p.bodies.taken())
}

// TestABodyThatJustFitsTheBudgetIsKept: the budget's last byte is usable.
func (s *ResendSuite) TestABodyThatJustFitsTheBudgetIsKept() {
	p := &Proxy{bodies: newKeptBudget(10, 10)}
	r := s.post("0123456789")
	release := p.resendable(r, sandboxA)
	s.EqualValues(10, p.bodies.taken())
	s.NotNil(r.GetBody)
	release()
	s.Zero(p.bodies.taken())
}

// TestConcurrentReservationsNeverPassTheBudget: 512 callers want one byte of a budget of 64, and exactly 64 get it.
func (s *ResendSuite) TestConcurrentReservationsNeverPassTheBudget() {
	const budget, callers = 64, 512
	p := &Proxy{bodies: newKeptBudget(budget, budget)}
	var wg sync.WaitGroup
	var granted atomic.Int64
	start := make(chan struct{})
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, full := p.bodies.take(sandboxA, 1); full == roomLeft {
				granted.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	s.EqualValues(budget, granted.Load())
	s.EqualValues(budget, p.bodies.taken())
}

// TestABodyPastItsSandboxsShareTakesNothing: one sandbox's bodies hold its whole share, so its next byte is refused
// as the sandbox's, while another sandbox still gets room from the same budget.
func (s *ResendSuite) TestABodyPastItsSandboxsShareTakesNothing() {
	budget := newKeptBudget(100, 10)
	_, full := budget.take(sandboxA, 10)
	s.Require().Equal(roomLeft, full)

	_, full = budget.take(sandboxA, 1)

	s.Equal(noSandboxRoom, full)
	s.EqualValues(10, budget.taken())
	_, full = budget.take(sandboxB, 10)
	s.Equal(roomLeft, full, "another sandbox has its own share")
	s.EqualValues(20, budget.taken())
}

// TestABodyPastBothItsShareAndTheWholeIsRefusedAsTheSandboxs: when its sandbox's share and the whole budget are both
// full, the body is refused as its sandbox's (429), since freeing the sandbox's own bodies is what lets it in.
func (s *ResendSuite) TestABodyPastBothItsShareAndTheWholeIsRefusedAsTheSandboxs() {
	budget := newKeptBudget(10, 10)
	_, full := budget.take(sandboxA, 10)
	s.Require().Equal(roomLeft, full)

	_, full = budget.take(sandboxA, 1)

	s.Equal(noSandboxRoom, full)
}

// TestABodyPastTheWholeBudgetOfASandboxHoldingSomeTakesNothing: every sandbox's bodies together hold the whole budget,
// so a sandbox that holds some of it already is refused as the router's.
func (s *ResendSuite) TestABodyPastTheWholeBudgetOfASandboxHoldingSomeTakesNothing() {
	budget := newKeptBudget(10, 10)
	_, full := budget.take(sandboxA, 9)
	s.Require().Equal(roomLeft, full)
	_, full = budget.take(sandboxB, 1)
	s.Require().Equal(roomLeft, full)

	_, full = budget.take(sandboxB, 1)

	s.Equal(noRouterRoom, full)
	s.EqualValues(10, budget.taken())
}

// TestASandboxHoldingNothingTakesItsFirstBodyPastTheWholeBudget: other sandboxes' bodies hold the whole budget, and a
// sandbox that holds nothing still gets one body, so they cannot shut it out. Its next body is refused.
func (s *ResendSuite) TestASandboxHoldingNothingTakesItsFirstBodyPastTheWholeBudget() {
	budget := newKeptBudget(10, 10)
	_, full := budget.take(sandboxA, 10)
	s.Require().Equal(roomLeft, full)

	release, full := budget.take(sandboxB, 1)

	s.Equal(roomLeft, full)
	s.EqualValues(11, budget.taken())
	_, full = budget.take(sandboxB, 1)
	s.Equal(noRouterRoom, full, "a second body is past the whole budget")
	release()
	s.EqualValues(10, budget.taken())
	s.NotContains(budget.bySandbox, sandboxB)
}

// TestAShareGivenBackIsGivenBackOnceToBothParts: a release that runs twice gives its bytes back once, to the
// sandbox's share and to the whole, and a sandbox that holds nothing leaves the count.
func (s *ResendSuite) TestAShareGivenBackIsGivenBackOnceToBothParts() {
	budget := newKeptBudget(20, 10)
	first, _ := budget.take(sandboxA, 10)
	_, full := budget.take(sandboxB, 10)
	s.Require().Equal(roomLeft, full)

	first()
	first()

	s.EqualValues(10, budget.taken())
	s.NotContains(budget.bySandbox, sandboxA)
	_, full = budget.take(sandboxA, 10)
	s.Equal(roomLeft, full, "the sandbox's share is back")
}

// TestAnEmptyBodyFitsAFullBudget: a request with no body, such as a GET to a GraphQL read, takes nothing and is never
// refused for the budget.
func (s *ResendSuite) TestAnEmptyBodyFitsAFullBudget() {
	budget := newKeptBudget(10, 10)
	_, full := budget.take(sandboxA, 10)
	s.Require().Equal(roomLeft, full)

	_, full = budget.take(sandboxA, 0)

	s.Equal(roomLeft, full)
}

// TestABodyPastItsSandboxsShareStreamsAsBefore: resendable takes from the sandbox's share too, and a body it has no
// room for streams with no GetBody, as one past the whole budget does.
func (s *ResendSuite) TestABodyPastItsSandboxsShareStreamsAsBefore() {
	p := &Proxy{bodies: newKeptBudget(maxKeptBodies, 9)}
	r := s.post("0123456789")
	release := p.resendable(r, sandboxA)
	s.Zero(p.bodies.taken())
	s.Nil(r.GetBody)
	release()
	s.Zero(p.bodies.taken())
}

// TestEachSandboxsBodiesAreKeptOnItsOwnShare: resendable counts a body to its sandbox, so a second sandbox's body is
// kept while the first's bodies hold their whole share.
func (s *ResendSuite) TestEachSandboxsBodiesAreKeptOnItsOwnShare() {
	p := &Proxy{bodies: newKeptBudget(maxKeptBodies, 10)}
	first := p.resendable(s.post("0123456789"), sandboxA)
	defer first()

	r := s.post("0123456789")
	release := p.resendable(r, sandboxB)

	s.NotNil(r.GetBody)
	s.EqualValues(20, p.bodies.taken())
	release()
}

// TestACheckTakesWhatItMayRead: a check reads at most maxResentBody, so a body declared larger, or one with no
// declared length, takes that much, and a smaller one takes its length.
func (s *ResendSuite) TestACheckTakesWhatItMayRead() {
	s.EqualValues(10, checkShare(s.post("0123456789")))
	s.EqualValues(maxResentBody, checkShare(s.post(strings.Repeat("x", maxResentBody+1))))
	chunked := s.post("abc")
	chunked.ContentLength = -1
	s.EqualValues(maxResentBody, checkShare(chunked))
}

// TestTheSQLCheckKeepsTheBodyToSendAgain: onlyOneQuery reads the body, so the host gets it from GetBody if its first
// connection is lost.
func (s *ResendSuite) TestTheSQLCheckKeepsTheBodyToSendAgain() {
	const body = `{"query":"SELECT 1"}`
	r := httptest.NewRequest(http.MethodPost, "/bigquery/v2/projects/p/queries", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	_, err := onlyOneQuery(r, nil)
	s.Require().NoError(err)
	s.Require().NotNil(r.GetBody)
	again, err := r.GetBody()
	s.Require().NoError(err)
	got, err := io.ReadAll(again)
	s.Require().NoError(err)
	s.Equal(body, string(got))
}

// TestADryRunsAnswerReadInManyPartsHoldsOneReservation: an answer read one byte at a time takes room for every byte
// it read, and no memory per part, so a host that sends its answer in tiny parts makes the proxy hold no more than the
// answer. All of the room goes back at once.
func (s *ResendSuite) TestADryRunsAnswerReadInManyPartsHoldsOneReservation() {
	bodies := newKeptBudget(maxKeptBodies, maxSandboxKeptBodies)
	room := &dryRunRoom{bodies: bodies, owner: sandboxA}
	answer := roomFor{reader: strings.NewReader(strings.Repeat("a", 4096)), room: room}
	part := make([]byte, 1)
	// AllocsPerRun reads once more before it counts, so the answer is read 1,001 bytes in all.
	allocs := testing.AllocsPerRun(1000, func() { _, _ = answer.Read(part) })
	s.Zero(allocs)
	s.EqualValues(1001, bodies.taken())
	room.giveBack()
	s.Zero(bodies.taken())
}
