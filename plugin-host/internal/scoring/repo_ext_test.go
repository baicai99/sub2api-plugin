package scoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"sub2api-plugin-host/internal/telemetry"
)

func TestPostgresFeatureRepo_EmptyAccountIDsShortCircuit(t *testing.T) {
	// With empty accountIDs, all batch methods must short-circuit cleanly without touching pool.
	repo := NewPostgresFeatureRepo(nil)
	ctx := context.Background()
	now := time.Now().UTC()

	if m, err := repo.QueryScheduledTestLatencyBatch(ctx, nil, now.Add(-24*time.Hour), now, now.Add(-48*time.Hour)); err != nil || len(m) != 0 {
		t.Fatalf("QueryScheduledTestLatencyBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryUsageMultiWindowBatch(ctx, nil, now.Add(-6*time.Hour), now.Add(-1*time.Hour), now.Add(-15*time.Minute), now, 15000); err != nil || len(m) != 0 {
		t.Fatalf("QueryUsageMultiWindowBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryErrorsMultiWindowBatch(ctx, nil, now.Add(-6*time.Hour), now.Add(-1*time.Hour), now.Add(-15*time.Minute), now, true, true); err != nil || len(m) != 0 {
		t.Fatalf("QueryErrorsMultiWindowBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryHourlyUsageBatch(ctx, nil, now.Add(-24*time.Hour), now); err != nil || len(m) != 0 {
		t.Fatalf("QueryHourlyUsageBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryHourlyErrorsBatch(ctx, nil, now.Add(-24*time.Hour), now, true, true); err != nil || len(m) != 0 {
		t.Fatalf("QueryHourlyErrorsBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryAccountModelStatsBatch(ctx, nil, now.Add(-6*time.Hour), now); err != nil || len(m) != 0 {
		t.Fatalf("QueryAccountModelStatsBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryAccountsForWindow(ctx, now.Add(-24*time.Hour), now); err != nil || len(m) != 0 {
		t.Fatalf("QueryAccountsForWindow nil pool failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryAccountsForWindow(ctx, now, now.Add(-1*time.Hour)); err != nil || len(m) != 0 {
		t.Fatalf("QueryAccountsForWindow reversed range failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryDailyExactQuantilesBatch(ctx, nil, now.Add(-24*time.Hour), now); err != nil || len(m) != 0 {
		t.Fatalf("QueryDailyExactQuantilesBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryDailyExactQuantilesBatch(ctx, []int64{1}, now.Add(-24*time.Hour), now); err != nil || len(m) != 0 {
		t.Fatalf("QueryDailyExactQuantilesBatch nil pool failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryPeriodExactQuantilesBatch(ctx, nil, now.Add(-7*24*time.Hour), now); err != nil || len(m) != 0 {
		t.Fatalf("QueryPeriodExactQuantilesBatch empty failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryPeriodExactQuantilesBatch(ctx, []int64{1}, now.Add(-7*24*time.Hour), now); err != nil || len(m) != 0 {
		t.Fatalf("QueryPeriodExactQuantilesBatch nil pool failed: len=%d err=%v", len(m), err)
	}
	if m, err := repo.QueryAccountGroupsMeta(ctx, nil); err != nil || m == nil || len(m.AccountGroupIDs) != 0 || len(m.GroupsByID) != 0 {
		t.Fatalf("QueryAccountGroupsMeta empty failed: res=%+v err=%v", m, err)
	}
	if m, err := repo.QueryAccountGroupsMeta(ctx, []int64{1}); err != nil || m == nil || len(m.AccountGroupIDs) != 0 {
		t.Fatalf("QueryAccountGroupsMeta nil pool failed: res=%+v err=%v", m, err)
	}
}

type fakePGRows struct {
	data [][]any
	idx  int
	err  error
}

func (f *fakePGRows) Next() bool {
	if f.idx >= len(f.data) {
		return false
	}
	f.idx++
	return true
}

func (f *fakePGRows) Scan(dest ...any) error {
	row := f.data[f.idx-1]
	if len(dest) != len(row) {
		return fmt.Errorf("scan dest len %d != row len %d", len(dest), len(row))
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Ptr {
			return fmt.Errorf("dest[%d] not pointer", i)
		}
		if row[i] == nil {
			dv.Elem().Set(reflect.Zero(dv.Elem().Type()))
			continue
		}
		sv := reflect.ValueOf(row[i])
		if sv.Type().AssignableTo(dv.Elem().Type()) {
			dv.Elem().Set(sv)
			continue
		}
		return fmt.Errorf("cannot assign %T to %s", row[i], dv.Elem().Type())
	}
	return nil
}

func (f *fakePGRows) Err() error { return f.err }
func (f *fakePGRows) Close()     {}

type fakePGQueryer struct {
	mu      sync.Mutex
	queries []string
	fn      func(sql string, args ...any) (pgRows, error)
}

func (f *fakePGQueryer) Query(_ context.Context, sql string, args ...any) (pgRows, error) {
	f.mu.Lock()
	f.queries = append(f.queries, sql)
	f.mu.Unlock()
	return f.fn(sql, args...)
}

func TestQueryAccountGroupsMeta_ZeroGhostAndLegacySchemaFailOpen(t *testing.T) {
	ctx := context.Background()

	// 1. Level 0 standard schema: INNER JOIN groups + deleted_at IS NULL + status active, dedup + empty name fallback
	q0 := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if !strings.Contains(sql, "INNER JOIN groups g ON g.id = ag.group_id") ||
				!strings.Contains(sql, "g.deleted_at IS NULL") ||
				!strings.Contains(sql, "COALESCE(g.status, 'active') = 'active'") {
				t.Fatalf("Level 0 SQL missing zero-ghost INNER JOIN filter:\n%s", sql)
			}
			return &fakePGRows{
				data: [][]any{
					{int64(1), int64(21), "Claude Pro", "anthropic", 1.5},
					{int64(1), int64(21), "Claude Pro", "anthropic", 1.5}, // duplicate row
					{int64(1), int64(10), "", "anthropic", 1.0},           // empty name -> Group #10
				},
			}, nil
		},
	}
	repo0 := &PostgresFeatureRepo{queryer: q0}
	res0, err := repo0.QueryAccountGroupsMeta(ctx, []int64{1})
	if err != nil {
		t.Fatalf("Level 0 failed: %v", err)
	}
	if res0.SchemaFallback != "" {
		t.Fatalf("expected empty SchemaFallback on Level 0, got %q", res0.SchemaFallback)
	}
	if !reflect.DeepEqual(res0.AccountGroupIDs[1], []int64{10, 21}) {
		t.Fatalf("expected deduplicated sorted [10 21], got %v", res0.AccountGroupIDs[1])
	}
	if res0.GroupsByID[21].Name != "Claude Pro" || !res0.GroupsByID[21].RateKnown || res0.GroupsByID[21].RateMultiplier != 1.5 {
		t.Fatalf("unexpected GroupMeta for 21: %+v", res0.GroupsByID[21])
	}
	if res0.GroupsByID[10].Name != "Group #10" {
		t.Fatalf("expected empty name fallback to Group #10, got %q", res0.GroupsByID[10].Name)
	}

	// 2. Level 0 returns 42703 -> auto-falls back to Level 1 (minimal_groups) & caches level=1 for 2nd call
	q1 := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "rate_multiplier") {
				return nil, &pgconn.PgError{Code: "42703", Message: "column g.rate_multiplier does not exist"}
			}
			if !strings.Contains(sql, "INNER JOIN groups g ON g.id = ag.group_id") ||
				!strings.Contains(sql, "g.deleted_at IS NULL") ||
				!strings.Contains(sql, "COALESCE(g.status, 'active') = 'active'") {
				t.Fatalf("expected Level 1 minimal_groups SQL with deleted_at & status active filter, got:\n%s", sql)
			}
			return &fakePGRows{
				data: [][]any{
					{int64(2), int64(30), "Legacy Named Group", "openai"},
				},
			}, nil
		},
	}
	repo1 := &PostgresFeatureRepo{queryer: q1}
	res1, err := repo1.QueryAccountGroupsMeta(ctx, []int64{2})
	if err != nil {
		t.Fatalf("Level 1 fallback failed: %v", err)
	}
	if res1.SchemaFallback != "minimal_groups" || res1.GroupsByID[30].Name != "Legacy Named Group" || res1.GroupsByID[30].RateKnown {
		t.Fatalf("unexpected Level 1 result: %+v", res1)
	}
	if len(q1.queries) != 2 {
		t.Fatalf("expected 2 queries on first call (Level 0 err + Level 1 ok), got %d", len(q1.queries))
	}
	// Second call goes directly to Level 1 (zero redundant 42703 error)
	if _, err := repo1.QueryAccountGroupsMeta(ctx, []int64{2}); err != nil {
		t.Fatalf("Level 1 second call failed: %v", err)
	}
	if len(q1.queries) != 3 {
		t.Fatalf("expected cached Level 1 to issue 1 query (total 3), got %d", len(q1.queries))
	}

	// 3. Level 0 -> 42703, Level 1 -> 42703 -> falls back to Level 2 (account_groups_only) & caches level=2
	q2 := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "INNER JOIN groups") {
				return nil, &pgconn.PgError{Code: "42703", Message: "undefined column"}
			}
			return &fakePGRows{
				data: [][]any{
					{int64(3), int64(99)},
				},
			}, nil
		},
	}
	repo2 := &PostgresFeatureRepo{queryer: q2}
	res2, err := repo2.QueryAccountGroupsMeta(ctx, []int64{3})
	if err != nil {
		t.Fatalf("Level 2 fallback failed: %v", err)
	}
	if res2.SchemaFallback != "account_groups_only" || res2.GroupsByID[99].Name != "Group #99" {
		t.Fatalf("unexpected Level 2 result: %+v", res2)
	}
	if len(q2.queries) != 3 {
		t.Fatalf("expected 3 queries on first call (L0+L1+L2), got %d", len(q2.queries))
	}
	if _, err := repo2.QueryAccountGroupsMeta(ctx, []int64{3}); err != nil {
		t.Fatalf("Level 2 second call failed: %v", err)
	}
	if len(q2.queries) != 4 {
		t.Fatalf("expected cached Level 2 to issue 1 query (total 4), got %d", len(q2.queries))
	}

	// 4. Level 0 -> 42P01 (missing groups table) jumps straight to Level 2
	q2Direct := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "INNER JOIN groups") {
				return nil, &pgconn.PgError{Code: "42P01", Message: "relation groups does not exist"}
			}
			return &fakePGRows{data: [][]any{{int64(5), int64(7)}}}, nil
		},
	}
	repoDirect := &PostgresFeatureRepo{queryer: q2Direct}
	resDirect, err := repoDirect.QueryAccountGroupsMeta(ctx, []int64{5})
	if err != nil || resDirect.SchemaFallback != "account_groups_only" || len(q2Direct.queries) != 2 {
		t.Fatalf("expected direct 42P01 jump to Level 2 in 2 queries, res=%+v err=%v queries=%d", resDirect, err, len(q2Direct.queries))
	}

	// 5. Hard non-schema error propagates without degrading cached schema level
	hardErr := errors.New("connection reset by peer")
	repoHard := &PostgresFeatureRepo{
		queryer: &fakePGQueryer{fn: func(string, ...any) (pgRows, error) { return nil, hardErr }},
	}
	if _, err := repoHard.QueryAccountGroupsMeta(ctx, []int64{1}); !errors.Is(err, hardErr) {
		t.Fatalf("expected hard error propagated, got %v", err)
	}
	if repoHard.groupsMetaSchemaLevel.Load() != 0 {
		t.Fatalf("hard error must not mutate schema fallback level, got %d", repoHard.groupsMetaSchemaLevel.Load())
	}
}

