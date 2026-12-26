package server

import (
	"fmt"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ccharon/echoip/internal/iputil"
	"github.com/ccharon/echoip/internal/useragent"
)

// cliProducts get the plain text response on /.
var cliProducts = map[string]bool{
	"curl":           true,
	"HTTPie":         true,
	"httpie-go":      true,
	"Wget":           true,
	"fetch libfetch": true,
	"Go":             true,
	"Go-http-client": true,
	"ddclient":       true,
	"Mikrotik":       true,
	"xh":             true,
}

func isCLI(r *http.Request) bool {
	return cliProducts[useragent.Parse(r.UserAgent()).Product]
}

// format is what a route answers in, successes and failures alike.
type format int

const (
	negotiated format = iota
	textFormat
	jsonFormat
	htmlFormat
)

// negotiateFormat picks the answer on / and for a path no route serves. An
// explicit choice of JSON or text wins, then a CLI client gets text and
// everything else the page.
func negotiateFormat(r *http.Request) format {
	switch preferredMediaType(r) {
	case jsonMediaType:
		return jsonFormat
	case textMediaType:
		return textFormat
	}
	if isCLI(r) {
		return textFormat
	}
	return htmlFormat
}

// negotiable are the media types the service answers with, in the order that
// breaks a tie between equal weights.
var negotiable = []string{jsonMediaType, textMediaType, htmlMediaType}

// preferredMediaType returns the type from negotiable that the Accept header
// weights highest, or nothing when none has a weight above zero. Wildcards do
// not count, so the User-Agent decides for a client that takes anything.
func preferredMediaType(r *http.Request) string {
	weights := make(map[string]float64)
	for entry := range strings.SplitSeq(strings.Join(r.Header.Values("Accept"), ","), ",") {
		parsed, params, err := mime.ParseMediaType(entry)
		if err != nil || !slices.Contains(negotiable, parsed) {
			continue
		}
		if _, seen := weights[parsed]; seen {
			continue
		}
		if w, ok := weight(params); ok {
			weights[parsed] = w
		}
	}

	best, bestWeight := "", 0.0
	for _, mediaType := range negotiable {
		if w := weights[mediaType]; w > bestWeight {
			best, bestWeight = mediaType, w
		}
	}
	return best
}

// weight reads the q parameter of an Accept entry, 1 when it is absent. A
// malformed weight is not ok, and the entry is ignored like a malformed type.
func weight(params map[string]string) (float64, bool) {
	q, ok := params["q"]
	if !ok {
		return 1, true
	}
	if !qvalue.MatchString(q) {
		return 0, false
	}
	w, err := strconv.ParseFloat(q, 64)
	return w, err == nil
}

// qvalue is the weight grammar of RFC 9110 section 12.4.2: 0 to 1 with at
// most three decimals.
var qvalue = regexp.MustCompile(`^(?:0(?:\.[0-9]{0,3})?|1(?:\.0{0,3})?)$`)

// ipFromRequest returns the address to report, unmapped so that an IPv4
// address has one representation.
func (s *Server) ipFromRequest(r *http.Request) (netip.Addr, *appError) {
	peer, peerErr := peerAddr(r)

	v, ok := ipParam(r.URL.RawQuery)
	if !ok {
		return netip.Addr{}, newError(invalidAddress, "The ip parameter could not be read.")
	}
	if v != "" {
		return suppliedAddr(v)
	}

	if v := s.forwarded(r, peer); v != "" {
		return suppliedAddr(v)
	}

	if peerErr != nil {
		return netip.Addr{}, internal(peerErr)
	}
	return peer, nil
}

