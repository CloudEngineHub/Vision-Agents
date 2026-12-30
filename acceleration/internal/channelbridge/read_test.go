package channelbridge

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A message of a kind the pinned revision does not read is errUnreadKind, which take logs at info.
// A message the revision reads with another thread key is errNotRead alone, which take logs at
// warn, even when its kind is one the revision does not read. Defects caught: a misread logged at info
// as normal traffic (an unread kind matched by its id alone), and an unread kind at warn.
func (s *BridgeSuite) TestAKindTheRevisionDoesNotReadIsToldFromAMessageItReadsAnotherWay() {
	yaml, err := providers.FS.ReadFile("whatsapp.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(yaml)
	s.Require().NoError(err)
	definition, connection := store.ConnectorDefinition{Manifest: manifest}, store.ConnectorConnection{ConnectorID: "whatsapp"}
	delivery := func(kind string) core.InboundMessage {
		return core.InboundMessage{ConnectorID: "whatsapp", ProviderMessageID: "wamid.1", ThreadKey: "16505551234",
			Raw: []byte(`{"entry":[{"changes":[{"value":{"metadata":{"phone_number_id":"1"},"messages":[` +
				`{"from":"16505551234","id":"wamid.1","type":"` + kind + `","text":{"body":"Hi"}}]}}]}]}`)}
	}
	misread := delivery("text")
	misread.ThreadKey = "16505550000"
	// A kind the revision does not read, under another thread key than its sender's: the message
	// is not the one the event's read left unread, so it is a misread.
	interactiveElsewhere := delivery("interactive")
	interactiveElsewhere.ThreadKey = "16505550000"

	_, _, unread := (&Bridge{}).read(connection, definition, delivery("interactive"))
	_, _, other := (&Bridge{}).read(connection, definition, misread)
	_, _, read := (&Bridge{}).read(connection, definition, delivery("text"))
	_, _, interactiveMisread := (&Bridge{}).read(connection, definition, interactiveElsewhere)

	s.ErrorIs(unread, errUnreadKind)
	s.ErrorIs(other, errNotRead)
	s.NotErrorIs(other, errUnreadKind)
	s.NoError(read)
	s.ErrorIs(interactiveMisread, errNotRead)
	s.NotErrorIs(interactiveMisread, errUnreadKind)
}