func TestQueryAllActiveAccounts_ConcurrencyColumnFailOpen(t *testing.T) {
	ctx := context.Background()
	ten := 10
	zero := 0

	// 1. Standard schema distinguishes known positive, known 0, and SQL NULL
	qStd := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if !strings.Contains(sql, "concurrency") {
				t.Fatalf("expected concurrency column in standard SQL")
			}
			return &fakePGRows{
				data: [][]any{
					{int64(1), "a1", "anthropic", "oauth", "active", 1, true, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), &ten},
					{int64(2), "a2", "anthropic", "oauth", "active", 10, true, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), &zero},
					{int64(3), "a3", "anthropic", "oauth", "active", 20, true, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), (*int)(nil)},
				},
			}, nil
		},
	}
	repoStd := &PostgresFeatureRepo{queryer: qStd}
	rows, err := repoStd.QueryAllActiveAccounts(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("standard QueryAllActiveAccounts failed: len=%d err=%v", len(rows), err)
	}
	if !rows[0].ConcurrencyKnown || rows[0].Concurrency != 10 {
		t.Fatalf("row 0 expected known=true conc=10, got %+v", rows[0])
	}
	if !rows[1].ConcurrencyKnown || rows[1].Concurrency != 0 {
		t.Fatalf("row 1 expected known=true conc=0, got %+v", rows[1])
	}
	if rows[2].ConcurrencyKnown || rows[2].Concurrency != 0 {
		t.Fatalf("row 2 expected known=false conc=0, got %+v", rows[2])
	}

	// 2. PG 42703 on concurrency -> flips noConcurrencyCol and retries base 13-col query transparently
	qLegacy := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "concurrency") {
				return nil, &pgconn.PgError{Code: "42703", Message: "column concurrency does not exist"}
			}
			return &fakePGRows{
				data: [][]any{
					{int64(11), "legacy-1", "openai", "apikey", "active", 50, true, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil)},
				},
			}, nil
		},
	}
	repoLegacy := &PostgresFeatureRepo{queryer: qLegacy}
	rows, err = repoLegacy.QueryAllActiveAccounts(ctx)
	if err != nil || len(rows) != 1 || rows[0].ConcurrencyKnown || rows[0].Concurrency != 0 {
		t.Fatalf("legacy 42703 fail-open failed: rows=%+v err=%v", rows, err)
	}
	if !repoLegacy.noConcurrencyCol.Load() || len(qLegacy.queries) != 2 {
		t.Fatalf("expected noConcurrencyCol=true and 2 queries on first call, got flag=%v queries=%d", repoLegacy.noConcurrencyCol.Load(), len(qLegacy.queries))
	}
	// Second call goes directly to base 13-col query
	if _, err := repoLegacy.QueryAllActiveAccounts(ctx); err != nil {
		t.Fatalf("legacy second call failed: %v", err)
	}
	if len(qLegacy.queries) != 3 {
		t.Fatalf("expected cached base query (total 3), got %d", len(qLegacy.queries))
	}
}

