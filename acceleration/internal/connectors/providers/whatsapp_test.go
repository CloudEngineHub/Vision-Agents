package providers_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// WhatsAppSuite reads the built-in whatsapp manifest (AI-879) against the core's synthetic
// WhatsApp batch (core/testdata/recorded/whatsapp.batch.json): two text messages, an image,
// and a statuses change.
type WhatsAppSuite struct {
	suite.Suite
	manifest core.Manifest
}

func TestWhatsAppSuite(t *testing.T) {
	suite.Run(t, new(WhatsAppSuite))
}

func (s *WhatsAppSuite) SetupSuite() {
	raw, err := fs.ReadFile(providers.FS, "whatsapp.yaml")
	s.Require().NoError(err)
	s.manifest, err = core.ParseManifest(raw)
	s.Require().NoError(err)
	s.Require().NotNil(s.manifest.Channel)
}

// Text messages are read as on revision 1, and the image in the batch, which has no caption,
// by its file alone (revision 3); the statuses add nothing.
// Each message is routed by the business number that received it, and its thread is the
// person's number as Meta writes it.
func (s *WhatsAppSuite) TestTextMessagesAndAPhotoWithoutACaptionAreRead() {
	raw, err := os.ReadFile(filepath.Join("..", "core", "testdata", "recorded", "whatsapp.batch.json"))
	s.Require().NoError(err)

	read, err := s.manifest.Channel.Read("whatsapp", raw)

	s.Require().NoError(err)
	var got [][]string
	for _, message := range read.Messages {
		got = append(got, []string{message.ProviderUnitID, message.ThreadKey, message.AuthorID, message.ProviderMessageID, message.Text})
	}
	s.Equal([][]string{
		{"200000000000001", "15550001111", "15550001111", "wamid.synthetic-1", "First"},
		{"200000000000001", "15550001111", "15550001111", "wamid.synthetic-2", ""},
		{"200000000000002", "15550002222", "15550002222", "wamid.synthetic-3", "Second number"},
	}, got)
	s.Equal([]core.Media{{ID: "300000000000001", MIMEType: "image/jpeg"}}, read.Messages[1].Media)
}

// Revision 3 (AI-2740) reads a photo with its file, by its id and mime type, with or without
// a caption, in a batch of every kind Meta's webhook reference shows
// (core/testdata/recorded/whatsapp.kinds.json); a video and a document with a caption are read
// by it alone, with no file, as on revision 2. Revision 5 reads a tap on a quick-reply button by
// its label. A video and a document with no caption, a sticker (an image/webp file of another
// type), a reaction, audio, location, interactive reply, an unsupported message and the
// statuses are not read. Revision 12 reads a video and a document with no caption, a sticker,
// audio, location, contacts and an unsupported message by a placeholder text; a reaction and an
// interactive reply are still not read.
func (s *WhatsAppSuite) TestAPhotoIsReadWithItsFileAndATapByItsLabel() {
	read, err := s.manifest.Channel.Read("whatsapp", s.kinds())

	s.Require().NoError(err)
	s.Equal([][]string{
		{"wamid.synthetic-kind-1", "First", ""},
		{"wamid.synthetic-kind-2", "Is this tooth chipped?", "300000000000001 image/jpeg"},
		{"wamid.synthetic-kind-3", "", "300000000000002 image/jpeg"},
		{"wamid.synthetic-kind-4", "", "300000000000003 image/jpeg"},
		{"wamid.synthetic-kind-6", "[sticker]", ""},
		{"wamid.synthetic-kind-7", "[voice message]", ""},
		{"wamid.synthetic-kind-8", "[location]", ""},
		{"wamid.synthetic-kind-9", "Yes", ""},
		{"wamid.synthetic-kind-11", "And this one?", ""},
		{"wamid.synthetic-kind-12", "My x-ray", ""},
		{"wamid.synthetic-kind-15", "[video]", ""},
		{"wamid.synthetic-kind-16", "[document]", ""},
		{"wamid.synthetic-kind-13", "[unsupported message]", ""},
		{"wamid.synthetic-kind-14", "Last", ""},
	}, s.messagesOf(read))
	s.Len(read.Skipped, 2)
}

