//go:build integration

package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/daytona/daytonatest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A message in a channel of a type the customer's config names, callouts here, is answered by
// the Router's own session there, as the config's Stream user (chat_channels).

// memberWrites are a group channel type's grants as a customer sets one up for the agent:
// members read and write, and only the app's backend makes, changes or joins a channel.
var memberWrites = map[string][]string{"channel_member": {"read-channel", "read-channel-members", "create-message"}}

func (s *AppHooksSuite) TestAMessageInAChannelOfATypeTheConfigNamesIsAnsweredThere() {
	s.holdsType("callouts", memberWrites)
	config := s.answeringIn("callouts")
	channel := s.groupChannel("callouts", nil)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))

	reply := s.replyIn("callouts:" + channel)
	s.Require().NotNil(reply, "nobody answered in the channel")
	s.Equal(config.ID, reply["user_id"])
	s.Equal("Noted.", reply["text"])
	user, made := s.chat.User(config.ID)
	s.Require().True(made, "the agent's Stream user was not made")
	s.Equal(config.Name, user["name"])
}

// Ben writes while the agent still answers Anya: his message waits for the channel's turn her
// answer holds (answerChatChannelTurn), which is let go of once her session is closed, and a
// session of its own then answers him, reading her reply from the channel. Both are answered.
func (s *AppHooksSuite) TestAMessageWrittenWhileTheAgentAnswersIsAnsweredAfter() {
	s.holdsType("callouts", memberWrites)
	s.answeringIn("callouts")
	channel := s.groupChannel("callouts", nil)
	ctx, ben, text := context.Background(), "ben", "feel better!"
	_, err := s.chat.Client.Chat().SendMessage(ctx, "callouts", channel,
		&getstream.SendMessageRequest{Message: getstream.MessageRequest{Text: &text, UserID: &ben}})
	s.Require().NoError(err)
	writing, release := s.chat.Hold("/" + channel + "/message")

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))
	select {
	case <-writing:
	case <-time.After(settleFor):
		s.FailNow("the agent never wrote its reply")
	}
	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), strings.Replace(s.groupMessage("callouts", channel, nil),
		`"text": "I'm sick, I can't come at 6", "user": {"id": "anya", "name": "Anya"}`, `"text": "feel better!", "user": {"id": "ben", "name": "Ben"}`, 1)))
	time.Sleep(dropped)
	release()

	s.Eventually(func() bool { return s.replies("callouts:"+channel) == 2 }, settleFor, 20*time.Millisecond,
		"both messages answered")
}

// Another router holds the channel's turn, answering a message delivered there: this one
// waits, and answers once it is let go, so two routers never answer one channel at once.
func (s *AppHooksSuite) TestAChannelAnotherRouterIsAnsweringWaitsForItsTurn() {
	s.holdsType("callouts", memberWrites)
	s.answeringIn("callouts")
	channel := s.groupChannel("callouts", nil)
	cid := "callouts:" + channel
	taken, err := s.store.ChannelTurns.Take(context.Background(), store.ChannelTurn{StreamAppPK: s.appID(), CID: cid, LeasedBy: "another-router", Lease: time.Minute})
	s.Require().NoError(err)
	s.Require().True(taken)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))

	s.Never(func() bool { return s.replies(cid) > 0 }, 500*time.Millisecond, 20*time.Millisecond,
		"two routers never answer one channel at once")
	s.Require().NoError(s.store.ChannelTurns.Release(context.Background(), s.appID(), cid, "another-router"))
	s.Eventually(func() bool { return s.replies(cid) == 1 }, settleFor, 20*time.Millisecond, "answered once let go")
	s.Eventually(func() bool {
		free, err := s.store.ChannelTurns.Take(context.Background(), store.ChannelTurn{StreamAppPK: s.appID(), CID: cid, LeasedBy: "the-next-router", Lease: time.Minute})
		return err == nil && free
	}, settleFor, 20*time.Millisecond, "the turn that answered let go of the channel")
}

