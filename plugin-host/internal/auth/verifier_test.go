package auth

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestVerifier_BearerAPIKeyAndCtlToken(t *testing.T) {
	var meCalls atomic.Int32
	var apiKeyCalls atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/me":
			meCalls.Add(1)
			switch r.Header.Get("Authorization") {
			case "Bearer admin-jwt":
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"id":1,"role":"admin"}}`))
			case "Bearer user-jwt":
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"id":2,"role":"user"}}`))
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case "/api/v1/admin/accounts":
			apiKeyCalls.Add(1)
			switch r.Header.Get("x-api-key") {
			case "admin-key-200":
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"items":[]}}`))
			case "admin-key-423":
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusLocked) // 423 ADMIN_COMPLIANCE_ACK_REQUIRED means admin auth passed
				_, _ = w.Write([]byte(`{"code":423,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED","message":"compliance acknowledgement required"}`))
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		}
	}))
	defer upstream.Close()

	v := NewVerifier(upstream.URL, "secret-ctl-token", 30*time.Second)
	protected := v.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. No auth -> 401
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}

	// 2. Admin Bearer JWT -> 200 and cached on second call
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
		req.Header.Set("Authorization", "Bearer admin-jwt")
		rec = httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for admin JWT, got %d", rec.Code)
		}
	}
	if meCalls.Load() != 1 {
		t.Fatalf("expected auth cache to limit /auth/me to 1 call, got %d", meCalls.Load())
	}

	// 3. Regular user Bearer JWT -> 403
	req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
	req.Header.Set("Authorization", "Bearer user-jwt")
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin user, got %d", rec.Code)
	}

	// 4. x-api-key returning 200 or 423 -> 200
	for _, key := range []string{"admin-key-200", "admin-key-423"} {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
		req.Header.Set("x-api-key", key)
		rec = httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for api key %q, got %d", key, rec.Code)
		}
	}

	// 5. X-Plugin-Ctl-Token matches -> 200; wrong -> 401
	req = httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
	req.Header.Set("X-Plugin-Ctl-Token", "secret-ctl-token")
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid ctl token, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
	req.Header.Set("X-Plugin-Ctl-Token", "wrong-token")
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong ctl token, got %d", rec.Code)
	}
}

