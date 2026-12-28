package scoring

import (
	"context"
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

	t.Logf("Verified all 8 read-only feature SQL queries against live PostgreSQL (%d active accounts)", len(accounts))
}
