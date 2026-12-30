package modelhealth

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

type fakeSource struct {
	calls atomic.Int32
	data  dataset
	err   error
	hook  func(context.Context, query, bool)
}

func (f *fakeSource) load(ctx context.Context, q query, start, end time.Time, exempt, background bool) (dataset, error) {
	f.calls.Add(1)
	if f.hook != nil {
		f.hook(ctx, q, background)
	}
	return f.data, f.err
}

func testService(t *testing.T, f *fakeSource) *Service {
	t.Helper()
	s := NewService(nil, nil, nil, nil)
	s.source = f
	s.config = telemetry.DefaultConfig
	t.Cleanup(func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}

func sampleData() dataset {
	return dataset{ops: true, probes: true, capability: "full",
		accounts: map[int64]AccountModelCell{1: {AccountID: 1, AccountName: "alpha", Platform: "openai", GroupIDs: []int64{1}, GroupKeys: []string{"group:1"}, GroupNames: []string{"group 1"}, Schedulable: true}},
		usage:    []AccountModelCell{{AccountID: 1, Model: "A", SuccessCount: 50}, {AccountID: 1, Model: "B", SuccessCount: 10}},
		faults:   []AccountModelCell{{AccountID: 1, Model: "B", VisibleErrorCount: 10, RecoveredErrorCount: 5}}}
}

func TestMatrixDualSourceErrorMergeAndIncludeRecovered(t *testing.T) {
	s := testService(t, &fakeSource{data: sampleData()})
	for _, tc := range []struct {
		flag bool
		rate float64
	}{{true, 60}, {false, 50}} {
		w := request(s, fmt.Sprintf("matrix?include_recovered=%t&model=B", tc.flag))
		var v struct{ Data ModelMatrixResponse }
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || len(v.Data.Cells) != 1 {
			t.Fatal(w.Code, w.Body.String(), err)
		}
		c := v.Data.Cells[0]
		if c.VisibleErrorCount != 10 || c.RecoveredErrorCount != 5 || *c.ErrorRatePct != tc.rate || !slices.Contains(c.Flags, "tearing_error") || !slices.Contains(c.Flags, "silent_failover_hotspot") || v.Data.Summary.TotalCells != 2 {
			t.Fatalf("%+v", c)
		}
		t.Logf("include_recovered=%v error_rate=%.1f%% flags=%v", tc.flag, *c.ErrorRatePct, c.Flags)
	}
}

func TestMatrixLatencyTearingAndFloorGuard(t *testing.T) {
	for _, tc := range []struct {
		a, b int
		want bool
	}{{4000, 10000, true}, {400, 1200, false}, {0, 18000, false}, {5000, 12499, false}, {5557, 72480, true}} {
		d := sampleData()
		d.ops = false
		for i := range d.usage {
			d.usage[i].TTFTSampleCount = 10
		}
		d.usage[0].TTFTP95Ms = &tc.a
		d.usage[1].TTFTP95Ms = &tc.b
		m, _, err := buildMatrix(d, query{}, telemetry.DefaultConfig(), 2)
		if err != nil || m.Summary.TearingCells > 0 != tc.want || m.Cells[0].ErrorRatePct != nil {
			t.Fatalf("%+v %+v %v", tc, m.Summary, err)
		}
	}
}

func TestMatrixHighCardinalityTruncation(t *testing.T) {
	d := dataset{ops: true, probes: true, capability: "unavailable"}
	for id := int64(1); id <= 500; id++ {
		for i := 1; i <= 15; i++ {
			d.usage = append(d.usage, AccountModelCell{AccountID: id, Model: fmt.Sprintf("m%d", i), SuccessCount: 20})
		}
	}
	d.faults = []AccountModelCell{{AccountID: 500, Model: "m15", VisibleErrorCount: 19}}
	s := testService(t, &fakeSource{data: d})
	q := query{window: "7d"}
	r, err := s.matrix(context.Background(), q, s.config())
	if err != nil || len(r.Cells) != 1000 || r.Summary.TotalCells != 7500 || !r.Summary.Truncated || r.Cells[0].AccountID != 500 || r.Cells[0].CellStatus != "critical" {
		t.Fatalf("%+v %v", r.Summary, err)
	}
	q.account = 499
	r, err = s.matrix(context.Background(), q, s.config())
	if err != nil || len(r.Cells) != 15 || r.Summary.Truncated || !r.CacheHit {
		t.Fatal(r.Summary, err)
	}
}

func TestMatrixMarginInversionFullVsDegraded(t *testing.T) {
	d := sampleData()
	d.usage[0].ActualCost = scoring.MicroUSDPtr(500000)
	d.usage[0].AccountCost = scoring.MicroUSDPtr(2500000)
	for _, capability := range []string{"full", "actual_only", "unavailable"} {
		d.capability = capability
		r, _, err := buildMatrix(d, query{}, telemetry.DefaultConfig(), 2)
		if err != nil || r.Summary.MarginInversionCells > 0 != (capability == "full") {
			t.Fatal(r.Summary, err)
		}
	}
	_, _, err := margin(scoring.MicroUSDPtr(math.MaxInt64), scoring.MicroUSDPtr(-1))
	if err != scoring.ErrMicroUSDOverflow {
		t.Fatal(err)
	}
}

func TestProbesZombieVsFailingClassification(t *testing.T) {
	for _, tc := range []struct {
		errors           int
		success, traffic int64
		message, want    string
	}{
		{10, 0, 0, "404", "zombie"}, {4, 0, 0, "404", "failing"}, {10, 1, 0, "404", "failing"}, {5, 0, 1, "404", "failing"}, {6, 0, 0, "403 Cloudflare", "zombie"}, {6, 0, 0, "14041", "failing"}, {10, 0, 0, "余额不足 404", "failing"}, {6, 0, 0, "does not allow /v1/messages", "zombie"}, {10, 0, 1, "timeout", "zombie"},
	} {
		got, _, _ := classify(ProbePlanAuditItem{Enabled: true, ConsecutiveFailures: tc.errors, Fail24h: int64(tc.errors), Traffic7dSuccess: tc.traffic, Success24h: tc.success, LatestErrorSummary: tc.message}, 5)
		if got != tc.want {
			t.Fatalf("%+v got %s", tc, got)
		}
	}
}

func TestProbesUncoveredRevenuePctExactRat(t *testing.T) {
	d := sampleData()
	d.usage = append(d.usage, AccountModelCell{Model: "A", ActualCost: scoring.MicroUSDPtr(2)}, AccountModelCell{Model: "B", ActualCost: scoring.MicroUSDPtr(1)})
	d.plans = []ProbePlanAuditItem{{PlanID: 1, AccountID: 1, ModelID: "B", Enabled: true, Success24h: 1, Total24h: 1}, {PlanID: 2, AccountID: 1, ModelID: "old", Enabled: true, ConsecutiveFailures: 10, Fail24h: 10, LatestErrorSummary: "404"}}
	s := testService(t, &fakeSource{data: d})
	w := request(s, "probes")
	var body struct{ Data ModelProbesResponse }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 {
		t.Fatal(w.Body.String(), err)
	}
	p := body.Data
	c := p.CoverageSummary
	if *c.UncoveredRevenuePct != 66.67 || *c.UncoveredRevenuePct+*c.RevenueCoveragePct != 100 || len(p.UncoveredModels) != 1 || p.UncoveredModels[0].Model != "A" || p.Plans[0].Status != "zombie" {
		t.Fatalf("%+v", p)
	}
	d.capability = "unavailable"
	m, _, _ := buildMatrix(d, query{}, s.config(), 2)
	if m.Summary.CoverageBasis != "requests" || m.Summary.UncoveredRevenuePct != nil || m.Summary.UncoveredRequestPct == nil {
		t.Fatal(m.Summary)
	}
	m, _, _ = buildMatrix(dataset{ops: true, probes: true}, query{}, s.config(), 2)
	if m.Summary.ProbeCoveragePct != nil || m.Summary.CoverageBasis != "none" {
		t.Fatal(m.Summary)
	}
}

func TestMatrixSingleflightCacheAnd15sRefreshThrottle(t *testing.T) {
	f := &fakeSource{data: sampleData(), hook: func(context.Context, query, bool) { time.Sleep(10 * time.Millisecond) }}
	s := testService(t, f)
	q := query{window: "6h"}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.matrix(context.Background(), q, s.config())
			if err != nil {
				t.Error(err)
				return
			}
			r.Cells[0].GroupKeys[0] = "mutated"
			*r.Cells[0].ErrorRatePct = 11
		}()
	}
	wg.Wait()
	if f.calls.Load() != 1 {
		t.Fatal(f.calls.Load())
	}
	start := time.Now()
	r, err := s.matrix(context.Background(), q, s.config())
	elapsed := time.Since(start)
	if err != nil || !r.CacheHit || elapsed >= 20*time.Millisecond || r.Cells[0].GroupKeys[0] != "group:1" || *r.Cells[0].ErrorRatePct != 50 {
		t.Fatal(err, elapsed, r.Cells[0])
	}
	q.refresh = true
	for i := 0; i < 2; i++ {
		r, err = s.matrix(context.Background(), q, s.config())
		if err != nil || r.Throttled != (i == 1) || f.calls.Load() != 2 {
			t.Fatal(err, r, f.calls.Load())
		}
	}
	if r.RetryAfterSeconds < 1 || r.RetryAfterSeconds > 15 {
		t.Fatal(r)
	}
	t.Logf("20 concurrent / 1 source load; cached %s; throttled retry %ds", elapsed, r.RetryAfterSeconds)
	s.InvalidateCache()
	if r, err = s.matrix(context.Background(), q, s.config()); err != nil || r.CacheHit || f.calls.Load() != 3 {
		t.Fatal(r, err)
	}
}