type countingMetaFeatureRepo struct {
	*mockFeatureRepo
	metaCalls atomic.Int64
	gate      chan struct{}
	entered   chan struct{}
	once      sync.Once
}

func (r *countingMetaFeatureRepo) QueryAccountGroupsMeta(_ context.Context, _ []int64) (*AccountGroupsMetaResult, error) {
	r.metaCalls.Add(1)
	if r.entered != nil {
		r.once.Do(func() { close(r.entered) })
	}
	if r.gate != nil {
		<-r.gate
	}
	return &AccountGroupsMetaResult{
		AccountGroupIDs: map[int64][]int64{1: {21}, 2: {21}},
		GroupsByID: map[int64]GroupMeta{
			21: {ID: 21, Name: "Claude Pro", Platform: "anthropic", RateMultiplier: 1.0, RateKnown: true},
		},
	}, nil
}

func TestOverview_SQLBudgetWarmCacheAndSingleflight(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	entered := make(chan struct{})
	base := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1, Concurrency: 8, ConcurrencyKnown: true},
			{ID: 2, Name: "a2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 10, Concurrency: 4, ConcurrencyKnown: true},
		},
	}
	repo := &countingMetaFeatureRepo{
		mockFeatureRepo: base,
		gate:            gate,
		entered:         entered,
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// 10 concurrent cold requests must coalesce into strictly 1 DB evaluation round via singleflight.
	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := svc.GetOverview(context.Background(), OverviewFilter{})
			if err != nil {
				errs <- err
				return
			}
			if len(resp.Groups) != 1 || resp.Groups[0].DisplayName != "Claude Pro" {
				errs <- fmt.Errorf("unexpected groups: %+v", resp.Groups)
			}
		}()
	}
	<-entered
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	base.mu.Lock()
	coldRounds := base.activeQueryCalls
	base.mu.Unlock()
	if coldRounds != 1 || repo.metaCalls.Load() != 1 {
		t.Fatalf("expected singleflight to coalesce 10 cold requests into 1 DB round, got active=%d meta=%d", coldRounds, repo.metaCalls.Load())
	}

	// Warm cache hit within 10s must execute 0 SQL queries.
	if _, err := svc.GetOverview(context.Background(), OverviewFilter{}); err != nil {
		t.Fatal(err)
	}
	base.mu.Lock()
	warmRounds := base.activeQueryCalls
	base.mu.Unlock()
	if warmRounds != 1 || repo.metaCalls.Load() != 1 {
		t.Fatalf("expected 0 SQL queries on warm cache hit, got active=%d meta=%d", warmRounds, repo.metaCalls.Load())
	}
}

