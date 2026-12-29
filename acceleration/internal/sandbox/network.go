package sandbox

import (
	"fmt"
	"net/netip"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// MinIPv4PrefixBits is the widest range a network allow list may name. A wider range is a
// share of all public addresses rather than the addresses of the hosts that the code uses, so
// it is taken as the whole network.
const MinIPv4PrefixBits = 8

// MaxNetworkAllowList is the most ranges a new network allow list may have, as many as the
// sandbox provider takes.
const MaxNetworkAllowList = 10

// specialRange is an address range that is not on the public internet.
type specialRange struct {
	prefix netip.Prefix
	kind   string
}

// specialRanges are the private, loopback, link-local, shared (CGNAT), unspecified, multicast
// and reserved IPv4 ranges. These are not addresses of public hosts, so an entry that includes
// one does not name a host that the code uses.
var specialRanges = []specialRange{
	{netip.MustParsePrefix("0.0.0.0/8"), "unspecified"},
	{netip.MustParsePrefix("10.0.0.0/8"), "private"},
	{netip.MustParsePrefix("100.64.0.0/10"), "shared (CGNAT)"},
	{netip.MustParsePrefix("127.0.0.0/8"), "loopback"},
	{netip.MustParsePrefix("169.254.0.0/16"), "link-local"},
	{netip.MustParsePrefix("172.16.0.0/12"), "private"},
	{netip.MustParsePrefix("192.168.0.0/16"), "private"},
	{netip.MustParsePrefix("224.0.0.0/4"), "multicast"},
	{netip.MustParsePrefix("240.0.0.0/4"), "reserved"},
	{netip.MustParsePrefix("192.0.0.0/24"), "reserved"},
	{netip.MustParsePrefix("192.88.99.0/24"), "reserved"},
	{netip.MustParsePrefix("198.18.0.0/15"), "reserved"},
}

// RangeProblem says what is wrong with an entry of a network allow list, or "" when it is a
// public IPv4 CIDR range. The sandbox provider takes IPv4 ranges only. The text completes a
// sentence that names the entry.
func RangeProblem(entry string) string {
	prefix, err := netip.ParsePrefix(entry)
	if err != nil {
		return "is not a CIDR range"
	}
	if prefix.Addr().Is4In6() {
		return "is an IPv4-mapped IPv6 range: write it as an IPv4 range"
	}
	if prefix.Addr().Is6() {
		return "is an IPv6 range: the sandbox takes IPv4 ranges only"
	}
	if prefix.Bits() < MinIPv4PrefixBits {
		return fmt.Sprintf("is wider than /%d: set the ranges of the hosts that the code uses", MinIPv4PrefixBits)
	}
	prefix = prefix.Masked()
	for _, special := range specialRanges {
		if prefix.Overlaps(special.prefix) {
			return fmt.Sprintf("includes the %s range %s: set only public ranges", special.kind, special.prefix)
		}
	}
	return ""
}

// DomainProblem says what is wrong with an entry of allowed_domains, or "" when it is a host
// name, or *. and a domain. The text completes a sentence that names the entry.
func DomainProblem(entry string) string {
	if entry == "*" {
		return "covers every domain: set the domains that the code uses"
	}
	name, wildcard := strings.CutPrefix(entry, "*.")
	name = strings.TrimSuffix(name, ".")
	if isAddress(name) {
		return "is an IP address: set a domain, or set the range in network_allow_list"
	}
	if strings.Contains(name, "*") {
		return "has a * that is not the first label: set *. and a domain, such as *.example.com"
	}
	if !hostName(name) {
		return "is not a domain: set only the host name, with no scheme, port or path"
	}
	if !publicName(name) {
		return "is not a public domain: set a domain that the code reaches on the internet"
	}
	if publicSuffix(name, wildcard) {
		if wildcard {
			return "covers a whole top-level domain: set a domain under it"
		}
		return "is a top-level domain: set a domain under it"
	}
	return ""
}

// hostName reports whether name is a DNS name: labels of 1 to 63 letters, digits, hyphens and
// underscores, with no hyphen at either end.
func hostName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
	}
	return true
}

// publicSuffix reports whether name is a top-level domain or another public suffix under which
// anyone can register a domain, such as com or co.uk, or, for a wildcard entry, whether its
// children are. Only the suffixes of the ICANN section of the list count, so a provider's suffix
// such as github.io can still be allowed.
func publicSuffix(name string, wildcard bool) bool {
	name = strings.ToLower(name)
	if suffix, icann := publicsuffix.PublicSuffix(name); suffix == name && icann {
		return true
	}
	// A wildcard rule of the list (*.kawasaki.jp) makes each child of the name a public suffix,
	// so *. and the name covers domains that anyone can register, while the name alone is one
	// host.
	child, icann := publicsuffix.PublicSuffix("x." + name)
	return wildcard && child == "x."+name && icann
}

// wideRange reports whether prefix holds many networks: an IPv4 range wider than
// MinIPv4PrefixBits, an IPv4-mapped range wider than that, a range that holds every IPv4-mapped
// address, or another IPv6 range wider than /16.
func wideRange(prefix netip.Prefix) bool {
	if prefix.Addr().Is4() {
		return prefix.Bits() < MinIPv4PrefixBits
	}
	// Tested on the prefix as parsed and by overlap, since masking a prefix shorter than /96
	// clears the ffff that marks an address as mapped.
	if prefix.Addr().Is4In6() {
		return prefix.Bits()-96 < MinIPv4PrefixBits
	}
	if prefix.Bits() <= mappedRange.Bits() && prefix.Masked().Overlaps(mappedRange) {
		return true
	}
	return prefix.Bits() < 16
}

// mappedRange holds every IPv4-mapped IPv6 address.
var mappedRange = netip.MustParsePrefix("::ffff:0:0/96")

// publicName reports whether name is under a suffix of the public suffix list. The list's
// default rule makes the last label of any other name its suffix, so a name under a top-level
// domain that does not exist on the internet (internal, local, localhost, a number) has a suffix
// of one label outside the ICANN section.
func publicName(name string) bool {
	suffix, icann := publicsuffix.PublicSuffix(strings.ToLower(name))
	return icann || strings.Contains(suffix, ".")
}

// isAddress reports whether name is an IP address, with or without brackets.
func isAddress(name string) bool {
	_, err := netip.ParseAddr(strings.Trim(name, "[]"))
	return err == nil
}

// ReachesTheWholeNetwork reports whether an allow list of c is classified as the whole network,
// as Network alone is: a range wider than MinIPv4PrefixBits, or a domain that names every domain,
// a whole top-level domain or another public suffix. A bare public suffix such as com or co.uk
// counts too. Every leading * and . of a domain is taken as *., as the egress proxy reads it, so
// .com and *.*.com are *.com, and * is no name at all. Every trailing . is removed, which is more
// than the proxy removes, so that *.com.. also counts. IPv6 ranges are refused on a write, but a
// config can store one from before.
func (c Config) ReachesTheWholeNetwork() bool {
	for _, entry := range c.NetworkAllowList {
		if prefix, err := netip.ParsePrefix(entry); err == nil && wideRange(prefix) {
			return true
		}
	}
	for _, entry := range c.AllowedDomains {
		host := strings.TrimRight(strings.ToLower(entry), ".")
		name := strings.TrimLeft(host, "*.")
		if name == "" || publicSuffix(name, name != host) {
			return true
		}
	}
	return false
}
