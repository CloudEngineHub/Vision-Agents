package api

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A task made in an SMS, WhatsApp or 1:1 iMessage thread (store.ScheduledTask.ChannelThread) is
// carried out in that thread: the Router opens the thread's conversation as a person's message there
// opens it (answerThread), and the reply leaves for the thread through the channel bridge, as
// every reply in a thread channel does (conversation.Service.OnFinishedReply).
//
//	the thread's row, the task's customer's and its user's     else thread_gone, final
//	ChannelBridge.Reachable                                     before the turn is paid for
//	  connection removed                                        connection_removed, final
//	  opted out                                                 channel_unreachable, final
//	  sandbox gate                                              channel_unreachable
//	  the organization may not pay (dlc.ErrUnpaid)              its code, such as insufficient_credits, final
//	  past WhatsApp's 24 h: the task's config, Reachable again with its bindings
//	    the line has no template                                outside_window, final
//	    (the whatsapp binding lists none, no waba_id, or the config is gone)
//	    the line has templates                                  the prompt says only a template reaches them
//	lease the thread's turn (store.ChannelTurns.Take)           another turn: wait
//	the session on the channel, else threadSpec on the task's config
//	  an earlier turn of the run was cut off after a template   delivered_to whatsapp, no turn
//	    went out (Session.FollowUpSentTemplate)
//	  ... after a send Meta did not answer                      outside_window past the window,
//	    (Session.FollowUpTemplateUnconfirmed)                   reply_failed inside it; final, no turn
//	  past the window, the session does not send templates      outside_window, final, no turn
//	    (Session.SendsTemplates)
//	    a session it opened whose template lookup failed         delivery_failed
//	    (Session.TemplatesUnread)
//	  the organization may not pay                              its code, final
//	  held to the end of the delivery (Session.Hold)
//	Session.FollowUp("st_<run>"), wait for its reply            no_reply, reply_failed
//	  the turn refused for money                                its code, final
//	  ("st_<run>_r1" once st_<run> was cancelled or interrupted: replyCommand)
//	Bridge.Send the reply, held from Bridge.Reply                opted out: channel_unreachable, final
//	                                                            may not pay: its code, final
//	                                                            thread removed meanwhile: thread_gone, final
//	                                                            refused: delivery_failed
//	  past the window (nothing sent)                            outside_window, final
//	any failure after the turn, when it sent a template         delivered_to whatsapp
//	  (Session.FollowUpSentTemplate)
//	close the session it opened; let go of the lease
//	delivered_to sms | whatsapp | imessage

