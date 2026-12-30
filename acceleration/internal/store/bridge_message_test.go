//go:build integration

package store

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

func bridgeMessage(wamid, chatMessageID string) *BridgeMessage {
	return &BridgeMessage{
		WAMID: wamid, CustomerID: "acme-app", StreamAppPK: 4242, ChatMessageID: chatMessageID,
		PhoneNumberID: "100000000000001", Recipient: "+16505550100",
	}
}

func (s *StoreSuite) TestASentMessageIsFoundByItsChatMessage() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")))
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")), "a second insert changes nothing")

	found, err := s.store.BridgeMessages.WAMID(s.ctx, "acme-app", "chat-1")
	s.Require().NoError(err)
	s.Equal("wamid.one", found)
}

// Catches a lookup that does not filter on the customer, so one app's message id finds another's.
func (s *StoreSuite) TestAnotherCustomersChatMessageHasNoWAMID() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")))

	found, err := s.store.BridgeMessages.WAMID(s.ctx, "other-app", "chat-1")
	s.Require().NoError(err)
	s.Empty(found)
}

func (s *StoreSuite) TestABridgeMessageWithoutAWAMIDIsRefused() {
	s.Error(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("", "chat-1")))
}

func (s *StoreSuite) TestABridgeMessageOlderThanThirtyDaysIsPruned() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.old", "chat-old")))
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "UPDATE bridge_messages SET created_at = ?", time.Now().Add(-bridgeMessageKeep-time.Hour))
	s.Require().NoError(err)
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.new", "chat-new")))

	pruned, err := s.store.BridgeMessages.Prune(s.ctx, time.Now())
	s.Require().NoError(err)

	s.EqualValues(1, pruned)
	old, err := s.store.BridgeMessages.WAMID(s.ctx, "acme-app", "chat-old")
	s.Require().NoError(err)
	s.Empty(old)
	kept, err := s.store.BridgeMessages.WAMID(s.ctx, "acme-app", "chat-new")
	s.Require().NoError(err)
	s.Equal("wamid.new", kept)
}

func (s *StoreSuite) TestBridgeMessageQueryBudgets() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")))
	s.Equal(1, s.countQueries(func() {
		s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.two", "chat-2")))
	}), "Insert")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.BridgeMessages.WAMID(s.ctx, "acme-app", "chat-1")
		s.Require().NoError(err)
	}), "WAMID")
}

func (s *StoreSuite) TestAClosedThreadIsOpenAgainAfterAnUnfreeze() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	closedAt := time.Now().UTC().Truncate(time.Millisecond)

	s.Require().NoError(s.store.ChannelThreads.SetState(s.ctx, "thread-one", ChannelFrozen, closedAt))
	closed, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ChannelThreads.SetState(s.ctx, "thread-one", ChannelOpen, closedAt.Add(time.Millisecond)))
	open, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
	s.Require().NoError(err)

	s.True(closed.ClosedAt.Equal(closedAt))
	s.True(open.ClosedAt.IsZero())
}

// Catches a write that moves the newest sent time back for a message sent out of order.
func (s *StoreSuite) TestTheBridgeSentTimeOnlyMovesForward() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	newer := time.Now().UTC().Truncate(time.Millisecond)

	s.Require().NoError(s.store.ChannelThreads.SetBridgeSent(s.ctx, "thread-one", newer))
	s.Require().NoError(s.store.ChannelThreads.SetBridgeSent(s.ctx, "thread-one", newer.Add(-time.Minute)))

	found, err := s.store.ChannelThreads.Get(s.ctx, "thread-one")
	s.Require().NoError(err)
	s.True(found.BridgeSentAt.Equal(newer), "got %s", found.BridgeSentAt)
}

func (s *StoreSuite) TestTheLatestInboundMessageOfAThreadIsTheNewestClaimed() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	_, err = s.store.ChannelThreadMessages.Claim(s.ctx, "thread-one", ClaimInbound, "wamid.first")
	s.Require().NoError(err)
	_, err = s.store.ChannelThreadMessages.Claim(s.ctx, "thread-one", ClaimInbound, "wamid.second")
	s.Require().NoError(err)
	_, err = s.store.ChannelThreadMessages.Claim(s.ctx, "thread-one", ClaimReply, "reply-1")
	s.Require().NoError(err)

	latest, err := s.store.ChannelThreadMessages.LatestInbound(s.ctx, "thread-one")
	s.Require().NoError(err)
	none, err := s.store.ChannelThreadMessages.LatestInbound(s.ctx, "thread-two")
	s.Require().NoError(err)

	s.Equal("wamid.second", latest)
	s.Empty(none)
}

func (s *StoreSuite) TestAnInboundMessageIsFoundByTheDigestOfItsID() {
	_, err := s.store.ChannelThreads.Link(s.ctx, thread("thread-one", "C0000CHAN:1"))
	s.Require().NoError(err)
	wamid := "wamid.HBgLMTY1MDM4NzQzOTkVAgASGBQzQTRBNjU5OUFFRTAzODEwMTQ0RgA="
	_, err = s.store.ChannelThreadMessages.Claim(s.ctx, "thread-one", ClaimInbound, wamid)
	s.Require().NoError(err)
	sum := sha256.Sum256([]byte(wamid))

	found, err := s.store.ChannelThreadMessages.InboundByDigest(s.ctx, "thread-one", hex.EncodeToString(sum[:]))
	s.Require().NoError(err)
	elsewhere, err := s.store.ChannelThreadMessages.InboundByDigest(s.ctx, "thread-two", hex.EncodeToString(sum[:]))
	s.Require().NoError(err)

	s.Equal(wamid, found)
	s.Empty(elsewhere)
}

