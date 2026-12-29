package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"sub2api-plugin-host/internal/plugin"
)

type mockAssetProvider struct {
	assets []plugin.FrontendAssets
}

func (m *mockAssetProvider) HasEnabledFrontendPlugins() bool {
	return len(m.assets) > 0
}

func (m *mockAssetProvider) EnabledFrontendAssets() []plugin.FrontendAssets {
	return m.assets
}

func TestReverseProxy_HTMLInjectionCSPNonceAndDisable(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/accounts":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'nonce-TestNonce123=='")
			w.Header().Set("ETag", `"orig-etag"`)
			_, _ = io.WriteString(w, `<!doctype html><html><head></head><body><div id="app"></div></body></html>`)
		case "/gzip-page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Security-Policy", "script-src 'self' 'nonce-GzNonce99=='")
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(`<html><body><h1>Gzipped</h1></body></html>`))
			_ = gz.Close()
			_, _ = w.Write(buf.Bytes())
		case "/v1/messages", "/api/v1/admin/accounts":
			w.Header().Set("Content-Type", "text/html; charset=utf-8") // Even if API returns html-like header, never inject!
			_, _ = io.WriteString(w, `<html><body>api-raw</body></html>`)
		case "/v1/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			for i := 1; i <= 2; i++ {
				fmt.Fprintf(w, "data: chunk-%d\n\n", i)
				flusher.Flush()
				time.Sleep(25 * time.Millisecond)
			}
		}
	}))
	defer upstream.Close()

	provider := &mockAssetProvider{
		assets: []plugin.FrontendAssets{
			{
				ID:     "account-quality",
				CSSURL: "/plugins/account-quality/assets/loader.css?v=1.0.0",
				JSURL:  "/plugins/account-quality/assets/loader.js?v=1.0.0",
			},
		},
	}

	rp, err := NewReverseProxy(upstream.URL, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(rp)
	defer gateway.Close()

	t.Run("injects CSS + JS with CSP nonce and strips ETag", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, gateway.URL+"/admin/accounts", nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		html := string(body)

		if resp.Header.Get("ETag") != "" {
			t.Fatalf("expected ETag stripped after injection, got %q", resp.Header.Get("ETag"))
		}
		wantCSS := `<link rel="stylesheet" href="/plugins/account-quality/assets/loader.css?v=1.0.0" data-s2p-plugin-css="account-quality">`
		wantJS := `<script defer src="/plugins/account-quality/assets/loader.js?v=1.0.0" nonce="TestNonce123==" data-s2p-plugin-js="account-quality"></script>`
		if !strings.Contains(html, wantCSS) {
			t.Fatalf("missing injected CSS tag in:\n%s", html)
		}
		if !strings.Contains(html, wantJS) {
			t.Fatalf("missing injected JS tag with CSP nonce in:\n%s", html)
		}
		if strings.Index(html, wantJS) > strings.Index(html, "</body>") {
			t.Fatalf("injected JS must appear before </body>:\n%s", html)
		}
	})

	t.Run("handles gzip-compressed HTML defensively", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, gateway.URL+"/gzip-page", nil)
		req.Header.Set("Accept", "text/html")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.Header.Get("Content-Encoding") != "" {
			t.Fatalf("expected Content-Encoding removed after decompression, got %q", resp.Header.Get("Content-Encoding"))
		}
		if !strings.Contains(string(body), `nonce="GzNonce99=="`) {
			t.Fatalf("expected injected script with nonce in gzipped page, got:\n%s", string(body))
		}
	})

	t.Run("never injects on API paths", func(t *testing.T) {
		for _, p := range []string{"/v1/messages", "/api/v1/admin/accounts"} {
			req, _ := http.NewRequest(http.MethodGet, gateway.URL+p, nil)
			req.Header.Set("Accept", "text/html")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if strings.Contains(string(body), "account-quality") {
				t.Fatalf("path %s must never be injected, got: %s", p, string(body))
			}
		}
	})

	t.Run("streams SSE without buffering", func(t *testing.T) {
		resp, err := http.Get(gateway.URL + "/v1/stream")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		reader := bufio.NewReader(resp.Body)
		line1, err := reader.ReadString('\n')
		if err != nil || !strings.Contains(line1, "chunk-1") {
			t.Fatalf("expected first SSE chunk, got %q err=%v", line1, err)
		}
	})

	t.Run("disabling plugins stops injection immediately and keeps original HTML + ETag", func(t *testing.T) {
		provider.assets = nil
		req, _ := http.NewRequest(http.MethodGet, gateway.URL+"/admin/accounts", nil)
		req.Header.Set("Accept", "text/html")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(body), "account-quality") {
			t.Fatalf("expected zero injection when plugins disabled, got:\n%s", string(body))
		}
		if resp.Header.Get("ETag") != `"orig-etag"` {
			t.Fatalf("expected original ETag preserved when disabled, got %q", resp.Header.Get("ETag"))
		}
	})
}

