package scoring

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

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

	// 8. QueryAccountGroupsMap & QueryAccountModelStatsBatch (Engine v2 read-only baselines)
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
