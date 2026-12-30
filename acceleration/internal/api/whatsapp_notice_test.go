//go:build integration

package api

import (
	"context"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing/fstest"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// The bridge writes a system message into a thread channel when the person stops or starts being
// reachable on WhatsApp, once per change.

const (
	windowClosedNotice   = "WhatsApp 24-hour window closed. Messages won't be delivered until the customer writes again."
	windowReopenedNotice = "The customer replied. WhatsApp messages can be delivered again."
	optedOutNotice       = "A member of this chat opted out of WhatsApp messages. Messages won't be delivered."
	optedInNotice        = "WhatsApp messages can be delivered again."
)

// The window's end is announced once, however often its timer runs, with a push, and never
// reaches WhatsApp. Defects caught: no notice, one per timer, or the notice sent to the person.
func (s *WhatsAppChannelSuite) TestTheEndOfTheWindowIsAnnouncedOnce() {
	_, channel := s.wroteADayAgo(s.unit)
	sent := len(s.meta.sent())

	s.Require().NoError(s.closeWindow(channel))
	s.Require().NoError(s.closeWindow(channel))

	s.Equal([]string{windowClosedNotice}, s.noticeTexts(channel))
	s.Equal(false, s.notices(channel)[0]["silent"], "staff are pushed")
	s.Len(s.meta.sent(), sent, "a notice never reaches WhatsApp")
}

// A window that ends after Chat froze the channel is not announced there: staff no longer write
// in it. Catches the window notice written without the closed check the other notices have.
func (s *WhatsAppChannelSuite) TestTheEndOfTheWindowIsNotAnnouncedInAClosedChannel() {
	_, channel := s.wroteADayAgo(s.unit)
	_, err := s.store.GlobalDB().ExecContext(context.Background(), "UPDATE channel_threads SET closed_at = now() WHERE channel_id = ?", channel)
	s.Require().NoError(err)

	s.Require().NoError(s.closeWindow(channel))

	s.Empty(s.notices(channel))
}

// A person who wrote within the window is still reachable when a timer runs: nothing is
// announced. Defect caught: «window closed» posted while replies still go out.
func (s *WhatsAppChannelSuite) TestATimerWithinTheWindowAnnouncesNothing() {
	person, sent := s.digits(), len(s.meta.sent())
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Hi")))
	channel := s.threadChannel(person)
	s.took(sent + 1)

	s.Require().NoError(s.closeWindow(channel))

	s.Empty(s.notices(channel))
}

// The person writing after the window closed is announced once, silently, and the window
// closing again is announced again. Defects caught: a reopen per message, or none.
func (s *WhatsAppChannelSuite) TestAPersonWritingAfterTheWindowClosedReopensItOnce() {
	person, channel := s.wroteADayAgo(s.unit)
	s.Require().NoError(s.closeWindow(channel))

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Back again")))
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "And again")))
	s.settled()

	s.Equal([]string{windowClosedNotice, windowReopenedNotice}, s.noticeTexts(channel))
	s.Equal(true, s.notices(channel)[1]["silent"], "a reachable thread needs nobody's attention")
	s.pastTheWindow(channel)
	s.Require().NoError(s.closeWindow(channel))
	s.Equal([]string{windowClosedNotice, windowReopenedNotice, windowClosedNotice}, s.noticeTexts(channel))
}

// A line whose manifest sends an after_window template past the window still reaches the
// person, so its end is not announced. Defect caught: «window closed» on a line that sends the
// template instead.
func (s *WhatsAppChannelSuite) TestNoWindowNoticeWhenTheLineSendsATemplateAfterIt() {
	s.pinToAfterWindowTemplate()
	_, channel := s.wroteADayAgo(s.unit)

	s.Require().NoError(s.closeWindow(channel))

	s.Empty(s.notices(channel))
}