// TestPostgresFeatureRepo_LiveReadOnlySQLVerification executes all 6 strictly read-only
// feature queries against a live Sub2API PostgreSQL database when LIVE_PG_DSN is provided.
func TestPostgresFeatureRepo_LiveReadOnlySQLVerification(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("LIVE_PG_DSN"))
	if dsn == "" {
		t.Skip("set LIVE_PG_DSN to run live PostgreSQL read-only feature SQL verification")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pool, err := telemetry.NewReadOnlyPool(ctx, dsn, 4, 1)
	if err != nil {
		t.Fatalf("NewReadOnlyPool failed: %v", err)
	}
	defer pool.Close()

	// 1. Confirm read-only session & statement_timeout=3s
	var ro, timeout string
	if err := pool.QueryRow(ctx, "SHOW default_transaction_read_only").Scan(&ro); err != nil {
		t.Fatalf("SHOW default_transaction_read_only: %v", err)
	}
	if ro != "on" {
		t.Fatalf("expected default_transaction_read_only=on, got %q", ro)
	}
	if err := pool.QueryRow(ctx, "SHOW statement_timeout").Scan(&timeout); err != nil {
		t.Fatalf("SHOW statement_timeout: %v", err)
	}
	if timeout != "3s" && timeout != "3000ms" {
		t.Fatalf("expected statement_timeout=3s, got %q", timeout)
	}

	// 2. Confirm writes are actively rejected by PostgreSQL
	if _, err := pool.Exec(ctx, "UPDATE accounts SET priority = priority WHERE id = -1"); err == nil {
		t.Fatal("CRITICAL: write succeeded on read-only pool!")
	} else if !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("expected read-only transaction error, got: %v", err)
	}

	baseRepo := telemetry.NewPostgresRepo(pool)
	featRepo := NewPostgresFeatureRepo(baseRepo)

	// 3. QueryAllActiveAccounts (including priority)
	accounts, err := featRepo.QueryAllActiveAccounts(ctx)
	if err != nil {
		t.Fatalf("QueryAllActiveAccounts failed: %v", err)
	}
	ids := make([]int64, 0, len(accounts))
	for _, a := range accounts {
		ids = append(ids, a.ID)
	}
	if len(ids) == 0 {
		// Still execute SQL queries with probe IDs so PostgreSQL parses & plans every column/index
		ids = []int64{1, 2, 3}
	}

	// Also verify telemetry.QueryAccountsRuntime with priority column
	if _, err := baseRepo.QueryAccountsRuntime(ctx, ids); err != nil {
		t.Fatalf("QueryAccountsRuntime failed: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	shortStart := now.Add(-15 * time.Minute)
	medStart := now.Add(-1 * time.Hour)
	longStart := now.Add(-6 * time.Hour)
	lookback := now.Add(-48 * time.Hour)

	// 4. QueryScheduledTestLatencyBatch
	if _, err := featRepo.QueryScheduledTestLatencyBatch(ctx, ids, longStart, now, lookback); err != nil {
		t.Fatalf("QueryScheduledTestLatencyBatch failed: %v", err)
	}

	// 5. QueryUsageMultiWindowBatch
	if _, err := featRepo.QueryUsageMultiWindowBatch(ctx, ids, longStart, medStart, shortStart, now, 15000); err != nil {
		t.Fatalf("QueryUsageMultiWindowBatch failed: %v", err)
	}

	// 6. QueryErrorsMultiWindowBatch (both includeRecovered=true/false and exemptNonUpstream=true/false)
	if _, err := featRepo.QueryErrorsMultiWindowBatch(ctx, ids, longStart, medStart, shortStart, now, true, true); err != nil {
		t.Fatalf("QueryErrorsMultiWindowBatch(includeRecovered=true, exempt=true) failed: %v", err)
	}
	if _, err := featRepo.QueryErrorsMultiWindowBatch(ctx, ids, longStart, medStart, shortStart, now, false, false); err != nil {
		t.Fatalf("QueryErrorsMultiWindowBatch(includeRecovered=false, exempt=false) failed: %v", err)
	}

	// 7. QueryHourlyUsageBatch & QueryHourlyErrorsBatch for today (Asia/Shanghai)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation Asia/Shanghai: %v", err)
	}
	localNow := now.In(loc)
	dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)

	if _, err := featRepo.QueryHourlyUsageBatch(ctx, ids, dayStart, dayEnd); err != nil {
		t.Fatalf("QueryHourlyUsageBatch failed: %v", err)
	}
	if _, err := featRepo.QueryHourlyErrorsBatch(ctx, ids, dayStart, dayEnd, true, true); err != nil {
		t.Fatalf("QueryHourlyErrorsBatch(exempt=true) failed: %v", err)
	}
	if _, err := featRepo.QueryHourlyErrorsBatch(ctx, ids, dayStart, dayEnd, true, false); err != nil {
		t.Fatalf("QueryHourlyErrorsBatch(exempt=false) failed: %v", err)
	}

	// 8. QueryAccountGroupsMeta, QueryAccountGroupsMap & QueryAccountModelStatsBatch (Engine v2 read-only baselines)
	if metaRes, err := featRepo.QueryAccountGroupsMeta(ctx, ids); err != nil {
		t.Fatalf("QueryAccountGroupsMeta failed: %v", err)
	} else {
		t.Logf("QueryAccountGroupsMeta returned %d active groups (fallback=%q)", len(metaRes.GroupsByID), metaRes.SchemaFallback)
	}
	if _, err := featRepo.QueryAccountGroupsMap(ctx, ids); err != nil {
		t.Fatalf("QueryAccountGroupsMap failed: %v", err)
	}
	if _, err := featRepo.QueryAccountModelStatsBatch(ctx, ids, longStart, now); err != nil {
		t.Fatalf("QueryAccountModelStatsBatch(6h) failed: %v", err)
	}
	if _, err := featRepo.QueryAccountModelStatsBatch(ctx, ids, dayStart, dayEnd); err != nil {
		t.Fatalf("QueryAccountModelStatsBatch(daily) failed: %v", err)
	}

	data, err := featRepo.QueryFinOpsWatchdogSnapshot(telemetry.WithPGClass(ctx, telemetry.PGClassOLAP), now, dayStart, 60)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Watchdog level %d, %d rows", data.Level, len(data.Rows))
	t.Logf("Verified all 8 read-only feature SQL queries against live PostgreSQL (%d active accounts)", len(accounts))
}

func makeFakeHourlyUsageRow(accountID int64, hourIdx int, level int32, act, cost string) []any {
	ttft := 500
	tps := 42.5
	base := []any{
		accountID,
		hourIdx,
		int64(10),
		int64(10),
		&ttft,
		&ttft,
		&ttft,
		&ttft,
		&ttft,
		int64(1000),
		int64(10),
		&tps,
		int64(1000),
		int64(25000),
		int64(10),
		int64(1000),
		int64(30000),
		int64(2000),
		int64(500),
		int64(100),
		int64(10),
		int64(2600),
	}
	switch level {
	case finopsSchemaFullStatsCost, finopsSchemaFullMultiplier:
		return append(base, act, cost)
	case finopsSchemaActualOnly:
		return append(base, act)
	default:
		return base
	}
}

