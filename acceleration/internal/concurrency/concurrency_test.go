//go:build integration

package concurrency

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/rueidis"
	"github.com/stretchr/testify/suite"

	_ "github.com/GetStream/Vision-Agents/acceleration/internal/testenv"

	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
)

// AddressEnvVar is where the tests look for a Redis to run against.
const AddressEnvVar = "ROUTER_REDIS_ADDR"

type SlotsSuite struct {
	suite.Suite
	redis rueidis.Client
	ctx   context.Context
	// key is unique per test so parallel runs cannot collide, and no test cleans up.
	key string
	// clock is what the suite's Slots read as now.
	clock time.Time
	slots *Slots
}

func TestSlotsSuite(t *testing.T) {
	suite.Run(t, new(SlotsSuite))
}

func (s *SlotsSuite) SetupSuite() {
	address := os.Getenv(AddressEnvVar)
	if address == "" {
		s.T().Skipf("%s not set", AddressEnvVar)
	}
	client, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{address}, DisableCache: true})
	s.Require().NoError(err)
	s.redis = client
	s.ctx = context.Background()
	s.Require().NoError(client.Do(s.ctx, client.B().Ping().Build()).Error())
}

func (s *SlotsSuite) TearDownSuite() {
	if s.redis != nil {
		s.redis.Close()
	}
}

func (s *SlotsSuite) SetupTest() {
	s.key = "test:slots:" + uuid.NewString()
	s.clock = time.Now()
	s.slots = New(s.redis, func() time.Time { return s.clock })
}

func (s *SlotsSuite) TestSlotsUpToTheLimitAreTaken() {
	_, first := s.slots.Take(s.ctx, s.key, 2, time.Minute)
	_, second := s.slots.Take(s.ctx, s.key, 2, time.Minute)

	s.True(first)
	s.True(second)
}

func (s *SlotsSuite) TestASlotOverTheLimitIsRefused() {
	s.slots.Take(s.ctx, s.key, 1, time.Minute)

	_, taken := s.slots.Take(s.ctx, s.key, 1, time.Minute)

	s.False(taken)
}

func (s *SlotsSuite) TestAReleasedSlotIsFreeAgain() {
	release, _ := s.slots.Take(s.ctx, s.key, 1, time.Minute)
	release()

	_, taken := s.slots.Take(s.ctx, s.key, 1, time.Minute)

	s.True(taken)
}

func (s *SlotsSuite) TestASlotWhoseLeaseEndedIsFreeAgain() {
	s.slots.Take(s.ctx, s.key, 1, time.Minute)
	s.clock = s.clock.Add(time.Minute + time.Second)

	_, taken := s.slots.Take(s.ctx, s.key, 1, time.Minute)

	s.True(taken, "a router that died holding the slot does not hold it forever")
}

func (s *SlotsSuite) TestAnotherKeysSlotsDoNotCount() {
	s.slots.Take(s.ctx, s.key, 1, time.Minute)

	_, taken := s.slots.Take(s.ctx, s.key+":other", 1, time.Minute)

	s.True(taken)
}

func (s *SlotsSuite) TestNoLimitTakesEverySlot() {
	s.slots.Take(s.ctx, s.key, 0, time.Minute)

	_, taken := s.slots.Take(s.ctx, s.key, 0, time.Minute)

	s.True(taken)
}

func (s *SlotsSuite) TestAHeldSlotRenewsUntilReleased() {
	realSlots := New(s.redis, nil)
	release, taken := realSlots.Hold(s.ctx, s.key, 1, 90*time.Millisecond)
	s.Require().True(taken)
	defer release()

	time.Sleep(150 * time.Millisecond)

	_, second := realSlots.Take(s.ctx, s.key, 1, time.Minute)
	s.False(second, "the held slot renewed past its first lease")

	release()
	_, after := realSlots.Take(s.ctx, s.key, 1, time.Minute)
	s.True(after, "releasing a held slot frees it at once")
}

func (s *SlotsSuite) TestRenewalDoesNotResurrectAnEvictedSlot() {
	realSlots := New(s.redis, nil)
	release, taken := realSlots.Hold(s.ctx, s.key, 1, 60*time.Millisecond)
	s.Require().True(taken)
	defer release()

	// Evict the set as if the lease lapsed and was cleared during a pod pause.
	s.Require().NoError(s.redis.Do(s.ctx, s.redis.B().Del().Key(s.key).Build()).Error())

	// Wait past several renewal ticks; ZADD XX / ZSCORE must not re-add the evicted member.
	time.Sleep(100 * time.Millisecond)

	count, err := s.redis.Do(s.ctx, s.redis.B().Zcard().Key(s.key).Build()).AsInt64()
	s.Require().NoError(err)
	s.Zero(count, "renewal must not resurrect an evicted slot")
}