// ipParam returns the first ip query parameter. ok is false when a pair before
// it that may be ip cannot be read, so a typo does not return the caller's own
// address. The pairs are read here when net/url refuses the whole query.
func ipParam(rawQuery string) (v string, ok bool) {
	query, err := url.ParseQuery(rawQuery)
	if err == nil {
		return query.Get("ip"), true
	}
	for pair := range strings.SplitSeq(rawQuery, "&") {
		if !readable(pair) {
			if mentionsIP(pair) {
				return "", false
			}
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		if key, _ = url.QueryUnescape(key); key == "ip" {
			value, _ = url.QueryUnescape(value)
			return value, true
		}
	}
	return "", true
}

// readable reports whether net/url takes the pair: no semicolon and valid
// escapes on both sides of the equals sign.
func readable(pair string) bool {
	if strings.Contains(pair, ";") {
		return false
	}
	key, value, _ := strings.Cut(pair, "=")
	_, keyErr := url.QueryUnescape(key)
	_, valueErr := url.QueryUnescape(value)
	return keyErr == nil && valueErr == nil
}

// mentionsIP reports whether a part of the pair has the key ip, also when a
// semicolon separates the parts.
func mentionsIP(pair string) bool {
	for part := range strings.SplitSeq(pair, ";") {
		key, _, _ := strings.Cut(part, "=")
		if unescaped, err := url.QueryUnescape(key); err == nil {
			key = unescaped
		}
		if key == "ip" {
			return true
		}
	}
	return false
}

// forwarded returns the client address a trusted peer reported, as it was
// sent, or nothing. Without TrustedProxies the first entry of X-Forwarded-For
// counts, which is only the client behind a proxy that overwrites the header.
func (s *Server) forwarded(r *http.Request, peer netip.Addr) string {
	if !s.trusts(peer) {
		return ""
	}
	for _, header := range s.cfg.IPHeaders {
		var value string
		switch {
		case http.CanonicalHeaderKey(header) != "X-Forwarded-For":
			value = r.Header.Get(header)
		case len(s.cfg.TrustedProxies) == 0:
			value = firstForwardedFor(r.Header.Get(header))
		default:
			value = s.lastUntrusted(r.Header.Values(header))
		}
		if value != "" {
			return value
		}
	}
	return ""
}

// lastUntrusted returns the first entry of X-Forwarded-For from the right that
// is not a trusted proxy. The client sent everything left of it. An invalid
// entry is returned to be refused, an empty one returns the whole chain.
func (s *Server) lastUntrusted(lines []string) string {
	chain := strings.Join(lines, ",")
	if strings.TrimSpace(chain) == "" {
		return ""
	}
	for _, entry := range slices.Backward(strings.Split(chain, ",")) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return chain
		}
		if addr, ok := parseAddr(entry); !ok || !s.isTrustedProxy(addr) {
			return entry
		}
	}
	return ""
}

// trusts reports whether the headers of this peer may be believed. Without
// TrustedProxies every peer is believed.
func (s *Server) trusts(peer netip.Addr) bool {
	return len(s.cfg.TrustedProxies) == 0 || s.isTrustedProxy(peer)
}

// isTrustedProxy reports whether addr lies in TrustedProxies. The zone is
// dropped, because a prefix contains no address with one.
func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	addr = addr.WithZone("")
	for _, prefix := range s.cfg.TrustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func peerAddr(r *http.Request) (netip.Addr, error) {
	addrPort, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	return addrPort.Addr().Unmap(), nil
}

// suppliedAddr reads an address from ?ip= or a trusted header. Only a public
// one is accepted, so a caller cannot aim a lookup at the internal network.
// The value is quoted before it is bounded, because quoting lengthens it.
func suppliedAddr(v string) (netip.Addr, *appError) {
	addr, ok := parseAddr(v)
	if !ok {
		return netip.Addr{}, newError(invalidAddress, clip(strconv.Quote(v))+" is not an IP address.")
	}
	if !iputil.Public(addr) {
		return netip.Addr{}, newError(notPublicAddress, fmt.Sprintf("%s is not a public address and is not looked up.", addr.WithZone("")))
	}
	return addr, nil
}

// parseAddr reads an address with or without a port. The bare form is tried
// first, so an unbracketed IPv6 address does not lose its last group to a
// supposed port.
func parseAddr(s string) (netip.Addr, bool) {
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap(), true
	}
	if addrPort, err := netip.ParseAddrPort(s); err == nil {
		return addrPort.Addr().Unmap(), true
	}
	return netip.Addr{}, false
}

// firstForwardedFor takes the leftmost entry, which the client sent unless the
// proxy overwrites the header.
func firstForwardedFor(v string) string {
	v, _, _ = strings.Cut(v, ",")
	return strings.TrimSpace(v)
}

func userAgentFromRequest(r *http.Request) *useragent.UserAgent {
	raw := r.UserAgent()
	if raw == "" {
		return nil
	}
	parsed := useragent.Parse(raw)
	return &parsed
}
