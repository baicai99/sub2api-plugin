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
