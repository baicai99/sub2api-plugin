package scoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sub2api-plugin-host/internal/telemetry"
)

func TestStore_AdminAPIKeyPersistenceAndMode(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	got, err := store.LoadAdminAPIKey()
	if err != nil || got != "" {
		t.Fatalf("expected empty key initially, got %q err=%v", got, err)
	}

	const secret = "admin-key-secret-12345678"
	if err := store.SaveAdminAPIKey(secret); err != nil {
		t.Fatalf("SaveAdminAPIKey failed: %v", err)
	}
	info, err := os.Stat(store.AdminAPIKeyPath())
	if err != nil {
		t.Fatalf("stat admin key file failed: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 file permissions, got %o", perm)
	}

	got, err = store.LoadAdminAPIKey()
	if err != nil || got != secret {
		t.Fatalf("expected %q, got %q err=%v", secret, got, err)
	}

	if err := store.SaveAdminAPIKey(""); err != nil {
		t.Fatalf("clear SaveAdminAPIKey failed: %v", err)
	}
	if _, err := os.Stat(store.AdminAPIKeyPath()); !os.IsNotExist(err) {
		t.Fatalf("expected secret file removed on empty save, err=%v", err)
	}
}

func TestAdminKeyHandlers_VerifySavePrecedenceRestartAndDelete(t *testing.T) {
	const (
		envKey    = "env-admin-key-0000aaaa"
		validKey  = "ui-admin-key-9999zzzz"
		lockedKey = "ui-admin-key-locked423"
		badKey    = "invalid-key-1234"
	)

	var lastPutKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey := r.Header.Get("x-api-key")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts"):
			switch gotKey {
			case validKey:
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}}`))
			case lockedKey:
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write([]byte(`{"code":423,"message":"compliance acknowledgement required"}`))
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts/"):
			lastPutKey = gotKey
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(dataDir, "config.json"))
	if err != nil {
		t.Fatalf("NewConfigStore failed: %v", err)
	}
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config failed: %v", err)
	}

	syncClient := NewSub2APIAdminClient(upstream.URL, envKey)
	svc := NewService(&mockFeatureRepo{}, store, cfgStore, syncClient, nil)
	h := NewHandler(svc, &stubEnabledChecker{enabled: true})

	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 1. Initially env key is active
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/scheduling/admin-key", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET admin-key expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), envKey) {
		t.Fatalf("GET admin-key leaked plaintext env key: %s", rec.Body.String())
	}
	var envResp struct {
		Data AdminKeyStatus `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envResp); err != nil {
		t.Fatalf("unmarshal GET admin-key: %v", err)
	}
	if !envResp.Data.Configured || envResp.Data.Source != "env" || envResp.Data.UIConfigured || !envResp.Data.EnvConfigured || !envResp.Data.AutoApplyReady {
		t.Fatalf("unexpected initial status: %+v", envResp.Data)
	}

	// 2. Reject invalid key (400 INVALID_ADMIN_KEY) and do not overwrite
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/scheduling/admin-key", bytes.NewBufferString(`{"api_key":"`+badKey+`"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid key expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if st := svc.GetAdminKeyStatus(); st.Source != "env" {
		t.Fatalf("invalid key must not overwrite active source, got %+v", st)
	}

	// 3. Save valid UI key (verifies against upstream, masks response, takes precedence over env)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/scheduling/admin-key", bytes.NewBufferString(`{"api_key":"`+validKey+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid key expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), validKey) {
		t.Fatalf("PUT admin-key leaked plaintext ui key: %s", rec.Body.String())
	}
	var putResp struct {
		Data AdminKeyStatus `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &putResp)
	if !putResp.Data.Configured || putResp.Data.Source != "ui" || !putResp.Data.UIConfigured || !putResp.Data.EnvConfigured || !putResp.Data.Verified {
		t.Fatalf("unexpected status after PUT: %+v", putResp.Data)
	}

	// Verify live priority sync uses the UI key over env key
	_, err = syncClient.ExecutePriorityPlan(context.Background(), []PriorityChangePlan{
		{AccountID: 7, OldPriority: 50, NewPriority: 10, Action: PriorityActionPromote},
	}, ForwardedAuth{}, false)
	if err != nil {
		t.Fatalf("ExecutePriorityPlan failed: %v", err)
	}
	if lastPutKey != validKey {
		t.Fatalf("expected live sync to use UI key %q, got %q", validKey, lastPutKey)
	}

	// 4. Simulated restart: new service with empty env loads persisted UI key automatically
	syncClientRestart := NewSub2APIAdminClient(upstream.URL, "")
	svcRestart := NewService(&mockFeatureRepo{}, store, cfgStore, syncClientRestart, nil)
	if !svcRestart.AutoApplyReady() {
		t.Fatalf("expected AutoApplyReady=true after reload from disk")
	}
	if st := svcRestart.GetAdminKeyStatus(); st.Source != "ui" || !st.UIConfigured {
		t.Fatalf("expected reloaded UI key status, got %+v", st)
	}

	// 5. HTTP 423 from Sub2API is rejected for auto-apply key verification (ErrUpstreamComplianceLocked)
	// and mapped to HTTP 423 ADMIN_COMPLIANCE_ACK_REQUIRED by PUT /admin-key without overwriting old key.
	if err := syncClient.VerifyAdminAPIKey(context.Background(), lockedKey); !errors.Is(err, ErrUpstreamComplianceLocked) || !errors.Is(err, ErrUpstreamAuthFailed) {
		t.Fatalf("expected 423 Locked to return ErrUpstreamComplianceLocked & ErrUpstreamAuthFailed, got %v", err)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/scheduling/admin-key", bytes.NewBufferString(`{"api_key":"`+lockedKey+`"}`)))
	if rec.Code != http.StatusLocked || !strings.Contains(rec.Body.String(), "ADMIN_COMPLIANCE_ACK_REQUIRED") {
		t.Fatalf("PUT locked key expected 423 ADMIN_COMPLIANCE_ACK_REQUIRED, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. DELETE clears UI key and falls back to env key
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/plugins/account-quality/scheduling/admin-key", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE admin-key expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var delResp struct {
		Data AdminKeyStatus `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &delResp)
	if !delResp.Data.Configured || delResp.Data.Source != "env" || delResp.Data.UIConfigured || !delResp.Data.EnvConfigured {
		t.Fatalf("expected fallback to env after DELETE, got %+v", delResp.Data)
	}

	// 7. PurgeAll clears UI key in memory and on disk
	if _, err := svcRestart.SetAdminAPIKey(context.Background(), validKey, true); err != nil {
		t.Fatalf("SetAdminAPIKey before purge failed: %v", err)
	}
	if err := svcRestart.PurgeAll(); err != nil {
		t.Fatalf("PurgeAll failed: %v", err)
	}
	if st := svcRestart.GetAdminKeyStatus(); st.Configured || st.UIConfigured {
		t.Fatalf("expected no admin key after PurgeAll, got %+v", st)
	}
}