func buildLargeCrossBoundaryHTML(totalTarget int) []byte {
	prefixHeader := []byte(`<!doctype html><html><head><meta charset="utf-8"></head><body><div id="app">`)
	suffixFooter := []byte(`</div></body></html>`)
	// Place a 3-byte Chinese character ("测") straddling maxInjectableHTMLBytes
	// and a 4-byte Emoji ("🚀") straddling maxInjectableHTMLBytes+1 immediately after.
	boundaryChunk := []byte("测试🚀🔥中文边界🎉")

	var buf bytes.Buffer
	buf.Grow(totalTarget + 1024)
	buf.Write(prefixHeader)

	// Fill up to maxInjectableHTMLBytes - 1 so the 3-byte '测' spans [4MiB-1, 4MiB+2)
	// and '试' + '🚀' follow right across the 4 MiB + 1 probe boundary.
	padLen := (maxInjectableHTMLBytes - 1) - buf.Len()
	if padLen > 0 {
		buf.Write(bytes.Repeat([]byte{'a'}, padLen))
	}
	buf.Write(boundaryChunk)

	// Fill remaining bytes up to totalTarget with repeating valid UTF-8 (ASCII + Chinese + Emoji).
	unit := []byte("payload-中文-🚀-0123456789abcdef\n")
	for buf.Len()+len(suffixFooter) < totalTarget {
		buf.Write(unit)
	}
	buf.Write(suffixFooter)
	return buf.Bytes()
}

func newRawHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DisableCompression: true,
		},
	}
}

func TestProxy_LargeUncompressed6MiB_CrossBoundaryUTF8(t *testing.T) {
	payload := buildLargeCrossBoundaryHTML(6 << 20)
	if !utf8.Valid(payload) {
		t.Fatalf("test fixture must be valid UTF-8")
	}
	wantSHA := sha256.Sum256(payload)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("ETag", `"large-raw-etag"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	provider := &mockAssetProvider{
		assets: []plugin.FrontendAssets{{
			ID:     "account-quality",
			CSSURL: "/plugins/account-quality/assets/loader.css?v=1.5.0",
			JSURL:  "/plugins/account-quality/assets/loader.js?v=1.5.0",
		}},
	}
	rp, err := NewReverseProxy(upstream.URL, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(rp)
	defer gateway.Close()

	client := newRawHTTPClient()
	req, _ := http.NewRequest(http.MethodGet, gateway.URL+"/admin/accounts", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", resp.StatusCode)
	}
	if resp.ContentLength != int64(len(payload)) {
		t.Fatalf("expected intact Content-Length %d, got %d (header=%q)", len(payload), resp.ContentLength, resp.Header.Get("Content-Length"))
	}
	if resp.Header.Get("ETag") != `"large-raw-etag"` {
		t.Fatalf("expected intact ETag, got %q", resp.Header.Get("ETag"))
	}

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read full 6 MiB body failed: %v", err)
	}
	if len(got) != len(payload) {
		t.Fatalf("expected %d bytes, got %d", len(payload), len(got))
	}
	if sha256.Sum256(got) != wantSHA {
		t.Fatalf("SHA-256 mismatch on 6 MiB uncompressed passthrough")
	}
	if !utf8.Valid(got) || bytes.Contains(got, []byte("\uFFFD")) {
		t.Fatalf("detected UTF-8 corruption / U+FFFD in 6 MiB uncompressed passthrough")
	}
	if bytes.Contains(got, []byte("account-quality")) {
		t.Fatalf("large >4 MiB HTML must skip injection")
	}
}

func TestProxy_LargeGzip6MiB_ChunkedNoTruncation(t *testing.T) {
	plain := buildLargeCrossBoundaryHTML(6 << 20)
	if !utf8.Valid(plain) {
		t.Fatalf("test fixture must be valid UTF-8")
	}
	wantSHA := sha256.Sum256(plain)

	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	if _, err := gzw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	gzBytes := gzBuf.Bytes()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `"large-gz-etag"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(gzBytes)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gzBytes)
	}))
	defer upstream.Close()

	provider := &mockAssetProvider{
		assets: []plugin.FrontendAssets{{
			ID:     "account-quality",
			CSSURL: "/plugins/account-quality/assets/loader.css?v=1.5.0",
			JSURL:  "/plugins/account-quality/assets/loader.js?v=1.5.0",
		}},
	}
	rp, err := NewReverseProxy(upstream.URL, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(rp)
	defer gateway.Close()

	client := newRawHTTPClient()
	req, _ := http.NewRequest(http.MethodGet, gateway.URL+"/admin/accounts", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", resp.StatusCode)
	}
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("expected Content-Encoding removed on >4 MiB gzip chunked passthrough, got %q", resp.Header.Get("Content-Encoding"))
	}
	if resp.Header.Get("ETag") != "" {
		t.Fatalf("expected ETag removed on >4 MiB gzip chunked passthrough, got %q", resp.Header.Get("ETag"))
	}
	if resp.ContentLength != -1 {
		t.Fatalf("expected chunked response (ContentLength=-1), got %d", resp.ContentLength)
	}

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read full 6 MiB decompressed body failed: %v", err)
	}
	if len(got) != len(plain) {
		t.Fatalf("expected %d bytes, got %d", len(plain), len(got))
	}
	if sha256.Sum256(got) != wantSHA {
		t.Fatalf("SHA-256 mismatch on 6 MiB gzip passthrough")
	}
	if !utf8.Valid(got) || bytes.Contains(got, []byte("\uFFFD")) {
		t.Fatalf("detected UTF-8 corruption / U+FFFD in 6 MiB gzip passthrough")
	}
	if bytes.Contains(got, []byte("account-quality")) {
		t.Fatalf("large >4 MiB gzip HTML must skip injection")
	}
}

