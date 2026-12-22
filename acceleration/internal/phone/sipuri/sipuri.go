// Package sipuri reads a SIP address that a call can be transferred to, such as
// sips:queue@pbx.example.com. It is its own package so that the packages that phone imports,
// such as the 10DLC gate and the agent, can use it without an import cycle.
package sipuri

import (
	"net"
	"regexp"
	"strings"
)

// Country is the country code recorded and priced for a leg to a SIP address, since a vendor
// prices such a leg the same for every host.
const Country = "SIP"

// MaxLength is the longest address a vendor takes, since Twilio refuses a SIP URI over 255
// characters.
const MaxLength = 255

// The two schemes of a SIP address, in lower case.
const (
	sipScheme  = "sip:"
	sipsScheme = "sips:"
)

var (
	// user matches the user part of an address: the characters RFC 3261 allows without
	// escaping, minus the marks that start a password, a port, a parameter or a header.
	user = regexp.MustCompile(`^[A-Za-z0-9\-_.!~*'()&=+$,/]+$`)
	// hostName is a DNS name with a top-level label of letters, so a number such as 10.0.0.5
	// is never read as a name.
	hostName = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$`)
)

// Is reports whether to is written as a SIP address, good or not. A phone number never is.
func Is(to string) bool {
	lower := strings.ToLower(strings.TrimSpace(to))
	return strings.HasPrefix(lower, sipScheme) || strings.HasPrefix(lower, sipsScheme)
}

// Problem says what is wrong with address for a caller to fix, or "" when a vendor may dial it.
// A host must be a name, but that is not an egress check: a name can resolve to a private address.
func Problem(address string) string {
	const example = "for example sips:queue@pbx.example.com"
	// The vendor gets the dialed form, and a sips: address grows by ;transport=tls on the way.
	if len(Dialed(address)) > MaxLength {
		return "must be a SIP address of 255 characters or fewer, counting the ;transport=tls that a sips: address is sent with"
	}
	_, rest, ok := scheme(address)
	if !ok {
		return "must be a SIP address that starts with sip: or sips:, " + example
	}
	if strings.ContainsAny(rest, ";?") {
		return "must not have parameters or headers: use sips: for TLS"
	}
	name, host, found := strings.Cut(rest, "@")
	if !found || !user.MatchString(name) || host == "" {
		return "must be a SIP address with a user and a host, " + example
	}
	if strings.HasPrefix(host, "[") || net.ParseIP(host) != nil {
		return "must name a host, not an IP address, " + example
	}
	if strings.Contains(host, ":") {
		return "must not have a port"
	}
	if !hostName.MatchString(host) {
		return "must be a SIP address with a host name such as pbx.example.com"
	}
	return ""
}

// Dialed is the address a vendor is asked to dial for to. A sips: address is sent as sip: with
// ;transport=tls, since Twilio writes TLS that way. Any other address is returned as it is.
func Dialed(to string) string {
	secure, rest, ok := scheme(to)
	switch {
	case !ok:
		return to
	case secure:
		return sipScheme + rest + ";transport=tls"
	default:
		return sipScheme + rest
	}
}

// Secure reports whether to is a sips: address.
func Secure(to string) bool {
	secure, _, ok := scheme(to)
	return ok && secure
}

// scheme splits address after its sip: or sips:, which it reads in any letter case.
func scheme(address string) (secure bool, rest string, ok bool) {
	lower := strings.ToLower(address)
	switch {
	case strings.HasPrefix(lower, sipsScheme):
		return true, address[len(sipsScheme):], true
	case strings.HasPrefix(lower, sipScheme):
		return false, address[len(sipScheme):], true
	}
	return false, "", false
}
