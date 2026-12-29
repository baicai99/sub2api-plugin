package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"sub2api-plugin-host/internal/config"
	"sub2api-plugin-host/internal/httpx"
)

const (
	defaultAuthCacheTTL    = time.Duration(config.DefaultAuthCacheTTLSeconds) * time.Second
	maxAuthCacheTTL        = time.Duration(config.MaxAuthCacheTTLSeconds) * time.Second
	maxAuthVerifyBodyBytes = 256 << 10 // 256 KiB
)

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
	ErrUpstream     = errors.New("auth upstream unavailable")
)

type cacheEntry struct {
	expiresAt time.Time
}

// Verifier validates admin credentials against Sub2API without sharing JWT secrets.
type Verifier struct {
	upstreamURL string
	ctlToken    string
	cacheTTL    time.Duration
	maxEntries  int
	client      *http.Client

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

// NewVerifier creates an Admin Auth verifier targeting Sub2API upstream.
// cacheTTL == 0 explicitly disables auth caching; negative values default to 30s;
// values above 300s are clamped to 300s.
func NewVerifier(upstreamURL, ctlToken string, cacheTTL time.Duration) *Verifier {
	if cacheTTL < 0 {
		cacheTTL = defaultAuthCacheTTL
	} else if cacheTTL > maxAuthCacheTTL {
		cacheTTL = maxAuthCacheTTL
	}
	return &Verifier{
		upstreamURL: strings.TrimRight(upstreamURL, "/"),
		ctlToken:    strings.TrimSpace(ctlToken),
		cacheTTL:    cacheTTL,
		maxEntries:  1024,
		client: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		cache: make(map[string]cacheEntry),
	}
}

// RequireAdmin wraps an http.Handler with Sub2API admin authentication.
func (v *Verifier) RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := v.VerifyRequest(r)
		if err == nil {
			next.ServeHTTP(w, r)
			return
		}
		switch {
		case errors.Is(err, ErrForbidden):
			httpx.WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin privileges required")
		case errors.Is(err, ErrUpstream):
			httpx.WriteError(w, http.StatusBadGateway, "AUTH_UPSTREAM_ERROR", "failed to verify credentials with Sub2API")
		default:
			httpx.WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "admin authentication required")
		}
	})
}

// VerifyRequest validates X-Plugin-Ctl-Token, Authorization Bearer JWT, or x-api-key.
func (v *Verifier) VerifyRequest(r *http.Request) error {
	// 1. Optional CLI control token (constant-time compare)
	if v.ctlToken != "" {
		if provided := strings.TrimSpace(r.Header.Get("X-Plugin-Ctl-Token")); provided != "" {
			if subtle.ConstantTimeCompare([]byte(provided), []byte(v.ctlToken)) == 1 {
				return nil
			}
			return ErrUnauthorized
		}
	}

	// 2. Authorization: Bearer <jwt>
	if authHeader := strings.TrimSpace(r.Header.Get("Authorization")); authHeader != "" {
		if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
			token := strings.TrimSpace(authHeader[7:])
			if token == "" {
				return ErrUnauthorized
			}
			return v.verifyBearer(r.Context(), token)
		}
	}

	// 3. x-api-key: <admin-api-key>
	if apiKey := strings.TrimSpace(r.Header.Get("x-api-key")); apiKey != "" {
		return v.verifyAPIKey(r.Context(), apiKey)
	}

	return ErrUnauthorized
}

func (v *Verifier) verifyBearer(ctx context.Context, token string) error {
	key := hashKey("bearer:" + token)
	if v.isCachedValid(key) {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.upstreamURL+"/api/v1/auth/me", nil)
	if err != nil {
		return ErrUpstream
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := v.client.Do(req)
	if err != nil {
		return ErrUpstream
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		return ErrUnauthorized
	}
	if resp.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		return ErrForbidden
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		return ErrUpstream
	}

	obj, err := readStrictJSONObject(resp)
	if err != nil {
		return ErrUpstream
	}
	if rawCode, hasCode := obj["code"]; hasCode {
		code, ok := decodeStrictJSONInt(rawCode)
		if !ok || code != 0 {
			return ErrUpstream
		}
	}

	var role string
	if rawData, ok := obj["data"]; ok && !isJSONNull(rawData) {
		var dataObj struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(rawData, &dataObj); err == nil {
			role = strings.TrimSpace(dataObj.Role)
		}
	}
	if role == "" {
		if rawRole, ok := obj["role"]; ok && !isJSONNull(rawRole) {
			var topRole string
			if err := json.Unmarshal(rawRole, &topRole); err == nil {
				role = strings.TrimSpace(topRole)
			}
		}
	}
	if !strings.EqualFold(role, "admin") {
		return ErrForbidden
	}

	v.putCache(key)
	return nil
}

