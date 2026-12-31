package offlinecache

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	go_http "net/http"
	"net/netip"
	go_url "net/url"
	"strings"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

const (
	// Go's HTTP/2 transport advertises MaxResponseHeaderBytes plus 32 bytes for
	// each of ten assumed fields as SETTINGS_MAX_HEADER_LIST_SIZE. That means
	// the peer can legally send this much beyond the configured value for EACH
	// separately parsed header list. Keep this coupled to the supported Go
	// implementation and the guarded-fetch transport tests.
	http2HeaderListAccountingBytes int64 = 32 * 10

	// Keep the effective HTTP/2 allowance at 64 KiB by subtracting Go's
	// adjustment from the configured HTTP/1-style transport value.
	maxResponseHeaderListBytes int64 = 64 << 10
	maxResponseHeaderBytes           = maxResponseHeaderListBytes - http2HeaderListAccountingBytes
)

// ErrUnsafeSource is returned by Classify when a playlist item's source
// URL points somewhere this daemon must never dial on a playlist's
// behalf.
//
// Threat model. A playlist body reaches this service from the LAN hub —
// which binds 0.0.0.0:1111 and is unauthenticated (see the component
// AGENTS.md) — and from the relayer. Every source URL inside it is
// therefore untrusted input, and four separate paths in this package
// dial it:
//
//   - classify.go's HEAD / ranged-GET probe,
//   - mediahealth_fetcher.go's L0 media probe (the accept-time pass of #304
//     and #392, and the during-play lookahead),
//   - mediacapture.go's direct body download,
//   - capture.go's Page.navigate in the headless browser.
//
// The device runs privileged, unauthenticated services the loopback
// interface would happily hand to any of those: Chromium's DevTools
// endpoints on 127.0.0.1:9222 and :9223 (which can open tabs, read any
// page, and drive the kiosk), the hub itself on :1111, sys-monitord on
// :9001, and the blob static server. Without this guard a source of
// "file:///etc/shadow" is local file disclosure through the headless
// browser, and "http://127.0.0.1:9222/json/new?..." is full control of
// the kiosk browser — both reachable by anyone who can put a playlist
// on the wire.
//
// Guarding inside Classify is what makes that reachable-once: Classify
// is the single function both enqueue paths (DownloadItem and
// DownloadPlaylist) call before any I/O and before any job is queued, so
// a rejected source is never probed, never downloaded, and never
// navigated to.
//
// A pre-flight check on the source URL is NOT sufficient on its own, for
// two reasons that need no hostile DNS at all:
//
//   - Redirects. http.Client follows up to ten hops by default, and only
//     the FIRST URL ever reached this check. A source that passes and
//     then 302s to http://127.0.0.1:1111/ walked straight to the
//     unauthenticated hub.
//   - Rebinding. This check resolves a name and then throws the
//     addresses away; the real dial resolves again, so an answer that
//     flips to a reserved address in between was never re-examined.
//
// Both are closed by enforcing the SAME policy at the socket instead of
// at the URL: newGuardedHTTPClient puts addrsFor in the transport's
// DialContext, which every hop and every re-resolution must pass
// through, and then dials the exact address it just validated so no
// second lookup can substitute another. That guarantee also requires the
// transport to have NO proxy — see transport() — because a proxied
// request dials the proxy and lets IT reach the origin, which would put
// the destination back out of reach of the check. checkRedirect adds the
// one thing a dialer cannot see — the scheme — plus a hop cap. This check
// remains in front of all of it because it is what keeps a bad source
// from ever being queued, and because it produces the error the caller
// reports.
//
// Capture also checks paused requests, but its network namespace and the
// public broker cover WebSockets and re-resolution after CDP continuation.
// NOTE FOR ANY NEW ERROR ON THIS PATH: every untrusted string embedded in
// a guard error MUST go through truncateSourceForLog. These errors are
// logged — by Classify's caller and by the capture-side blocker, both
// alongside an already-truncated URL — so an untruncated host, scheme or
// wrapped parse error re-opens exactly the unbounded-log hole that
// truncation closes. url.Parse accepts a 100,000-character hostname
// without complaint, so "a hostname is short" is not a bound.
var ErrUnsafeSource = errors.New("offline cache: source URL is not permitted")