func TestVerifier_Hardening_NoRedirectStrictJSONAndZeroTTL(t *testing.T) {
	var loginHits atomic.Int32
	var apiKeyHits atomic.Int32
	var revoked atomic.Bool

	oversizedJSON := `{"code":0,"data":{"pad":"` + string(make([]byte, maxAuthVerifyBodyBytes+128)) + `"}}`
	// Replace NUL bytes with 'a' so it's valid JSON, only failing the size limit.
	oversizedBytes := []byte(oversizedJSON)
	for i := range oversizedBytes {
		if oversizedBytes[i] == 0 {
			oversizedBytes[i] = 'a'
		}
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			loginHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"role":"admin","items":[]}}`))
		case "/api/v1/auth/me":
			switch r.Header.Get("Authorization") {
			case "Bearer redirect-jwt":
				http.Redirect(w, r, "/login", http.StatusFound)
			case "Bearer html-jwt":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<html><body>login</body></html>`))
			case "Bearer trailing-jwt":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":{"role":"admin"}}{"extra":1}`))
			case "Bearer bad-code-jwt":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":500,"data":{"role":"admin"}}`))
			case "Bearer valid-jwt":
				if revoked.Load() {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":{"role":"admin"}}`))
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case "/api/v1/admin/accounts":
			apiKeyHits.Add(1)
			switch r.Header.Get("x-api-key") {
			case "redirect-key":
				http.Redirect(w, r, "/login", http.StatusFound)
			case "html-200-key":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<!doctype html><html><body>SPA Login</body></html>`))
			case "empty-json-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
			case "null-data-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":null}`))
			case "bool-false-data-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":false}`))
			case "bool-true-data-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":true}`))
			case "zero-num-data-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":0}`))
			case "empty-str-data-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":""}`))
			case "login-str-data-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":"login required"}`))
			case "null-code-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":null,"data":{"items":[]}}`))
			case "array-data-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":[]}`))
			case "nonzero-code-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":401,"data":{"items":[]}}`))
			case "string-code-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":"0","data":{"items":[]}}`))
			case "array-body-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"id":1}]`))
			case "trailing-json-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":{}} {"junk":true}`))
			case "oversized-200":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(oversizedBytes)
			case "items-array-200":
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"items":[]}`))
			case "html-423":
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`<html>Locked</html>`))
			case "empty-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{}`))
			case "bad-code-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":500,"reason":"LOCKED"}`))
			case "bad-code-ack-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":500,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`))
			case "null-code-ack-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":null,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`))
			case "missing-msg-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":423,"detail":"not-standard"}`))
			case "bool-reason-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":423,"reason":false}`))
			case "whitespace-msg-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"message":"   "}`))
			case "whitespace-code-msg-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":423,"message":"   "}`))
			case "obj-error-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"error":{}}`))
			case "str-error-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"error":"locked"}`))
			case "code-error-only-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":423,"error":"locked"}`))
			case "code-zero-generic-msg-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":0,"message":"locked"}`))
			case "valid-423":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":423,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`))
			case "valid-423-reason-only":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`))
			case "valid-423-code-zero-ack":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":0,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`))
			case "valid-423-code-msg":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":423,"message":"compliance ack required"}`))
			case "revocable-key":
				if revoked.Load() {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}}`))
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		}
	}))
	defer upstream.Close()

	// 1. Default clamping checks on NewVerifier
	vNeg := NewVerifier(upstream.URL, "", -5*time.Second)
	if vNeg.cacheTTL != 30*time.Second {
		t.Fatalf("negative cacheTTL should default to 30s, got %v", vNeg.cacheTTL)
	}
	vOver := NewVerifier(upstream.URL, "", 999*time.Second)
	if vOver.cacheTTL != 300*time.Second {
		t.Fatalf("over-max cacheTTL should clamp to 300s, got %v", vOver.cacheTTL)
	}

	v := NewVerifier(upstream.URL, "", 30*time.Second)
	protected := v.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 2. All spoofed / redirected / malformed responses must return 502 and NEVER be cached.
	rejectedKeys := []string{
		"redirect-key",
		"html-200-key",
		"empty-json-200",
		"null-data-200",
		"bool-false-data-200",
		"bool-true-data-200",
		"zero-num-data-200",
		"empty-str-data-200",
		"login-str-data-200",
		"null-code-200",
		"nonzero-code-200",
		"string-code-200",
		"array-body-200",
		"trailing-json-200",
		"oversized-200",
		"html-423",
		"empty-423",
		"bad-code-423",
		"bad-code-ack-423",
		"null-code-ack-423",
		"missing-msg-423",
		"bool-reason-423",
		"whitespace-msg-423",
		"whitespace-code-msg-423",
		"obj-error-423",
		"str-error-423",
		"code-error-only-423",
		"code-zero-generic-msg-423",
	}
	for _, k := range rejectedKeys {
		before := apiKeyHits.Load()
		for attempt := 0; attempt < 2; attempt++ {
			req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
			req.Header.Set("x-api-key", k)
			rec := httptest.NewRecorder()
			protected.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("key %q attempt %d: expected 502 AUTH_UPSTREAM_ERROR, got %d (%s)", k, attempt, rec.Code, rec.Body.String())
			}
		}
		if got := apiKeyHits.Load() - before; got != 2 {
			t.Fatalf("key %q: rejected response must never be cached (expected 2 upstream hits, got %d)", k, got)
		}
	}

	if loginHits.Load() != 0 {
		t.Fatalf("verifier must never follow 3xx redirects, got %d hits on /login", loginHits.Load())
	}

	// 3. Bearer redirect / HTML / trailing JSON / bad code rejected with 502.
	for _, tok := range []string{"redirect-jwt", "html-jwt", "trailing-jwt", "bad-code-jwt"} {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("bearer %q: expected 502, got %d", tok, rec.Code)
		}
	}
	if loginHits.Load() != 0 {
		t.Fatalf("bearer verifier must never follow 3xx redirects, got %d hits on /login", loginHits.Load())
	}

	// 4. Valid items-array / array-data 200 and valid JSON 423 pass.
	for _, k := range []string{
		"items-array-200",
		"array-data-200",
		"valid-423",
		"valid-423-reason-only",
		"valid-423-code-zero-ack",
		"valid-423-code-msg",
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
		req.Header.Set("x-api-key", k)
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("key %q: expected 200, got %d (%s)", k, rec.Code, rec.Body.String())
		}
	}

	// 5. cacheTTL == 0 disables caching completely: revoked key/JWT rejected immediately on 2nd call.
	vZero := NewVerifier(upstream.URL, "", 0)
	if vZero.cacheTTL != 0 {
		t.Fatalf("expected cacheTTL == 0 to disable cache, got %v", vZero.cacheTTL)
	}
	protectedZero := vZero.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	revoked.Store(false)
	for _, hdr := range [][2]string{{"x-api-key", "revocable-key"}, {"Authorization", "Bearer valid-jwt"}} {
		req1 := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
		req1.Header.Set(hdr[0], hdr[1])
		rec1 := httptest.NewRecorder()
		protectedZero.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK {
			t.Fatalf("zero-ttl first call (%s): expected 200, got %d", hdr[0], rec1.Code)
		}
	}
	revoked.Store(true)
	for _, hdr := range [][2]string{{"x-api-key", "revocable-key"}, {"Authorization", "Bearer valid-jwt"}} {
		req2 := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
		req2.Header.Set(hdr[0], hdr[1])
		rec2 := httptest.NewRecorder()
		protectedZero.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusUnauthorized {
			t.Fatalf("zero-ttl revoked second call (%s): expected immediate 401 (0s cache), got %d", hdr[0], rec2.Code)
		}
	}
}