func makeFakeConsolidatedRow(kind string, accountID int64, hourIdx int, groupKey int64, modelKey string, level int32, act, cost string) []any {
	ttft := 500
	tps := 42.5
	var (
		ttftSamples int64
		ttftPtr     *int
		tpsSamples  int64
		tpsPtr      *float64
		tpsOut      int64
		tpsDecMs    int64
		e2eSamples  int64
		e2eOut      int64
		e2eDurMs    int64
		ceReqs      int64
		ceIn        int64
	)
	if kind == "hourly" {
		ttftSamples = 10
		ttftPtr = &ttft
		tpsSamples = 10
		tpsPtr = &tps
		tpsOut = 1000
		tpsDecMs = 25000
		e2eSamples = 10
		e2eOut = 1000
		e2eDurMs = 30000
		ceReqs = 10
		ceIn = 2600
	}
	base := []any{
		kind,
		accountID,
		hourIdx,
		groupKey,
		modelKey,
		int64(10),
		ttftSamples,
		ttftPtr,
		ttftPtr,
		ttftPtr,
		ttftPtr,
		ttftPtr,
		int64(1000),
		tpsSamples,
		tpsPtr,
		tpsOut,
		tpsDecMs,
		e2eSamples,
		e2eOut,
		e2eDurMs,
		int64(2000),
		int64(500),
		int64(100),
		ceReqs,
		ceIn,
	}
	switch level {
	case finopsSchemaFullStatsCost, finopsSchemaFullMultiplier:
		return append(base, act, cost)
	case finopsSchemaActualOnly:
		return append(base, act)
	default:
		return base
	}
}

func TestFinOps_42703MonotonicCascadeAndNon42703Isolation(t *testing.T) {
	ctx := context.Background()
	dayStart := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	// 1. Verify Level 0 SQL formula, DST hour_idx clamping, and 25th hour (hour_idx=24 -> 23) retention.
	q0 := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "GROUP BY account_id, hour_idx") {
				if !strings.Contains(sql, "COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)") {
					t.Fatalf("Level 0 hourly SQL missing official upstream cost formula:\n%s", sql)
				}
				if !strings.Contains(sql, "LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT, 0), 23)") {
					t.Fatalf("Level 0 hourly SQL missing DST [0,23] hour_idx clamp:\n%s", sql)
				}
				return &fakePGRows{
					data: [][]any{
						makeFakeHourlyUsageRow(1, 24, finopsSchemaFullStatsCost, "12.500000", "9.000000"), // DST 25th hour
					},
				}, nil
			}
			return &fakePGRows{}, nil
		},
	}
	repo0 := &PostgresFeatureRepo{queryer: q0}
	hourly0, err := repo0.QueryHourlyUsageBatch(ctx, []int64{1}, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("Level 0 QueryHourlyUsageBatch failed: %v", err)
	}
	if len(hourly0[1]) != 1 || hourly0[1][0].HourIdx != 23 || hourly0[1][0].ActualCostDec != "12.500000" {
		t.Fatalf("DST 25th hour must be clamped to hour_idx=23 and retained, got %+v", hourly0[1])
	}

	// 2. Non-42703 errors (57014 statement_timeout, context.Canceled, network error) MUST NOT mutate finopsCostSchemaLevel.
	for _, nonSchemaErr := range []error{
		&pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"},
		context.Canceled,
		errors.New("dial tcp: connection refused"),
	} {
		repoNoDeg := &PostgresFeatureRepo{
			queryer: &fakePGQueryer{fn: func(string, ...any) (pgRows, error) { return nil, nonSchemaErr }},
		}
		if _, _, err := repoNoDeg.QueryDailyUsageAndFinOpsConsistent(ctx, []int64{1}, dayStart, dayEnd); err == nil {
			t.Fatalf("expected error %v to propagate", nonSchemaErr)
		}
		if got := repoNoDeg.finopsCostSchemaLevel.Load(); got != finopsSchemaFullStatsCost {
			t.Fatalf("non-42703 error %v mutated finopsCostSchemaLevel to %d!", nonSchemaErr, got)
		}
	}

	// 3. Strict 0 -> 1 -> 2 cascade on 42703 ("actual_only"), zero redundant probes on second call,
	//    and literal JSON `null` (never 0 or 100) for account_cost / gross_margin / gross_margin_pct / roi_pct!
	qActualOnly := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "account_stats_cost") || strings.Contains(sql, "account_rate_multiplier") {
				return nil, &pgconn.PgError{Code: "42703", Message: "column does not exist"}
			}
			if strings.Contains(sql, "WITH day_usage AS MATERIALIZED") {
				return &fakePGRows{
					data: [][]any{
						makeFakeConsolidatedRow("hourly", 1, 10, 0, "", finopsSchemaActualOnly, "18.250000", ""),
						makeFakeConsolidatedRow("group", 0, 0, 0, "", finopsSchemaActualOnly, "18.250000", ""),
						makeFakeConsolidatedRow("model", 0, 0, 0, "claude-sonnet-4-5", finopsSchemaActualOnly, "18.250000", ""),
						makeFakeConsolidatedRow("pool", 0, 0, 0, "", finopsSchemaActualOnly, "18.250000", ""),
					},
				}, nil
			}
			return &fakePGRows{}, nil
		},
	}
	repoActualOnly := &PostgresFeatureRepo{queryer: qActualOnly}
	hActual, bdActual, err := repoActualOnly.QueryDailyUsageAndFinOpsConsistent(ctx, []int64{1}, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("actual_only cascade failed: %v", err)
	}
	if repoActualOnly.finopsCostSchemaLevel.Load() != finopsSchemaActualOnly || bdActual.Capability != FinOpsCapabilityActualOnly {
		t.Fatalf("expected level=2 actual_only, got level=%d cap=%q", repoActualOnly.finopsCostSchemaLevel.Load(), bdActual.Capability)
	}
	firstCallQueries := len(qActualOnly.queries)
	// Second call must go straight to level 2 with 0 extra 42703 probes (strictly 1 consolidated query!).
	if _, _, err := repoActualOnly.QueryDailyUsageAndFinOpsConsistent(ctx, []int64{1}, dayStart, dayEnd); err != nil {
		t.Fatalf("actual_only second call failed: %v", err)
	}
	if len(qActualOnly.queries)-firstCallQueries != 1 {
		t.Fatalf("expected strictly 1 consolidated query on cached level 2, got %d", len(qActualOnly.queries)-firstCallQueries)
	}

	drActual := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-28",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true}},
		HourlyUsage:          hActual,
		FinOpsBreakdown:      bdActual,
	})
	rawActual, _ := json.Marshal(drActual)
	var actualObj map[string]any
	_ = json.Unmarshal(rawActual, &actualObj)
	psActual := actualObj["pool_summary"].(map[string]any)
	if psActual["actual_cost"] != 18.25 {
		t.Fatalf("actual_only pool actual_cost = %v, want 18.25", psActual["actual_cost"])
	}
	for _, nilKey := range []string{"account_cost", "gross_margin", "gross_margin_pct", "roi_pct"} {
		v, exists := psActual[nilKey]
		if !exists || v != nil {
			t.Fatalf("actual_only pool_summary.%s must be literal JSON null (never 0 or 100), got exists=%v val=%v", nilKey, exists, v)
		}
	}

	// 4. Full 0 -> 1 -> 2 -> 3 cascade on 42703 ("unavailable"): ALL 5 financial fields must be literal JSON null!
	qUnavail := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "actual_cost") {
				return nil, &pgconn.PgError{Code: "42703", Message: "column actual_cost does not exist"}
			}
			if strings.Contains(sql, "WITH day_usage AS MATERIALIZED") {
				return &fakePGRows{
					data: [][]any{
						makeFakeConsolidatedRow("hourly", 1, 10, 0, "", finopsSchemaUnavailable, "", ""),
						makeFakeConsolidatedRow("group", 0, 0, 0, "", finopsSchemaUnavailable, "", ""),
						makeFakeConsolidatedRow("model", 0, 0, 0, "claude-sonnet-4-5", finopsSchemaUnavailable, "", ""),
						makeFakeConsolidatedRow("pool", 0, 0, 0, "", finopsSchemaUnavailable, "", ""),
					},
				}, nil
			}
			return &fakePGRows{}, nil
		},
	}
	repoUnavail := &PostgresFeatureRepo{queryer: qUnavail}
	hUnavail, bdUnavail, err := repoUnavail.QueryDailyUsageAndFinOpsConsistent(ctx, []int64{1}, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("unavailable cascade failed: %v", err)
	}
	if repoUnavail.finopsCostSchemaLevel.Load() != finopsSchemaUnavailable || bdUnavail.Capability != FinOpsCapabilityUnavailable {
		t.Fatalf("expected level=3 unavailable, got level=%d cap=%q", repoUnavail.finopsCostSchemaLevel.Load(), bdUnavail.Capability)
	}
	drUnavail := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-28",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true}},
		HourlyUsage:          hUnavail,
		FinOpsBreakdown:      bdUnavail,
	})
	rawUnavail, _ := json.Marshal(drUnavail)
	var unavailObj map[string]any
	_ = json.Unmarshal(rawUnavail, &unavailObj)
	psUnavail := unavailObj["pool_summary"].(map[string]any)
	for _, nilKey := range []string{"actual_cost", "account_cost", "gross_margin", "gross_margin_pct", "roi_pct"} {
		v, exists := psUnavail[nilKey]
		if !exists || v != nil {
			t.Fatalf("unavailable pool_summary.%s must be literal JSON null, got exists=%v val=%v", nilKey, exists, v)
		}
	}
}

