package alerting

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

type capturedWebhook struct {
	mu      sync.Mutex
	batches []map[string]any
}

func (c *capturedWebhook) add(raw []byte) {
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		c.mu.Lock()
		c.batches = append(c.batches, m)
		c.mu.Unlock()
	}
}

func (c *capturedWebhook) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.batches)
}

func (c *capturedWebhook) last() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.batches) == 0 {
		return nil
	}
	return c.batches[len(c.batches)-1]
}

func waitForCount(t *testing.T, cap *capturedWebhook, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cap.count() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d webhook deliveries, got %d", want, cap.count())
}

func TestEngine_StateMachineAggregationAndStormControl(t *testing.T) {
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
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
	disp.Start()
	defer disp.Shutdown(5 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return now }

	// Enable policy & create webhook channel.
	en := true
	cd := 30
	maxH := 5
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		Enabled:          &en,
		CooldownMinutes:  &cd,
		MaxAlertsPerHour: &maxH,
	}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if _, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Ops Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	// 1. Single-tick 25 dead accounts -> aggregated into 1 card (15 visible + overflow_count=10).
	// Also verify account_auth_dead suppresses duplicate burst_hard_error on same account!
	accs := make([]AccountSignal, 0, 25)
	for i := 1; i <= 25; i++ {
		accs = append(accs, AccountSignal{
			AccountID:              int64(i),
			Name:                   fmt.Sprintf("acc-%02d", i),
			Platform:               "anthropic",
			Status:                 "active",
			Schedulable:            true,
			ConfirmedAuthDead:      true,
			ShortAuthErrors:        4,
			BurstVisibleHardErrors: 6, // would trigger burst_hard_error if not suppressed by auth_dead
			BurstSuccesses:         0,
		})
	}
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	waitForCount(t, cap, 1, 3*time.Second)

	b1 := cap.last()
	if int(b1["total_events"].(float64)) != 25 || int(b1["overflow_count"].(float64)) != 10 {
		t.Fatalf("expected total=25 overflow=10 (no duplicate burst_hard_error), got total=%v overflow=%v",
			b1["total_events"], b1["overflow_count"])
	}
	events1 := b1["events"].([]any)
	if len(events1) != MaxBatchEvents {
		t.Fatalf("expected %d visible events, got %d", MaxBatchEvents, len(events1))
	}

	// 2. Recovery bypasses cooldown_minutes! Recover acc-01 only 1 minute later (< 30m cooldown).
	now = now.Add(1 * time.Minute)
	accs[0].ConfirmedAuthDead = false
	accs[0].ShortSuccesses = 3
	accs[0].ShortAuthErrors = 0
	accs[0].BurstVisibleHardErrors = 0
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	waitForCount(t, cap, 2, 3*time.Second)
	b2 := cap.last()
	if b2["batch_kind"] != ActionResolved {
		t.Fatalf("expected recovery batch bypassing cooldown, got batch_kind=%v", b2["batch_kind"])
	}

	// 3. Re-fire acc-01 inside cooldown (5m later) -> suppressed by cooldown_minutes!
	now = now.Add(4 * time.Minute)
	accs[0].ConfirmedAuthDead = true
	accs[0].ShortSuccesses = 0
	accs[0].ShortAuthErrors = 3
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	time.Sleep(80 * time.Millisecond)
	if cap.count() != 2 {
		t.Fatalf("expected re-fire inside cooldown to be suppressed, got count=%d", cap.count())
	}

	// 4. Test remaining 5 event types (balance_exhausted, dry-run ttft_circuit_break 3-tick confirm,
	// group_capacity_risk, burst_hard_error, auto_apply_failure).
	now = now.Add(35 * time.Minute)
	ttftMs := 19000
	gid := int64(21)
	mixSnap := HealthSnapshot{
		ObservedAt: now,
		Trigger:    "auto",
		Mode:       "dry_run", // dry_run confirm ticks test for TTFT
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{
				AccountID:          101,
				Name:               "bal-dead",
				Platform:           "openai",
				Status:             "active",
				Schedulable:        true,
				IsBalanceExhausted: true,
			},
			{
				AccountID:                    102,
				Name:                         "ttft-slow",
				Platform:                     "anthropic",
				Status:                       "active",
				Schedulable:                  true,
				SevereTTFTCircuitBreak:       true,
				ShortTTFTAvgMs:               &ttftMs,
				TTFTCircuitBreakAvgMs:        15000,
				TTFTCircuitBreakConfirmTicks: 3,
			},
			{
				AccountID:              103,
				Name:                   "burst-err",
				Platform:               "openai",
				Status:                 "active",
				Schedulable:            true,
				BurstVisibleHardErrors: 5,
				BurstSuccesses:         0,
			},
		},
		Groups: []GroupSignal{
			{
				GroupKey:            "group:21",
				GroupID:             &gid,
				DisplayName:         "Group #21",
				TotalActiveAccounts: 4,
				AvailableAccounts:   1, // <= min_available_accounts(1) & 25% < 30%
			},
		},
		AutoApplyError:      "upstream_auth_failed_401",
		AutoApplyHTTPStatus: 401,
		AutoApplyEligible:   3,
		AutoApplyApplied:    0,
		AutoApplyFailed:     3,
	}
	// Tick 1: balance + group + burst + auto_apply fire (TTFT pending_confirm=1/3).
	eng.EvaluateSnapshot(mixSnap)
	waitForCount(t, cap, 3, 3*time.Second)

	// Tick 2: TTFT pending_confirm=2/3 (no new alert).
	now = now.Add(1 * time.Minute)
	mixSnap.ObservedAt = now
	eng.EvaluateSnapshot(mixSnap)

	// Tick 3: TTFT pending_confirm=3/3 -> fires!
	now = now.Add(1 * time.Minute)
	mixSnap.ObservedAt = now
	eng.EvaluateSnapshot(mixSnap)
	waitForCount(t, cap, 4, 3*time.Second)

	// 5. Silenced window: fire new entity during silence -> NO outbound, then recover during silence -> NO phantom recovery!
	silStr := now.Add(2 * time.Hour).Format(time.RFC3339)
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		SilencedUntilSet: true,
		SilencedUntil:    &silStr,
	}); err != nil {
		t.Fatalf("set silence: %v", err)
	}
	now = now.Add(1 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 201, Name: "silenced-acc", Status: "active", Schedulable: true, ConfirmedAuthDead: true, ShortAuthErrors: 5},
		},
	})
	// Unsilence and immediately recover acc 201 -> MUST NOT emit phantom recovery because notified_in_episode==false!
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		SilencedUntilSet: true,
		SilencedUntil:    nil,
	}); err != nil {
		t.Fatalf("clear silence: %v", err)
	}
	now = now.Add(1 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 201, Name: "silenced-acc", Status: "active", Schedulable: true, ConfirmedAuthDead: false, ShortSuccesses: 4},
		},
	})
	time.Sleep(80 * time.Millisecond)
	if cap.count() != 4 {
		t.Fatalf("phantom recovery emitted for never-notified silenced entity! count=%d", cap.count())
	}

	// 6. Hourly quota persistence across Engine restart (max_alerts_per_hour = 5; 4 already used -> only 1 more allowed after restart!).
	eng2, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine restart: %v", err)
	}
	eng2.nowFunc = func() time.Time { return now }

	// 5th alert in same hour succeeds.
	now = now.Add(1 * time.Minute)
	eng2.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 301, Name: "quota-5", Status: "active", Schedulable: true, ConfirmedAuthDead: true, ShortAuthErrors: 3},
		},
	})
	waitForCount(t, cap, 5, 3*time.Second)

	// 6th alert in same hour MUST be suppressed_rate_limit!
	now = now.Add(1 * time.Minute)
	eng2.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{
			{AccountID: 302, Name: "quota-6-blocked", Status: "active", Schedulable: true, ConfirmedAuthDead: true, ShortAuthErrors: 3},
		},
	})
	time.Sleep(80 * time.Millisecond)
	if cap.count() != 5 {
		t.Fatalf("hourly quota failed to persist across restart: got count=%d, want 5", cap.count())
	}
	rlHist, err := store.ListHistory(HistoryFilter{Statuses: []string{StatusSuppressedRateLimit}})
	if err != nil || rlHist.Total < 1 {
		t.Fatalf("expected suppressed_rate_limit history entry, got total=%d err=%v", rlHist.Total, err)
	}
}