func TestProxy_CorruptAndEmptyGzipAndMultiCE_Zero502(t *testing.T) {
	corruptShortHeader := []byte{0x1f, 0x8b, 0x00, 0x00, 0xde, 0xad, 0xbe, 0xef}
	corruptBadMethodHeader := []byte{0x1f, 0x8b, 0x09, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff, 't', 'a', 'i', 'l'}
	// Oversized (>64 KiB) FEXTRA gzip header (FLG=0x04, XLEN=65535 + 65535 bytes + tail)
	// genuinely exceeds maxGzipReplayBytes in compress/gzip and exercises failOnOverflow lossless replay.
	oversizedFExtraHeader := buildOversizedFExtraGzipHeader()
	corruptDeflate := []byte{
		0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff, // valid 10-byte gzip header
		0xff, 0xff, 0xff, 0xff, 0x00, 0x01, 0x02, 0x03, // corrupt deflate stream
	}
	plainHTML := []byte(`<html><body>not-really-gzip</body></html>`)
	singleByte := []byte{0x1f}

	type tc struct {
		name      string
		path      string
		ceHeaders []string
		body      []byte
	}
	cases := []tc{
		{
			name:      "empty body with gzip header",
			path:      "/empty-gz",
			ceHeaders: []string{"gzip"},
			body:      nil,
		},
		{
			name:      "1-byte body with gzip header",
			path:      "/one-byte-gz",
			ceHeaders: []string{"gzip"},
			body:      singleByte,
		},
		{
			name:      "non-gzip magic with gzip header",
			path:      "/bad-magic-gz",
			ceHeaders: []string{"gzip"},
			body:      plainHTML,
		},
		{
			name:      "valid magic but truncated gzip header",
			path:      "/bad-short-header-gz",
			ceHeaders: []string{"gzip"},
			body:      corruptShortHeader,
		},
		{
			name:      "valid magic but invalid gzip compression method",
			path:      "/bad-method-header-gz",
			ceHeaders: []string{"gzip"},
			body:      corruptBadMethodHeader,
		},
		{
			name:      "oversized >64KiB gzip FEXTRA header lossless replay",
			path:      "/oversized-fextra-gz",
			ceHeaders: []string{"gzip"},
			body:      oversizedFExtraHeader,
		},
		{
			name:      "valid gzip header with corrupt deflate payload",
			path:      "/bad-deflate-gz",
			ceHeaders: []string{"gzip"},
			body:      corruptDeflate,
		},
		{
			name:      "multi content-encoding gzip, br",
			path:      "/multi-ce",
			ceHeaders: []string{"gzip, br"},
			body:      plainHTML,
		},
		{
			name:      "duplicate gzip content-encoding headers",
			path:      "/dup-gz-ce",
			ceHeaders: []string{"gzip", "gzip"},
			body:      corruptDeflate,
		},
	}

	caseByPath := make(map[string]tc, len(cases))
	for _, c := range cases {
		caseByPath[c.path] = c
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := caseByPath[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		for _, ce := range c.ceHeaders {
			w.Header().Add("Content-Encoding", ce)
		}
		w.WriteHeader(http.StatusOK)
		if len(c.body) > 0 {
			_, _ = w.Write(c.body)
		}
	}))
	defer upstream.Close()

	provider := &mockAssetProvider{
		assets: []plugin.FrontendAssets{{
			ID:     "account-quality",
			CSSURL: "/plugins/account-quality/assets/loader.css?v=1.5.0",
			JSURL:  "/plugins/account-quality/assets/loader.js?v=1.5.0",
		}},
	}
	rp, err := NewReverseProxy(upstream.URL, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(rp)
	defer gateway.Close()

	client := newRawHTTPClient()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, gateway.URL+c.path, nil)
			req.Header.Set("Accept", "text/html")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected HTTP 200 (zero 502), got %d", resp.StatusCode)
			}
			got, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read passthrough body failed: %v", err)
			}
			if !bytes.Equal(got, c.body) {
				t.Fatalf("expected lossless raw passthrough %x, got %x", c.body, got)
			}
			if bytes.Contains(got, []byte("account-quality")) {
				t.Fatalf("unexpected plugin injection on malformed/multi-CE response")
			}
		})
	}
}