// A tap is read by the button's label, which the person saw, and not by its payload, and only a
// connection with a waba_id takes it. Defects caught: the payload read as the person's words, so
// the agent gets an id it never wrote; a tap taken on a line that sends no templates.
func (s *WhatsAppSuite) TestATapIsReadByItsLabelNotItsPayload() {
	read, err := s.manifest.Channel.Read("whatsapp", s.tap(map[string]any{"payload": "CONFIRM_ORDER", "text": "Yes, confirm"}))

	s.Require().NoError(err)
	s.Equal([][]string{{"wamid.synthetic-tap", "Yes, confirm", ""}}, s.messagesOf(read))
	s.Equal("waba_id", read.Messages[0].Requires)
}

// A tap with no label to read is not read, as a video without a caption is not: the agent
// would get an empty message. A label Meta writes in another shape, such as an object, leaves
// the tap out and does not fail the delivery. Defect caught: such a tap read with empty text,
// or a delivery refused for one tap's odd shape.
func (s *WhatsAppSuite) TestATapWithoutALabelIsNotRead() {
	for name, button := range map[string]any{
		"no text":       map[string]any{"payload": "Yes"},
		"empty text":    map[string]any{"payload": "Yes", "text": ""},
		"null text":     map[string]any{"payload": "Yes", "text": nil},
		"text object":   map[string]any{"payload": "Yes", "text": map[string]any{"body": "Yes"}},
		"button string": "Yes",
		"null button":   nil,
	} {
		s.Run(name, func() {
			read, err := s.manifest.Channel.Read("whatsapp", s.tap(button))

			s.Require().NoError(err)
			s.Empty(read.Messages)
			s.Equal([]string{"match $.entry[*].changes[*].value.messages[*].type"}, read.Skipped)
		})
	}
}

// tap is a delivery of one quick-reply button tap with button as its button member, shaped as
// the example in Meta's button webhook reference (whatsapp.yaml, [button]).
func (s *WhatsAppSuite) tap(button any) []byte {
	raw, err := json.Marshal(map[string]any{
		"object": "whatsapp_business_account",
		"entry": []any{map[string]any{"id": "100000000000001", "changes": []any{map[string]any{
			"field": "messages",
			"value": map[string]any{
				"messaging_product": "whatsapp",
				"metadata":          map[string]any{"display_phone_number": "15550000001", "phone_number_id": "200000000000001"},
				"messages": []any{map[string]any{
					"context": map[string]any{"from": "15550000001", "id": "wamid.synthetic-template"},
					"from":    "15550001111", "id": "wamid.synthetic-tap", "timestamp": "1762250000",
					"type": "button", "button": button,
				}},
			},
		}}}},
	})
	s.Require().NoError(err)
	return raw
}

// A build before kind media (a rollback) reads a stored revision 3 as revision 2: encoding/json
// drops the media key it does not know from an also entry, and the rule left reads a photo
// by its caption alone, as base c47835b0a read revision 2: the same messages as revision 2's
// test there (TestAPhotoIsReadByItsCaptionAndNothingElseNew), with no file. The old build is
// this rule without kind media and without media_lookup.
func (s *WhatsAppSuite) TestABuildWithoutKindMediaReadsRevision3AsRevision2() {
	// Revision 5 added the button kind, the last also entry; without it the channel is revision 3's.
	// Revisions 6 to 9 changed no channel rule; revision 12 added placeholders, which this
	// build-without reading ignores as it ignores media.
	s.Require().Equal(12, s.manifest.Revision)
	older := *s.manifest.Channel
	last := older.Messages.Also[len(older.Messages.Also)-1]
	s.Require().Equal(map[string]string{"$.entry[*].changes[*].value.messages[*].type": "button"}, last.Match)
	older.Messages.Also = append([]core.MessageKind(nil), older.Messages.Also[:len(older.Messages.Also)-1]...)
	for i := range older.Messages.Also {
		older.Messages.Also[i].Media = nil
		older.Messages.Also[i].Placeholder = ""
	}
	older.Messages.MediaLookup = nil

	read, err := older.Read("whatsapp", s.kinds())

	s.Require().NoError(err)
	s.Equal([][]string{
		{"wamid.synthetic-kind-1", "First", ""},
		{"wamid.synthetic-kind-2", "Is this tooth chipped?", ""},
		{"wamid.synthetic-kind-11", "And this one?", ""},
		{"wamid.synthetic-kind-12", "My x-ray", ""},
		{"wamid.synthetic-kind-14", "Last", ""},
	}, s.messagesOf(read))
	s.Len(read.Skipped, 11)
}

