//go:build integration

package policy

import (
	"context"
	_ "embed"
	"os"
	"strconv"
	"testing"

	"github.com/redis/rueidis"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// These are copies of the previous release's scripts. During a deploy its routers still run them,
// so the parity tests check that this release's scripts give the same results.
var (
	//go:embed testdata/base_holds.lua
	baseHolds string
	//go:embed testdata/base_reserve.lua
	baseReserve string
)

const (
	// liveHold is a hold of 300 micros for a minute, firstTotal a total of 500 micros for a minute
	// at version 1, and otherTotal one of 200 micros. expiredHold and expiredTotal are long past.
	liveHold     = "300:60000"
	firstTotal   = "500:60000:1"
	otherTotal   = "200:60000:1"
	expiredHold  = "5000:1"
	expiredTotal = "900:1:1"
	ttlRange     = "a ttl of 1 to 86400000 ms"
	totalFormat  = `the total must be "<micros>:<ttl ms>:<version>"`
)

type HoldTotalsSuite struct {
	suite.Suite
	ctx    context.Context
	client rueidis.Client
}

func TestHoldTotalsSuite(t *testing.T) { suite.Run(t, new(HoldTotalsSuite)) }

func (s *HoldTotalsSuite) SetupSuite() {
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR is not set")
	}
	s.ctx = context.Background()
	client, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{address}, SelectDB: usagetest.RedisDB, DisableCache: true})
	s.Require().NoError(err)
	s.T().Cleanup(client.Close)
	s.client = client
}

// keys returns a new holds hash and the hash of the routers' totals beside it, and deletes both after the test.
func (s *HoldTotalsSuite) keys() (holds, totals string) {
	holds = holdPrefix + ":{totals-" + newID().String() + "}:organization"
	totals = totalsKey(holds)
	s.T().Cleanup(func() {
		_ = s.client.Do(context.WithoutCancel(s.ctx), s.client.B().Del().Key(holds, totals).Build()).Error()
	})
	return holds, totals
}

// script is one call of a Lua script: its source, its keys and its arguments.
type script struct {
	source     string
	keys, args []string
}

// atOnce runs the calls in one MULTI. It returns each call's reply and the time Redis gave the MULTI, in unix ms.
// Redis answers TIME once for a whole MULTI, so every call stamps the same expiries.
func (s *HoldTotalsSuite) atOnce(calls ...script) ([]rueidis.RedisMessage, int64) {
	var replies []rueidis.RedisMessage
	s.Require().NoError(s.client.Dedicated(func(c rueidis.DedicatedClient) error {
		commands := rueidis.Commands{c.B().Multi().Build()}
		for _, call := range calls {
			commands = append(commands, c.B().Eval().Script(call.source).Numkeys(int64(len(call.keys))).Key(call.keys...).Arg(call.args...).Build())
		}
		commands = append(commands, c.B().Time().Build(), c.B().Exec().Build())
		results := c.DoMulti(s.ctx, commands...)
		var err error
		replies, err = results[len(results)-1].ToArray()
		return err
	}))
	s.Require().Len(replies, len(calls)+1)
	at, err := replies[len(calls)].AsStrSlice()
	s.Require().NoError(err)
	seconds, _ := strconv.ParseInt(at[0], 10, 64)
	micros, _ := strconv.ParseInt(at[1], 10, 64)
	return replies[:len(calls)], seconds*1000 + micros/1000
}

// run is one call, which must succeed, with its answer and the time Redis gave it.
func (s *HoldTotalsSuite) run(source string, keys []string, args ...string) ([]int64, int64) {
	replies, now := s.atOnce(script{source, keys, args})
	answer, err := replies[0].AsIntSlice()
	s.Require().NoError(err)
	return answer, now
}

// now is Redis's clock in unix ms.
func (s *HoldTotalsSuite) now() int64 {
	_, now := s.atOnce()
	return now
}

func (s *HoldTotalsSuite) seed(key string, fieldValues ...string) {
	command := s.client.B().Hset().Key(key).FieldValue()
	for i := 0; i < len(fieldValues); i += 2 {
		command = command.FieldValue(fieldValues[i], fieldValues[i+1])
	}
	s.Require().NoError(s.client.Do(s.ctx, command.Build()).Error())
}