func TestMatrixSimulatedLoad(t *testing.T) {
	d := dataset{ops: true, probes: true, capability: "unavailable"}
	// Same grouping cardinality as SQL-2 / SQL-3. 20,000 successes, 1,000 errors.
	for id := int64(1); id <= 100; id++ {
		for i := 0; i < 10; i++ {
			model := fmt.Sprintf("model-%d", i)
			d.usage = append(d.usage, AccountModelCell{AccountID: id, Model: model, SuccessCount: 20})
			d.faults = append(d.faults, AccountModelCell{AccountID: id, Model: model, VisibleErrorCount: 1})
		}
	}
	s := testService(t, &fakeSource{data: d})
	var cold, warm []time.Duration
	for range 20 {
		s.InvalidateCache()
		for _, set := range []*[]time.Duration{&cold, &warm} {
			start := time.Now()
			r, err := s.matrix(context.Background(), query{window: "7d"}, s.config())
			*set = append(*set, time.Since(start))
			if err != nil || len(r.Cells) != 1000 {
				t.Fatal(err)
			}
		}
	}
	slices.Sort(cold)
	slices.Sort(warm)
	t.Logf("in-memory service simulated aggregate P95 cold=%s warm=%s", cold[18], warm[18])
	if cold[18] > 800*time.Millisecond || warm[18] > 20*time.Millisecond {
		t.Fatal("P95 exceeded")
	}
}