// A photo's file is looked up at Graph by its id, and downloaded only from lookaside.fbsbx.com,
// the host Meta's media page and probe show (whatsapp.yaml, media_lookup).
func (s *WhatsAppSuite) TestAPhotoIsLookedUpAtGraphAndDownloadedFromLookasideOnly() {
	resolved, err := s.manifest.Resolve("bearer", map[string]string{"phone_number_id": "200000000000001"}, nil)
	s.Require().NoError(err)

	target, err := resolved.MediaLookupURL("300000000000001")
	s.Require().NoError(err)
	s.Equal("https://graph.facebook.com/v25.0/300000000000001", target)
	file, err := resolved.MediaFile([]byte(`{"url":"https://lookaside.fbsbx.com/whatsapp_business/attachments/?mid=1&ext=2&hash=3","mime_type":"image/jpeg","id":"300000000000001"}`))
	s.Require().NoError(err)
	s.Equal("https://lookaside.fbsbx.com/whatsapp_business/attachments/?mid=1&ext=2&hash=3", file)
	_, err = resolved.MediaFile([]byte(`{"url":"https://graph.facebook.com/v25.0/300000000000001"}`))
	s.Error(err, "the token goes to Graph only for the lookup")
}

// kinds is the batch of every kind Meta's webhook reference shows.
func (s *WhatsAppSuite) kinds() []byte {
	raw, err := os.ReadFile(filepath.Join("..", "core", "testdata", "recorded", "whatsapp.kinds.json"))
	s.Require().NoError(err)
	return raw
}

// messagesOf is each message read: its id, its text and its files as «id mime_type», all on
// the one business number and person of the kinds batch.
func (s *WhatsAppSuite) messagesOf(read core.ChannelEvent) [][]string {
	var got [][]string
	for _, message := range read.Messages {
		s.Equal([]string{"200000000000001", "15550001111", "15550001111"}, []string{message.ProviderUnitID, message.ThreadKey, message.AuthorID})
		var files []string
		for _, file := range message.Media {
			files = append(files, file.ID+" "+file.MIMEType)
		}
		got = append(got, []string{message.ProviderMessageID, message.Text, strings.Join(files, ",")})
	}
	return got
}

// A build before also (a rollback) reads a stored revision 2, 3 or 5 as revision 1: encoding/json
// drops the also key it does not know from the stored row, and the rule left reads the two
// text messages alone, as base did, and no tap. The old build is this rule without Also.
func (s *WhatsAppSuite) TestABuildWithoutAlsoReadsRevision5AsRevision1() {
	s.Require().NotEmpty(s.manifest.Channel.Messages.Also)
	older := *s.manifest.Channel
	older.Messages.Also = nil
	raw, err := os.ReadFile(filepath.Join("..", "core", "testdata", "recorded", "whatsapp.kinds.json"))
	s.Require().NoError(err)

	read, err := older.Read("whatsapp", raw)

	s.Require().NoError(err)
	var texts []string
	for _, message := range read.Messages {
		texts = append(texts, message.Text)
	}
	s.Equal([]string{"First", "Last"}, texts)
}