// AddrResolver is the DNS seam sourceGuard needs, owned here (rather
// than taken from wrapper) because it is the only lookup this package
// performs and tests must be able to return reserved addresses for a
// name without touching real DNS. net.DefaultResolver satisfies it.
type AddrResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// sourceGuard decides whether an untrusted source URL may be dialed.
type sourceGuard struct {
	resolver AddrResolver
	// isReserved overrides the address policy. It exists for ONE reason:
	// a faithful public->private redirect test needs two httptest
	// servers, and every httptest server is on loopback, which the real
	// predicate rejects at both ends — so the scenario the guard exists
	// to stop could not otherwise be exercised end to end. nil means
	// isReservedAddr, and nothing outside tests ever sets it.
	isReserved func(net.IP) bool
}

// reserved applies the address policy, honoring the test override.
func (g sourceGuard) reserved(ip net.IP) bool {
	if g.isReserved != nil {
		return g.isReserved(ip)
	}
	return isReservedAddr(ip)
}

// check reports whether rawURL is safe for this daemon to dial.
//
// It deliberately does NOT accept data: URIs: those carry their own
// bytes and are never dialed at all, so Classify short-circuits them
// before reaching this guard. Letting them through here too would be a
// second, silent way for a non-http scheme to pass.
func (g sourceGuard) check(ctx context.Context, rawURL string) error {
	u, err := go_url.Parse(rawURL)
	if err != nil {
		// Both wrapped: callers branch on ErrUnsafeSource, and the parse
		// error still carries why the URL was rejected.
		return fmt.Errorf("%w: unparseable URL: %s", ErrUnsafeSource, truncateSourceForLog(err.Error()))
	}

	// Scheme allowlist, not a denylist: the set of schemes a browser or
	// http.Client will act on (file, ftp, gopher, ws, chrome, devtools,
	// about, blob, javascript, ...) is long and grows, so anything not
	// explicitly http(s) is refused.
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return fmt.Errorf("%w: scheme %q is not http or https", ErrUnsafeSource, truncateSourceForLog(u.Scheme))
	}

	// Hostname() strips any userinfo and port, so the credential-prefix
	// trick ("http://cdn.example.com@127.0.0.1/") is resolved to the
	// real target host here rather than being read off the raw string.
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: URL has no host", ErrUnsafeSource)
	}

	_, err = g.addrsFor(ctx, host)
	return err
}

// addrsFor resolves host and returns its addresses only if EVERY one of
// them is outside the reserved ranges. Shared deliberately by check (URL
// time) and dialContext (socket time) so the two can never drift into
// disagreeing about what "reserved" means.
//
// Returning the addresses, rather than just a verdict, is what lets
// dialContext connect to the exact ones it validated — the alternative,
// handing the hostname back to the dialer, would re-resolve and reopen
// the very window this closes.
func (g sourceGuard) addrsFor(ctx context.Context, host string) ([]net.IP, error) {
	// A literal address needs no DNS round trip — and must not get one,
	// since LookupIPAddr on a literal simply echoes it back.
	if ip := net.ParseIP(host); ip != nil {
		if g.reserved(ip) {
			return nil, fmt.Errorf("%w: address %s is in a reserved range", ErrUnsafeSource, ip)
		}
		return []net.IP{ip}, nil
	}

	if g.isReserved == nil && !contentpath.PublicName(host) {
		return nil, fmt.Errorf("%w: local name", ErrUnsafeSource)
	}
	addrs, err := g.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		// NOT tagged ErrUnsafeSource: a lookup failure is a transient
		// network fault, and reporting it as a security rejection would
		// make an offline device look like it is under attack.
		return nil, fmt.Errorf("offline cache: resolve source host %s: %w", truncateSourceForLog(host), err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("offline cache: source host %s resolved to no addresses", truncateSourceForLog(host))
	}
	// EVERY answer must be safe, not merely the first: a name that
	// returns one public and one loopback address would otherwise be
	// admitted here and then dialed round-robin at fetch time.
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if g.reserved(addr.IP) {
			return nil, fmt.Errorf("%w: host %s resolves to reserved address %s", ErrUnsafeSource, truncateSourceForLog(host), addr.IP)
		}
		ips = append(ips, addr.IP)
	}
	return ips, nil
}

