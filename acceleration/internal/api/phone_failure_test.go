package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/bird"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/didww"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/plivo"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/vonage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

func vendorRefusal(code string) error {
	refused := &phone.VendorError{Vendor: "twilio", Path: "/2010-04-01/Accounts/AC123/IncomingPhoneNumbers.json",
		Status: http.StatusBadRequest, Code: code, Message: "the vendor's own words"}
	// Wrapped the way the service wraps what a provider returns.
	return stack.Wrap(fmt.Errorf("phone: buy: %w", refused))
}

func TestANumberThatNeedsAnAddressIsAnsweredInPlainWords(t *testing.T) {
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	failure := stack.Wrap(fmt.Errorf("%w: %w", phone.ErrAddressRequired, vendorRefusal("21631")))
	handler, _ := served(t, func() error { return phoneFailure(logger, failure) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusBadRequest, response.Code)
	answer := answered(t, response.Body.Bytes())
	require.Equal(t, "phone_number_needs_address", answer.Code)
	require.Equal(t, "the phone number needs a verified address: select another number", answer.Message)
	require.NotContains(t, response.Body.String(), "AC123")
}

func TestAVendorFailureIsLoggedAndAnsweredWithoutItsWords(t *testing.T) {
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	handler, _ := served(t, func() error { return phoneFailure(logger, vendorRefusal("20003")) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	answer := answered(t, response.Body.Bytes())
	require.Equal(t, "phone_vendor_failed", answer.Code)
	require.Equal(t, "the phone vendor could not complete the request: try again", answer.Message)
	for _, secret := range []string{"AC123", "/2010-04-01", "the vendor's own words", "20003"} {
		require.NotContains(t, response.Body.String(), secret)
	}
	for _, detail := range []string{"AC123", "20003", "the vendor's own words"} {
		require.Contains(t, logged.String(), detail, "the log keeps what debugging needs")
	}
}

func TestAFailedCallIsNotAnsweredWithTryAgain(t *testing.T) {
	handler, _ := served(t, func() error { return callFailure(slog.New(slog.DiscardHandler), vendorRefusal("20003")) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	answer := answered(t, response.Body.Bytes())
	require.Equal(t, "call_not_confirmed", answer.Code)
	require.Equal(t, "the phone vendor did not confirm the call, so the call can still ring: do not place it again now",
		answer.Message)
	require.NotContains(t, response.Body.String(), "try again")
}

// A number another app holds is refused when it is added to a trunk and when it is called from,
// the way the phone service makes each, with one answer that names nobody.
func TestANumberAnotherAppHoldsIsOneConflictWhereverItIsRefused(t *testing.T) {
	refusals := map[string]func() error{
		"adding it to a trunk": func() error {
			return sipTrunkFailure(stack.Wrap(store.ErrNumberHeldElsewhere), "trunk-1")
		},
		"calling from it": func() error {
			return callFailure(slog.New(slog.DiscardHandler), stack.Wrap(store.ErrNumberHeldElsewhere))
		},
	}
	for name, refused := range refusals {
		handler, _ := served(t, refused)

		response := postSync(handler, `{"name":"jean"}`)

		require.Equal(t, http.StatusConflict, response.Code, name)
		got := answered(t, response.Body.Bytes())
		require.Equal(t, "phone_number_held_elsewhere", got.Code, name)
		require.Equal(t, "another app has this phone number", got.Message, name)
		require.NotContains(t, response.Body.String(), "store:", name)
	}
}

// clientPhoneErrors are failures the client can fix, each made the way the phone service
// makes it.
func clientPhoneErrors() map[string]error {
	return map[string]error{
		"digits a keypad cannot press":      phone.ValidateDigits("one"),
		"a number that is not E.164":        phone.Dialable("911"),
		"no app for the customer":           stack.Wrap(streamapp.ErrNoIdentity),
		"an app the customer moved from":    stack.Wrap(streamapp.ErrStreamAppMoved),
		"a disconnected app":                stack.Wrap(streamapp.ErrStreamAppDisconnected),
		"an app the customer may only read": stack.Wrap(streamapp.ErrReadOnly),
	}
}

func TestAPhoneFailureTheClientCanFixSaysWhatToFix(t *testing.T) {
	for name, failure := range clientPhoneErrors() {
		for answer, failed := range map[string]func(*slog.Logger, error) error{"phone": phoneFailure, "call": callFailure} {
			handler, _ := served(t, func() error { return failed(slog.New(slog.DiscardHandler), failure) })

			response := postSync(handler, `{"name":"jean"}`)

			require.Equal(t, http.StatusBadRequest, response.Code, "%s: %s", answer, name)
			got := answered(t, response.Body.Bytes())
			require.Equal(t, ErrorTypeInvalidRequest, got.Type, "%s: %s", answer, name)
			require.Equal(t, failure.Error(), got.Message, "%s: %s", answer, name)
		}
	}
}

func TestABoughtNumberNotInE164FormatIsAnsweredWithTheFormatAndNotTheStoreText(t *testing.T) {
	failure := stack.Wrap(fmt.Errorf("phone: %w: %q", store.ErrNotE164, "5125551234"))
	handler, _ := served(t, func() error { return phoneFailure(slog.New(slog.DiscardHandler), failure) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusBadRequest, response.Code)
	got := answered(t, response.Body.Bytes())
	require.Equal(t, ErrorTypeInvalidRequest, got.Type)
	require.Equal(t, "e164 must be a phone number in E.164 format, for example +15551234567", got.Message)
}

// A deployment without Stream credentials, a vendor's credentials or settings, or sip trunks
// is a feature it lacks:
// still a 400, with the code that says so.
func TestAPhoneFailureOfTheDeploymentsMissingSettingsIsNotConfigured(t *testing.T) {
	missing := map[string]struct {
		failure error
		message string
	}{
		"no Stream app": {stack.Wrap(phone.ErrNoStream),
			"this deployment has no Stream app for phone calls"},
		"a vendor without credentials": {stack.Wrap(phone.NotConfigured(errors.New("phone: twilio needs TWILIO_SID"))),
			errPhoneNotConfigured.Message},
		"every vendor without credentials": {stack.Wrap(phone.NotConfigured(errors.New("phone: no vendor has the credentials to be searched"))),
			errPhoneNotConfigured.Message},
		"a vendor without a setting it dials with": {stack.Wrap(fmt.Errorf("phone: dial: %w",
			phone.NotConfigured(errors.New("telnyx: a connection id is required to place a call")))),
			errPhoneNotConfigured.Message},
		"sip trunks off on this deployment": {stack.Wrap(phone.ErrSIPTrunksDisabled), phone.ErrSIPTrunksDisabled.Error()},
	}
	for name, want := range missing {
		for answer, failed := range map[string]func(*slog.Logger, error) error{"phone": phoneFailure, "call": callFailure} {
			handler, _ := served(t, func() error { return failed(slog.New(slog.DiscardHandler), want.failure) })

			response := postSync(handler, `{"name":"jean"}`)

			require.Equal(t, http.StatusBadRequest, response.Code, "%s: %s", answer, name)
			got := answered(t, response.Body.Bytes())
			require.Equal(t, codeNotConfigured, got.Code, "%s: %s", answer, name)
			require.Equal(t, want.message, got.Message, "%s: %s", answer, name)
		}
	}
}

// The settings a vendor lacks are named by the deployment's environment variables: the
// operator reads them in the log, and the caller, who cannot set them, is not told them.
func TestAPhoneVendorMissingASettingNamesNoEnvironmentVariable(t *testing.T) {
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	failure := stack.Wrap(phone.NotConfigured(errors.New("phone: bandwidth needs BANDWIDTH_ACCOUNT_ID and BANDWIDTH_SITE_ID")))
	handler, _ := served(t, func() error { return phoneFailure(logger, failure) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusBadRequest, response.Code)
	require.Equal(t, codeNotConfigured, answered(t, response.Body.Bytes()).Code)
	for _, setting := range []string{"BANDWIDTH_ACCOUNT_ID", "BANDWIDTH_SITE_ID", "phone:"} {
		require.NotContains(t, response.Body.String(), setting)
	}
	require.Contains(t, logged.String(), "BANDWIDTH_ACCOUNT_ID and BANDWIDTH_SITE_ID", "the operator still learns what to set")
}

// What the gate or the store failed with is the router's: the client is told only that
// something went wrong, and the log keeps the rest.
func TestAPhoneFailureOfOursIsAServerErrorWithoutItsWords(t *testing.T) {
	ours := stack.Wrap(fmt.Errorf("store: opted out: %w", errors.New("sql: database is closed")))
	for answer, failed := range map[string]func(*slog.Logger, error) error{"phone": phoneFailure, "call": callFailure} {
		handler, logged := served(t, func() error { return failed(slog.New(slog.DiscardHandler), ours) })

		response := postSync(handler, `{"name":"jean"}`)

		require.Equal(t, http.StatusInternalServerError, response.Code, answer)
		require.Equal(t, "something went wrong", answered(t, response.Body.Bytes()).Message, answer)
		require.NotContains(t, response.Body.String(), "database is closed", answer)
		require.Contains(t, logged.String(), "database is closed", "%s: the log keeps what failed", answer)
	}
}

// Work waiting on the deployment's own Stream app reaches Huma as it is, which answers it
// 503 for the caller to retry.
func TestAPhoneOperationWaitingOnTheDeploymentsAppIsAnsweredTryAgain(t *testing.T) {
	handler, _ := served(t, func() error {
		return phoneFailure(slog.New(slog.DiscardHandler), stack.Wrap(streamapp.ErrDeploymentAppUnknown))
	})

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	require.NotEmpty(t, response.Header().Get("Retry-After"))
}

func TestASkippedVendorIsAnsweredWithoutItsWords(t *testing.T) {
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	err := vendorRefusal("20003")
	skip := phone.Skip{Vendor: "twilio", Reason: err.Error(), Err: err}

	reason := skipReason(logger, skip)

	require.Equal(t, "the phone vendor could not complete the request", reason)
	for _, secret := range []string{"AC123", "/2010-04-01", "the vendor's own words"} {
		require.NotContains(t, reason, secret)
		require.Contains(t, logged.String(), secret, "the log keeps what debugging needs")
	}
}

// A vendor that refused, never answered, answered what cannot be read, or was never asked
// is a vendor failure: a search skips it in the vendor-free words and a call is answered as
// one the vendor did not confirm. Its path holds the account id and its body the vendor's
// own words.
func TestAVendorThatFailedIsAnsweredWithoutItsPathOrBody(t *testing.T) {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"authentication failed for account VENDORWORDS"}`))
	}))
	t.Cleanup(refusing.Close)
	garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`VENDORWORDS<`))
	}))
	t.Cleanup(garbled.Close)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	applicationKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	bases := map[string]string{
		"refused": refusing.URL, "unreadable": garbled.URL, "no answer": gone.URL,
		"no request": "http://router.test/\x7f",
	}
	for failure, base := range bases {
		vendors := map[string]func() (phone.Provider, error){
			"bird": func() (phone.Provider, error) {
				return bird.New(bird.Options{AccessKey: "bk_us1_abc", BaseURL: base})
			},
			"didww": func() (phone.Provider, error) {
				return didww.New(didww.Options{APIKey: "key", BaseURL: base})
			},
			"plivo": func() (phone.Provider, error) {
				return plivo.New(plivo.Options{AuthID: "MA123", AuthToken: "secret", BaseURL: base})
			},
			"vonage": func() (phone.Provider, error) {
				return vonage.New(vonage.Options{APIKey: "k", APISecret: "s", BaseURL: base})
			},
		}
		for name, open := range vendors {
			provider, err := open()
			require.NoError(t, err, "%s: %s", failure, name)
			_, err = provider.SearchNumbers(context.Background(), phone.Search{Country: "US"})
			require.Error(t, err, "%s: %s", failure, name)

			reason := skipReason(slog.New(slog.DiscardHandler), phone.Skip{Vendor: name, Reason: err.Error(), Err: err})

			require.Equal(t, "the phone vendor could not complete the request", reason, "%s: %s: %v", failure, name, err)
		}

		// Bird and Vonage place calls through a voice API of their own.
		dialers := map[string]func() (phone.Provider, error){
			"bird": func() (phone.Provider, error) {
				return bird.New(bird.Options{AccessKey: "bk_us1_abc", VoiceBaseURL: base})
			},
			"vonage": func() (phone.Provider, error) {
				return vonage.New(vonage.Options{APIKey: "k", APISecret: "s", VoiceBaseURL: base,
					ApplicationID: "app-1", PrivateKey: applicationKey})
			},
		}
		for name, open := range dialers {
			provider, err := open()
			require.NoError(t, err, "%s: %s", failure, name)
			_, err = provider.Dial(context.Background(), phone.Outbound{
				From: "+15125551234", To: "+15550001111", Bridge: phone.Bridge{URI: "sip:trunk-7@sip.stream-io-api.com"},
			})
			require.Error(t, err, "%s: %s", failure, name)

			require.Equal(t, error(errCallNotConfirmed), callFailure(slog.New(slog.DiscardHandler), err), "%s: %s: %v", failure, name, err)
		}
	}
}

func TestASkippedVendorThatCouldNotBeReachedIsAnsweredWithoutTheNetworksWords(t *testing.T) {
	logged := &bytes.Buffer{}
	_, err := http.Get("http://numbers.vendor.invalid/search")
	require.Error(t, err)

	reason := skipReason(slog.New(slog.NewTextHandler(logged, nil)), phone.Skip{Vendor: "bird", Reason: err.Error(), Err: err})

	require.Equal(t, "the phone vendor could not complete the request", reason)
	require.Contains(t, logged.String(), "numbers.vendor.invalid", "the log keeps what debugging needs")
}

func TestASkipForOurOwnReasonKeepsItsWords(t *testing.T) {
	skip := phone.Skip{Vendor: "telnyx", Reason: "the vendor cannot search by region"}

	require.Equal(t, "the vendor cannot search by region", skipReason(slog.New(slog.DiscardHandler), skip))
}

func TestAVendorErrorSayingNotANumberIsNotTakenForANumberWeDoNotHold(t *testing.T) {
	vendors := stack.Wrap(&phone.VendorError{Vendor: "twilio", Path: "/2010-04-01/Accounts/AC123/IncomingPhoneNumbers.json",
		Status: http.StatusNotFound, Message: "+15125551234 is not a number on this account"})
	ours := stack.Wrap(fmt.Errorf("phone: release +15125551234: %w", store.ErrNoNumber))
	worded := stack.Wrap(errors.New("phone: +15125551234 is not a number you hold"))

	require.False(t, isNumberNotHeld(vendors))
	require.True(t, isNumberNotHeld(ours))
	require.False(t, isNumberNotHeld(worded), "words alone are no answer of the store's")
	require.False(t, isNumberNotHeld(nil))
}

// Only a self-hosted router lacks a keyring, and the customer cannot set its env vars.
func TestAttachingWithoutAKeyringIsNotConfiguredAndNamesNoSetting(t *testing.T) {
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	failure := stack.Wrap(fmt.Errorf("phone: telnyx numbers are answered with their stored trunk: %w", phone.ErrNoSealer))
	handler, _ := served(t, func() error { return phoneFailure(logger, failure) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusBadRequest, response.Code)
	answer := answered(t, response.Body.Bytes())
	require.Equal(t, "not_configured", answer.Code)
	require.NotContains(t, response.Body.String(), "ROUTER_AUTH_KEK")
	require.NotContains(t, response.Body.String(), "ROUTER_DEV_KEK")
	require.Contains(t, logged.String(), "set ROUTER_DEV_KEK (local), or ROUTER_AUTH_KEK_V1_WRAPPED with ROUTER_AUTH_KMS_KEY (hosted)", "the operator still learns what to set")
}

// A call refused for want of a keyring says the call cannot be placed, not that a number
// cannot be attached.
func TestACallWithoutAKeyringSaysItCannotBePlaced(t *testing.T) {
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	failure := stack.Wrap(fmt.Errorf("phone: plivo: %w", phone.ErrNoSealerToCall))
	handler, _ := served(t, func() error { return phoneFailure(logger, failure) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusBadRequest, response.Code)
	answer := answered(t, response.Body.Bytes())
	require.Equal(t, "not_configured", answer.Code)
	require.Equal(t, "this deployment cannot place calls from numbers of this vendor", answer.Message)
	require.NotContains(t, response.Body.String(), "ROUTER_DEV_KEK")
	require.Contains(t, logged.String(), "set ROUTER_DEV_KEK (local)", "the operator still learns what to set")
}

func TestAHookThatCannotBePointedIsAnsweredWithTryAgain(t *testing.T) {
	logged := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	failure := stack.Wrap(fmt.Errorf("%w: %w", phone.ErrCallHook, errors.New("phone: update app: refused")))
	handler, _ := served(t, func() error { return phoneFailure(logger, failure) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	require.NotContains(t, response.Body.String(), "cmd/phone")
	require.Contains(t, logged.String(), "level=ERROR")
}

func TestAnUnverifiedOrganizationIsToldToVerify(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler, _ := served(t, func() error { return phoneFailure(logger, stack.Wrap(phone.ErrVerificationRequired)) })

	response := postSync(handler, `{"name":"jean"}`)

	require.Equal(t, http.StatusForbidden, response.Code)
	answer := answered(t, response.Body.Bytes())
	require.Equal(t, "verification_required", answer.Code)
	require.Equal(t, "the organization is not verified: verify it in the Stream dashboard", answer.Message)
}

// A trunk password under the app's data key that KMS cannot open is answered with fixed text on
// both phone answers. The cause can name the KMS key and a setting, so only the log keeps it.
func TestATrunkPasswordThatKMSCannotOpenIsAnswered503WithoutSayingWhy(t *testing.T) {
	cause := errors.New("rpc error: projects/p/keyRings/r/cryptoKeys/k: ROUTER_AUTH_APP_KEYS_KMS_KEY timed out")
	failure := stack.Wrap(fmt.Errorf("phone: open the trunk password of +15550100: %w: %w", phone.ErrTrunkKeyUnavailable, cause))
	for answer, failed := range map[string]func(*slog.Logger, error) error{"phone": phoneFailure, "call": callFailure} {
		handler, _ := served(t, func() error { return failed(slog.New(slog.DiscardHandler), failure) })

		response := postSync(handler, `{"name":"jean"}`)

		require.Equal(t, http.StatusServiceUnavailable, response.Code, answer)
		require.Equal(t, errTrunkKeyUnavailable.Message, answered(t, response.Body.Bytes()).Message, answer)
		for _, hidden := range []string{"keyRings", "ROUTER_AUTH_APP_KEYS_KMS_KEY", "timed out"} {
			require.NotContains(t, response.Body.String(), hidden, answer)
		}
	}
}