// deliverOnThread carries out an occurrence of a task made in a thread in that thread, and
// answers where it landed once the bridge sent the agent's reply: the delivery holds the reply
// back from Bridge.Reply and sends it through the same path (Bridge.Send).
func (s *Server) deliverOnThread(ctx context.Context, delivery scheduledDelivery, channelID string) (string, string, error) {
	if s.store == nil {
		return "", "", errors.New("this router has no store to find a task's thread in")
	}
	thread, err := s.store.ChannelThreads.Get(ctx, channelID)
	if errors.Is(err, store.ErrNoChannelThread) {
		return "", "", undeliveredFinally(scheduling.ReasonThreadGone, err)
	}
	if err != nil {
		return "", "", err
	}
	// The thread is reached only under the task's customer, and only while it is still its
	// user's: the row names whose thread it is, not the task. A thread that is no one person's
	// names nobody (threadPerson), so no task's user.
	person, _ := threadPerson(thread)
	if thread.CustomerID != delivery.CustomerID || person != delivery.UserID {
		return "", "", undeliveredFinally(scheduling.ReasonThreadGone, errors.New("the task's thread is not its user's thread"))
	}
	templateOnly, err := s.threadTemplateOnly(ctx, delivery, thread)
	if err != nil {
		return "", "", threadUnreachable(err)
	}
	if templateOnly {
		delivery.Text += windowClosedNote
	}
	holder := uuid.NewString()
	if err := s.takeThreadTurn(ctx, thread, holder); err != nil {
		return "", "", err
	}
	defer func() {
		releasing, done := context.WithTimeout(context.WithoutCancel(ctx), threadTurnPoll*20)
		defer done()
		if err := s.store.ChannelTurns.Release(releasing, thread.StreamAppPK, chatlog.ChannelType+":"+thread.ChannelID, holder); err != nil {
			s.logger.Error("could not let go of a thread's turn; it runs out instead", "channel", thread.ChannelID, "error", err)
		}
	}()
	// A thread's turn has a turn's budget, which its lease outlasts (threadTurnLease).
	turn, cancelTurn := context.WithTimeout(ctx, s.askTimeout)
	defer cancelTurn()
	found, opened, err := s.taskThreadSession(turn, delivery, thread)
	if err != nil {
		return "", "", unpaid(err)
	}
	// Held to the end of the delivery, so the grace of a session nobody watches does not end
	// it in the middle of the turn (Session.Hold); a session it opened is closed first.
	releaseSession := found.Hold()
	defer releaseSession()
	if opened {
		defer func() {
			if _, err := s.sessions.Close(found.ID(), session.OwnerOf(found.Spec())); err != nil {
				s.logger.Error("could not close a thread channel's session", "channel", thread.ChannelID, "session", found.ID(), "error", err)
			}
		}()
	}
	wentOut, err := templateWentOut(found, delivery.CommandID, templateOnly)
	if err != nil {
		return "", "", err
	}
	if wentOut {
		return personalThreads[thread.ConnectorID], found.ID(), nil
	}
	// Past the window only the router's template tool reaches the person. A session the backend
	// keeps on the thread does not have it, even when its caller declared a tool of the same name,
	// so its turn would be paid for and reach nobody.
	if templateOnly && !found.SendsTemplates() {
		// A session the delivery opened, and whose template lookup failed (Bridge.Templates), may
		// get the tool on the next attempt, when the store or Meta answers, so retry. Any other
		// cause, such as a tool of the same name that the config's worker hosts, would stop the next
		// attempt too. So would a session the delivery found running, which the next attempt finds
		// again.
		if opened && found.TemplatesUnread() {
			return "", "", undelivered(scheduling.ReasonFailed, errors.New("could not read the templates of the thread's line"))
		}
		return "", "", undeliveredFinally(scheduling.ReasonOutsideWindow, stack.Wrap(channelbridge.ErrOutsideWindow))
	}
	delivery.CommandID = replyCommand(found, delivery.CommandID, delivery.Earlier)
	if err := refusedAgain(found, delivery); err != nil {
		return "", "", err
	}
	// The delivery sends the reply itself, to settle the run on whether it went out.
	replies, release := s.channelBridge.Hold(delivery.CommandID)
	defer release()
	// A retried occurrence whose turn the thread already holds is a duplicate follow-up, which
	// runs nothing (Session.FollowUp); its reply is read back, and sent unless it went out.
	_, _, retried := found.FollowUpReply(delivery.CommandID)
	if err := s.followUpWithin(turn, found, delivery); err != nil {
		return "", "", err
	}
	// The reply as the conversation stored it, with its files: as it finished, or read back
	// for a follow-up that finished on an earlier attempt. A turn refused for money fails under
	// the money (readBackReply).
	reply, err := s.readBackReply(turn, found, delivery.CommandID)
	if err == nil && !retried {
		select {
		case reply = <-replies:
		case <-turn.Done():
			return "", "", turn.Err()
		}
	}
	var sendErr error
	if err == nil {
		if sendErr = s.channelBridge.Send(reply); sendErr != nil {
			err = threadUnreachable(sendErr)
		}
	}
	// A template the turn sent reached the person even if the bridge sent no text. Past
	// WhatsApp's window the bridge does not send the reply's text, so the template may be the only
	// message they got.
	if err != nil && found.FollowUpSentTemplate(delivery.CommandID) {
		// Past the window the text is never sent, so only another refusal is worth a line.
		if sendErr != nil && !errors.Is(sendErr, channelbridge.ErrOutsideWindow) {
			s.logger.Warn("a scheduled task's template went out, but its reply could not be sent",
				"task", delivery.TaskID, "run", delivery.RunID, "reason", deliveryReason(err))
		}
		return personalThreads[thread.ConnectorID], found.ID(), nil
	}
	if err != nil {
		return "", "", err
	}
	return personalThreads[thread.ConnectorID], found.ID(), nil
}

// windowClosedNote is added to a scheduled turn's prompt on a WhatsApp thread past the 24-hour
// window, so the model knows its text will not reach the person and sends a template instead.
const windowClosedNote = "\n\nThe person last wrote on WhatsApp more than 24 hours ago, so WhatsApp will not deliver " +
	"the text you write now. Only a template you send with " + session.SendTemplateTool + " reaches them."