// A reply is a text message from the business number to the person's number.
func (s *WhatsAppSuite) TestAReplyIsTextFromTheBusinessNumberToThePerson() {
	resolved, err := s.manifest.Resolve("bearer", map[string]string{"phone_number_id": "200000000000001"}, nil)
	s.Require().NoError(err)

	url, body, err := resolved.Reply(core.ReplyValues{
		Text: "Yes", ProviderUnitID: "200000000000001", ThreadParts: map[string]string{"from": "15550001111"},
	})

	s.Require().NoError(err)
	s.Equal("https://graph.facebook.com/v25.0/200000000000001/messages", url)
	s.JSONEq(`{"messaging_product":"whatsapp","recipient_type":"individual","to":"+15550001111","type":"text","text":{"body":"Yes"}}`, string(body))
}

// Meta checks the events URL with a hub_challenge handshake before it delivers.
func (s *WhatsAppSuite) TestTheEventsURLAnswersMetasHandshake() {
	s.Equal(core.HandshakeHubChallenge, s.manifest.Channel.Handshake)
	s.Equal(core.SecretProviderApp, s.manifest.Channel.Verifier.Secret)
}

// Revision 5 and every later one take the WhatsApp Business Account's id beside the number, or
// no id at all. The account id stays the number either way, so the bridge finds the same
// connection for an event to that number.
func (s *WhatsAppSuite) TestRevision5TakesAWABAIDOrNone() {
	s.GreaterOrEqual(s.manifest.Revision, 5)

	without, err := s.manifest.Resolve("bearer", map[string]string{"phone_number_id": "200000000000001"}, nil)
	s.Require().NoError(err)
	s.Equal(map[string]string{"phone_number_id": "200000000000001"}, without.Inputs)

	with, err := s.manifest.Resolve("bearer", map[string]string{"phone_number_id": "200000000000001", "waba_id": "400000000000001"}, nil)
	s.Require().NoError(err)
	s.Equal(map[string]string{"phone_number_id": "200000000000001", "waba_id": "400000000000001"}, with.Inputs)

	for _, resolved := range []core.ResolvedManifest{without, with} {
		account, err := resolved.Apply(nil, nil)
		s.Require().NoError(err)
		s.Equal("200000000000001", account.AccountID)
	}
}

// A WABA id is digits in Meta's pages, so anything else is refused when the connection is made.
// "abc123" and the 33 digits keep the pattern at digits and at most 32 of them.
func (s *WhatsAppSuite) TestAWABAIDThatIsNotDigitsIsRefused() {
	for _, value := range []string{"", "waba-1", "4000 0001", "../4000", "abc123", strings.Repeat("4", 33)} {
		_, err := s.manifest.Resolve("bearer", map[string]string{"phone_number_id": "200000000000001", "waba_id": value}, nil)
		s.ErrorContains(err, "inputs.waba_id", value)
	}
}

// Revision 8 is revision 6 with only the text a form shows and owners added. Defects caught: a lost
// revision-6 field, such as waba_id's optional, or a change a connection reads.
func (s *WhatsAppSuite) TestRevision8IsRevision6WithTheFormTextAndOwners() {
	six, eight := s.stored(6), s.stored(8)
	s.Equal([]string{core.OwnerApp}, eight.Owners)

	for _, input := range eight.Inputs {
		s.NotEmpty(input.Label, input.Name)
		s.NotEmpty(input.Description, input.Name)
	}
	s.NotEmpty(eight.ProviderApp.IDLabel)
	s.NotEmpty(eight.ProviderApp.IDDescription)
	s.NotEmpty(eight.ProviderApp.SecretLabel)
	s.NotEmpty(eight.ProviderApp.SecretDescription)
	s.Len(eight.Setup.Steps, 6)
	s.True(eight.ReadsAsConnection(six))

	withoutText := eight
	withoutText.Revision, withoutText.Setup, withoutText.ProviderApp = six.Revision, six.Setup, six.ProviderApp
	withoutText.Owners = nil
	withoutText.Inputs = nil
	for _, input := range eight.Inputs {
		input.Label, input.Description = "", ""
		withoutText.Inputs = append(withoutText.Inputs, input)
	}
	s.Equal(six, withoutText)
}

