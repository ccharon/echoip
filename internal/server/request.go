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
// weights highest, or nothing when it names none of them with a weight above
// zero. A wildcard does not count, so a client that takes anything falls
// through to the User-Agent.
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

// ipParam returns the ip query parameter, the first one as net/url would
// read it. ok is false when the first pair that may be ip cannot be read, such
// as one with a semicolon or a broken escape: net/url drops it, and the caller
// would get their own address for a typo. When net/url refuses the whole
// query, for instance over its limit of parameters, the pairs are read here.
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

// mentionsIP reports whether a part of the pair has the key ip, also with
// the semicolon read as the separator it used to be.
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
// sent, or nothing when the peer is not trusted or set none of IPHeaders.
// X-Forwarded-For lists every hop: without TrustedProxies its first entry is
// taken, which is only the client behind a proxy that overwrites the header;
// with them, see lastUntrusted.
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

// lastUntrusted reads X-Forwarded-For from the right, where each proxy appends
// the address it was connected from, and returns the first entry that is not a
// trusted proxy: the address the outermost trusted proxy saw. Everything left
// of it was sent by the client. Proxies join repeated lines in order, so all
// lines count. An entry that is no address stops the walk and is returned, so
// it is refused rather than skipped towards a value the client chose; an empty
// entry has nothing to return, so the whole chain stands in for it. Nothing is
// returned when every entry is a trusted proxy or the header is blank.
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
// TrustedProxies every peer is believed, which is what a service behind a
// proxy that always sets the header needs.
func (s *Server) trusts(peer netip.Addr) bool {
	return len(s.cfg.TrustedProxies) == 0 || s.isTrustedProxy(peer)
}

// isTrustedProxy reports whether addr lies in TrustedProxies. A link-local peer
// carries the zone it connected through, and a prefix, which has none, contains
// no address with a zone.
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

// suppliedAddr reads an address the caller chose, from ?ip= or from a trusted
// header. Only a public address is accepted, so a caller cannot aim a lookup at
// the network the service runs in. The peer address is exempt, see ipFromRequest.
// The rejected value is quoted before it is bounded, because quoting lengthens
// it. The zone is left out, since the caller chose it and it cannot be public.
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

// parseAddr reads an address with or without a port, because a proxy may put
// the port into the header it sets. The bare form is tried first, so an
// unbracketed IPv6 address does not lose its last group to a supposed port.
func parseAddr(s string) (netip.Addr, bool) {
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap(), true
	}
	if addrPort, err := netip.ParseAddrPort(s); err == nil {
		return addrPort.Addr().Unmap(), true
	}
	return netip.Addr{}, false
}

// firstForwardedFor takes the leftmost entry, which is what the client sent
// unless the proxy overwrites the header. It serves only without
// TrustedProxies, where nothing tells a proxy's entry from the client's.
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