func TestQueryDailyFinOpsBreakdown_SoftDeletedAndUnassignedGroup(t *testing.T) {
	ctx := context.Background()
	dayStart := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	gid0 := int64(0)
	gid12 := int64(12)
	gid77 := int64(77) // soft-deleted in groups table
	gid99 := int64(99) // hard-deleted (absent from groups table)
	mdl := "claude-sonnet-4-5"
	rate12 := "1.2000"
	rate77 := "1.5000"

	q := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "GROUPING SETS") {
				if !strings.Contains(sql, "COALESCE(group_id, 0)") ||
					!strings.Contains(sql, "COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)") {
					t.Fatalf("breakdown SQL missing COALESCE(group_id, 0) or official cost formula:\n%s", sql)
				}
				return &fakePGRows{
					data: [][]any{
						{0, 1, &gid0, (*string)(nil), int64(5), int64(500), int64(100), int64(0), int64(0), "1.250000", "0.950000"},
						{0, 1, &gid12, (*string)(nil), int64(50), int64(5000), int64(1000), int64(200), int64(50), "50.000000", "35.000000"},
						{0, 1, &gid77, (*string)(nil), int64(20), int64(2000), int64(400), int64(0), int64(0), "20.000000", "18.000000"},
						{0, 1, &gid99, (*string)(nil), int64(10), int64(1000), int64(200), int64(0), int64(0), "10.000000", "8.000000"},
						{1, 0, (*int64)(nil), &mdl, int64(85), int64(8500), int64(1700), int64(200), int64(50), "81.250000", "61.950000"},
						{1, 1, (*int64)(nil), (*string)(nil), int64(85), int64(8500), int64(1700), int64(200), int64(50), "81.250000", "61.950000"},
					},
				}, nil
			}
			if strings.Contains(sql, "FROM groups") {
				// CRITICAL LEDGER INVARIANT: FinOps groups lookup MUST NOT filter deleted_at IS NULL or status = 'active'!
				if strings.Contains(sql, "deleted_at IS NULL") || strings.Contains(sql, "status") && strings.Contains(sql, "'active'") && strings.Contains(sql, "= 'active'") {
					t.Fatalf("FinOps groups ledger query MUST NOT filter deleted_at IS NULL or status = 'active':\n%s", sql)
				}
				return &fakePGRows{
					data: [][]any{
						{int64(12), "Claude 企业组", "anthropic", &rate12, false, "active"},
						{int64(77), "旧版停用组", "anthropic", &rate77, true, "disabled"},
						// group 99 intentionally omitted (hard-deleted)
					},
				}, nil
			}
			return &fakePGRows{}, nil
		},
	}

	repo := &PostgresFeatureRepo{queryer: q}
	bd, err := repo.QueryDailyFinOpsBreakdownBatch(ctx, []int64{1, 2}, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("QueryDailyFinOpsBreakdownBatch failed: %v", err)
	}
	if len(bd.Groups) != 4 {
		t.Fatalf("expected 4 groups (0, 12, 77, 99), got %d", len(bd.Groups))
	}

	byID := map[int64]DailyFinOpsGroupRow{}
	for _, g := range bd.Groups {
		byID[g.GroupID] = g
	}
	if !byID[0].IsUnassigned || byID[0].GroupName != "未归属分组" || byID[0].Status != "unassigned" || byID[0].HasRateMultiplier {
		t.Fatalf("unexpected unassigned group 0: %+v", byID[0])
	}
	if byID[12].GroupName != "Claude 企业组" || byID[12].IsDeleted || byID[12].RateMultiplierDec != "1.2000" {
		t.Fatalf("unexpected active group 12: %+v", byID[12])
	}
	if byID[77].GroupName != "旧版停用组" || !byID[77].IsDeleted || byID[77].Status != "deleted" {
		t.Fatalf("unexpected soft-deleted group 77: %+v", byID[77])
	}
	if byID[99].GroupName != "Group #99 (已删除)" || !byID[99].IsDeleted || byID[99].Status != "deleted" || byID[99].HasRateMultiplier {
		t.Fatalf("unexpected hard-deleted group 99: %+v", byID[99])
	}

	// Verify groups table 42P01 degrades ONLY finopsGroupsSchemaLevel (never finopsCostSchemaLevel).
	qNoGroupsTable := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "GROUPING SETS") {
				return &fakePGRows{
					data: [][]any{
						{0, 1, &gid12, (*string)(nil), int64(5), int64(500), int64(100), int64(0), int64(0), "5.000000", "3.000000"},
						{1, 1, (*int64)(nil), (*string)(nil), int64(5), int64(500), int64(100), int64(0), int64(0), "5.000000", "3.000000"},
					},
				}, nil
			}
			return nil, &pgconn.PgError{Code: "42P01", Message: "relation groups does not exist"}
		},
	}
	repoNoGroups := &PostgresFeatureRepo{queryer: qNoGroupsTable}
	bdNoGroups, err := repoNoGroups.QueryDailyFinOpsBreakdownBatch(ctx, []int64{1}, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("groups 42P01 fallback failed: %v", err)
	}
	if repoNoGroups.finopsGroupsSchemaLevel.Load() != finopsGroupsSchemaNone ||
		repoNoGroups.finopsCostSchemaLevel.Load() != finopsSchemaFullStatsCost {
		t.Fatalf("expected groups level=2 and cost level unchanged=0, got groups=%d cost=%d",
			repoNoGroups.finopsGroupsSchemaLevel.Load(), repoNoGroups.finopsCostSchemaLevel.Load())
	}
	if len(bdNoGroups.Groups) != 1 || bdNoGroups.Groups[0].GroupName != "Group #12" {
		t.Fatalf("expected synthesized Group #12 when groups table absent, got %+v", bdNoGroups.Groups)
	}
}

