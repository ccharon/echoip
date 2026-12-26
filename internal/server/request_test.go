package server

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestIPFromRequest(t *testing.T) {
	tests := []struct {
		remoteAddr     string
		headerKey      string
		headerValue    string
		trustedHeaders []string
		out            string
	}{
		{"127.0.0.1:9999", "", "", nil, "127.0.0.1"},                                                                // No header given
		{"127.0.0.1:9999", "X-Real-IP", "1.3.3.7", nil, "127.0.0.1"},                                                // Trusted header is empty
		{"127.0.0.1:9999", "X-Real-IP", "1.3.3.7", []string{"X-Foo-Bar"}, "127.0.0.1"},                              // Trusted header does not match
		{"127.0.0.1:9999", "X-Real-IP", "1.3.3.7", []string{"X-Real-IP", "X-Forwarded-For"}, "1.3.3.7"},             // Trusted header matches
		{"127.0.0.1:9999", "X-Forwarded-For", "1.3.3.7", []string{"X-Real-IP", "X-Forwarded-For"}, "1.3.3.7"},       // Second trusted header matches
		{"127.0.0.1:9999", "X-Forwarded-For", "1.3.3.7,4.2.4.2", []string{"X-Forwarded-For"}, "1.3.3.7"},            // X-Forwarded-For with multiple entries (commas separator)
		{"127.0.0.1:9999", "X-Forwarded-For", "1.3.3.7, 4.2.4.2", []string{"X-Forwarded-For"}, "1.3.3.7"},           // X-Forwarded-For with multiple entries (space+comma separator)
		{"127.0.0.1:9999", "X-Forwarded-For", "", []string{"X-Forwarded-For"}, "127.0.0.1"},                         // Empty header
		{"127.0.0.1:9999?ip=1.2.3.4", "", "", nil, "1.2.3.4"},                                                       // passed in "ip" parameter
		{"127.0.0.1:9999?ip=::ffff:1.2.3.4", "", "", nil, "1.2.3.4"},                                                // IPv4 inside IPv6 is unmapped
		{"127.0.0.1:9999?ip=1.2.3.4", "X-Forwarded-For", "1.3.3.7,4.2.4.2", []string{"X-Forwarded-For"}, "1.2.3.4"}, // ip parameter wins over X-Forwarded-For with multiple entries
		{"127.0.0.1:9999?ip=1.2.3.4:53", "", "", nil, "1.2.3.4"},                                                    // port is dropped from the ip parameter
		{"127.0.0.1:9999", "X-Real-IP", "1.2.3.4:53", []string{"X-Real-IP"}, "1.2.3.4"},                             // port is dropped from a trusted header
		{"127.0.0.1:9999", "X-Real-IP", "[2606:4700:4700::1111]:53", []string{"X-Real-IP"}, "2606:4700:4700::1111"}, // bracketed IPv6 with a port
		{"127.0.0.1:9999", "X-Real-IP", "2606:4700:4700::1111", []string{"X-Real-IP"}, "2606:4700:4700::1111"},      // a bare IPv6 address keeps its last group
	}
	for _, tt := range tests {
		u, err := url.Parse("http://" + tt.remoteAddr)
		if err != nil {
			t.Fatal(err)
		}
		r := &http.Request{
			RemoteAddr: u.Host,
			Header:     http.Header{},
			URL:        u,
		}
		r.Header.Add(tt.headerKey, tt.headerValue)
		server := &Server{cfg: Config{IPHeaders: tt.trustedHeaders}}
		addr, e := server.ipFromRequest(r)
		if e != nil {
			t.Fatal(e)
		}
		if want := netip.MustParseAddr(tt.out); addr != want {
			t.Errorf("Expected %s, got %s", want, addr)
		}
	}
}

func TestIPFromRequestRefusesSuppliedPrivate(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		headerValue string
	}{
		{"ip parameter", "?ip=10.0.0.5", ""},
		{"ip parameter, mapped", "?ip=::ffff:192.168.1.1", ""},
		{"ip parameter, loopback", "?ip=127.0.0.1", ""},
		{"trusted header", "", "192.168.1.5"},
		{"trusted header, first entry", "", "172.16.0.1, 1.3.3.7"},
		{"ip parameter with a port", "?ip=10.0.0.5:53", ""},
		{"trusted header with a port", "", "192.168.1.5:53"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse("http://203.0.113.9:9999" + tt.query)
			if err != nil {
				t.Fatal(err)
			}
			r := &http.Request{RemoteAddr: u.Host, Header: http.Header{}, URL: u}
			if tt.headerValue != "" {
				r.Header.Set("X-Forwarded-For", tt.headerValue)
			}

			server := &Server{cfg: Config{IPHeaders: []string{"X-Forwarded-For"}}}
			addr, e := server.ipFromRequest(r)
			if e == nil {
				t.Fatalf("expected an error, got %s", addr)
			}
			if e.problem != notPublicAddress {
				t.Errorf("expected %s, got %s: %v", notPublicAddress.slug, e.problem.slug, e)
			}
		})
	}
}