func TestInjectBeforeBodyClose_UnicodeExpansionAndInvalidUTF8(t *testing.T) {
	snippet := "\n<script defer src=\"/plugins/account-quality/assets/loader.js\" data-s2p-plugin-js=\"account-quality\"></script>\n"

	var prefix bytes.Buffer
	prefix.WriteString("<!doctype html><html><body><div>")
	// 16x Ⱥ (U+023A: 2B -> 3B under bytes.ToLower), 16x İ (U+0130: 2B -> 3B),
	// Ω (U+2126: 3B -> 2B), plus raw invalid UTF-8 bytes (1B -> 3B U+FFFD under bytes.ToLower).
	prefix.WriteString(strings.Repeat("Ⱥ", 16))
	prefix.WriteString(strings.Repeat("İ", 16))
	prefix.WriteString(strings.Repeat("Ω", 4))
	prefix.Write([]byte{0xff, 0xfe, 0x80, 0xc3, 0x28, 0xed, 0xa0, 0x80})
	prefix.WriteString("</div>")

	suffix := []byte("</BoDy></html>")

	t.Run("small HTML with Unicode expansion and invalid UTF-8", func(t *testing.T) {
		raw := append(append([]byte(nil), prefix.Bytes()...), suffix...)
		got := injectBeforeBodyClose(raw, snippet)

		want := make([]byte, 0, len(raw)+len(snippet))
		want = append(want, prefix.Bytes()...)
		want = append(want, snippet...)
		want = append(want, suffix...)
		if !bytes.Equal(got, want) {
			t.Fatalf("exact byte-offset mismatch:\ngot  len=%d\nwant len=%d", len(got), len(want))
		}
	})

	t.Run("4 MiB HTML with Unicode expansion and invalid UTF-8", func(t *testing.T) {
		var large bytes.Buffer
		large.Grow(4 << 20)
		large.Write(prefix.Bytes())
		pad := (4 << 20) - large.Len() - len(suffix)
		if pad > 0 {
			large.Write(bytes.Repeat([]byte{'x'}, pad))
		}
		beforeClose := append([]byte(nil), large.Bytes()...)
		large.Write(suffix)
		raw := large.Bytes()

		got := injectBeforeBodyClose(raw, snippet)
		idx := len(beforeClose)
		if !bytes.Equal(got[:idx], beforeClose) {
			t.Fatalf("prefix bytes modified before </BoDy>")
		}
		if !bytes.Equal(got[idx:idx+len(snippet)], []byte(snippet)) {
			t.Fatalf("snippet not inserted at exact 0-byte offset before </BoDy>")
		}
		if !bytes.Equal(got[idx+len(snippet):], suffix) {
			t.Fatalf("suffix bytes modified after snippet")
		}
	})

	t.Run("injects before last closing body tag and appends when absent", func(t *testing.T) {
		multi := []byte(`<html><body><script>var s="</body>";</script></BODY></html>`)
		got := injectBeforeBodyClose(multi, snippet)
		lastIdx := bytes.LastIndex(multi, []byte("</BODY>"))
		if !bytes.Equal(got[lastIdx:lastIdx+len(snippet)], []byte(snippet)) {
			t.Fatalf("expected injection before last </BODY>, got %q", string(got))
		}

		noBody := []byte(`<html><div>no-body</div></html>`)
		gotNoBody := injectBeforeBodyClose(noBody, snippet)
		if !bytes.HasSuffix(gotNoBody, []byte(snippet)) {
			t.Fatalf("expected snippet appended when </body> absent")
		}
	})
}