// replies counts the agent's finished replies in the channel cid.
func (s *RouterSuite) replies(cid string) int {
	count := 0
	for _, stored := range s.chat.Stored(cid) {
		custom, _ := stored["custom"].(map[string]any)
		written, _ := custom["support_message"].(map[string]any)
		if written["role"] == "assistant" && written["state"] == "completed" {
			count++
		}
	}
	return count
}

// The agent's own reply carries a source, as everything it stores does: answering it would be
// the agent talking to itself.
func (s *AppHooksSuite) TestTheAgentsOwnReplyInAChannelOfTheTypeIsNotAnswered() {
	s.ownReplyIsNotAnswered(conversation.SourceField)
}

// An older router marks its reply under the old name alone.
func (s *AppHooksSuite) TestAnOlderRoutersReplyInAChannelOfTheTypeIsNotAnswered() {
	s.ownReplyIsNotAnswered(conversation.LegacySourceField)
}

// ownReplyIsNotAnswered delivers the agent's reply in a channel of a type it answers in, its
// source under field, and checks that nobody answers it.
func (s *AppHooksSuite) ownReplyIsNotAnswered(field string) {
	s.holdsType("callouts", memberWrites)
	config := s.answeringIn("callouts")
	channel := s.groupChannel("callouts", nil)
	own := strings.Replace(s.groupMessage("callouts", channel, nil), `"user": {"id": "anya", "name": "Anya"}`,
		fmt.Sprintf(`"user": {"id": %q, "name": "Rota"}, %q: "agent"`, config.ID, field), 1)
	s.Require().Contains(own, field)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), own))

	s.nobodyAnswered("callouts:" + channel)
}

// A voice agent naming the type answers there in writing, as it does in a thread channel.
func (s *AppHooksSuite) TestAVoiceConfigNamingTheTypeAnswersInWriting() {
	s.holdsType("callouts", memberWrites)
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "rota-" + s.utils.uuid(), Mode: store.AgentModeVoice,
		Models: store.AgentModels{LLM: "noted/noted-model"}, Channels: store.AgentAnswersIn{Chat: []store.ChatChannel{{Type: "callouts"}}}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	channel := s.groupChannel("callouts", nil)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))

	reply := s.replyIn("callouts:" + channel)
	s.Require().NotNil(reply, "nobody answered in the channel")
	s.Equal(config.ID, reply["user_id"])
}

// A second customer's config naming the type answers in its own app alone: the type in this
// app is answered by this app's customer or nobody.
func (s *AppHooksSuite) TestAnotherCustomersConfigNamingTheTypeDoesNotAnswerInThisApp() {
	s.holdsType("callouts", memberWrites)
	other := s.numberedApp(streamAppID())
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &store.AgentConfig{
		CustomerID: other.app.ID, Name: "rota-" + s.utils.uuid(), Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"},
		Channels: store.AgentAnswersIn{Chat: []store.ChatChannel{{Type: "callouts"}}},
	}))
	channel := s.groupChannel("callouts", nil)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))

	s.nobodyAnswered("callouts:" + channel)
}

// The channel's custom data, which whoever made it wrote, names another customer, their config
// and a session's own channel: the config naming the type answers all the same, as its own
// user.
func (s *AppHooksSuite) TestTheChannelsCustomDataNamingAnotherOwnerIsNotRead() {
	s.holdsType("callouts", memberWrites)
	config := s.answeringIn("callouts")
	other := s.numberedApp(streamAppID())
	theirs := store.AgentConfig{CustomerID: other.app.ID, Name: "theirs-" + s.utils.uuid(), Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &theirs))
	custom := map[string]any{
		ConfigField: theirs.ID, conversation.CustomerField: other.app.ID, "support_agent_id": theirs.ID,
		"support_owner_id": "ben", conversation.TriggerField: conversation.SessionCommandTrigger,
	}
	channel := s.groupChannel("callouts", custom)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, custom)))

	reply := s.replyIn("callouts:" + channel)
	s.Require().NotNil(reply, "nobody answered in the channel")
	s.Equal(config.ID, reply["user_id"])
}

