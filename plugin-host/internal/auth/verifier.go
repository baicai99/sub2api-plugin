package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"sub2api-plugin-host/internal/httpx"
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
func NewVerifier(upstreamURL, ctlToken string, cacheTTL time.Duration) *Verifier {
	if cacheTTL <= 0 {
		cacheTTL = 30 * time.Second
	}
	return &Verifier{
		upstreamURL: strings.TrimRight(upstreamURL, "/"),
		ctlToken:    strings.TrimSpace(ctlToken),
		cacheTTL:    cacheTTL,
		maxEntries:  1024,
		client: &http.Client{
			Timeout: 5 * time.Second,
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

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode == http.StatusForbidden {
		return ErrForbidden
	}
	if resp.StatusCode != http.StatusOK {
		return ErrUpstream
	}

	var parsed struct {
		Code int `json:"code"`
		Role string `json:"role"`
		Data struct {
			Role string `json:"role"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ErrUpstream
	}
	role := parsed.Data.Role
	if role == "" {
		role = parsed.Role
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
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))

	// HTTP 200 or 423 (ADMIN_COMPLIANCE_ACK_REQUIRED) both prove admin auth succeeded.
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusLocked {
		v.putCache(key)
		return nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode == http.StatusForbidden {
		return ErrForbidden
	}
	return ErrUpstream
}

func (v *Verifier) isCachedValid(key string) bool {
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
