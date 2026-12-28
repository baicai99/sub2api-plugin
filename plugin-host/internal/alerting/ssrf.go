package alerting

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// IPResolver abstracts net.Resolver.LookupNetIP for deterministic SSRF/DNS-Rebinding tests.
type IPResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// SSRFConfig holds environment-only security knobs for outbound webhook requests.
// These MUST NEVER be writable via HTTP API or policy.json.
type SSRFConfig struct {
	AllowInsecureHTTP bool
	AllowPrivateHosts []string
	Resolver          IPResolver // optional; defaults to net.DefaultResolver
	DialTimeout       time.Duration
	Logger            *slog.Logger
}

type hostAllowEntry struct {
	exactHost string
	suffix    string // e.g. ".corp.local" (from "*.corp.local")
	ip        netip.Addr
	prefix    netip.Prefix
	kind      string // "host" | "suffix" | "ip" | "cidr"
}

// SSRFGuard enforces URL pre-validation, Dial-level full-IP verification,
// IPv4-mapped IPv6 Unmap(), DNS-Rebinding IP pinning, Proxy:nil, and 3xx rejection.
type SSRFGuard struct {
	allowInsecureHTTP bool
	allowEntries      []hostAllowEntry
	resolver          IPResolver
	dialTimeout       time.Duration
}

var blockedIPPrefixes = mustParsePrefixes([]string{
	"0.0.0.0/8",       // "this network" (Linux routes to localhost)
	"10.0.0.0/8",      // RFC1918
	"100.64.0.0/10",   // CGNAT / Tailscale / Alibaba internal / K8s
	"127.0.0.0/8",     // Loopback
	"169.254.0.0/16",  // Link-local / Cloud IMDS
	"172.16.0.0/12",   // RFC1918 / Docker bridge
	"192.0.0.0/24",    // IETF Protocol Assignments
	"192.0.2.0/24",    // TEST-NET-1
	"192.168.0.0/16",  // RFC1918
	"198.18.0.0/15",   // Benchmarking
	"198.51.100.0/24", // TEST-NET-2
	"203.0.113.0/24",  // TEST-NET-3
	"224.0.0.0/4",     // Multicast
	"240.0.0.0/4",     // Reserved / Broadcast
	"::/8",            // Reserved by IETF (RFC 4291)
	"::/128",          // Unspecified
	"::1/128",         // Loopback
	"::/96",           // Deprecated IPv4-compatible IPv6
	"::ffff:0:0:0/96", // SIIT IPv4-translated prefix
	"64:ff9b::/96",    // NAT64 well-known prefix
	"64:ff9b:1::/48",  // NAT64 local-use prefix
	"100::/64",        // Discard-Only
	"2001::/32",       // Teredo
	"2001:2::/48",     // Benchmarking (RFC 5180)
	"2001:10::/28",    // ORCHID (RFC 4843)
	"2001:20::/28",    // ORCHIDv2 (RFC 7343)
	"2001:db8::/32",   // Documentation
	"2002::/16",       // 6to4
	"fc00::/7",        // Unique Local Addresses (ULA)
	"fe80::/10",       // Link-Local
	"fec0::/10",       // Deprecated Site-Local
	"ff00::/8",        // Multicast
})

var blockedExactHostnames = map[string]bool{
	"localhost":                true,
	"metadata.google.internal": true,
	"metadata.goog":            true,
	"instance-data":            true,
}

var blockedHostnameSuffixes = []string{
	".localhost",
	".local",
	".internal",
	".localdomain",
	".arpa",
	".home.arpa",
}

func mustParsePrefixes(raw []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			panic("invalid static blocked prefix " + s + ": " + err.Error())
		}
		out = append(out, p)
	}
	return out
}

