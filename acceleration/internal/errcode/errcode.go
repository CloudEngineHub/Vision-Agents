// Package errcode contains every error code that a client can get. A client can get a code in an
// API failure, in a socket error frame and in the error_code of a stored resource. Declare a new
// code in this package. Add an entry for the code to Entries (entries.go). If no user of the API
// gets the code, add the code to ExcludedCodes (entries.go).
package errcode

// The code of each type of failure (apierr.ErrorType). A failure has the code of its type when
// no code below describes it better.
const (
	InvalidRequest       = "invalid_request"
	Unauthenticated      = "unauthenticated"
	Forbidden            = "forbidden"
	PaymentRequired      = "payment_required"
	NotFound             = "not_found"
	MethodNotAllowed     = "method_not_allowed"
	NotAcceptable        = "not_acceptable"
	Conflict             = "conflict"
	Gone                 = "gone"
	PayloadTooLarge      = "payload_too_large"
	UnsupportedMediaType = "unsupported_media_type"
	RateLimited          = "rate_limited"
	InternalError        = "internal_error"
	Unavailable          = "unavailable"
	Timeout              = "timeout"
)

const (
	ValidationFailed         = "validation_failed"
	MissingOrganization      = "missing_organization"
	ServerSideOnly           = "server_side_only"
	PermissionDenied         = "permission_denied"
	NotConfigured            = "not_configured"
	ContactDuplicate         = "contact_duplicate"
	CampaignLocked           = "campaign_locked"
	CampaignNotReady         = "campaign_not_ready"
	ConsentRequired          = "consent_required"
	KnowledgeBaseInUse       = "knowledge_base_in_use"
	ProviderTakesNoKey       = "provider_takes_no_key"
	CardedSessionToNative    = "carded_session_to_native"
	UnsyncedChanges          = "unsynced_changes"
	PhoneNumberNeedsAddress  = "phone_number_needs_address"
	PhoneVendorFailed        = "phone_vendor_failed"
	CallNotConfirmed         = "call_not_confirmed"
	CallRefused              = "call_refused"
	SandboxMinutesReached    = "sandbox_minutes_reached"
	PhoneNumberSettling      = "phone_number_settling"
	TelephonySuspended       = "telephony_suspended"
	VerificationRequired     = "verification_required"
	NameTaken                = "name_taken"
	ImportRunning            = "import_running"
	ShardUnavailable         = "shard_unavailable"
	InvalidTimezone          = "invalid_timezone"
	TooManyTasks             = "too_many_tasks"
	TaskChanged              = "task_changed"
	RoleTaken                = "role_taken"
	ChannelConnectionTaken   = "channel_connection_taken"
	NoOAuthClient            = "no_oauth_client"
	ScopeSubsetOutdated      = "scope_subset_outdated"
	AuthSchemeRemoved        = "auth_scheme_removed"
	InvalidConfig            = "invalid_config"
	ConcurrencyLimited       = "concurrency_limited"
	ModelFailed              = "model_failed"
	PromptInjection          = "prompt_injection"
	PromptInjectionUnchecked = "prompt_injection_unchecked"
	ImageUnavailable         = "image_unavailable"
	InvalidImage             = "invalid_image"
	DocumentTooLarge         = "document_too_large"
	DocumentUnreadable       = "document_unreadable"
	InvalidUsageCategories   = "invalid_usage_categories"
	MemoryUnavailable        = "memory_unavailable"
	PhoneTaken               = "phone_taken"
	BranchLimitReached       = "branch_limit_reached"
	BranchUnavailable        = "branch_unavailable"
	BranchTooLong            = "branch_too_long"
	SwitchUnfinished         = "switch_unfinished"
	ConversationExpired      = "conversation_expired"
	CallUnanswered           = "call_unanswered"
	MissingCustomer          = "missing_customer"
	ToolNotConfigured        = "tool_not_configured"
	// The price list's management operations (internal/api/price_lists.go).
	InvalidPrice         = "invalid_price"
	PriceMetersMismatch  = "price_meters_mismatch"
	PriceTiersMismatch   = "price_tiers_mismatch"
	SKUInUse             = "sku_in_use"
	SKUChanged           = "sku_changed"
	ConfirmationRequired = "confirmation_required"
	IdempotencyKeyReused = "idempotency_key_reused"
	PriceChangeInForce   = "price_change_in_force"
	PriceChangeExists    = "price_change_exists"
	PriceListNotSeeded   = "price_list_not_seeded"
	PriceListBusy        = "price_list_busy"
	// Admission's refusals about money (internal/policy, internal/api/refusal).
	AccountSuspended    = "account_suspended"
	InsufficientCredits = "insufficient_credits"
	TopUpRequired       = "top_up_required"
	SystemLimitReached  = "system_limit_reached"
	SpendLimitReached   = "spend_limit_reached"
	UserLimitReached    = "user_limit_reached"
	// Work the organization's tier limits refuse, with the limit in ErrorContext.Limit.
	TierLimitReached = "tier_limit_reached"
	// SpendCheckUnavailable is for billable work that this router refuses because it cannot
	// share the spend of the organization with the other routers (internal/api/refusal).
	SpendCheckUnavailable = "spend_check_unavailable"
	// BudgetMoved is for a policy that sends a budget. Spend limits replaced budgets
	// (internal/api/policies.go).
	BudgetMoved = "budget_moved"
	// PhoneNumberHeldElsewhere is for a number that another app holds. This app cannot add the
	// number to its SIP trunk or call from it (internal/api/phone.go).
	PhoneNumberHeldElsewhere = "phone_number_held_elsewhere"
	// WrongRegion is for a request of an app kept in one geography that came through a gateway
	// outside it (internal/api/shardhandover.go).
	WrongRegion = "wrong_region"
	// The codes the limits operations answer beside the shared ones.
	LimitAboveParent = "limit_above_parent"
	LimitExists      = "limit_exists"
	NoLimit          = "no_limit"
	UseTeam          = "use_team"
	// The codes the grant operations answer beside the limits' own.
	InvalidExpiry = "invalid_expiry"
	TooManyGrants = "too_many_grants"
	// SandboxLimit is for an agent config with a sandbox that exceeds the sandbox limits of the
	// organization (internal/policy).
	SandboxLimit = "sandbox_limit"
)

