package scoring

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"sub2api-plugin-host/internal/telemetry"
)

type alertTestFeatureRepo struct {
	*mockFeatureRepo
	groupMap map[int64][]int64
}

func (r *alertTestFeatureRepo) QueryAccountGroupsMap(_ context.Context, _ []int64) (map[int64][]int64, error) {
	if r.groupMap == nil {
		return map[int64][]int64{}, nil
	}
	return r.groupMap, nil
}

type mockAlertSyncClient struct {
	hasDefault atomic.Bool
	execCalls  atomic.Int64
	failErr    error
}

func (m *mockAlertSyncClient) HasDefaultAPIKey() bool {
	return m.hasDefault.Load()
}

func (m *mockAlertSyncClient) ExecutePriorityPlan(_ context.Context, plan []PriorityChangePlan, _ ForwardedAuth, dryRun bool) ([]PriorityApplyChange, error) {
	m.execCalls.Add(1)
	changes := make([]PriorityApplyChange, 0, len(plan))
	for _, p := range plan {
		st := "applied"
		if dryRun {
			st = "dry_run"
		} else if m.failErr != nil {
			st = "failed"
		}
		changes = append(changes, PriorityApplyChange{
			AccountID:   p.AccountID,
			AccountName: p.AccountName,
			OldPriority: p.OldPriority,
			NewPriority: p.NewPriority,
			Status:      st,
		})
	}
	return changes, m.failErr
}

type captureTickObserver struct {
	mu    sync.Mutex
	snaps []TickSnapshot
}

func (c *captureTickObserver) ObserveTick(snap TickSnapshot) {
	c.mu.Lock()
	c.snaps = append(c.snaps, snap)
	c.mu.Unlock()
}

func (c *captureTickObserver) list() []TickSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]TickSnapshot(nil), c.snaps...)
}