func TestExtractCSPNonce_DirectivePriority(t *testing.T) {
	t.Run("CSP directive priority and validation", func(t *testing.T) {
		cases := []struct {
			name    string
			headers http.Header
			want    string
		}{
			{
				name: "ignores style-src before script-src",
				headers: http.Header{
					"Content-Security-Policy": {
						"style-src 'self' 'nonce-StyleNonce1'; script-src 'self' 'nonce-ScriptNonce2'",
					},
				},
				want: "ScriptNonce2",
			},
			{
				name: "script-src-elem takes priority over script-src and default-src",
				headers: http.Header{
					"Content-Security-Policy": {
						"default-src 'nonce-Default0'; script-src 'nonce-Script1'; script-src-elem 'nonce-Elem2'",
					},
				},
				want: "Elem2",
			},
			{
				name: "falls back to default-src when script-src absent",
				headers: http.Header{
					"Content-Security-Policy": {
						"style-src 'nonce-Style0'; img-src 'self'; default-src 'self' 'nonce-DefaultFallback=='",
					},
				},
				want: "DefaultFallback==",
			},
			{
				name: "style-src only returns empty",
				headers: http.Header{
					"Content-Security-Policy": {
						"style-src 'self' 'nonce-StyleOnly'",
					},
				},
				want: "",
			},
			{
				name: "case-insensitive prefix preserves nonce value case",
				headers: http.Header{
					"Content-Security-Policy": {
						"SCRIPT-SRC 'NONCE-AbCdEf123+/'",
					},
				},
				want: "AbCdEf123+/",
			},
			{
				name: "rejects empty and malformed nonce tokens",
				headers: http.Header{
					"Content-Security-Policy": {
						`script-src 'nonce-' 'nonce-bad"q' 'nonce-bad'q' nonce-unquoted 'nonce-ValidOne'`,
					},
				},
				want: "ValidOne",
			},
			{
				name: "multi-header and comma-separated policies respect priority",
				headers: http.Header{
					"Content-Security-Policy": {
						"style-src 'nonce-StyleA', default-src 'nonce-DefaultB'",
						"script-src 'nonce-ScriptC', script-src-elem 'nonce-ElemD'",
					},
				},
				want: "ElemD",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := extractCSPNonceFromHeaders(tc.headers)
				if got != tc.want {
					t.Fatalf("extractCSPNonceFromHeaders() = %q, want %q", got, tc.want)
				}
			})
		}

		if got := extractCSPNonce("style-src 'nonce-No'; script-src 'nonce-Yes=='"); got != "Yes==" {
			t.Fatalf("extractCSPNonce wrapper = %q, want %q", got, "Yes==")
		}
	})

	t.Run("SSE Accept requests are skipped", func(t *testing.T) {
		sseCases := [][]string{
			{"text/event-stream"},
			{"text/html, text/event-stream"},
			{"text/html", "text/event-stream"},
			{"TEXT/HTML", "application/json, Text/Event-Stream"},
		}
		for _, accepts := range sseCases {
			req := httptest.NewRequest(http.MethodGet, "http://example.com/admin/accounts", nil)
			for _, a := range accepts {
				req.Header.Add("Accept", a)
			}
			if isEligibleHTMLRequest(req) {
				t.Fatalf("expected SSE Accept %v to be skipped", accepts)
			}
		}

		htmlReq := httptest.NewRequest(http.MethodGet, "http://example.com/admin/accounts", nil)
		htmlReq.Header.Set("Accept", "text/html,application/xhtml+xml")
		if !isEligibleHTMLRequest(htmlReq) {
			t.Fatalf("expected standard text/html navigation to remain eligible")
		}
	})
}

