package apierr

// Each expected value is written out, so a message, code or type that changes here shows as a failed test.
func (s *APIErrSuite) TestEverySharedFailureKeepsItsTypeCodeAndMessage() {
	for _, row := range []struct{ failure, want APIError }{
		{ErrMissingCustomer, APIError{Type: "authentication", Code: "missing_customer", Message: `the request is not authenticated: set your key ID in the api_key query parameter, and a JWT signed with the secret of the key in the Authorization header as "Bearer <jwt>"`}},
		{ErrNoConfigs, APIError{Type: "invalid_request", Code: "not_configured", Feature: "agent_configs", Message: "this deployment cannot store agent configs"}},
		{ErrUnknownConfig, APIError{Type: "not_found", Code: "not_found", Message: "the agent config does not exist"}},
		{ErrNoSessions, APIError{Type: "invalid_request", Code: "not_configured", Feature: "sessions", Message: "this deployment does not run sessions"}},
		{ErrNoManagement, APIError{Type: "invalid_request", Code: "not_configured", Feature: "management", Message: "this deployment does not run the management API"}},
		{ErrUnknownSession, APIError{Type: "not_found", Code: "not_found", Message: "the session does not exist"}},
		{ErrTeamsUnreadable, APIError{Type: "unavailable", Code: "unavailable", Message: "the router cannot read the teams of the user from Stream now: try again later"}},
		{SessionExists("s-1"), APIError{Type: "conflict", Code: "conflict", Message: `the session with ID "s-1" already exists`}},
		{ErrNoChorusASR, APIError{Type: "invalid_request", Code: "not_configured", Feature: "chorus_asr", Message: `this deployment cannot use the floor_control model ` +
			`"stream/chorus-asr": use "flow-controller"`}},
		{ErrEndOfTurn, APIError{Type: "invalid_request", Code: "invalid_request", Message: "end_of_turn is not supported: set floor_control.model and floor_control.max_wait_ms"}},
		{ErrCallWithPhone, APIError{Type: "invalid_request", Code: "invalid_request", Message: "a phone session cannot join another call: " +
			"remove call from the request"}},
		{ErrCallInAnotherApp, APIError{Type: "invalid_request", Code: "invalid_request", Message: "the call is in a different Stream app from the session"}},
		{ErrCallInSharedApp, APIError{Type: "permission", Code: "forbidden", Message: "a session in a shared Stream app cannot join an existing call: " +
			"remove call from the request"}},
		{ErrProviderKeyUnavailable, APIError{Type: "unavailable", Code: "unavailable", Message: "the router cannot read your provider key " +
			"for this model now: try again later"}},
		{ErrCallUnchecked, APIError{Type: "unavailable", Code: "unavailable", Message: "the router cannot check the owner of the call now: try again later"}},
		{ErrNoMemory, APIError{Type: "invalid_request", Code: "not_configured", Feature: "memory", Message: "this deployment cannot use memory"}},
		{ErrUsageUnavailable, APIError{Type: "unavailable", Code: "unavailable", Message: "the usage service is not available now: try again later"}},
		{ErrToBeforeFrom, APIError{Type: "invalid_request", Code: "invalid_request", Message: "to must not be before from"}},
	} {
		s.Equal(row.want, row.failure)
	}
}
