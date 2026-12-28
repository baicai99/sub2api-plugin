package alerting

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/auth"
)

type stubPluginChecker struct {
	enabled atomic.Bool
}

func (s *stubPluginChecker) IsEnabled(_ string) bool {
	return s.enabled.Load()
}

func TestStore_PermissionsBackupCompactionAndSecretEdit(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Default policy is enabled:false, saved as 0644.
	pol, err := store.LoadPolicy()
	if err != nil {
		t.Fatalf("LoadPolicy default: %v", err)
	}
	if pol.Enabled {
		t.Fatalf("default policy.enabled must be false")
	}
	if err := store.SavePolicy(pol); err != nil {
		t.Fatalf("SavePolicy: %v", err)
	}
	polInfo, err := os.Stat(store.PolicyPath())
	if err != nil {
		t.Fatalf("stat policy.json: %v", err)
	}
	if polInfo.Mode().Perm() != 0o644 {
		t.Fatalf("policy.json mode = %o, want 0644", polInfo.Mode().Perm())
	}

	// 2. channels.json strictly 0600, alerts dir strictly 0700.
	if err := store.SaveChannels([]Channel{{
		ID:         "ch_perm",
		Name:       "Perm Check",
		Type:       ChannelTypeFeishu,
		Enabled:    true,
		WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/secret-token-xyz",
		Secret:     "my-secret-value",
		Events:     AllRuntimeEventTypes,
		MinSeverity: SeverityHigh,
	}}); err != nil {
		t.Fatalf("SaveChannels: %v", err)
	}
	dirInfo, err := os.Stat(store.AlertsDir())
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("alerts dir mode = %o (err=%v), want 0700", dirInfo.Mode().Perm(), err)
	}
	chInfo, err := os.Stat(store.ChannelsPath())
	if err != nil || chInfo.Mode().Perm() != 0o600 {
		t.Fatalf("channels.json mode = %o (err=%v), want 0600", chInfo.Mode().Perm(), err)
	}

	// 3. state.json corrupt recovery from state.json.bak.
	st1 := NewEmptyStateFile()
	now := time.Now().UTC()
	st1.Entities["account_auth_dead:account:42"] = EntityAlertState{
		EventType:       EventAccountAuthDead,
		EntityKey:       "account:42",
		State:           EntityStateFiring,
		LastEvaluatedAt: now,
	}
	if err := store.SaveState(st1, now); err != nil {
		t.Fatalf("SaveState #1: %v", err)
	}
	// Second save creates .bak from st1.
	st2 := st1.Clone()
	st2.HourlySentTimestamps = append(st2.HourlySentTimestamps, now)
	if err := store.SaveState(st2, now.Add(time.Second)); err != nil {
		t.Fatalf("SaveState #2: %v", err)
	}
	// Corrupt state.json.
	if err := os.WriteFile(store.StatePath(), []byte("{corrupt json!!!"), 0o644); err != nil {
		t.Fatalf("corrupt state.json: %v", err)
	}
	recovered := store.LoadState(logger)
	if recovered.Entities["account_auth_dead:account:42"].State != EntityStateFiring {
		t.Fatalf("expected recovery from state.json.bak, got %+v", recovered.Entities)
	}

	// 4. Append 1200 history entries -> atomic compaction keeps <=1000 entries and <=4MiB.
	for i := 0; i < 1200; i++ {
		if err := store.AppendHistory(HistoryEntry{
			DeliveryID:  fmt.Sprintf("dlv-%04d", i),
			Timestamp:   now.Add(time.Duration(i) * time.Second),
			EventType:   EventAccountAuthDead,
			Action:      ActionFiring,
			Severity:    SeverityCritical,
			ChannelID:   "ch_perm",
			ChannelName: "Perm Check",
			ChannelType: ChannelTypeFeishu,
			Title:       fmt.Sprintf("Alert #%d", i),
			Status:      StatusSent,
			Attempts:    1,
			HTTPStatus:  200,
		}); err != nil {
			t.Fatalf("AppendHistory #%d: %v", i, err)
		}
	}
	histInfo, err := os.Stat(store.HistoryPath())
	if err != nil {
		t.Fatalf("stat history.jsonl: %v", err)
	}
	histResp, err := store.ListHistory(HistoryFilter{Limit: 200})
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if histResp.Total > MaxHistoryEntries || histInfo.Size() > MaxHistoryBytes {
		t.Fatalf("history compaction failed: total=%d size=%d", histResp.Total, histInfo.Size())
	}
	if histResp.Entries[0].DeliveryID != "dlv-1199" {
		t.Fatalf("expected newest entry dlv-1199 first, got %s", histResp.Entries[0].DeliveryID)
	}

	// 5. HTTP Handler: PUT /channels/{id} secret preservation, clear_secret, conflict 400, masked-echo 400,
	// concurrent POST /{id}/test rate-limit 429, and plugin disabled 404.
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer hookSrv.Close()

	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	disp := NewDispatcher(store, guard, logger)
	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	plugins := &stubPluginChecker{}
	plugins.enabled.Store(true)

	mux := http.NewServeMux()
	h := NewHandler(eng, plugins)
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// Create channel via POST
	createBody := fmt.Sprintf(`{"name":"Feishu Main","type":"feishu","webhook_url":"%s/hook/real-secret-token-12345","secret":"super-sign-secret-98765"}`, hookSrv.URL)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/alerts/channels", strings.NewReader(createBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /channels status=%d body=%s", rec.Code, rec.Body.String())
	}
	var createEnv struct {
		Data ChannelView `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createEnv)
	chID := createEnv.Data.ID
	if chID == "" || !createEnv.Data.HasSecret || strings.Contains(rec.Body.String(), "super-sign-secret-98765") {
		t.Fatalf("unexpected create response or secret leaked: %s", rec.Body.String())
	}

	// PUT with empty webhook_url & secret -> MUST preserve both!
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/channels/"+chID, strings.NewReader(`{"name":"Feishu Renamed","type":"feishu"}`)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("PUT preserve secret status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	savedChs, _ := store.LoadChannels()
	var found Channel
	for _, c := range savedChs {
		if c.ID == chID {
			found = c
		}
	}
	if found.Secret != "super-sign-secret-98765" || !strings.HasSuffix(found.WebhookURL, "real-secret-token-12345") {
		t.Fatalf("PUT empty fields failed to preserve secrets: %+v", found)
	}

	// PUT echoing back masked secret -> MUST return 400!
	echoBody := fmt.Sprintf(`{"name":"Feishu Renamed","secret":%q}`, createEnv.Data.SecretMasked)
	recEcho := httptest.NewRecorder()
	mux.ServeHTTP(recEcho, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/channels/"+chID, strings.NewReader(echoBody)))
	if recEcho.Code != http.StatusBadRequest {
		t.Fatalf("PUT masked secret echo expected 400, got %d body=%s", recEcho.Code, recEcho.Body.String())
	}

	// PUT with clear_secret:true AND non-empty secret -> conflict 400!
	recConflict := httptest.NewRecorder()
	mux.ServeHTTP(recConflict, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/channels/"+chID, strings.NewReader(`{"clear_secret":true,"secret":"new-sec"}`)))
	if recConflict.Code != http.StatusBadRequest {
		t.Fatalf("PUT clear_secret+secret conflict expected 400, got %d", recConflict.Code)
	}

	// PUT with clear_secret:true only -> clears secret!
	recClear := httptest.NewRecorder()
	mux.ServeHTTP(recClear, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/channels/"+chID, strings.NewReader(`{"clear_secret":true}`)))
	if recClear.Code != http.StatusOK {
		t.Fatalf("PUT clear_secret expected 200, got %d body=%s", recClear.Code, recClear.Body.String())
	}
	savedChs, _ = store.LoadChannels()
	for _, c := range savedChs {
		if c.ID == chID && c.Secret != "" {
			t.Fatalf("expected secret cleared, got %q", c.Secret)
		}
	}

	// Concurrent POST /{id}/test -> strictly 1 succeeds (200) and 1 returns 429 TEST_RATE_LIMITED with Retry-After!
	var wg sync.WaitGroup
	codes := make([]int, 2)
	retryHeaders := make([]string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r := httptest.NewRecorder()
			mux.ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/alerts/channels/"+chID+"/test", bytes.NewReader([]byte(`{}`))))
			codes[idx] = r.Code
			retryHeaders[idx] = r.Header().Get("Retry-After")
		}(i)
	}
	wg.Wait()
	ok200, rl429 := 0, 0
	for i, c := range codes {
		if c == http.StatusOK {
			ok200++
		} else if c == http.StatusTooManyRequests {
			rl429++
			if retryHeaders[i] == "" {
				t.Errorf("429 response missing Retry-After header")
			}
		}
	}
	if ok200 != 1 || rl429 != 1 {
		t.Fatalf("concurrent double-click test expected 1x200 + 1x429, got codes=%v", codes)
	}

	// Plugin disabled -> 404 PLUGIN_DISABLED
	plugins.enabled.Store(false)
	recDis := httptest.NewRecorder()
	mux.ServeHTTP(recDis, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/alerts/config", nil))
	if recDis.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when plugin disabled, got %d", recDis.Code)
	}
}

func TestHandler_RealAuthMatrixAndFailClosed(t *testing.T) {
	// Mock Sub2API upstream auth endpoint (/api/v1/auth/me) used by auth.NewVerifier.
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/me" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer valid-admin-jwt":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"role":"admin"}}`))
		case "Bearer normal-user-jwt":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"role":"user"}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer authSrv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	plugins := &stubPluginChecker{}
	plugins.enabled.Store(true)
	verifier := auth.NewVerifier(authSrv.URL, "", 1*time.Second)

	mux := http.NewServeMux()
	NewHandler(eng, plugins).RegisterRoutes(mux, verifier.RequireAdmin)

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/plugins/account-quality/alerts/config", ""},
		{http.MethodPut, "/api/plugins/account-quality/alerts/config", `{}`},
		{http.MethodPost, "/api/plugins/account-quality/alerts/channels", `{}`},
		{http.MethodPut, "/api/plugins/account-quality/alerts/channels/ch_1", `{}`},
		{http.MethodDelete, "/api/plugins/account-quality/alerts/channels/ch_1", ""},
		{http.MethodPost, "/api/plugins/account-quality/alerts/channels/ch_1/test", `{}`},
		{http.MethodGet, "/api/plugins/account-quality/alerts/history", ""},
	}

	for _, rt := range routes {
		// 1. Missing auth -> 401 UNAUTHORIZED
		rec401 := httptest.NewRecorder()
		mux.ServeHTTP(rec401, httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body)))
		if rec401.Code != http.StatusUnauthorized || !strings.Contains(rec401.Body.String(), "UNAUTHORIZED") {
			t.Errorf("%s %s unauth: got %d %s, want 401 UNAUTHORIZED", rt.method, rt.path, rec401.Code, rec401.Body.String())
		}

		// 2. Non-admin JWT -> 403 FORBIDDEN
		req403 := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		req403.Header.Set("Authorization", "Bearer normal-user-jwt")
		rec403 := httptest.NewRecorder()
		mux.ServeHTTP(rec403, req403)
		if rec403.Code != http.StatusForbidden || !strings.Contains(rec403.Body.String(), "FORBIDDEN") {
			t.Errorf("%s %s non-admin: got %d %s, want 403 FORBIDDEN", rt.method, rt.path, rec403.Code, rec403.Body.String())
		}

		// 3. Admin JWT + plugin disabled -> 404 PLUGIN_DISABLED
		plugins.enabled.Store(false)
		req404 := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		req404.Header.Set("Authorization", "Bearer valid-admin-jwt")
		rec404 := httptest.NewRecorder()
		mux.ServeHTTP(rec404, req404)
		if rec404.Code != http.StatusNotFound || !strings.Contains(rec404.Body.String(), "PLUGIN_DISABLED") {
			t.Errorf("%s %s disabled: got %d %s, want 404 PLUGIN_DISABLED", rt.method, rt.path, rec404.Code, rec404.Body.String())
		}
		plugins.enabled.Store(true)
	}

	// 4. Fail-closed when NewHandler receives nil plugins checker.
	nilMux := http.NewServeMux()
	NewHandler(eng, nil).RegisterRoutes(nilMux, verifier.RequireAdmin)
	reqNil := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/alerts/config", nil)
	reqNil.Header.Set("Authorization", "Bearer valid-admin-jwt")
	recNil := httptest.NewRecorder()
	nilMux.ServeHTTP(recNil, reqNil)
	if recNil.Code != http.StatusNotFound || !strings.Contains(recNil.Body.String(), "PLUGIN_DISABLED") {
		t.Fatalf("NewHandler(eng, nil) must fail closed with 404 PLUGIN_DISABLED, got %d %s", recNil.Code, recNil.Body.String())
	}
}

