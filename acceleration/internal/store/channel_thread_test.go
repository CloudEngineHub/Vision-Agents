//go:build integration

package store

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// thread is a link for a Slack-shaped thread of the acme-app customer, which a test changes
// one part of.
func thread(channelID, threadKey string) *ChannelThread {
	return &ChannelThread{
		ChannelID:      channelID,
		CustomerID:     "acme-app",
		ConnectorID:    "acme",
		ProviderUnitID: "T0000TEAM",
		ThreadKey:      threadKey,
		ConnectionID:   "connection-one",
		ThreadParts:    map[string]string{"channel": "C0000CHAN", "thread_ts": "1759740000.000100"},
		StreamAppPK:    4242,
	}
}

func (s *StoreSuite) TestTheFirstMessageOfAThreadLinksItsChannel() {
	linked := thread("thread-one", "C0000CHAN:1759740000.000100")

	created, err := s.store.ChannelThreads.Link(s.ctx, linked)

	s.Require().NoError(err)
	s.True(created)
	found, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.Equal("C0000CHAN:1759740000.000100", found.ThreadKey)
	s.Equal(map[string]string{"channel": "C0000CHAN", "thread_ts": "1759740000.000100"}, found.ThreadParts)
	s.Equal(int64(4242), found.StreamAppPK)
	s.Equal("connection-one", found.ConnectionID)
}

func (s *StoreSuite) TestASecondMessageOfAThreadKeepsItsChannelAndTakesTheLatestConnection() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	again := thread("thread-two", "C0000CHAN:1")
	again.ConnectionID = "connection-two"

	created, err := s.store.ChannelThreads.Link(s.ctx, again)

	s.Require().NoError(err)
	s.False(created)
	s.Equal("thread-one", again.ChannelID, "the thread keeps the channel it was first written to")
	found, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.Equal("connection-two", found.ConnectionID)
	_, err = s.store.ChannelThreads.Get(s.ctx, "thread-two")
	s.ErrorIs(err, ErrNoChannelThread)
}

func (s *StoreSuite) TestAnotherThreadGetsAnotherChannel() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)

	created, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-two", "C0000CHAN:2"))

	s.Require().NoError(err)
	s.True(created)
}

func (s *StoreSuite) TestTheFirstStarterOfAThreadIsTheOneKept() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	starter, err := s.store.ChannelThreads.Starter(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.Empty(starter, "nobody started it yet")

	s.Require().NoError(s.store.ChannelThreads.SetStarter(s.ctx, "thread-one", "+15550100"))
	s.Require().NoError(s.store.ChannelThreads.SetStarter(s.ctx, "thread-one", "+15550199"))

	starter, err = s.store.ChannelThreads.Starter(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.Equal("+15550100", starter)
}

// One Slack workspace can install two customers' apps, so the same thread is two threads.
func (s *StoreSuite) TestTheSameThreadOfAnotherCustomerIsAThreadOfItsOwn() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	other := thread("thread-two", "C0000CHAN:1")
	other.CustomerID = "other-app"

	created, err := s.store.ChannelThreads.Link(s.ctx, other)

	s.Require().NoError(err)
	s.True(created)
	s.Equal("thread-two", other.ChannelID)
}

func (s *StoreSuite) TestTwoFirstMessagesOfOneThreadAtOnceLinkOneChannel() {
	var wg sync.WaitGroup
	channels := make([]string, 8)
	for i := range channels {
		wg.Add(1)
		go func() {
			defer wg.Done()
			linked := thread("thread-"+newID(), "C0000CHAN:1")
			_, err := s.store.ChannelThreads.Link(s.ctx, linked)
			s.NoError(err)
			channels[i] = linked.ChannelID
		}()
	}
	wg.Wait()

	for _, channel := range channels {
		s.Equal(channels[0], channel)
	}
}

func (s *StoreSuite) TestAChannelNoThreadIsLinkedToIsNoThread() {
	_, err := s.store.ChannelThreads.Get(s.ctx, "plain-conversation")

	s.ErrorIs(err, ErrNoChannelThread)
}

