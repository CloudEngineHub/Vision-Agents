//go:build integration

package store

import (
	"time"
)

// The prune deletes an event that was never done 3 days after it arrived, and a done event 3 days
// after it was done. By then ChatBridgeGiveUpAfter has dropped and announced every event a drain
// reached. An event that no drain ever reached is deleted without a notice to staff.
func (s *StoreSuite) TestThePruneDeletesAChatBridgeEventNeverDoneAfterThreeDaysAndKeepsOneDoneSince() {
	channel := "prune-" + time.Now().Format("150405.000000000")
	for _, key := range []string{"undone", "done"} {
		s.Require().NoError(s.store.ChatBridgeOutbox.Add(s.ctx, &ChatBridgeEvent{Key: channel + ":" + key, ChannelID: channel,
			OccurredAt: time.Now(), StreamAppPK: 1}))
	}
	_, err := s.store.GlobalDB().ExecContext(s.ctx, `UPDATE chat_bridge_outbox SET received_at = now() - interval '4 days' WHERE key = ?`,
		channel+":undone")
	s.Require().NoError(err)
	_, err = s.store.GlobalDB().ExecContext(s.ctx,
		`UPDATE chat_bridge_outbox SET received_at = now() - interval '4 days', done_at = now() - interval '2 days' WHERE key = ?`, channel+":done")
	s.Require().NoError(err)
	s.store.ChatBridgeOutbox.pruned.Store(0)

	s.Require().NoError(s.store.ChatBridgeOutbox.prune(s.ctx))

	var kept []string
	s.Require().NoError(s.store.GlobalDB().NewSelect().Table("chat_bridge_outbox").Column("key").Where("channel_id = ?", channel).
		Scan(s.ctx, &kept))
	s.Equal([]string{channel + ":done"}, kept)
}