func TestQA_Regressions_ValidationRedactionAndPersistence(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	plugins := &stubPluginChecker{}
	plugins.enabled.Store(true)
	mux := http.NewServeMux()
	NewHandler(eng, plugins).RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 1. DefaultPolicy P0/P1 grading alignment.
	defPol := DefaultPolicy()
	if defPol.Rules.AccountAuthDead.Severity != SeverityCritical ||
		defPol.Rules.AccountBalanceExhausted.Severity != SeverityCritical ||
		defPol.Rules.TTFTCircuitBreak.Severity != SeverityCritical ||
		defPol.Rules.GroupCapacityRisk.Severity != SeverityCritical ||
		defPol.Rules.BurstHardError.Severity != SeverityHigh ||
		defPol.Rules.AutoApplyFailure.Severity != SeverityHigh {
		t.Fatalf("DefaultPolicy severities mismatch: %+v", defPol.Rules)
	}

	// 2. Strict JSON parsing: unknown fields, top-level null, trailing tokens -> 400.
	strictCases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPut, "/api/plugins/account-quality/alerts/config", `{"enabled":true,"bogus":1}`},
		{http.MethodPut, "/api/plugins/account-quality/alerts/config", `null`},
		{http.MethodPut, "/api/plugins/account-quality/alerts/config", `{"enabled":true}{}`},
		{http.MethodPost, "/api/plugins/account-quality/alerts/channels", `{"name":"x","type":"webhook","unknown":true}`},
		{http.MethodPost, "/api/plugins/account-quality/alerts/channels", `null`},
		{http.MethodPost, "/api/plugins/account-quality/alerts/channels/ch_x/test", `{"unknown":1}`},
		{http.MethodPost, "/api/plugins/account-quality/alerts/channels/ch_x/test", `null`},
	}
	for _, tc := range strictCases {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("strict JSON %s %s body=%s: got %d, want 400", tc.method, tc.path, tc.body, rec.Code)
		}
	}

	// Verify PUT /config still cleanly accepts silenced_until (RFC3339 and null).
	sil := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	recSil := httptest.NewRecorder()
	mux.ServeHTTP(recSil, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/config", strings.NewReader(fmt.Sprintf(`{"silenced_until":%q}`, sil))))
	if recSil.Code != http.StatusOK {
		t.Fatalf("PUT /config silenced_until string failed: %d %s", recSil.Code, recSil.Body.String())
	}
	recSilNull := httptest.NewRecorder()
	mux.ServeHTTP(recSilNull, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/config", strings.NewReader(`{"silenced_until":null}`)))
	if recSilNull.Code != http.StatusOK {
		t.Fatalf("PUT /config silenced_until null failed: %d %s", recSilNull.Code, recSilNull.Body.String())
	}

	// 3. POST rejecting clear_secret:true and masked placeholders.
	recCS := httptest.NewRecorder()
	mux.ServeHTTP(recCS, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/alerts/channels",
		strings.NewReader(`{"name":"Bad","type":"feishu","webhook_url":"https://open.feishu.cn/open-apis/bot/v2/hook/abc123456","clear_secret":true}`)))
	if recCS.Code != http.StatusBadRequest {
		t.Fatalf("POST clear_secret:true expected 400, got %d", recCS.Code)
	}

	for _, badBody := range []string{
		`{"name":"M1","type":"feishu","webhook_url":"https://open.feishu.cn/open-apis/bot/v2/hook/ab****ef"}`,
		`{"name":"M2","type":"feishu","webhook_url":"https://open.feishu.cn/open-apis/bot/v2/hook/valid12345","secret":"ab****ef"}`,
		`{"name":"M3","type":"feishu","webhook_url":"https://open.feishu.cn/open-apis/bot/v2/hook/valid12345","secret":"***REDACTED***"}`,
		`{"name":"M4","type":"telegram","bot_token":"12****89:AA****YZ","chat_id":"-100123456"}`,
		`{"name":"M5","type":"telegram","bot_token":"badtoken","chat_id":"-100123456"}`,
		`{"name":"M6","type":"telegram","bot_token":"123456789:AAH_VALID_TOKEN_12345","chat_id":"-100123456","api_base_url":"https://tg.example.com?q=1"}`,
		`{"name":"M7","type":"telegram","bot_token":"123456789:AAH_VALID_TOKEN_12345","chat_id":"-100123456","api_base_url":"https://tg.example.com#frag"}`,
		`{"name":"M8","type":"telegram","bot_token":"123456789:AAH_VALID_TOKEN_12345","chat_id":"-100123456","api_base_url":"https://tg.example.com/%62ot"}`,
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/alerts/channels", strings.NewReader(badBody)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s expected 400, got %d %s", badBody, rec.Code, rec.Body.String())
		}
	}

	// 4. Telegram partial PUT preserves thread_id & PUT api_base_url:"" clears it.
	recTG := httptest.NewRecorder()
	mux.ServeHTTP(recTG, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/alerts/channels",
		strings.NewReader(`{"name":"TG Main","type":"telegram","bot_token":"123456789:AAH_SUPER_SECRET_BOT_TOKEN_XYZ","chat_id":"-100123456789","thread_id":777,"api_base_url":"https://tg-proxy.example.com"}`)))
	if recTG.Code != http.StatusCreated {
		t.Fatalf("POST telegram failed: %d %s", recTG.Code, recTG.Body.String())
	}
	var tgResp struct {
		Data ChannelView `json:"data"`
	}
	_ = json.Unmarshal(recTG.Body.Bytes(), &tgResp)
	tgID := tgResp.Data.ID
	if tgResp.Data.ThreadID != 777 || tgResp.Data.APIBaseURL != "https://tg-proxy.example.com" {
		t.Fatalf("unexpected telegram create view: %+v", tgResp.Data)
	}

	// Partial PUT (toggle enabled only) -> MUST preserve thread_id=777 and api_base_url!
	recTGPart := httptest.NewRecorder()
	mux.ServeHTTP(recTGPart, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/channels/"+tgID,
		strings.NewReader(`{"enabled":false}`)))
	if recTGPart.Code != http.StatusOK {
		t.Fatalf("partial PUT telegram failed: %d %s", recTGPart.Code, recTGPart.Body.String())
	}
	var tgPartResp struct {
		Data ChannelView `json:"data"`
	}
	_ = json.Unmarshal(recTGPart.Body.Bytes(), &tgPartResp)
	if tgPartResp.Data.ThreadID != 777 || tgPartResp.Data.APIBaseURL != "https://tg-proxy.example.com" {
		t.Fatalf("partial PUT wiped telegram fields: %+v", tgPartResp.Data)
	}

	// PUT api_base_url:"" -> clears custom api_base_url back to default "" while preserving thread_id!
	recTGClearBase := httptest.NewRecorder()
	mux.ServeHTTP(recTGClearBase, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/alerts/channels/"+tgID,
		strings.NewReader(`{"api_base_url":""}`)))
	if recTGClearBase.Code != http.StatusOK {
		t.Fatalf("PUT clear api_base_url failed: %d %s", recTGClearBase.Code, recTGClearBase.Body.String())
	}
	var tgCleared struct {
		Data ChannelView `json:"data"`
	}
	_ = json.Unmarshal(recTGClearBase.Body.Bytes(), &tgCleared)
	if tgCleared.Data.APIBaseURL != "" || tgCleared.Data.ThreadID != 777 {
		t.Fatalf("expected api_base_url cleared & thread_id preserved, got %+v", tgCleared.Data)
	}

	// 5. MaskWebhookURL bare query token & MaskSecret tightened short lengths.
	bareMasked := MaskWebhookURL("https://hooks.example.com/notify?my_bare_secret_token_999&k=short8ch")
	if strings.Contains(bareMasked, "my_bare_secret_token") || strings.Contains(bareMasked, "short8ch") {
		t.Fatalf("bare query token or short secret leaked in MaskWebhookURL: %s", bareMasked)
	}
	if MaskSecret("12345678") != "****" || MaskSecret("123456789") != "12****89" || MaskSecret("1234567890") != "12****90" || MaskSecret("12345678901") != "1234****8901" {
		t.Fatalf("MaskSecret bounds unexpected: 8=%q 9=%q 10=%q 11=%q",
			MaskSecret("12345678"), MaskSecret("123456789"), MaskSecret("1234567890"), MaskSecret("12345678901"))
	}

	// 6. ChannelSecrets & SanitizeText comprehensive redaction (path token, \u0026, Telegram secret half).
	chSec := Channel{
		Type:       ChannelTypeFeishu,
		WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/path-secret-token-xyz?bare_tok_12345&foo=val_secret_789",
		BotToken:   "123456789:AAH_SUPER_SECRET_BOT_TOKEN_XYZ",
	}
	secrets := ChannelSecrets(chSec)
	rawLog := `failed on path-secret-token-xyz bare_tok_12345 val_secret_789 AAH_SUPER_SECRET_BOT_TOKEN_XYZ https://x.test/s?access_token=abc111\u0026sign=def222\u0026apikey=ghi333`
	cleanLog := SanitizeText(rawLog, secrets...)
	for _, leak := range []string{"path-secret-token-xyz", "bare_tok_12345", "val_secret_789", "AAH_SUPER_SECRET_BOT_TOKEN_XYZ", "abc111", "def222", "ghi333"} {
		if strings.Contains(cleanLog, leak) {
			t.Errorf("secret %q leaked in SanitizeText output: %s", leak, cleanLog)
		}
	}

	// 7. Feishu & DingTalk HTTP 200 with non-JSON body MUST be rejected (Success:false, Retryable:false).
	for _, chType := range []string{ChannelTypeFeishu, ChannelTypeDingTalk} {
		for _, body := range [][]byte{[]byte("<html><body>WAF Blocked</body></html>"), []byte("")} {
			chk := VerifyChannelResponse(chType, http.StatusOK, body)
			if chk.Success || chk.Retryable {
				t.Errorf("%s HTTP 200 non-JSON %q expected Success=false Retryable=false, got %+v", chType, string(body), chk)
			}
		}
	}

	// 8. state.json containing JSON `null` recovers from state.json.bak.
	stStore, _ := NewStore(t.TempDir())
	now := time.Now().UTC()
	stValid := NewEmptyStateFile()
	stValid.Entities["account_auth_dead:account:99"] = EntityAlertState{
		EventType:       EventAccountAuthDead,
		EntityKey:       "account:99",
		State:           EntityStateFiring,
		LastEvaluatedAt: now,
	}
	if err := stStore.SaveState(stValid, now); err != nil {
		t.Fatalf("SaveState 1: %v", err)
	}
	if err := stStore.SaveState(stValid, now.Add(time.Second)); err != nil {
		t.Fatalf("SaveState 2: %v", err)
	}
	if err := os.WriteFile(stStore.StatePath(), []byte("null\n"), 0o644); err != nil {
		t.Fatalf("write null state.json: %v", err)
	}
	recState := stStore.LoadState(logger)
	if recState.Entities["account_auth_dead:account:99"].State != EntityStateFiring {
		t.Fatalf("expected JSON null state.json to recover from .bak, got %+v", recState.Entities)
	}
}