func (s *HoldTotalsSuite) hash(key string) map[string]string {
	values, err := s.client.Do(s.ctx, s.client.B().Hgetall().Key(key).Build()).AsStrMap()
	s.Require().NoError(err)
	return values
}

// expiresAt is when key expires in unix ms: -1 when it never does, and -2 when it is gone.
func (s *HoldTotalsSuite) expiresAt(key string) int64 {
	at, err := s.client.Do(s.ctx, s.client.B().Pexpiretime().Key(key).Build()).AsInt64()
	s.Require().NoError(err)
	return at
}

// seedHolds writes the holds every parity test starts from. Router b has two live holds and router a
// has a hold and a lease. The hash also has an expired field and a field no script can read.
func (s *HoldTotalsSuite) seedHolds(now int64, keys ...string) {
	live := ":" + strconv.FormatInt(now+600_000, 10)
	for _, key := range keys {
		s.seed(key, "u1:b", "300"+live, "fold:b", "200"+live, "mine:a", "7000"+live, "lease:a", "7000"+live,
			"gone:b", expiredHold, "junk:b", "x")
	}
}

// sameAsBefore checks that each call of this release gave the same answer, and left the same hash,
// as the first call, which runs the previous release's script.
func (s *HoldTotalsSuite) sameAsBefore(replies []rueidis.RedisMessage, base string, head ...string) {
	want, err := replies[0].AsIntSlice()
	s.Require().NoError(err)
	for i, key := range head {
		got, err := replies[i+1].AsIntSlice()
		s.Require().NoError(err)
		s.Equal(want, got, "the answer of %s", key)
		s.Equal(s.hash(base), s.hash(key), "the holds of %s", key)
		s.Equal(s.expiresAt(base), s.expiresAt(key), "the expiry of %s", key)
	}
}

// holdsParity runs the flush of the previous release and of this one, with and without a total, on
// the same seeded holds, and checks that each leaves the same hash and answers want.
func (s *HoldTotalsSuite) holdsParity(changes []string, want []int64) {
	base, _ := s.keys()
	head, _ := s.keys()
	both, totals := s.keys()
	s.seedHolds(s.now(), base, head, both)

	replies, _ := s.atOnce(
		script{baseHolds, []string{base}, append([]string{"a"}, changes...)},
		script{holdsLua, []string{head}, append([]string{"a"}, changes...)},
		script{holdsLua, []string{both, totals}, append([]string{"a", firstTotal}, changes...)},
	)

	answer, err := replies[0].AsIntSlice()
	s.Require().NoError(err)
	s.Equal(want, answer, "router b's two live holds, and the live fields left")
	s.sameAsBefore(replies, base, head, both)
	s.NotContains(s.hash(base), "gone:b", "the expired field is dropped")
}

func (s *HoldTotalsSuite) TestTheHoldsScriptAppliesChangesAsTheReleaseBefore() {
	s.holdsParity([]string{"mine", "", "new", "400:60000", "u1", "100:30000"}, []int64{500, 5})
}

func (s *HoldTotalsSuite) TestTheHoldsScriptWithNoChangesLeavesTheHoldsAsTheReleaseBefore() {
	s.holdsParity(nil, []int64{500, 4})
}

// reserveParity is holdsParity for the reservation script, with a room of 10000.
func (s *HoldTotalsSuite) reserveParity(args []string, want []int64) {
	base, _ := s.keys()
	head, _ := s.keys()
	both, totals := s.keys()
	s.seedHolds(s.now(), base, head, both)

	replies, _ := s.atOnce(
		script{baseReserve, []string{base}, append([]string{"a"}, args...)},
		script{reserveLua, []string{head}, append([]string{"a"}, args...)},
		script{reserveLua, []string{both, totals}, append([]string{"a"}, append(args, "9000:60000:1")...)},
	)

	answer, err := replies[0].AsIntSlice()
	s.Require().NoError(err)
	s.Equal(want, answer)
	s.sameAsBefore(replies, base, head, both)
}

