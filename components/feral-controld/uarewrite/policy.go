// Package uarewrite decides which kiosk requests must have their outgoing
// User-Agent replaced before they leave the device.
//
// Why this exists: some artwork origins sit behind a bot-mitigation layer
// that challenges any request presenting a BROWSER User-Agent. The
// challenge is an HTML page, not the artwork, and it is served with
// `Cross-Origin-Resource-Policy: same-origin`, so Chromium rejects it
// outright (`ERR_BLOCKED_BY_RESPONSE.NotSameOrigin`) before ff-player ever
// sees bytes. A challenge can only be solved by executing its JavaScript in
// a top-level document; an <img>/fetch() subresource has nowhere to run it,
// so the kiosk can never obtain the clearance cookie and the item fails
// forever, retrying on every playlist tick. Measured on `ipfs.io`
// (feral-file/ffos-user#296): identical request, browser UA -> 403 with
// `cf-mitigated: challenge`, any non-browser UA -> 200 with the image.
//
// The rewrite is deliberately NOT applied to every request. Some origins do
// the opposite of ipfs.io and reject UNRECOGNIZED agents, so a blanket
// rewrite would trade this bug for a harder one: artworks that render today
// would start failing, and the cause would be invisible. Scope is therefore
// an explicit, operator-editable host list — new hostile gateways are a
// config edit, not a release.
//
// A second rule rides the same host list. In September 2026 the same two
// gateways finished retiring: `ipfs.io` and `dweb.link` now answer a native
// fetch with 429 and the body "This IPFS gateway is switching to a service
// worker gateway only", and a browser User-Agent with 403 — content is only
// reachable through their in-browser service-worker page, which an <img>,
// <video>, or iframe navigation can never run. No header can fix that, so
// for a matching host whose path is a content-addressed `/ipfs/<cid>...` the
// policy instead hands Chromium a REPLACEMENT URL on a working gateway (see
// RewriteURL and DefaultGateways). The DP-1 item source stays
// byte-for-byte what the app sent: `Fetch.continueRequest`'s `url`
// override is invisible to the page, so ff-player, the offline-cache
// identity (`sha256(item.source)`), and every log still see the original
// URL. Slash runs and repeated `ipfs` segments
// before the CID (`/ipfs//<cid>`, `/ipfs/ipfs/<cid>`: common tokenURI
// mistakes the gateways redirect or refuse) are collapsed first, so those
// are rewritten too (contentpath.IPFS, the parser the media-health probe
// shares). Anything on a matching host that is NOT a CID path keeps the
// User-Agent rule above.
//
// This package is intentionally pure: it holds no CDP connection, performs
// no I/O, and knows nothing about how interception is armed. That keeps the
// policy independently testable and lets whichever component owns kiosk
// `Fetch` interception consume it without inheriting a dependency on this
// one's transport.
package uarewrite