func (s *StoreSuite) TestOnlyTheThreadThatWasLinkedIsLinked() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)

	for name, ask := range map[string][4]string{
		"the thread":            {"acme-app", "acme", "T0000TEAM", "C0000CHAN:1"},
		"another key":           {"acme-app", "acme", "T0000TEAM", "C0000CHAN:2"},
		"another customer":      {"other-app", "acme", "T0000TEAM", "C0000CHAN:1"},
		"another connector":     {"acme-app", "other", "T0000TEAM", "C0000CHAN:1"},
		"another provider unit": {"acme-app", "acme", "T0000OTHER", "C0000CHAN:1"},
	} {
		linked, err := s.store.ChannelThreads.Linked(s.ctx, ask[0], ask[1], ask[2], ask[3])
		s.Require().NoError(err, name)
		s.Equal(name == "the thread", linked, name)
	}
}

// A chat thread's person is read with the thread, replaced by the next one recorded, and
// forgotten by an empty one.
func (s *StoreSuite) TestAChatThreadsPersonIsReadWithItUntilItIsForgotten() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "chat-1"))
	s.Require().NoError(err)
	s.Empty(s.chatPerson("thread-one"), "a thread nobody recorded a person for")

	s.Require().NoError(s.store.ChannelThreads.SetChatPerson(s.ctx, "thread-one", "+12025550199"))
	s.Equal("+12025550199", s.chatPerson("thread-one"))
	s.Require().NoError(s.store.ChannelThreads.SetChatPerson(s.ctx, "thread-one", "+12025550188"))
	s.Equal("+12025550188", s.chatPerson("thread-one"))

	s.Require().NoError(s.store.ChannelThreads.SetChatPerson(s.ctx, "thread-one", ""))
	s.Empty(s.chatPerson("thread-one"))
}

// A thread linked again keeps its person: only the bridge, for a fresh message, says who it is.
func (s *StoreSuite) TestAThreadLinkedAgainKeepsItsChatPerson() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "chat-1"))
	s.Require().NoError(err)
	s.Require().NoError(s.store.ChannelThreads.SetChatPerson(s.ctx, "thread-one", "+12025550199"))

	_, err = s.store.ChannelThreads.Link(s.ctx, thread("thread-two", "chat-1"))

	s.Require().NoError(err)
	s.Equal("+12025550199", s.chatPerson("thread-one"))
}

// chatPerson is the person store.ChannelThread reads for a thread channel.
func (s *StoreSuite) chatPerson(channelID string) string {
	found, err := s.store.ChannelThreads.Get(s.ctx, channelID)
	s.Require().NoError(err)
	return found.ChatPerson
}

func (s *StoreSuite) TestChannelThreadQueryBudgets() {
	s.Equal(1, s.countQueries(func() {
		created, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
		s.Require().NoError(err)
		s.True(created)
	}), "Link")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
		s.Require().NoError(err)
	}), "Get")
	s.Equal(1, s.countQueries(func() {
		linked, err := s.store.ChannelThreads.Linked(s.ctx, "acme-app", "acme", "T0000TEAM", "C0000CHAN:1")
		s.Require().NoError(err)
		s.True(linked)
	}), "Linked")
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.ChannelThreads.SetChatPerson(s.ctx, "thread-one", "+12025550199")) }), "SetChatPerson")
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.ChannelThreads.SetStarter(s.ctx, "thread-one", "U0000ADA")) }), "SetStarter")
	s.Equal(1, s.countQueries(func() {
		s.Require().NoError(s.store.ChannelThreads.MarkInbound(s.ctx, "acme-app", []ChannelThreadKey{
			{ConnectorID: "acme", ProviderUnitID: "T0000TEAM", ThreadKey: "C0000CHAN:1"},
			{ConnectorID: "acme", ProviderUnitID: "T0000TEAM", ThreadKey: "C0000CHAN:2"},
			{ConnectorID: "acme", ProviderUnitID: "T0000TEAM", ThreadKey: "C0000CHAN:3"},
		}))
	}), "MarkInbound")
	s.Equal(1, s.countQueries(func() {
		starter, err := s.store.ChannelThreads.Starter(s.ctx, "thread-one")
		s.Require().NoError(err)
		s.Equal("U0000ADA", starter)
	}), "Starter")
}

func (s *StoreSuite) TestAThreadIsFoundByItsKey() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)

	found, err := s.store.ChannelThreads.GetByKey(s.ctx, "acme-app", ChannelThreadKey{ConnectorID: "acme", ProviderUnitID: "T0000TEAM", ThreadKey: "C0000CHAN:1"})
	s.Require().NoError(err)
	s.Equal("thread-one", found.ChannelID)
	_, err = s.store.ChannelThreads.GetByKey(s.ctx, "other-app", ChannelThreadKey{ConnectorID: "acme", ProviderUnitID: "T0000TEAM", ThreadKey: "C0000CHAN:1"})
	s.ErrorIs(err, ErrNoChannelThread, "another customer's thread")
}

