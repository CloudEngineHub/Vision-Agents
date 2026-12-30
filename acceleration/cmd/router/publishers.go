package main

import (
	"context"
	"log/slog"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/limitnotice"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// This file wires every receiver of the router's outbound events, so one place lists them.
// The session's watchers are the exception. They live in internal/session, because sockets and
// the relay join them through Session.Watch and they share the session's lock, cursor and replay.
//
// Each function returns a nil interface when the deployment lacks the receiver. It never returns
// a nil pointer inside a non-nil interface.

// unhandledConnectorEvents is where a provider app's event that nothing in the router handled
// goes on to the customer's event destinations. Every delivery goes to the forwarder itself,
// which api.NewServer takes from Options.EventForwarder.
func unhandledConnectorEvents(forwarder *eventforward.Forwarder) publish.Enqueuer[eventforward.Event] {
	if forwarder == nil {
		return nil
	}
	return forwarder.Unhandled()
}

// balanceNoticeEnqueuer is where the warnings that an organization's credit is running out
// go: a notice row and a delivery per stream destination, then notified wakes the forwarder.
func balanceNoticeEnqueuer(db *store.Store, notified func(), logger *slog.Logger) publish.Enqueuer[policy.BalanceWarning] {
	if db == nil {
		return nil
	}
	return policy.NewBalanceNotices(db, notified, logger)
}

// limitHitPublisher is where a refusal at a money limit goes: the operator's Slack channel, and
// the counter of the organizations limits.refusals_by_app_organizations names.
func limitHitPublisher(notices *limitnotice.Notifier, organizations []string) publish.Publisher[policy.LimitHit] {
	var to publish.Fanout[policy.LimitHit]
	if notices != nil {
		to = append(to, notices)
	}
	if refusals := policy.NewRefusalsByApp(organizations); refusals != nil {
		to = append(to, refusals)
	}
	if len(to) == 0 {
		return nil
	}
	return to
}

// agentLogFor is the process's agent log: what sessions did, as rows the SSE logs stream reads.
// Nil without Postgres. The caller closes it after the sessions have shut down.
func agentLogFor(db *store.Store, logger *slog.Logger) *session.AgentLog {
	if db == nil {
		return nil
	}
	agentLog := session.NewAgentLog(db, logger)
	agentLog.Start()
	return agentLog
}

// agentLogPublisher is where each session's agent-log rows go: nil writes none.
func agentLogPublisher(agentLog *session.AgentLog) func(*session.Session) publish.Publisher[session.Event] {
	if agentLog == nil {
		return nil
	}
	return agentLog.For
}

// transcriptFor writes a session's transcript in the Stream app it is pinned to, using the
// client already held for that app. With timings on, each reply also records how long its turn
// took. That is for developers, not for customers.
func transcriptFor(timings bool) session.TranscriptFactory {
	return func(_ context.Context, spec session.Spec, stream streamapp.Bound, logger *slog.Logger) (session.Transcript, error) {
		if stream.Client == nil {
			return nil, errNoStreamApp
		}
		// Spec.TranscriptChannel, the channel the session's episode card names, reads the same method.
		channelType, channel := spec.ConversationChannel()
		return chatlog.New(chatlog.Options{
			AgentID:      spec.AgentID,
			Channel:      channel,
			ChannelType:  channelType,
			Opened:       spec.PersistConversation,
			CustomerID:   spec.CustomerID,
			Team:         spec.ChannelTeam,
			Agent:        chatlog.User{ID: spec.UserID, Name: spec.UserName},
			VisibleTools: spec.VisibleTools,
			Timings:      timings,
			Moderation:   spec.Moderation,
			Client:       stream.Client,
			Logger:       logger,
		})
	}
}