// NewSSRFGuard constructs an SSRFGuard from env-injected config.
// Invalid allowlist entries (including "*" wildcard) are logged and ignored (fail-closed).
func NewSSRFGuard(cfg SSRFConfig) (*SSRFGuard, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dialTimeout := cfg.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 5 * time.Second
	}

	g := &SSRFGuard{
		allowInsecureHTTP: cfg.AllowInsecureHTTP,
		resolver:          resolver,
		dialTimeout:       dialTimeout,
	}

	for _, raw := range cfg.AllowPrivateHosts {
		entry := strings.ToLower(strings.TrimSpace(raw))
		if entry == "" {
			continue
		}
		// Never allow global wildcard "*"
		if entry == "*" || entry == "*.*" || entry == "." {
			logger.Warn("ignoring unsafe wildcard entry in ALERT_WEBHOOK_ALLOW_PRIVATE_HOSTS", "entry", raw)
			continue
		}
		if strings.Contains(entry, "/") {
			pfx, err := netip.ParsePrefix(entry)
			if err != nil || pfx.Bits() == 0 {
				logger.Warn("ignoring invalid or overly broad CIDR in ALERT_WEBHOOK_ALLOW_PRIVATE_HOSTS", "entry", raw)
				continue
			}
			g.allowEntries = append(g.allowEntries, hostAllowEntry{kind: "cidr", prefix: pfx})
			continue
		}
		if ip, err := netip.ParseAddr(strings.Trim(entry, "[]")); err == nil {
			if ip.Zone() != "" {
				logger.Warn("ignoring zone-scoped IP in ALERT_WEBHOOK_ALLOW_PRIVATE_HOSTS", "entry", raw)
				continue
			}
			g.allowEntries = append(g.allowEntries, hostAllowEntry{kind: "ip", ip: ip.Unmap()})
			continue
		}
		if strings.HasPrefix(entry, "*.") {
			rest := strings.TrimRight(entry[1:], ".") // ".corp.local"
			if len(rest) < 3 || strings.Contains(rest, "*") || strings.Contains(rest, "..") || strings.ContainsAny(rest, " \t\r\n/:@%") {
				logger.Warn("ignoring invalid suffix pattern in ALERT_WEBHOOK_ALLOW_PRIVATE_HOSTS", "entry", raw)
				continue
			}
			g.allowEntries = append(g.allowEntries, hostAllowEntry{kind: "suffix", suffix: rest})
			continue
		}
		clean := strings.TrimRight(entry, ".")
		if clean == "" || strings.Contains(clean, "*") || strings.Contains(clean, "..") || strings.ContainsAny(clean, " \t\r\n/:@%") {
			logger.Warn("ignoring invalid hostname in ALERT_WEBHOOK_ALLOW_PRIVATE_HOSTS", "entry", raw)
			continue
		}
		g.allowEntries = append(g.allowEntries, hostAllowEntry{kind: "host", exactHost: clean})
	}

	return g, nil
}

func (g *SSRFGuard) AllowInsecureHTTP() bool {
	return g != nil && g.allowInsecureHTTP
}

func (g *SSRFGuard) HasPrivateHostsAllowlist() bool {
	return g != nil && len(g.allowEntries) > 0
}