var benchInjectSink []byte

func buildOversizedFExtraGzipHeader() []byte {
	const xlen = 65535
	out := make([]byte, 0, 12+xlen+4)
	// ID1=0x1f, ID2=0x8b, CM=8 (deflate), FLG=0x04 (FEXTRA), MTIME=0, XFL=0, OS=0xff
	out = append(out, 0x1f, 0x8b, 0x08, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff)
	// XLEN = 65535 (little-endian 0xff, 0xff) -> 12 + 65535 = 65547 > maxGzipReplayBytes (65536)
	out = append(out, 0xff, 0xff)
	out = append(out, bytes.Repeat([]byte{'e'}, xlen)...)
	out = append(out, 't', 'a', 'i', 'l')
	return out
}

func TestProxy_OversizedGzipFExtra_HitsReplayLimitExceeded(t *testing.T) {
	payload := buildOversizedFExtraGzipHeader()

	// 1. Direct verification that compress/gzip genuinely triggers errGzipReplayLimitExceeded.
	br := bufio.NewReaderSize(bytes.NewReader(payload), gzipPeekBufSize)
	rec := &recordingByteReader{
		src:            br,
		limit:          maxGzipReplayBytes,
		failOnOverflow: true,
	}
	_, gzErr := gzip.NewReader(rec)
	if !errors.Is(gzErr, errGzipReplayLimitExceeded) {
		t.Fatalf("expected gzip.NewReader to hit errGzipReplayLimitExceeded, got %v", gzErr)
	}
	if !rec.overflowed {
		t.Fatalf("expected rec.overflowed=true after hitting >64 KiB FEXTRA header")
	}
	if rec.srcErr != nil {
		t.Fatalf("expected rec.srcErr=nil on replay cap overflow, got %v", rec.srcErr)
	}

	// 2. End-to-end readHTMLBody verification: skips injection and replays full payload losslessly.
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":     {"text/html; charset=utf-8"},
			"Content-Encoding": {"gzip"},
		},
		Body: io.NopCloser(bytes.NewReader(payload)),
	}
	body, decompressed, skip, err := readHTMLBody(resp, nil)
	if err != nil {
		t.Fatalf("readHTMLBody returned unexpected error on oversized FEXTRA header: %v", err)
	}
	if !skip || decompressed || body != nil {
		t.Fatalf("expected (nil, false, true, nil), got (len=%d, decompressed=%v, skip=%v)", len(body), decompressed, skip)
	}
	replayed, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("failed reading replayed body: %v", err)
	}
	if !bytes.Equal(replayed, payload) {
		t.Fatalf("replayed body mismatch: got len=%d want len=%d", len(replayed), len(payload))
	}
}

type errAfterPrefixReadCloser struct {
	prefix []byte
	err    error
	closed bool
}

func (r *errAfterPrefixReadCloser) Read(p []byte) (int, error) {
	if len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		return n, nil
	}
	return 0, r.err
}

func (r *errAfterPrefixReadCloser) Close() error {
	r.closed = true
	return nil
}