// Notices are set only on the count they were read at, so of two writers that read the same
// count, the second learns another announced first.
func (s *StoreSuite) TestNoticesAreSetOnlyOnTheCountTheyWereReadAt() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)

	set, err := s.store.ChannelThreads.SetNotices(s.ctx, "thread-one", 0, 1)
	s.Require().NoError(err)
	s.True(set)
	set, err = s.store.ChannelThreads.SetNotices(s.ctx, "thread-one", 0, 3)
	s.Require().NoError(err)
	s.False(set, "the count moved on")

	found, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.Equal(int16(1), found.Notices)
	s.Equal(int64(1), found.NoticeSeq)
}

// A person's threads are those with their thread key on every line of the connector, not
// another connector's or another customer's.
func (s *StoreSuite) TestThreadsByThreadKeyCoverEveryLine() {
	first := thread("thread-one", "15550001")
	second := thread("thread-two", "15550001")
	second.ProviderUnitID = "T0000OTHER"
	other := thread("thread-three", "15550001")
	other.ConnectorID = "another"
	elsewhere := thread("thread-four", "15550001")
	elsewhere.CustomerID = "other-app"
	for _, linked := range []*ChannelThread{first, second, other, elsewhere} {
		_, err := s.store.ChannelThreads.Link(s.ctx, linked)
		s.Require().NoError(err)
	}

	var threads []ChannelThread
	queries := s.countQueries(func() {
		var err error
		threads, err = s.store.ChannelThreads.ByThreadKey(s.ctx, "acme-app", "acme", "15550001")
		s.Require().NoError(err)
	})

	s.Equal(1, queries)
	var channels []string
	for _, found := range threads {
		channels = append(channels, found.ChannelID)
	}
	s.ElementsMatch([]string{"thread-one", "thread-two"}, channels)
}

// Catches a router of this release and one of the release before writing one WhatsApp person
// as two Chat users while both run: a person's first thread is the unsalted user both derive.
func (s *StoreSuite) TestAWhatsAppPersonsFirstThreadIsTheUserTheReleaseBeforeWrites() {
	first := &ChannelThread{ChannelID: "thread-first", CustomerID: "acme-app", ConnectorID: WhatsAppConnector,
		ProviderUnitID: "PNID", ThreadKey: "15550003", ConnectionID: "connection-one"}

	_, err := s.store.ChannelThreads.Link(s.ctx, first)

	s.Require().NoError(err)
	s.Equal(ChannelAuthorUserID("acme-app", WhatsAppConnector, "PNID", "15550003"), first.PersonUserID())
}

// Catches a WhatsApp thread linked before bridge channels orphaned by them: its channel is of
// the agent type, as the release before made it, so its next message and its staff go on in that
// channel, not a new bridge one. A new WhatsApp thread is a bridge channel.
func (s *StoreSuite) TestAWhatsAppThreadFromBeforeBridgeChannelsKeepsItsAgentChannel() {
	_, err := s.store.global.ExecContext(s.ctx, `INSERT INTO channel_threads
		(channel_id, customer_id, connector_id, provider_unit_id, thread_key, connection_id, last_inbound_at, created_at)
		VALUES ('thread-before', 'acme-app', ?, 'PNID', '15550001', 'connection-one', now(), now())`, WhatsAppConnector)
	s.Require().NoError(err)
	again := &ChannelThread{ChannelID: "thread-again", CustomerID: "acme-app", ConnectorID: WhatsAppConnector,
		ProviderUnitID: "PNID", ThreadKey: "15550001", ConnectionID: "connection-one"}
	fresh := &ChannelThread{ChannelID: "thread-fresh", CustomerID: "acme-app", ConnectorID: WhatsAppConnector,
		ProviderUnitID: "PNID", ThreadKey: "15550002", ConnectionID: "connection-one"}

	_, err = s.store.ChannelThreads.Link(s.ctx, again)
	s.Require().NoError(err)
	_, err = s.store.ChannelThreads.Link(s.ctx, fresh)
	s.Require().NoError(err)

	s.Equal("agent:thread-before", again.CID())
	found, err := s.store.ChannelThreads.Get(s.ctx, "thread-before")
	s.Require().NoError(err)
	s.Equal("agent:thread-before", found.CID())
	stored, err := s.store.ChannelThreads.Get(s.ctx, "thread-fresh")
	s.Require().NoError(err)
	s.Equal(BridgeChannelType+":thread-fresh", stored.CID())
}