// A STOP is announced in each of the person's threads, on every line, naming nobody, and a
// START announces them reachable again, silently. A second STOP announces nothing more.
// Defects caught: the notice in the thread of the STOP alone, one per keyword, or none.
func (s *WhatsAppChannelSuite) TestAnOptOutIsAnnouncedInEveryThreadOfThePerson() {
	ctx := context.Background()
	unit, connection := s.connectNumber("")
	other := store.AgentConfig{
		CustomerID: s.customerID(), Name: "whatsapp-" + s.utils.uuid(), Mode: store.AgentModeText, Models: s.config.Models,
		Connectors: []store.ConnectorBinding{{Name: "whatsapp", ConnectorID: "whatsapp",
			Connection: store.ConnectionBinding{Type: "fixed", ConnectionID: connection}}},
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(ctx, &other))
	person, sent := s.digits(), len(s.meta.sent())
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Hi")))
	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Hi")))
	s.took(sent + 2)
	channels := s.threadChannels(person)
	s.Require().Len(channels, 2)

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "STOP")))
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "STOP")))
	s.settled()

	for _, channel := range channels {
		s.Equal([]string{optedOutNotice}, s.noticeTexts(channel), channel)
		s.NotContains(s.noticeTexts(channel)[0], person, "the notice names nobody")
	}
	s.startAgain(person)
	s.settled()
	for _, channel := range channels {
		s.Equal([]string{optedOutNotice, optedInNotice}, s.noticeTexts(channel), channel)
		s.Equal(true, s.notices(channel)[1]["silent"])
	}
	for _, message := range s.meta.sent() {
		s.NotEqual(optedOutNotice, message.text, "a notice never reaches WhatsApp")
	}
}

// closeWindow runs the end of a thread channel's window, as its channelbridge:window_close task does.
func (s *WhatsAppChannelSuite) closeWindow(channel string) error {
	return s.bridge.(*channelbridge.Bridge).CloseWindow(context.Background(), channel)
}

// notices are the system messages the bridge wrote into a channel, in order.
func (s *WhatsAppChannelSuite) notices(channel string) []map[string]any {
	var found []map[string]any
	for _, message := range s.chat.Stored(channel) {
		if message["type"] == "system" {
			found = append(found, message)
		}
	}
	return found
}

// noticeTexts are the texts of a channel's notices, in order.
func (s *WhatsAppChannelSuite) noticeTexts(channel string) []string {
	var texts []string
	for _, message := range s.notices(channel) {
		texts = append(texts, message["text"].(string))
	}
	return texts
}

// threadChannels are the test's customer's WhatsApp thread channels with a person, on every line.
func (s *WhatsAppChannelSuite) threadChannels(person string) []string {
	threads, err := s.store.ChannelThreads.ByThreadKey(context.Background(), s.customerID(), "whatsapp", person)
	s.Require().NoError(err)
	var channels []string
	for _, thread := range threads {
		channels = append(channels, thread.ChannelID)
	}
	return channels
}

// pinToAfterWindowTemplate stores whatsapp.yaml with a 24-hour reply window and an after_window
// template as revision 4, below the shipped one so no other test reads it as the latest, and
// pins the test's connection to it.
func (s *WhatsAppChannelSuite) pinToAfterWindowTemplate() {
	ctx := context.Background()
	raw, err := fs.ReadFile(providers.FS, "whatsapp.yaml")
	s.Require().NoError(err)
	revision := regexp.MustCompile(`\nrevision: \d+\n`)
	s.Require().True(revision.Match(raw))
	manifest := revision.ReplaceAllString(string(raw), "\nrevision: 4\n")
	body := "    body:\n      messaging_product: whatsapp\n      recipient_type: individual\n"
	s.Require().Contains(manifest, body)
	manifest = strings.Replace(manifest, body, "    window: 24h\n    after_window:\n      messaging_product: whatsapp\n"+
		"      to: \"+{thread.from}\"\n      type: template\n      template:\n        name: hello_world\n"+
		"        language:\n          code: en_US\n"+body, 1)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(ctx, fstest.MapFS{"whatsapp.yaml": {Data: []byte(manifest)}}))
	s.Require().NoError(s.store.ConnectorConnections.WithLocked(ctx, s.customerID(), s.connection.ID,
		func(connection *store.ConnectorConnection, _ func() error) (bool, error) {
			connection.DefinitionRevision = 4
			return true, nil
		}))
}