func (s *HoldTotalsSuite) TestAReservationRenewalKeepsTheLargerFieldAsTheReleaseBefore() {
	s.reserveParity([]string{"lease", "300:1000", "10000"}, []int64{1, 500})
}

func (s *HoldTotalsSuite) TestAReservationRenewalForMoreTakesTheLargerAmountAsTheReleaseBefore() {
	s.reserveParity([]string{"mine", "8000:60000", "10000"}, []int64{1, 500})
}

func (s *HoldTotalsSuite) TestAnotherRoutersHoldOfTheSameIDIsNotCountedAsTheReleaseBefore() {
	s.reserveParity([]string{"u1", "9800:60000", "10000"}, []int64{1, 200})
}

func (s *HoldTotalsSuite) TestAHoldPastTheRoomIsRefusedAsTheReleaseBefore() {
	s.reserveParity([]string{"new", "9501:60000", "10000"}, []int64{0, 500})
}

func (s *HoldTotalsSuite) TestATotalIsWrittenBesideTheHolds() {
	holds, totals := s.keys()

	answer, now := s.run(holdsLua, []string{holds, totals}, "a", "500:60000:3", "u1", "500:60000")

	s.Equal([]int64{0, 1}, answer)
	s.Equal(map[string]string{"a": "500:" + strconv.FormatInt(now+60_000, 10) + ":3"}, s.hash(totals))
	s.Equal(now+60_000, s.expiresAt(totals), "the hash lives as long as its last field")
}

func (s *HoldTotalsSuite) TestAnAdmittedReservationWritesTheTotalWithTheHold() {
	holds, totals := s.keys()

	answer, now := s.run(reserveLua, []string{holds, totals}, "a", "u2", liveHold, "10000", "800:90000:4")

	s.Equal([]int64{1, 0}, answer)
	s.Equal(map[string]string{"a": "800:" + strconv.FormatInt(now+90_000, 10) + ":4"}, s.hash(totals))
	s.Equal(now+90_000, s.expiresAt(totals))
	s.Contains(s.hash(holds), "u2:a")
}

// renewal seeds router a's hold for u1, which is larger and lives longer than the one the call asks
// for, then renews it with a smaller hold and a total smaller than the hold it keeps. It returns the
// field the hold keeps and the totals hash.
func (s *HoldTotalsSuite) renewal() (kept string, totals string) {
	holds, totals := s.keys()
	s.seed(holds, "u1:a", "700:"+strconv.FormatInt(s.now()+600_000, 10))

	answer, _ := s.run(reserveLua, []string{holds, totals}, "a", "u1", liveHold, "10000", firstTotal)

	s.Equal([]int64{1, 0}, answer)
	kept = s.hash(holds)["u1:a"]
	s.Regexp(`^700:\d+$`, kept, "the hold keeps its larger micros")
	return kept, totals
}

func (s *HoldTotalsSuite) TestARenewalForLessWritesTheMicrosOfTheHoldItKeeps() {
	_, totals := s.renewal()

	s.Regexp(`^700:\d+:1$`, s.hash(totals)["a"])
}

func (s *HoldTotalsSuite) TestARenewalForLessWritesATotalThatLivesAsLongAsTheHoldItKeeps() {
	kept, totals := s.renewal()
	expires := kept[len("700:"):]

	s.Equal("700:"+expires+":1", s.hash(totals)["a"])
	s.Equal(expires, strconv.FormatInt(s.expiresAt(totals), 10))
}

func (s *HoldTotalsSuite) TestAReservationWithATotalSmallerThanItsHoldWritesTheHoldAsTheTotal() {
	holds, totals := s.keys()

	_, now := s.run(reserveLua, []string{holds, totals}, "a", "u2", liveHold, "10000", "299:1000:1")

	s.Equal("300:"+strconv.FormatInt(now+60_000, 10)+":1", s.hash(totals)["a"])
}

