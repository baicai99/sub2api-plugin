package alerting

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type mockResolver struct {
	fn func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

func (m *mockResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return m.fn(ctx, network, host)
}

func TestSSRF_BlockedSchemesAndHostnames(t *testing.T) {
	guard, err := NewSSRFGuard(SSRFConfig{})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}

	blocked := []string{
		"http://example.com/webhook",
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379/_INFO",
		"https://user:pass@example.com/hook",
		"https://localhost/a",
		"https://localhost./a",
		"https://sub2api:8080/api/v1/admin",
		"https://postgres:5432/",
		"https://redis:6379/",
		"https://svc.local/hook",
		"https://meta.internal/hook",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://0177.0.0.1/hook",
		"https://2130706433/hook",
		"https://127.1/hook",
		"https://0x7f.0.0.1/hook",
		"https://example.com/hook\r\nX-Injected: 1",
	}

	for _, raw := range blocked {
		if _, err := guard.ValidateWebhookURL(raw); err == nil {
			t.Errorf("expected URL %q to be blocked, but it passed", raw)
		} else if !errors.Is(err, ErrSSRFBlocked) && !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("expected ErrSSRFBlocked/ErrInvalidArgument for %q, got %v", raw, err)
		}
	}

	// Wildcard "*" in AllowPrivateHosts must be rejected (ignored).
	wildGuard, err := NewSSRFGuard(SSRFConfig{AllowPrivateHosts: []string{"*", "*.*"}})
	if err != nil {
		t.Fatalf("NewSSRFGuard wildcard: %v", err)
	}
	if wildGuard.HasPrivateHostsAllowlist() {
		t.Fatalf("wildcard entries must not be added to allowlist")
	}
	if _, err := wildGuard.ValidateWebhookURL("https://127.0.0.1/hook"); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected 127.0.0.1 still blocked even if * was passed, got %v", err)
	}
}

func TestSSRF_BlockedIPRangesAndIPv4MappedIPv6(t *testing.T) {
	guard, err := NewSSRFGuard(SSRFConfig{})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}

	blockedIPs := []string{
		"127.0.0.1",
		"0.0.0.0",
		"0.0.0.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"224.0.0.1",
		"::1",
		"::",
		"fc00::1",
		"fd12::1",
		"fe80::1",
		"fe80::1%en0",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:10.0.0.1",
		"::ffff:100.64.0.1",
		"64:ff9b::7f00:1",
		"2002:7f00:0001::1",
	}

	for _, rawIP := range blockedIPs {
		host := rawIP
		if strings.Contains(rawIP, ":") {
			host = "[" + rawIP + "]"
		}
		u := "https://" + host + "/hook"
		if _, err := guard.ValidateWebhookURL(u); !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("ValidateWebhookURL(%q): expected ErrSSRFBlocked, got %v", u, err)
		}

		// Also verify DialContext blocks directly
		conn, dialErr := guard.SafeDialContext(context.Background(), "tcp", net.JoinHostPort(rawIP, "443"))
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(dialErr, ErrSSRFBlocked) {
			t.Errorf("SafeDialContext(%q): expected ErrSSRFBlocked, got %v", rawIP, dialErr)
		}
	}

	// RFC 6874 encoded IPv6 zone ID must also be blocked.
	if _, err := guard.ValidateWebhookURL("https://[fe80::1%25en0]/hook"); !errors.Is(err, ErrSSRFBlocked) {
		t.Errorf("ValidateWebhookURL RFC6874 zone IPv6: expected ErrSSRFBlocked, got %v", err)
	}

	// Sanity check: public IP should NOT be blocked by isBlockedIP.
	pub := netip.MustParseAddr("93.184.216.34")
	if isBlockedIP(pub) {
		t.Fatalf("expected public IP %s to be allowed", pub)
	}
}

