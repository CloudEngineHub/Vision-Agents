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
	// the action that the caller can do.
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
	{InvalidRequest, 400, "The request is not correct. The message gives the reason. " +
		"Correct the request, then send it again. " +
		"A knowledge page can have this `error_code` when the router cannot get the URL of that page."},
	{Unauthenticated, 401, "The request does not have the credentials that its route needs. " +
		"For example, a webhook delivery has no correct signature. The message gives the missing item."},
	{Forbidden, 403, "The router authenticated the caller, but the caller cannot do the requested action. " +
		"The message gives the reason."},
	{PaymentRequired, 402, "The organization cannot pay for the work. The message gives the reason. " +
		"The router usually gives a more specific code, such as `insufficient_credits`, in place of this code."},
	{NotFound, 404, "The resource in the path does not exist, or the caller cannot see it. " +
		"The message gives the resource and its ID. Make sure that the ID is correct."},
	{MethodNotAllowed, 405, "The route does not accept this HTTP method. Use a method that the route accepts."},
	{NotAcceptable, 406, "The route cannot send a response in a format that the `Accept` header of the request lists. " +
		"Set the `Accept` header to `application/json`."},
	{Conflict, 409, "The request conflicts with the current state of the resource. The message gives the action to do first."},
	{Gone, 410, "The data that the request selects is not available now. The message gives the reason."},
	{PayloadTooLarge, 413, "The request body is larger than the route accepts. Send a smaller body."},
	{UnsupportedMediaType, 415, "The route does not accept the content type or the encoding of the request body. " +
		"Send the body in a content type and an encoding that the route accepts."},
	{RateLimited, 429, "The request is over a limit, for example the daily quota of an end user or a limit of a provider. " +
		"Send the request again after a wait. " +
		"If the response has a `Retry-After` header, wait for that number of seconds."},
	{InternalError, 500, "The router failed. The request is not the cause. The message is only \"something went wrong\". " +
		"The router log has the cause under the value of the `X-Request-Id` header of the response."},
	{Unavailable, 503, "A service that the request needs is not available now. Send the request again later. " +
		"A knowledge document or page can have this `error_code`. In this case, the router could not read the document or page. " +
		"The router reads the document or page again later."},
	{Timeout, 504, "The work did not end before its time limit. For a run, start the run again, or set a longer `timeout_ms`. " +
		"For an import, send the body without pauses. " +
		"A detection, an OCR read or an image generation can have this error code. " +
		"For these, the request did not end within its time limit."},

	{ValidationFailed, 400, "One or more fields of the request are not correct. " +
		"`exception_fields` contains the path of each field that is not correct and a text to show for that field. " +
		"Correct those fields, then send the request again."},
	{MissingOrganization, 400, "The request does not select an organization. " +
		"Use an API key of an organization, or a token with an `organization_id` claim."},
	{ServerSideOnly, 403, "A client device called an operation that only a backend can call, or set a field that only a backend can set. " +
		"For example, only a backend can set the `instructions` of a scheduled task. " +
		"To use the operation, call it from your backend with a server token. For a field, remove the field from the request of the device."},
	{PermissionDenied, 403, "The token does not have a permission that the request needs. " +
		"The message lists each permission that is missing. Use a token with those permissions."},
	{NotConfigured, 400, "This deployment does not have the feature that the request uses. " +
		"`context.feature` contains the name of the feature. The error continues after a retry."},
	{ContactDuplicate, 409, "Another contact of the campaign has the same `to_number`. Use a different number."},
	{CampaignLocked, 409, "This change is not possible in the current state of the campaign. " +
		"For example, after a launch, only `name`, `from_number` and `concurrency` can change. " +
		"The message lists the changes that are possible in the current state."},
	{CampaignNotReady, 400, "The campaign cannot call people because it does not have an item that calls need. " +
		"The message gives the missing item. Add the missing item, then launch the campaign again."},
	{ConsentRequired, 400, "The launch has no confirmation that the people of the campaign agreed to get calls. " +
		"Set `consent` to `true`."},
	{KnowledgeBaseInUse, 409, "Agent configs use the knowledge base, so the router does not delete it. " +
		"The message lists the agent configs. Change their `knowledge_namespace` first."},
	{ProviderTakesNoKey, 400, "This deployment does not use the key of a customer for the provider. " +
		"The message lists the providers that accept a key."},
	{CardedSessionToNative, 400, "The session started with episode cards, so it cannot change to a speech-to-speech model. " +
		"Start a new session to use that model."},
	{UnsyncedChanges, 409, "The sync would replace changes that someone made after the last sync. The message lists the changes. " +
		"Get the changes with `GET /v1/agents/configs/{id}/changes`, then sync again with `base_change`."},
	{PhoneNumberNeedsAddress, 400, "The phone number needs a verified address. The router cannot give a verified address for it. " +
		"Select a different number."},
	{PhoneVendorFailed, 503, "The phone vendor did not complete the request. Send the request again later."},
	{CallNotConfirmed, 503, "The phone vendor did not confirm the call or the transfer, so the call can ring. " +
		"Do not place the call again now."},
	{CallRefused, 403, "The router refused a call or a transfer to the phone number. " +
		"For example, the person opted out, or the number is a premium-rate number. " +
		"The message gives the reason. The error continues after a retry to the same phone number."},
	{SandboxMinutesReached, 403, "The sandboxed app used all its call minutes for the day. " +
		"The minutes are available again on the next day."},
	{PhoneNumberSettling, 409, "The phone vendor sets up the new phone number now. Release the phone number again after one minute."},
	{TelephonySuspended, 403, "The telephony of the app is suspended."},
	{VerificationRequired, 403, "The organization is not verified. Verify it in the Stream dashboard."},
	{NameTaken, 409, "Another resource of the same kind has this name. " +
		"For a skill, another skill of the same agent config has this name. Use a different name."},
	{ImportRunning, 409, "An import of the app runs on this router now. " +
		"Wait until the import ends, then start your import."},
	{ShardUnavailable, 503, "No region where this agent can run is available now, or this deployment has no such region. " +
		"For a socket, the message gives the region in which to open the socket. For other requests, send the request again later."},
	{InvalidTimezone, 400, "A timezone in the request is not in the IANA timezone database. " +
		"Use an IANA name, for example `Europe/Amsterdam`."},
	{TooManyTasks, 409, "The maximum number of active scheduled tasks is reached for the user and the agent config. " +
		"Delete or pause a scheduled task first."},
	{TaskChanged, 409, "The scheduled task changed during the request, for example because of a pause, an edit or a delivery. " +
		"The router saved nothing. Get the current task, then send the request again."},
	{RoleTaken, 409, "Another live agent config of the app has this role. Only one agent config can have a role. " +
		"Remove the role from this agent config, or from the other agent config."},
	{ChannelConnectionTaken, 409, "Another live agent config has a fixed binding to the channel connection. " +
		"Only one agent answers the messages of a channel connection. The message gives that agent config. " +
		"Remove the binding from that agent config, or use a different connection."},
	{NoOAuthClient, 400, "The connector has no OAuth client, so the consent cannot start. " +
		"The message lists each way to give the connector a client. Add a client, then start the consent again."},
	{ScopeSubsetOutdated, 409, "The scopes that the app requests from its users do not cover the scopes that the request needs. " +
		"Set the scopes again with `PUT /v1/agents/connectors/{id}/scopes`."},
	{InvalidConfig, 400, "The router cannot start a session with the agent config of the run. " +
		"This code also applies when the run has images and the agent cannot process images. " +
		"Correct the agent config, then start the run again."},
	{ConcurrencyLimited, 429, "The maximum number of runs in progress is reached for the app. " +
		"Start the run again after the number of seconds in the `Retry-After` header."},
	{ModelFailed, 503, "The model failed or returned no answer. Start the run again."},
	{PromptInjection, 400, "The prompt injection screen of the policy refuses the input, " +
		"for example a message or a tool result. The error continues after a retry with the same input."},
	{PromptInjectionUnchecked, 503, "The prompt injection screen could not check the input within its time limit. " +
		"The policy does not allow unchecked input. Send the request again later."},
	{ImageUnavailable, 400, "The router cannot get the image of the run, or the image is not a JPEG, PNG, WebP or GIF image. " +
		"Make sure that the URL of the image is correct, or send a different image."},
	{InvalidImage, 400, "The data of an image is not a JPEG, PNG, WebP or GIF image. " +
		"The media type of the request can give one of those formats, but the data does not match it. " +
		"Send the image in one of those formats."},
	{DocumentTooLarge, 413, "A file, or all the files of the conversation together, has too many pages or too much text. " +
		"The message gives the limit. Send a smaller file."},
	{DocumentUnreadable, 400, "The router cannot read a file, for example because the file has a password, is damaged, or has no text. " +
		"Send a copy without a password, or a copy with a text layer."},
	{InvalidUsageCategories, 400, "The usage categories of the token are not correct. " +
		"The message gives the rule that a category breaks. Correct the `usage_categories` and `team` claims of the token."},
	{MemoryUnavailable, 503, "The memory store did not delete the data that the request selects. The router deleted nothing. " +
		"Send the same request again later."},
	{PhoneTaken, 409, "The phone number is linked to another user of the app. Unlink it from that user first."},
	{BranchLimitReached, 409, "The maximum number of edit and regenerate points is reached for the conversation. " +
		"The router continues to accept questions and reads in this conversation. Start a new chat to continue the conversation."},
	{BranchUnavailable, 410, "An operation deleted the copies of the hidden branch, for example a memory truncate operation. " +
		"You cannot read the branch or restore it."},
	{BranchTooLong, 409, "The branch has more than 100 messages to send again. Start a new chat to continue the conversation."},
	{SwitchUnfinished, 409, "A regenerate operation, an edit or a branch switch of the conversation did not complete. " +
		"Send the request again. The router completes the unfinished switch before it does the request."},
	{CallUnanswered, 409, "Nobody answered the call of the phone session. The message gives how the call ended. " +
		"The router does not open the session."},
	{MissingCustomer, 401, "The router cannot identify the app that sent the request, because the credentials are missing or not correct. " +
		"Send the request with the credentials of your app."},
	{ToolNotConfigured, 400, "The request calls a function that is not in a tool group of the agent config. " +
		"The message gives the function. Add the function to a tool group under `tools` in the agent config."},

	{AccountSuspended, 403, "The organization is suspended. The router refuses each request until the organization is restored. " +
		"A scheduled task run can have this error code. " +
		"The router did not deliver such a run because the organization is suspended."},
	{InsufficientCredits, 402, "The organization has no credit. The router refuses work that costs money until the organization adds credit. " +
		"A scheduled task run can have this error code. The router did not deliver such a run because the organization has no credit."},
	{TopUpRequired, 402, "The organization has only trial credit, and the work needs paid credit. Add credit to the organization."},
	{SystemLimitReached, 402, "The organization reached its hard spend limit for the day or the month. " +
		"The message gives the time when the limit resets. " +
		"A scheduled task run can have this error code. " +
		"The router did not deliver such a run because the organization reached its hard spend limit."},
	{SpendLimitReached, 402, "The organization used all of a spend limit. The message gives the limit and the time when the limit resets. " +
		"The router refuses each retry before that time. " +
		"A scheduled task run can have this error code. " +
		"The router did not deliver such a run because the organization used all of a spend limit."},
	{UserLimitReached, 429, "The end user of the request used all of a spend limit. The limit blocks only that user. " +
		"Wait for the number of seconds in the `Retry-After` header. " +
		"A scheduled task run can have this error code. " +
		"The router did not deliver such a run because the end user used all of a spend limit."},
	{TierLimitReached, 400, "The work is above a tier limit of the organization. `context.limit` contains the name of the limit. " +
		"A scheduled task run can have this error code. For such a run, the tier limits do not allow the call or the text."},
	{SpendCheckUnavailable, 503, "The router cannot check the spend of the organization now, so the router refuses work that costs money. " +
		"Wait for the number of seconds in the `Retry-After` header. " +
		"A scheduled task run can have this error code. " +
		"The router did not deliver such a run because the router could not check the spend of the organization."},
	{BudgetMoved, 400, "The policy has a `budget`. Spend limits replace budgets. Set spend limits with `/v1/spend/limits`."},
	{PhoneNumberHeldElsewhere, 409, "Another app has the phone number. Use a different number."},
	{WrongRegion, 403, "The `routing_policy` of the app does not allow the region of the request. " +
		"Send the request again to the URL in the `Stream-Region-URL` header."},
	{LimitAboveParent, 400, "The spend limit is above a limit of its parent in the same interval. " +
		"The message gives the limit of the parent. Set a lower amount."},
	{LimitExists, 409, "The subject has a limit at that level and interval. " +
		"The message gives the ID of that limit. Change that limit."},
	{NoLimit, 409, "The subject has no spend limit. " +
		"The router resets the usage of a subject, or gives a grant to a subject, only when the subject has a spend limit. " +
		"Create a limit first."},
	{UseTeam, 400, "A category starts with `team:`. To give a team, use the `team` field."},
	{InvalidExpiry, 400, "The `expires_at` of the grant is not in the future, or the time is more than 366 days from now. " +
		"Set a time in the future that is 366 days from now or earlier."},
	{TooManyGrants, 409, "The maximum number of grants is reached for the organization. Revoke a grant first."},

	{ProviderFailed, 0, "A detection, an OCR read or an image generation can have this error code. The provider failed. " +
		"Send the request again."},
	{Cancelled, 0, "A detection, an OCR read or an image generation can have this error code. The caller stopped the request."},
	{UnsupportedOption, 0, "A detection or an image generation can have this error code. " +
		"No model can use the options of the request. Remove the option that no model supports, or use a model that supports the option."},
	{ContentFiltered, 0, "An image generation can have this error code. A safety filter blocked the prompt or the image. " +
		"Change the prompt."},
	{KeyRefused, 0, "A model call or a usage event can have this error code. " +
		"The vendor refused the API key that the app stores for the vendor (BYOK). " +
		"For a model call, the router then sent the request to its own instance of the model."},
	{Refused, 0, "A model call can have this error code. " +
		"The prompt injection screen refused the input of the call, so the response failed."},

	{ScheduleInPast, 400, "The time of the schedule is in the past, or the schedule has no occurrence left. " +
		"Give a time in the future."},
	{ScheduleTooFar, 400, "A one-time schedule, or an `in` duration, is more than one year in the future. Give an earlier time."},
	{TimezoneUnknown, 400, "The request gives no timezone, and the user and the agent config have no timezone. " +
		"Give a `timezone` in the schedule."},
	{InvalidRepeat, 400, "The router does not accept the `repeat` rule of the schedule. " +
		"The message gives the part of the rule that the router does not accept. Correct the rule."},
	{IntervalTooShort, 400, "The request moves a run to a time that is earlier than 15 minutes from now. " +
		"The new time is also earlier than the time of the run that it replaces. " +
		"Move the run to a time that is 15 minutes from now or later."},
	{InvalidSchedule, 400, "The router cannot read the schedule. For example, the schedule has both `at` and `in`, or neither of them. " +
		"A date, a time or a duration can also be not correct. The schedule can also have `until` without `repeat`. " +
		"The message gives the part that is not correct. Correct the schedule."},

	{DeliveryFailed, 0, "A scheduled task run can have this error code. The router did not deliver the run. " +
		"The router logs the full error."},
	{TimedOut, 0, "A scheduled task run can have this error code. The delivery did not end within its time limit."},
	{ScheduleUnreadable, 0, "A scheduled task run can have this error code. The router could not read the stored schedule, " +
		"so the router paused the task. Give the task a new schedule."},
	{UserOnCall, 0, "A scheduled task run can have this error code. The user was on a call during the delivery."},
	{ChannelUnreachable, 0, "A scheduled task run can have this error code. The channel did not reach the user, " +
		"for example because the user opted out."},
	{NoReply, 0, "A scheduled task run can have this error code. The agent gave no reply to send."},
	{ReplyFailed, 0, "A scheduled task run can have this error code. The reply of the agent failed or did not complete."},
	{NoPhoneNumber, 0, "A scheduled task run can have this error code. The router has no phone number to call the user on."},
	{NoAgentNumber, 0, "A scheduled task run can have this error code. The agent has no phone number to call from."},
	{NotAnswered, 0, "A scheduled task run can have this error code. Nobody answered the call. The router does not call again."},
	{AlreadyCalled, 0, "A scheduled task run can have this error code. " +
		"An earlier attempt called the user for this occurrence."},
	{OutsideWindow, 0, "A scheduled task run can have this error code. The person of the WhatsApp thread last wrote " +
		"more than 24 hours ago, and the router sent no template."},
	{ThreadGone, 0, "A scheduled task run can have this error code. The message thread of the task does not exist, " +
		"or the thread does not belong to the user."},
	{ConnectionRemoved, 0, "A scheduled task run can have this error code. " +
		"Someone removed the channel connection of the message thread of the task."},
	{NotInTeam, 0, "A scheduled task run can have this error code. " +
		"The user who made the task is not in the team of the agent config."},
	{TaskPaused, 0, "A missed scheduled task run can have this error code. The task was paused at the time of the run."},
}