// The grants check an agent channel's type is held to holds for the type a config names: one
// that lets a user join any channel of it would let anybody reach the agent there.
func (s *AppHooksSuite) TestAChannelTypeWhoseGrantsLetAUserJoinIsNotAnswered() {
	s.holdsType("callouts", map[string][]string{
		"channel_member": {"read-channel", "create-message"}, "user": {"add-own-channel-membership"},
	})
	config := s.answeringIn("callouts")
	channel := s.groupChannel("callouts", nil)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))

	s.nobodyAnswered("callouts:" + channel)
	_, made := s.chat.User(config.ID)
	s.False(made, "the agent's Stream user was made for a type it does not answer in")
}

// Stream refusing to make the agent's user leaves no session open on the channel: the one
// opened before it is closed, so the next message opens its own.
func (s *AppHooksSuite) TestAnAgentUserStreamCannotMakeLeavesNoSessionOnTheChannel() {
	s.holdsType("callouts", memberWrites)
	s.answeringIn("callouts")
	channel := s.groupChannel("callouts", nil)
	s.chat.Fail(http.MethodPost, "/users")
	s.T().Cleanup(func() { s.chat.Heal(http.MethodPost, "/users") })

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))

	s.nobodyAnswered("callouts:" + channel)
	_, running := s.manager.ByConversationWhere("callouts:"+channel, func(string, int64) bool { return true })
	s.False(running, "a session was left open on the channel")
}

func (s *AppHooksSuite) TestAChannelTypeTheAppDoesNotHaveIsNotAnswered() {
	config := s.answeringIn("callouts")
	channel := s.groupChannel("callouts", nil)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("callouts", channel, nil)))

	s.nobodyAnswered("callouts:" + channel)
	_, made := s.chat.User(config.ID)
	s.False(made, "the agent's Stream user was made for a type the app does not have")
}

// A config naming one type answers in no other, and the agent channel of the same id is not
// the group channel: its sessions and workers are told nothing.
func (s *AppHooksSuite) TestAConfigNamingOneTypeAnswersInNoOther() {
	s.holdsType("shifts", memberWrites)
	s.answeringIn("callouts")
	channel := s.groupChannel("shifts", nil)

	s.Equal(http.StatusOK, s.fromApp(s.appPath("/v1/chat/hooks/stream"), s.groupMessage("shifts", channel, nil)))

	s.nobodyAnswered("shifts:" + channel)
}

// The shared app every customer writes in has no customer of its own, so no customer's
// config answers in a type there.
func (s *MessageHooksSuite) TestTheSharedAppAnswersNoChannelTypeAConfigNames() {
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &store.AgentConfig{
		CustomerID: s.customerID(), Name: "rota-" + s.utils.uuid(), Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"},
		Channels: store.AgentAnswersIn{Chat: []store.ChatChannel{{Type: "callouts"}}},
	}))
	s.chat.SetApp(chattest.App{ID: 1, ChannelTypes: map[string]map[string][]string{"agent": memberWrites, "callouts": memberWrites}, CallTypes: []string{"agent"}})
	channel := "team-" + s.utils.uuid()
	s.writesInType("callouts", channel, nil)

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", s.groupMessage("callouts", channel, nil)))

	time.Sleep(dropped)
	s.Len(s.chat.Stored("callouts:"+channel), 1, "something answered in the channel")
}

// holdsType has the app's Stream say it holds the channel type named with the grants given,
// beside the agent types the router needs.
func (s *AppHooksSuite) holdsType(name string, grants map[string][]string) {
	s.chat.SetAppFor(s.apiKey, chattest.App{
		ID:           s.appID(),
		ChannelTypes: map[string]map[string][]string{"agent": memberWrites, name: grants},
		CallTypes:    []string{"agent"},
	})
}