func TestSSRF_MultiRecordAndDNSRebinding(t *testing.T) {
	// (a) Multi-record response with 1 public + 1 loopback IP -> MUST block entire dial.
	multiResolver := &mockResolver{
		fn: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("127.0.0.1"),
			}, nil
		},
	}
	guardMulti, err := NewSSRFGuard(SSRFConfig{Resolver: multiResolver})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}
	conn, dialErr := guardMulti.SafeDialContext(context.Background(), "tcp", "dual.example.com:443")
	if conn != nil {
		_ = conn.Close()
	}
	if !errors.Is(dialErr, ErrSSRFBlocked) {
		t.Fatalf("multi-record with private IP must return ErrSSRFBlocked, got %v", dialErr)
	}

	// (b) DNS Rebinding: 1st lookup returns verified IP (allowlisted test server on 127.0.0.1 via CIDR or public),
	// 2nd lookup would return forbidden 169.254.169.254. Verify SafeDialContext resolves ONCE and dials pinned IP.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	go func() {
		c, aErr := ln.Accept()
		if aErr == nil {
			_ = c.Close()
		}
	}()

	var lookups atomic.Int32
	rebindResolver := &mockResolver{
		fn: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			n := lookups.Add(1)
			if n == 1 {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}
			// If a second DNS lookup were ever performed, it would return IMDS!
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		},
	}
	// Allow only 127.0.0.1 (NOT 169.254.169.254) so we can dial local listener and prove single pinned lookup.
	guardRebind, err := NewSSRFGuard(SSRFConfig{
		AllowPrivateHosts: []string{"127.0.0.1"},
		Resolver:          rebindResolver,
		DialTimeout:       2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewSSRFGuard rebind: %v", err)
	}
	c, err := guardRebind.SafeDialContext(context.Background(), "tcp", "rebind.example.com:"+port)
	if err != nil {
		t.Fatalf("expected pinned first-lookup IP dial to succeed, got %v", err)
	}
	_ = c.Close()
	if lookups.Load() != 1 {
		t.Fatalf("expected exactly 1 DNS lookup (pinned IP dial), got %d", lookups.Load())
	}

	// Next dial gets IMDS 169.254.169.254 -> immediately blocked!
	c2, err2 := guardRebind.SafeDialContext(context.Background(), "tcp", "rebind.example.com:"+port)
	if c2 != nil {
		_ = c2.Close()
	}
	if !errors.Is(err2, ErrSSRFBlocked) {
		t.Fatalf("expected 2nd lookup IMDS to be blocked with ErrSSRFBlocked, got %v", err2)
	}
}

func TestSSRF_RejectsAll3xxRedirectsAndIgnoresEnvProxy(t *testing.T) {
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	// Set malicious proxy env vars to prove Transport.Proxy:nil ignores them.
	t.Setenv("HTTP_PROXY", targetSrv.URL)
	t.Setenv("HTTPS_PROXY", targetSrv.URL)

	codes := []int{
		http.StatusMovedPermanently,  // 301
		http.StatusFound,             // 302
		http.StatusTemporaryRedirect, // 307
		http.StatusPermanentRedirect, // 308
	}

	guard, err := NewSSRFGuard(SSRFConfig{
		AllowInsecureHTTP: true,
		AllowPrivateHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}
	client := guard.NewHTTPClient(3 * time.Second)

	for _, code := range codes {
		redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, targetSrv.URL+"/secret", code)
		}))
		resp, reqErr := client.Post(redirSrv.URL+"/hook", "application/json", strings.NewReader(`{}`))
		if resp != nil {
			_ = resp.Body.Close()
		}
		redirSrv.Close()
		if !errors.Is(reqErr, ErrRedirectBlocked) {
			t.Errorf("HTTP %d redirect: expected ErrRedirectBlocked, got %v", code, reqErr)
		}
	}

	if targetHits.Load() != 0 {
		t.Fatalf("redirect target must have 0 hits, got %d", targetHits.Load())
	}

	// Verify HTTP_PROXY is NOT used to bypass SafeDialContext when dialing blocked host.
	strictGuard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true})
	strictClient := strictGuard.NewHTTPClient(2 * time.Second)
	resp, err := strictClient.Get(targetSrv.URL + "/should-block")
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked despite HTTP_PROXY env var, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("proxy bypass occurred: targetHits=%d", targetHits.Load())
	}
}
