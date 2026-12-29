package alerting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRace_ConcurrentOperationsPurgeAndGracefulShutdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.retryBackoffs = []time.Duration{2 * time.Millisecond}
	disp.Start()

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	en := true
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{Enabled: &en})
	var pluginEnabled atomic.Bool
	pluginEnabled.Store(true)
	eng.SetPluginEnabled(pluginEnabled.Load)
	chView, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Race Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/race",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	})
	if err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	var wg sync.WaitGroup

	// Concurrent EvaluateSnapshot producers
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				eng.EvaluateSnapshot(HealthSnapshot{
					ObservedAt: time.Now().UTC(),
					Trigger:    "health_inspect",
					Mode:       "dry_run",
					OpsEnabled: true,
					Accounts: []AccountSignal{
						{
							AccountID:         int64(workerID*100 + i),
							Name:              fmt.Sprintf("acc-%d-%d", workerID, i),
							Status:            "active",
							Schedulable:       true,
							ConfirmedAuthDead: i%2 == 0,
							ShortAuthErrors:   3,
							ShortSuccesses:    2,
						},
					},
				})
			}
		}(g)
	}

	// Concurrent config/channel updates, history reads, diagnostics, converge, and tests
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			cd := 15 + i
			_, _ = eng.UpdatePolicy(PolicyUpdateRequest{CooldownMinutes: &cd})
			_ = eng.GetConfig()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			_, _ = eng.UpdateChannel(chView.ID, ChannelUpsertRequest{Name: fmt.Sprintf("Race Hook %d", i)})
			_, _ = eng.TestChannel(context.Background(), chView.ID, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			_, _ = eng.ListHistory(HistoryFilter{Limit: 20})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			pluginEnabled.Store(i%3 != 0)
			_ = eng.Diagnostics(time.Now().UTC())
			_ = eng.IsEntityFiring(EventAutoApplyFailure, autoApplyEntityKey)
			eng.ConvergeAutoApplyFailure("race_test")
			purged := disp.PurgePending()
			eng.CancelPurgedJobs(purged)
			disp.ResetQueueDropped()
		}
		pluginEnabled.Store(true)
	}()

	wg.Wait()
	_ = disp.WaitIdle(3 * time.Second)

	// Graceful shutdown MUST drain cleanly without panic or deadlock.
	disp.Shutdown(5 * time.Second)

	// Calling Enqueue after Shutdown must NOT panic (send-on-closed-channel protection).
	if ok := disp.Enqueue(DispatchJob{Channel: Channel{ID: "after-close", Type: ChannelTypeWebhook}}); ok {
		t.Fatalf("Enqueue after Shutdown must return false")
	}

	// PurgeAll MUST completely delete PLUGIN_DATA_DIR/alerts.
	if err := eng.PurgeAll(); err != nil {
		t.Fatalf("PurgeAll: %v", err)
	}
	if _, statErr := os.Stat(store.AlertsDir()); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected alerts dir removed after PurgeAll, got statErr=%v", statErr)
	}
	if eng.IsEnabled() {
		t.Fatalf("expected engine disabled after PurgeAll")
	}
}

func TestRace_PurgeAllDoesNotRecreateAlertsDirUnderInFlightLoad(t *testing.T) {
	// Slow webhook server ensures workers and TestChannel are genuinely mid-flight when PurgeAll runs.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(40 * time.Millisecond):
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.retryBackoffs = []time.Duration{2 * time.Millisecond}
	disp.Start()

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	en := true
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{Enabled: &en})
	var pluginEnabled atomic.Bool
	pluginEnabled.Store(true)
	eng.SetPluginEnabled(pluginEnabled.Load)
	chView, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Slow Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/slow",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	})
	if err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	var wg sync.WaitGroup
	// Fire in-flight TestChannel + multiple EvaluateSnapshot calls that enqueue onto workers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = eng.TestChannel(context.Background(), chView.ID, nil)
	}()
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				eng.EvaluateSnapshot(HealthSnapshot{
					ObservedAt: time.Now().UTC(),
					Trigger:    "health_inspect",
					Mode:       "dry_run",
					OpsEnabled: true,
					Accounts: []AccountSignal{{
						AccountID:         int64(id*100 + i + 1),
						Name:              fmt.Sprintf("inflight-%d-%d", id, i),
						Status:            "active",
						Schedulable:       true,
						ConfirmedAuthDead: true,
						ShortAuthErrors:   4,
					}},
				})
				time.Sleep(2 * time.Millisecond)
			}
		}(g)
	}

	// Wait briefly so workers and TestChannel are actively mid-flight, then call PurgeAll!
	time.Sleep(15 * time.Millisecond)
	if err := eng.PurgeAll(); err != nil {
		t.Fatalf("PurgeAll: %v", err)
	}

	// Wait for all concurrent callers AND in-flight dispatcher workers to finish.
	wg.Wait()
	disp.Shutdown(5 * time.Second)

	// PLUGIN_DATA_DIR/alerts MUST NOT be recreated by any stale in-flight worker/TestChannel/EvaluateSnapshot!
	if _, statErr := os.Stat(store.AlertsDir()); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("alerts dir was recreated after PurgeAll! statErr=%v", statErr)
	}

	// Enqueue after Shutdown must NOT recreate alerts dir or write QUEUE_FULL history.
	if disp.Enqueue(DispatchJob{Channel: Channel{ID: "post-shutdown", Type: ChannelTypeWebhook}, PurgeGen: store.PurgeGen()}) {
		t.Fatalf("Enqueue after Shutdown must return false")
	}
	if _, statErr := os.Stat(store.AlertsDir()); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Enqueue after Shutdown recreated alerts dir! statErr=%v", statErr)
	}
}