// Defect: dropping channel_threads_thread in the release that adds the open-thread index broke
// every router of the release before, which links with ON CONFLICT on the thread's columns and
// no predicate: Postgres infers no partial index from that. Its link still finds the thread.
func (s *StoreSuite) TestALinkOfTheReleaseBeforeStillFindsTheThread() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)

	before := thread("thread-two", "C0000CHAN:1")
	before.ConnectionID = "connection-two"
	before.ThreadParts = map[string]string{}
	_, err = s.store.global.NewInsert().Model(before).
		On("CONFLICT (customer_id, connector_id, provider_unit_id, thread_key) DO UPDATE").
		Set("connection_id = EXCLUDED.connection_id").
		Set("last_inbound_at = EXCLUDED.last_inbound_at").
		Returning("*").
		Exec(s.ctx)

	s.Require().NoError(err)
	s.Equal("thread-one", before.ChannelID)
	found, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.Equal("connection-two", found.ConnectionID)
}

// Defect: while channel_threads_thread stands, a link after the thread's channel closed would
// try a second row for the thread and fail on it. It keeps the closed channel instead, as the
// release before does, until the contract migration drops that index.
func (s *StoreSuite) TestAThreadLinkedAfterItsChannelClosedKeepsItWhileTheFullIndexStands() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	s.Require().NoError(s.store.ChannelThreads.SetState(s.ctx, "thread-one", ChannelFrozen, time.Now()))

	again := thread("thread-two", "C0000CHAN:1")
	created, err := s.store.ChannelThreads.Link(s.ctx, again)

	s.Require().NoError(err)
	s.False(created)
	s.Equal("thread-one", again.ChannelID)
	s.False(again.ClosedAt.IsZero(), "the closed channel is not reopened")
	threads, err := s.store.ChannelThreads.ByThreadKey(s.ctx, "acme-app", "acme", "C0000CHAN:1")
	s.Require().NoError(err)
	s.Len(threads, 1)
}

// orders are every order of the events 0 to n-1.
func orders(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var all [][]int
	for _, order := range orders(n - 1) {
		for i := 0; i <= len(order); i++ {
			all = append(all, slices.Concat(order[:i], []int{n - 1}, order[i:]))
		}
	}
	return all
}

// Chat freezes and unfreezes a channel in turn, the freezes at 10 s, 30 s and 50 s and the
// unfreezes at 20 s and 40 s, and the router can get them in any order. Once all have arrived, a
// message written while the channel was open is never ignored, and one written in the latest
// freeze is. One written in an earlier freeze may be sent (Ignores' shortcut).
func (s *StoreSuite) TestEveryArrivalOrderOfFreezesKeepsTheOpenStretchesAndTheLatestWindow() {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	channel := 0
	for n := 1; n <= 5; n++ {
		latest := (n - 1) &^ 1 // the index of the last freeze
		for _, order := range orders(n) {
			channel++
			id := fmt.Sprintf("window-%d-%s", channel, s.T().Name())
			_, err := s.store.ChannelThreads.Link(s.ctx, thread(id, fmt.Sprintf("window:%d", channel)))
			s.Require().NoError(err)
			for _, event := range order {
				state := ChannelFrozen
				if event%2 == 1 {
					state = ChannelOpen
				}
				s.Require().NoError(s.store.ChannelThreads.SetState(s.ctx, id, state, at((event+1)*10)))
			}
			got, err := s.store.ChannelThreads.Get(s.ctx, id)
			s.Require().NoError(err)
			for written := 5; written <= n*10+5; written += 10 {
				frozen := written > 10 && min(written/10-1, n-1)%2 == 0 // the last event before it is a freeze
				inLatest := written > (latest+1)*10 && (latest == n-1 || written < (latest+2)*10)
				switch {
				case !frozen:
					s.False(got.Ignores(at(written)), "arrival %v: a message written at %d s, while open, is sent", order, written)
				case inLatest:
					s.True(got.Ignores(at(written)), "arrival %v: a message written at %d s, in the latest freeze, is ignored", order, written)
				}
			}
		}
	}
}