// maxSourceRedirects caps redirect hops on a source fetch. net/http's own
// default is also ten; restating it makes the limit ours to reason about
// and lets the refusal carry ErrUnsafeSource like every other one here.
const maxSourceRedirects = 10

// MaxSourceURLBytes bounds a playlist ITEM's dialable source URL.
//
// The length matters because an item source is retained and re-emitted,
// not merely dialed once: it is the cache key, it is held in sourceByKey
// and in every queued job, it is echoed in offline_cache_status, and
// service.process puts the capture error — which carries it — into a
// notify() Coverage.Reason that goes out over the relayer WebSocket. The
// hub accepts a 4 MiB request unauthenticated, so without a bound one
// hostile playlist turns into multi-megabyte state and repeated
// multi-megabyte notifications on a constrained device.
//
// Bounding HERE, at admission, rather than sanitizing at each log and
// wire site is deliberate. Every path downstream — classify's *url.Error
// (which quotes the whole URL), mediacapture's raw %s interpolation, the
// notification payload, the status response — becomes bounded by
// construction, and none of them has to remember to do anything.
// truncateSourceForLog stays as defense in depth for the paths that
// predate this and for sources already on disk.
//
// 2048 is the de-facto ceiling browsers, proxies and servers converged
// on. Two things are exempt:
//
//   - data: URIs. An inline item's bytes ARE its source, legitimately
//     large, and it is never dialed.
//   - subresource URLs during capture. Signed CDN links routinely run
//     long, and capping them would fail real artwork rather than protect
//     anything. Note this is NOT because they are transient — an earlier
//     version of this comment claimed that and was wrong: captured
//     subresource URLs are persisted in ItemRecord.Resources and logged
//     at replay. The actual reason is narrower: they are a hostile
//     artwork's own subresources, practically bounded by what a real
//     origin will serve, and they are never a lookup key a client can
//     reflect through an RPC.
const MaxSourceURLBytes = 2048

// ErrSourceTooLong is returned for an item source past MaxSourceURLBytes.
// Distinct from ErrUnsafeSource because the destination may be perfectly
// safe — the objection is what holding the string costs, not where it
// points — and a caller may want to report the two differently.
var ErrSourceTooLong = errors.New("offline cache: item source URL is too long")

// isInlineSource reports whether source carries its own bytes rather than
// naming somewhere to dial. Such a source is exempt from the length bound
// (see MaxSourceURLBytes) and is classified without any network access.
func isInlineSource(source string) bool {
	return strings.HasPrefix(strings.ToLower(source), "data:")
}

// CheckSourceKeyLength enforces MaxSourceURLBytes on a caller-supplied
// LOOKUP KEY — a source at the clear and status RPCs, or a playlistId at
// clearPlaylistCache — rather than on something to dial and store.
//
// Unlike checkSourceLength this has NO data: exemption, and the reason is
// specific rather than stylistic: an inline source can never be a cached
// key at all. Classify returns ClassInline for data:, DownloadItem then
// returns ErrItemInlineNotQueued, and nothing is ever enqueued or
// recorded — so a data: source at these boundaries can only ever answer
// not_found/not_cached, and bounding it changes no reachable outcome
// while closing the same reflection hole.
//
// This exists because the admission bound alone does not cover these
// paths: clear and status accept a key from the same unauthenticated hub
// without it ever passing through DownloadItem, and every one of them
// echoes it back — the clear handlers in their ok responses, status as a
// not_cached entry — so an unbounded value is reflected into a daemon
// response and, for status, up to MaxStatusSources times in one request.
// A playlistId additionally reaches the filesystem: an oversized one
// fails ReadFile with ENAMETOOLONG rather than IsNotExist, so the full
// submitted string comes back inside the error text.
func CheckSourceKeyLength(source string) error {
	if len(source) <= MaxSourceURLBytes {
		return nil
	}
	return fmt.Errorf("%w: %d bytes exceeds the %d-byte limit",
		ErrSourceTooLong, len(source), MaxSourceURLBytes)
}