// ValidateWebhookURL performs static URL syntax and SSRF pre-validation.
func (g *SSRFGuard) ValidateWebhookURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: webhook URL must not be empty", ErrInvalidArgument)
	}
	if len(trimmed) > MaxWebhookURLLength {
		return nil, fmt.Errorf("%w: webhook URL exceeds %d characters", ErrInvalidArgument, MaxWebhookURLLength)
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return nil, fmt.Errorf("%w: webhook URL contains control characters", ErrSSRFBlocked)
		}
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		if strings.Contains(trimmed, "[") && strings.Contains(trimmed, "%") {
			return nil, fmt.Errorf("%w: zone-scoped IPv6 URL is forbidden", ErrSSRFBlocked)
		}
		return nil, fmt.Errorf("%w: malformed webhook URL", ErrInvalidArgument)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: userinfo in webhook URL is forbidden", ErrSSRFBlocked)
	}

	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	switch scheme {
	case "https":
		// always allowed
	case "http":
		if !g.AllowInsecureHTTP() {
			return nil, fmt.Errorf("%w: only https:// webhook URLs are allowed", ErrSSRFBlocked)
		}
	default:
		return nil, fmt.Errorf("%w: unsupported URL scheme %q", ErrSSRFBlocked, scheme)
	}

	rawHost := strings.TrimSpace(u.Hostname())
	if rawHost == "" {
		return nil, fmt.Errorf("%w: webhook URL missing host", ErrInvalidArgument)
	}
	if portStr := u.Port(); portStr != "" {
		p, pErr := strconv.Atoi(portStr)
		if pErr != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("%w: invalid port in webhook URL", ErrInvalidArgument)
		}
	}

	host := normalizeHost(rawHost)
	if host == "" {
		return nil, fmt.Errorf("%w: webhook URL missing host", ErrInvalidArgument)
	}

	// Unconditionally reject IPv6 zone IDs; NEVER exempt zone-scoped hosts via allowlist.
	if strings.Contains(rawHost, "%") || strings.Contains(host, "%") {
		return nil, fmt.Errorf("%w: zone-scoped IP address is blocked", ErrSSRFBlocked)
	}

	if ip, ipErr := netip.ParseAddr(host); ipErr == nil {
		if ip.Zone() != "" {
			return nil, fmt.Errorf("%w: zone-scoped IP address is blocked", ErrSSRFBlocked)
		}
		unmapped := ip.Unmap()
		if !g.isHostAllowlisted(host) && !g.isIPAllowlisted(unmapped) && isBlockedIP(ip) {
			return nil, fmt.Errorf("%w: private or reserved target IP is forbidden", ErrSSRFBlocked)
		}
		return u, nil
	}

	if !g.isHostAllowlisted(host) {
		if err := validatePublicHostname(host); err != nil {
			return nil, err
		}
	}

	return u, nil
}

// SafeDialContext resolves all IPs for the target host, verifies every IP after Unmap(),
// and dials ONLY verified IP literals directly to eliminate DNS Rebinding TOCTOU.
func (g *SSRFGuard) SafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid dial address", ErrSSRFBlocked)
	}
	hostClean := normalizeHost(host)
	if hostClean == "" {
		return nil, fmt.Errorf("%w: empty dial host", ErrSSRFBlocked)
	}

	// Unconditionally reject zone-scoped IPv6 literals; NEVER exempt via allowlist.
	if strings.Contains(host, "%") || strings.Contains(hostClean, "%") {
		return nil, fmt.Errorf("%w: zone-scoped IP is blocked", ErrSSRFBlocked)
	}

	hostAllowed := g.isHostAllowlisted(hostClean)

	var addrs []netip.Addr
	if ip, ipErr := netip.ParseAddr(hostClean); ipErr == nil {
		addrs = []netip.Addr{ip}
	} else {
		if !hostAllowed {
			if hErr := validatePublicHostname(hostClean); hErr != nil {
				return nil, hErr
			}
		}
		resolved, resErr := g.resolver.LookupNetIP(ctx, "ip", hostClean)
		if resErr != nil {
			return nil, fmt.Errorf("resolve webhook host failed: %w", resErr)
		}
		if len(resolved) == 0 {
			return nil, fmt.Errorf("%w: host resolved to no IP addresses", ErrSSRFBlocked)
		}
		addrs = resolved
	}

	// AND logic: EVERY resolved IP must pass verification before dialing any of them.
	verified := make([]netip.Addr, 0, len(addrs))
	for _, rawIP := range addrs {
		if rawIP.Zone() != "" {
			return nil, fmt.Errorf("%w: zone-scoped IP is blocked", ErrSSRFBlocked)
		}
		ip := rawIP.Unmap()
		if !(hostAllowed || g.isIPAllowlisted(ip)) && isBlockedIP(rawIP) {
			return nil, fmt.Errorf("%w: blocked target IP", ErrSSRFBlocked)
		}
		verified = append(verified, ip)
	}

	dialer := &net.Dialer{
		Timeout:   g.dialTimeout,
		KeepAlive: 30 * time.Second,
	}

	var lastErr error
	for _, ip := range verified {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no dialable IP address")
	}
	return nil, lastErr
}

