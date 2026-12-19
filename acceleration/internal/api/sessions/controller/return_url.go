package controller

import (
	"context"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/returnurl"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// unlistedReturnURL refuses a return_url from a client device that the app policy does not list.
var unlistedReturnURL = field.Invalid("return_url",
	"must match an entry in allowed_return_urls of the app policy: add this return_url to that list from your backend", nil)

// errUnlistedReturnURL answers a client device whose return_url matches no entry of the app policy.
var errUnlistedReturnURL = apierr.ValidationFailed(field.List(unlistedReturnURL).Prefix("body").Error()).
	WithExceptionFields(map[string]string{unlistedReturnURL.Field: unlistedReturnURL.Message})

// RefuseReturnURL is errUnlistedReturnURL when a client device sets a return_url that the app
// policy does not list, or nil. A backend's return_url is not checked, since the backend chose it.
// A deployment with no store has no consent to send anywhere, so it checks nothing.
func RefuseReturnURL(ctx context.Context, st *store.Store, identity reqctx.Identity, returnURL *string) error {
	sent := schema.Value(returnURL)
	if identity.ServerSide || sent == "" || st == nil {
		return nil
	}
	listed, err := listedReturnURL(ctx, st, identity.AppID, sent)
	if err != nil {
		return err
	}
	if !listed {
		return errUnlistedReturnURL
	}
	return nil
}

// CarriedReturnURL is the return_url that a continued or forked session takes from its source session.
// It is dropped when no entry matches it any more, unless trusted is true or there is no store.
func CarriedReturnURL(ctx context.Context, st *store.Store, appID string, trusted bool, returnURL string) (string, error) {
	if trusted || returnURL == "" || st == nil {
		return returnURL, nil
	}
	listed, err := listedReturnURL(ctx, st, appID, returnURL)
	if err != nil {
		return "", err
	}
	if !listed {
		return "", nil
	}
	return returnURL, nil
}

// listedReturnURL reports whether an entry in allowed_return_urls of the app policy matches returnURL.
func listedReturnURL(ctx context.Context, st *store.Store, appID, returnURL string) (bool, error) {
	policy, err := st.Policies.Get(ctx, store.ScopeApp, appID)
	if err != nil {
		return false, err
	}
	return returnurl.Allowed(policy.AllowedReturnURLs, returnURL), nil
}
