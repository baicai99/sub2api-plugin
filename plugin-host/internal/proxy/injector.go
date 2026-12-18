package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sub2api-plugin-host/internal/plugin"
)

const maxInjectableHTMLBytes = 4 << 20 // 4 MiB safety cap

var cspNonceRe = regexp.MustCompile(`'nonce-([^']+)'`)

type ctxKey string

const ctxKeyEligibleHTML ctxKey = "s2p_eligible_html"

// FrontendAssetProvider exposes currently enabled plugin frontend assets.
type FrontendAssetProvider interface {
	HasEnabledFrontendPlugins() bool
	EnabledFrontendAssets() []plugin.FrontendAssets
}

// NewReverseProxy creates a transparent zero-invasion reverse proxy to Sub2API
// with SSE/WebSocket pass-through and edge HTML injection for enabled plugins.
func NewReverseProxy(upstreamRawURL string, provider FrontendAssetProvider, logger *slog.Logger) (*httputil.ReverseProxy, error) {
	target, err := url.Parse(upstreamRawURL)
	if err != nil {
		return nil, fmt.Errorf("parse upstream URL: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   128,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// Keep DisableCompression=true so non-HTML API/asset traffic passes through
		// untouched without unnecessary decompress/recompress overhead, and keep
		// HTTP/1.1 upgrade behavior intact for WebSockets.
		DisableCompression: true,
	}

	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1, // Zero-buffering SSE / streaming pass-through
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			if target.Path != "" && target.Path != "/" {
				req.URL.Path = singleJoiningSlash(target.Path, req.URL.Path)
			}
			// Preserve original Host in X-Forwarded-Host if not already set.
			if req.Header.Get("X-Forwarded-Host") == "" && req.Host != "" {
				req.Header.Set("X-Forwarded-Host", req.Host)
			}
			if req.Header.Get("X-Forwarded-Proto") == "" {
				if req.TLS != nil {
					req.Header.Set("X-Forwarded-Proto", "https")
				} else {
					req.Header.Set("X-Forwarded-Proto", "http")
				}
			}
			req.Host = target.Host

			eligible := isEligibleHTMLRequest(req) && provider != nil && provider.HasEnabledFrontendPlugins()
			if eligible {
				// Strip Accept-Encoding & conditional cache headers ONLY on eligible
				// HTML navigation requests so upstream returns fresh uncompressed HTML.
				req.Header.Del("Accept-Encoding")
				req.Header.Del("If-None-Match")
				req.Header.Del("If-Modified-Since")
				*req = *req.WithContext(context.WithValue(req.Context(), ctxKeyEligibleHTML, true))
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp == nil || resp.Request == nil {
				return nil
			}
			eligible, _ := resp.Request.Context().Value(ctxKeyEligibleHTML).(bool)
			if !eligible {
				return nil
			}
			if resp.StatusCode != http.StatusOK {
				return nil
			}
			ct := strings.ToLower(resp.Header.Get("Content-Type"))
			if !strings.Contains(ct, "text/html") {
				return nil
			}
			if provider == nil {
				return nil
			}
			assets := provider.EnabledFrontendAssets()
			if len(assets) == 0 {
				return nil
			}

			bodyBytes, decompressed, skip, err := readHTMLBody(resp)
			if err != nil {
				return err
			}
			if skip {
				return nil
			}

			nonce := extractCSPNonce(resp.Header.Get("Content-Security-Policy"))
			snippet := buildInjectionSnippet(assets, nonce)
			injected := injectBeforeBodyClose(bodyBytes, snippet)

			resp.Body = io.NopCloser(bytes.NewReader(injected))
			resp.ContentLength = int64(len(injected))
			resp.Header.Set("Content-Length", strconv.Itoa(len(injected)))
			resp.Header.Del("ETag")
			resp.Header.Del("Transfer-Encoding")
			if decompressed {
				resp.Header.Del("Content-Encoding")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, proxyErr error) {
			if r.Context().Err() == context.Canceled {
				return
			}
			logger.Warn("upstream proxy error", "path", r.URL.Path, "error", proxyErr)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"code":502,"message":"upstream Sub2API unavailable","reason":"UPSTREAM_ERROR"}`))
		},
	}

	return rp, nil
}

func isEligibleHTMLRequest(req *http.Request) bool {
	if req.Method != http.MethodGet {
		return false
	}
	// Never touch WebSocket upgrades or SSE clients
	if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		return false
	}
	accept := strings.ToLower(req.Header.Get("Accept"))
	if !strings.Contains(accept, "text/html") {
		return false
	}
	return !isSkippedAPIOrAssetPath(req.URL.Path)
}

func isSkippedAPIOrAssetPath(p string) bool {
	if p == "" {
		return false
	}
	// Exact or prefix match for API / health / metrics / plugin routes
	skippedPrefixes := []string{
		"/api/",
		"/v1/",
		"/v1beta/",
		"/responses",
		"/health",
		"/metrics",
		"/plugins/",
		"/assets/",
	}
	for _, prefix := range skippedPrefixes {
		if strings.HasPrefix(p, prefix) || p == strings.TrimSuffix(prefix, "/") {
			return true
		}
	}
	// Skip static file extensions
	ext := strings.ToLower(path.Ext(p))
	switch ext {
	case ".js", ".mjs", ".css", ".map", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico", ".webp",
		".woff", ".woff2", ".ttf", ".eot", ".json", ".xml", ".txt", ".wasm", ".pdf":
		return true
	}
	return false
}

func readHTMLBody(resp *http.Response) (body []byte, decompressed bool, skip bool, err error) {
	ce := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if ce != "" && ce != "identity" && ce != "gzip" {
		// Unsupported encoding (e.g. br/zstd) — pass through unmodified rather than corrupting.
		return nil, false, true, nil
	}

	origBody := resp.Body
	var reader io.Reader = origBody
	var gz *gzip.Reader
	if ce == "gzip" {
		gz, err = gzip.NewReader(origBody)
		if err != nil {
			return nil, false, false, err
		}
		reader = gz
		decompressed = true
	}

	data, readErr := io.ReadAll(io.LimitReader(reader, maxInjectableHTMLBytes+1))
	if gz != nil {
		_ = gz.Close()
	}
	_ = origBody.Close()
	if readErr != nil {
		return nil, decompressed, false, readErr
	}
	if len(data) > maxInjectableHTMLBytes {
		// Safety cap exceeded: return body unmodified
		resp.Body = io.NopCloser(bytes.NewReader(data))
		if decompressed {
			resp.Header.Del("Content-Encoding")
			resp.ContentLength = int64(len(data))
			resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
		}
		return nil, decompressed, true, nil
	}
	return data, decompressed, false, nil
}

func extractCSPNonce(csp string) string {
	if csp == "" {
		return ""
	}
	matches := cspNonceRe.FindStringSubmatch(csp)
	if len(matches) >= 2 {
		return matches[1]
	}
	return ""
}

func buildInjectionSnippet(assets []plugin.FrontendAssets, nonce string) string {
	var sb strings.Builder
	sb.WriteString("\n")
	escapedNonce := html.EscapeString(nonce)
	for _, a := range assets {
		escapedID := html.EscapeString(a.ID)
		if a.CSSURL != "" {
			sb.WriteString(`<link rel="stylesheet" href="`)
			sb.WriteString(html.EscapeString(a.CSSURL))
			sb.WriteString(`" data-s2p-plugin-css="`)
			sb.WriteString(escapedID)
			sb.WriteString(`">`)
			sb.WriteString("\n")
		}
		if a.JSURL != "" {
			sb.WriteString(`<script defer src="`)
			sb.WriteString(html.EscapeString(a.JSURL))
			sb.WriteString(`"`)
			if escapedNonce != "" {
				sb.WriteString(` nonce="`)
				sb.WriteString(escapedNonce)
				sb.WriteString(`"`)
			}
			sb.WriteString(` data-s2p-plugin-js="`)
			sb.WriteString(escapedID)
			sb.WriteString(`"></script>`)
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func injectBeforeBodyClose(htmlBytes []byte, snippet string) []byte {
	lower := bytes.ToLower(htmlBytes)
	idx := bytes.LastIndex(lower, []byte("</body>"))
	if idx == -1 {
		out := make([]byte, 0, len(htmlBytes)+len(snippet))
		out = append(out, htmlBytes...)
		out = append(out, snippet...)
		return out
	}
	out := make([]byte, 0, len(htmlBytes)+len(snippet))
	out = append(out, htmlBytes[:idx]...)
	out = append(out, snippet...)
	out = append(out, htmlBytes[idx:]...)
	return out
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	}
	return a + b
}
