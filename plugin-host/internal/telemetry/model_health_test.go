package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadLegacyV181AccountQualityConfigAndNullReject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "account-quality.json")
	legacy := DefaultConfig()
	legacy.ModelHealth = nil
	legacy.DefaultWindow = "24h"
	legacy.ConfigVersion = 7
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewConfigStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	if cfg.DefaultWindow != "24h" || cfg.ConfigVersion != 7 || cfg.EffectiveModelHealth() != DefaultModelHealthConfig() {
		t.Fatal("legacy settings not preserved")
	}
	cfg.ModelHealth.MinSamples = 99
	if store.Get().ModelHealth.MinSamples != 5 {
		t.Fatal("shared model_health pointer")
	}
	mux := http.NewServeMux()
	NewHandler(NewService(&mockRepo{}, store), &stubEnabledChecker{enabled: true}).RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })
	put := func(body, version string, want int, reason string) {
		t.Helper()
		req := httptest.NewRequest("PUT", "/api/plugins/account-quality/config", strings.NewReader(body))
		req.Header.Set("If-Match", version)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want || !strings.Contains(w.Body.String(), reason) {
			t.Fatalf("%s got %d, want %d %s", body, w.Code, want, reason)
		}
	}
	for _, body := range []string{`{"model_health":null}`, `{"MODEL_HEALTH":null}`, `{"model_health":{"watchdog_enabled":null}}`, `{"model_health":{"unknown":true}}`, `{"model_health":{"min_samples":"3"}}`} {
		put(body, "7", 400, "INVALID_JSON")
	}
	put(`{"model_health":{"min_samples":2}}`, "7", 400, "INVALID_CONFIG")
	put(`{"model_health":{"watchdog_enabled":false}}`, `"7"`, 200, "")
	put(`{"model_health":{"min_samples":3}}`, "7", 409, "CONFIG_VERSION_CONFLICT")
	put(`{"model_health":{"min_samples":9}}`, "8", 200, "")
	if err = store.Reload(); err != nil {
		t.Fatal(err)
	}
	saved := store.Get()
	if saved.ConfigVersion != 9 || saved.ModelHealth.WatchdogEnabled || saved.ModelHealth.MinSamples != 9 || saved.DefaultWindow != "24h" {
		t.Fatal("lost partial update")
	}
}

func TestModelHealthStrictBounds(t *testing.T) {
	var cfg ModelHealthConfig
	for _, raw := range []string{"null", "{} {}", `{"interval_minutes":null}`} {
		if cfg.UnmarshalJSON([]byte(raw)) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{`{"interval_minutes":4}`, `{"window_minutes":361}`, `{"min_samples":101}`, `{"tearing_error_gap_pp":4.99}`, `{"tearing_ttft_ratio":10.01}`, `{"tearing_ttft_floor_ms":1999}`, `{"zombie_fail_streak":2}`} {
		c := DefaultModelHealthConfig()
		if err := json.Unmarshal([]byte(raw), &c); err != nil || ValidateModelHealthConfig(c) == nil {
			t.Errorf("invalid range handling for %s", raw)
		}
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		c := DefaultModelHealthConfig()
		c.TearingErrorGapPP = v
		if ValidateModelHealthConfig(c) == nil {
			t.Error("accepted nonfinite threshold")
		}
	}
}

func TestAccountDetailModelsOver10AndRecoveredCounts(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq.json"))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := decodeAccountDetailErrorsJSON(1, nil, nil, nil, []byte(`[{"model":"slow","error_count":10,"visible_error_count":10,"recovered_error_count":5}]`), nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := &mockRepo{opsEnabled: true, accounts: map[int64]AccountRuntimeRow{1: {ID: 1}}, modelErrors: bundle.Models}
	for i := 0; i < 99; i++ {
		repo.modelUsage = append(repo.modelUsage, ModelUsageRow{Model: fmt.Sprintf("m%03d", i), SuccessCount: 50})
	}
	repo.modelUsage = append(repo.modelUsage, ModelUsageRow{Model: "slow", SuccessCount: 10, TTFTSampleCount: 10, TTFTP95Ms: intPtr(10000)}, ModelUsageRow{Model: "fast", SuccessCount: 10, TTFTSampleCount: 10, TTFTP95Ms: intPtr(4000)})
	include := false
	detail, err := NewService(repo, store).GetAccountDetail(context.Background(), 1, "1h", &include)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.ModelBreakdown) != 100 {
		t.Fatalf("got %d rows", len(detail.ModelBreakdown))
	}
	m := detail.ModelBreakdown[99]
	if m.Model != "slow" || m.TotalRequests != 20 || m.VisibleErrorCount != 10 || m.RecoveredErrorCount != 5 || !slices.Equal(m.Flags, []string{"tearing_error", "tearing_latency", "silent_failover_hotspot"}) {
		t.Fatalf("bad breakdown: %+v", m)
	}
}

func TestStoredModelHealthNullRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "account-quality.json")
	if err := os.WriteFile(path, []byte(`{"model_health":null}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewConfigStore(path); err == nil {
		t.Fatal("accepted explicit null in persisted config")
	}
}
