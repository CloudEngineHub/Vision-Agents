package sandbox

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type NetworkEntrySuite struct {
	suite.Suite
}

func TestNetworkEntrySuite(t *testing.T) {
	suite.Run(t, new(NetworkEntrySuite))
}

// refusedRange checks that RangeProblem refuses entry with a text that contains want.
func (s *NetworkEntrySuite) refusedRange(entry, want string) {
	s.T().Helper()
	s.Contains(RangeProblem(entry), want, entry)
}

// refusedDomain checks that DomainProblem refuses entry with a text that contains want.
func (s *NetworkEntrySuite) refusedDomain(entry, want string) {
	s.T().Helper()
	s.Contains(DomainProblem(entry), want, entry)
}

func (s *NetworkEntrySuite) TestAPublicRangeIsAllowed() {
	s.Empty(RangeProblem("203.0.113.0/24"))
	s.Empty(RangeProblem("8.8.8.8/32"))
	s.Empty(RangeProblem("11.0.0.0/8"))
	s.Empty(RangeProblem("192.88.98.255/32"))
	s.Empty(RangeProblem("192.88.100.0/32"))
}

func (s *NetworkEntrySuite) TestARangeOfEveryAddressIsRefused() {
	s.refusedRange("0.0.0.0/0", "is wider than /8")
}

func (s *NetworkEntrySuite) TestAPublicRangeWiderThanTheLeastPrefixIsRefused() {
	s.refusedRange("32.0.0.0/3", "is wider than /8")
	s.refusedRange("16.0.0.0/7", "is wider than /8")
}

func (s *NetworkEntrySuite) TestAPrivateRangeIsRefused() {
	s.refusedRange("10.0.0.0/8", "the private range 10.0.0.0/8")
	s.refusedRange("172.16.5.0/24", "the private range 172.16.0.0/12")
	s.refusedRange("192.168.1.1/32", "the private range 192.168.0.0/16")
}

func (s *NetworkEntrySuite) TestALoopbackLinkLocalSharedOrUnspecifiedRangeIsRefused() {
	s.refusedRange("127.0.0.1/32", "the loopback range")
	s.refusedRange("169.254.169.254/32", "the link-local range")
	s.refusedRange("100.64.0.0/16", "the shared (CGNAT) range")
	s.refusedRange("0.0.0.0/32", "the unspecified range")
	s.refusedRange("239.1.1.1/32", "the multicast range")
	s.refusedRange("250.0.0.0/8", "the reserved range")
	s.refusedRange("198.18.0.0/16", "the reserved range 198.18.0.0/15")
	s.refusedRange("192.0.0.8/32", "the reserved range 192.0.0.0/24")
	s.refusedRange("192.88.99.0/24", "the reserved range 192.88.99.0/24")
	s.refusedRange("192.88.99.1/32", "the reserved range 192.88.99.0/24")
}

func (s *NetworkEntrySuite) TestARangeIsRefusedForAPrivateRangeItIncludesNotOnlyForItsFirstAddress() {
	s.refusedRange("192.0.0.0/8", "the private range 192.168.0.0/16")
	s.refusedRange("172.0.0.0/8", "the private range 172.16.0.0/12")
	s.refusedRange("100.0.0.0/8", "the shared (CGNAT) range")
	s.refusedRange("192.88.0.0/16", "the reserved range 192.88.99.0/24")
}

func (s *NetworkEntrySuite) TestAnIPv6RangeIsRefused() {
	s.refusedRange("2001:db8::/32", "is an IPv6 range: the sandbox takes IPv4 ranges only")
	s.refusedRange("2600::/16", "is an IPv6 range")
	s.refusedRange("::/0", "is an IPv6 range")
	s.refusedRange("64:ff9b::/96", "is an IPv6 range")
	s.refusedRange("2002::/16", "is an IPv6 range")
	s.refusedRange("::ff00:0:0/95", "is an IPv6 range")
}

