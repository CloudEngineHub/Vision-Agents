package api

import (
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

const somethingWentWrong = apierr.SomethingWentWrong

// These types are aliases, not copies, so that apierr.Of matches a failure built here.
type (
	ErrorType     = apierr.ErrorType
	APIError      = apierr.APIError
	ErrorResponse = apierr.ErrorResponse
	ErrorDetail   = apierr.ErrorDetail
	ErrorContext  = apierr.ErrorContext
)

const (
	ErrorTypeInvalidRequest       = apierr.ErrorTypeInvalidRequest
	ErrorTypeAuthentication       = apierr.ErrorTypeAuthentication
	ErrorTypePermission           = apierr.ErrorTypePermission
	ErrorTypePaymentRequired      = apierr.ErrorTypePaymentRequired
	ErrorTypeNotFound             = apierr.ErrorTypeNotFound
	ErrorTypeMethodNotAllowed     = apierr.ErrorTypeMethodNotAllowed
	ErrorTypeNotAcceptable        = apierr.ErrorTypeNotAcceptable
	ErrorTypeConflict             = apierr.ErrorTypeConflict
	ErrorTypeGone                 = apierr.ErrorTypeGone
	ErrorTypePayloadTooLarge      = apierr.ErrorTypePayloadTooLarge
	ErrorTypeUnsupportedMediaType = apierr.ErrorTypeUnsupportedMediaType
	ErrorTypeRateLimited          = apierr.ErrorTypeRateLimited
	ErrorTypeInternal             = apierr.ErrorTypeInternal
	ErrorTypeUnavailable          = apierr.ErrorTypeUnavailable
	ErrorTypeTimeout              = apierr.ErrorTypeTimeout
)

// Codes a failure is told apart by when its type alone does not say enough. Every other
// failure has the code of its type.
const (
	codeValidationFailed         = errcode.ValidationFailed
	codeMissingOrganization      = errcode.MissingOrganization
	codeServerSideOnly           = errcode.ServerSideOnly
	codePermissionDenied         = errcode.PermissionDenied
	codeNotConfigured            = errcode.NotConfigured
	codeContactDuplicate         = errcode.ContactDuplicate
	codeCampaignLocked           = errcode.CampaignLocked
	codeCampaignNotReady         = errcode.CampaignNotReady
	codeConsentRequired          = errcode.ConsentRequired
	codeKnowledgeBaseInUse       = errcode.KnowledgeBaseInUse
	codeProviderTakesNoKey       = errcode.ProviderTakesNoKey
	codeCardedSessionToNative    = errcode.CardedSessionToNative
	codeUnsyncedChanges          = errcode.UnsyncedChanges
	codePhoneNumberNeedsAddress  = errcode.PhoneNumberNeedsAddress
	codePhoneVendorFailed        = errcode.PhoneVendorFailed
	codeCallNotConfirmed         = errcode.CallNotConfirmed
	codeCallRefused              = errcode.CallRefused
	codeSandboxMinutesReached    = errcode.SandboxMinutesReached
	codePhoneNumberSettling      = errcode.PhoneNumberSettling
	codeTelephonySuspended       = errcode.TelephonySuspended
	codeVerificationRequired     = errcode.VerificationRequired
	codeNameTaken                = errcode.NameTaken
	codeImportRunning            = errcode.ImportRunning
	codeShardUnavailable         = errcode.ShardUnavailable
	codeInvalidTimezone          = errcode.InvalidTimezone
	codeTooManyTasks             = errcode.TooManyTasks
	codeTaskChanged              = errcode.TaskChanged
	codeRoleTaken                = errcode.RoleTaken
	codeChannelConnectionTaken   = errcode.ChannelConnectionTaken
	codeNoOAuthClient            = errcode.NoOAuthClient
	codeScopeSubsetOutdated      = errcode.ScopeSubsetOutdated
	codeAuthSchemeRemoved        = errcode.AuthSchemeRemoved
	codeInvalidConfig            = errcode.InvalidConfig
	codeConcurrencyLimited       = errcode.ConcurrencyLimited
	codeModelFailed              = errcode.ModelFailed
	codePromptInjection          = errcode.PromptInjection
	codePromptInjectionUnchecked = errcode.PromptInjectionUnchecked
	codeImageUnavailable         = errcode.ImageUnavailable
	codeInvalidImage             = errcode.InvalidImage
	codeDocumentTooLarge         = errcode.DocumentTooLarge
	codeDocumentUnreadable       = errcode.DocumentUnreadable
	codeInvalidUsageCategories   = errcode.InvalidUsageCategories
	codeMemoryUnavailable        = errcode.MemoryUnavailable
	codePhoneTaken               = errcode.PhoneTaken
	codeBranchLimitReached       = errcode.BranchLimitReached
	codeBranchUnavailable        = errcode.BranchUnavailable
	codeBranchTooLong            = errcode.BranchTooLong
	codeSwitchUnfinished         = errcode.SwitchUnfinished
	// The price list's management operations (price_lists.go).
	codeInvalidPrice         = errcode.InvalidPrice
	codePriceMetersMismatch  = errcode.PriceMetersMismatch
	codePriceTiersMismatch   = errcode.PriceTiersMismatch
	codeSKUInUse             = errcode.SKUInUse
	codeSKUChanged           = errcode.SKUChanged
	codeConfirmationRequired = errcode.ConfirmationRequired
	codeIdempotencyKeyReused = errcode.IdempotencyKeyReused
	codePriceChangeInForce   = errcode.PriceChangeInForce
	codePriceChangeExists    = errcode.PriceChangeExists
	codePriceListNotSeeded   = errcode.PriceListNotSeeded
	codePriceListBusy        = errcode.PriceListBusy
	// Admission's refusals about money (internal/api/refusal).
	codeAccountSuspended    = errcode.AccountSuspended
	codeInsufficientCredits = errcode.InsufficientCredits
	codeTopUpRequired       = errcode.TopUpRequired
	codeSystemLimitReached  = errcode.SystemLimitReached
	codeSpendLimitReached   = errcode.SpendLimitReached
	codeUserLimitReached    = errcode.UserLimitReached
	// Work the organization's tier limits refuse, with the limit in ErrorContext.Limit.
	codeTierLimitReached = errcode.TierLimitReached
	// codeSpendCheckUnavailable is billable work refused while this router cannot share what it
	// holds with the others (internal/api/refusal).
	codeSpendCheckUnavailable = errcode.SpendCheckUnavailable
	// A policy that still sends a budget, which spend limits replaced (policies.go).
	codeBudgetMoved = errcode.BudgetMoved
	// A number another app holds where this one's lines are made (phone.go).
	codePhoneNumberHeldElsewhere = errcode.PhoneNumberHeldElsewhere
	// An app kept in one geography sent a request through a gateway outside it.
	codeWrongRegion = errcode.WrongRegion
)

// The constructors live in apierr, so a controller can use them too. These delegates spare the call sites here.

func newAPIError(errorType ErrorType, message string) APIError { return apierr.New(errorType, message) }
func invalidRequest(message string) APIError                   { return apierr.InvalidRequest(message) }
func unauthenticated(message string) APIError                  { return apierr.Unauthenticated(message) }
func forbidden(message string) APIError                        { return apierr.Forbidden(message) }
func permissionDenied(message string) APIError                 { return apierr.PermissionDenied(message) }
func notFound(message string) APIError                         { return apierr.NotFound(message) }
func unknownOr(err, missing error, unknown APIError) error {
	return apierr.UnknownOr(err, missing, unknown)
}
func conflict(message string) APIError                { return apierr.Conflict(message) }
func gone(message string) APIError                    { return apierr.Gone(message) }
func payloadTooLarge(message string) APIError         { return apierr.PayloadTooLarge(message) }
func rateLimited(message string) APIError             { return apierr.RateLimited(message) }
func unavailable(message string) APIError             { return apierr.Unavailable(message) }
func notConfigured(feature, message string) APIError  { return apierr.NotConfigured(feature, message) }
func toolNotConfigured(err error) APIError            { return apierr.ToolNotConfigured(err) }
func invalidTimezone(message string) APIError         { return apierr.InvalidTimezone(message) }
func internalError() APIError                         { return apierr.Internal() }
func statusError(status int, message string) APIError { return apierr.StatusError(status, message) }

// writeError answers a request served by hand with failure, in the envelope every
// operation answers with.
func writeError(w http.ResponseWriter, failure APIError) {
	noteRefusal(w, failure.Code)
	noteReason(w, failure.Reason())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(failure.Status())
	_ = json.NewEncoder(w).Encode(failure)
}

// writeOperationError answers an operation with failure from a middleware that stops the
// request before the operation runs.
func writeOperationError(ctx huma.Context, failure APIError) {
	if w, ok := ctx.BodyWriter().(http.ResponseWriter); ok {
		noteRefusal(w, failure.Code)
		noteReason(w, failure.Reason())
	}
	ctx.SetHeader("Content-Type", "application/json")
	ctx.SetStatus(failure.Status())
	_ = json.NewEncoder(ctx.BodyWriter()).Encode(failure)
}
