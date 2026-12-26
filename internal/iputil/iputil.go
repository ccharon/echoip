// Package iputil classifies IP addresses, formats them and resolves their
// hostnames.
package iputil

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Bounds the reverse lookup, which runs while a request waits for its
// response.
const lookupAddrTimeout = 2 * time.Second

// resolve is replaced in tests.
var resolve = net.DefaultResolver.LookupAddr

// LookupAddr returns the hostname of addr, without the trailing dot of the
// resolver answer.
func LookupAddr(ctx context.Context, addr netip.Addr) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupAddrTimeout)
	defer cancel()

	names, err := resolve(ctx, addr.String())
	if err != nil || len(names) == 0 {
		return "", err
	}
	return strings.TrimSuffix(names[0], "."), nil
}

// notGloballyReachable holds the special-purpose prefixes that netip.Addr does
// not classify on its own.
var notGloballyReachable = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // this network
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space, carrier grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast, deprecated
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, holds the broadcast address
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("3fff::/20"),       // documentation
}

// Within protocolAssignments the IANA special-purpose registry lists only
// protocolReachable as globally reachable. Teredo is judged by embedded.
var (
	protocolAssignments = netip.MustParsePrefix("2001::/23")
	protocolReachable   = []netip.Prefix{
		netip.MustParsePrefix("2001:1::1/128"),   // port control protocol anycast
		netip.MustParsePrefix("2001:1::2/128"),   // TURN anycast
		netip.MustParsePrefix("2001:1::3/128"),   // DNS-SD service registration anycast
		netip.MustParsePrefix("2001:3::/32"),     // AMT
		netip.MustParsePrefix("2001:4:112::/48"), // AS112
		netip.MustParsePrefix("2001:20::/28"),    // ORCHIDv2
		netip.MustParsePrefix("2001:30::/28"),    // drone remote identification
	}
)

// globalUnicast holds every IPv6 address that is assigned for global unicast.
// The rest, such as the deprecated site-local fec0::/10, the IPv4-compatible
// ::/96, the discard prefix 100::/64 and the segment routing SIDs in
// 5f00::/16, is not reachable from the internet.
var globalUnicast = netip.MustParsePrefix("2000::/3")

// nat64 is the well-known NAT64 prefix, which carries an IPv4 address in its
// last four bytes. It reaches what that address reaches.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// The tunnel prefixes carry the IPv4 address of the client as well: 6to4 right
// after the prefix, Teredo in the last four bytes with every bit inverted.
var (
	sixToFour = netip.MustParsePrefix("2002::/16")
	teredo    = netip.MustParsePrefix("2001::/32")
)

// embedded returns the IPv4 address a transition address carries.
func embedded(addr netip.Addr) (netip.Addr, bool) {
	b := addr.As16()
	switch {
	case nat64.Contains(addr):
		return netip.AddrFrom4([4]byte(b[12:])), true
	case sixToFour.Contains(addr):
		return netip.AddrFrom4([4]byte(b[2:6])), true
	case teredo.Contains(addr):
		return netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}), true
	}
	return netip.Addr{}, false
}

// Public reports whether addr is a globally reachable unicast address, which
// is what the service answers for.
func Public(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}

	// netip.Prefix.Contains treats a mapped address as IPv6, so the IPv4
	// prefixes below would never match it.
	addr = addr.Unmap()

	if addr.Is6() {
		if v4, ok := embedded(addr); ok {
			return Public(v4)
		}
		if !globalUnicast.Contains(addr) {
			return false
		}
		if protocolAssignments.Contains(addr) {
			return slices.ContainsFunc(protocolReachable, func(p netip.Prefix) bool { return p.Contains(addr) })
		}
	}

	if addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsMulticast() {
		return false
	}
	for _, prefix := range notGloballyReachable {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}