func TestEngine_HealthInspectAutoModeTTFTDryRunAndNoNeedlessWrites(t *testing.T) {
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.Start()
	defer disp.Shutdown(5 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return now }

	en := true
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{Enabled: &en})
	_, _ = eng.CreateChannel(ChannelUpsertRequest{
		Name:        "TTFT Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	})

	ttftMs := 18500
	makeSnap := func(ts time.Time) HealthSnapshot {
		return HealthSnapshot{
			ObservedAt: ts,
			Trigger:    "health_inspect",
			Mode:       "auto", // Degraded auto -> health_inspect MUST use dry-run confirm ticks!
			OpsEnabled: true,
			Accounts: []AccountSignal{{
				AccountID:                    55,
				Name:                         "slow-acc",
				Platform:                     "anthropic",
				Status:                       "active",
				Schedulable:                  true,
				SevereTTFTCircuitBreak:       true,
				CircuitBrokenByPlugin:        false,
				ShortTTFTAvgMs:               &ttftMs,
				TTFTCircuitBreakAvgMs:        15000,
				TTFTCircuitBreakConfirmTicks: 3,
			}},
		}
	}

	// Tick 1 & Tick 2: pending_confirm=1/3 and 2/3 -> no alert yet.
	eng.EvaluateSnapshot(makeSnap(now))
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(makeSnap(now))
	time.Sleep(50 * time.Millisecond)
	if cap.count() != 0 {
		t.Fatalf("expected 0 alerts before 3rd confirm tick, got %d", cap.count())
	}

	// Tick 3: pending_confirm=3/3 -> FIRES!
	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(makeSnap(now))
	waitForCount(t, cap, 1, 3*time.Second)

	// Disable ttft_circuit_break rule temporarily to verify Tick 4 does NOT increment PendingConfirmTicks or rewrite state.json.
	ruleOff := false
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{
		Rules: map[string]RulePatchInput{
			EventTTFTCircuitBreak: {Enabled: &ruleOff},
		},
	})
	beforeStat, err := os.Stat(store.StatePath())
	if err != nil {
		t.Fatalf("stat state.json: %v", err)
	}
	time.Sleep(20 * time.Millisecond)

	now = now.Add(time.Minute)
	eng.EvaluateSnapshot(makeSnap(now))

	eng.mu.Lock()
	st := eng.state.Entities[EventTTFTCircuitBreak+":account:55"]
	eng.mu.Unlock()
	if st.PendingConfirmTicks != 3 {
		t.Fatalf("expected PendingConfirmTicks capped at 3 once firing, got %d", st.PendingConfirmTicks)
	}
	afterStat, err := os.Stat(store.StatePath())
	if err != nil {
		t.Fatalf("stat state.json after tick 4: %v", err)
	}
	if !afterStat.ModTime().Equal(beforeStat.ModTime()) {
		t.Fatalf("state.json was needlessly rewritten while already firing with no state change")
	}
}