func (s *NetworkEntrySuite) TestAnIPv4MappedRangeIsRefused() {
	s.refusedRange("::ffff:10.0.0.0/104", "IPv4-mapped")
	s.refusedRange("::ffff:203.0.113.0/120", "IPv4-mapped")
	s.refusedRange("::ffff:0.0.0.0/88", "IPv4-mapped")
}

func (s *NetworkEntrySuite) TestAnEntryThatIsNotARangeIsRefused() {
	s.refusedRange("203.0.113.0", "is not a CIDR range")
	s.refusedRange("example.com", "is not a CIDR range")
}

func (s *NetworkEntrySuite) TestAHostOrAWildcardDomainIsAllowed() {
	s.Empty(DomainProblem("api.example.org"))
	s.Empty(DomainProblem("*.example.org"))
	s.Empty(DomainProblem("API.Example.org"))
	s.Empty(DomainProblem("example.co.uk"))
	s.Empty(DomainProblem("*.example.co.uk"))
	s.Empty(DomainProblem("example.com."))
}

func (s *NetworkEntrySuite) TestAProviderSuffixIsAllowed() {
	s.Empty(DomainProblem("*.github.io"))
}

func (s *NetworkEntrySuite) TestEveryDomainIsRefused() {
	s.refusedDomain("*", "covers every domain")
}

func (s *NetworkEntrySuite) TestATopLevelDomainOrAPublicSuffixIsRefused() {
	s.refusedDomain("*.com", "covers a whole top-level domain")
	s.refusedDomain("*.co.uk", "covers a whole top-level domain")
	s.refusedDomain("*.COM", "covers a whole top-level domain")
	s.refusedDomain("com", "is a top-level domain")
	s.refusedDomain("co.uk", "is a top-level domain")
	s.refusedDomain("*.kawasaki.jp", "covers a whole top-level domain")
	s.Empty(DomainProblem("*.city.kawasaki.jp"), "an exception of the list's wildcard rule is a domain")
	s.Empty(DomainProblem("kawasaki.jp"), "the parent of a wildcard rule is one host")
}

func (s *NetworkEntrySuite) TestANameThatIsNotOnTheInternetIsRefused() {
	for _, name := range []string{"metadata.google.internal", "*.google.internal", "*.internal", "foo.localhost", "localhost",
		"*.svc.cluster.local", "127.1", "0x7f.1"} {
		s.refusedDomain(name, "is not a public domain")
	}
}

func (s *NetworkEntrySuite) TestADomainWithAPortASchemeOrAPathIsRefused() {
	s.refusedDomain("example.com:8443", "is not a domain")
	s.refusedDomain("https://example.com", "is not a domain")
	s.refusedDomain("https:example.com", "is not a domain")
	s.refusedDomain("example.com/api", "is not a domain")
	s.refusedDomain("user@example.com", "is not a domain")
	s.refusedDomain(".com", "is not a domain")
}

func (s *NetworkEntrySuite) TestAWildcardThatIsNotTheFirstLabelIsRefused() {
	s.refusedDomain("api.*.example.com", "has a * that is not the first label")
	s.refusedDomain("*example.com", "has a * that is not the first label")
	s.refusedDomain("*.*.com", "has a * that is not the first label")
}

func (s *NetworkEntrySuite) TestAnAddressIsRefusedAsADomain() {
	s.refusedDomain("203.0.113.7", "is an IP address")
	s.refusedDomain("[2001:db8::1]", "is an IP address")
}

