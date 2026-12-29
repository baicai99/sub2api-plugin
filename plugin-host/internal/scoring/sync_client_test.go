package scoring

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestSub2APIAdminClient_DryRunZeroHTTPCalls(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "")
	if client.HasDefaultAPIKey() {
		t.Fatalf("expected HasDefaultAPIKey()=false when defaultAPIKey is empty")
	}

	plan := []PriorityChangePlan{
		{AccountID: 101, AccountName: "acc-1", OldPriority: 50, NewPriority: 10, PriorityDelta: -40, DynamicScore: 92.5, Action: PriorityActionPromote},
		{AccountID: 102, AccountName: "vip-pinned", OldPriority: 5, NewPriority: 5, PriorityDelta: 0, DynamicScore: 70.0, Action: PriorityActionPinned, SkipReason: "pinned"},
	}

	changes, err := client.ExecutePriorityPlan(context.Background(), plan, ForwardedAuth{}, true)
	if err != nil {
		t.Fatalf("dry-run returned unexpected error: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("dry-run MUST NOT perform any HTTP calls, got %d", hits.Load())
	}
	if len(changes) != 2 {
		t.Fatalf("expected 2 changes, got %d", len(changes))
	}
	if changes[0].Status != "dry_run" || changes[0].HTTPStatus != 0 {
		t.Errorf("changes[0] = %+v, want status=dry_run http_status=0", changes[0])
	}
	if changes[1].Status != "skipped" || changes[1].Reason != "pinned" {
		t.Errorf("changes[1] = %+v, want status=skipped reason=pinned", changes[1])
	}
}

func TestSub2APIAdminClient_MissingCredentialSentinelError(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "")
	plan := []PriorityChangePlan{
		{AccountID: 101, AccountName: "acc-1", OldPriority: 50, NewPriority: 20, PriorityDelta: -30, DynamicScore: 88.0, Action: PriorityActionPromote},
	}

	changes, err := client.ExecutePriorityPlan(context.Background(), plan, ForwardedAuth{}, false)
	if !errors.Is(err, ErrAdminCredentialRequired) {
		t.Fatalf("expected ErrAdminCredentialRequired, got err=%v", err)
	}
	if changes != nil {
		t.Errorf("expected nil changes on missing credential error, got %+v", changes)
	}
	if hits.Load() != 0 {
		t.Fatalf("missing credentials MUST NOT perform any HTTP calls, got %d", hits.Load())
	}
}