import (
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// DefaultUserAgent is the token sent in place of Chromium's own.
//
// It does NOT impersonate another browser, and must not be "fixed" into one.
// Two reasons: impersonation is what the mitigation layer is looking for, so
// a fake browser UA is the one value guaranteed to be challenged again; and
// an honest token keeps the device identifiable in origin logs, which is the
// behavior an operator would expect from a device fetching art on their
// behalf. Verified sufficient on device: `feral-player/2.0` returned 200
// where the Chromium UA returned 403.
const DefaultUserAgent = "feral-player/2.0"

// DefaultHosts are the origins known to challenge browser User-Agents.
//
// Both are IPFS gateways fronted by the same mitigation provider and both
// were observed returning 403 + `cf-mitigated: challenge` to a browser UA on
// 2026-08-19. This list is a STARTING POINT, not a closed set: it is
// overridable from config precisely because the next hostile gateway must
// not require a daemon release. Keep entries bare hosts — no scheme, no
// port, no path.
var DefaultHosts = []string{
	"ipfs.io",
	"dweb.link",
}

// DefaultGateways are the gateways a content-addressed request is sent to,
// in order. The first is where `/ipfs/<cid>` requests bound for a retired
// host are sent (RewriteURL); the native player tries the rest, in order,
// when a gateway refuses a work's document or media (feral-file#3661), so
// one gateway that blocks the device no longer blanks every IPFS work.
//
// The order is a trade-off measured on 2026-12-16, not a ranking of
// gateways:
//
//   - ipfs.feralfile.com is first. It is Feral File's own node with
//     `Gateway.NoFetch=true`: it serves only what Feral File pinned
//     (feral-file#3500) and answers anything else with a fast 404, which the
//     player takes as "try the next gateway". What it does serve it serves
//     without a Content-Security-Policy, so a pinned fxhash edition starts.
//   - ipfs.filebase.io fetches from the network and served every image and
//     HTML probe, but it sends `Content-Security-Policy: default-src 'self'`.
//     That blocks the inline `<script id="fxhash-snippet">` bootstrap of an
//     fxhash edition (and any other inline script a web work carries). The
//     player detects the blocked fxhash bootstrap and moves on to the next
//     gateway; a web work whose inline script is blocked in other ways is not
//     detected. It is therefore second: the first gateway that reaches
//     unpinned content, safe for images and video, a last resort for
//     documents.
//   - gateway.pinata.cloud serves images and refuses HTML documents (403).
//
// ipfs.raribleuserdata.com was the single replacement until Rarible's
// Cloudflare began answering every device request with 403 (feral-file
// #3661); it must not come back without a fresh measurement from a device.
// ipfs.io, dweb.link and w3s.link are retired or redirect to them. An
// operator edit (gatewayUserAgent.gateways in controld.json) replaces this
// list without a release.
// MaxGateways is how many gateways a policy keeps: the player's
// connectivity.set refuses a longer `sources.gateways` list outright
// (feral-display protocol schema), which would cut routing off entirely.
const MaxGateways = 16

var DefaultGateways = []string{
	"https://ipfs.feralfile.com",
	"https://ipfs.filebase.io",
	"https://gateway.pinata.cloud",
}

// Policy answers "does this URL need its User-Agent replaced, and with
// what". It is immutable after construction and safe for concurrent use;
// callers on the CDP request path hold no lock.
type Policy struct {
	// hosts is the lower-cased match set. Membership is exact on the
	// URL's hostname — see Matches for why subdomains are excluded.
	hosts map[string]struct{}
	// userAgent is the replacement token. Never empty for a Policy
	// returned by New.
	userAgent string
	// gateways are the ordered gateways for content-addressed requests,
	// each reduced to scheme and host. RewriteURL sends CID paths to the
	// first; the player falls back through the rest. Empty means the URL
	// rule is OFF and every matching request takes the header rule; New
	// never produces that, only NewFromOperatorHosts's last-resort salvage
	// does (see there).
	gateways []*url.URL
}

// New builds a Policy from an operator-supplied host list and User-Agent.
//
// Empty hosts / userAgent fall back to the package defaults rather than
// producing a Policy that silently matches nothing: a half-configured block
// that disables the fix without saying so is the failure mode this
// package's whole reason for existing makes expensive to diagnose. To turn
// the behavior OFF, callers must not construct a Policy at all (config's
// Enabled flag), which is a decision visible at the wiring site.
//
// Entries are normalized: surrounding space trimmed, lower-cased, and an
// accidental scheme or port stripped, since "https://ipfs.io" and
// "ipfs.io:443" are the shapes an operator most plausibly writes by hand and
// silently ignoring them would look identical to the bug being fixed. An
// entry that still cannot yield a bare host after normalization is a
// configuration error and is reported, not dropped — see the returned error.
//
// gateways are where CID paths go (see RewriteURL and DefaultGateways); an
// empty list uses DefaultGateways. Each entry must parse as an http(s) URL
// whose host passes the same literal-host check as hosts, and no entry's
// host may be in hosts: a listed host is by definition one that does not
// serve content, so redirecting dweb.link's CIDs onto ipfs.io would restore
// the black artwork this rule exists to fix. New reports either as an error
// (the strict contract); the operator path salvages it instead — see
// NewFromOperatorHosts for why a construction error is the wrong outcome
// for a hand-edited value. Duplicate gateways are kept once, first place.
func New(hosts []string, userAgent string, gateways []string) (*Policy, error) {
	set, ua, err := hostSet(hosts, userAgent)
	if err != nil {
		return nil, err
	}
	if len(gateways) == 0 {
		gateways = DefaultGateways
	}
	var routes []*url.URL
	for _, raw := range gateways {
		gateway, err := usableGateway(raw, set)
		if err != nil {
			return nil, fmt.Errorf("uarewrite: invalid gateway %q: %w", raw, err)
		}
		routes = appendGateway(routes, gateway)
	}
	if len(routes) > MaxGateways {
		return nil, fmt.Errorf("uarewrite: %d gateways, at most %d", len(routes), MaxGateways)
	}
	return &Policy{hosts: set, userAgent: ua, gateways: routes}, nil
}

// hostSet normalizes a host list (empty uses DefaultHosts) and a User-Agent
// (empty uses DefaultUserAgent), failing on the first unusable host.
func hostSet(hosts []string, userAgent string) (map[string]struct{}, string, error) {
	if len(hosts) == 0 {
		hosts = DefaultHosts
	}
	ua := strings.TrimSpace(userAgent)
	if ua == "" {
		ua = DefaultUserAgent
	}
	set := make(map[string]struct{}, len(hosts))
	for _, raw := range hosts {
		host, err := normalizeHost(raw)
		if err != nil {
			return nil, "", fmt.Errorf("uarewrite: invalid host %q: %w", raw, err)
		}
		set[host] = struct{}{}
	}
	if len(set) == 0 {
		return nil, "", fmt.Errorf("uarewrite: host list resolved to no usable entries")
	}
	return set, ua, nil
}

// usableGateway normalizes one gateway and refuses one whose host is a
// listed (retired) host.
func usableGateway(raw string, listed map[string]struct{}) (*url.URL, error) {
	gateway, err := normalizeGateway(raw)
	if err != nil {
		return nil, err
	}
	if _, retired := listed[strings.ToLower(gateway.Hostname())]; retired {
		return nil, fmt.Errorf("is itself a listed host")
	}
	return gateway, nil
}

func appendGateway(routes []*url.URL, gateway *url.URL) []*url.URL {
	for _, have := range routes {
		if *have == *gateway {
			return routes
		}
	}
	return append(routes, gateway)
}

// NewFromOperatorHosts builds a Policy from a HAND-EDITED host list,
// salvaging the usable entries instead of failing the whole list on the
// first bad one. It returns the rejected entries so the caller can name them
// in a log; an empty result is not an error.
//
// This exists because New's all-or-nothing contract is wrong for the one
// input the design expects operators to edit. The config block's whole
// premise is that the next hostile gateway is a config edit, not a release,
// and validateLiteralHost's own doc names "*.ipfs.io" as the likely
// real-world spelling of that edit going wrong. Under New, appending one
// such entry to a working list took ipfs.io and dweb.link down with it —
// re-opening #296 on a headless device, with the cause visible only in a
// daemon log. Meanwhile an UNREADABLE config block falls back to the
// built-in defaults and keeps working (see config.GatewayUserAgentTuning).
// One operator error class must not have two opposite outcomes, and the
// more likely spelling must not take the worse path.
//
// Entries that survive are honored exactly as written: an operator who
// deliberately narrowed the scope keeps their narrowing. Only when NOTHING
// survives does this land on DefaultHosts, which is precisely where the
// unreadable-block path lands. Keep New strict — it is the pure contract the
// policy tests pin, and the tolerance belongs here where "what a host is" is
// already decided, not scattered across the wiring.
//
// The gateway list gets the same tolerance for the same reason: a mistyped
// gateway, or one that names a listed (retired) host, must not switch the
// CID rewrite off with only a log line to say why. Each unusable entry is
// reported in the rejected list, spelled "gateways=<raw>", and the rest of
// the list applies, up to MaxGateways (the rest are reported too); when
// none survives, DefaultGateways applies, less any that are listed hosts.
// If every default is a listed host too, there is no gateway left to send
// CIDs to, so the URL rule is turned off for this
// policy and that is reported the same way — the header rule keeps working
// for every listed host, which is exactly what that config asked for before
// the URL rule was born.
func NewFromOperatorHosts(hosts []string, userAgent string, gateways []string) (*Policy, []string, error) {
	kept := make([]string, 0, len(hosts))
	var rejected []string
	for _, raw := range hosts {
		if _, err := normalizeHost(raw); err != nil {
			rejected = append(rejected, raw)
			continue
		}
		kept = append(kept, raw)
	}
	// hostSet maps an empty list to DefaultHosts, so the all-rejected case
	// needs no special handling here. An error now means the BUILT-IN host
	// list is unusable, which is a programming error, not operator input.
	set, ua, err := hostSet(kept, userAgent)
	if err != nil {
		return nil, rejected, err
	}
	var routes []*url.URL
	for _, raw := range gateways {
		gateway, gerr := usableGateway(raw, set)
		if gerr != nil {
			rejected = append(rejected, "gateways="+raw)
			continue
		}
		if kept := appendGateway(routes, gateway); len(kept) > MaxGateways {
			rejected = append(rejected, "gateways="+raw+" (over the limit of "+strconv.Itoa(MaxGateways)+")")
		} else {
			routes = kept
		}
	}
	if len(routes) == 0 {
		for _, raw := range DefaultGateways {
			if gateway, gerr := usableGateway(raw, set); gerr == nil {
				routes = appendGateway(routes, gateway)
			}
		}
	}
	if len(routes) == 0 {
		rejected = append(rejected, "gateways="+strings.Join(DefaultGateways, ",")+" (listed hosts; CID redirect off)")
	}
	return &Policy{hosts: set, userAgent: ua, gateways: routes}, rejected, nil
}

// UserAgent is the replacement token to send for a matching request.
func (p *Policy) UserAgent() string { return p.userAgent }

// Hosts returns the normalized match set, sorted for stable logging and
// test assertions. Callers must treat it as read-only.
func (p *Policy) Hosts() []string {
	out := make([]string, 0, len(p.hosts))
	for h := range p.hosts {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// Gateways are the gateways for content-addressed requests, in order, as
// "scheme://host": the first is RewriteURL's target, the rest are the
// player's fallbacks. Empty when the URL rule is off.
func (p *Policy) Gateways() []string {
	out := make([]string, 0, len(p.gateways))
	for _, gateway := range p.gateways {
		out = append(out, gateway.Scheme+"://"+gateway.Host)
	}
	return out
}

// RewriteURL returns the URL a matching, content-addressed request should be
// sent to instead, and whether such a rewrite applies.
//
// It applies when the host Matches AND the path is `/ipfs/<cid>` with an
// optional remainder: that is the one shape whose bytes any gateway can
// serve, because the CID names the content rather than the host. The path
// and query are carried over byte-for-byte (a generative artwork's
// `?fxhash=...` parameters and ff-player's own `display_mode` hint live
// there); the fragment is dropped because it never leaves the client. The
// only thing that changes is scheme and authority.
//
// Everything else on a matching host — `/ipns/` names, API paths, the
// gateway's own static assets — is left for the User-Agent rule: those
// requests are not content-addressed, so another gateway is not guaranteed
// to answer them, and guessing would turn one failure shape into another.
// A retired-gateway `/ipns/` source therefore still fails today; that is an
// honest gap, not an oversight, and the indexer treats those the same way
// (ff-indexer-v2 `gateway_retired` is not migrated for IPNS either).
//
// The caller must consult this BEFORE RewriteHeaders and use exactly one of
// them: a redirected request keeps Chromium's own headers, because the
// first gateway is an ordinary origin we have no evidence of challenging
// browsers, and the whole reason the UA rule is scoped is that
// sending an unusual agent to an origin nobody measured is how artworks
// that render today start failing.
func (p *Policy) RewriteURL(rawURL string) (string, bool) {
	if len(p.gateways) == 0 || !p.Matches(rawURL) {
		return "", false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	cid, rest, ok := contentpath.IPFS(u.EscapedPath())
	if !ok {
		return "", false
	}
	escaped := "/ipfs/" + cid + rest
	path, err := url.PathUnescape(escaped)
	if err != nil {
		return "", false
	}
	out := url.URL{
		Scheme:     p.gateways[0].Scheme,
		Host:       p.gateways[0].Host,
		Path:       path,
		RawQuery:   u.RawQuery,
		ForceQuery: u.ForceQuery,
	}
	if escaped != (&url.URL{Path: path}).EscapedPath() {
		// Keep the source's own percent-encoding byte-for-byte.
		out.RawPath = escaped
	}
	return out.String(), true
}

// normalizeGateway reduces an operator-written gateway to scheme and host.
// A path is tolerated and dropped ("https://ipfs.filebase.io/ipfs/" is how
// a gateway is usually written down); a query or fragment is refused for
// the same reason normalizeHost refuses them — url.Parse would silently
// make them structure rather than fail.
func normalizeGateway(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty entry")
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		return nil, fmt.Errorf("contains %q; use scheme and host only", s[i])
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("scheme must be http or https")
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("no host component")
	}
	if u.User != nil {
		return nil, fmt.Errorf("credentials are not supported")
	}
	// The same literal-host grammar as configured hosts: a gateway written
	// as `ipfs_filebase.io` or `*.filebase.io` must be reported and fall to
	// the default, not become the destination for every CID on the device.
	if err := validateLiteralHost(strings.ToLower(u.Hostname())); err != nil {
		return nil, err
	}
	// url.Parse only rejects a non-numeric port; "99999" parses and would
	// become the destination of every CID request. Bound it here so a port
	// typo takes the salvage path like any other unusable value.
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("port %q is not in 1-65535", port)
		}
	}
	return &url.URL{Scheme: u.Scheme, Host: strings.ToLower(u.Host)}, nil
}

// Matches reports whether rawURL's host is in the policy's set.
//
// Matching is EXACT on the hostname and deliberately does not extend to
// subdomains. A suffix match would let an unrelated `evil.ipfs.io.attacker
// .example` style host, or any subdomain an operator did not intend, pull
// the rewritten UA — and since the whole point of scoping is to avoid
// touching origins we have not reasoned about, a wildcard would quietly
// undo it. An operator who genuinely needs a subdomain lists it.
//
// Port is ignored: `ipfs.io` and `ipfs.io:8443` are the same origin for this
// decision, and requiring the port would make the common config entry wrong.
//
// A URL that does not parse, or carries no host (relative URLs, `data:`,
// `blob:`), never matches. Those cannot reach a remote origin, so rewriting
// their headers would be meaningless at best.
func (p *Policy) Matches(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	_, ok := p.hosts[host]
	return ok
}

// FetchPatterns renders the policy as CDP `Fetch.enable` request patterns.
//
// This is what keeps the cost of the fix proportional to its scope: Chromium
// pauses ONLY requests matching these patterns, so every request to every
// other origin runs at full speed with no interception round trip. Arming
// `Fetch` with a catch-all "*" instead would put a daemon round trip in front
// of every asset a generative artwork loads.
//
// Patterns are emitted per host for http and https, because `urlPattern`
// matches the full URL string and a scheme wildcard would also admit schemes
// with no remote origin. `requestStage: "Request"` is required — the UA must
// be rewritten BEFORE the request is issued; pausing at the Response stage
// would only hand us the challenge page we are trying to avoid.
//
// Each scheme emits TWO patterns, one with an explicit `:*` port and one
// without. `urlPattern` is a plain glob over the URL text, so
// `https://ipfs.io/*` does NOT match `https://ipfs.io:8443/x` — without the
// port variant, Matches would report a configured host as in-scope while
// Chromium never paused the request, so the rewrite would silently not
// happen and the artwork would fail exactly as if the fix were absent. The
// two forms are needed rather than only the port one because Chromium omits
// the default port from the URL it matches against.
func (p *Policy) FetchPatterns() []map[string]interface{} {
	hosts := p.Hosts()
	patterns := make([]map[string]interface{}, 0, len(hosts)*4)
	for _, h := range hosts {
		host := authorityFor(h)
		for _, scheme := range []string{"http", "https"} {
			for _, authority := range []string{host, host + ":*"} {
				patterns = append(patterns, map[string]interface{}{
					"urlPattern":   scheme + "://" + authority + "/*",
					"requestStage": "Request",
				})
			}
		}
	}
	return patterns
}

// authorityFor renders a stored host as it appears in URL TEXT.
//
// This is the seam that stops this package's two halves from drifting apart.
// A host is STORED in the form url.Hostname() produces — which strips the
// brackets from an IPv6 literal, so `[::1]` is kept as `::1`. Matches
// compares against that stored form and is correct. But FetchPatterns builds
// a glob that Chromium evaluates against the raw URL text, where an IPv6
// authority is always bracketed. Concatenating the stored form straight into
// a pattern yielded `https://::1/*`, which matches no real URL: Matches
// called the host in scope while nothing was ever paused, so an operator's
// IPv6 gateway silently kept Chromium's challenged User-Agent.
//
// That was the FOURTH defect on this branch with one root — ports, globs,
// truncation, and this — all from the host string meaning one thing to
// Matches and another to the pattern. Rendering the authority through a
// single function is the structural answer: anything that changes how a host
// is spelled in a URL now has exactly one place to change, and
// TestAuthorityRoundTripsThroughURLParsing pins the property that makes the
// two halves agree — parsing back what this produces must return the stored
// host unchanged.
//
// Only IPv6 literals need brackets. A DNS name cannot contain a colon
// (validateLiteralHost admits only alphanumerics and hyphens per label) and
// neither can IPv4, so the colon test is exact rather than heuristic; it is
// written against net.ParseIP as well so the intent survives a future
// loosening of the label grammar.
func authorityFor(host string) string {
	if ip := net.ParseIP(host); ip != nil && strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// RewriteHeaders returns headers with User-Agent replaced, preserving every
// other header exactly as Chromium built it.
//
// The input is CDP's `Fetch.requestPaused` header map; the output is the
// array shape `Fetch.continueRequest` expects. Replacement is
// case-insensitive on the key because CDP reports HTTP/2 headers
// lower-cased and HTTP/1.1 headers in canonical case, and emitting BOTH
// `User-Agent` and `user-agent` would send a duplicate header rather than an
// override.
//
// Only the User-Agent is touched. Client-hint headers (`sec-ch-ua*`) are
// left alone on purpose: they were not required to pass the challenge in the
// on-device measurement, and stripping headers we have no evidence about
// widens the change beyond what was verified.
func (p *Policy) RewriteHeaders(headers map[string]string) []map[string]string {
	out := make([]map[string]string, 0, len(headers)+1)
	replaced := false
	for name, value := range headers {
		if strings.EqualFold(name, "user-agent") {
			if replaced {
				// Chromium should never report the same header twice;
				// if it somehow does, collapse rather than emit a
				// duplicate that an origin would be free to interpret
				// either way.
				continue
			}
			out = append(out, map[string]string{"name": name, "value": p.userAgent})
			replaced = true
			continue
		}
		out = append(out, map[string]string{"name": name, "value": value})
	}
	if !replaced {
		// No UA on the original request (Chromium always sends one, but a
		// future request type may not). Add ours rather than returning a
		// header set that still lets the default through.
		out = append(out, map[string]string{"name": "User-Agent", "value": p.userAgent})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"] < out[j]["name"] })
	return out
}

// normalizeHost reduces an operator-written entry to a bare lower-cased
// host. It accepts "ipfs.io", "https://ipfs.io", "ipfs.io:443", and
// "https://ipfs.io/some/path", because those are the shapes a hand-edited
// config realistically contains.
func normalizeHost(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("empty entry")
	}
	// Reject query/fragment markers BEFORE parsing. url.Parse treats them as
	// structure, not as characters in a host, so it would silently truncate
	// rather than fail: "if?s.io" (a plausible typo for "ipfs.io") parses to
	// the host "if", which is then accepted as a perfectly valid literal and
	// scoped against for the rest of the daemon's life. Neither half of this
	// package can detect that afterwards — the truncation is lossless from
	// their point of view. A query string never helps identify a HOST, so
	// refusing the entry outright and naming the character is strictly more
	// useful than any salvage attempt.
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		return "", fmt.Errorf(
			"contains %q, which would truncate the host at that character; "+
				"use the bare host name", s[i])
	}
	if !strings.Contains(s, "://") {
		// url.Parse treats a bare "host:port" authority as scheme:opaque,
		// so give it a scheme to parse against rather than special-casing
		// the colon here.
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("no host component")
	}
	if err := validateLiteralHost(host); err != nil {
		return "", err
	}
	return host, nil
}

// validateLiteralHost enforces the invariant that ties this package's two
// matching halves together: EVERY host accepted here must be inert under
// glob interpretation.
//
// The host string flows into two places with DIFFERENT matching semantics —
// Matches does literal set membership, FetchPatterns renders it into a CDP
// urlPattern that Chromium evaluates as a glob. A host carrying a glob
// metacharacter satisfies neither honestly: `*` yields the pattern
// `https://*/*`, which pauses EVERY kiosk request, while Matches still
// compares against the literal string "*" and rewrites none of them. The
// result is a daemon round trip in front of every asset for zero benefit,
// with the scoping guarantee silently gone and nothing in the log to say so.
// `*.ipfs.io` is the more likely real-world spelling of this mistake than a
// bare `*`, and it is worse: the operator believes they widened coverage to
// subdomains while actually disabling the rewrite for ipfs.io entirely.
//
// This is the SECOND defect of exactly that shape (the first was ports —
// see FetchPatterns' doc). Both came from the same place: a host value that
// means one thing to Matches and another to the glob. Rejecting anything
// non-literal at the door is what stops there being a third — so if a future
// change wants to support wildcards, it must teach Matches the same grammar
// in the same commit, not relax this check alone.
//
// Accepted: IPv4/IPv6 literals, and DNS names whose labels are
// alphanumeric-with-internal-hyphens. Everything else is a config error and
// is reported to the caller. What the caller does with that differs by
// entry point and the difference is deliberate: New fails the whole list
// (the strict contract the policy tests pin), while NewFromOperatorHosts —
// the hand-edited path the wiring uses — DROPS the offending entry, names
// it in an Error log, and keeps applying the rest, falling back to
// DefaultHosts only when nothing survives. A rejected host therefore never
// means "no rewrite"; see NewFromOperatorHosts for why that matters.
func validateLiteralHost(host string) error {
	// An IP literal is already unambiguous — no labels to validate, and
	// url.Hostname has stripped any IPv6 brackets.
	if net.ParseIP(host) != nil {
		return nil
	}
	if len(host) > 253 {
		return fmt.Errorf("host is longer than 253 characters")
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return fmt.Errorf("empty label (leading, trailing, or doubled dot)")
		}
		if len(label) > 63 {
			return fmt.Errorf("label %q is longer than 63 characters", label)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("label %q starts or ends with a hyphen", label)
		}
		for _, r := range label {
			isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
			if !isAlnum && r != '-' {
				return fmt.Errorf(
					"label %q contains %q; hosts must be literal names or IPs, "+
						"and wildcards are not supported (see validateLiteralHost)",
					label, r)
			}
		}
	}
	return nil
}