func (v *Verifier) verifyAPIKey(ctx context.Context, apiKey string) error {
	key := hashKey("apikey:" + apiKey)
	if v.isCachedValid(key) {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.upstreamURL+"/api/v1/admin/accounts?page=1&page_size=1", nil)
	if err != nil {
		return ErrUpstream
	}
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := v.client.Do(req)
	if err != nil {
		return ErrUpstream
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		return ErrUnauthorized
	}
	if resp.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		return ErrForbidden
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusLocked {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		return ErrUpstream
	}

	obj, err := readStrictJSONObject(resp)
	if err != nil {
		return ErrUpstream
	}

	if resp.StatusCode == http.StatusOK {
		if !isValidAdminAccounts200(obj) {
			return ErrUpstream
		}
		v.putCache(key)
		return nil
	}

	// HTTP 423 (ADMIN_COMPLIANCE_ACK_REQUIRED): only accept valid Sub2API JSON compliance lock.
	if !isValidComplianceLock423(obj) {
		return ErrUpstream
	}
	v.putCache(key)
	return nil
}

func readStrictJSONObject(resp *http.Response) (map[string]json.RawMessage, error) {
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		return nil, ErrUpstream
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAuthVerifyBodyBytes+1))
	if err != nil || len(body) == 0 || len(body) > maxAuthVerifyBodyBytes {
		return nil, ErrUpstream
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, ErrUpstream
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, ErrUpstream
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, ErrUpstream
	}
	return obj, nil
}

func isValidAdminAccounts200(obj map[string]json.RawMessage) bool {
	if len(obj) == 0 {
		return false
	}
	if rawCode, hasCode := obj["code"]; hasCode {
		code, ok := decodeStrictJSONInt(rawCode)
		if !ok || code != 0 {
			return false
		}
	}
	if rawData, ok := obj["data"]; ok && isJSONObjectOrArray(rawData) {
		return true
	}
	if rawItems, ok := obj["items"]; ok && isJSONArray(rawItems) {
		return true
	}
	return false
}

func isValidComplianceLock423(obj map[string]json.RawMessage) bool {
	if len(obj) == 0 {
		return false
	}
	hasCode := false
	code := 0
	if rawCode, ok := obj["code"]; ok {
		hasCode = true
		var validInt bool
		code, validInt = decodeStrictJSONInt(rawCode)
		if !validInt || (code != http.StatusLocked && code != 0) {
			return false
		}
	}
	// (a) Explicit Sub2API compliance lock reason (with optional code == 423 or 0 already validated above).
	if rawReason, ok := obj["reason"]; ok {
		if reason, okStr := isNonEmptyJSONString(rawReason); okStr && reason == "ADMIN_COMPLIANCE_ACK_REQUIRED" {
			return true
		}
	}
	// (b) Strict code == 423 accompanied by a non-empty trimmed JSON string in reason or message.
	if hasCode && code == http.StatusLocked {
		for _, field := range []string{"reason", "message"} {
			if raw, ok := obj[field]; ok {
				if _, okStr := isNonEmptyJSONString(raw); okStr {
					return true
				}
			}
		}
	}
	return false
}

func decodeStrictJSONInt(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	i := 0
	if trimmed[0] == '-' {
		i = 1
		if len(trimmed) == 1 {
			return 0, false
		}
	}
	for ; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(string(trimmed))
	if err != nil {
		return 0, false
	}
	return n, true
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func isJSONObjectOrArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && (trimmed[0] == '{' || trimmed[0] == '[')
}

func isNonEmptyJSONString(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	s = strings.TrimSpace(s)
	return s, s != ""
}

func isJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '['
}

func (v *Verifier) isCachedValid(key string) bool {
	if v.cacheTTL <= 0 {
		return false
	}
	now := time.Now()
	v.mu.RLock()
	entry, ok := v.cache[key]
	v.mu.RUnlock()
	if !ok {
		return false
	}
	if now.After(entry.expiresAt) {
		v.mu.Lock()
		delete(v.cache, key)
		v.mu.Unlock()
		return false
	}
	return true
}

func (v *Verifier) putCache(key string) {
	if v.cacheTTL <= 0 {
		return
	}
	now := time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.cache) >= v.maxEntries {
		for k, e := range v.cache {
			if now.After(e.expiresAt) {
				delete(v.cache, k)
			}
		}
		if len(v.cache) >= v.maxEntries {
			// Still full: clear to bound memory strictly.
			clear(v.cache)
		}
	}
	v.cache[key] = cacheEntry{expiresAt: now.Add(v.cacheTTL)}
}

func hashKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