func TestReadHTMLBody_UpstreamUnexpectedEOFNotMasked(t *testing.T) {
	t.Run("ErrUnexpectedEOF during gzip Peek(2) returns error", func(t *testing.T) {
		src := &errAfterPrefixReadCloser{
			prefix: []byte{0x1f},
			err:    io.ErrUnexpectedEOF,
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type":     {"text/html; charset=utf-8"},
				"Content-Encoding": {"gzip"},
			},
			Body: src,
		}
		_, _, skip, err := readHTMLBody(resp, nil)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF from Peek(2) truncation, got err=%v skip=%v", err, skip)
		}
		if skip {
			t.Fatalf("truncated upstream stream must NOT be silently skipped as 200 OK")
		}
		if !src.closed {
			t.Fatalf("expected upstream body to be closed on Peek(2) truncation error")
		}
	})

	t.Run("ErrUnexpectedEOF during gzip header read returns error", func(t *testing.T) {
		src := &errAfterPrefixReadCloser{
			prefix: []byte{0x1f, 0x8b, 0x08, 0x00, 0x00},
			err:    io.ErrUnexpectedEOF,
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type":     {"text/html; charset=utf-8"},
				"Content-Encoding": {"gzip"},
			},
			Body: src,
		}
		_, _, skip, err := readHTMLBody(resp, nil)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF from gzip header truncation, got err=%v skip=%v", err, skip)
		}
		if skip {
			t.Fatalf("truncated upstream gzip header must NOT be silently skipped as 200 OK")
		}
		if !src.closed {
			t.Fatalf("expected upstream body to be closed on gzip header truncation error")
		}
	})

	t.Run("corrupt gzip payload beyond 64 KiB replay cap returns read error", func(t *testing.T) {
		// Build a valid gzip stream whose compressed size exceeds 64 KiB (using incompressible
		// pseudo-random bytes so compressed output > 64 KiB while decompressed < 4 MiB),
		// then corrupt the trailing CRC/deflate bytes.
		raw := make([]byte, 128<<10)
		var state uint64 = 0x9e3779b97f4a7c15
		for i := range raw {
			state = state*6364136223846793005 + 1442695040888963407
			raw[i] = byte(state >> 56)
		}
		var gzBuf bytes.Buffer
		gzw := gzip.NewWriter(&gzBuf)
		if _, err := gzw.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := gzw.Close(); err != nil {
			t.Fatal(err)
		}
		corrupted := append([]byte(nil), gzBuf.Bytes()...)
		if len(corrupted) <= maxGzipReplayBytes+16 {
			t.Fatalf("fixture compressed size %d must exceed %d", len(corrupted), maxGzipReplayBytes)
		}
		// Corrupt the gzip CRC32 trailer at the end of the >64 KiB compressed stream.
		corrupted[len(corrupted)-5] ^= 0xff

		src := &errAfterPrefixReadCloser{
			prefix: corrupted,
			err:    io.EOF,
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type":     {"text/html; charset=utf-8"},
				"Content-Encoding": {"gzip"},
			},
			Body: src,
		}
		_, _, skip, err := readHTMLBody(resp, nil)
		if err == nil || skip {
			t.Fatalf("expected error (skip=false) for >64 KiB mid-stream corrupt gzip, got err=%v skip=%v", err, skip)
		}
		if !src.closed {
			t.Fatalf("expected upstream body to be closed on >64 KiB corrupt gzip error")
		}
	})
}

