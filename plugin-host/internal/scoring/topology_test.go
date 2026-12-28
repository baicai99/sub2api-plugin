package scoring

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func hasReason(reasons []string, want string) bool {
	for _, r := range reasons {
		if r == want {
			return true
		}
	}
	return false
}

func TestGroupSLATopology_EightBoundaryStatesAndSSOTParity(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	resumeIn25m := now.Add(25 * time.Minute)
	scCfg := telemetry.DefaultScoringConfig()
	scCfg.AlgorithmVersion = telemetry.AlgorithmVersionV2

	meta := map[int64]GroupMeta{
		1: {ID: 1, Name: "EmptyActive", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
		2: {ID: 2, Name: "FullBlackout", Platform: "anthropic", RateMultiplier: 1.2, RateKnown: true},
		3: {ID: 3, Name: "Collapse4to1", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
		4: {ID: 4, Name: "SingleHealthy", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
		5: {ID: 5, Name: "Dual1CB", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
		6: {ID: 6, Name: "QuadCapHit", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
		7: {ID: 7, Name: "TripleDegraded", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
		8: {ID: 8, Name: "TripleHealthy", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
	}

	mkAcc := func(id, gid int64, status string, sched bool, rawHealth string, prevCB, cbConf bool, resume *time.Time, prio int, score float64) GroupTopologyAccountInput {
		return GroupTopologyAccountInput{
			Item: AccountScoringOverviewItem{
				AccountID:       id,
				Platform:        "anthropic",
				Status:          status,
				Schedulable:     sched,
				CurrentPriority: prio,
				DynamicScore:    score,
				HealthState:     rawHealth,
				AssignedTier:    TierPrimary,
			},
			RuntimeStatus:    status,
			Schedulable:      sched,
			RawHealthState:   rawHealth,
			PrevCBByPlugin:   prevCB,
			IsCBConfirming:   cbConf,
			LiveCBResumeAt:   resume,
			Concurrency:      5,
			ConcurrencyKnown: true,
			GroupIDs:         []int64{gid},
			GroupKeys:        []string{CanonicalGroupKey(gid)},
		}
	}

	inputs := []GroupTopologyAccountInput{
		// 1. Empty active group (Total=0, Disabled=2, Avail=0)
		mkAcc(101, 1, "disabled", false, HealthStateDead, false, false, nil, 950, 0),
		mkAcc(102, 1, "disabled", false, HealthStateDead, false, false, nil, 950, 0),

		// 2. Full blackout (Total=3, Avail=0, 2 dead + 1 live CB)
		mkAcc(201, 2, "active", true, HealthStateDead, false, false, nil, 950, 5),
		mkAcc(202, 2, "active", true, HealthStateDead, false, false, nil, 950, 5),
		mkAcc(203, 2, "active", false, HealthStateDegraded, true, false, &resumeIn25m, 600, 30),

		// 3. Multi-account severe collapse (Total=4, Avail=1, 25% < 50%) -> critical > spof
		mkAcc(301, 3, "active", true, HealthStateHealthy, false, false, nil, 1, 92),
		mkAcc(302, 3, "active", true, HealthStateDead, false, false, nil, 950, 5),
		mkAcc(303, 3, "active", true, HealthStateDead, false, false, nil, 950, 5),
		mkAcc(304, 3, "active", true, HealthStateQuarantined, false, false, nil, 600, 15),

		// 4. Single healthy account (Total=1, Avail=1) -> spof
		mkAcc(401, 4, "active", true, HealthStateHealthy, false, false, nil, 1, 95),

		// 5. Dual with 1 live CB (Total=2, Avail=1, 50%) -> spof
		mkAcc(501, 5, "active", true, HealthStateHealthy, false, false, nil, 1, 94),
		mkAcc(502, 5, "active", false, HealthStateDegraded, true, false, &resumeIn25m, 600, 30),

		// 6. Quad hitting 50% CB cap (Total=4, Avail=2, 50%, 2 live CB) -> warning
		mkAcc(601, 6, "active", true, HealthStateHealthy, false, false, nil, 1, 94),
		mkAcc(602, 6, "active", true, HealthStateHealthy, false, false, nil, 1, 93),
		mkAcc(603, 6, "active", false, HealthStateDegraded, true, false, &resumeIn25m, 600, 30),
		mkAcc(604, 6, "active", false, HealthStateDegraded, true, false, &resumeIn25m, 600, 28),

		// 7. Triple all available with 1 degraded + confirming (Total=3, Avail=3) -> warning
		mkAcc(701, 7, "active", true, HealthStateHealthy, false, false, nil, 1, 94),
		mkAcc(702, 7, "active", true, HealthStateHealthy, false, false, nil, 1, 92),
		mkAcc(703, 7, "active", true, HealthStateDegraded, false, true, nil, 200, 55),

		// 8. Triple all healthy (Total=3, Avail=3) -> healthy
		mkAcc(801, 8, "active", true, HealthStateHealthy, false, false, nil, 1, 95),
		mkAcc(802, 8, "active", true, HealthStateHealthy, false, false, nil, 1, 94),
		mkAcc(803, 8, "active", true, HealthStateHealthy, false, false, nil, 10, 90),
	}

	items, sum := BuildGroupSLATopology(inputs, meta, scCfg, now)
	if len(items) != 8 {
		t.Fatalf("expected 8 groups, got %d", len(items))
	}
	byKey := make(map[string]GroupSLATopologyItem, len(items))
	for _, it := range items {
		byKey[it.GroupKey] = it
	}

	// Verify deterministic sort order: critical (3) -> spof (2) -> warning (2) -> healthy (1)
	if sum.TotalGroups != 8 || sum.CriticalGroups != 3 || sum.SPOFGroups != 2 || sum.WarningGroups != 2 || sum.HealthyGroups != 1 {
		t.Fatalf("unexpected summary risk breakdown: %+v", sum)
	}
	if sum.TotalCBActive != 4 { // acc 203, 502, 603, 604
		t.Fatalf("expected 4 unique live CB accounts, got %d", sum.TotalCBActive)
	}

	// State 1: EmptyActive
	g1 := byKey["group:1"]
	if g1.RiskLevel != GroupRiskCritical || !hasReason(g1.RiskReasons, "no_active_accounts") ||
		g1.TotalAccounts != 0 || g1.DisabledAccounts != 2 || *g1.CBMaxAllowed != 0 || *g1.CBRemainingSlots != 0 || *g1.BlackoutFloor != 0 {
		t.Fatalf("state 1 mismatch: %+v", g1)
	}

	// State 2: FullBlackout
	g2 := byKey["group:2"]
	if g2.RiskLevel != GroupRiskCritical ||
		!hasReason(g2.RiskReasons, "zero_available_accounts") ||
		!hasReason(g2.RiskReasons, "cb_headroom_exhausted") ||
		!hasReason(g2.RiskReasons, "blackout_floor_reached") ||
		*g2.UsableNonDead != 1 || *g2.SchedulableNonDead != 0 || *g2.CBActiveCount != 1 ||
		*g2.CBMaxAllowed != 0 || *g2.CBRemainingSlots != 0 || g2.NextCBResumeAt == nil || g2.NextCBResumeSec == nil || *g2.NextCBResumeSec != 1500 {
		t.Fatalf("state 2 mismatch: %+v", g2)
	}

	// State 3: Collapse4to1 (critical > spof)
	g3 := byKey["group:3"]
	if g3.RiskLevel != GroupRiskCritical ||
		!hasReason(g3.RiskReasons, "available_ratio_below_50pct") ||
		!hasReason(g3.RiskReasons, "single_point_of_failure") {
		t.Fatalf("state 3 mismatch: %+v", g3)
	}

	// State 4: SingleHealthy -> spof
	g4 := byKey["group:4"]
	if g4.RiskLevel != GroupRiskSPOF ||
		!hasReason(g4.RiskReasons, "single_point_of_failure") ||
		!hasReason(g4.RiskReasons, "single_account_group") ||
		!hasReason(g4.RiskReasons, "blackout_floor_reached") ||
		*g4.CBMaxAllowed != 0 || *g4.CBRemainingSlots != 0 || *g4.BlackoutFloor != 1 || !*g4.BlackoutProtected || !*g4.CBCapReached {
		t.Fatalf("state 4 mismatch: %+v", g4)
	}

	// State 5: Dual1CB -> spof
	g5 := byKey["group:5"]
	if g5.RiskLevel != GroupRiskSPOF ||
		*g5.UsableNonDead != 2 || *g5.SchedulableNonDead != 1 || *g5.CBActiveCount != 1 ||
		*g5.CBMaxAllowed != 1 || *g5.CBRemainingSlots != 0 || !*g5.BlackoutProtected {
		t.Fatalf("state 5 mismatch: %+v", g5)
	}

	// State 6: QuadCapHit -> warning
	g6 := byKey["group:6"]
	if g6.RiskLevel != GroupRiskWarning ||
		!hasReason(g6.RiskReasons, "cb_headroom_exhausted") ||
		!hasReason(g6.RiskReasons, "circuit_break_active_or_confirming") ||
		!hasReason(g6.RiskReasons, "available_ratio_below_75pct") ||
		*g6.UsableNonDead != 4 || *g6.SchedulableNonDead != 2 || *g6.CBActiveCount != 2 ||
		*g6.CBMaxAllowed != 2 || *g6.CBRemainingSlots != 0 || *g6.BlackoutProtected || !*g6.CBCapReached {
		t.Fatalf("state 6 mismatch: %+v", g6)
	}

	// State 7: TripleDegraded -> warning
	g7 := byKey["group:7"]
	if g7.RiskLevel != GroupRiskWarning ||
		!hasReason(g7.RiskReasons, "circuit_break_active_or_confirming") ||
		!hasReason(g7.RiskReasons, "degraded_accounts_present") ||
		*g7.CBMaxAllowed != 1 || *g7.CBRemainingSlots != 1 || *g7.CBConfirmingCount != 1 {
		t.Fatalf("state 7 mismatch: %+v", g7)
	}

	// State 8: TripleHealthy -> healthy with non-nil empty reasons
	g8 := byKey["group:8"]
	if g8.RiskLevel != GroupRiskHealthy || g8.RiskReasons == nil || len(g8.RiskReasons) != 0 ||
		*g8.UsableNonDead != 3 || *g8.SchedulableNonDead != 3 || *g8.CBActiveCount != 0 ||
		*g8.CBMaxAllowed != 1 || *g8.CBRemainingSlots != 1 || *g8.BlackoutFloor != 1 || *g8.BlackoutProtected || *g8.CBCapReached {
		t.Fatalf("state 8 mismatch: %+v", g8)
	}

	// SSOT Parity check against real v2_pipeline.go Pass 3 guard!
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	slowTTFT := 22000
	// Group 10: 1 account (last_in_group blackout guard)
	// Group 20: 4 accounts where 2 are already live CB (group_cap reached at 50%), 1 severe TTFT, 1 healthy
	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1001, Name: "solo-slow", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 200},
			{ID: 2001, Name: "g20-cb1", Platform: "anthropic", Status: "active", Schedulable: false, Priority: 600},
			{ID: 2002, Name: "g20-cb2", Platform: "anthropic", Status: "active", Schedulable: false, Priority: 600},
			{ID: 2003, Name: "g20-slow", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 200},
			{ID: 2004, Name: "g20-ok", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			1001: {
				Short:                WindowUsageStats{SuccessCount: 8, TTFTSampleCount: 8, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTSlowCount: 6, TTFTSlowSpanSec: 300},
				BurstSuccessCount:    3,
				BurstTTFTSampleCount: 3,
				BurstTTFTAvgMs:       &slowTTFT,
				BurstTTFTSlowCount:   3,
			},
			2003: {
				Short:                WindowUsageStats{SuccessCount: 8, TTFTSampleCount: 8, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTSlowCount: 6, TTFTSlowSpanSec: 300},
				BurstSuccessCount:    3,
				BurstTTFTSampleCount: 3,
				BurstTTFTAvgMs:       &slowTTFT,
				BurstTTFTSlowCount:   3,
			},
			2004: {
				Short: WindowUsageStats{SuccessCount: 10, TTFTSampleCount: 10},
			},
		},
	}
	metaRepo := &staticMetaRepo{
		mockFeatureRepo: baseRepo,
		meta: &AccountGroupsMetaResult{
			AccountGroupIDs: map[int64][]int64{
				1001: {10},
				2001: {20},
				2002: {20},
				2003: {20},
				2004: {20},
			},
			GroupsByID: map[int64]GroupMeta{
				10: {ID: 10, Name: "Solo Group", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
				20: {ID: 20, Name: "Quad Cap Group", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
			},
		},
	}
	// Pre-seed state: 1001 and 2003 at 2/3 pending CB ticks; 2001 & 2002 already live CB
	if err := store.SaveState(ScoringStateFile{
		SchemaVersion: 1,
		Accounts: map[string]AccountScoringState{
			"1001": {AccountID: 1001, PendingTTFTCircuitBreakTicks: 2},
			"2001": {AccountID: 2001, CircuitBrokenByPlugin: true, CircuitBreakResumeAt: &resumeIn25m},
			"2002": {AccountID: 2002, CircuitBrokenByPlugin: true, CircuitBreakResumeAt: &resumeIn25m},
			"2003": {AccountID: 2003, PendingTTFTCircuitBreakTicks: 2},
		},
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(metaRepo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return now }
	ov, err := svc.GetOverview(context.Background(), OverviewFilter{})
	if err != nil {
		t.Fatalf("GetOverview SSOT failed: %v", err)
	}
	ovGroups := make(map[string]GroupSLATopologyItem, len(ov.Groups))
	for _, g := range ov.Groups {
		ovGroups[g.GroupKey] = g
	}
	ovAccs := make(map[int64]AccountScoringOverviewItem, len(ov.Accounts))
	for _, a := range ov.Accounts {
		ovAccs[a.AccountID] = a
	}

	// Group 10: v2_pipeline blocks disable via last_in_group AND topology reports CBRemainingSlots==0 & BlackoutProtected==true
	if *ovGroups["group:10"].CBRemainingSlots != 0 || !*ovGroups["group:10"].BlackoutProtected {
		t.Fatalf("SSOT mismatch for group:10: %+v", ovGroups["group:10"])
	}
	if !hasReason(ovAccs[1001].Reasons, "v2_ttft_circuit_break_keep_schedulable_last_in_group") {
		t.Fatalf("expected v2_pipeline to report last_in_group guard for 1001, got reasons=%v", ovAccs[1001].Reasons)
	}

	// Group 20: v2_pipeline blocks disable via group_cap AND topology reports CBRemainingSlots==0 & CBCapReached==true
	if *ovGroups["group:20"].CBRemainingSlots != 0 || !*ovGroups["group:20"].CBCapReached || *ovGroups["group:20"].CBActiveCount != 2 {
		t.Fatalf("SSOT mismatch for group:20: %+v", ovGroups["group:20"])
	}
	if !hasReason(ovAccs[2003].Reasons, "v2_ttft_circuit_break_keep_schedulable_group_cap") {
		t.Fatalf("expected v2_pipeline to report group_cap guard for 2003, got reasons=%v", ovAccs[2003].Reasons)
	}
}

type staticMetaRepo struct {
	*mockFeatureRepo
	meta *AccountGroupsMetaResult
	err  error
}

func (r *staticMetaRepo) QueryAccountGroupsMeta(_ context.Context, _ []int64) (*AccountGroupsMetaResult, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.meta, nil
}

func TestGroupSLATopology_MultiGroupUngroupedAndV1Hiding(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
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
			{ID: 1, Name: "shared-cb", Platform: "anthropic", Status: "active", Schedulable: false, Priority: 600, Concurrency: 10, ConcurrencyKnown: true},
			{ID: 2, Name: "g10-peer", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1, Concurrency: 5, ConcurrencyKnown: true},
			{ID: 3, Name: "ungrouped-openai", Platform: "openai", Status: "active", Schedulable: true, Priority: 1, Concurrency: 6, ConcurrencyKnown: true},
		},
	}
	if err := store.SaveState(ScoringStateFile{
		SchemaVersion: 1,
		Accounts: map[string]AccountScoringState{
			"1": {AccountID: 1, CircuitBrokenByPlugin: true},
		},
	}); err != nil {
		t.Fatal(err)
	}

	metaRepo := &staticMetaRepo{
		mockFeatureRepo: baseRepo,
		meta: &AccountGroupsMetaResult{
			AccountGroupIDs: map[int64][]int64{
				1: {10, 20},
				2: {10},
			},
			GroupsByID: map[int64]GroupMeta{
				10: {ID: 10, Name: "Claude Pro", Platform: "anthropic", RateMultiplier: 1.5, RateKnown: true},
				20: {ID: 20, Name: "Claude Backup", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
			},
		},
	}

	svc := NewService(metaRepo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return now }

	// 1. Multi-group & ungrouped verification in v2
	ov, err := svc.GetOverview(context.Background(), OverviewFilter{})
	if err != nil {
		t.Fatalf("v2 GetOverview failed: %v", err)
	}
	if ov.GroupTopologyDegraded || ov.GroupTopologyWarning != "" {
		t.Fatalf("expected non-degraded topology, got degraded=%v warning=%q", ov.GroupTopologyDegraded, ov.GroupTopologyWarning)
	}
	// Unique live CB account #1 belongs to BOTH group:10 and group:20, so TotalCBActive MUST be 1 (not 2!).
	if ov.GroupSummary.TotalCBActive != 1 {
		t.Fatalf("expected deduplicated TotalCBActive=1 across multi-group membership, got %d", ov.GroupSummary.TotalCBActive)
	}
	if ov.GroupSummary.PlatformFallbackGroups != 1 {
		t.Fatalf("expected 1 platform fallback group, got %d", ov.GroupSummary.PlatformFallbackGroups)
	}
	accByID := map[int64]AccountScoringOverviewItem{}
	for _, a := range ov.Accounts {
		accByID[a.AccountID] = a
	}
	if !reflect.DeepEqual(accByID[1].GroupIDs, []int64{10, 20}) ||
		!reflect.DeepEqual(accByID[1].GroupKeys, []string{"group:10", "group:20"}) ||
		!reflect.DeepEqual(accByID[1].GroupNames, []string{"Claude Pro", "Claude Backup"}) {
		t.Fatalf("unexpected multi-group account fields: %+v", accByID[1])
	}
	if len(accByID[3].GroupIDs) != 0 || len(accByID[3].GroupNames) != 0 ||
		!reflect.DeepEqual(accByID[3].GroupKeys, []string{"platform:openai"}) {
		t.Fatalf("unexpected ungrouped account fields: %+v", accByID[3])
	}

	// 2. Engine v1 mode: ALL v2-exclusive keys MUST be omitted from JSON!
	cfg := cfgStore.Get()
	cfg.Scoring.AlgorithmVersion = telemetry.AlgorithmVersionV1
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}
	svc.InvalidateCache()

	ovV1, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("v1 GetOverview failed: %v", err)
	}
	rawJSON, err := json.Marshal(ovV1)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Groups []map[string]any `json:"groups"`
	}
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Groups) != 3 {
		t.Fatalf("expected 3 groups in v1 JSON, got %d", len(parsed.Groups))
	}
	v2OnlyKeys := []string{
		"idle_accounts",
		"tier_distribution",
		"cb_enabled",
		"cb_disable_schedulable",
		"cb_max_disable_pct",
		"usable_non_dead",
		"schedulable_non_dead",
		"cb_max_allowed",
		"cb_active_count",
		"cb_planned_count",
		"cb_confirming_count",
		"cb_remaining_slots",
		"blackout_floor",
		"blackout_protected",
		"cb_cap_reached",
		"canary_active_count",
		"canary_max_slots",
		"next_cb_resume_at",
		"next_cb_resume_sec",
	}
	for _, gMap := range parsed.Groups {
		for _, k := range v2OnlyKeys {
			if _, exists := gMap[k]; exists {
				t.Fatalf("v1 group %v MUST omit v2-only key %q, got full map: %v", gMap["group_key"], k, gMap)
			}
		}
	}

	// 3. Hard error in QueryAccountGroupsMeta -> fail-open 200 with degraded flag & platform fallback
	metaRepo.err = errors.New("statement timeout")
	svc.InvalidateCache()
	ovDeg, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("hard group meta error must fail-open, got err: %v", err)
	}
	if !ovDeg.GroupTopologyDegraded || ovDeg.GroupTopologyWarning == "" {
		t.Fatalf("expected degraded topology on hard error, got degraded=%v warning=%q", ovDeg.GroupTopologyDegraded, ovDeg.GroupTopologyWarning)
	}
	if ovDeg.GroupSummary.PlatformFallbackGroups != len(ovDeg.Groups) {
		t.Fatalf("expected all groups to be platform fallback on hard error, got %+v", ovDeg.GroupSummary)
	}

	// 4. SchemaFallback == "account_groups_only" -> degraded=true with warning
	metaRepo.err = nil
	metaRepo.meta.SchemaFallback = "account_groups_only"
	svc.InvalidateCache()
	ovLegacy, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("legacy schema overview failed: %v", err)
	}
	if !ovLegacy.GroupTopologyDegraded || ovLegacy.GroupTopologyWarning == "" {
		t.Fatalf("expected degraded flag on account_groups_only fallback, got degraded=%v warning=%q", ovLegacy.GroupTopologyDegraded, ovLegacy.GroupTopologyWarning)
	}
}

func TestGroupSLATopology_CircuitBrokenTransitionToDeadSSOTParity(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	resumeFuture := now.Add(30 * time.Minute)
	scCfg := telemetry.DefaultScoringConfig()
	scCfg.AlgorithmVersion = telemetry.AlgorithmVersionV2

	// 1. Direct topology engine unit test: prevCB=true & !schedulable, now HealthStateDead
	meta := map[int64]GroupMeta{
		55: {ID: 55, Name: "CB-to-Dead", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
	}
	items, sum := BuildGroupSLATopology([]GroupTopologyAccountInput{
		{
			Item: AccountScoringOverviewItem{
				AccountID:       5501,
				Platform:        "anthropic",
				Status:          "active",
				Schedulable:     false,
				CurrentPriority: 950,
				DynamicScore:    0,
				HealthState:     HealthStateDead,
				AssignedTier:    TierDead,
			},
			RuntimeStatus:  "active",
			Schedulable:    false,
			RawHealthState: HealthStateDead,
			PrevCBByPlugin: true,
			LiveCBResumeAt: &resumeFuture,
			GroupIDs:       []int64{55},
			GroupKeys:      []string{CanonicalGroupKey(55)},
		},
	}, meta, scCfg, now)
	if len(items) != 1 {
		t.Fatalf("expected 1 group, got %d", len(items))
	}
	g := items[0]
	if g.DeadAccounts != 1 || *g.CBActiveCount != 0 || *g.UsableNonDead != 0 || g.NextCBResumeAt != nil || sum.TotalCBActive != 0 {
		t.Fatalf("CB->DEAD topology parity violation: group=%+v summary=%+v", g, sum)
	}

	// 2. End-to-end v2_pipeline test: circuit-broken account now hits confirmed auth dead
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(ScoringStateFile{
		SchemaVersion: 1,
		Accounts: map[string]AccountScoringState{
			"5501": {
				AccountID:             5501,
				CircuitBrokenByPlugin: true,
				CircuitBreakResumeAt:  &resumeFuture,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 5501, Name: "cb-now-dead", Platform: "anthropic", Status: "active", Schedulable: false, Priority: 600},
		},
		errorsMulti: map[int64]MultiWindowErrorRow{
			5501: {
				Short:  WindowErrorStats{ErrorCount: 4, ErrorAuthCount: 4, ErrorHardAuthCount: 4},
				Medium: WindowErrorStats{ErrorCount: 4, ErrorAuthCount: 4, ErrorHardAuthCount: 4},
				Long:   WindowErrorStats{ErrorCount: 4, ErrorAuthCount: 4, ErrorHardAuthCount: 4},
			},
		},
	}
	metaRepo := &staticMetaRepo{
		mockFeatureRepo: baseRepo,
		meta: &AccountGroupsMetaResult{
			AccountGroupIDs: map[int64][]int64{5501: {55}},
			GroupsByID:      meta,
		},
	}
	svc := NewService(metaRepo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return now }
	ov, err := svc.GetOverview(context.Background(), OverviewFilter{})
	if err != nil {
		t.Fatalf("GetOverview CB->DEAD failed: %v", err)
	}
	if len(ov.Accounts) != 1 || ov.Accounts[0].HealthState != HealthStateDead || ov.Accounts[0].CircuitBrokenByPlugin {
		t.Fatalf("expected DEAD account not marked CircuitBrokenByPlugin, got %+v", ov.Accounts)
	}
	if len(ov.Groups) != 1 || ov.Groups[0].DeadAccounts != 1 || *ov.Groups[0].CBActiveCount != 0 || *ov.Groups[0].UsableNonDead != 0 {
		t.Fatalf("expected group dead=1 cb_active=0 usable=0, got %+v", ov.Groups)
	}
}

func TestFilterOverviewResponse_DeepCopyIsolationAndGroupSummaryRecompute(t *testing.T) {
	lat := int64(250)
	tps := 45.5
	demoted := "2026-12-28T00:00:00Z"
	remSlots := 1
	cbAct0 := 0
	cbAct1 := 1
	usable2 := 2
	cbCapFalse := false
	bpFalse := false

	full := &ScoringOverviewResponse{
		AlgorithmVersion: telemetry.AlgorithmVersionV2,
		ConfigSnapshot:   telemetry.DefaultScoringConfig(),
		CurvePreview: []CurvePoint{
			{Score: 90, Priority: 1, ContinuousPriority: 1},
		},
		Accounts: []AccountScoringOverviewItem{
			{
				AccountID:       1,
				Name:            "anth-ok",
				Platform:        "anthropic",
				Status:          "active",
				Schedulable:     true,
				GroupIDs:        []int64{10},
				GroupKeys:       []string{"group:10"},
				GroupNames:      []string{"AnthGroup"},
				LatencyMsLatest: &lat,
				DemotedSince:    &demoted,
				Reasons:         []string{"r1"},
				ScoreBreakdown: ScoreBreakdown{
					TPSValue:         &tps,
					ActiveDimensions: []string{"reliability", "ttft"},
				},
			},
			{
				AccountID:             2,
				Name:                  "openai-cb",
				Platform:              "openai",
				Status:                "active",
				Schedulable:           false,
				CircuitBrokenByPlugin: true,
				GroupIDs:              []int64{20},
				GroupKeys:             []string{"group:20"},
				GroupNames:            []string{"OpenAIGroup"},
			},
			{
				AccountID:  3,
				Name:       "openai-err",
				Platform:   "openai",
				Status:     "error",
				GroupIDs:   []int64{20},
				GroupKeys:  []string{"group:20"},
				GroupNames: []string{"OpenAIGroup"},
			},
		},
		Groups: []GroupSLATopologyItem{
			{
				GroupKey:          "group:10",
				DisplayName:       "AnthGroup",
				Platform:          "anthropic",
				RiskLevel:         GroupRiskHealthy,
				RiskReasons:       []string{},
				TotalAccounts:     1,
				AvailableAccounts: 1,
				TierDistribution:  map[string]int{TierPrimary: 1},
				UsableNonDead:     &usable2,
				CBActiveCount:     &cbAct0,
				CBRemainingSlots:  &remSlots,
				BlackoutProtected: &bpFalse,
				CBCapReached:      &cbCapFalse,
				AccountIDs:        []int64{1},
			},
			{
				GroupKey:          "group:20",
				DisplayName:       "OpenAIGroup",
				Platform:          "openai",
				RiskLevel:         GroupRiskCritical,
				RiskReasons:       []string{"zero_available_accounts"},
				TotalAccounts:     2,
				AvailableAccounts: 0,
				TierDistribution:  map[string]int{TierQuarantine: 1, TierDead: 1},
				UsableNonDead:     &usable2,
				CBActiveCount:     &cbAct1,
				CBRemainingSlots:  &cbAct0,
				BlackoutProtected: &bpFalse,
				CBCapReached:      &cbCapFalse,
				AccountIDs:        []int64{2, 3},
			},
		},
	}

	// 1. Deep-copy mutation isolation check
	cp := filterOverviewResponse(full, OverviewFilter{})
	cp.CurvePreview[0].Priority = 999
	cp.Accounts[0].GroupIDs[0] = 888
	cp.Accounts[0].ScoreBreakdown.ActiveDimensions[0] = "MUTATED"
	*cp.Accounts[0].ScoreBreakdown.TPSValue = 0.1
	*cp.Accounts[0].LatencyMsLatest = 99999
	*cp.Accounts[0].DemotedSince = "MUTATED"
	cp.Accounts[0].Reasons[0] = "MUTATED"
	cp.Groups[0].TierDistribution[TierPrimary] = 99
	*cp.Groups[0].CBRemainingSlots = 77

	if full.CurvePreview[0].Priority != 1 ||
		full.Accounts[0].GroupIDs[0] != 10 ||
		full.Accounts[0].ScoreBreakdown.ActiveDimensions[0] != "reliability" ||
		*full.Accounts[0].ScoreBreakdown.TPSValue != 45.5 ||
		*full.Accounts[0].LatencyMsLatest != 250 ||
		*full.Accounts[0].DemotedSince != "2026-12-28T00:00:00Z" ||
		full.Accounts[0].Reasons[0] != "r1" ||
		full.Groups[0].TierDistribution[TierPrimary] != 1 ||
		*full.Groups[0].CBRemainingSlots != 1 {
		t.Fatal("deep-copy violation: mutating filtered response polluted cached full overview")
	}

	// 2. Platform filter recomputes Groups & GroupSummary (including TotalCBActive)
	anthOnly := filterOverviewResponse(full, OverviewFilter{Platform: "anthropic"})
	if len(anthOnly.Groups) != 1 || anthOnly.Groups[0].GroupKey != "group:10" ||
		anthOnly.GroupSummary.TotalGroups != 1 || anthOnly.GroupSummary.HealthyGroups != 1 ||
		anthOnly.GroupSummary.CriticalGroups != 0 || anthOnly.GroupSummary.TotalCBActive != 0 {
		t.Fatalf("platform=anthropic GroupSummary mismatch: groups=%+v sum=%+v", anthOnly.Groups, anthOnly.GroupSummary)
	}

	openaiOnly := filterOverviewResponse(full, OverviewFilter{Platform: "openai"})
	if len(openaiOnly.Groups) != 1 || openaiOnly.Groups[0].GroupKey != "group:20" ||
		openaiOnly.GroupSummary.TotalGroups != 1 || openaiOnly.GroupSummary.CriticalGroups != 1 ||
		openaiOnly.GroupSummary.TotalCBActive != 1 {
		t.Fatalf("platform=openai GroupSummary mismatch: groups=%+v sum=%+v", openaiOnly.Groups, openaiOnly.GroupSummary)
	}

	// 3. Status filter recomputes Groups & GroupSummary
	errOnly := filterOverviewResponse(full, OverviewFilter{Status: "error"})
	if len(errOnly.Accounts) != 1 || len(errOnly.Groups) != 1 || errOnly.Groups[0].GroupKey != "group:20" ||
		errOnly.GroupSummary.TotalGroups != 1 || errOnly.GroupSummary.CriticalGroups != 1 {
		t.Fatalf("status=error GroupSummary mismatch: accs=%d groups=%+v sum=%+v", len(errOnly.Accounts), errOnly.Groups, errOnly.GroupSummary)
	}
}