// A peer on a local network is answered for its own address, which is what
// keeps the service usable behind a LAN and on localhost.
func TestIPFromRequestAllowsPrivatePeer(t *testing.T) {
	for _, peer := range []string{"127.0.0.1:9999", "10.1.2.3:9999", "[fd00::1]:9999"} {
		u, err := url.Parse("http://" + peer)
		if err != nil {
			t.Fatal(err)
		}
		r := &http.Request{RemoteAddr: u.Host, Header: http.Header{}, URL: u}

		addr, e := (&Server{}).ipFromRequest(r)
		if e != nil {
			t.Fatalf("peer %s: %v", peer, e)
		}
		if want := netip.MustParseAddrPort(u.Host).Addr(); addr != want {
			t.Errorf("peer %s: expected %s, got %s", peer, want, addr)
		}
	}
}

func TestIsCLI(t *testing.T) {
	browserUserAgent := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_8_4) " +
		"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/30.0.1599.28 " +
		"Safari/537.36"
	tests := []struct {
		in  string
		out bool
	}{
		{"curl/7.26.0", true},
		{"Wget/1.13.4 (linux-gnu)", true},
		{"Wget", true},
		{"fetch libfetch/2.0", true},
		{"HTTPie/0.9.3", true},
		{"httpie-go/0.6.0", true},
		{"Go 1.1 package http", true},
		{"Go-http-client/1.1", true},
		{"Go-http-client/2.0", true},
		{"ddclient/3.8.3", true},
		{"Mikrotik/6.x Fetch", true},
		{browserUserAgent, false},
	}
	for _, tt := range tests {
		r := &http.Request{Header: http.Header{"User-Agent": []string{tt.in}}}
		if got := isCLI(r); got != tt.out {
			t.Errorf("Expected %t, got %t for %q", tt.out, got, tt.in)
		}
	}
}