func TestFinOps_Level1TotalXMultiplierFallback(t *testing.T) {
	ctx := context.Background()
	dayStart := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	q := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "account_stats_cost") {
				return nil, &pgconn.PgError{Code: "42703", Message: "column account_stats_cost does not exist"}
			}
			if strings.Contains(sql, "WITH day_usage AS MATERIALIZED") {
				if !strings.Contains(sql, "total_cost * COALESCE(account_rate_multiplier, 1)") {
					t.Fatalf("expected Level 1 consolidated SQL:\n%s", sql)
				}
				return &fakePGRows{
					data: [][]any{
						makeFakeConsolidatedRow("hourly", 1, 10, 0, "", finopsSchemaFullMultiplier, "25.000000", "17.500000"),
						makeFakeConsolidatedRow("group", 0, 0, 0, "", finopsSchemaFullMultiplier, "25.000000", "17.500000"),
						makeFakeConsolidatedRow("model", 0, 0, 0, "claude-sonnet-4-5", finopsSchemaFullMultiplier, "25.000000", "17.500000"),
						makeFakeConsolidatedRow("pool", 0, 0, 0, "", finopsSchemaFullMultiplier, "25.000000", "17.500000"),
					},
				}, nil
			}
			return &fakePGRows{}, nil
		},
	}

	repo := &PostgresFeatureRepo{queryer: q}
	hourly, bd, err := repo.QueryDailyUsageAndFinOpsConsistent(ctx, []int64{1}, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("Level 1 fallback failed: %v", err)
	}
	if repo.finopsCostSchemaLevel.Load() != finopsSchemaFullMultiplier {
		t.Fatalf("expected finopsCostSchemaLevel=%d, got %d", finopsSchemaFullMultiplier, repo.finopsCostSchemaLevel.Load())
	}
	if repo.FinOpsCapability() != FinOpsCapabilityFull || repo.FinOpsCostFormula() != FinOpsCostFormulaTotalXMultiplier {
		t.Fatalf("expected repo cap=full formula=total_x_multiplier, got cap=%q formula=%q", repo.FinOpsCapability(), repo.FinOpsCostFormula())
	}
	if bd.Capability != FinOpsCapabilityFull || bd.CostFormula != FinOpsCostFormulaTotalXMultiplier {
		t.Fatalf("expected breakdown cap=full formula=total_x_multiplier, got cap=%q formula=%q", bd.Capability, bd.CostFormula)
	}
	if len(hourly[1]) != 1 || hourly[1][0].ActualCostDec != "25.000000" || hourly[1][0].AccountCostDec != "17.500000" {
		t.Fatalf("unexpected Level 1 hourly row: %+v", hourly[1])
	}

	// Second call must go straight to Level 1 without re-probing account_stats_cost (strictly 1 consolidated query).
	qCountBefore := len(q.queries)
	if _, _, err := repo.QueryDailyUsageAndFinOpsConsistent(ctx, []int64{1}, dayStart, dayEnd); err != nil {
		t.Fatalf("Level 1 second call failed: %v", err)
	}
	secondQueries := q.queries[qCountBefore:]
	if len(secondQueries) != 1 {
		t.Fatalf("expected strictly 1 consolidated query on cached Level 1, got %d", len(secondQueries))
	}
	for _, sql := range secondQueries {
		if strings.Contains(sql, "account_stats_cost") {
			t.Fatalf("cached Level 1 call must not re-probe account_stats_cost:\n%s", sql)
		}
	}
}