// answeringIn is a text config of the app's customer naming the channel types given.
func (s *AppHooksSuite) answeringIn(types ...string) store.AgentConfig {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "rota-" + s.utils.uuid(), Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"}}
	for _, named := range types {
		config.Channels.Chat = append(config.Channels.Chat, store.ChatChannel{Type: named})
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	return config
}

// groupChannel is a new channel of the type named, made by the customer's app with the custom
// data given and Anya's message in it.
func (s *AppHooksSuite) groupChannel(channelType string, custom map[string]any) string {
	channel := "team-" + s.utils.uuid()
	s.writesInType(channelType, channel, custom)
	return channel
}

// writesInType writes Anya's message in the channel channelType:channel, made with the custom
// data given when it is not there yet.
func (s *RouterSuite) writesInType(channelType, channel string, custom map[string]any) {
	ctx, person, text := context.Background(), "anya", "I'm sick, I can't come at 6"
	_, err := s.chat.Client.Chat().GetOrCreateChannel(ctx, channelType, channel,
		&getstream.GetOrCreateChannelRequest{Data: &getstream.ChannelInput{CreatedByID: &person, Custom: custom}})
	s.Require().NoError(err)
	_, err = s.chat.Client.Chat().SendMessage(ctx, channelType, channel,
		&getstream.SendMessageRequest{Message: getstream.MessageRequest{Text: &text, UserID: &person}})
	s.Require().NoError(err)
}

// groupMessage is the message.new for Anya's message in channelType:channel.
func (s *RouterSuite) groupMessage(channelType, channel string, custom map[string]any) string {
	if custom == nil {
		custom = map[string]any{}
	}
	encoded, err := json.Marshal(custom)
	s.Require().NoError(err)
	return fmt.Sprintf(`{
  "type": "message.new",
  "cid": "%s:%s",
  "channel_id": %q,
  "channel_type": %q,
  "created_at": %q,
  "channel_custom": %s,
  "message": {"id": %q, "text": "I'm sick, I can't come at 6", "user": {"id": "anya", "name": "Anya"}}
}`, channelType, channel, channel, channelType, time.Now().UTC().Format(time.RFC3339Nano), encoded, "message-"+s.utils.uuid())
}

// replyIn waits for the agent's finished reply in the channel cid, nil when none comes.
func (s *RouterSuite) replyIn(cid string) map[string]any {
	var reply map[string]any
	s.Eventually(func() bool {
		for _, stored := range s.chat.Stored(cid) {
			custom, _ := stored["custom"].(map[string]any)
			written, _ := custom["support_message"].(map[string]any)
			if written["role"] == "assistant" && written["state"] == "completed" {
				reply = stored
				return true
			}
		}
		return false
	}, settleFor, 20*time.Millisecond)
	return reply
}

// nobodyAnswered checks that the channel cid still holds Anya's message alone a while after it was
// delivered, and that no agent channel of its id was written in.
func (s *RouterSuite) nobodyAnswered(cid string) {
	time.Sleep(dropped)
	s.Len(s.chat.Stored(cid), 1, "something answered in the channel")
	_, channel, _ := strings.Cut(cid, ":")
	s.Empty(s.chat.Stored(chatlog.ChannelType+":"+channel), "something wrote in the agent channel of the same id")
}

// A delivery Stream Chat makes of a message in a channel of a type the app's own customer names
// is queued and answered there by the Router's own session; one in a type nobody names is not
// queued.
func (s *ChatInboundQueueSuite) TestADeliveryInAChannelOfATypeAConfigNamesIsQueuedAndAnsweredThere() {
	customer := s.inAppMode()
	// Types of the test's own: the deployment app's customer is the same in every test.
	named, unnamed := "callouts-"+strings.ToLower(rand.Text()), "shifts-"+strings.ToLower(rand.Text())
	config := store.AgentConfig{CustomerID: customer, Name: "rota-" + s.utils.uuid(), Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"},
		Channels: store.AgentAnswersIn{Chat: []store.ChatChannel{{Type: named}}}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	s.channelID = "team-" + s.utils.uuid()
	s.writesInType(named, s.channelID, nil)

	s.Equal(http.StatusOK, s.chatInbounds.delivers(&s.RouterSuite, s.ofType(named), s.current))
	s.answering()

	reply := s.replyIn(named + ":" + s.channelID)
	s.Require().NotNil(reply, "nobody answered in the channel")
	s.Equal(config.ID, reply["user_id"])

	s.channelID = "team-" + s.utils.uuid()
	s.writesInType(unnamed, s.channelID, nil)
	s.Equal(http.StatusOK, s.chatInbounds.delivers(&s.RouterSuite, s.ofType(unnamed), s.current))
	s.Zero(s.chatInbounds.queued(&s.RouterSuite), "a type nobody names was queued")
}

// A customer whose work in the deployment's app is only to be read any more has no channel
// there answered, as no thread there is (mayWrite).
func (s *ChatInboundQueueSuite) TestADeliveryInAChannelOfATypeForACustomerNoLongerWritingThereIsNotAnswered() {
	customer := s.inAppMode()
	named := "callouts-" + strings.ToLower(rand.Text())
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &store.AgentConfig{CustomerID: customer, Name: "rota-" + s.utils.uuid(),
		Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"}, Channels: store.AgentAnswersIn{Chat: []store.ChatChannel{{Type: named}}}}))
	s.setApps(customer, func(apps *suiteApps) { apps.readOnly[customer] = true })
	s.channelID = "team-" + s.utils.uuid()
	s.writesInType(named, s.channelID, nil)

	s.Equal(http.StatusOK, s.chatInbounds.delivers(&s.RouterSuite, s.ofType(named), s.current))
	s.answering()

	s.nobodyAnswered(named + ":" + s.channelID)
}

// A queued delivery whose answer another try already started, here or on another router, is
// not answered again (answerOnce): two tries of one message in the channel give one reply.
func (s *ChatInboundQueueSuite) TestAQueuedDeliveryInAChannelOfANamedTypeWhoseAnswerStartedIsNotAnswered() {
	customer := s.inAppMode()
	named := "callouts-" + strings.ToLower(rand.Text())
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &store.AgentConfig{CustomerID: customer, Name: "rota-" + s.utils.uuid(),
		Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"}, Channels: store.AgentAnswersIn{Chat: []store.ChatChannel{{Type: named}}}}))
	s.channelID = "team-" + s.utils.uuid()
	s.writesInType(named, s.channelID, nil)
	queued := s.queueTask(s.ofType(named))
	// Pre-settle via the async fence before answering.
	answer, settled := s.router.answerOnce(context.Background(), hookOrigin{app: suiteStreamApp, queuedMessage: queued.MessageID}, messageEvent{ChannelID: s.channelID})
	s.Require().True(answer)
	s.Require().True(settled)

	s.Require().NoError(s.router.AnswerAsyncChatInbound(context.Background(), queued))

	s.nobodyAnswered(named + ":" + s.channelID)
}

// ofType is a delivery of a message in the suite's channel under the channel type named.
func (s *ChatInboundQueueSuite) ofType(channelType string) string {
	body := strings.Replace(s.message(suiteStreamApp, "", ""), `"channel_type": "agent"`, fmt.Sprintf(`"channel_type": %q`, channelType), 1)
	s.Require().Contains(body, channelType)
	return body
}

// ChatGuestSuite is AppHooksSuite with sessions that offer search, so a guest's session in a
// channel type shows what it loses.
type ChatGuestSuite struct{ AppHooksSuite }

func TestChatGuestSuite(t *testing.T) { runSuite(t, new(ChatGuestSuite)) }

// ShadowChatGuestSuite reruns the Chat guest setup with ROUTER_PERMISSIONS_MODE=shadow, the mode production runs in.
type ShadowChatGuestSuite struct{ ChatGuestSuite }

func TestShadowChatGuestSuite(t *testing.T) {
	shadow := new(ShadowChatGuestSuite)
	shadow.permissionsMode = config.PermissionsShadow
	runSerialSuite(t, shadow)
}

func (s *ShadowChatGuestSuite) BeforeTest(suiteName, testName string) {
	runsOnly(s.T(), testName, "TestAChatGuestKeepsEveryFeatureInShadowAndIsOnlyCounted")
	s.ChatGuestSuite.BeforeTest(suiteName, testName)
}

// In shadow a Chat guest keeps what enforce takes out of their session, and each feature taken out is counted.
func (s *ShadowChatGuestSuite) TestAChatGuestKeepsEveryFeatureInShadowAndIsOnlyCounted() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.SessionConnectors))
	before := testutil.ToFloat64(counted)

	offered, _ := s.answered(s.rota(), map[string]any{"id": "guest-" + s.utils.uuid(), "role": "guest"}, "guest")

	s.Contains(offered, "search")
	s.Contains(offered, "run_code")
	s.Contains(offered, "crm__echo")
	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

func (s *ChatGuestSuite) SetupSuite() {
	s.sessionSearch = true
	s.daytona = daytonatest.Start(s.T())
	s.AppHooksSuite.SetupSuite()
}

// BeforeTest skips every test that is not one of this suite's own; AppHooksSuite runs the others.
func (s *ChatGuestSuite) BeforeTest(suiteName, testName string) {
	if !strings.HasPrefix(testName, "TestAChat") && !strings.HasPrefix(testName, "TestAnAnonymousChat") &&
		!strings.HasPrefix(testName, "TestASignedInChat") && !strings.HasPrefix(testName, "TestAGuestTheRouterMinted") &&
		!strings.HasPrefix(testName, "TestNoDeviceReaches") {
		s.T().Skip("an AppHooksSuite test, run there")
	}
	s.AppHooksSuite.BeforeTest(suiteName, testName)
}

// A guest made by Chat (POST /guest) has the role guest. The router still answers it, with no
// search, no sandbox and none of the config's connectors.
func (s *ChatGuestSuite) TestAChatGuestThatWritesInAChannelLosesWhatAGuestMayNotUse() {
	offered, _ := s.answered(s.rota(), map[string]any{"id": "guest-" + s.utils.uuid(), "role": "guest"}, "guest")

	s.lacksWhatAGuestMayNotUse(offered)
}

// Chat has anonymous users too. Read as any other role, one would get every permission.
func (s *ChatGuestSuite) TestAnAnonymousChatUserLosesWhatAnAnonymousUserMayNotUse() {
	offered, _ := s.answered(s.rota(), map[string]any{"id": "anon-" + s.utils.uuid(), "role": "anonymous"}, "anonymous")

	s.lacksWhatAGuestMayNotUse(offered)
}

// A message that leaves the role out would let a guest pass as a signed-in user, so the router reads
// the role from Chat.
func (s *ChatGuestSuite) TestAChatUserWhoseMessageLeavesTheRoleOutIsTheRoleChatHolds() {
	offered, _ := s.answered(s.rota(), map[string]any{"id": "guest-" + s.utils.uuid(), "role": "guest"}, "")

	s.lacksWhatAGuestMayNotUse(offered)
}

// The control: a signed-in user whose message leaves out the role is not made a guest.
func (s *ChatGuestSuite) TestAChatUserWhoseMessageLeavesTheRoleOutAndIsSignedInInChatKeepsTheConfigsFeatures() {
	offered, _ := s.answered(s.rota(), map[string]any{"id": "anya-" + s.utils.uuid(), "role": "user"}, "")

	s.Contains(offered, "search")
	s.Contains(offered, "run_code")
	s.Contains(offered, "crm__echo")
}

// Chat holds no role either: the router cannot say who writes, so it gives no more than a guest gets.
func (s *ChatGuestSuite) TestAChatUserWithNoRoleAnywhereIsAGuest() {
	offered, _ := s.answered(s.rota(), map[string]any{"id": "nobody-" + s.utils.uuid(), "role": ""}, "")

	s.lacksWhatAGuestMayNotUse(offered)
}

// The role cannot be read: a guest must not pass as a signed-in user because Chat did not answer.
func (s *ChatGuestSuite) TestAChatUserWhoseRoleCannotBeReadIsAGuest() {
	channelType := s.rota()
	// The router reads the agent's own user from Chat once per app, with the call that fails below.
	// This first answer makes that read, so the next answer fails only on the writer's role.
	s.answered(channelType, map[string]any{"id": "anya-" + s.utils.uuid(), "role": "user"}, "user")
	s.chat.Fail(http.MethodGet, "/users")
	s.T().Cleanup(func() { s.chat.Heal(http.MethodGet, "/users") })

	first, _ := s.answered(channelType, map[string]any{"id": "ben-" + s.utils.uuid(), "role": "user"}, "")
	second, _ := s.answered(channelType, map[string]any{"id": "cleo-" + s.utils.uuid(), "role": "user"}, "")

	s.lacksWhatAGuestMayNotUse(first)
	s.lacksWhatAGuestMayNotUse(second)
	s.Equal(1, s.warned("could not read the role of a Chat user"), "logged once a minute")
}

// A writer with a minted guest's id, whose guest record cannot be read, is answered as a guest.
func (s *ChatGuestSuite) TestAChatWriterWhoseGuestRecordCannotBeReadIsAnsweredAsAGuest() {
	s.failQueries("minted OR minted_elsewhere")

	first, _ := s.answered(s.rota(), map[string]any{"id": guestPrefix + s.utils.uuid(), "role": "user"}, "user")
	second, _ := s.answered(s.rota(), map[string]any{"id": guestPrefix + s.utils.uuid(), "role": "user"}, "user")

	s.lacksWhatAGuestMayNotUse(first)
	s.lacksWhatAGuestMayNotUse(second)
	s.Equal(1, s.warned("could not read whether the router minted a Chat user"), "logged once a minute")
}

// The two warnings are throttled apart, and per app: one read's failures, or one app's, silence no other line.
func (s *ChatGuestSuite) TestAChatWriterWarningIsThrottledPerAppAndRead() {
	const minted, role = "could not read whether the router minted a Chat user", "could not read the role of a Chat user"
	s.failQueries("minted OR minted_elsewhere")
	channelType := s.rota()
	// The first answer of an app also reads the agent's own user from Chat, with the call that fails below.
	s.answered(channelType, map[string]any{"id": guestPrefix + s.utils.uuid(), "role": "user"}, "user")
	s.chat.Fail(http.MethodGet, "/users")
	s.answered(channelType, map[string]any{"id": "ben-" + s.utils.uuid(), "role": "user"}, "")
	s.chat.Heal(http.MethodGet, "/users")
	s.Equal(1, s.warned(minted), "the first app's minted read")
	s.Equal(1, s.warned(role), "the first app's role read")

	s.SetupTest()
	s.answered(s.rota(), map[string]any{"id": guestPrefix + s.utils.uuid(), "role": "user"}, "user")

	s.Equal(1, s.warned(minted), "the second app's minted read")
}

// A guest the router minted is a user in Chat. Its role says nothing, so the router's own record decides.
func (s *ChatGuestSuite) TestAGuestTheRouterMintedIsAGuestWhateverItsChatRole() {
	id := guestPrefix + s.utils.uuid()
	s.Require().NoError(s.store.Users.InsertGuest(context.Background(), &store.User{ID: id, CustomerID: s.customerID(), Name: "Guest"}))

	offered, _ := s.answered(s.rota(), map[string]any{"id": id, "role": "user"}, "user")

	s.lacksWhatAGuestMayNotUse(offered)
}

// The router's session for an anonymous writer is the router's. If it were owned by an anonymous
// caller with no name, a device that names nobody would reach it.
func (s *ChatGuestSuite) TestNoDeviceReachesTheSessionOfAnAnonymousChatWriter() {
	writer := "anon-" + s.utils.uuid()
	_, answering := s.answered(s.rota(), map[string]any{"id": writer, "role": "anonymous"}, "anonymous")

	for name, device := range map[string]*testClient{
		"anonymous naming nobody": s.data.claiming(""), "anonymous naming the writer": s.data.claiming(writer),
		"guest": s.data.createGuest(), "signed in as the writer": s.data.signedInAs(writer),
	} {
		s.Equal(http.StatusNotFound, device.do(http.MethodGet, "/v1/agents/sessions/"+answering.ID, nil, nil), name)
	}
}

// The control, for every role that is neither guest nor anonymous: Chat's own and one the app made.
func (s *ChatGuestSuite) TestASignedInChatUserKeepsTheConfigsFeatures() {
	for _, role := range []string{"user", "admin", "shift_lead"} {
		offered, _ := s.answered(s.rota(), map[string]any{"id": "anya-" + s.utils.uuid(), "role": role}, role)

		s.Contains(offered, "search", role)
		s.Contains(offered, "run_code", role)
		s.Contains(offered, "crm__echo", role)
	}
}

// warned is how many lines the suite logged with message for the test's app. The log holds every test's lines.
func (s *ChatGuestSuite) warned(message string) int {
	count := 0
	for _, line := range strings.Split(s.logged.String(), "\n") {
		if strings.Contains(line, message) && strings.Contains(line, "app_id="+s.customerID()) {
			count++
		}
	}
	return count
}

func (s *ChatGuestSuite) lacksWhatAGuestMayNotUse(offered []string) {
	s.NotContains(offered, "search")
	s.NotContains(offered, "run_code")
	s.NotContains(offered, "crm__echo")
}

// rota is a channel type whose config binds a connector, runs code in a sandbox and searches.
func (s *ChatGuestSuite) rota() string {
	channelType := "callouts" + strings.ReplaceAll(s.utils.uuid()[:8], "-", "")
	s.holdsType(channelType, memberWrites)
	connector := s.customConnector(s.provider)
	connection, echo := s.bearerConnection(s.token, nil, connector)
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "rota-" + s.utils.uuid(), "mode": "text", "llm": "noted/noted-model", "sandbox": "daytona",
		"chat_channels": []map[string]any{{"type": channelType}},
		"connectors": []map[string]any{{"name": "crm", "connector_id": connector,
			"connection": map[string]any{"type": "fixed", "connection_id": connection}, "tools": []map[string]any{echo}}},
	}, nil))
	return channelType
}