func TestModelHealthColdCacheRate(t *testing.T) {
	c := AccountModelCell{CacheEligibleRequests: 10, LargeColdStartRequests: 1, CacheEligibleInputTokens: 200000}
	if got := cacheRate(&c, 90000, 100000, 0); got == nil || *got != 85.71 {
		t.Fatal(got)
	}
	c.LargeColdStartRequests = 3
	if got := cacheRate(&c, 90000, 100000, 0); got == nil || *got != 59.02 {
		t.Fatal(got)
	}
	c.LargeColdStartRequests = 10
	if got := cacheRate(&c, 100, 200000, 100); got == nil || *got != .05 {
		t.Fatal(got)
	}
	if got := cacheRate(&AccountModelCell{}, 0, 0, 0); got != nil {
		t.Fatal(got)
	}
}

func TestModelHealthSanitizeBeforeTruncation(t *testing.T) {
	prefix := strings.Repeat("文", 150)
	a, b := modelName(prefix+"a"), modelName(prefix+"b")
	if a == b || len([]rune(a)) > 128 || modelName(a) != a {
		t.Fatal(a, b)
	}
	raw := "https://user:pass@example.test/path?token=hidden Bearer secretvalue\n" + prefix + prefix
	s := clean(raw, 200)
	if len([]rune(s)) != 200 || !strings.HasSuffix(s, "…") || strings.Contains(s, "hidden") || strings.Contains(s, "secretvalue") || strings.Contains(s, "example.test") {
		t.Fatal(s)
	}
}