func TestQueryDailyFinOpsBreakdown_Groups0To1MinimalFallback(t *testing.T) {
	ctx := context.Background()
	dayStart := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	gid12 := int64(12)
	mdl := "claude-sonnet-4-5"
	q := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Contains(sql, "GROUPING SETS") {
				return &fakePGRows{
					data: [][]any{
						{0, 1, &gid12, (*string)(nil), int64(10), int64(1000), int64(200), int64(0), int64(0), "15.000000", "10.000000"},
						{1, 0, (*int64)(nil), &mdl, int64(10), int64(1000), int64(200), int64(0), int64(0), "15.000000", "10.000000"},
						{1, 1, (*int64)(nil), (*string)(nil), int64(10), int64(1000), int64(200), int64(0), int64(0), "15.000000", "10.000000"},
					},
				}, nil
			}
			if strings.Contains(sql, "FROM groups") {
				if strings.Contains(sql, "rate_multiplier") {
					return nil, &pgconn.PgError{Code: "42703", Message: "column rate_multiplier does not exist"}
				}
				return &fakePGRows{
					data: [][]any{
						{int64(12), "Legacy Enterprise Group"},
					},
				}, nil
			}
			return &fakePGRows{}, nil
		},
	}

	repo := &PostgresFeatureRepo{queryer: q}
	bd, err := repo.QueryDailyFinOpsBreakdownBatch(ctx, []int64{1}, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("groups 0->1 fallback failed: %v", err)
	}
	if repo.finopsGroupsSchemaLevel.Load() != finopsGroupsSchemaMinimal {
		t.Fatalf("expected finopsGroupsSchemaLevel=%d, got %d", finopsGroupsSchemaMinimal, repo.finopsGroupsSchemaLevel.Load())
	}
	if repo.finopsCostSchemaLevel.Load() != finopsSchemaFullStatsCost {
		t.Fatalf("groups 42703 must not mutate finopsCostSchemaLevel, got %d", repo.finopsCostSchemaLevel.Load())
	}
	if len(bd.Groups) != 1 || bd.Groups[0].GroupName != "Legacy Enterprise Group" || bd.Groups[0].HasRateMultiplier {
		t.Fatalf("expected preserved group_name with HasRateMultiplier=false, got %+v", bd.Groups)
	}

	// Verify BuildDailyReport preserves group_name and emits RateMultiplier == nil.
	dr := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-28",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true}},
		HourlyUsage: map[int64][]HourlyUsageRow{
			1: {{AccountID: 1, HourIdx: 10, SuccessCount: 10, ActualCostDec: "15.000000", AccountCostDec: "10.000000", HasActualCost: true, HasAccountCost: true}},
		},
		FinOpsBreakdown: bd,
	})
	if len(dr.ByGroup) != 1 || dr.ByGroup[0].GroupName != "Legacy Enterprise Group" || dr.ByGroup[0].RateMultiplier != nil {
		t.Fatalf("expected DailyReport ByGroup with preserved name and nil RateMultiplier, got %+v", dr.ByGroup)
	}

	// Second call must NOT re-probe full groups SQL (only 2 queries: breakdown + minimal groups).
	qCountBefore := len(q.queries)
	if _, err := repo.QueryDailyFinOpsBreakdownBatch(ctx, []int64{1}, dayStart, dayEnd); err != nil {
		t.Fatalf("groups minimal second call failed: %v", err)
	}
	secondQueries := q.queries[qCountBefore:]
	if len(secondQueries) != 2 {
		t.Fatalf("expected exactly 2 queries on cached minimal groups level, got %d", len(secondQueries))
	}
	for _, sql := range secondQueries {
		if strings.Contains(sql, "FROM groups") && strings.Contains(sql, "rate_multiplier") {
			t.Fatalf("second call must not re-probe rate_multiplier on groups:\n%s", sql)
		}
	}
}

func TestRepoExt_NoUnboundedNumericRegexCastAndDeletedOrder(t *testing.T) {
	// P0-1: Static guardrail ensuring repo_ext.go never uses bare ^[0-9]+$ before ::BIGINT / ::INT.
	raw, err := os.ReadFile("repo_ext.go")
	if err != nil {
		t.Fatalf("read repo_ext.go: %v", err)
	}
	src := string(raw)
	if strings.Contains(src, "^[0-9]+$") {
		t.Fatalf("repo_ext.go must not contain bare ^[0-9]+$ regex (overflow risk SQLSTATE 22003)")
	}

	// Verify runtime SQL issued by QueryAccountsForWindow enforces:
	// 1. P2-6: soft-deleted accounts ordered by deleted_at DESC, id DESC LIMIT 2000.
	// 2. P0-1: Step 2c upstream_errors probe uses nested CASE WHEN with ^0*[0-9]{1,19}$ and <= 9223372036854775807.
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)

	var seenAccountsSQL, seenUpstreamSQL string
	q := &fakePGQueryer{
		fn: func(sql string, _ ...any) (pgRows, error) {
			switch {
			case strings.Contains(sql, "UNION ALL"):
				seenAccountsSQL = sql
				return &fakePGRows{
					data: [][]any{
						{int64(1), "a1", "anthropic", "oauth", "active", 1, true, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), false},
						{int64(99), "del-recent", "anthropic", "oauth", "disabled", 50, false, (*string)(nil), (*time.Time)(nil), (*time.Time)(nil), (*time.Time)(nil), (*string)(nil), (*time.Time)(nil), true},
					},
				}, nil
			case strings.Contains(sql, "FROM usage_logs u"):
				return &fakePGRows{}, nil
			case strings.Contains(sql, "WHERE o.account_id = d.id"):
				return &fakePGRows{}, nil
			case strings.Contains(sql, "jsonb_array_elements(o.upstream_errors)"):
				seenUpstreamSQL = sql
				return &fakePGRows{data: [][]any{{int64(99)}}}, nil
			default:
				t.Fatalf("unexpected SQL: %s", sql)
				return nil, nil
			}
		},
	}

	repo := &PostgresFeatureRepo{queryer: q}
	rows, err := repo.QueryAccountsForWindow(ctx, start, end)
	if err != nil {
		t.Fatalf("QueryAccountsForWindow failed: %v", err)
	}
	if len(rows) != 2 || rows[1].ID != 99 {
		t.Fatalf("expected active #1 + deleted #99, got %+v", rows)
	}
	if !strings.Contains(seenAccountsSQL, "deleted_at IS NOT NULL ORDER BY deleted_at DESC, id DESC LIMIT 2000") {
		t.Fatalf("P2-6 violated: soft-deleted query must order by deleted_at DESC, id DESC LIMIT 2000:\n%s", seenAccountsSQL)
	}
	if strings.Contains(seenUpstreamSQL, "^[0-9]+$") {
		t.Fatalf("P0-1 violated: upstreamOpsProbeSQL contains bare ^[0-9]+$:\n%s", seenUpstreamSQL)
	}
	for _, want := range []string{
		"^0*[0-9]{1,19}$",
		"COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::NUMERIC <= 9223372036854775807",
		"THEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::BIGINT",
	} {
		if !strings.Contains(seenUpstreamSQL, want) {
			t.Fatalf("P0-1 overflow-proof guard %q missing from upstreamOpsProbeSQL:\n%s", want, seenUpstreamSQL)
		}
	}
}
