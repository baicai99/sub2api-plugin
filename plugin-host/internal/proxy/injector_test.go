package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
