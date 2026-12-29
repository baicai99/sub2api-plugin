package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"sub2api-plugin-host/internal/plugin"
)

const (
	maxInjectableHTMLBytes = 4 << 20  // 4 MiB safety cap
	maxGzipReplayBytes     = 64 << 10 // 64 KiB cap for lossless replay of malformed gzip streams
	gzipPeekBufSize        = 4096
)

var errGzipReplayLimitExceeded = errors.New("gzip replay buffer limit exceeded")

type compositeReadCloser struct {
	io.Reader
	closers []io.Closer
}

func (c *compositeReadCloser) Close() error {
	var errs []error
	for _, cl := range c.closers {
		if cl != nil {
			if err := cl.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// recordingByteReader wraps a *bufio.Reader and implements both io.Reader and
// io.ByteReader (satisfying flate.Reader) so compress/gzip does not wrap it in
// a hidden internal bufio.Reader that could consume unrecorded bytes on error.
type recordingByteReader struct {
	src            *bufio.Reader
	recorded       bytes.Buffer
	limit          int
	failOnOverflow bool
	overflowed     bool
	stopped        bool
	srcErr         error
}

func (r *recordingByteReader) Read(p []byte) (int, error) {
	if r.stopped {
		return r.src.Read(p)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.failOnOverflow {
		remaining := r.limit - r.recorded.Len()
		if remaining <= 0 {
			r.overflowed = true
			return 0, errGzipReplayLimitExceeded
		}
		if len(p) > remaining {
			p = p[:remaining]
		}
		n, err := r.src.Read(p)
		if n > 0 {
			_, _ = r.recorded.Write(p[:n])
		}
		if err != nil && !errors.Is(err, io.EOF) {
			r.srcErr = err
		}
		return n, err
	}

	n, err := r.src.Read(p)
	if n > 0 && !r.overflowed {
		if r.recorded.Len()+n <= r.limit {
			_, _ = r.recorded.Write(p[:n])
		} else {
			r.overflowed = true
			r.recorded = bytes.Buffer{}
			r.stopped = true
		}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		r.srcErr = err
	}
	return n, err
}

func (r *recordingByteReader) ReadByte() (byte, error) {
	if r.stopped {
		return r.src.ReadByte()
	}
	if r.failOnOverflow {
		if r.recorded.Len() >= r.limit {
			r.overflowed = true
			return 0, errGzipReplayLimitExceeded
		}
		b, err := r.src.ReadByte()
		if err == nil {
			_ = r.recorded.WriteByte(b)
		} else if !errors.Is(err, io.EOF) {
			r.srcErr = err
		}
		return b, err
	}

	b, err := r.src.ReadByte()
	if err == nil {
		if !r.overflowed {
			if r.recorded.Len()+1 <= r.limit {
				_ = r.recorded.WriteByte(b)
			} else {
				r.overflowed = true
				r.recorded = bytes.Buffer{}
				r.stopped = true
			}
		}
	} else if !errors.Is(err, io.EOF) {
		r.srcErr = err
	}
	return b, err
}

func (r *recordingByteReader) stop() {
	r.stopped = true
	r.recorded = bytes.Buffer{}
}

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
			origPath := req.URL.Path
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

			eligible := isEligibleHTMLRequestForPath(req, origPath) && provider != nil && provider.HasEnabledFrontendPlugins()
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
			mediaType, _, parseErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if parseErr != nil || !strings.EqualFold(mediaType, "text/html") {
				return nil
			}
			if provider == nil {
				return nil
			}
			assets := provider.EnabledFrontendAssets()
			if len(assets) == 0 {
				return nil
			}

			bodyBytes, decompressed, skip, err := readHTMLBody(resp, logger)
			if err != nil {
				return err
			}
			if skip {
				return nil
			}

			nonce := extractCSPNonceFromHeaders(resp.Header)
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
	return isEligibleHTMLRequestForPath(req, req.URL.Path)
}

func isEligibleHTMLRequestForPath(req *http.Request, reqPath string) bool {
	if req.Method != http.MethodGet {
		return false
	}
	// Never touch WebSocket upgrades or SSE clients
	if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		return false
	}
	hasHTML := false
	for _, raw := range req.Header.Values("Accept") {
		lower := strings.ToLower(raw)
		if strings.Contains(lower, "text/event-stream") {
			return false
		}
		if strings.Contains(lower, "text/html") {
			hasHTML = true
		}
	}
	if !hasHTML {
		return false
	}
	return !isSkippedAPIOrAssetPath(reqPath)
}

func isSkippedAPIOrAssetPath(p string) bool {
	if p == "" {
		return false
	}
	// Exact or path-segment prefix match for API / health / metrics / plugin routes.
	// Using p == base || strings.HasPrefix(p, base+"/") ensures sibling HTML pages
	// like /health-dashboard or /metrics-overview are NOT falsely skipped.
	skippedBases := []string{
		"/api",
		"/v1",
		"/v1beta",
		"/responses",
		"/health",
		"/metrics",
		"/plugins",
		"/assets",
	}
	for _, base := range skippedBases {
		if p == base || strings.HasPrefix(p, base+"/") {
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

// parseInjectableContentEncoding inspects all Content-Encoding header lines and
// comma-separated tokens. It permits only zero tokens, a single "identity", or
// a single "gzip". Any multiple or unsupported encoding skips injection cleanly.
func parseInjectableContentEncoding(headers http.Header) (encoding string, ok bool) {
	var tokens []string
	for _, raw := range headers.Values("Content-Encoding") {
		for _, part := range strings.Split(raw, ",") {
			tok := strings.ToLower(strings.TrimSpace(part))
			if tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	switch len(tokens) {
	case 0:
		return "", true
	case 1:
		switch tokens[0] {
		case "identity":
			return "", true
		case "gzip":
			return "gzip", true
		default:
			return "", false
		}
	default:
		return "", false
	}
}

func readHTMLBody(resp *http.Response, logger *slog.Logger) (body []byte, decompressed bool, skip bool, err error) {
	if logger == nil {
		logger = slog.Default()
	}
	if resp == nil || resp.Body == nil {
		return nil, false, true, nil
	}

	encoding, ok := parseInjectableContentEncoding(resp.Header)
	if !ok {
		// Multiple or unsupported encodings (e.g. br/zstd/gzip,br) — pass through unmodified.
		return nil, false, true, nil
	}

	origBody := resp.Body
	var reader io.Reader = origBody
	var gz *gzip.Reader
	var gzipRec *recordingByteReader
	var gzipBuf *bufio.Reader

	if encoding == "gzip" {
		br := bufio.NewReaderSize(origBody, gzipPeekBufSize)
		magic, peekErr := br.Peek(2)
		if peekErr != nil {
			if errors.Is(peekErr, io.EOF) {
				resp.Body = &compositeReadCloser{
					Reader:  br,
					closers: []io.Closer{origBody},
				}
				logger.Debug("skipping HTML injection for short/empty gzip body", "error", peekErr)
				return nil, false, true, nil
			}
			_ = origBody.Close()
			return nil, false, false, peekErr
		}
		if magic[0] != 0x1f || magic[1] != 0x8b {
			resp.Body = &compositeReadCloser{
				Reader:  br,
				closers: []io.Closer{origBody},
			}
			logger.Debug("skipping HTML injection for non-gzip magic bytes")
			return nil, false, true, nil
		}

		rec := &recordingByteReader{
			src:            br,
			limit:          maxGzipReplayBytes,
			failOnOverflow: true,
		}
		gz, err = gzip.NewReader(rec)
		if err != nil {
			if rec.srcErr != nil {
				_ = origBody.Close()
				return nil, false, false, rec.srcErr
			}
			resp.Body = &compositeReadCloser{
				Reader:  io.MultiReader(bytes.NewReader(rec.recorded.Bytes()), br),
				closers: []io.Closer{origBody},
			}
			logger.Warn("skipping HTML injection for malformed gzip header", "error", err)
			return nil, false, true, nil
		}
		rec.failOnOverflow = false
		reader = gz
		decompressed = true
		gzipRec = rec
		gzipBuf = br
	}

	data, readErr := io.ReadAll(io.LimitReader(reader, maxInjectableHTMLBytes+1))
	if readErr != nil {
		if gz != nil && gzipRec != nil && gzipRec.srcErr == nil && !gzipRec.overflowed {
			_ = gz.Close()
			resp.Body = &compositeReadCloser{
				Reader:  io.MultiReader(bytes.NewReader(gzipRec.recorded.Bytes()), gzipBuf),
				closers: []io.Closer{origBody},
			}
			logger.Warn("skipping HTML injection for corrupt gzip stream", "error", readErr)
			return nil, false, true, nil
		}
		if gz != nil && gzipRec != nil && gzipRec.overflowed && gzipRec.srcErr == nil {
			// Documented memory-safety boundary: lossless raw replay is capped at maxGzipReplayBytes (64 KiB)
			// to prevent unbounded buffering / OOM on large compressed streams. Once >64 KiB of compressed
			// input has been consumed, mid-stream gzip corruption cannot be replayed raw and returns readErr.
			logger.Warn("corrupt gzip stream exceeded replay buffer limit; cannot replay raw body",
				"limit_bytes", maxGzipReplayBytes,
				"error", readErr,
			)
		}
		if gz != nil {
			_ = gz.Close()
		}
		_ = origBody.Close()
		return nil, decompressed, false, readErr
	}

	if len(data) > maxInjectableHTMLBytes {
		if gzipRec != nil {
			gzipRec.stop()
		}
		if decompressed {
			// Stream the complete decompressed HTML without truncation or stale ETag.
			resp.Body = &compositeReadCloser{
				Reader:  io.MultiReader(bytes.NewReader(data), gz),
				closers: []io.Closer{gz, origBody},
			}
			resp.Header.Del("Content-Encoding")
			resp.Header.Del("Content-Length")
			resp.Header.Del("ETag")
			resp.Header.Del("Transfer-Encoding")
			resp.ContentLength = -1
		} else {
			// Stream the complete uncompressed HTML with original headers intact.
			resp.Body = &compositeReadCloser{
				Reader:  io.MultiReader(bytes.NewReader(data), origBody),
				closers: []io.Closer{origBody},
			}
		}
		return nil, decompressed, true, nil
	}

	if gz != nil {
		_ = gz.Close()
	}
	_ = origBody.Close()
	return data, decompressed, false, nil
}

func extractCSPNonce(csp string) string {
	if csp == "" {
		return ""
	}
	return extractCSPNonceFromHeaders(http.Header{"Content-Security-Policy": {csp}})
}

func extractCSPNonceFromHeaders(headers http.Header) string {
	var elemNonce, scriptNonce, defaultNonce string
	for _, headerVal := range headers.Values("Content-Security-Policy") {
		for _, policy := range strings.Split(headerVal, ",") {
			seenDirectives := make(map[string]struct{}, 4)
			for _, directive := range strings.Split(policy, ";") {
				fields := strings.Fields(directive)
				if len(fields) == 0 {
					continue
				}
				name := strings.ToLower(fields[0])
				if _, dup := seenDirectives[name]; dup {
					// Per CSP3 spec, duplicate directives within a single policy are ignored (first occurrence wins).
					continue
				}
				seenDirectives[name] = struct{}{}
				if len(fields) < 2 {
					continue
				}
				switch name {
				case "script-src-elem":
					if elemNonce == "" {
						elemNonce = firstCSPNonceInTokens(fields[1:])
					}
				case "script-src":
					if scriptNonce == "" {
						scriptNonce = firstCSPNonceInTokens(fields[1:])
					}
				case "default-src":
					if defaultNonce == "" {
						defaultNonce = firstCSPNonceInTokens(fields[1:])
					}
				}
			}
		}
	}
	if elemNonce != "" {
		return elemNonce
	}
	if scriptNonce != "" {
		return scriptNonce
	}
	return defaultNonce
}

func firstCSPNonceInTokens(tokens []string) string {
	for _, tok := range tokens {
		if nonce, ok := parseCSPNonceToken(tok); ok {
			return nonce
		}
	}
	return ""
}

func parseCSPNonceToken(tok string) (string, bool) {
	const prefix = "'nonce-"
	if len(tok) <= len(prefix)+1 {
		return "", false
	}
	if !strings.EqualFold(tok[:len(prefix)], prefix) || tok[len(tok)-1] != '\'' {
		return "", false
	}
	val := tok[len(prefix) : len(tok)-1]
	if !isValidCSPNonceValue(val) {
		return "", false
	}
	return val, true
}

func isValidCSPNonceValue(val string) bool {
	if val == "" {
		return false
	}
	for i := 0; i < len(val); i++ {
		c := val[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '+' && c != '/' && c != '=' && c != '_' && c != '-' {
			return false
		}
	}
	return true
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

func foldASCIIByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func lastIndexFoldASCII(haystack []byte, needle string) int {
	n := len(needle)
	if n == 0 {
		return len(haystack)
	}
	if len(haystack) < n {
		return -1
	}
	firstN := foldASCIIByte(needle[0])
	lastN := foldASCIIByte(needle[n-1])
	for i := len(haystack) - n; i >= 0; i-- {
		if foldASCIIByte(haystack[i+n-1]) != lastN || foldASCIIByte(haystack[i]) != firstN {
			continue
		}
		matched := true
		for j := 1; j < n-1; j++ {
			if foldASCIIByte(haystack[i+j]) != foldASCIIByte(needle[j]) {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func injectBeforeBodyClose(htmlBytes []byte, snippet string) []byte {
	idx := lastIndexFoldASCII(htmlBytes, "</body>")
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