func TestEngine_BatchAggregateFalseQuotaAndQueueFullRollback(t *testing.T) {
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.Start()
	defer disp.Shutdown(5 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return now }

	en := true
	aggFalse := false
	maxH := 5
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{
		Enabled:          &en,
		BatchAggregate:   &aggFalse,
		MaxAlertsPerHour: &maxH,
	}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if _, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Unaggregated Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	// 6 dead accounts in 1 tick with BatchAggregate=false & MaxAlertsPerHour=5:
	// First 5 pass quota and enqueue; 6th hits rate limit and MUST NOT be marked NotifiedInEpisode!
	accs := make([]AccountSignal, 0, 6)
	for i := 1; i <= 6; i++ {
		accs = append(accs, AccountSignal{
			AccountID:         int64(i),
			Name:              fmt.Sprintf("acc-%d", i),
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		})
	}
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	waitForCount(t, cap, 5, 3*time.Second)

	eng.mu.Lock()
	notifiedCount := 0
	var unnotifiedID int64
	for i := 1; i <= 6; i++ {
		st := eng.state.Entities[fmt.Sprintf("%s:account:%d", EventAccountAuthDead, i)]
		if st.NotifiedInEpisode {
			notifiedCount++
		} else {
			unnotifiedID = int64(i)
		}
	}
	eng.mu.Unlock()
	if notifiedCount != 5 || unnotifiedID == 0 {
		t.Fatalf("expected exactly 5 notified & 1 unnotified entity, got notified=%d unnotifiedID=%d", notifiedCount, unnotifiedID)
	}

	// Recover the 6th (rate-limited, never-notified) account after quota resets -> MUST NOT emit phantom recovery!
	now = now.Add(65 * time.Minute)
	accs[unnotifiedID-1].ConfirmedAuthDead = false
	accs[unnotifiedID-1].ShortSuccesses = 3
	accs[unnotifiedID-1].ShortAuthErrors = 0
	// Keep the other 5 firing? No, disable cooldown reminder by advancing only 2m? Better: test with cooldown=1440m or just inspect action=resolved!
	// Even simpler: keep other 5 dead & increase cooldown to 120m first so they don't remind at +65m.
	cd120 := 120
	_, _ = eng.UpdatePolicy(PolicyUpdateRequest{CooldownMinutes: &cd120})
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts:   accs,
	})
	time.Sleep(80 * time.Millisecond)
	if cap.count() != 5 {
		t.Fatalf("phantom recovery emitted for rate-limited unqueued entity #%d! count=%d", unnotifiedID, cap.count())
	}

	// Queue-full rollback test: unstarted dispatcher filled to cap=256 -> Enqueue returns false -> quota & notifiedKeys rolled back!
	storeFull, _ := NewStore(t.TempDir())
	dispFull := NewDispatcher(storeFull, guard, logger)
	// Fill queue completely without starting workers.
	for i := 0; i < DispatchQueueCap; i++ {
		dispFull.Enqueue(DispatchJob{Channel: Channel{ID: "fill", Type: ChannelTypeWebhook}})
	}
	engFull, _ := NewEngine(storeFull, dispFull, logger)
	engFull.nowFunc = func() time.Time { return now }
	_, _ = engFull.UpdatePolicy(PolicyUpdateRequest{Enabled: &en, MaxAlertsPerHour: &maxH})
	_, _ = engFull.CreateChannel(ChannelUpsertRequest{
		Name:        "Full Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	})
	engFull.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Accounts: []AccountSignal{{
			AccountID:         901,
			Name:              "qf-acc",
			Status:            "active",
			Schedulable:       true,
			ConfirmedAuthDead: true,
			ShortAuthErrors:   3,
		}},
	})
	engFull.mu.Lock()
	hourlyLen := len(engFull.state.HourlySentTimestamps)
	qfState := engFull.state.Entities[EventAccountAuthDead+":account:901"]
	engFull.mu.Unlock()
	if hourlyLen != 0 {
		t.Fatalf("expected hourly quota rolled back to 0 on queue-full, got %d", hourlyLen)
	}
	if qfState.NotifiedInEpisode || qfState.LastNotifiedAt != nil {
		t.Fatalf("expected notifiedKeys rolled back on queue-full, got %+v", qfState)
	}
}

