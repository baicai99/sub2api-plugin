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

func TestVerifyAdminAPIKey_Strict200And423Validation(t *testing.T) {
	type mockResp struct {
		status int
		body   string
	}
	cases := map[string]mockResp{
		// P1-1: 200 cases that MUST be rejected as ErrUpstreamUnreachable
		"200-code-null":         {http.StatusOK, `{"code":null,"data":{"items":[]}}`},
		"200-code-string":       {http.StatusOK, `{"code":"0","data":{"items":[]}}`},
		"200-code-float":        {http.StatusOK, `{"code":0.0,"data":{"items":[]}}`},
		"200-code-bool":         {http.StatusOK, `{"code":false,"data":{"items":[]}}`},
		"200-data-false":        {http.StatusOK, `{"code":0,"data":false}`},
		"200-data-zero":         {http.StatusOK, `{"code":0,"data":0}`},
		"200-data-empty-str":    {http.StatusOK, `{"code":0,"data":""}`},
		"200-data-login-str":    {http.StatusOK, `{"data":"login required"}`},
		"200-data-null":         {http.StatusOK, `{"code":0,"data":null}`},
		"200-items-object":      {http.StatusOK, `{"code":0,"items":{}}`},
		// P1-1: 200 cases that MUST succeed
		"200-valid-obj":         {http.StatusOK, `{"code":0,"data":{"items":[]}}`},
		"200-valid-arr":         {http.StatusOK, `{"code":0,"data":[]}`},
		"200-valid-nocode-obj":  {http.StatusOK, `{"data":{"items":[]}}`},
		"200-valid-items-arr":   {http.StatusOK, `{"code":0,"items":[]}`},
		// P1-2: fake 423 cases that MUST be rejected as ErrUpstreamUnreachable (NOT ErrUpstreamComplianceLocked)
		"423-empty-obj":         {http.StatusLocked, `{}`},
		"423-code-500-foo":      {http.StatusLocked, `{"code":500,"foo":"bar"}`},
		"423-reason-bool":       {http.StatusLocked, `{"code":423,"reason":false}`},
		"423-msg-blank":         {http.StatusLocked, `{"code":423,"message":"   "}`},
		"423-error-only":        {http.StatusLocked, `{"error":"locked"}`},
		"423-code-null-reason":  {http.StatusLocked, `{"code":null,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`},
		"423-code-500-ack":      {http.StatusLocked, `{"code":500,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`},
		"423-code-str":          {http.StatusLocked, `{"code":"423","message":"locked"}`},
		// P1-2: valid Sub2API 423 cases that MUST return ErrUpstreamComplianceLocked
		"423-valid-ack-only":    {http.StatusLocked, `{"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`},
		"423-valid-code0-ack":   {http.StatusLocked, `{"code":0,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`},
		"423-valid-code423-ack": {http.StatusLocked, `{"code":423,"reason":"ADMIN_COMPLIANCE_ACK_REQUIRED"}`},
		"423-valid-code423-msg": {http.StatusLocked, `{"code":423,"message":"compliance ack required"}`},
		"423-valid-code423-rsn": {http.StatusLocked, `{"code":423,"reason":"compliance_ack"}`},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, ok := cases[r.Header.Get("x-api-key")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.status)
		_, _ = w.Write([]byte(resp.body))
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "")
	ctx := context.Background()

	for _, k := range []string{
		"200-code-null", "200-code-string", "200-code-float", "200-code-bool",
		"200-data-false", "200-data-zero", "200-data-empty-str", "200-data-login-str",
		"200-data-null", "200-items-object",
	} {
		err := client.VerifyAdminAPIKey(ctx, k)
		if !errors.Is(err, ErrUpstreamUnreachable) {
			t.Fatalf("case %s expected ErrUpstreamUnreachable, got %v", k, err)
		}
	}

	for _, k := range []string{"200-valid-obj", "200-valid-arr", "200-valid-nocode-obj", "200-valid-items-arr"} {
		if err := client.VerifyAdminAPIKey(ctx, k); err != nil {
			t.Fatalf("case %s expected nil, got %v", k, err)
		}
	}

	for _, k := range []string{
		"423-empty-obj", "423-code-500-foo", "423-reason-bool", "423-msg-blank",
		"423-error-only", "423-code-null-reason", "423-code-500-ack", "423-code-str",
	} {
		err := client.VerifyAdminAPIKey(ctx, k)
		if !errors.Is(err, ErrUpstreamUnreachable) || errors.Is(err, ErrUpstreamComplianceLocked) {
			t.Fatalf("fake 423 case %s expected ErrUpstreamUnreachable (not ComplianceLocked), got %v", k, err)
		}
	}

	for _, k := range []string{
		"423-valid-ack-only", "423-valid-code0-ack", "423-valid-code423-ack",
		"423-valid-code423-msg", "423-valid-code423-rsn",
	} {
		err := client.VerifyAdminAPIKey(ctx, k)
		if !errors.Is(err, ErrUpstreamComplianceLocked) || !errors.Is(err, ErrUpstreamAuthFailed) {
			t.Fatalf("valid 423 case %s expected ErrUpstreamComplianceLocked, got %v", k, err)
		}
	}
}