// NewHTTPClient returns a hardened http.Client bound to SafeDialContext with Proxy:nil and 3xx disabled.
func (g *SSRFGuard) NewHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultDeliveryTimeout
	}
	transport := &http.Transport{
		Proxy:                 nil, // Never inherit HTTP_PROXY / HTTPS_PROXY
		DialContext:           g.SafeDialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   4 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return ErrRedirectBlocked
		},
	}
}

// ReadBoundedResponse reads at most MaxResponseBodyBytes (4 KiB) from body and closes it.
func ReadBoundedResponse(body io.ReadCloser) []byte {
	if body == nil {
		return nil
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(body, 64<<10))
		_ = body.Close()
	}()
	b, _ := io.ReadAll(io.LimitReader(body, MaxResponseBodyBytes))
	return b
}

func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.ToLower(strings.TrimRight(h, "."))
	return h
}

func validatePublicHostname(host string) error {
	if blockedExactHostnames[host] {
		return fmt.Errorf("%w: blocked hostname", ErrSSRFBlocked)
	}
	for _, sfx := range blockedHostnameSuffixes {
		if strings.HasSuffix(host, sfx) {
			return fmt.Errorf("%w: blocked internal hostname suffix", ErrSSRFBlocked)
		}
	}
	// Reject single-label hostnames (Docker Compose service names like sub2api/postgres/redis, decimal/hex int IPs).
	if !strings.Contains(host, ".") {
		return fmt.Errorf("%w: single-label or internal hostname is forbidden", ErrSSRFBlocked)
	}
	// Reject obfuscated numeric IP notations (e.g., 0177.0.0.1, 127.1, 0x7f.0.0.1).
	if looksLikeObfuscatedNumericIP(host) {
		return fmt.Errorf("%w: obfuscated numeric IP hostname is forbidden", ErrSSRFBlocked)
	}
	return nil
}

// looksLikeObfuscatedNumericIP detects dotted numeric labels (octal/hex/shortened IPv4 like 0177.0.0.1 or 127.1)
// that netip.ParseAddr rejects but OS resolvers may interpret as IPv4 addresses.
func looksLikeObfuscatedNumericIP(host string) bool {
	parts := strings.Split(host, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		if _, err := strconv.ParseUint(p, 0, 64); err != nil {
			return false
		}
	}
	return true
}

func (g *SSRFGuard) isHostAllowlisted(host string) bool {
	if g == nil || len(g.allowEntries) == 0 || strings.Contains(host, "%") {
		return false
	}
	isPureDNSHost := !strings.ContainsAny(host, ":%") && !strings.Contains(host, "..")
	if isPureDNSHost {
		if _, err := netip.ParseAddr(host); err == nil {
			isPureDNSHost = false
		}
	}
	for _, e := range g.allowEntries {
		switch e.kind {
		case "host":
			if isPureDNSHost && host == e.exactHost {
				return true
			}
		case "suffix":
			if isPureDNSHost && strings.HasSuffix(host, e.suffix) && len(host) > len(e.suffix) {
				return true
			}
		case "ip":
			if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" && ip.Unmap() == e.ip {
				return true
			}
		case "cidr":
			if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" && e.prefix.Contains(ip.Unmap()) {
				return true
			}
		}
	}
	return false
}

func (g *SSRFGuard) isIPAllowlisted(ip netip.Addr) bool {
	if g == nil || len(g.allowEntries) == 0 || !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	u := ip.Unmap()
	for _, e := range g.allowEntries {
		switch e.kind {
		case "ip":
			if u == e.ip {
				return true
			}
		case "cidr":
			if e.prefix.Contains(u) {
				return true
			}
		}
	}
	return false
}

// isBlockedIP checks all private, loopback, link-local, IMDS, CGNAT, ULA, NAT64, transition,
// reserved, multicast, and non-global-unicast IP ranges after Unmap().
func isBlockedIP(rawIP netip.Addr) bool {
	if !rawIP.IsValid() || rawIP.Zone() != "" {
		return true
	}
	ip := rawIP.Unmap()
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	for _, pfx := range blockedIPPrefixes {
		if pfx.Contains(ip) {
			return true
		}
	}
	if !ip.IsGlobalUnicast() {
		return true
	}
	return false
}
