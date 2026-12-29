package errcode

// ErrorsPageURL is the URL of the docs page of the error codes. The page has one section for each code in
// Entries. The anchor of a section is the code.
const ErrorsPageURL = "https://getstream.io/agents/docs/api/errors/"

// DocURL returns the URL of the section for code on the page at ErrorsPageURL.
func DocURL(code string) string { return ErrorsPageURL + "#" + code }

// Entry is one code that a user of the API can get, with its status and description. The docs page at
// ErrorsPageURL has a section for the code. The spec contains the entries as the list x-error-codes. The
// docs page is made from this list.
type Entry struct {
	Code string
	// Status is the HTTP status of an error response that has Code. Status is 0 for a code that no
	// error response contains.
	Status int
	// Description is markdown text. The first part gives the meaning of the code. The next part gives
	// the action that the caller can do, if there is one.
	Description string
}

// ExcludedCodes lists each code that no user of the API gets. Every code constant of this package is
// in Entries or in ExcludedCodes.
var ExcludedCodes = []string{
	DefaultTier, CreditNotFound, NotReversible, AlreadyReversed,
	Panic, BuildFailed, StartFailed,
	InvalidPrice, PriceMetersMismatch, PriceTiersMismatch, SKUInUse, SKUChanged, ConfirmationRequired,
	IdempotencyKeyReused, PriceChangeInForce, PriceChangeExists, PriceListNotSeeded, PriceListBusy,
	SandboxLimit,
}

