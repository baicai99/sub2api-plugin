package telemetry

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type stubPluginChecker struct {
	enabled bool
}

func (s *stubPluginChecker) IsEnabled(string) bool { return s.enabled }

func TestPutConfig_AtomicUnderLockNoLostUpdate(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "account-quality.json")
	store, err := NewConfigStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(nil, store)

	// 1. Fail-closed when plugins checker is nil -> 404 PLUGIN_DISABLED
	nilMux := http.NewServeMux()
	NewHandler(svc, nil).RegisterRoutes(nilMux, func(next http.Handler) http.Handler { return next })
	rec := httptest.NewRecorder()
	nilMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", strings.NewReader(`{"auto_refresh_seconds":30}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected fail-closed 404 when plugins checker is nil, got %d (%s)", rec.Code, rec.Body.String())
	}

	mux := http.NewServeMux()
	NewHandler(svc, &stubPluginChecker{enabled: true}).RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 2. >256 KiB body -> 413 REQUEST_BODY_TOO_LARGE
	oversize := `{"default_window":"` + strings.Repeat("a", 260<<10) + `"}`
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", strings.NewReader(oversize)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >256KiB config body, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. Empty / null / trailing JSON -> 400 INVALID_JSON
	for _, bad := range []string{"", "null", `{"auto_refresh_seconds":30}{}`} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", strings.NewReader(bad)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad body %q: expected 400, got %d (%s)", bad, rec.Code, rec.Body.String())
		}
	}

	// 4. Concurrent partial PUT /config (auto_refresh_seconds) + concurrent ConfigStore.Update (PinnedAccountIDs & Mode)
	//    Zero lost updates under -race!
	var wg sync.WaitGroup
	errCh := make(chan error, 30)
	for i := 0; i < 15; i++ {
		id := int64(100 + i)
		wg.Add(1)
		go func(accID int64) {
			defer wg.Done()
			_, err := store.Update(func(cfg *AccountQualityConfig) {
				sc := cfg.EffectiveScoring()
				sc.Scheduling.Mode = "dry_run"
				sc.Scheduling.PinnedAccountIDs = append(sc.Scheduling.PinnedAccountIDs, accID)
				cfg.Scoring = &sc
			})
			if err != nil {
				errCh <- err
			}
		}(id)
	}
	for i := 0; i < 15; i++ {
		sec := 30 + i
		wg.Add(1)
		go func(s int) {
			defer wg.Done()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", strings.NewReader(fmt.Sprintf(`{"auto_refresh_seconds":%d}`, s))))
			if w.Code != http.StatusOK {
				errCh <- fmt.Errorf("PUT /config %d returned %d: %s", s, w.Code, w.Body.String())
			}
		}(sec)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	got := store.Get().EffectiveScoring().Scheduling
	if got.Mode != "dry_run" || len(got.PinnedAccountIDs) != 15 {
		t.Fatalf("lost update detected under concurrent PUT /config + Update: mode=%q pinned=%v", got.Mode, got.PinnedAccountIDs)
	}
}
