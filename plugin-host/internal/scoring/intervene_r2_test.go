package scoring

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestR2BlackoutReasonAndCredentialBoundaries(t *testing.T) {
	h := newR6(t)
	h.m.accounts[1].Schedulable = false
	handler := NewHandler(h.Service, &stubEnabledChecker{true})
	q := liveR6("manual_drain")
	q.AcknowledgeBlackoutRisk = true
	for _, q.Reason = range []string{"\u200b\u200b\u200b\u200b", "\u00ad\u202a\u2060\ufeff", "\u0080\u0081\u0082\u0083", "a b c", "abc\n", "token=x", "bearer a", "abc ***REDACTED***", strings.Repeat("token=x ", 24)} {
		data, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler.handleIntervene(w, httptest.NewRequest("POST", "/", strings.NewReader(string(data))))
		if w.Code != 409 || !strings.Contains(w.Body.String(), "GROUP_BLACKOUT_GUARD") {
			t.Fatalf("%q: %d", q.Reason, w.Code)
		}
	}
	if h.writes() != "" {
		t.Fatal(h.writes())
	}
	for _, raw := range []string{"sk-proj-1234567890abcdef", "Bearer user:secret", "api_key=example", "eyJhbGciOiJIUzI1NiJ9.payload.sig", "admin_api_key=sample", "sub2api_admin_api_key=sample", "refresh_token=sample", "client_secret=sample", "bot_token=sample", "db_password=sample", "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw"} {
		if got := sanitizeInterventionReason("note\r\n" + raw); got != "note ***REDACTED***" {
			t.Error(got)
		}
	}
	q.Reason = "计划紧急摘流\nsub2api_admin_api_key=uniqueSecret\tBearer user:uniqueSecret"
	h.run(t, q, "")
	if _, err := h.SetAccountPinned(context.Background(), SchedulingPinRequest{AccountID: 102, Pinned: boolPtr(true), Reason: q.Reason}, ForwardedAuth{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{h.store.StatePath(), h.store.AuditPath()} {
		b, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(b), "uniqueSecret") || !strings.Contains(string(b), "计划紧急摘流 ***REDACTED***") {
			t.Fatal(path, err)
		}
	}
}

func TestR2FingerprintAndInvalidAcknowledgement(t *testing.T) {
	h := newR6(t)
	q := liveR6("clear_auth_lock")
	q.IdempotencyKey = "r2-replay"
	first := h.run(t, q, "")
	before := h.writes()
	q.EnableSchedulable = boolPtr(false)
	if r := h.run(t, q, ""); !r.IdempotentReplay || r.RunID != first.RunID || before != h.writes() {
		t.Fatal(r)
	}
	q.EnableSchedulable = boolPtr(true)
	h.run(t, q, "IDEMPOTENCY_CONFLICT")
	for _, action := range []string{"clear_auth_lock", "manual_undrain", "force_unbreak_cb"} {
		q = liveR6(action)
		q.AcknowledgeBlackoutRisk = true
		var e *interventionError
		if _, err := h.InterveneAccount(context.Background(), q, ForwardedAuth{}); !errors.As(err, &e) || e.status != 400 || e.code != "INVALID_ARGUMENT" {
			t.Fatal(err)
		}
	}
}

func (h *r6Harness) rollbackR2(id string) (*PriorityRollbackResponse, error) {
	return h.RollbackScheduling(context.Background(), PriorityRollbackRequest{RunID: id, DryRun: boolPtr(false)}, ForwardedAuth{})
}

func TestR2RollbackOriginalStatus(t *testing.T) {
	for _, action := range []string{"force_unbreak_cb", "clear_auth_lock"} {
		t.Run(action, func(t *testing.T) {
			h := newR6(t)
			h.m.accounts[0].Priority = 600
			h.m.accounts[0].Schedulable = false
			until := h.now.Add(time.Hour)
			old := h.now.Add(-time.Hour)
			h.seed(t, AccountScoringState{CircuitBrokenByPlugin: true, CircuitBreakFailCount: 3, CircuitBreakResumeAt: &until, LastAuthErrorAt: &h.now, AuthResetAt: &old, TTFTCBResetAt: &old})
			h.fail[2] = "500"
			h.fail[3] = "<html>"
			q := liveR6(action)
			q.TargetPriority = v2IntPtr(150)
			if action == "clear_auth_lock" {
				q.EnableSchedulable = boolPtr(true)
			}
			r := h.run(t, q, "INTERVENTION_PARTIAL_FAILED")
			if _, err := h.rollbackR2(r.RunID); err != nil {
				t.Fatal(err)
			}
			st := h.state(t)
			if !st.CircuitBrokenByPlugin || st.CircuitBreakFailCount != 3 || !st.CircuitBreakResumeAt.Equal(until) || !st.LastAuthErrorAt.Equal(h.now) || !st.AuthResetAt.Equal(old) || !st.TTFTCBResetAt.Equal(old) || st.LastProjectedPriority != 600 || h.m.accounts[0].Schedulable {
				t.Fatal(st)
			}
		})
	}
	t.Run("drain", func(t *testing.T) {
		h := newR6(t)
		h.seed(t, AccountScoringState{LastAuthErrorAt: &h.now})
		r := h.run(t, liveR6("manual_drain"), "")
		if _, err := h.rollbackR2(r.RunID); err != nil || h.state(t).LastAuthErrorAt == nil {
			t.Fatal(err, h.state(t))
		}
	})
	t.Run("reset", func(t *testing.T) {
		h := newR6(t)
		h.run(t, liveR6("manual_drain"), "")
		q := liveR6("manual_undrain")
		q.ResetWatermarks = true
		r := h.run(t, q, "")
		if st := h.state(t); st.AuthResetAt == nil || st.TTFTCBResetAt == nil {
			t.Fatal(st)
		}
		if _, err := h.rollbackR2(r.RunID); err != nil {
			t.Fatal(err)
		}
		if st := h.state(t); st.AuthResetAt != nil || st.TTFTCBResetAt != nil || st.ManualDrainedAt == nil {
			t.Fatal(st)
		}
	})
}

func (h *r6Harness) seedRollbackR2(t *testing.T, trigger string, ids ...int64) {
	rec := PriorityAuditRecord{RunID: "r2-rollback", Trigger: trigger, ExecutedAt: h.now.Format(time.RFC3339)}
	for _, id := range ids {
		rec.Changes = append(rec.Changes, PriorityApplyChange{AccountID: id, Status: "applied", OldPriority: 600, NewPriority: 50, PriorityApplied: boolPtr(true), OldSchedulable: boolPtr(false), NewSchedulable: boolPtr(true), SchedulableApplied: boolPtr(true)})
	}
	if err := h.store.AppendAudit(rec); err != nil {
		t.Fatal(err)
	}
}

func TestR2RollbackReservesOncePerBatch(t *testing.T) {
	for _, trigger := range []string{"auto", "manual", "intervention"} {
		for _, batch := range []bool{false, true} {
			h := newR6(t)
			ids := []int64{101}
			if batch {
				ids = append(ids, 102)
			} else {
				h.m.accounts[1].Schedulable = false
			}
			h.seedRollbackR2(t, trigger, ids...)
			_, err := h.rollbackR2("r2-rollback")
			var e *interventionError
			if !errors.As(err, &e) || e.code != "GROUP_BLACKOUT_GUARD" || h.writes() != "" || h.m.queries.Load() != 1 {
				t.Fatalf("%s batch=%v err=%v writes=%s queries=%d", trigger, batch, err, h.writes(), h.m.queries.Load())
			}
		}
	}
}

func TestR2BetweenWritesGuard(t *testing.T) {
	for _, op := range []string{"rollback", "intervene"} {
		for _, gate := range []string{"pin", "disable", "purge"} {
			t.Run(op+"-"+gate, func(t *testing.T) {
				h := newR6(t)
				h.beforeReply = func(n int) {
					if n != 1 {
						return
					}
					switch gate {
					case "pin":
						if _, err := h.SetAccountPinned(context.Background(), SchedulingPinRequest{AccountID: 101, Pinned: boolPtr(true)}, ForwardedAuth{}); err != nil {
							t.Error(err)
						}
					case "disable":
						h.SetPluginEnabled(func() bool { return false })
					case "purge":
						h.store.BumpPurgeGen()
					}
				}
				if op == "rollback" {
					h.seedRollbackR2(t, "intervention", 101)
					r, err := h.rollbackR2("r2-rollback")
					if err != nil || r == nil || len(r.Changes) != 1 || r.Changes[0].Status != "skipped" || !strings.HasSuffix(r.Changes[0].Reason, "; priority_compensated") {
						t.Fatalf("%v %+v", err, r)
					}
				} else {
					q := liveR6("manual_drain")
					q.TargetPriority = v2IntPtr(600)
					code, status := "PLUGIN_DISABLED", 404
					if gate == "pin" {
						code, status = "ACCOUNT_PINNED", 409
					}
					r, err := h.InterveneAccount(context.Background(), q, ForwardedAuth{})
					var e *interventionError
					if !errors.As(err, &e) || e.code != code || e.status != status || !r.CompensationAttempted || !r.CompensationSucceeded || r.After.Priority != 50 {
						t.Fatalf("%v %+v", err, r)
					}
				}
				if h.writes() != `PUT /api/v1/admin/accounts/101 {"priority":600}|PUT /api/v1/admin/accounts/101 {"priority":50}` {
					t.Fatal(h.writes())
				}
			})
		}
	}
}

func TestR2SchedulingControlDigest(t *testing.T) {
	sc := telemetry.DefaultScoringConfig()
	d := sc.SchedulingControlDigest()
	if d == "" {
		t.Fatal("empty digest")
	}
	sc.Scheduling.PinnedAccountIDs = []int64{101}
	if sc.SchedulingControlDigest() != d {
		t.Fatal("pins must not invalidate unrelated accounts")
	}
	for key, change := range map[string]func(*telemetry.ScoringConfig){
		"enabled":    func(c *telemetry.ScoringConfig) { c.Enabled = !c.Enabled },
		"only":       func(c *telemetry.ScoringConfig) { c.Scheduling.OnlySchedulable = !c.Scheduling.OnlySchedulable },
		"limit":      func(c *telemetry.ScoringConfig) { c.Scheduling.MaxChangesPerRun++ },
		"curve":      func(c *telemetry.ScoringConfig) { c.Curve.HeadScoreThreshold++ },
		"starvation": func(c *telemetry.ScoringConfig) { c.AntiStarvation.DemotedPriorityThreshold++ },
		"tiers":      func(c *telemetry.ScoringConfig) { c.V2.Tiers.Quarantine++ },
		"cb":         func(c *telemetry.ScoringConfig) { c.V2.TTFTCircuitBreakDisableSchedulable = boolPtr(false) },
		"profile":    func(c *telemetry.ScoringConfig) { c.Weights.Reliability += 0.01 },
	} {
		c := sc.Clone()
		change(&c)
		if c.SchedulingControlDigest() == d {
			t.Error(key)
		}
	}
}

func TestR2ConcurrentConfigInvalidation(t *testing.T) {
	for _, stage := range []string{"auto", "manual", "between"} {
		t.Run(stage, func(t *testing.T) {
			h := newR6(t)
			h.slow()
			h.seed(t, AccountScoringState{PendingTTFTCircuitBreakTicks: 2})
			obs := &captureTickObserver{}
			h.SetTickObserver(obs)
			update := func() {
				cfg, err := telemetry.NewService(h.m, h.cfgStore).UpdateConfigJSON([]byte(`{"scoring":{"v2":{"ttft_circuit_break_disable_schedulable":false}}}`))
				if err != nil || cfg.EffectiveScoring().EffectiveV2().EffectiveTTFTCircuitBreakDisableSchedulable() {
					t.Error("config change failed", err)
				}
			}
			if stage == "between" {
				h.beforeReply = func(n int) {
					if n == 1 {
						update()
					}
				}
				r := h.tick(t)
				if len(r.Changes) != 1 || r.Changes[0].Status != "skipped" || r.Changes[0].Reason != "config_changed_mid_flight; priority_compensated" || r.Summary.Failed != 0 || strings.Contains(h.writes(), "POST") || h.m.accounts[0].Priority != 50 {
					t.Fatalf("%+v %s", r, h.writes())
				}
				snaps := obs.list()
				if len(snaps) != 1 || snaps[0].AutoApplyFailed != 0 || snaps[0].AutoApplyError != "" || snaps[0].AutoApplyHealthVerified || len(snaps[0].AutoApplyFailedIDs) != 0 {
					t.Fatalf("spurious failure/recovery %+v", snaps)
				}
				return
			}
			h.m.block.Store(true)
			done := make(chan struct{})
			w := httptest.NewRecorder()
			go func() {
				defer close(done)
				if stage == "manual" {
					NewHandler(h.Service, &stubEnabledChecker{true}).handleApplyScheduling(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"dry_run":false,"account_ids":[101]}`)))
				} else if r, err := h.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: boolPtr(false), AccountIDs: []int64{101}}, ForwardedAuth{}, "auto"); err != nil || r != nil {
					t.Error(err, r)
				}
			}()
			select {
			case <-h.m.started:
			case <-time.After(3 * time.Second):
				close(h.m.release)
				t.Fatal("no evaluation")
			}
			update()
			close(h.m.release)
			<-done
			if h.writes() != "" || stage == "manual" && (w.Code != 409 || !strings.Contains(w.Body.String(), "CONFIG_CHANGED")) {
				t.Fatal(h.writes(), w.Code, w.Body.String())
			}
		})
	}
}

func TestR2AuthProbeFallback(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(-time.Minute)
	old := reset.Add(-time.Second)
	success := ScheduledTestSample{CreatedAt: reset.Add(-time.Minute), LatencyMs: 150, Status: "success"}
	for _, msg := range []string{"permission_denied", "token_expired", "invalidapikey", "invalid api key", "unauthorized", "401"} {
		stale := ScheduledTestSample{CreatedAt: old, Status: "failed", ErrorMessage: msg}
		row := ScheduledTestAggRow{LatestCreatedAt: &old, LatestStatus: "failed", LatestErrorMessage: msg, RecentSamples: []ScheduledTestSample{stale, {CreatedAt: reset.Add(-2 * time.Minute), Status: "failed", ErrorMessage: "500"}, success}, WindowTotalCount: 3, WindowSuccessCount: 1, WindowFailCount: 2}
		sig := mergeLatencySignal(row, nil, WindowTelemetry{}, now.Add(-time.Hour), now.Add(-time.Hour), now, &reset)
		if sig.Source != LatencySourceScheduledTest || sig.LatestStatus != "success" || sig.LatestErrorMessage != "" || sig.LatestTestedAt == nil || !sig.LatestTestedAt.Equal(success.CreatedAt) || sig.LatestLatencyMs == nil || *sig.LatestLatencyMs != 150 {
			t.Fatalf("%s %+v", msg, sig)
		}
	}
}

func TestR2AuthDisplayAndCapacity(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			h := newR6(t)
			c := h.cfgStore.Get()
			sc := c.EffectiveScoring()
			sc.AlgorithmVersion = version
			c.Scoring = &sc
			if err := h.cfgStore.Save(c); err != nil {
				t.Fatal(err)
			}
			delete(h.m.usageMulti, 101)
			e := WindowErrorStats{ErrorCount: 3, ErrorAuthCount: 3, ErrorHardAuthCount: 3, ClientVisibleErrorCount: 3}
			h.m.errorsMulti[101] = MultiWindowErrorRow{Long: e, Medium: e, Short: e}
			get := func() AccountScoringOverviewItem {
				pool, err := h.evaluatePool(context.Background(), h.now, false, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, a := range pool.items {
					if a.AccountID == 101 {
						return a
					}
				}
				t.Fatal("missing account")
				return AccountScoringOverviewItem{}
			}
			if a := get(); !a.AuthLocked || a.LastAuthErrorAt == nil {
				t.Fatal("initial lock", a.AuthLocked, a.LastAuthErrorAt)
			}
			h.seed(t, AccountScoringState{LastAuthErrorAt: &h.now})
			delete(h.m.errorsMulti, 101)
			u := WindowUsageStats{SuccessCount: 5}
			h.m.usageMulti[101] = MultiWindowUsageRow{Short: u, Medium: u, Long: u}
			if a := get(); a.AuthLocked || a.LastAuthErrorAt != nil {
				t.Fatal("stale lock", a.AuthLocked, a.LastAuthErrorAt)
			}
		})
	}
	h := newR6(t)
	h.slow()
	h.seed(t, AccountScoringState{PendingTTFTCircuitBreakTicks: 2})
	pool, err := h.evaluatePool(context.Background(), h.now, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var planned bool
	for _, a := range pool.alertAccounts {
		if a.AccountID == 101 {
			planned = a.HealthState == HealthStateQuarantined && a.RawHealthState != HealthStateQuarantined
		}
	}
	if !planned || len(pool.alertGroups) != 1 || pool.alertGroups[0].AvailableAccounts != 2 || pool.alertGroups[0].QuarantinedAccounts != 0 {
		t.Fatalf("planned=%v groups=%+v", planned, pool.alertGroups)
	}
}

func TestR2AuthOrderAndErrorSurfaces(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer user")
	req.Header.Set("x-api-key", "fixture-key")
	req.Header.Set("X-Plugin-Ctl-Token", "fixture-ctl")
	if a := extractForwardedAuth(req); a.AuthType != "ctl_token" || a.APIKey != "" || a.BearerToken != "" {
		t.Fatal("wrong auth precedence")
	}
	h := newR6(t)
	if err := os.Mkdir(h.store.AuditPath(), 0700); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	NewHandler(h.Service, &stubEnabledChecker{true}).handleSchedulingAudit(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 500 || !strings.Contains(w.Body.String(), "AUDIT_READ_FAILED") || strings.Contains(w.Body.String(), "jsonl") || strings.Contains(w.Body.String(), "directory") {
		t.Fatal(w.Code, w.Body.String())
	}
	h = newR6(t)
	if err := os.WriteFile(h.store.StateBackupPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	h.run(t, liveR6("manual_drain"), "STATE_LOAD_DEGRADED")
	if s := h.persistHealth.Snapshot(); s.LastErrorCode != "corrupt_state" || h.writes() != "" {
		t.Fatal(s)
	}
	h = newR6(t)
	h.store.testCheckWritableHook = func() error { return ErrStorePurged }
	h.run(t, liveR6("manual_drain"), "PLUGIN_DISABLED")
	if h.writes() != "" {
		t.Fatal(h.writes())
	}
}

func TestR2RollbackFirstWriteRecheck(t *testing.T) {
	for _, gate := range []string{"pin", "disable", "purge"} {
		t.Run(gate, func(t *testing.T) {
			h := newR6(t)
			h.seedRollbackR2(t, "intervention", 101)
			h.m.block.Store(true)
			done := make(chan error, 1)
			go func() {
				r, err := h.rollbackR2("r2-rollback")
				if err == nil && (r == nil || len(r.Changes) != 1 || r.Changes[0].Status != "skipped") {
					err = errors.New("expected skipped rollback")
				}
				done <- err
			}()
			select {
			case <-h.m.started:
			case <-time.After(3 * time.Second):
				close(h.m.release)
				t.Fatal("no rollback evaluation")
			}
			switch gate {
			case "pin":
				if _, err := h.SetAccountPinned(context.Background(), SchedulingPinRequest{AccountID: 101, Pinned: boolPtr(true)}, ForwardedAuth{}); err != nil {
					t.Error(err)
				}
			case "disable":
				h.SetPluginEnabled(func() bool { return false })
			case "purge":
				h.store.BumpPurgeGen()
			}
			close(h.m.release)
			if err := <-done; err != nil || h.writes() != "" {
				t.Fatal(err, h.writes())
			}
		})
	}
}

func TestR2RollbackMixedStatuses(t *testing.T) {
	h := newR6(t)
	target := &PriorityAuditRecord{InterventionAction: "manual_undrain", WatermarksSet: []string{"auth"}}
	target.Summary.PartialFailed = 1
	for _, status := range []string{"applied", "partial_failed"} {
		st := AccountScoringState{AuthResetAt: &h.now, TTFTCBResetAt: &h.now, CircuitBrokenByPlugin: true, PendingTTFTCircuitBreakTicks: 2, LastAuthErrorAt: &h.now}
		resetStateForRollback(&st, PriorityApplyChange{AccountID: 101, NewPriority: 50}, PriorityApplyChange{Status: status}, target, h.cfgStore.Get().EffectiveScoring(), h.now)
		partial := status == "partial_failed"
		if st.TTFTCBResetAt == nil || (st.AuthResetAt != nil) != partial || (st.LastAuthErrorAt != nil) != partial || st.CircuitBrokenByPlugin != partial || (st.PendingTTFTCircuitBreakTicks == 2) != partial {
			t.Fatal(status, st)
		}
	}
}