func TestPreferredMediaType(t *testing.T) {
	tests := []struct {
		header string
		want   string
	}{
		{"application/json", jsonMediaType},
		{"application/json, text/plain, */*", jsonMediaType},
		{"application/json; charset=utf-8", jsonMediaType},
		{"text/plain", textMediaType},
		{"text/plain, application/json", jsonMediaType},
		{"text/html, application/json;q=0.9", htmlMediaType},
		{"text/html;q=0.5, application/json", jsonMediaType},
		{"text/plain;q=0.9, application/json;q=0.8", textMediaType},
		{"application/json;q=0", ""},
		{"application/json;q=0.0", ""},
		{"application/json;q=0.000", ""},
		{"application/json;q=0.", ""},
		{"application/json;q=0.001", jsonMediaType},
		{"application/json;q=1", jsonMediaType},
		{"application/json;q=1.000", jsonMediaType},
		{"application/json;q=1.001", ""},
		{"application/json;q=0.0000", ""},
		{"application/json;q=-0", ""},
		{"application/json;q=-1", ""},
		{"application/json;q=NaN", ""},
		{"application/json;q=1e-3", ""},
		{"application/json;q=0x1p-2", ""},
		{"application/json;q=high, application/json", jsonMediaType},
		{"application/json;q=0, text/plain;q=0.1", textMediaType},
		{"*/*", ""},
		{"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", htmlMediaType},
		{"", ""},
		{"application/jsonp", ""},
		{"not a media type", ""},
	}

	for _, tt := range tests {
		r := &http.Request{Header: http.Header{"Accept": []string{tt.header}}}
		if got := preferredMediaType(r); got != tt.want {
			t.Errorf("preferredMediaType(%q) = %q, want %q", tt.header, got, tt.want)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	tests := []struct {
		peer    string
		trusted []string
		out     string
	}{
		// Without a list every peer is believed.
		{"203.0.113.9:1234", nil, "1.3.3.7"},
		{"10.0.0.2:1234", []string{"10.0.0.0/8"}, "1.3.3.7"},
		{"10.0.0.2:1234", []string{"10.0.0.2/32"}, "1.3.3.7"},
		{"127.0.0.1:1234", []string{"127.0.0.1/32", "10.0.0.0/8"}, "1.3.3.7"},
		// A peer outside the list keeps its own address.
		{"203.0.113.9:1234", []string{"10.0.0.0/8"}, "203.0.113.9"},
		{"10.1.0.2:1234", []string{"10.0.0.2/32"}, "10.1.0.2"},
		{"[2001:db8::1]:1234", []string{"2001:db8::/32"}, "1.3.3.7"},
		{"[2001:db8::1]:1234", []string{"10.0.0.0/8"}, "2001:db8::1"},
		// A link-local peer comes with its zone, which a network does not have.
		{"[fe80::1%eth0]:1234", []string{"fe80::/10"}, "1.3.3.7"},
		{"[fe80::1%eth0]:1234", []string{"10.0.0.0/8"}, "fe80::1%eth0"},
	}

	for _, tt := range tests {
		var trusted []netip.Prefix
		for _, p := range tt.trusted {
			trusted = append(trusted, netip.MustParsePrefix(p))
		}

		server := &Server{cfg: Config{IPHeaders: []string{"X-Real-IP"}, TrustedProxies: trusted}}
		r := &http.Request{
			RemoteAddr: tt.peer,
			Header:     http.Header{"X-Real-Ip": []string{"1.3.3.7"}},
			URL:        &url.URL{Path: "/"},
		}

		addr, e := server.ipFromRequest(r)
		if e != nil {
			t.Fatal(e)
		}
		if want := netip.MustParseAddr(tt.out); addr != want {
			t.Errorf("peer %s with %v: expected %s, got %s", tt.peer, tt.trusted, want, addr)
		}
	}
}

// With TrustedProxies, X-Forwarded-For is read from the right and the first
// entry outside them wins, so a client cannot prepend an address of its own.
func TestForwardedForWithTrustedProxies(t *testing.T) {
	trusted := []string{"10.0.0.0/8", "2001:db8::/32"}
	tests := []struct {
		name    string
		peer    string
		trusted []string
		headers []string
		lines   []string
		out     string
	}{
		{"spoofed leftmost entry", "10.0.0.2:1234", trusted, nil, []string{"8.8.8.8, 1.3.3.7"}, "1.3.3.7"},
		{"all proxies trusted", "10.0.0.2:1234", trusted, nil, []string{"8.8.8.8, 1.3.3.7, 10.0.0.5, 10.0.0.9"}, "1.3.3.7"},
		{"inner proxy not trusted", "10.0.0.2:1234", trusted, nil, []string{"1.3.3.7, 9.9.9.9, 10.0.0.9"}, "9.9.9.9"},
		{"several header lines", "10.0.0.2:1234", trusted, nil, []string{"8.8.8.8", "1.3.3.7", "10.0.0.9"}, "1.3.3.7"},
		{"several lines, client in the first", "10.0.0.2:1234", trusted, nil, []string{"1.3.3.7", "10.0.0.9, 10.0.0.5"}, "1.3.3.7"},
		{"entry with a port", "10.0.0.2:1234", trusted, nil, []string{"8.8.8.8, 1.3.3.7:4711, 10.0.0.9:80"}, "1.3.3.7"},
		{"IPv6 entries", "[2001:db8::1]:1234", trusted, nil, []string{"8.8.8.8, 2606:4700:4700::1111, [2001:db8::5]:443"}, "2606:4700:4700::1111"},
		{"entry with a zone", "10.0.0.2:1234", []string{"10.0.0.0/8", "fe80::/10"}, nil, []string{"8.8.8.8, 1.3.3.7, fe80::9%eth0"}, "1.3.3.7"},
		{"IPv4-mapped entries", "10.0.0.2:1234", trusted, nil, []string{"8.8.8.8, ::ffff:1.3.3.7, ::ffff:10.0.0.9"}, "1.3.3.7"},
		{"all entries trusted fall back to the peer", "10.0.0.2:1234", trusted, nil, []string{"10.0.0.5, 10.0.0.9"}, "10.0.0.2"},
		{"all entries trusted fall back to the next header", "10.0.0.2:1234", trusted, []string{"X-Forwarded-For", "X-Real-IP"}, []string{"10.0.0.5, 10.0.0.9"}, "4.2.4.2"},
		{"blank header falls back to the peer", "10.0.0.2:1234", trusted, nil, []string{" "}, "10.0.0.2"},
		{"untrusted peer ignores the header", "203.0.113.9:1234", trusted, nil, []string{"8.8.8.8, 1.3.3.7"}, "203.0.113.9"},
		{"without a list the first entry is used", "10.0.0.2:1234", nil, nil, []string{"8.8.8.8, 1.3.3.7"}, "8.8.8.8"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := &Server{cfg: Config{IPHeaders: tt.headers, TrustedProxies: prefixes(tt.trusted)}}
			if tt.headers == nil {
				server.cfg.IPHeaders = []string{"X-Forwarded-For"}
			}
			r := &http.Request{
				RemoteAddr: tt.peer,
				Header:     http.Header{"X-Forwarded-For": tt.lines, "X-Real-Ip": {"4.2.4.2"}},
				URL:        &url.URL{Path: "/"},
			}

			addr, e := server.ipFromRequest(r)
			if e != nil {
				t.Fatal(e)
			}
			if want := netip.MustParseAddr(tt.out); addr != want {
				t.Errorf("expected %s, got %s", want, addr)
			}
		})
	}
}

// An entry that is no address stops the walk, so the request is refused rather
// than answered for whatever the client put further left.
func TestForwardedForRefusesInvalidEntry(t *testing.T) {
	tests := []struct {
		chain  string
		client string
	}{
		{"8.8.8.8, garbage, 10.0.0.9", "garbage"},
		{"8.8.8.8, 1.3.3.7 junk, 10.0.0.9", "1.3.3.7 junk"},
		{"8.8.8.8, , 10.0.0.9", "8.8.8.8, , 10.0.0.9"},
		{"8.8.8.8,", "8.8.8.8,"},
	}

	for _, tt := range tests {
		server := &Server{cfg: Config{IPHeaders: []string{"X-Forwarded-For"}, TrustedProxies: prefixes([]string{"10.0.0.0/8"})}}
		r := &http.Request{
			RemoteAddr: "10.0.0.2:1234",
			Header:     http.Header{"X-Forwarded-For": {tt.chain}},
			URL:        &url.URL{Path: "/"},
		}

		addr, e := server.ipFromRequest(r)
		if e == nil {
			t.Fatalf("%q: expected an error, got %s", tt.chain, addr)
		}
		if e.problem != invalidAddress {
			t.Errorf("%q: expected %s, got %s", tt.chain, invalidAddress.slug, e.problem.slug)
		}
		// logRefused reports the value the request was refused for.
		if got := server.forwarded(r, netip.MustParseAddr("10.0.0.2")); got != tt.client {
			t.Errorf("%q: forwarded returned %q, expected %q", tt.chain, got, tt.client)
		}
	}
}

func prefixes(ss []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// A value that is no address is told apart from an address that is not public,
// and the value is quoted so a newline in it stays visible.
func TestIPFromRequestRefusesInvalid(t *testing.T) {
	// net/url drops a pair with a semicolon, which must not fall back to the
	// caller's own address.
	for _, v := range []string{"foo", "1.2.3", "10.0.0.1%0aforged", "8.8.8.8;x"} {
		u, err := url.Parse("http://203.0.113.9:9999?ip=" + v)
		if err != nil {
			t.Fatal(err)
		}
		r := &http.Request{RemoteAddr: u.Host, Header: http.Header{}, URL: u}

		_, e := (&Server{}).ipFromRequest(r)
		if e == nil {
			t.Fatalf("%s: expected an error", v)
		}
		if e.problem != invalidAddress {
			t.Errorf("%s: expected %s, got %s", v, invalidAddress.slug, e.problem.slug)
		}
		if strings.Contains(e.detail, "\n") {
			t.Errorf("%s: detail carries a raw newline: %q", v, e.detail)
		}
	}
}

// A pair that net/url refuses elsewhere in the query leaves a valid ip alone,
// and one that may be ip is refused rather than skipped.
func TestIPParam(t *testing.T) {
	tooMany := strings.Repeat("&", 10000)
	tests := []struct {
		query string
		want  string
		ok    bool
	}{
		{"ip=8.8.8.8", "8.8.8.8", true},
		{"%69p=8.8.8.8", "8.8.8.8", true},
		{"ip=1.1.1.1&ip=2.2.2.2", "1.1.1.1", true},
		{"ip=8.8.8.8&a;b", "8.8.8.8", true},
		{"a;b&ip=8.8.8.8", "8.8.8.8", true},
		{"ip=8.8.8.8&%zz=1", "8.8.8.8", true},
		{"a;b&%69p=8%2E8.8.8", "8.8.8.8", true},
		{"ip=8.8.8.8;x", "", false},
		{"%69p=8.8.8.8;x", "", false},
		{"x=1;ip=8.8.8.8", "", false},
		{"ip=8.8.8.8%zz", "", false},
		{"ip;x", "", false},
		{"ip=8.8.8.8;x&ip=1.1.1.1", "", false},
		{"2001:4860:4860::8888%;ip", "", false},
		// The first ip decides, as with net/url.
		{"ip=1.1.1.1&ip=8.8.8.8;x", "1.1.1.1", true},
		// Over the limit net/url reads nothing, and the pairs are read here.
		{"ip=8.8.8.8" + tooMany, "8.8.8.8", true},
		{tooMany + "ip=8.8.8.8;x", "", false},
		{"a;b", "", true},
		{"zip=8.8.8.8;x", "", true},
		{"ip", "", true},
		{"ip=", "", true},
		{"ip=&ip=8.8.8.8", "", true},
		{"", "", true},
	}
	for _, tt := range tests {
		got, ok := ipParam(tt.query)
		if got != tt.want || ok != tt.ok {
			t.Errorf("ipParam(%.40q) = %q, %t, want %q, %t", tt.query, got, ok, tt.want, tt.ok)
		}
	}
}

// Both details stay one bounded line, whatever the caller put into the value.
func TestSuppliedAddrDetailIsBounded(t *testing.T) {
	tests := []struct {
		v       string
		problem problem
	}{
		{"::%\n8.8.8.8\n", notPublicAddress},
		{"fe80::1%" + strings.Repeat("a", 3000), notPublicAddress},
		{strings.Repeat("\xff", 200), invalidAddress},
	}

	for _, tt := range tests {
		_, e := suppliedAddr(tt.v)
		if e == nil || e.problem != tt.problem {
			t.Fatalf("%q: expected %s, got %v", tt.v, tt.problem.slug, e)
		}
		if strings.Contains(e.detail, "\n") {
			t.Errorf("%q: detail spans lines: %q", tt.v, e.detail)
		}
		if len(e.detail) > maxValueLen+64 {
			t.Errorf("%q: detail is %d bytes", tt.v, len(e.detail))
		}
	}

	if _, e := suppliedAddr("fe80::1%eth0"); e.detail != "fe80::1 is not a public address and is not looked up." {
		t.Errorf("expected the address without its zone, got %q", e.detail)
	}
}

// ipParam agrees with net/url on every query it reads, and never answers for
// the caller's own address while a pair in the query may be ip.
func FuzzIPParam(f *testing.F) {
	for _, seed := range []string{"ip=8.8.8.8", "ip=8.8.8.8;x", "%69p=1.1.1.1", "x=1;ip=2.2.2.2", "ip=%zz", "a;b&ip=::1", "ip=&ip=1.1.1.1"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, query string) {
		v, ok := ipParam(query)
		parsed, err := url.ParseQuery(query)
		if err == nil {
			if !ok || v != parsed.Get("ip") {
				t.Fatalf("ipParam(%q) = %q, %t, net/url reads %q", query, v, ok, parsed.Get("ip"))
			}
			return
		}
		if !ok || v != "" {
			return
		}
		// Nothing was found, so up to the first ip that net/url takes, no pair
		// may be ip in any reading.
		for pair := range strings.SplitSeq(query, "&") {
			readable := !strings.Contains(pair, ";")
			key, value, _ := strings.Cut(pair, "=")
			if _, err := url.QueryUnescape(value); err != nil {
				readable = false
			}
			if unescaped, err := url.QueryUnescape(key); err != nil {
				readable = false
			} else if readable && unescaped == "ip" {
				return
			}
			for part := range strings.SplitSeq(pair, ";") {
				key, _, _ := strings.Cut(part, "=")
				if unescaped, err := url.QueryUnescape(key); err == nil && unescaped == "ip" && !readable {
					t.Fatalf("ipParam(%q) found nothing, but %q may be ip", query, pair)
				}
			}
		}
	})
}

func TestPreferredMediaTypeAcrossLines(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Add("Accept", "text/html;q=0.5")
	r.Header.Add("Accept", "application/json")
	if got := preferredMediaType(r); got != jsonMediaType {
		t.Errorf("got %q, want %q", got, jsonMediaType)
	}
}