func TestSub2APIAdminClient_MinimalJSONPayloadAndAuthPriority(t *testing.T) {
	type capturedReq struct {
		Method      string
		Path        string
		ContentType string
		AuthHeader  string
		APIKey      string
		RawBody     string
	}
	var mu sync.Mutex
	var captured []capturedReq

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, capturedReq{
			Method:      r.Method,
			Path:        r.URL.Path,
			ContentType: r.Header.Get("Content-Type"),
			AuthHeader:  r.Header.Get("Authorization"),
			APIKey:      r.Header.Get("x-api-key"),
			RawBody:     strings.TrimSpace(string(body)),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "default-admin-key")
	if !client.HasDefaultAPIKey() {
		t.Fatalf("expected HasDefaultAPIKey()=true")
	}

	plan := []PriorityChangePlan{
		{AccountID: 201, AccountName: "a1", OldPriority: 50, NewPriority: 15, PriorityDelta: -35, DynamicScore: 90.0, Action: PriorityActionPromote},
		{AccountID: 202, AccountName: "pinned", OldPriority: 1, NewPriority: 1, PriorityDelta: 0, DynamicScore: 60.0, Action: PriorityActionPinned, SkipReason: "pinned"},
	}

	// 1. Bearer token takes precedence over forwarded APIKey and defaultAPIKey.
	changes, err := client.ExecutePriorityPlan(context.Background(), plan, ForwardedAuth{
		AuthType:    "bearer",
		BearerToken: "jwt-token-123",
		APIKey:      "fwd-key-should-not-win",
	}, false)
	if err != nil {
		t.Fatalf("live apply failed: %v", err)
	}
	if changes[0].Status != "applied" || changes[0].HTTPStatus != http.StatusOK {
		t.Errorf("changes[0] = %+v, want applied/200", changes[0])
	}
	if changes[1].Status != "skipped" || changes[1].Reason != "pinned" {
		t.Errorf("changes[1] = %+v, want skipped/pinned", changes[1])
	}

	// 2. Forwarded APIKey takes precedence over defaultAPIKey when BearerToken is empty.
	_, err = client.ExecutePriorityPlan(context.Background(), plan[:1], ForwardedAuth{
		AuthType: "api_key",
		APIKey:   "fwd-api-key-456",
	}, false)
	if err != nil {
		t.Fatalf("api_key apply failed: %v", err)
	}

	// 3. Default APIKey used for scheduler/ctl_token when forwarded auth is empty.
	_, err = client.ExecutePriorityPlan(context.Background(), plan[:1], ForwardedAuth{
		AuthType: "scheduler",
	}, false)
	if err != nil {
		t.Fatalf("default api_key apply failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 3 {
		t.Fatalf("expected exactly 3 HTTP requests (pinned skipped), got %d", len(captured))
	}

	for i, req := range captured {
		if req.Method != http.MethodPut {
			t.Errorf("req[%d].Method = %q, want PUT", i, req.Method)
		}
		if req.Path != "/api/v1/admin/accounts/201" {
			t.Errorf("req[%d].Path = %q, want /api/v1/admin/accounts/201", i, req.Path)
		}
		if !strings.HasPrefix(req.ContentType, "application/json") {
			t.Errorf("req[%d].ContentType = %q, want application/json", i, req.ContentType)
		}
		// Strictly verify minimal JSON payload contains ONLY {"priority": 15}.
		var bodyMap map[string]any
		if err := json.Unmarshal([]byte(req.RawBody), &bodyMap); err != nil {
			t.Fatalf("req[%d] invalid JSON body %q: %v", i, req.RawBody, err)
		}
		if len(bodyMap) != 1 || bodyMap["priority"] != float64(15) {
			t.Errorf("req[%d] body = %s, want exact minimal {\"priority\":15}", i, req.RawBody)
		}
	}

	if captured[0].AuthHeader != "Bearer jwt-token-123" || captured[0].APIKey != "" {
		t.Errorf("req[0] auth headers = (Authorization=%q, x-api-key=%q), want Bearer only", captured[0].AuthHeader, captured[0].APIKey)
	}
	if captured[1].APIKey != "fwd-api-key-456" || captured[1].AuthHeader != "" {
		t.Errorf("req[1] auth headers = (Authorization=%q, x-api-key=%q), want fwd x-api-key", captured[1].AuthHeader, captured[1].APIKey)
	}
	if captured[2].APIKey != "default-admin-key" || captured[2].AuthHeader != "" {
		t.Errorf("req[2] auth headers = (Authorization=%q, x-api-key=%q), want default x-api-key", captured[2].AuthHeader, captured[2].APIKey)
	}
}

func TestSub2APIAdminClient_AbortImmediatelyOn401And423(t *testing.T) {
	for _, fatalCode := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusLocked} {
		t.Run(http.StatusText(fatalCode), func(t *testing.T) {
			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(fatalCode)
			}))
			defer srv.Close()

			client := NewSub2APIAdminClient(srv.URL, "test-key")
			client.maxConcurrency = 1 // deterministic sequential abort check

			plan := make([]PriorityChangePlan, 6)
			for i := range plan {
				plan[i] = PriorityChangePlan{
					AccountID:   int64(300 + i),
					AccountName: "acc",
					OldPriority: 50,
					NewPriority: 20,
					Action:      PriorityActionPromote,
				}
			}

			changes, err := client.ExecutePriorityPlan(context.Background(), plan, ForwardedAuth{}, false)
			if !errors.Is(err, ErrUpstreamAuthFailed) {
				t.Fatalf("status %d: expected ErrUpstreamAuthFailed, got %v", fatalCode, err)
			}
			if hits.Load() != 1 {
				t.Fatalf("status %d: expected immediate abort after 1 request, got %d requests", fatalCode, hits.Load())
			}
			if changes[0].Status != "failed" || changes[0].HTTPStatus != fatalCode {
				t.Errorf("changes[0] = %+v, want failed/%d", changes[0], fatalCode)
			}
			for i := 1; i < len(changes); i++ {
				if changes[i].Status != "failed" || !strings.Contains(changes[i].Reason, "aborted_upstream_auth") {
					t.Errorf("changes[%d] = %+v, want aborted_upstream_auth failure", i, changes[i])
				}
			}
		})
	}
}