func TestCoverageBelowActionThreshold(t *testing.T) {
	d := sampleData()
	d.usage = nil
	d.faults = nil
	for _, name := range []string{"A", "B", "C"} {
		// Mirror both grouping sets emitted by the repository.
		row := AccountModelCell{AccountID: 1, Model: name, SuccessCount: 5, ActualCost: scoring.MicroUSDPtr(10_000_000)}
		d.usage = append(d.usage, row)
		row.AccountID = 0
		d.usage = append(d.usage, row)
	}
	for _, tc := range []struct{ cap, basis string }{{"full", "revenue"}, {"unavailable", "requests"}} {
		d.capability = tc.cap
		m, p, err := buildMatrix(d, query{}, telemetry.DefaultConfig(), 2)
		s := m.Summary
		if err != nil || s.CoverageBasis != tc.basis || s.ProbeCoveragePct == nil || *s.ProbeCoveragePct != 0 || s.UncoveredRequestPct == nil || *s.UncoveredRequestPct != 100 || p.CoverageSummary.ActiveModelsCount != 0 || len(p.UncoveredModels) != 0 {
			t.Fatal(s, p, err)
		}
		if tc.basis == "revenue" && (s.UncoveredRevenuePct == nil || *s.ProbeCoveragePct+*s.UncoveredRevenuePct != 100) {
			t.Fatal(s)
		}
	}
	for _, tc := range []dataset{{probes: true}, {usage: d.usage, accounts: d.accounts}} {
		m, _, err := buildMatrix(tc, query{}, telemetry.DefaultConfig(), 2)
		if err != nil || m.Summary.CoverageBasis != "none" || m.Summary.ProbeCoveragePct != nil || m.Summary.UncoveredRequestPct != nil {
			t.Fatal(m.Summary, err)
		}
	}
}

func TestModelSingleSiblingNineSamplesAndSmallLoss(t *testing.T) {
	for _, single := range []bool{true, false} {
		d := sampleData()
		d.usage[1].SuccessCount = 4
		d.usage[1].ActualCost = scoring.MicroUSDPtr(1)
		d.usage[1].AccountCost = scoring.MicroUSDPtr(2_000_000)
		d.faults[0].VisibleErrorCount = 5
		d.faults[0].RecoveredErrorCount = 0
		if single {
			d.usage = d.usage[1:]
			d.usage[0].SuccessCount = 10
		}
		m, _, err := buildMatrix(d, query{}, telemetry.DefaultConfig(), 2)
		if err != nil || len(m.Cells) != len(d.usage) || m.Summary.TearingCells != 0 || m.Summary.MarginInversionCells != 0 {
			t.Fatal(err, m)
		}
		for _, c := range m.Cells {
			if c.Model == "B" && (c.GrossMargin == nil || *c.GrossMargin != -1_999_999 || !single && c.TotalRequests != 9) {
				t.Fatal(c)
			}
		}
	}
	if _, _, err := margin(scoring.MicroUSDPtr(math.MinInt64), scoring.MicroUSDPtr(0)); err != scoring.ErrMicroUSDOverflow {
		t.Fatal("negating MinInt64 must be rejected", err)
	}
}

func TestCacheInvalidationAtomicRefreshGeneration(t *testing.T) {
	f := &fakeSource{data: sampleData()}
	s := testService(t, f)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 10000 {
			s.InvalidateCache()
		}
	}()
	for range 10000 {
		s.mu.Lock()
		m, p, r := s.matrices.Gen(), s.probes.Gen(), s.refreshes.Gen()
		s.mu.Unlock()
		if m != p || p != r {
			t.Fatalf("mixed generations %d/%d/%d", m, p, r)
		}
	}
	wg.Wait()
	q := query{window: "1h", refresh: true}
	f.hook = func(context.Context, query, bool) { s.InvalidateCache() }
	if _, err := s.matrix(context.Background(), q, s.config()); err != nil {
		t.Fatal(err)
	}
	f.hook = nil
	for _, throttled := range []bool{false, true} {
		m, err := s.matrix(context.Background(), q, s.config())
		if err != nil || m.Throttled != throttled || f.calls.Load() != 2 {
			t.Fatal(m, err, f.calls.Load())
		}
	}
}