// Catches a deleted message forgotten after a day, as other deliveries are, which lets its late
// MessageNew through.
func (s *StoreSuite) TestADeletedChatBridgeMessageIsSeenForThreeDays() {
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "INSERT INTO deliveries_seen (scope, key, seen_at) VALUES (?, ?, ?), (?, ?, ?)",
		DeliveryScopeChatBridgeDeleted, "kept", time.Now().Add(-chatBridgeDeliveryKeptFor+time.Minute),
		DeliveryScopeChatBridgeDeleted, "expired", time.Now().Add(-chatBridgeDeliveryKeptFor-time.Minute))
	s.Require().NoError(err)
	s.store.DeliveriesSeen.pruned.Store(0)
	_, err = s.store.DeliveriesSeen.First(s.ctx, DeliveryScopeHook, "prune")
	s.Require().NoError(err)

	kept, err := s.store.DeliveriesSeen.Seen(s.ctx, DeliveryScopeChatBridgeDeleted, "kept")
	s.Require().NoError(err)
	expired, err := s.store.DeliveriesSeen.Seen(s.ctx, DeliveryScopeChatBridgeDeleted, "expired")
	s.Require().NoError(err)

	s.True(kept)
	s.False(expired)
}

func (s *StoreSuite) status(wamid string) string {
	message, err := s.store.BridgeMessages.Get(s.ctx, "acme-app", wamid)
	s.Require().NoError(err)
	return message.Status
}

func (s *StoreSuite) TestAStatusMovesASentMessageForwardOnly() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")))
	at := time.Now()
	set := func(status string) bool {
		moved, err := s.store.BridgeMessages.SetStatus(s.ctx, "acme-app", "wamid.one", status, at, 0, "")
		s.Require().NoError(err)
		return moved
	}

	s.True(set("read"))
	s.False(set("delivered"), "a late delivered after read")
	s.False(set("read"), "the same status again")
	s.Equal("read", s.status("wamid.one"))
}

func (s *StoreSuite) TestADeliveredAfterFailedProvesTheMessageArrived() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")))

	moved, err := s.store.BridgeMessages.SetStatus(s.ctx, "acme-app", "wamid.one", "failed", time.Now(), 131026, "Message undeliverable")
	s.Require().NoError(err)
	s.True(moved)
	moved, err = s.store.BridgeMessages.SetStatus(s.ctx, "acme-app", "wamid.one", "delivered", time.Now(), 0, "")
	s.Require().NoError(err)
	s.True(moved)

	message, err := s.store.BridgeMessages.Get(s.ctx, "acme-app", "wamid.one")
	s.Require().NoError(err)
	s.Equal("delivered", message.Status)
	s.Zero(message.ErrorCode, "the error of the failed status is cleared")
}

// Catches a status update that does not filter on the customer.
func (s *StoreSuite) TestAnotherCustomersStatusMovesNothing() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")))

	moved, err := s.store.BridgeMessages.SetStatus(s.ctx, "other-app", "wamid.one", "read", time.Now(), 0, "")
	s.Require().NoError(err)
	s.False(moved)
	_, err = s.store.BridgeMessages.Get(s.ctx, "other-app", "wamid.one")
	s.ErrorIs(err, ErrNoBridgeMessage)
}

func (s *StoreSuite) TestAMessageIsOvertakenByALaterOneToTheSamePersonWithTheStatus() {
	older, newer, elsewhere := bridgeMessage("wamid.older", "chat-1"), bridgeMessage("wamid.newer", "chat-2"), bridgeMessage("wamid.other", "chat-3")
	elsewhere.Recipient = "+16505550199"
	for _, message := range []*BridgeMessage{older, newer, elsewhere} {
		s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, message))
	}
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "UPDATE bridge_messages SET created_at = created_at - interval '1 minute' WHERE wamid = 'wamid.older'")
	s.Require().NoError(err)
	_, err = s.store.BridgeMessages.SetStatus(s.ctx, "acme-app", "wamid.newer", "delivered", time.Now(), 0, "")
	s.Require().NoError(err)
	_, err = s.store.BridgeMessages.SetStatus(s.ctx, "acme-app", "wamid.other", "read", time.Now(), 0, "")
	s.Require().NoError(err)
	stored, err := s.store.BridgeMessages.Get(s.ctx, "acme-app", "wamid.older")
	s.Require().NoError(err)

	delivered, err := s.store.BridgeMessages.Overtaken(s.ctx, stored, "delivered")
	s.Require().NoError(err)
	s.True(delivered)
	read, err := s.store.BridgeMessages.Overtaken(s.ctx, stored, "read")
	s.Require().NoError(err)
	s.False(read, "another person's read message does not overtake it")
}

func (s *StoreSuite) TestSendsCountsEveryWAMIDOfAChatMessage() {
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.one", "chat-1")))
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, bridgeMessage("wamid.two", "chat-1")))

	sends, err := s.store.BridgeMessages.Sends(s.ctx, "acme-app", "chat-1")
	s.Require().NoError(err)
	s.Equal(2, sends)
}
