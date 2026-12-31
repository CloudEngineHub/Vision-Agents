package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/agent/streamedge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/echocancel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// errNoStreamApp is a session asked to do something in Stream when the router has no app
// to do it in.
var errNoStreamApp = errors.New("router: no Stream app is configured for this customer")

// agentTokenValidity is how long the token an agent joins a call with lasts when the
// gateway signs it: longer than any call, and within the day the gateway allows.
const agentTokenValidity = 12 * time.Hour

// edgeFor joins a session's call in the Stream app the session is pinned to, with that
// app's own credential. Nothing is read from the environment: the identity is the whole
// answer, so a customer's call is never joined in whichever app the deployment names. With
// phone.echo_cancellation on, a phone caller's audio has the agent's voice taken out of it;
// a config the canceller refuses is refused here, at start, rather than on every call.
func edgeFor(clients *streamapp.Clients, phoneSettings config.Phone, transport string) (session.EdgeFactory, error) {
	if err := streamedge.ValidateTransport(streamedge.Transport(transport)); err != nil {
		return nil, err
	}
	var echo *streamedge.EchoCancellation
	if phoneSettings.EchoCancellation {
		cancelling := echocancel.Config{MaxDelay: phoneSettings.EchoMaxDelay}
		if err := echocancel.Check(cancelling); err != nil {
			return nil, err
		}
		echo = &streamedge.EchoCancellation{
			Config: cancelling,
			From: func(userID string) bool {
				_, caller := phone.CallerNumber(userID)
				return caller
			},
		}
	}
	return func(ctx context.Context, spec session.Spec, stream streamapp.Bound, logger *slog.Logger) (agent.Edge, error) {
		identity := stream.Identity
		if identity.APIKey == "" {
			return nil, errNoStreamApp
		}
		userToken := identity.UserToken
		if identity.Secret.Empty() && userToken == "" {
			// An app acted in with a forwarded token: the agent joins with a user token
			// the gateway signs, since the router holds no secret to sign one with.
			// The agent joins with the identity's own key, so its token is minted for that key.
			minted, _, err := clients.MintUserToken(ctx, stream, "", spec.UserID, agentTokenValidity)
			if err != nil {
				return nil, err
			}
			userToken = minted
		}
		return streamedge.New(streamedge.Options{
			CallID:     spec.CallID,
			CallType:   spec.CallType,
			User:       streamedge.User{ID: spec.UserID, Name: spec.UserName},
			APIKey:     identity.APIKey,
			APISecret:  identity.Secret.Reveal(),
			UserToken:  userToken,
			BaseURL:    identity.BaseURL,
			HTTPClient: clients.HTTPClient(),
			Logger:     logger,

			EchoCancellation: echo,
			Keypad:           spec.Calls.KeypadOn(),
			Transport:        streamedge.Transport(transport),
		})
	}, nil
}