// templateWentOut stops a retry from running a turn again when the earlier turn under id was cut
// off (cancelled, interrupted or failed) after it started a template send. Meta bills every
// template, so a second turn could cost a second one. It returns true when the person got the
// template, and the run counts as delivered. It returns an error when the outcome of the send is
// not known, since the person may have the template, and the run ends for good: outside_window
// past the window (templateOnly), reply_failed inside it, as the turn's reply never finished.
func templateWentOut(found *session.Session, id string, templateOnly bool) (wentOut bool, err error) {
	if state, _, _ := found.FollowUpReply(id); !cutOff(state) {
		return false, nil
	}
	if found.FollowUpSentTemplate(id) {
		return true, nil
	}
	if found.FollowUpTemplateUnconfirmed(id) {
		reason := scheduling.ReasonReplyFailed
		if templateOnly {
			reason = scheduling.ReasonOutsideWindow
		}
		return false, undeliveredFinally(reason,
			errors.New("the turn was cut off after a template send with an unknown outcome, so the run is not retried"))
	}
	return false, nil
}

// threadTemplateOnly says whether only a template reaches the person of the task's thread, or
// returns the reason nothing does. Reachable reads the config only past the window, and only on a
// line that can send templates, to get the templates its binding lists. A final reason is
// returned before that read, so it holds even if the task's config was deleted. A deleted config
// lists no templates.
func (s *Server) threadTemplateOnly(ctx context.Context, delivery scheduledDelivery, thread store.ChannelThread) (bool, error) {
	return s.channelBridge.Reachable(ctx, thread, func(ctx context.Context) ([]store.ConnectorBinding, error) {
		config, err := s.store.AgentConfigs.Get(ctx, delivery.CustomerID, delivery.ConfigID)
		if errors.Is(err, store.ErrNoAgentConfig) {
			return nil, nil
		}
		return config.Connectors, err
	})
}

// taskThreadSession is the session a task's occurrence is carried out in on its thread: one a
// caller opened on the channel and keeps, or one opened for the turn on the task's config,
// answering the task's user as the thread's person, so the turn reaches their tasks (it sets
// no run going: session.armedByTask).
// opened says the delivery opened it, and so closes it.
func (s *Server) taskThreadSession(ctx context.Context, delivery scheduledDelivery, thread store.ChannelThread) (*session.Session, bool, error) {
	cid := chatlog.ChannelType + ":" + thread.ChannelID
	// Only the thread's customer opens a session on its channel today (session.Manager.resolveThreadChannel);
	// the filter keeps another customer's session off the task should that ever change.
	found, running := s.sessions.ByConversationWhere(cid, func(customer string, _ int64) bool {
		return customer == delivery.CustomerID
	})
	if running {
		return found, false, nil
	}
	config, err := s.store.AgentConfigs.Get(ctx, delivery.CustomerID, delivery.ConfigID)
	if err != nil {
		return nil, false, err
	}
	spec := threadSpec(config, thread)
	spec.ThreadPerson, spec.ThreadChannel, spec.ThreadDelivery = delivery.UserID, thread.ChannelID, personalThreads[thread.ConnectorID]
	spec.Attribution = delivery.attribution()
	spec.Origin = session.OriginRouter
	created, err := s.sessions.Create(conversation.RouterOpensThread(ctx, cid), spec)
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

// threadUnreachable is the failure a run records for a thread the bridge would not reply on.
// A removed thread or line, an opted-out person, a person past the window and an organization
// that may not pay (unpaid) stay so until somebody acts (the window opens again only when the
// person writes), so another attempt would only repeat them.
func threadUnreachable(err error) error {
	switch {
	case errors.Is(err, store.ErrNoChannelThread):
		return undeliveredFinally(scheduling.ReasonThreadGone, err)
	case errors.Is(err, store.ErrNoConnectorConnection):
		return undeliveredFinally(scheduling.ReasonConnectionRemoved, err)
	case errors.Is(err, channelbridge.ErrOptedOut):
		return undeliveredFinally(scheduling.ReasonUnreachable, err)
	case dlc.TierLimit(err) != "":
		return overTier(err)
	case errors.Is(err, channelbridge.ErrHeldBack):
		return undelivered(scheduling.ReasonUnreachable, err)
	case errors.Is(err, channelbridge.ErrOutsideWindow):
		return undeliveredFinally(scheduling.ReasonOutsideWindow, err)
	}
	return unpaid(err)
}
