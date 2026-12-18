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
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"id":1,"role":"admin"}}`))
			case "Bearer user-jwt":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"id":2,"role":"user"}}`))
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case "/api/v1/admin/accounts":
			apiKeyCalls.Add(1)
			switch r.Header.Get("x-api-key") {
			case "admin-key-200":
				w.WriteHeader(http.StatusOK)
			case "admin-key-423":
				w.WriteHeader(http.StatusLocked) // 423 ADMIN_COMPLIANCE_ACK_REQUIRED means admin auth passed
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
