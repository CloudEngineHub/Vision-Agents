package chatbridge

import (
	"net"
	"net/netip"
	"testing"

	"google.golang.org/grpc/peer"

	"github.com/stretchr/testify/require"
)

// An IPv4-mapped range is the IPv4 range it maps; any other range is itself.
func TestUnmappedIsTheIPv4RangeAMappedRangeMaps(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"::ffff:127.0.0.0/104": "127.0.0.0/8",
		"::ffff:10.1.0.0/112":  "10.1.0.0/16",
		"::ffff:0.0.0.0/96":    "0.0.0.0/0",
		"::ffff:1.2.3.4/128":   "1.2.3.4/32",
		"::ffff:0:0/95":        "::ffff:0:0/95",
		"10.0.0.0/8":           "10.0.0.0/8",
	} {
		require.Equal(t, netip.MustParsePrefix(want).Masked(), unmapped(netip.MustParsePrefix(in)).Masked(), in)
	}
}

// Catches a zoned IPv6 peer matched once its zone is dropped: netip.Prefix.Contains refuses an
// address with a zone, so a link-local caller is not taken as the load balancer.
func TestALinkLocalPeerWithAZoneIsNotFromTheLoadBalancer(t *testing.T) {
	t.Parallel()
	server := &Server{options: Options{Peers: []netip.Prefix{netip.MustParsePrefix("fe80::/10")}}}
	ctx := peer.NewContext(t.Context(), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 5, Zone: "eth0"}})

	require.False(t, server.fromLoadBalancer(ctx))
}