// checkSourceLength enforces MaxSourceURLBytes on a dialable item source.
// The error deliberately reports only the length, never the URL: quoting
// an oversized string in the error for a check whose entire purpose is to
// stop oversized strings propagating would defeat itself.
func checkSourceLength(source string) error {
	if isInlineSource(source) || len(source) <= MaxSourceURLBytes {
		return nil
	}
	return fmt.Errorf("%w: %d bytes exceeds the %d-byte limit",
		ErrSourceTooLong, len(source), MaxSourceURLBytes)
}

// dialContext is the transport hook that makes this guard real. Every
// connection the client opens — the first one, each redirect hop, and
// each re-resolution of a name whose answer changed — arrives here, and
// nothing is dialed until addrsFor has cleared it.
func (g sourceGuard) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := g.addrsFor(ctx, host)
	if err != nil {
		return nil, err
	}
	// Dial the validated addresses themselves, never the hostname: TLS
	// still verifies against the original host from the URL, so pinning
	// the address costs nothing and removes the second lookup a hostile
	// resolver would answer differently.
	var dialer net.Dialer
	var lastErr error
	for _, ip := range ips {
		addr, _ := netip.AddrFromSlice(ip)
		if g.isReserved == nil && !contentpath.PublicRoute(ctx, addr) {
			lastErr = fmt.Errorf("%w: artwork route denied", ErrUnsafeSource)
			continue
		}
		target := net.JoinHostPort(ip.String(), port)
		var conn net.Conn
		var dialErr error
		if g.isReserved != nil {
			// Only tests substitute the address predicate for loopback fixtures.
			conn, dialErr = dialer.DialContext(ctx, network, target)
		} else {
			conn, dialErr = brokerTunnel(ctx, target)
		}
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

// checkRedirect covers the one thing dialContext cannot: by the time a
// connection is dialed the URL is gone, so a redirect to a non-http(s)
// scheme has to be refused here.
func (g sourceGuard) checkRedirect(req *go_http.Request, via []*go_http.Request) error {
	if len(via) >= maxSourceRedirects {
		return fmt.Errorf("%w: stopped after %d redirects", ErrUnsafeSource, len(via))
	}
	// Go's redirect handling sets a Referer carrying the PREVIOUS hop's
	// full URL, query string included (refererForURL strips only
	// userinfo). A signed CDN source (?X-Amz-Signature=...) that 302s
	// cross-origin would hand its credential-bearing URL to the next
	// origin and its logs — something a browser's default
	// strict-origin-when-cross-origin policy would never do, and these
	// hops are between origins a hostile playlist chose. No fetch on
	// this transport needs a Referer, so it is dropped on every hop
	// rather than policy-matched.
	req.Header.Del("Referer")
	switch strings.ToLower(req.URL.Scheme) {
	case "http", "https":
		return nil
	default:
		return fmt.Errorf("%w: redirect to scheme %q is not http or https", ErrUnsafeSource, truncateSourceForLog(req.URL.Scheme))
	}
}

// newGuardedHTTPClient builds the client every untrusted-source fetch
// must use — classify.go's probe and mediacapture.go's body download.
// timeout <= 0 leaves http.Client.Timeout unset, which the body download
// requires (see bootstrap.go's bodyClient comment: a whole-request
// timeout kills large artwork transfers).
//
// The transport mirrors http.DefaultTransport apart from DialContext, so
// the only behavior this changes is where connections are allowed to go.
func newGuardedHTTPClient(resolver AddrResolver, timeout time.Duration) wrapper.HTTPClient {
	return newGuardedHTTPClientFor(sourceGuard{resolver: resolver}, timeout)
}

// NewGuardedHTTPClient exports the guarded client for the one caller
// outside this package: dp1, which fetches a cast's playlistUrl and every
// dynamicQuery page a playlist names (feral-file/feral-file#3623). Those
// URLs are as untrusted as an item source — a caster or playlist author
// chooses them, and a dynamicQuery server can 307 the playlist's own POST
// body to http://127.0.0.1:1111/api/cast — so they get this same
// socket-level policy rather than a second copy that could drift. Same
// timeout contract as newGuardedHTTPClient.
func NewGuardedHTTPClient(resolver AddrResolver, timeout time.Duration) wrapper.HTTPClient {
	return newGuardedHTTPClient(resolver, timeout)
}

// newGuardedHTTPClientFor is newGuardedHTTPClient with the guard supplied
// directly, so a test can hand in one carrying the isReserved override
// its own httptest servers need.
func newGuardedHTTPClientFor(g sourceGuard, timeout time.Duration) wrapper.HTTPClient {
	return wrapper.NewHTTPClientFrom(&go_http.Client{
		Timeout:       timeout,
		CheckRedirect: g.checkRedirect,
		Transport:     g.transport(),
	})
}

// newGuardedProbeHTTPClientFor is the guarded client for the media health
// probe: the same guarded dial and guarded, bounded redirect chain as the
// classify client, with keep-alives OFF. net/http silently RETRIES an
// idempotent GET whose REUSED idle connection dies before response headers
// arrive, so a hostile origin could seed an idle connection and then drop
// the next request on it to be handed a replayed one — a second outbound
// request the probe's per-pass budget never counted. Go's replay fires
// only on reused connections, so no reuse means no replay and the budget
// stays a literal received-request bound (per redirect hop). The cost — a
// fresh dial per probe — is bounded by that same budget, against origins
// an untrusted playlist chose, where pooling buys nothing worth the replay
// surface.
func newGuardedProbeHTTPClientFor(g sourceGuard, timeout time.Duration) wrapper.HTTPClient {
	transport := g.transport()
	transport.DisableKeepAlives = true
	return wrapper.NewHTTPClientFrom(&go_http.Client{
		Timeout:       timeout,
		CheckRedirect: g.probeCheckRedirect,
		Transport:     transport,
	})
}

// redirectHookKey carries a mediahealth.RedirectHook on the request
// context. The probe client is one shared *http.Client behind the
// wrapper, which exposes no per-request redirect policy, and net/http
// hands every hop the initial request's context — so the context is the
// one per-request channel into CheckRedirect. Set only by
// mediaHealthFetcher.Fetch; read only by probeCheckRedirect.
type redirectHookKey struct{}

// probeCheckRedirect is checkRedirect for the media-health probe client:
// it first re-points the hop through the caller's gateway policy (URL
// and User-Agent), so the guard below and the guarded dial judge the
// destination the kiosk would actually fetch, never the raw hop.
func (g sourceGuard) probeCheckRedirect(req *go_http.Request, via []*go_http.Request) error {
	if hook, ok := req.Context().Value(redirectHookKey{}).(mediahealth.RedirectHook); ok && hook != nil {
		target := req.URL.String()
		wire, agent := hook(target)
		if wire != target {
			if err := checkSourceLength(wire); err != nil {
				return err
			}
			u, err := go_url.Parse(wire)
			if err != nil {
				return fmt.Errorf("%w: rewritten redirect target does not parse: %w", ErrUnsafeSource, err)
			}
			req.URL = u
			// net/http pins Host from the pre-rewrite URL only when the
			// initial request overrode it, which Fetch never does; clear
			// it so the rewritten URL's host is what goes on the wire.
			req.Host = ""
		}
		if agent != "" {
			req.Header.Set("User-Agent", agent)
		} else {
			// The hop does not match the policy: the client default, as
			// the kiosk sends its own agent to an unmatched origin. The
			// header copied from the initial request must not leak the
			// policy agent onto it.
			req.Header.Del("User-Agent")
		}
	}
	if err := g.checkRedirect(req, via); err != nil {
		return err
	}
	// Re-admit at the hop's own weight before it is dialed: an HTTP
	// request upgrading to HTTPS pays the TLS price here (see
	// probeAdmission). After the guard, so a refused hop acquires nothing.
	if adm, ok := req.Context().Value(admissionKey{}).(*probeAdmission); ok && adm != nil {
		if err := adm.ensure(req.Context(), probeFetchWeight(req.URL.String())); err != nil {
			return err
		}
	}
	return nil
}

// transport builds the guarded transport. Factored out so a test can
// assert the Proxy field directly: http.ProxyFromEnvironment caches the
// environment behind a sync.Once, which makes an env-driven test
// order-dependent, and this property is too load-bearing to pin only
// indirectly.
//
// Proxy is deliberately nil, NOT http.ProxyFromEnvironment (which
// http.DefaultTransport uses, and which an earlier version of this
// function copied along with the rest of the defaults). With a proxy
// configured, Transport dials the PROXY and hands it the origin host —
// so DialContext would validate the proxy's address while the proxy
// resolved and connected to whatever the URL named, and every guarantee
// below it would be worth nothing. The one thing this transport exists
// to guarantee is that the destination is checked, so it must reach the
// destination itself.
//
// Trade-off, accepted deliberately: a deployment that can only egress
// through a proxy cannot fetch artwork on these two paths. That is the
// right way round — artwork origins are public CDNs reached directly on
// this device, and the daemon-wide client (relayer, indexer, OTA) still
// honors proxy environment variables, so only untrusted playlist-source
// fetches go direct. Supporting a proxy safely would mean enforcing the
// destination through it (CONNECT-aware checking), not re-enabling this.
func (g sourceGuard) transport() *go_http.Transport {
	return &go_http.Transport{
		Proxy:                 nil,
		DialContext:           g.dialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// Every fetch on this transport dials an untrusted, possibly hostile
		// origin, and Go's default response-header ceiling is 10 MiB per
		// response. Keep every guarded client to an effective 64 KiB list
		// allowance, comfortably above common server defaults. The media
		// health fetcher additionally bounds how many such parses are in
		// flight process-wide (see mediahealth_fetcher.go's slots).
		MaxResponseHeaderBytes: maxResponseHeaderBytes,
	}
}

func isReservedAddr(ip net.IP) bool {
	addr, _ := netip.AddrFromSlice(ip)
	return !contentpath.PublicIP(addr)
}

// GuardArtworkClient applies the artwork dial policy to a fresh resolver
// client while preserving its timeout and redirect policy.
func GuardArtworkClient(client *go_http.Client) *go_http.Client {
	client.Transport = sourceGuard{resolver: net.DefaultResolver}.transport()
	return client
}

// The broker owns all Internet sockets. CONNECT carries a numeric endpoint
// even for plaintext HTTP so TLS, redirect and body handling stay unchanged.
func brokerTunnel(ctx context.Context, target string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", contentpath.BrokerSocket)
	if err != nil {
		return nil, fmt.Errorf("artwork broker unavailable: %w", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err = conn.SetDeadline(deadline); err == nil {
		_, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	}
	if err == nil {
		reader := bufio.NewReader(conn)
		var resp *go_http.Response
		resp, err = go_http.ReadResponse(reader, &go_http.Request{Method: go_http.MethodConnect})
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode != 200 || reader.Buffered() != 0 {
				err = errors.New("artwork broker denied or unavailable")
			}
		}
	}
	if err == nil {
		err = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}
