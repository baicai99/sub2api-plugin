package telemetry

import (
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestR8FinanceValidationAndVersion(t *testing.T) {
	for _, n := range []float64{math.Inf(1), math.NaN(), 0, 10001} {
		f := DefaultFinOpsConfig()
		f.Guardrail.MinCostUSD = n
		if ValidateFinOpsConfig(f) == nil {
			t.Fatal(n)
		}
	}
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHandler(NewService(nil, store), &stubPluginChecker{enabled: true}).RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })
	put := func(payload string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, httptest.NewRequest("PUT", "/api/plugins/account-quality/config", strings.NewReader(payload)))
		return r
	}
	for _, raw := range []string{`{"guardrail":{"unused":1}}`, `{"guardrail":{"thin_margin_pct":15}}`, `{"watchdog":{"interval_minutes":4}}`, `{"watchdog":{"pool_daily_budget_usd":0}}`, `{"watchdog":{"group_overrides":{"group:0":{}}}}`, `{"watchdog":{"group_overrides":{"group:12":{"thin_margin_pct":20}}}}`} {
		if r := put(`{"finops":` + raw + `}`); r.Code != 400 {
			t.Fatal(raw, r.Code, r.Body)
		}
	}
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			r := put(`{"expected_config_version":1,"finops":{"guardrail":{"thin_margin_pct":8},"watchdog":{"pool_daily_budget_usd":10,"group_overrides":{"group:1":{"daily_budget_usd":50}}}}}`)
			if r.Code == 409 && !strings.Contains(r.Body.String(), "CONFIG_VERSION_CONFLICT") {
				t.Error(r.Body)
			}
			codes <- r.Code
		}()
	}
	if a, b := <-codes, <-codes; a+b != 609 {
		t.Fatal(a, b)
	}
	cfg := store.Get()
	if cfg.FinOps.Guardrail.ThinMarginPct != 8 {
		t.Fatal("missing custom guardrail")
	}
	for _, raw := range []string{`null`, `{"guardrail":null}`, `{"watchdog":null}`, `{"watchdog":{"group_overrides":null}}`} {
		t.Run(raw, func(t *testing.T) {
			r := put(`{"finops":` + raw + `, "default_window":"6h"}`)
			if r.Code != 400 || !strings.Contains(r.Body.String(), "INVALID_JSON") || !reflect.DeepEqual(cfg, store.Get()) {
				t.Errorf("invalid update %s: code %d, config changed %v", raw, r.Code, !reflect.DeepEqual(cfg, store.Get()))
			}
		})
	}
	*cfg.FinOps.Watchdog.GroupOverrides["group:1"].DailyBudgetUSD = 5
	if *store.Get().FinOps.Watchdog.GroupOverrides["group:1"].DailyBudgetUSD != 50 {
		t.Fatal("clone aliases")
	}
	if r := put(`{"finops":{"watchdog":{"pool_daily_budget_usd":null,"group_overrides":{}}}}`); r.Code != 200 {
		t.Fatal(r.Body)
	}
	w := store.Get().FinOps.Watchdog
	if len(w.GroupOverrides) != 0 || w.PoolDailyBudgetUSD != nil || w.WindowMinutes != 60 {
		t.Fatal(w)
	}
}
