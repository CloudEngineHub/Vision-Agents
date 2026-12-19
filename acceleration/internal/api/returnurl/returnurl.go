// Package returnurl checks the return_url a caller names for a consent, where the browser goes when the consent ends.
// A consent and a session both take one, so the rules live here and both use them.
package returnurl

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode"
)

// MaxBytes bounds return_url: 2048 is the length the router takes for every other URL
// it keeps (ConnectorEventDestinationRequest.url).
const MaxBytes = 2048

func errTooLong() error { return fmt.Errorf("must have %d bytes or fewer", MaxBytes) }

// Check is why raw cannot be a consent's return_url, or nil. The launch page posts
// the handoff to its origin's opener and the callback sends the browser to it, so it must be
// a page a browser opens: an http(s) URL with a host. Or it is a native app's own scheme,
// which the callback's redirect hands back to the app, and whose launch page reads its fragment
// rather than an opener, so it needs no host and no origin.
func Check(raw string) error {
	if len(raw) > MaxBytes {
		return errTooLong()
	}
	parsed, err := url.Parse(raw)
	app := err == nil && NativeAppScheme(parsed.Scheme)
	if err != nil || !parsed.IsAbs() || (!app && parsed.Hostname() == "") {
		return errors.New("must be an absolute URL with a host")
	}
	// A browser's Origin holds the host in punycode (URL Standard, host parsing), so the origin
	// the launch page would name for a Unicode host never matches event.origin.
	host := parsed.Hostname()
	for _, r := range host {
		if r > unicode.MaxASCII && !app {
			return errors.New("must have only ASCII characters in the host: write the host in punycode (xn--)")
		}
	}
	// A browser writes an IPv4-mapped address in its hexadecimal form ([::ffff:7f00:1]), not as
	// written here, so the origin the launch page names would never match.
	if ip := net.ParseIP(host); ip != nil && strings.Contains(host, ":") && ip.To4() != nil && !app {
		return errors.New("must not have an IPv4-mapped IPv6 address: use the IPv4 address")
	}
	if parsed.User != nil {
		return errors.New("must not have a user name or a password")
	}
	// An empty fragment ("…#") leaves parsed.Fragment empty, so the string is what is checked.
	if strings.Contains(raw, "#") {
		return errors.New("must not have a fragment")
	}
	// The callback adds connection_id and status to the query (finishConnectorConsent); a pair
	// that does not parse would be dropped there rather than kept.
	if _, err := url.ParseQuery(parsed.RawQuery); err != nil {
		return errors.New("must have a query of key=value pairs")
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		// RFC 8252 sections 7.3 and 8.3: plain http is for the loopback interface alone,
		// which never leaves the machine.
		if LoopbackHost(parsed.Hostname()) {
			return nil
		}
		return errors.New("must use https, or http with a loopback host: localhost, 127.0.0.0/8 or [::1]")
	}
	if app {
		return nil
	}
	return errors.New(`must use https or the scheme of a native app in reverse domain form, such as "com.example.app"`)
}

// NativeAppScheme is whether scheme is a native app's private-use one: RFC 8252 section 7.1
// has an app use a domain name it controls, in reverse order, which is what keeps it from
// colliding with another app's. Requiring that dot is also what leaves out javascript, data,
// file and every other scheme a browser runs or reads rather than hands to an app.
func NativeAppScheme(scheme string) bool {
	return strings.Contains(scheme, ".") && scheme != "http" && scheme != "https"
}

// LoopbackHost reports whether a URL's host is this machine: localhost, 127.0.0.0/8 or ::1.
func LoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