func (s *NetworkEntrySuite) TestAnAllowListOfEveryAddressReachesTheWholeNetwork() {
	s.True(Config{NetworkAllowList: []string{"0.0.0.0/0"}}.ReachesTheWholeNetwork())
	s.True(Config{NetworkAllowList: []string{"203.0.113.0/24", "32.0.0.0/3"}}.ReachesTheWholeNetwork())
	s.True(Config{NetworkAllowList: []string{"32.0.0.0/7"}}.ReachesTheWholeNetwork())
	s.True(Config{AllowedDomains: []string{"*"}}.ReachesTheWholeNetwork())
	s.True(Config{AllowedDomains: []string{"*.com"}}.ReachesTheWholeNetwork())
	s.True(Config{AllowedDomains: []string{"api.example.org", "*.co.uk"}}.ReachesTheWholeNetwork())
	s.True(Config{AllowedDomains: []string{"*.kawasaki.jp"}}.ReachesTheWholeNetwork())
	s.True(Config{AllowedDomains: []string{"com"}}.ReachesTheWholeNetwork(), "a bare public suffix counts")
	s.True(Config{AllowedDomains: []string{"co.uk"}}.ReachesTheWholeNetwork(), "a bare public suffix counts")
}

// IPv6 ranges are refused on a write, but a config can store one from before.
func (s *NetworkEntrySuite) TestAStoredWideIPv6RangeReachesTheWholeNetwork() {
	s.True(Config{NetworkAllowList: []string{"203.0.113.0/24", "::/0"}}.ReachesTheWholeNetwork())
	s.True(Config{NetworkAllowList: []string{"2000::/3"}}.ReachesTheWholeNetwork())
	s.True(Config{NetworkAllowList: []string{"::ffff:0.0.0.0/96"}}.ReachesTheWholeNetwork())
	s.True(Config{NetworkAllowList: []string{"::ffff:0.0.0.0/88"}}.ReachesTheWholeNetwork())
	s.True(Config{NetworkAllowList: []string{"::/80"}}.ReachesTheWholeNetwork(), "the range holds every IPv4-mapped address")
	s.False(Config{NetworkAllowList: []string{"2001:db8::/32"}}.ReachesTheWholeNetwork())
	s.False(Config{NetworkAllowList: []string{"::ffff:203.0.113.0/120"}}.ReachesTheWholeNetwork())
	s.True(Config{NetworkAllowList: []string{"::ffff:0.0.0.0/103"}}.ReachesTheWholeNetwork(), "wider than /8 as IPv4")
	s.False(Config{NetworkAllowList: []string{"::ffff:11.0.0.0/104"}}.ReachesTheWholeNetwork(), "a /8 as IPv4")
	s.True(Config{NetworkAllowList: []string{"2000::/15"}}.ReachesTheWholeNetwork())
	s.False(Config{NetworkAllowList: []string{"2000::/16"}}.ReachesTheWholeNetwork())
}

// The router removes every trailing . and takes every leading * and . as *., so the entries the
// proxy reads as a top-level domain and those with no name left (*., .) all count as whole here.
func (s *NetworkEntrySuite) TestADomainTheRouterReadsAsATopLevelDomainAfterTrimmingEveryTrailingDotReachesTheWholeNetwork() {
	for _, entry := range []string{".com", "..com", "**.com", "*.*.com", ".*.com", "*.COM.", "*.com..", "*.", "."} {
		s.True(Config{AllowedDomains: []string{entry}}.ReachesTheWholeNetwork(), entry)
	}
}

func (s *NetworkEntrySuite) TestANarrowAllowListDoesNotReachTheWholeNetwork() {
	s.False(Config{NetworkAllowList: []string{"203.0.113.0/24", "10.0.0.0/8", "32.0.0.0/8"}}.ReachesTheWholeNetwork())
	s.False(Config{AllowedDomains: []string{"*.example.org", "*.github.io", "*.com:443", "kawasaki.jp"}}.ReachesTheWholeNetwork())
	s.True(Config{AllowedDomains: []string{".kawasaki.jp"}}.ReachesTheWholeNetwork(), "the proxy reads .kawasaki.jp as *.kawasaki.jp")
	s.False(Config{Network: true}.ReachesTheWholeNetwork())
}