// storedTotals writes router b's total at version 1 and router a's at version 5 by flushes, and
// returns what the totals hash holds then.
func (s *HoldTotalsSuite) storedTotals() (holds, totals string, stored map[string]string) {
	holds, totals = s.keys()
	s.run(holdsLua, []string{holds, totals}, "b", otherTotal)
	s.run(holdsLua, []string{holds, totals}, "a", "500:600000:5")
	return holds, totals, s.hash(totals)
}

func (s *HoldTotalsSuite) TestAnOlderFlushLeavesTheStoredTotal() {
	holds, totals, stored := s.storedTotals()
	expires := s.expiresAt(totals)

	s.run(holdsLua, []string{holds, totals}, "a", "100:86400000:4")

	s.Equal(stored, s.hash(totals))
	s.Equal(expires, s.expiresAt(totals), "the hash keeps the expiry of the stored total")
}

func (s *HoldTotalsSuite) TestAnOlderFlushOfNothingLeavesTheStoredTotal() {
	holds, totals, stored := s.storedTotals()

	s.run(holdsLua, []string{holds, totals}, "a", "0:60000:4")

	s.Equal(stored, s.hash(totals))
}

func (s *HoldTotalsSuite) TestAnOlderReservationLeavesTheStoredTotalAndWritesItsHold() {
	holds, totals, stored := s.storedTotals()

	answer, _ := s.run(reserveLua, []string{holds, totals}, "a", "u1", liveHold, "10000", "100:60000:4")

	s.Equal([]int64{1, 0}, answer)
	s.Equal(stored, s.hash(totals))
	s.Contains(s.hash(holds), "u1:a", "the reservation's own hold is still written")
}

func (s *HoldTotalsSuite) TestTheSameVersionRewritesTheTotal() {
	holds, totals, _ := s.storedTotals()

	_, now := s.run(holdsLua, []string{holds, totals}, "a", "200:60000:5")

	s.Equal("200:"+strconv.FormatInt(now+60_000, 10)+":5", s.hash(totals)["a"])
}

func (s *HoldTotalsSuite) TestATotalOfZeroRemovesTheRoutersFieldOnly() {
	holds, totals := s.keys()
	s.run(holdsLua, []string{holds, totals}, "a", firstTotal)
	s.run(holdsLua, []string{holds, totals}, "b", otherTotal)
	theirs := s.hash(totals)["b"]

	s.run(holdsLua, []string{holds, totals}, "a", "0:60000:2")

	s.Equal(map[string]string{"b": theirs}, s.hash(totals))
}

func (s *HoldTotalsSuite) TestTheTotalsHashIsGoneWithItsLastField() {
	holds, totals := s.keys()
	s.run(holdsLua, []string{holds, totals}, "b", otherTotal)

	s.run(holdsLua, []string{holds, totals}, "b", "0:60000:2")

	s.Equal(int64(-2), s.expiresAt(totals))
}

func (s *HoldTotalsSuite) TestTheTotalsOfEveryRouterExpireByRedisClock() {
	holds, totals := s.keys()
	later := strconv.FormatInt(s.now()+600_000, 10)
	s.seed(totals, "b", expiredTotal, "a", "100:1:9", "c", "x", "d", "200:"+later+":1")

	_, now := s.run(holdsLua, []string{holds, totals}, "a", firstTotal)

	s.Equal(map[string]string{"a": "500:" + strconv.FormatInt(now+60_000, 10) + ":1", "d": "200:" + later + ":1"}, s.hash(totals),
		"the expired and unreadable fields are gone, and an expired total's version no longer counts")
	s.Equal(later, strconv.FormatInt(s.expiresAt(totals), 10), "the hash lives as long as its last field")
}

func (s *HoldTotalsSuite) TestATotalThatExpiresNowIsDropped() {
	holds, totals := s.keys()
	expiringNow := "local t = redis.call('TIME') redis.call('HSET', KEYS[1], 'b', '900:' .. (t[1] * 1000 + math.floor(t[2] / 1000)) .. ':1') return {0, 0}"

	s.atOnce(script{expiringNow, []string{totals}, nil}, script{holdsLua, []string{holds, totals}, []string{"a", firstTotal}})

	s.NotContains(s.hash(totals), "b", "a total whose expiry is Redis's now is dropped")
}