// answered has writer (as Chat holds them) write in a new channel of channelType, with role as the
// message.new gives it. It returns the tools the model was offered and the stored session that answered.
func (s *ChatGuestSuite) answered(channelType string, writer map[string]any, role string) ([]string, store.AgentSession) {
	s.chat.PutUser(writer)
	id := writer["id"].(string)
	channel := s.teamChannel(channelType, id)
	cid := channelType + ":" + channel
	asked := "can you cover my 6pm? " + s.utils.uuid()

	s.deliversAs(channelType, channel, s.writes(channelType, channel, id, asked), id, role, asked, "")

	s.Require().NotNil(s.replyIn(cid), "the writer was not answered")
	// The session's row is written behind the reply, so it is flushed before it is read.
	s.Require().NoError(s.manager.FlushRecords(context.Background()))
	var row store.AgentSession
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&row).Where("conversation_id = ?", cid).Scan(context.Background()))
	return s.notedTools(asked), row
}

// notedTools is the names of the tools a "noted" model was offered with the request that said text.
func (s *RouterSuite) notedTools(text string) []string {
	s.notedMu.Lock()
	defer s.notedMu.Unlock()
	for _, model := range s.noted {
		for _, request := range model.requests() {
			if !slices.ContainsFunc(request.Input, func(m llm.Message) bool { return strings.Contains(m.Content, text) }) {
				continue
			}
			names := make([]string, 0, len(request.Tools))
			for _, tool := range request.Tools {
				names = append(names, tool.Name)
			}
			return names
		}
	}
	s.Failf("no request", "no noted model was asked %q", text)
	return nil
}