// Entries are the codes that a user of the API can get.
var Entries = []Entry{
	{InvalidRequest, 400, "Bad request."},
	{Unauthenticated, 401, "Unauthorized."},
	{Forbidden, 403, "The caller cannot perform this action."},
	{PaymentRequired, 402, "Payment required."},
	{NotFound, 404, "Not found."},
	{MethodNotAllowed, 405, "Method not allowed."},
	{NotAcceptable, 406, "Not acceptable. Set the `Accept` header to `application/json`."},
	{Conflict, 409, "Conflict."},
	{Gone, 410, "Gone."},
	{PayloadTooLarge, 413, "Payload too large."},
	{UnsupportedMediaType, 415, "Unsupported media type."},
	{RateLimited, 429, "Too many requests. " +
		"If the response has a `Retry-After` header, wait for that number of seconds."},
	{InternalError, 500, "Internal server error."},
	{Unavailable, 503, "Service unavailable."},
	{Timeout, 504, "Timeout. For a run, set a higher `timeout_ms`. " +
		"For an import, send the body without pauses."},

	{ValidationFailed, 400, "Validation failed. `exception_fields` lists each field that is not correct."},
	{MissingOrganization, 400, "The request does not select an organization. " +
		"Use an API key of an organization, or a token with an `organization_id` claim."},
	{ServerSideOnly, 403, "Only a backend can call this operation or set this field."},
	{PermissionDenied, 403, "The token does not have the required permission."},
	{NotConfigured, 400, "This deployment does not have the feature that the request uses. " +
		"`context.feature` contains the name of the feature."},
	{ContactDuplicate, 409, "The campaign already has a contact with this `to_number`."},
	{CampaignLocked, 409, "The current state of the campaign does not allow this change."},
	{CampaignNotReady, 400, "The campaign setup is not complete or not correct. Correct the campaign, then launch it again."},
	{ConsentRequired, 400, "Contact consent is required."},
	{KnowledgeBaseInUse, 409, "The knowledge base is in use."},
	{ProviderTakesNoKey, 400, "This deployment does not use the key of a customer for the provider."},
	{CardedSessionToNative, 400, "The session started with episode cards, so it cannot change to a speech-to-speech model. " +
		"Start a new session to use that model."},
	{UnsyncedChanges, 409, "The sync would replace changes that someone made after the last sync. " +
		"Get the changes with `GET /v1/agents/configs/{id}/changes`, then sync again with `base_change`."},
	{PhoneNumberNeedsAddress, 400, "The phone number requires a verified address. Select a different number."},
	{PhoneVendorFailed, 503, "The phone vendor did not complete the request. Send the request again later."},
	{CallNotConfirmed, 503, "The phone vendor did not confirm the call or the transfer, so the call can ring. " +
		"Do not place the call again now."},
	{CallRefused, 403, "The router refused the call or the transfer to this phone number."},
	{SandboxMinutesReached, 403, "The sandboxed app used all its call minutes for the day. " +
		"The minutes are available again on the next day."},
	{PhoneNumberSettling, 409, "The phone vendor has not finished the setup of the phone number. Release it again after one minute."},
	{TelephonySuspended, 403, "The telephony of the app is suspended."},
	{VerificationRequired, 403, "The organization is not verified. Verify it in the Stream dashboard."},
	{NameTaken, 409, "The name is already in use."},
	{ImportRunning, 409, "An import of the app is already in progress."},
	{ShardUnavailable, 503, "No region where this agent can run is available now, or this deployment has no such region."},
	{InvalidTimezone, 400, "A timezone in the request is not in the IANA timezone database. " +
		"Use an IANA name, for example `Europe/Amsterdam`."},
	{TooManyTasks, 409, "The maximum number of active scheduled tasks is reached for the user and the agent config. " +
		"Delete or pause a scheduled task first."},
	{TaskChanged, 409, "The scheduled task changed during the request. Nothing was saved. " +
		"Get the current task, then send the request again."},
	{RoleTaken, 409, "Another live agent config of the app has this role. " +
		"Remove the role from this agent config, or from the other agent config."},
	{ChannelConnectionTaken, 409, "Another live agent config has a fixed binding to the channel connection. " +
		"Remove the binding from that agent config, or use a different connection."},
	{NoOAuthClient, 400, "The connector has no OAuth client, so the consent cannot start. " +
		"Add a client, then start the consent again."},
	{ScopeSubsetOutdated, 409, "The scopes that the app requests from its users do not cover the scopes that the request needs. " +
		"Set the scopes again with `PUT /v1/agents/connectors/{id}/scopes`."},
	{AuthSchemeRemoved, 409, "The latest revision of the connector no longer takes the auth_scheme of the connection, so the consent cannot start. " +
		"Create a new connection with an auth_scheme that the connector takes."},
	{InvalidConfig, 400, "The router cannot start a session with the agent config of the run. Correct the agent config."},
	{ConcurrencyLimited, 429, "The maximum number of runs in progress is reached for the app. " +
		"Start the run again after the number of seconds in the `Retry-After` header."},
	{ModelFailed, 503, "The model failed, refused the request or returned no answer. Send the request again. " +
		"If it fails again, the error frame of a session can say why: if the app's own provider account is out of " +
		"quota or credit, or its own key was refused, correct the account at the provider or replace the key. " +
		"Otherwise, check the agent config, its model and the request."},
	{PromptInjection, 400, "The input was refused as a prompt injection."},
	{PromptInjectionUnchecked, 503, "The prompt injection screen could not check the input within its time limit. " +
		"The policy does not allow unchecked input. Send the request again later."},
	{ImageUnavailable, 400, "The router cannot get the image of the run, or the image is not a JPEG, PNG, WebP or GIF image. " +
		"Make sure that the URL of the image is correct, or send a different image."},
	{InvalidImage, 400, "The data of an image is not a JPEG, PNG, WebP or GIF image. " +
		"Send the image in one of those formats."},
	{DocumentTooLarge, 413, "A file, or all the files of the conversation together, has too many pages or too much text. " +
		"Send a smaller file."},
	{DocumentUnreadable, 400, "The router cannot read a file, for example because the file has a password, is damaged, or has no text. " +
		"Send a copy without a password, or a copy with a text layer."},
	{InvalidUsageCategories, 400, "The usage categories of the token are not correct. " +
		"Correct the `usage_categories` and `team` claims of the token."},
	{MemoryUnavailable, 503, "The memory store is not available. Send the request again later."},
	{PhoneTaken, 409, "The phone number is linked to another user of the app. Unlink it from that user first."},
	{BranchLimitReached, 409, "The maximum number of edit and regenerate points is reached for the conversation. " +
		"Start a new chat to continue the conversation."},
	{BranchUnavailable, 410, "The messages of this branch no longer exist."},
	{BranchTooLong, 409, "The branch has more than 100 messages to send again. Start a new chat to continue the conversation."},
	{SwitchUnfinished, 409, "A regenerate operation, an edit or a branch switch of the conversation did not complete. " +
		"Send the request again."},
	{ConversationExpired, 410, "The conversation expired and its transcript was deleted. Start a new session."},
	{CallUnanswered, 409, "Nobody answered the call of the phone session."},
	{MissingCustomer, 401, "The credentials are missing or not correct, so the router cannot identify the app."},
	{ToolNotConfigured, 400, "The request calls a function that is not in a tool group of the agent config. " +
		"Add the function to a tool group under `tools` in the agent config."},

	{AccountSuspended, 403, "The organization is suspended."},
	{InsufficientCredits, 402, "Insufficient credits."},
	{TopUpRequired, 402, "The organization has only trial credit, and the work needs paid credit. Add credit to the organization."},
	{SystemLimitReached, 402, "The organization reached its hard spend limit for the day or the month."},
	{SpendLimitReached, 402, "The organization used all of a spend limit."},
	{UserLimitReached, 429, "The end user of the request used all of a spend limit. The limit blocks only that user. " +
		"Wait for the number of seconds in the `Retry-After` header."},
	{TierLimitReached, 400, "The work is above a tier limit of the organization. `context.limit` contains the name of the limit."},
	{SpendCheckUnavailable, 503, "The router cannot check the spend of the organization now, so the router refuses work that costs money. " +
		"Wait for the number of seconds in the `Retry-After` header."},
	{BudgetMoved, 400, "The policy has a `budget`. Spend limits replace budgets. Set spend limits with `/v1/spend/limits`."},
	{PhoneNumberHeldElsewhere, 409, "Another app has the phone number. Use a different number."},
	{WrongRegion, 403, "The `routing_policy` of the app does not allow the region of the request. " +
		"Send the request again to the URL in the `Stream-Region-URL` header."},
	{LimitAboveParent, 400, "The spend limit is above a limit of its parent in the same interval. " +
		"Set a lower amount."},
	{LimitExists, 409, "The subject has a limit at that level and interval. " +
		"Change that limit."},
	{NoLimit, 409, "The subject has no spend limit. Create a limit first."},
	{UseTeam, 400, "Set the team with the `team` field, not with a `team:` category."},
	{InvalidExpiry, 400, "The `expires_at` of the grant is not in the future, or the time is more than 366 days from now. " +
		"Set a time in the future that is 366 days from now or earlier."},
	{TooManyGrants, 409, "The maximum number of grants is reached for the organization. Revoke a grant first."},

	{ProviderFailed, 0, "The provider failed. Send the request again."},
	{Cancelled, 0, "The caller stopped the request."},
	{UnsupportedOption, 0, "No model can use the options of the request. " +
		"Remove the option that no model supports, or use a model that supports the option."},
	{ContentFiltered, 0, "A safety filter blocked the prompt or the image. Change the prompt."},
	{KeyRefused, 0, "The vendor refused the API key that the app stores for the vendor (BYOK)."},
	{Refused, 0, "The prompt injection screen refused the input of the call, so the response failed."},

	{ScheduleInPast, 400, "The time of the schedule is in the past, or the schedule has no occurrence left. " +
		"Set a time in the future."},
	{ScheduleTooFar, 400, "A one-time schedule, or an `in` duration, is more than one year in the future. Set an earlier time."},
	{TimezoneUnknown, 400, "The request has no timezone, and the user and the agent config have no timezone. " +
		"Set `timezone` in the schedule."},
	{InvalidRepeat, 400, "The router does not accept the `repeat` rule of the schedule. " +
		"Correct the rule."},
	{IntervalTooShort, 400, "The time of the run is too early. Set a later time."},
	{InvalidSchedule, 400, "The schedule is not valid."},

	{DeliveryFailed, 0, "The router did not deliver the run."},
	{TimedOut, 0, "The delivery did not end within its time limit."},
	{ScheduleUnreadable, 0, "The router could not read the stored schedule, " +
		"so the router paused the task. Give the task a new schedule."},
	{UserOnCall, 0, "The user was on a call during the delivery."},
	{ChannelUnreachable, 0, "The channel did not reach the user."},
	{NoReply, 0, "The agent gave no reply to send."},
	{ReplyFailed, 0, "The reply of the agent failed or did not complete."},
	{NoPhoneNumber, 0, "The router has no phone number to call the user on."},
	{NoAgentNumber, 0, "The agent has no phone number to call from."},
	{NotAnswered, 0, "Nobody answered the call."},
	{AlreadyCalled, 0, "An earlier attempt called the user for this occurrence."},
	{OutsideWindow, 0, "The WhatsApp 24-hour window is closed, and the router sent no template."},
	{ThreadGone, 0, "The message thread of the task does not exist, " +
		"or the thread does not belong to the user."},
	{ConnectionRemoved, 0, "Someone removed the channel connection of the message thread of the task."},
	{NotInTeam, 0, "The user who made the task is not in the team of the agent config."},
	{TaskPaused, 0, "The task was paused at the time of the run."},
}