func TestSub2APIAdminClient_ContinueOn404And5xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/401"):
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/402"):
			w.WriteHeader(http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/403"):
			w.WriteHeader(http.StatusServiceUnavailable)
		case strings.HasSuffix(r.URL.Path, "/404"):
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "test-key")
	plan := []PriorityChangePlan{
		{AccountID: 401, OldPriority: 50, NewPriority: 10, Action: PriorityActionPromote},
		{AccountID: 402, OldPriority: 50, NewPriority: 70, Action: PriorityActionDemote},
		{AccountID: 403, OldPriority: 50, NewPriority: 80, Action: PriorityActionDemote},
		{AccountID: 404, OldPriority: 50, NewPriority: 15, Action: PriorityActionPromote},
	}

	changes, err := client.ExecutePriorityPlan(context.Background(), plan, ForwardedAuth{}, false)
	if err != nil {
		t.Fatalf("expected nil batch error for per-account 404/503, got %v", err)
	}
	if changes[0].Status != "applied" || changes[0].HTTPStatus != 200 {
		t.Errorf("acc 401 = %+v, want applied/200", changes[0])
	}
	if changes[1].Status != "failed" || changes[1].HTTPStatus != 404 {
		t.Errorf("acc 402 = %+v, want failed/404", changes[1])
	}
	if changes[2].Status != "failed" || changes[2].HTTPStatus != 503 {
		t.Errorf("acc 403 = %+v, want failed/503", changes[2])
	}
	if changes[3].Status != "applied" || changes[3].HTTPStatus != 200 {
		t.Errorf("acc 404 = %+v, want applied/200", changes[3])
	}
}

