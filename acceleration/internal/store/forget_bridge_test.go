//go:build integration

package store

import (
	"time"
)

// A Link that changes the user's number while the forget runs: the forget waits for the link's
// lock and then reads the numbers, so the new number's bridge rows go with the link that names
// it. Catches the numbers read before the lock, which deletes the new link but keeps its chats.
func (s *StoreSuite) TestForgettingAUserWhileTheirLinkMovesDeletesTheNewNumbersChats() {
	s.agentConfigs()
	s.Require().NoError(s.link("anya", "+15550100"))
	channel := s.whatsAppThread("acme-app", "15550200")
	s.bridged("acme-app", channel, "+15550200")
	moving, err := s.store.global.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer moving.Rollback() //nolint:errcheck // committed below; a rollback after is a no-op
	link := &UserPhone{CustomerID: "acme-app", StreamAppPK: 4242, UserID: "anya"}
	s.Require().NoError(lockUntilCommit(s.ctx, moving, userLinkLockSeed, link.lockParts()...))
	_, err = moving.ExecContext(s.ctx, "UPDATE user_phones SET phone = '+15550200' WHERE customer_id = 'acme-app' AND user_id = 'anya'")
	s.Require().NoError(err)
	forgot := make(chan error, 1)
	go func() {
		_, err := s.store.ForgetUserSettings(s.ctx, "acme-app", "anya", "forgotten", &AuditEntry{
			CustomerID: "acme-app", ResourceType: AuditEndUser, ResourceID: "forgotten", Action: AuditUpdated, Source: AuditSourceCLI, ActorID: "ops",
		})
		forgot <- err
	}()
	s.Require().Eventually(func() bool {
		return s.countOf("pg_stat_activity WHERE datname = current_database() AND wait_event = 'advisory'") > 0
	}, 10*time.Second, 10*time.Millisecond, "the forget waits for the link's lock")

	s.Require().NoError(moving.Commit())
	s.Require().NoError(<-forgot)

	s.Zero(s.countOf("user_phones WHERE customer_id = 'acme-app' AND user_id = 'anya'"))
	s.Zero(s.bridgeRowsOf(channel, "+15550200"), "the new number's chat goes with its link")
}

// whatsAppThread links a WhatsApp chat of a customer with the number whose digits are from, as
// the channel bridge links one, and returns its thread channel id.
func (s *StoreSuite) whatsAppThread(customerID, from string) string {
	linked := &ChannelThread{
		ChannelID: "thread-" + newID(), CustomerID: customerID, ConnectorID: "whatsapp", ProviderUnitID: "unit-1",
		ThreadKey: from, ConnectionID: "connection-one", ThreadParts: map[string]string{"from": from}, StreamAppPK: 4242,
	}
	_, err := s.store.ChannelThreads.Link(s.ctx, linked)
	s.Require().NoError(err)
	return linked.ChannelID
}

// bridged gives a thread channel what the bridge records of its chat: a claimed message, a
// member, and an episode on the contact map row of number.
func (s *StoreSuite) bridged(customerID, channelID, number string) string {
	_, err := s.store.ChannelThreadMessages.Claim(s.ctx, channelID, ClaimInbound, "wamid."+newID())
	s.Require().NoError(err)
	s.Require().NoError(s.store.ChannelThreadMembers.Insert(s.ctx, channelID, number))
	row := contact(number, "agent:omni-"+newID())
	row.CustomerID = customerID
	s.made(row)
	episode := &Episode{CustomerID: customerID, ContactID: row.ID, Source: EpisodeWhatsApp, ThreadChannel: "agent:" + channelID, StartedAt: s.base}
	_, err = s.store.Episodes.Open(s.ctx, episode)
	s.Require().NoError(err)
	return episode.ID
}

// wroteTo records number's message on a line, and a code it texted that claimed no link.
func (s *StoreSuite) wroteTo(account ChannelAccount, number string) {
	_, err := s.store.ChannelDeliveries.Claim(s.ctx, account.ID, "wamid."+newID(), number)
	s.Require().NoError(err)
	window := time.Now().UTC().Truncate(time.Hour)
	reserved, err := s.store.ChannelLinkFailures.Reserve(s.ctx, account.ID, number, window, window.Add(-time.Hour), 5, 50)
	s.Require().NoError(err)
	s.Require().True(reserved)
}

// bridgeRowsOf counts the rows of the bridge and the lines that name a thread channel or a number.
func (s *StoreSuite) bridgeRowsOf(channelID, number string) int {
	return s.countOf("channel_threads WHERE channel_id = ?", channelID) +
		s.countOf("channel_thread_messages WHERE channel_id = ?", channelID) +
		s.countOf("channel_thread_members WHERE channel_id = ? OR member = ?", channelID, number) +
		s.countOf("episodes WHERE thread_channel = ?", "agent:"+channelID) +
		s.countOf("channel_deliveries WHERE from_address = ?", number) +
		s.countOf("channel_link_failures WHERE from_address = ?", number)
}