func (s *HoldTotalsSuite) TestARefusedReservationWritesNoTotal() {
	holds, totals := s.keys()
	s.seed(totals, "b", expiredTotal)

	answer, _ := s.run(reserveLua, []string{holds, totals}, "a", "u1", "600:60000", "500", "600:60000:1")

	s.Equal([]int64{0, 0}, answer)
	s.Equal(map[string]string{"b": expiredTotal}, s.hash(totals), "a refused reservation writes nothing, not even a drop")
}

// refusedBeforeAnyWrite runs both scripts with a total they must refuse with message, against a
// hold and a total of router b, and checks that neither hash nor either expiry changed. The
// reservation is admitted, so it reaches the total.
func (s *HoldTotalsSuite) refusedBeforeAnyWrite(total, message string) {
	s.refusedArgs([]string{"a", total, "u1", liveHold}, []string{"a", "u1", liveHold, "10000", total}, message)
}

func (s *HoldTotalsSuite) refusedArgs(holdsArgs, reserveArgs []string, message string) {
	s.refusedCall("holds.lua", func(holds, totals string) script {
		return script{holdsLua, []string{holds, totals}, holdsArgs}
	}, message)
	s.refusedCall("reserve.lua", func(holds, totals string) script {
		return script{reserveLua, []string{holds, totals}, reserveArgs}
	}, message)
}

// refusedCall runs the call against a hold and a total of router b, each beside an expired field,
// and checks that it fails with message and changes neither hash nor either expiry.
func (s *HoldTotalsSuite) refusedCall(name string, call func(holds, totals string) script, message string) {
	holds, totals := s.keys()
	far := strconv.FormatInt(s.now()+600_000, 10)
	s.seed(holds, "u0:b", "100:"+far, "gone:b", expiredHold)
	s.seed(totals, "b", "900:"+far+":1", "gone", expiredTotal)
	heldBefore, totalsBefore := s.hash(holds), s.hash(totals)

	replies, _ := s.atOnce(call(holds, totals))

	s.ErrorContains(replies[0].Error(), message, name)
	s.Equal(heldBefore, s.hash(holds), "the holds after %s", name)
	s.Equal(totalsBefore, s.hash(totals), "the totals after %s", name)
	s.Equal(int64(-1), s.expiresAt(holds), "the expiry of the holds after %s", name)
	s.Equal(int64(-1), s.expiresAt(totals), "the expiry of the totals after %s", name)
}

func (s *HoldTotalsSuite) TestNoTotalIsRefused() {
	s.refusedCall("holds.lua", func(holds, totals string) script {
		return script{holdsLua, []string{holds, totals}, []string{"a"}}
	}, totalFormat)
}

// The reservation refuses a total given without its key, and the key without a total, with room
// for the hold and without it. A refusal that waited for the room check would pass the second.
const (
	unpaired = "the totals key and the total must be given together"
	noRoom   = "50"
)

func (s *HoldTotalsSuite) TestATotalWithoutTheTotalsKeyIsRefused() {
	for _, room := range []string{"10000", noRoom} {
		s.refusedCall("reserve.lua with room "+room, func(holds, _ string) script {
			return script{reserveLua, []string{holds}, []string{"a", "u1", liveHold, room, firstTotal}}
		}, unpaired)
	}
}

func (s *HoldTotalsSuite) TestTheTotalsKeyWithoutATotalIsRefused() {
	for _, room := range []string{"10000", noRoom} {
		s.refusedCall("reserve.lua with room "+room, func(holds, totals string) script {
			return script{reserveLua, []string{holds, totals}, []string{"a", "u1", liveHold, room}}
		}, unpaired)
	}
}

func (s *HoldTotalsSuite) TestAnEmptyTotalIsRefused() {
	s.refusedBeforeAnyWrite("", totalFormat)
}

func (s *HoldTotalsSuite) TestATotalWithNoVersionIsRefused() {
	s.refusedBeforeAnyWrite("500:60000", totalFormat)
}