// The management API of the usage service returns these codes in addition to the shared codes
// (internal/usage/server).
const (
	DefaultTier     = "default_tier"
	CreditNotFound  = "credit_not_found"
	NotReversible   = "not_reversible"
	AlreadyReversed = "already_reversed"
)

// These codes give why a detection, an OCR read or an image generation failed
// (internal/detection, internal/ocr, internal/imagegen). Timeout is in the first group.
const (
	ProviderFailed    = "provider_failed"
	Cancelled         = "cancelled"
	UnsupportedOption = "unsupported_option"
	ContentFiltered   = "content_filtered"
)

// The router refuses a schedule with these codes (internal/scheduling). InvalidTimezone is in an
// earlier group.
const (
	ScheduleInPast   = "schedule_in_past"
	ScheduleTooFar   = "schedule_too_far"
	TimezoneUnknown  = "timezone_unknown"
	InvalidRepeat    = "invalid_repeat"
	IntervalTooShort = "interval_too_short"
	InvalidSchedule  = "invalid_schedule"
)

// These codes are the reasons of a failed or missed scheduled task run (internal/scheduling).
// TierLimitReached is in an earlier group.
const (
	DeliveryFailed     = "delivery_failed"
	TimedOut           = "timed_out"
	ScheduleUnreadable = "schedule_unreadable"
	UserOnCall         = "user_on_call"
	ChannelUnreachable = "channel_unreachable"
	NoReply            = "no_reply"
	ReplyFailed        = "reply_failed"
	NoPhoneNumber      = "no_phone_number"
	NoAgentNumber      = "no_agent_number"
	NotAnswered        = "not_answered"
	AlreadyCalled      = "already_called"
	OutsideWindow      = "outside_window"
	ThreadGone         = "thread_gone"
	ConnectionRemoved  = "connection_removed"
	NotInTeam          = "not_in_team"
	TaskPaused         = "task_paused"
)

// These codes are the reasons that a routed request did not finish. Its request row stores the
// code (internal/routing). Cancelled and Timeout are in an earlier group. The code of a vendor
// failure is computed where it is read.
const (
	Refused     = "refused"
	KeyRefused  = "key_refused"
	Panic       = "panic"
	BuildFailed = "build_failed"
	StartFailed = "start_failed"
)
