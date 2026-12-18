package telemetry

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestPostgresRepo_LiveReadOnlyAndSQLVerification verifies every SQL query in PostgresRepo
// against a live Sub2API PostgreSQL instance when LIVE_PG_DSN is set.
func TestPostgresRepo_LiveReadOnlyAndSQLVerification(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("LIVE_PG_DSN"))
	if dsn == "" {
		t.Skip("set LIVE_PG_DSN to run live PostgreSQL read-only integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := NewReadOnlyPool(ctx, dsn, 4, 1)
	if err != nil {
		t.Fatalf("NewReadOnlyPool failed: %v", err)
	}
	defer pool.Close()

	// 1. Verify read-only session parameter & statement_timeout=3s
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

	// 2. Verify PostgreSQL actively rejects write attempts on this pool
	if _, err := pool.Exec(ctx, "INSERT INTO settings(key, value) VALUES ('__ro_probe__', '1')"); err == nil {
		t.Fatal("CRITICAL: write succeeded on read-only pool!")
	} else if !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("expected read-only transaction error, got: %v", err)
	}

	// 3. Execute every single read-only query in PostgresRepo against live schema
	repo := NewPostgresRepo(pool)
	if err := repo.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if _, err := repo.IsOpsMonitoringEnabled(ctx); err != nil {
		t.Fatalf("IsOpsMonitoringEnabled: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-1 * time.Hour)
	ids := []int64{1, 2, 3}

	if _, err := repo.QueryAccountsRuntime(ctx, ids); err != nil {
		t.Fatalf("QueryAccountsRuntime: %v", err)
	}
	if _, err := repo.QueryUsageBatch(ctx, ids, start, now); err != nil {
		t.Fatalf("QueryUsageBatch: %v", err)
	}
	if _, err := repo.QueryErrorsBatch(ctx, ids, start, now, true); err != nil {
		t.Fatalf("QueryErrorsBatch(includeRecovered=true): %v", err)
	}
	if _, err := repo.QueryErrorsBatch(ctx, ids, start, now, false); err != nil {
		t.Fatalf("QueryErrorsBatch(includeRecovered=false): %v", err)
	}
	if _, err := repo.QueryTimeseriesUsage(ctx, 1, start, now, 300); err != nil {
		t.Fatalf("QueryTimeseriesUsage: %v", err)
	}
	if _, err := repo.QueryTimeseriesErrors(ctx, 1, start, now, 300, true); err != nil {
		t.Fatalf("QueryTimeseriesErrors: %v", err)
	}
	if _, err := repo.QueryErrorBreakdown(ctx, 1, start, now, true); err != nil {
		t.Fatalf("QueryErrorBreakdown: %v", err)
	}
	if _, err := repo.QueryModelUsage(ctx, 1, start, now); err != nil {
		t.Fatalf("QueryModelUsage: %v", err)
	}
	if _, err := repo.QueryModelErrors(ctx, 1, start, now, true); err != nil {
		t.Fatalf("QueryModelErrors: %v", err)
	}
	if _, err := repo.QueryRecentErrors(ctx, 1, start, now, true, 20); err != nil {
		t.Fatalf("QueryRecentErrors: %v", err)
	}
}