func (s *HoldTotalsSuite) TestANegativeTotalIsRefused() {
	s.refusedBeforeAnyWrite("-5:60000:1", totalFormat)
}

func (s *HoldTotalsSuite) TestAVersionThatIsNotANumberIsRefused() {
	s.refusedBeforeAnyWrite("500:60000:x", totalFormat)
}

func (s *HoldTotalsSuite) TestAVersionOfSixteenDigitsIsRefused() {
	s.refusedBeforeAnyWrite("500:60000:1000000000000000", "a version of at most 15 digits")
}

func (s *HoldTotalsSuite) TestAMicrosOfSixteenDigitsIsRefused() {
	s.refusedBeforeAnyWrite("1000000000000000:60000:1", "at most 15 digits of micros")
}

func (s *HoldTotalsSuite) TestATTLOfZeroIsRefused() {
	s.refusedBeforeAnyWrite("500:0:1", ttlRange)
}

func (s *HoldTotalsSuite) TestATTLPastADayIsRefused() {
	s.refusedBeforeAnyWrite("500:86400001:1", ttlRange)
}

func (s *HoldTotalsSuite) TestATTLOfTwentyDigitsIsRefused() {
	s.refusedBeforeAnyWrite("500:99999999999999999999:1", ttlRange)
}

func (s *HoldTotalsSuite) TestATTLOfOneMsAndOfADayAreWritten() {
	holds, totals := s.keys()

	// The total lives 1 ms, so it is read in the same MULTI that writes it.
	replies, now := s.atOnce(
		script{holdsLua, []string{holds, totals}, []string{"a", "500:1:1"}},
		script{"return redis.call('HGET', KEYS[1], ARGV[1])", []string{totals}, []string{"a"}},
	)
	written, err := replies[1].ToString()
	s.Require().NoError(err)
	s.Equal("500:"+strconv.FormatInt(now+1, 10)+":1", written)

	_, now = s.run(holdsLua, []string{holds, totals}, "b", "500:86400000:1")
	s.Equal("500:"+strconv.FormatInt(now+86_400_000, 10)+":1", s.hash(totals)["b"])
	s.Equal(now+86_400_000, s.expiresAt(totals))
}

func (s *HoldTotalsSuite) TestAVersionPastFourteenDigitsIsKeptAsSent() {
	holds, totals := s.keys()
	s.run(holdsLua, []string{holds, totals}, "a", "500:600000:100000000000000")
	s.run(holdsLua, []string{holds, totals}, "b", "100:600000:1")

	s.Contains(s.hash(totals)["a"], ":100000000000000", "router a's total is still there after router b's write")
}

func (s *HoldTotalsSuite) TestATotalOfFifteenDigitsIsKeptAsSent() {
	holds, totals := s.keys()
	s.run(holdsLua, []string{holds, totals}, "a", "999999999999999:600000:999999999999999")
	s.run(holdsLua, []string{holds, totals}, "b", "100:600000:1")

	s.Regexp(`^999999999999999:\d+:999999999999999$`, s.hash(totals)["a"])
}

func (s *HoldTotalsSuite) TestARouterOfTheReleaseBeforeAndOneOfThisReleaseCountEachOthersHolds() {
	holds, totals := s.keys()
	s.run(holdsLua, []string{holds, totals}, "a", "300:60000:1", "u1", liveHold)

	answer, _ := s.run(baseHolds, []string{holds}, "b", "u2", "200:60000")
	s.Equal([]int64{300, 2}, answer, "the router before reads this router's hold")
	answer, _ = s.run(holdsLua, []string{holds, totals}, "a", "300:60000:2")
	s.Equal([]int64{200, 2}, answer, "and this router reads the hold of the router before")
	answer, _ = s.run(baseReserve, []string{holds}, "b", "u3", "701:60000", "1000")
	s.Equal([]int64{0, 300}, answer, "the reservation of the router before counts this router's hold")
	answer, _ = s.run(reserveLua, []string{holds, totals}, "a", "u4", "801:60000", "1000", "1101:60000:3")
	s.Equal([]int64{0, 200}, answer, "and a reservation of this router counts the hold of the router before")
}
