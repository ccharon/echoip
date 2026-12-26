package iputil

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func TestPublic(t *testing.T) {
	tests := []struct {
		in  string
		out bool
	}{
		{"1.2.3.4", true},
		{"203.0.114.1", true},
		{"2606:4700:4700::1111", true},
		// A transition address reaches what the IPv4 address in it reaches.
		{"2002:808:808::1", true},
		{"2002:a00:1::1", false},
		{"2002:7f00:1::1", false},
		{"2001:0:4136:e378:8000:63bf:f7f7:f7f7", true},  // 8.8.8.8 inverted
		{"2001:0:4136:e378:8000:63bf:f5ff:fffe", false}, // 10.0.0.1 inverted
		{"64:ff9b::808:808", true},
		{"64:ff9b::a00:1", false},
		{"64:ff9b::7f00:1", false},
		// Outside 2000::/3 nothing is assigned for global unicast.
		{"64:ff9b:1::a00:1", false},
		{"100:0:0:1::1", false},
		{"::8.8.8.8", false},
		{"fec0::1", false},
		{"4000::1", false},
		{"0.0.0.0", false},
		{"0.1.2.3", false},
		{"10.0.0.5", false},
		{"100.64.1.1", false},
		{"127.0.0.1", false},
		{"169.254.1.1", false},
		{"172.16.0.1", false},
		{"192.0.0.1", false},
		{"192.0.2.1", false},
		{"192.88.99.1", false},
		{"192.168.1.1", false},
		{"198.18.0.1", false},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"224.0.0.1", false},
		{"240.0.0.1", false},
		{"255.255.255.255", false},
		{"::", false},
		{"::1", false},
		{"100::1", false},
		{"2001:2::1", false},
		{"2001:10::1", false},
		{"2001:1ff::1", false},
		{"2001:1::1", true},
		{"2001:1::2", true},
		{"2001:1::3", true},
		{"2001:1::4", false},
		{"2001:3::1", true},
		{"2001:3:1::1", true},
		{"2001:4:112::1", true},
		{"2001:4:113::1", false},
		{"2001:20::1", true},
		{"2001:3f::1", true},
		{"2001:200::1", true},
		{"2001:db8::1", false},
		{"3fff::1", false},
		{"5f00::1", false},
		{"fc00::1", false},
		{"fd00::1", false},
		{"fe80::1", false},
		{"ff02::1", false},
	}
	for _, tt := range tests {
		addr := netip.MustParseAddr(tt.in).Unmap()
		if got := Public(addr); got != tt.out {
			t.Errorf("Public(%s) = %t, want %t", tt.in, got, tt.out)
		}
		// The mapped form is judged by the address it carries.
		if addr.Is4() {
			mapped := netip.AddrFrom16(addr.As16())
			if got := Public(mapped); got != tt.out {
				t.Errorf("Public(%s) = %t, want %t", mapped, got, tt.out)
			}
		}
	}

	if Public(netip.Addr{}) {
		t.Error("the zero address is not public")
	}
	if Public(netip.MustParseAddr("2606:4700::1%eth0")) {
		t.Error("an address with a zone is not public")
	}
	if Public(netip.MustParseAddr("::ffff:10.0.0.5")) {
		t.Error("a mapped private address is not public")
	}
}

func TestLookupAddr(t *testing.T) {
	previous := resolve
	t.Cleanup(func() { resolve = previous })

	var left time.Duration
	names, failure := []string{"dns.google.", "other.example."}, error(nil)
	resolve = func(ctx context.Context, addr string) ([]string, error) {
		if addr != "8.8.8.8" {
			t.Errorf("asked for %q", addr)
		}
		if deadline, ok := ctx.Deadline(); ok {
			left = time.Until(deadline)
		}
		return names, failure
	}

	got, err := LookupAddr(t.Context(), netip.MustParseAddr("8.8.8.8"))
	if err != nil || got != "dns.google" {
		t.Errorf("got %q, %v, want the first name without its dot", got, err)
	}
	if left <= time.Second || left > 2*time.Second {
		t.Errorf("got %s until the deadline, want about 2 seconds", left)
	}

	names, failure = nil, errors.New("timeout")
	if got, err := LookupAddr(t.Context(), netip.MustParseAddr("8.8.8.8")); got != "" || !errors.Is(err, failure) {
		t.Errorf("got %q, %v, want the error of the resolver", got, err)
	}
}