func TestSub2APIAdminClient_BoundedConcurrency4(t *testing.T) {
	var inFlight atomic.Int32
	var maxSeen atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		inFlight.Add(-1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "test-key")
	plan := make([]PriorityChangePlan, 12)
	for i := range plan {
		plan[i] = PriorityChangePlan{AccountID: int64(500 + i), OldPriority: 50, NewPriority: 20, Action: PriorityActionPromote}
	}

	changes, err := client.ExecutePriorityPlan(context.Background(), plan, ForwardedAuth{}, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(changes) != 12 {
		t.Fatalf("expected 12 changes, got %d", len(changes))
	}
	if maxSeen.Load() > 4 {
		t.Errorf("max in-flight concurrency = %d, exceeded bound of 4", maxSeen.Load())
	}
}

type mockSchedulerRunner struct {
	ready atomic.Bool
	ticks atomic.Int64
	tickC chan struct{}
}

func (m *mockSchedulerRunner) AutoApplyReady() bool {
	return m.ready.Load()
}

func (m *mockSchedulerRunner) RunScheduledTick(ctx context.Context) error {
	m.ticks.Add(1)
	if m.tickC != nil {
		select {
		case m.tickC <- struct{}{}:
		default:
		}
	}
	return nil
}

func (m *mockSchedulerRunner) RunHealthInspectTick(ctx context.Context) error {
	return nil
}

func TestScheduler_DoubleGateAndGracefulShutdown(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}

	runner := &mockSchedulerRunner{tickC: make(chan struct{}, 10)}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sched := NewScheduler(runner, cfgStore, logger)
	sched.SetPluginEnabled(func() bool { return true })
	sched.overrideInterval = 15 * time.Millisecond

	// Gate test 1: default mode="dry_run", AutoApplyReady=true -> MUST NOT run tick.
	runner.ready.Store(true)
	var warned bool
	sched.runTickIfGated(context.Background(), &warned)
	if runner.ticks.Load() != 0 {
		t.Fatalf("dry_run mode must not execute auto-apply tick, got %d", runner.ticks.Load())
	}

	// Gate test 2: mode="auto", AutoApplyReady=false -> MUST NOT run tick.
	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.Enabled = true
	sc.Scheduling.Mode = "auto"
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	runner.ready.Store(false)
	sched.runTickIfGated(context.Background(), &warned)
	if runner.ticks.Load() != 0 {
		t.Fatalf("auto mode without AutoApplyReady must not execute tick, got %d", runner.ticks.Load())
	}
	if !warned {
		t.Errorf("expected warnedNotReady flag set when auto mode lacks admin API key")
	}

	// Gate test 3: enabled=false, mode="auto", AutoApplyReady=true -> MUST NOT run tick.
	sc.Enabled = false
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	runner.ready.Store(true)
	sched.runTickIfGated(context.Background(), &warned)
	if runner.ticks.Load() != 0 {
		t.Fatalf("disabled scoring must not execute tick, got %d", runner.ticks.Load())
	}

	// Gate test 4: enabled=true && mode="auto" && AutoApplyReady=true -> background loop executes tick and exits cleanly on cancel.
	sc.Enabled = true
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	sched.Start(ctx)

	select {
	case <-runner.tickC:
	case <-time.After(1 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for gated auto-apply tick to run")
	}

	cancel()
	select {
	case <-sched.Done():
	case <-time.After(1 * time.Second):
		t.Fatalf("scheduler did not shut down cleanly after ctx cancel")
	}
}

func TestSub2APIAdminClient_SchedulableSyncOrderingAndFailureSafety(t *testing.T) {
	type reqRec struct {
		Method string
		Path   string
		Body   string
	}
	var (
		mu       sync.Mutex
		reqs     []reqRec
		failPUT  atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, reqRec{Method: r.Method, Path: r.URL.Path, Body: strings.TrimSpace(string(b))})
		mu.Unlock()
		if r.Method == http.MethodPut && failPUT.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSub2APIAdminClient(srv.URL, "admin-key")
	f := false
	tr := true

	// 1. Dry-run with TargetSchedulable must execute ZERO HTTP calls.
	dryChanges, err := client.ExecutePriorityPlan(context.Background(), []PriorityChangePlan{
		{AccountID: 134, AccountName: "ch-stalled-ttft", OldPriority: 1, NewPriority: 600, PriorityDelta: 599, OldSchedulable: true, TargetSchedulable: &f, Action: PriorityActionCircuitBreak},
	}, ForwardedAuth{}, true)
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if len(reqs) != 0 || dryChanges[0].Status != "dry_run" || !dryChanges[0].SchedulableChanged || dryChanges[0].NewSchedulable == nil || *dryChanges[0].NewSchedulable != false {
		t.Fatalf("unexpected dry-run result: reqs=%d ch=%+v", len(reqs), dryChanges[0])
	}

	// 2. Live partial failure safety: when PUT priority fails (500), POST /schedulable MUST NOT fire!
	failPUT.Store(true)
	failChanges, err := client.ExecutePriorityPlan(context.Background(), []PriorityChangePlan{
		{AccountID: 134, AccountName: "ch-stalled-ttft", OldPriority: 600, NewPriority: 150, PriorityDelta: -450, OldSchedulable: false, TargetSchedulable: &tr, Action: PriorityActionProbeRecover},
	}, ForwardedAuth{}, false)
	if err != nil {
		t.Fatalf("non-auth 500 should not return batch error: %v", err)
	}
	if failChanges[0].Status != "failed" || failChanges[0].HTTPStatus != http.StatusInternalServerError {
		t.Fatalf("expected failed/500 change, got %+v", failChanges[0])
	}
	mu.Lock()
	if len(reqs) != 1 || reqs[0].Method != http.MethodPut {
		t.Fatalf("when PUT fails, POST /schedulable must NOT be called; got %+v", reqs)
	}
	reqs = nil
	mu.Unlock()

	// 3. Priority unchanged + TargetSchedulable != nil -> skips redundant PUT and calls ONLY POST /schedulable!
	failPUT.Store(false)
	onlySchedChanges, err := client.ExecutePriorityPlan(context.Background(), []PriorityChangePlan{
		{AccountID: 134, AccountName: "ch-stalled-ttft", OldPriority: 600, NewPriority: 600, PriorityDelta: 0, OldSchedulable: true, TargetSchedulable: &f, Action: PriorityActionCircuitBreak},
	}, ForwardedAuth{}, false)
	if err != nil {
		t.Fatalf("schedulable-only sync failed: %v", err)
	}
	if onlySchedChanges[0].Status != "applied" || !onlySchedChanges[0].SchedulableChanged {
		t.Fatalf("expected applied schedulable-only change, got %+v", onlySchedChanges[0])
	}
	mu.Lock()
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/api/v1/admin/accounts/134/schedulable" || reqs[0].Body != `{"schedulable":false}` {
		t.Fatalf("expected single POST /schedulable call, got %+v", reqs)
	}
	mu.Unlock()
}