func TestProxy_EdgeHardening_PathMediaTypeAndCSP3(t *testing.T) {
	t.Run("path eligibility checked before upstream base path join and segment-boundary prefixes", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<html><body>page:`+r.URL.Path+`</body></html>`)
		}))
		defer upstream.Close()

		provider := &mockAssetProvider{
			assets: []plugin.FrontendAssets{{
				ID:     "account-quality",
				CSSURL: "/plugins/account-quality/assets/loader.css?v=1.5.0",
				JSURL:  "/plugins/account-quality/assets/loader.js?v=1.5.0",
			}},
		}
		// Upstream base path starts with /api/sub2api — incoming /admin/accounts must STILL be eligible!
		rp, err := NewReverseProxy(upstream.URL+"/api/sub2api", provider, nil)
		if err != nil {
			t.Fatal(err)
		}
		gateway := httptest.NewServer(rp)
		defer gateway.Close()

		mustInject := []string{"/admin/accounts", "/health-dashboard", "/metrics-overview", "/responses-ui"}
		for _, p := range mustInject {
			req, _ := http.NewRequest(http.MethodGet, gateway.URL+p, nil)
			req.Header.Set("Accept", "text/html")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET %s failed: %v", p, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if !strings.Contains(string(body), "data-s2p-plugin-js") {
				t.Fatalf("expected HTML injection on %s (upstream base /api/sub2api), got: %s", p, string(body))
			}
		}

		mustSkip := []string{"/health", "/health/live", "/metrics", "/metrics/prom", "/responses", "/responses/123", "/api", "/api/v1/x"}
		for _, p := range mustSkip {
			req, _ := http.NewRequest(http.MethodGet, gateway.URL+p, nil)
			req.Header.Set("Accept", "text/html")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET %s failed: %v", p, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if strings.Contains(string(body), "data-s2p-plugin-js") {
				t.Fatalf("expected NO injection on skipped path %s, got: %s", p, string(body))
			}
		}
	})

	t.Run("Content-Type uses mime.ParseMediaType instead of substring match", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/plain-tricky":
				w.Header().Set("Content-Type", `text/plain; note="text/html"`)
				_, _ = io.WriteString(w, `<html><body>plain-text</body></html>`)
			case "/real-html":
				w.Header().Set("Content-Type", `TEXT/HTML; charset=utf-8`)
				_, _ = io.WriteString(w, `<html><body>real-html</body></html>`)
			}
		}))
		defer upstream.Close()

		provider := &mockAssetProvider{
			assets: []plugin.FrontendAssets{{
				ID:    "account-quality",
				JSURL: "/plugins/account-quality/assets/loader.js?v=1.5.0",
			}},
		}
		rp, err := NewReverseProxy(upstream.URL, provider, nil)
		if err != nil {
			t.Fatal(err)
		}
		gateway := httptest.NewServer(rp)
		defer gateway.Close()

		reqPlain, _ := http.NewRequest(http.MethodGet, gateway.URL+"/plain-tricky", nil)
		reqPlain.Header.Set("Accept", "text/html")
		respPlain, err := http.DefaultClient.Do(reqPlain)
		if err != nil {
			t.Fatal(err)
		}
		plainBody, _ := io.ReadAll(respPlain.Body)
		_ = respPlain.Body.Close()
		if strings.Contains(string(plainBody), "data-s2p-plugin-js") {
			t.Fatalf("text/plain with note=\"text/html\" must NOT be injected, got: %s", string(plainBody))
		}

		reqHTML, _ := http.NewRequest(http.MethodGet, gateway.URL+"/real-html", nil)
		reqHTML.Header.Set("Accept", "text/html")
		respHTML, err := http.DefaultClient.Do(reqHTML)
		if err != nil {
			t.Fatal(err)
		}
		htmlBody, _ := io.ReadAll(respHTML.Body)
		_ = respHTML.Body.Close()
		if !strings.Contains(string(htmlBody), "data-s2p-plugin-js") {
			t.Fatalf("TEXT/HTML must be injected, got: %s", string(htmlBody))
		}
	})

	t.Run("CSP3 base64-value charset validation and duplicate directive handling", func(t *testing.T) {
		cases := []struct {
			name string
			csp  string
			want string
		}{
			{
				name: "accepts valid base64 and base64url characters",
				csp:  "script-src 'nonce-Az09+/=_-'",
				want: "Az09+/=_-",
			},
			{
				name: "rejects non-base64 chars and selects next valid token",
				csp:  "script-src 'nonce-bad<tag>' 'nonce-bad$val' 'nonce-bad:colon' 'nonce-Good_Token-12=='",
				want: "Good_Token-12==",
			},
			{
				name: "duplicate directive in same policy ignored when first has no nonce",
				csp:  "script-src 'self'; script-src 'nonce-IgnoredDup'",
				want: "",
			},
			{
				name: "duplicate directive in same policy ignored when first has nonce",
				csp:  "script-src 'nonce-FirstWins'; script-src 'nonce-SecondIgnored'",
				want: "FirstWins",
			},
			{
				name: "duplicate bare directive in same policy still blocks later duplicate",
				csp:  "script-src; script-src 'nonce-IgnoredAfterBare'",
				want: "",
			},
			{
				name: "separate comma-delimited policies track directives independently",
				csp:  "script-src 'self', script-src 'nonce-SecondPolicy'",
				want: "SecondPolicy",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := extractCSPNonce(tc.csp); got != tc.want {
					t.Fatalf("extractCSPNonce(%q) = %q, want %q", tc.csp, got, tc.want)
				}
			})
		}
	})
}

func BenchmarkInjectBeforeBodyClose_4MiB(b *testing.B) {
	prefix := []byte(`<!doctype html><html><head></head><body><div id="app">`)
	suffix := []byte(`</div></body></html>`)
	payload := make([]byte, 0, maxInjectableHTMLBytes)
	payload = append(payload, prefix...)
	payload = append(payload, bytes.Repeat([]byte{'a'}, maxInjectableHTMLBytes-len(prefix)-len(suffix))...)
	payload = append(payload, suffix...)

	snippet := "\n<script defer src=\"/plugins/account-quality/assets/loader.js?v=1.5.0\" data-s2p-plugin-js=\"account-quality\"></script>\n"

	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchInjectSink = injectBeforeBodyClose(payload, snippet)
	}
}
