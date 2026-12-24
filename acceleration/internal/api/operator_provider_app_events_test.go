//go:build integration

package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A record of Stream's app has no events id, since Stream's app has one Request URL and so can
// deliver to one customer. Its URL ends with the app id, as before, and an event sent there
// reaches that customer. Defect caught: an operator record that gets an events id, which moves
// the URL Stream's app delivers to.
func (s *OAuthClientEventsSuite) TestStreamsAppSetForACustomerIsServedOnTheProviderAppURL() {
	s.servePublicURL()
	stream := s.useOperatorApp()
	s.useApp(s.data.createApp())
	s.Require().Equal(http.StatusCreated, s.staffClient().do(http.MethodPut, operatorAppPath(s.customerID()), nil, nil))
	target := s.everyEvent("slack_bot")
	body := s.slackReaction(stream.AppID)

	status, _, _ := s.post(eventsPath("slack_bot", stream.AppID), s.signedWith(body, time.Now(), stream.SigningSecret))

	record, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.Require().NoError(err)
	s.Empty(record.EventsID)
	s.Equal(s.eventsURL("slack_bot", stream.AppID), s.storedOAuthClient("slack_bot").EventsURL)
	s.Equal(http.StatusOK, status)
	s.Equal(body, s.forwardedTo(target, 1)[0].body)
}

// Setting Stream's app for a second customer is a 409, as before: Stream's app delivers to one
// customer. Only staff can make the call. Defect caught: a second operator record saved, which
// would hold Stream's app with no events reaching it.
func (s *OAuthClientEventsSuite) TestStreamsAppSetForASecondCustomerIsRefused() {
	s.servePublicURL()
	stream := s.useOperatorApp()
	staff := s.staffClient()
	s.useApp(s.data.createApp())
	first := s.customerID()
	s.Require().Equal(http.StatusCreated, staff.do(http.MethodPut, operatorAppPath(first), nil, nil))
	s.useApp(s.data.createApp())

	s.requireStreamsAppRefused(staff, stream, first)
}

// A customer's record of Stream's app id that was saved before events URLs holds the app id as an
// operator record does, so setting Stream's app for a second customer is a 409 there too, as the
// operation's description says. Defect caught: a description that promises a 409 the store does not
// give, or a staff put that overwrites that customer's record.
func (s *OAuthClientEventsSuite) TestStreamsAppSetBesideARecordSavedBeforeEventsURLsIsRefused() {
	s.servePublicURL()
	stream := s.useOperatorApp()
	s.useApp(s.data.createApp())
	holder := s.saved("slack_bot", stream.AppID, "", s.secret())
	s.useApp(s.data.createApp())

	s.requireStreamsAppRefused(s.staffClient(), stream, holder.CustomerID)
}

// A customer who names Stream's app id in their own record gets an events URL of their own, next to
// the operator record on the URL that ends with the app id. Each event reaches only its own
// customer. Defect caught: the customer's record colliding with the operator's, or served on its
// URL.
func (s *OAuthClientEventsSuite) TestACustomersRecordOfStreamsAppIDIsServedBesideTheOperatorRecord() {
	s.servePublicURL()
	stream := s.useOperatorApp()
	s.useApp(s.data.createApp())
	s.Require().Equal(http.StatusCreated, s.staffClient().do(http.MethodPut, operatorAppPath(s.customerID()), nil, nil))
	operatorTarget := s.everyEvent("slack_bot")
	s.useApp(s.data.createApp())
	own := s.secret()
	var customer ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(stream.AppID, own), &customer))
	customerTarget := s.everyEvent("slack_bot")
	operatorBody, customerBody := s.slackReaction(stream.AppID), s.slackReaction(stream.AppID)

	operatorStatus, _, _ := s.post(eventsPath("slack_bot", stream.AppID), s.signedWith(operatorBody, time.Now(), stream.SigningSecret))
	customerStatus, _, _ := s.post(strings.TrimPrefix(customer.EventsURL, s.server.URL), s.signedWith(customerBody, time.Now(), own))
	crossed, _, _ := s.post(eventsPath("slack_bot", stream.AppID), s.signedWith(s.slackReaction(stream.AppID), time.Now(), own))

	s.Equal(s.eventsURL("slack_bot", s.eventsIDOf("slack_bot")), customer.EventsURL)
	s.Equal(http.StatusOK, operatorStatus)
	s.Equal(http.StatusOK, customerStatus)
	s.Equal(http.StatusUnauthorized, crossed, "the customer's secret does not open the operator record")
	s.Equal(operatorBody, s.forwardedTo(operatorTarget, 1)[0].body)
	s.Equal(customerBody, s.forwardedTo(customerTarget, 1)[0].body)
	s.Never(func() bool { return len(operatorTarget.requests()) > 1 || len(customerTarget.requests()) > 1 }, dropped, 20*time.Millisecond)
}

// requireStreamsAppRefused checks that setting Stream's app for the test's app's customer is a 409
// that saves no record, and that holder, the customer that already holds the app id, still holds it.
func (s *OAuthClientEventsSuite) requireStreamsAppRefused(staff *testClient, stream OperatorProviderApp, holder string) {
	status, failure := staff.failureDetail(http.MethodPut, operatorAppPath(s.customerID()), nil)

	s.Equal(http.StatusConflict, status)
	s.Equal("another app already uses this provider app", failure.Message)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	kept, err := s.store.ConnectorOAuthClients.GetByProviderApp(context.Background(), "slack_bot", stream.AppID)
	s.Require().NoError(err)
	s.Equal(holder, kept.CustomerID)
}

// useOperatorApp gives the router Stream's own Slack app for slack_bot for one test, as the
// SLACK_BOT_MCP_* variables of its environment.
func (s *OAuthClientEventsSuite) useOperatorApp() OperatorProviderApp {
	app := OperatorProviderApp{AppID: slackAppID(), ClientID: "operator-client-" + s.utils.uuid(),
		ClientSecret: "operator-secret-" + s.utils.uuid(), SigningSecret: s.secret()}
	environment := map[string]string{
		"SLACK_BOT_MCP_APP_ID": app.AppID, "SLACK_BOT_MCP_CLIENT_ID": app.ClientID,
		"SLACK_BOT_MCP_CLIENT_SECRET": app.ClientSecret, "SLACK_BOT_MCP_SIGNING_SECRET": app.SigningSecret,
	}
	was := s.router.operatorApps
	s.T().Cleanup(func() { s.router.operatorApps = was })
	s.router.operatorApps = ConnectorOperatorApps(func(name string) string { return environment[name] })
	return app
}

// storedOAuthClient is what GET .../oauth-client answers the test's app for connector.
func (s *OAuthClientEventsSuite) storedOAuthClient(connector string) StoredConnectorOAuthClient {
	var stored StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &stored))
	return stored
}