func (s *StoreSuite) TestForgettingABridgedPersonDeletesTheirChatAndTheirNumbersRowsButNotTheirOptOut() {
	s.agentConfigs()
	account := s.line("acme-app", "+15559990000")
	channel := s.whatsAppThread("acme-app", "15550100")
	s.bridged("acme-app", channel, "+15550100")
	s.wroteTo(account, "+15550100")
	s.Require().NoError(s.store.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme-app", Recipient: "+15550100", Channel: "whatsapp", Source: "keyword"}))
	// Someone else on the same line, and the same number writing to another app.
	other := s.whatsAppThread("acme-app", "15550101")
	s.bridged("acme-app", other, "+15550101")
	s.wroteTo(account, "+15550101")
	elsewhere := s.whatsAppThread("other-app", "15550100")
	// The user the person writes as in the thread channel, which a Chat user delete names.
	thread, err := s.store.ChannelThreads.Get(s.ctx, channel)
	s.Require().NoError(err)
	person := thread.PersonUserID()

	counts := s.forgetUser("acme-app", person)

	s.Zero(s.bridgeRowsOf(channel, "+15550100"), "no row ties the person to their number")
	s.EqualValues(1, counts.Threads)
	s.EqualValues(1, counts.Episodes)
	s.EqualValues(1, counts.Deliveries)
	s.EqualValues(1, counts.LinkFailures)
	optedOut, err := s.store.OptOuts.OptedOut(s.ctx, "acme-app", "+15550100", "whatsapp")
	s.Require().NoError(err)
	s.True(optedOut, "a number that said STOP is not messaged again")
	s.Equal(6, s.bridgeRowsOf(other, "+15550101"), "another person's chat stays")
	s.Equal(1, s.countOf("channel_threads WHERE channel_id = ?", elsewhere), "the same number in another app is another person")

	again := s.forgetUser("acme-app", person)
	s.Zero(again.Threads+again.Episodes+again.ThreadMembers+again.Deliveries+again.LinkFailures, "a second run deletes nothing")
}

func (s *StoreSuite) TestForgettingALinkedUserDeletesTheChatsOfTheirNumber() {
	s.agentConfigs()
	account := s.line("acme-app", "+15559990000")
	s.Require().NoError(s.link("anya", "+15550100"))
	channel := s.whatsAppThread("acme-app", "15550100")
	s.bridged("acme-app", channel, "+15550100")
	s.wroteTo(account, "+15550100")
	// A group chat the number wrote in, whose thread is someone else's.
	group := s.whatsAppThread("acme-app", "group-1")
	s.Require().NoError(s.store.ChannelThreadMembers.Insert(s.ctx, group, "+15550100"))
	s.Require().NoError(s.store.ChannelThreadMembers.Insert(s.ctx, group, "+15550102"))

	counts := s.forgetUser("acme-app", "anya")

	s.Zero(s.bridgeRowsOf(channel, "+15550100"))
	s.EqualValues(1, counts.Threads)
	s.EqualValues(2, counts.ThreadMembers, "their membership of their own chat and of the group goes")
	s.Equal(1, s.countOf("channel_threads WHERE channel_id = ?", group), "the group stays")
	s.Equal(1, s.countOf("channel_thread_members WHERE channel_id = ? AND member = '+15550102'", group), "its other member stays")
}

// idleFor makes a thread's last inbound message as old as age.
func (s *StoreSuite) idleFor(channelID string, age time.Duration) {
	_, err := s.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("last_inbound_at = ?", time.Now().Add(-age).UTC()).Where("channel_id = ?", channelID).Exec(s.ctx)
	s.Require().NoError(err)
}

func (s *StoreSuite) TestAThreadIdleForNinetyDaysIsPrunedWithItsMessagesAndEpisodes() {
	s.agentConfigs()
	idle := s.whatsAppThread("acme-app", "15550100")
	s.bridged("acme-app", idle, "+15550100")
	s.idleFor(idle, 91*24*time.Hour)
	recent := s.whatsAppThread("acme-app", "15550101")
	s.bridged("acme-app", recent, "+15550101")
	s.idleFor(recent, 89*24*time.Hour)

	pruned, err := s.store.ChannelThreads.Prune(s.ctx, time.Now())

	s.Require().NoError(err)
	s.EqualValues(1, pruned)
	s.Zero(s.bridgeRowsOf(idle, "+15550100"))
	s.Equal(4, s.bridgeRowsOf(recent, "+15550101"), "a thread written to within 90 days stays, with its rows")
}

func (s *StoreSuite) TestLineDeliveriesAndLinkCodeCountsArePrunedAfterThirtyDays() {
	account := s.line("acme-app", "+15559990000")
	_, err := s.store.ChannelDeliveries.Claim(s.ctx, account.ID, "wamid.old", "+15550100")
	s.Require().NoError(err)
	_, err = s.store.ChannelDeliveries.Claim(s.ctx, account.ID, "wamid.new", "+15550100")
	s.Require().NoError(err)
	_, err = s.store.global.NewUpdate().Model((*channelDelivery)(nil)).Set("received_at = ?", time.Now().Add(-31*24*time.Hour).UTC()).
		Where("message_id = 'wamid.old'").Exec(s.ctx)
	s.Require().NoError(err)
	for _, age := range []time.Duration{31 * 24 * time.Hour, 29 * 24 * time.Hour} {
		window := time.Now().Add(-age).UTC().Truncate(time.Hour)
		// Reserve forgets nothing older than a year back, so both windows are written.
		_, err := s.store.ChannelLinkFailures.Reserve(s.ctx, account.ID, "+15550100", window, window.Add(-365*24*time.Hour), 5, 50)
		s.Require().NoError(err)
	}

	deliveries, err := s.store.ChannelDeliveries.Prune(s.ctx, time.Now())
	s.Require().NoError(err)
	failures, err := s.store.ChannelLinkFailures.Prune(s.ctx, time.Now())
	s.Require().NoError(err)

	s.EqualValues(1, deliveries)
	s.EqualValues(1, failures)
	s.Equal(1, s.countOf("channel_deliveries WHERE message_id = 'wamid.new'"))
	s.Equal(1, s.countOf("channel_link_failures WHERE from_address = '+15550100'"))
}

// Catches a Chat user delete that erases by user id across the customer: "u1" of one Stream app
// is not "u1" of another app of the same customer.
func (s *StoreSuite) TestAChatUserDeleteErasesTheUserOfItsStreamAppAlone() {
	s.agentConfigs()
	account := s.line("acme-app", "+15559990000")
	now := time.Now().UTC()
	_, err := s.store.global.NewInsert().Model(&UserPhone{
		CustomerID: "acme-app", StreamAppPK: 4243, UserID: "u1", Phone: "+15550100", CreatedAt: now, UpdatedAt: now,
	}).Exec(s.ctx)
	s.Require().NoError(err)
	thread := &ChannelThread{
		ChannelID: "thread-" + newID(), CustomerID: "acme-app", ConnectorID: "whatsapp", ProviderUnitID: "unit-1",
		ThreadKey: "15550100", ConnectionID: "connection-one", ThreadParts: map[string]string{"from": "15550100"}, StreamAppPK: 4243,
	}
	_, err = s.store.ChannelThreads.Link(s.ctx, thread)
	s.Require().NoError(err)
	s.wroteTo(account, "+15550100")
	before := s.bridgeRowsOf(thread.ChannelID, "+15550100")

	inOtherApp, err := s.store.ForgetUserBridge(s.ctx, "acme-app", 4242, "u1")
	s.Require().NoError(err)
	kept := s.bridgeRowsOf(thread.ChannelID, "+15550100")
	inItsApp, err := s.store.ForgetUserBridge(s.ctx, "acme-app", 4243, "u1")
	s.Require().NoError(err)

	s.Positive(before)
	s.Equal(before, kept, "a delete of app 4242's u1 keeps app 4243's u1")
	s.Zero(inOtherApp.Threads)
	s.EqualValues(1, inItsApp.Threads)
	s.Zero(s.bridgeRowsOf(thread.ChannelID, "+15550100"))
}

// Catches a bridged person's Chat user delete that reaches a thread of another connector: the
// connector is read off the user id ("<connector>-<digest>").
func (s *StoreSuite) TestABridgedPersonsDeleteKeepsToTheirConnector() {
	s.agentConfigs()
	whatsapp := s.whatsAppThread("acme-app", "15550100")
	other := &ChannelThread{
		ChannelID: "thread-" + newID(), CustomerID: "acme-app", ConnectorID: "whatsapp-business", ProviderUnitID: "unit-1",
		ThreadKey: "15550100", ConnectionID: "connection-one", StreamAppPK: 4242,
	}
	_, err := s.store.ChannelThreads.Link(s.ctx, other)
	s.Require().NoError(err)

	counts, err := s.store.ForgetUserBridge(s.ctx, "acme-app", 4242, ChannelAuthorUserID("acme-app", "whatsapp-business", "unit-1", "15550100"))
	s.Require().NoError(err)

	s.EqualValues(1, counts.Threads)
	s.Zero(s.countOf("channel_threads WHERE channel_id = ?", other.ChannelID))
	s.Equal(1, s.countOf("channel_threads WHERE channel_id = ?", whatsapp))
}

// Catches an app-scoped delete that skips a number a channel line linked: its contact map row is
// pinned to no Stream app, so it is every app's, and the user's chat and deliveries still go.
func (s *StoreSuite) TestAChatUserDeleteStillErasesANumberLinkedByAChannelLine() {
	s.agentConfigs()
	account := s.line("acme-app", "+15559990000")
	s.Require().NoError(s.store.ContactMapEntries.Upsert(s.ctx, &ContactMapEntry{
		CustomerID: "acme-app", ConfigID: "agent-one", Kind: "whatsapp", Address: "+15550100", UserID: "anya",
	}))
	channel := s.whatsAppThread("acme-app", "15550100")
	s.wroteTo(account, "+15550100")

	counts, err := s.store.ForgetUserBridge(s.ctx, "acme-app", 4242, "anya")
	s.Require().NoError(err)

	s.EqualValues(1, counts.Threads)
	s.EqualValues(1, counts.Deliveries)
	s.Zero(s.bridgeRowsOf(channel, "+15550100"))
}