// Revision 9 only rewords the webhook step, since a new record's events URL no longer ends with the
// App ID. Only the catalog shows the steps, so a connection on 8 stays current. Defects caught:
// another change slipped into 9, or the old sentence kept.
func (s *WhatsAppSuite) TestRevision9OnlyRewordsTheWebhookStepOfRevision8() {
	eight, nine := s.stored(8), s.stored(9)
	s.True(eight.ReadsAsConnection(nine))
	s.NotEqual(eight.Setup.Steps[1], nine.Setup.Steps[1])

	without := nine
	without.Revision = 8
	without.Setup.Steps = slices.Clone(nine.Setup.Steps)
	without.Setup.Steps[1] = eight.Setup.Steps[1]
	s.Equal(eight, without)
}

// Revision 12 is revision 9 with placeholders: the kinds the bridge cannot carry, and a placeholder
// on the video and document kinds. A placeholder is part of what a connection reads, so one on 9
// is not current. Defects caught: another change slipped into 12, or a placeholder kind lost.
func (s *WhatsAppSuite) TestRevision12IsRevision9WithPlaceholders() {
	s.Require().Equal(12, s.manifest.Revision)
	nine := s.stored(9)
	s.False(nine.ReadsAsConnection(s.manifest))

	without := s.manifest
	without.Revision = 9
	channel := *s.manifest.Channel
	channel.Messages.Also = nil
	for _, kind := range s.manifest.Channel.Messages.Also {
		if kind.Text != "" || kind.Placeholder == "" {
			kind.Placeholder = ""
			channel.Messages.Also = append(channel.Messages.Also, kind)
		}
	}
	without.Channel = &channel
	s.Equal(nine, without)
}

// stored is whatsapp.yaml at revision as a database holds it (internal/store/testdata).
func (s *WhatsAppSuite) stored(revision int) core.Manifest {
	raw, err := os.ReadFile(filepath.Join("..", "..", "store", "testdata", fmt.Sprintf("whatsapp-revision-%d.yaml", revision)))
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	s.Require().Equal(revision, manifest.Revision)
	return manifest
}

// A customer reads each setup step beside Meta's App Dashboard and the router's dashboard, so a
// step names the field it means by the label the dashboard shows, and points at no "here", "this
// form" or "them" the reader must guess. Defects caught: step 1 or 2 not naming the provider app
// fields (the labels the manifest itself gives, and the dashboard's Callback URL and Verify
// token), step 6 not saying the connection is the app's, and a vague pointer coming back.
func (s *WhatsAppSuite) TestTheSetupStepsNameTheFieldsTheyMean() {
	steps := s.manifest.Setup.Steps
	s.Require().Len(steps, 6)
	s.Contains(steps[0].Description, s.manifest.ProviderApp.IDLabel)
	s.Contains(steps[0].Description, s.manifest.ProviderApp.SecretLabel)
	s.Contains(steps[0].Description, "Provider app")
	s.Contains(steps[1].Description, "Callback URL")
	s.Contains(steps[1].Description, "Verify token")
	s.Contains(steps[0].Description, "Add provider app")
	s.Contains(steps[0].Description, "Keep the dialog open")
	s.Contains(steps[1].Description, "Add provider app")
	s.Contains(steps[1].Description, "Verify token fields")
	s.Contains(steps[1].Description, "The Verify token is the App ID")
	s.Contains(steps[1].Description, "copy the Events URL that this page shows for the provider app")
	s.NotContains(steps[1].Description, "once you have entered the App ID")
	s.Contains(steps[1].Description, "paste the URL and the App ID")
	s.Contains(steps[5].Description, "Choose Connect on this page")
	s.Contains(steps[5].Description, "Connect WhatsApp dialog")
	s.Contains(steps[5].Description, "owner is fixed to App")
	s.Contains(steps[5].Description, "Token")
	s.Contains(steps[5].Description, s.manifest.Inputs[0].Label)
	for _, step := range steps {
		for _, vague := range []string{" here", "this form", "owned by"} {
			s.NotContains(step.Description+" ", vague, step.Title)
		}
	}
	s.NotContains(s.manifest.ProviderApp.SecretDescription, "X-Hub-Signature-256", "a header name means nothing to a customer")
}