func TestScheduler_DryRunHealthInspectZeroWritesAndAutoSingleQuery(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "claude-a", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
			{ID: 2, Name: "claude-b", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
		},
		errorsMulti: map[int64]MultiWindowErrorRow{
			1: {
				Short:  WindowErrorStats{ErrorCount: 4, ErrorAuthCount: 4, ErrorHardAuthCount: 4},
				Medium: WindowErrorStats{ErrorCount: 4, ErrorAuthCount: 4, ErrorHardAuthCount: 4},
				Long:   WindowErrorStats{ErrorCount: 4, ErrorAuthCount: 4, ErrorHardAuthCount: 4},
			},
		},
	}
	repo := &alertTestFeatureRepo{
		mockFeatureRepo: baseRepo,
		groupMap:        map[int64][]int64{1: {21}, 2: {21}},
	}

	syncClient := &mockAlertSyncClient{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(repo, store, cfgStore, syncClient, logger)
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	sched := NewScheduler(svc, cfgStore, logger)
	sched.SetPluginEnabled(func() bool { return true })
	sched.SetHealthInspectEnabled(func() bool { return true })

	// Case 1: dry_run mode (default) -> runs RunHealthInspectTick with ZERO Sub2API writes,
	// ZERO scoring/state.json writes, ZERO priority-audit.jsonl writes, and observer receives full snapshot.
	var warned bool
	sched.runTickIfGated(context.Background(), &warned)

	if syncClient.execCalls.Load() != 0 {
		t.Fatalf("dry_run health inspect must have 0 Sub2API Admin writes, got %d", syncClient.execCalls.Load())
	}
	if _, err := os.Stat(store.StatePath()); !os.IsNotExist(err) {
		t.Fatalf("dry_run health inspect must NOT write scoring/state.json, stat err=%v", err)
	}
	if _, err := os.Stat(store.AuditPath()); !os.IsNotExist(err) {
		t.Fatalf("dry_run health inspect must NOT write priority-audit.jsonl, stat err=%v", err)
	}
	snaps := obs.list()
	if len(snaps) != 1 || snaps[0].Trigger != "health_inspect" || len(snaps[0].Accounts) != 2 || len(snaps[0].Groups) != 1 {
		t.Fatalf("expected 1 health_inspect snapshot with 2 accounts & 1 group, got %+v", snaps)
	}
	if !snaps[0].Accounts[0].ConfirmedAuthDead {
		t.Fatalf("expected account #1 ConfirmedAuthDead=true in health inspect snapshot")
	}

	// Case 2: auto mode but !AutoApplyReady() (no Admin key) -> falls back to read-only RunHealthInspectTick.
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = true
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("save auto config: %v", err)
	}
	syncClient.hasDefault.Store(false)
	sched.runTickIfGated(context.Background(), &warned)

	if !warned {
		t.Fatalf("expected warnedNotReady=true when auto mode lacks admin key")
	}
	if syncClient.execCalls.Load() != 0 {
		t.Fatalf("!AutoApplyReady fallback must have 0 Admin writes, got %d", syncClient.execCalls.Load())
	}
	if len(obs.list()) != 2 || obs.list()[1].Trigger != "health_inspect" {
		t.Fatalf("expected 2nd health_inspect snapshot on !AutoApplyReady fallback")
	}

	// Case 3: auto mode + AutoApplyReady() -> strictly 1 PG query round (zero duplicate DB query!)
	// and auto_apply_failure error propagated to TickObserver when ExecutePriorityPlan fails with 401.
	syncClient.hasDefault.Store(true)
	syncClient.failErr = &UpstreamAuthError{StatusCode: 401}

	baseRepo.mu.Lock()
	beforeQueries := baseRepo.activeQueryCalls
	baseRepo.mu.Unlock()

	sched.runTickIfGated(context.Background(), &warned)

	baseRepo.mu.Lock()
	afterQueries := baseRepo.activeQueryCalls
	baseRepo.mu.Unlock()

	queryDelta := afterQueries - beforeQueries
	if queryDelta != 1 {
		t.Fatalf("auto mode tick must execute strictly 1 PG query round, got %d", queryDelta)
	}
	snaps = obs.list()
	if len(snaps) != 3 {
		t.Fatalf("expected 3rd snapshot from auto tick, got %d", len(snaps))
	}
	last := snaps[2]
	if last.Trigger != "auto" || last.AutoApplyHTTPStatus != 401 || last.AutoApplyError != "upstream_auth_failed_401" {
		t.Fatalf("expected auto_apply_failure 401 signal in snapshot, got %+v", last)
	}
}

func TestAlertBridge_GroupCapacitySignalRealDisplayNameAndDedupeKey(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "claude-a", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
			{ID: 2, Name: "claude-b", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50},
		},
	}
	metaRepo := &staticMetaRepo{
		mockFeatureRepo: baseRepo,
		meta: &AccountGroupsMetaResult{
			AccountGroupIDs: map[int64][]int64{1: {21}, 2: {21}},
			GroupsByID: map[int64]GroupMeta{
				21: {ID: 21, Name: "Claude Pro 正式组", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
			},
		},
	}
	svc := NewService(metaRepo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	obs := &captureTickObserver{}
	svc.SetTickObserver(obs)

	if err := svc.RunHealthInspectTick(context.Background()); err != nil {
		t.Fatalf("RunHealthInspectTick failed: %v", err)
	}
	snaps := obs.list()
	if len(snaps) != 1 || len(snaps[0].Groups) != 1 {
		t.Fatalf("expected 1 snapshot with 1 group, got %+v", snaps)
	}
	grp := snaps[0].Groups[0]
	if grp.GroupKey != "group:21" {
		t.Fatalf("GroupKey must stay canonical 'group:21' for dedupe stability, got %q", grp.GroupKey)
	}
	if grp.DisplayName != "Claude Pro 正式组" {
		t.Fatalf("DisplayName must use real groups.name, got %q", grp.DisplayName)
	}
	if len(snaps[0].Accounts[0].GroupNames) != 1 || snaps[0].Accounts[0].GroupNames[0] != "Claude Pro 正式组" {
		t.Fatalf("expected AccountAlertSignal.GroupNames to carry real group name, got %v", snaps[0].Accounts[0].GroupNames)
	}
}