func TestEngine_GroupDisplayNameUpgradePreservesDedupeEpisode(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cap := &capturedWebhook{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.add(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guard, err := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	disp := NewDispatcher(store, guard, logger)
	disp.Start()
	defer disp.Shutdown(3 * time.Second)

	eng, err := NewEngine(store, disp, logger)
	if err != nil {
		t.Fatal(err)
	}
	eng.nowFunc = func() time.Time { return now }

	en := true
	cd := 60
	if _, err := eng.UpdatePolicy(PolicyUpdateRequest{Enabled: &en, CooldownMinutes: &cd}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CreateChannel(ChannelUpsertRequest{
		Name:        "Group Hook",
		Type:        ChannelTypeWebhook,
		WebhookURL:  srv.URL + "/hook",
		AuthMode:    AuthModeNone,
		MinSeverity: SeverityInfo,
	}); err != nil {
		t.Fatal(err)
	}

	gid := int64(21)
	// Tick 1: Legacy DisplayName "Group #21" fires alert
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Group #21",
			TotalActiveAccounts: 2,
			AvailableAccounts:   0,
			DeadAccounts:        2,
		}},
	})
	waitForCount(t, cap, 1, 2*time.Second)

	stateKey := EventGroupCapacityRisk + ":group:21"
	eng.mu.Lock()
	st1 := eng.state.Entities[stateKey]
	eng.mu.Unlock()
	if !st1.NotifiedInEpisode || st1.FirstFiredAt == nil {
		t.Fatalf("expected firing state with FirstFiredAt, got %+v", st1)
	}
	origFirstFired := *st1.FirstFiredAt

	// Tick 2 (5m later): DisplayName upgraded to real groups.name "Claude Pro 正式组" with SAME GroupKey "group:21"
	now = now.Add(5 * time.Minute)
	eng.EvaluateSnapshot(HealthSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       "dry_run",
		OpsEnabled: true,
		Groups: []GroupSignal{{
			GroupKey:            "group:21",
			GroupID:             &gid,
			DisplayName:         "Claude Pro 正式组",
			TotalActiveAccounts: 2,
			AvailableAccounts:   0,
			DeadAccounts:        2,
		}},
	})
	time.Sleep(60 * time.Millisecond)

	// Must NOT emit duplicate firing alert, must preserve FirstFiredAt & NotifiedInEpisode, and refresh EntityName
	if cap.count() != 1 {
		t.Fatalf("renaming group DisplayName must not reset dedupe episode or emit duplicate alert, got %d deliveries", cap.count())
	}
	eng.mu.Lock()
	st2 := eng.state.Entities[stateKey]
	eng.mu.Unlock()
	if !st2.NotifiedInEpisode || st2.FirstFiredAt == nil || !st2.FirstFiredAt.Equal(origFirstFired) {
		t.Fatalf("expected FirstFiredAt & NotifiedInEpisode preserved, got %+v", st2)
	}
	if st2.EntityName != "Claude Pro 正式组" {
		t.Fatalf("expected EntityName refreshed to real group name, got %q", st2.EntityName)
	}

	// Verify formatAccountGroupLabel prefers real group name and falls back to 分组 #N
	if got := formatAccountGroupLabel([]string{"Claude Pro 正式组"}, []int64{21}, "anthropic"); got != "Claude Pro 正式组" {
		t.Fatalf("expected real group name label, got %q", got)
	}
	if got := formatAccountGroupLabel(nil, []int64{21}, "anthropic"); got != "分组 #21" {
		t.Fatalf("expected fallback group label 分组 #21, got %q", got)
	}
}
