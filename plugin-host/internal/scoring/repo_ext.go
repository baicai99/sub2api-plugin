package scoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"sub2api-plugin-host/internal/telemetry"
)

// Compile-time assertion that PostgresFeatureRepo satisfies FeatureRepository.
var _ FeatureRepository = (*PostgresFeatureRepo)(nil)

const (
	// cacheTotalInputTokensExprSQL computes total non-negative input tokens eligible for prompt caching.
	cacheTotalInputTokensExprSQL = `GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)`

	// Large, <10% hit inputs are candidate cold starts, not automatically exempt.
	largeColdSQL         = `((` + cacheTotalInputTokensExprSQL + `) >= 65536 AND 10 * GREATEST(COALESCE(cache_read_tokens,0),0)::bigint < (` + cacheTotalInputTokensExprSQL + `))`
	cacheEligiblePredSQL = `((` + cacheTotalInputTokensExprSQL + `) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0)`
)

// pgRows is a minimal row iterator abstraction implemented by pgx.Rows and unit-test fakes.
type pgRows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close()
}

// pgQueryer is a minimal read-only query abstraction for unit-testing PG SQLSTATE fail-open paths.
type pgQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgRows, error)
}

type pgxPoolQueryer struct {
	pool *pgxpool.Pool
}

func (q pgxPoolQueryer) Query(ctx context.Context, sql string, args ...any) (pgRows, error) {
	return q.pool.Query(ctx, sql, args...)
}

func pgErrorCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr != nil {
		return pgErr.Code
	}
	return ""
}

const (
	// FinOps usage_logs cost schema probe levels (strictly monotonic CAS on PG 42703 only).
	finopsSchemaFullStatsCost  int32 = 0 // actual_cost + COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)
	finopsSchemaFullMultiplier int32 = 1 // actual_cost + total_cost * COALESCE(account_rate_multiplier, 1)
	finopsSchemaActualOnly     int32 = 2 // actual_cost only
	finopsSchemaUnavailable    int32 = 3 // no cost columns at all

	// FinOps historical groups ledger schema probe levels (strictly monotonic CAS on PG 42703 / 42P01).
	finopsGroupsSchemaFull    int32 = 0 // SELECT id, name, platform, rate_multiplier::TEXT, (deleted_at IS NOT NULL), status FROM groups
	finopsGroupsSchemaMinimal int32 = 1 // SELECT id, name FROM groups
	finopsGroupsSchemaNone    int32 = 2 // skip groups table, synthesize "Group #<id>"
)

type pgBulkheadQueryer struct {
	bh *telemetry.PGBulkhead
}

func (q pgBulkheadQueryer) Query(ctx context.Context, sql string, args ...any) (pgRows, error) {
	return q.bh.Query(ctx, sql, args...)
}

func advanceAtomicLevel(dst *atomic.Int32, target int32) (prev int32, changed bool) {
	for {
		cur := dst.Load()
		if cur >= target {
			return cur, false
		}
		if dst.CompareAndSwap(cur, target) {
			return cur, true
		}
	}
}

func finopsCapabilityFromLevel(level int32) string {
	switch {
	case level <= finopsSchemaFullMultiplier:
		return FinOpsCapabilityFull
	case level == finopsSchemaActualOnly:
		return FinOpsCapabilityActualOnly
	default:
		return FinOpsCapabilityUnavailable
	}
}

func finopsCostFormulaFromLevel(level int32) string {
	switch level {
	case finopsSchemaFullStatsCost:
		return FinOpsCostFormulaStatsOrTotalXMultiplier
	case finopsSchemaFullMultiplier:
		return FinOpsCostFormulaTotalXMultiplier
	case finopsSchemaActualOnly:
		return FinOpsCostFormulaActualOnly
	default:
		return FinOpsCostFormulaUnavailable
	}
}

// PostgresFeatureRepo executes strictly read-only feature extraction SQL queries
// against Sub2API's PostgreSQL database via the shared read-only pgxpool.
type PostgresFeatureRepo struct {
	*telemetry.PostgresRepo
	pool                    *pgxpool.Pool
	queryer                 pgQueryer    // optional test override
	groupsMetaSchemaLevel   atomic.Int32 // 0=full, 1=minimal_groups, 2=account_groups_only
	finopsCostSchemaLevel   atomic.Int32 // 0=full(stats_cost), 1=full(multiplier), 2=actual_only, 3=unavailable
	finopsGroupsSchemaLevel atomic.Int32 // 0=full, 1=minimal, 2=none
	noConcurrencyCol        atomic.Bool  // true after PG 42703 on accounts.concurrency
}

// FinOpsCapability returns the current detected usage_logs FinOps capability ("full" | "actual_only" | "unavailable").
func (r *PostgresFeatureRepo) FinOpsCapability() string {
	if r == nil {
		return FinOpsCapabilityUnavailable
	}
	return finopsCapabilityFromLevel(r.finopsCostSchemaLevel.Load())
}

// FinOpsCostFormula returns the current expected usage_logs FinOps cost formula for the detected schema level.
func (r *PostgresFeatureRepo) FinOpsCostFormula() string {
	if r == nil {
		return FinOpsCostFormulaUnavailable
	}
	return finopsCostFormulaFromLevel(r.finopsCostSchemaLevel.Load())
}

// NewPostgresFeatureRepo wraps an existing read-only telemetry.PostgresRepo.
func NewPostgresFeatureRepo(base *telemetry.PostgresRepo) *PostgresFeatureRepo {
	var pool *pgxpool.Pool
	if base != nil {
		pool = base.Pool()
	}
	return &PostgresFeatureRepo{
		PostgresRepo: base,
		pool:         pool,
	}
}

func (r *PostgresFeatureRepo) activeQueryer() pgQueryer {
	if r == nil {
		return nil
	}
	if r.queryer != nil {
		return r.queryer
	}
	if r.PostgresRepo != nil {
		if bh := r.PostgresRepo.Bulkhead(); bh != nil {
			return pgBulkheadQueryer{bh: bh}
		}
	}
	if r.pool != nil {
		return pgxPoolQueryer{pool: r.pool}
	}
	return nil
}

// QueryAllActiveAccounts lists all non-deleted accounts ordered by priority ASC, id ASC.
// Bounded by LIMIT 2000 for strict memory & statement_timeout safety.
// Fails open automatically on PG 42703 if accounts.concurrency does not exist on older schemas.
func (r *PostgresFeatureRepo) QueryAllActiveAccounts(ctx context.Context) ([]telemetry.AccountRuntimeRow, error) {
	q := r.activeQueryer()
	if q == nil {
		return nil, nil
	}

	if !r.noConcurrencyCol.Load() {
		rows, err := r.queryAllActiveAccountsWithConcurrency(ctx, q)
		if err == nil {
			return rows, nil
		}
		if pgErrorCode(err) != "42703" {
			return nil, err
		}
		r.noConcurrencyCol.Store(true)
		slog.Info("accounts.concurrency column missing; failing open to base accounts query", "pg_code", "42703")
	}

	return r.queryAllActiveAccountsBase(ctx, q)
}

func (r *PostgresFeatureRepo) queryAllActiveAccountsWithConcurrency(ctx context.Context, q pgQueryer) ([]telemetry.AccountRuntimeRow, error) {
	const sqlText = `
SELECT
  id,
  name,
  platform,
  type,
  status,
  COALESCE(priority, 50) AS priority,
  schedulable,
  error_message,
  rate_limit_reset_at,
  overload_until,
  temp_unschedulable_until,
  temp_unschedulable_reason,
  last_used_at,
  concurrency
FROM accounts
WHERE deleted_at IS NULL
ORDER BY COALESCE(priority, 50) ASC, id ASC
LIMIT 2000`

	rows, err := q.Query(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]telemetry.AccountRuntimeRow, 0, 64)
	for rows.Next() {
		var (
			row  telemetry.AccountRuntimeRow
			conc *int
		)
		if err := rows.Scan(
			&row.ID,
			&row.Name,
			&row.Platform,
			&row.Type,
			&row.Status,
			&row.Priority,
			&row.Schedulable,
			&row.ErrorMessage,
			&row.RateLimitResetAt,
			&row.OverloadUntil,
			&row.TempUnschedulableUntil,
			&row.TempUnschedulableReason,
			&row.LastUsedAt,
			&conc,
		); err != nil {
			return nil, err
		}
		if conc != nil {
			row.Concurrency = *conc
			row.ConcurrencyKnown = true
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *PostgresFeatureRepo) queryAllActiveAccountsBase(ctx context.Context, q pgQueryer) ([]telemetry.AccountRuntimeRow, error) {
	const sqlText = `
SELECT
  id,
  name,
  platform,
  type,
  status,
  COALESCE(priority, 50) AS priority,
  schedulable,
  error_message,
  rate_limit_reset_at,
  overload_until,
  temp_unschedulable_until,
  temp_unschedulable_reason,
  last_used_at
FROM accounts
WHERE deleted_at IS NULL
ORDER BY COALESCE(priority, 50) ASC, id ASC
LIMIT 2000`

	rows, err := q.Query(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]telemetry.AccountRuntimeRow, 0, 64)
	for rows.Next() {
		var row telemetry.AccountRuntimeRow
		if err := rows.Scan(
			&row.ID,
			&row.Name,
			&row.Platform,
			&row.Type,
			&row.Status,
			&row.Priority,
			&row.Schedulable,
			&row.ErrorMessage,
			&row.RateLimitResetAt,
			&row.OverloadUntil,
			&row.TempUnschedulableUntil,
			&row.TempUnschedulableReason,
			&row.LastUsedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// QueryAccountsForWindow returns all non-deleted accounts PLUS any soft-deleted accounts
// that recorded usage_logs or non-noise ops_error_logs (including multi-hop upstream_errors)
// within [start, end).
// Two-step fast path:
//  1. Lightweight scan of accounts table only; when zero soft-deleted accounts exist,
//     returns immediately with 0 usage_logs / ops_error_logs scans.
//  2. Targeted probes for soft-deleted IDs only: (a) usage_logs semi-join (guarantees FinOps accuracy),
//     (b) direct ops_error_logs.account_id semi-join, (c) pushed-down upstream_errors probe
//     (only step c fails open on PG 57014 / deadline timeout, preserving active + a + b).
func (r *PostgresFeatureRepo) QueryAccountsForWindow(
	ctx context.Context,
	start, end time.Time,
) ([]telemetry.AccountRuntimeRow, error) {
	q := r.activeQueryer()
	if q == nil || !end.After(start) {
		return nil, nil
	}

	const accountsSQL = `
SELECT
  a.id,
  a.name,
  a.platform,
  a.type,
  a.status,
  COALESCE(a.priority, 50) AS priority,
  a.schedulable,
  a.error_message,
  a.rate_limit_reset_at,
  a.overload_until,
  a.temp_unschedulable_until,
  a.temp_unschedulable_reason,
  a.last_used_at,
  (a.deleted_at IS NOT NULL) AS is_deleted
FROM (
  (SELECT * FROM accounts WHERE deleted_at IS NULL ORDER BY COALESCE(priority, 50) ASC, id ASC LIMIT 2000)
  UNION ALL
  (SELECT * FROM accounts WHERE deleted_at IS NOT NULL ORDER BY deleted_at DESC, id DESC LIMIT 2000)
) a
ORDER BY (a.deleted_at IS NOT NULL) ASC, COALESCE(a.priority, 50) ASC, a.id ASC`

	rows, err := q.Query(ctx, accountsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	active := make([]telemetry.AccountRuntimeRow, 0, 64)
	deleted := make([]telemetry.AccountRuntimeRow, 0, 16)
	deletedIDs := make([]int64, 0, 16)
	for rows.Next() {
		var row telemetry.AccountRuntimeRow
		if scanErr := rows.Scan(
			&row.ID,
			&row.Name,
			&row.Platform,
			&row.Type,
			&row.Status,
			&row.Priority,
			&row.Schedulable,
			&row.ErrorMessage,
			&row.RateLimitResetAt,
			&row.OverloadUntil,
			&row.TempUnschedulableUntil,
			&row.TempUnschedulableReason,
			&row.LastUsedAt,
			&row.IsDeleted,
		); scanErr != nil {
			return nil, scanErr
		}
		if row.IsDeleted {
			deleted = append(deleted, row)
			deletedIDs = append(deletedIDs, row.ID)
		} else {
			active = append(active, row)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Fast path: zero soft-deleted accounts -> skip usage_logs & ops_error_logs completely.
	if len(deletedIDs) == 0 {
		return active, nil
	}

	keepDeleted := make(map[int64]bool, len(deletedIDs))
	collectIDs := func(r pgRows) error {
		defer r.Close()
		for r.Next() {
			var id int64
			if sErr := r.Scan(&id); sErr != nil {
				return sErr
			}
			keepDeleted[id] = true
		}
		return r.Err()
	}

	// Step 2a: targeted usage_logs semi-join (strictly guarantees FinOps reconciliation completeness).
	const usageProbeSQL = `
SELECT d.id
FROM unnest($1::BIGINT[]) AS d(id)
WHERE EXISTS (
  SELECT 1 FROM usage_logs u
  WHERE u.account_id = d.id
    AND u.created_at >= $2 AND u.created_at < $3
)`
	uRows, err := q.Query(ctx, usageProbeSQL, deletedIDs, start, end)
	if err != nil {
		return nil, err
	}
	if err := collectIDs(uRows); err != nil {
		return nil, err
	}

	remaining := filterUnmatchedIDs(deletedIDs, keepDeleted)
	if len(remaining) > 0 {
		// Step 2b: direct ops_error_logs.account_id semi-join.
		const directOpsProbeSQL = `
SELECT d.id
FROM unnest($1::BIGINT[]) AS d(id)
WHERE EXISTS (
  SELECT 1 FROM ops_error_logs o
  WHERE o.account_id = d.id
    AND o.created_at >= $2 AND o.created_at < $3
    AND COALESCE(o.status_code, 0) >= 400
    AND COALESCE(o.is_count_tokens, false) = false
    AND NOT (COALESCE(o.is_business_limited, false) = true AND COALESCE(o.error_owner, '') = 'client')
    AND (o.upstream_errors IS NULL OR jsonb_typeof(o.upstream_errors) <> 'array' OR jsonb_array_length(o.upstream_errors) = 0)
)`
		dRows, dErr := q.Query(ctx, directOpsProbeSQL, remaining, start, end)
		if dErr != nil {
			return nil, dErr
		}
		if err := collectIDs(dRows); err != nil {
			return nil, err
		}
	}

	remaining = filterUnmatchedIDs(deletedIDs, keepDeleted)
	if len(remaining) > 0 {
		// Step 2c: pushed-down upstream_errors probe (only this step fails open on 57014 / deadline).
		// Overflow-proof nested CASE WHEN prevents PostgreSQL SQLSTATE 22003 on >19-digit or >INT64_MAX JSONB strings.
		const safeAccountIDExpr = `CASE
  WHEN (ev->>'account_id') ~ '^0*[0-9]{1,19}$' THEN
    CASE
      WHEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::NUMERIC <= 9223372036854775807
      THEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::BIGINT
      ELSE NULL
    END
  ELSE NULL
END`
		const upstreamOpsProbeSQL = `
SELECT DISTINCT (` + safeAccountIDExpr + `) AS account_id
FROM ops_error_logs o
CROSS JOIN LATERAL jsonb_array_elements(o.upstream_errors) AS ev
WHERE o.created_at >= $2 AND o.created_at < $3
  AND o.upstream_errors IS NOT NULL
  AND jsonb_typeof(o.upstream_errors) = 'array'
  AND jsonb_array_length(o.upstream_errors) > 0
  AND COALESCE(o.is_count_tokens, false) = false
  AND NOT (COALESCE(o.is_business_limited, false) = true AND COALESCE(o.error_owner, '') = 'client')
  AND (ev->>'account_id') ~ '^0*[0-9]{1,19}$'
  AND (` + safeAccountIDExpr + `) = ANY($1)`
		upRows, upErr := q.Query(ctx, upstreamOpsProbeSQL, remaining, start, end)
		if upErr != nil {
			if pgErrorCode(upErr) == "57014" || errors.Is(upErr, context.DeadlineExceeded) {
				slog.Warn("window deleted-account upstream_errors probe timed out; failing open with usage + direct ops matches",
					"remaining_deleted", len(remaining),
					"error", upErr,
				)
			} else {
				return nil, upErr
			}
		} else if err := collectIDs(upRows); err != nil {
			if pgErrorCode(err) == "57014" || errors.Is(err, context.DeadlineExceeded) {
				slog.Warn("window deleted-account upstream_errors probe scan timed out; failing open", "error", err)
			} else {
				return nil, err
			}
		}
	}

	out := make([]telemetry.AccountRuntimeRow, 0, len(active)+len(keepDeleted))
	out = append(out, active...)
	for _, dRow := range deleted {
		if keepDeleted[dRow.ID] {
			if len(out) >= 2000 {
				break
			}
			out = append(out, dRow)
		}
	}
	return out, nil
}

func filterUnmatchedIDs(ids []int64, matched map[int64]bool) []int64 {
	var rem []int64
	for _, id := range ids {
		if !matched[id] {
			rem = append(rem, id)
		}
	}
	return rem
}

// QueryScheduledTestLatencyBatch joins scheduled_test_plans (idx_stp_account_id) and
// scheduled_test_results (idx_str_plan_created) to fetch per-account latest latency,
// recent samples (up to 3), and window aggregates. Accounts without plans/results are omitted.
//
// Parameters:
//   - windowStart, windowEnd: statistical aggregation window [windowStart, windowEnd)
//   - latestLookback: lower bound for latest/recent sample lookup (e.g. now-7d or dayStart)
func (r *PostgresFeatureRepo) QueryScheduledTestLatencyBatch(
	ctx context.Context,
	accountIDs []int64,
	windowStart, windowEnd, latestLookback time.Time,
) (map[int64]ScheduledTestAggRow, error) {
	return r.QueryScheduledTestLatencyBatchWithWatermarks(ctx, accountIDs, windowStart, windowEnd, latestLookback, nil)
}

func (r *PostgresFeatureRepo) QueryScheduledTestLatencyBatchWithWatermarks(
	ctx context.Context,
	accountIDs []int64,
	windowStart, windowEnd, latestLookback time.Time,
	wm map[int64]time.Time,
) (map[int64]ScheduledTestAggRow, error) {
	out := make(map[int64]ScheduledTestAggRow, len(accountIDs))
	qer := r.activeQueryer()
	if len(accountIDs) == 0 || qer == nil {
		return out, nil
	}
	if latestLookback.After(windowStart) {
		latestLookback = windowStart
	}

	args := []any{accountIDs, windowStart, windowEnd, latestLookback}
	var cte, join, exclude, fraction string
	if len(wm) > 0 {
		ids, ts := marshalWatermarks(wm)
		args = append(args, ids, ts)
		fraction = ".US" // preserve subsecond samples at the inclusive reset boundary
		cte = `auth_wm AS (
 SELECT * FROM UNNEST($5::BIGINT[], $6::TIMESTAMPTZ[]) AS wm(id,reset_at)
),
`
		join = `LEFT JOIN auth_wm wm ON wm.id=ap.account_id
  `
		exclude = `
    AND NOT (COALESCE(r.status,'') <> 'success' AND wm.reset_at IS NOT NULL AND r.created_at < wm.reset_at
      AND NOT (lower(COALESCE(r.error_message,'')) ~ '` + telemetry.BalanceInsufficientSQLPattern + `')
      AND lower(COALESCE(r.status,'') || ' ' || COALESCE(r.error_message,'')) ~ '` + authProbeErrorSQLPattern + `')`
	}
	q := `
WITH ` + cte + `account_plans AS (
  SELECT
    p.id AS plan_id,
    p.account_id,
    p.enabled
  FROM scheduled_test_plans p
  WHERE p.account_id = ANY($1)
),
plan_summary AS (
  SELECT
    account_id,
    COUNT(*) AS plan_count,
    BOOL_OR(enabled) AS has_enabled_plan
  FROM account_plans
  GROUP BY account_id
),
recent_ranked AS (
  SELECT
    ap.account_id,
    r.latency_ms,
    COALESCE(r.status, '') AS status,
    COALESCE(r.error_message, '') AS error_message,
    r.created_at,
    ROW_NUMBER() OVER (PARTITION BY ap.account_id ORDER BY r.created_at DESC) AS rn
  FROM account_plans ap
  JOIN scheduled_test_results r ON r.plan_id = ap.plan_id
  ` + join + `WHERE r.created_at >= $4 AND r.created_at < $3` + exclude + `
    AND NOT (r.status <> 'success' AND lower(COALESCE(r.error_message, '')) ~ '` + telemetry.BalanceInsufficientSQLPattern + `')
),
latest_res AS (
  SELECT
    account_id,
    latency_ms AS latest_latency_ms,
    status AS latest_status,
    error_message AS latest_error_message,
    created_at AS latest_created_at
  FROM recent_ranked
  WHERE rn = 1
),
recent_top3 AS (
  SELECT
    account_id,
    jsonb_agg(
      jsonb_build_object(
        'latency_ms', COALESCE(latency_ms, 0),
        'status', status,
        'error_message', error_message,
        'created_at', to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS` + fraction + `"Z"')
      )
      ORDER BY created_at DESC
    ) AS recent_samples
  FROM recent_ranked
  WHERE rn <= 3
  GROUP BY account_id
),
window_stats AS (
  SELECT
    ap.account_id,
    COUNT(*) AS window_total_count,
    COUNT(*) FILTER (WHERE r.status = 'success') AS window_success_count,
    COUNT(*) FILTER (WHERE r.status <> 'success') AS window_fail_count,
    COUNT(*) FILTER (WHERE r.status <> 'success' AND lower(COALESCE(r.error_message, '')) ~ '` + telemetry.BalanceInsufficientSQLPattern + `') AS window_balance_fail_count,
    ROUND((AVG(r.latency_ms) FILTER (WHERE r.status = 'success' AND r.latency_ms IS NOT NULL AND r.latency_ms > 0))::numeric)::BIGINT AS avg_latency_ms,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY r.latency_ms) FILTER (WHERE r.status = 'success' AND r.latency_ms IS NOT NULL AND r.latency_ms > 0))::numeric)::BIGINT AS p50_latency_ms,
    ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY r.latency_ms) FILTER (WHERE r.status = 'success' AND r.latency_ms IS NOT NULL AND r.latency_ms > 0))::numeric)::BIGINT AS p95_latency_ms
  FROM account_plans ap
  JOIN scheduled_test_results r ON r.plan_id = ap.plan_id
  ` + join + `WHERE r.created_at >= $2 AND r.created_at < $3` + exclude + `
  GROUP BY ap.account_id
),
latest_success AS (
  SELECT
    ap.account_id,
    MAX(r.created_at) AS latest_success_at
  FROM account_plans ap
  JOIN scheduled_test_results r ON r.plan_id = ap.plan_id
  WHERE r.created_at >= $4 AND r.created_at < $3
    AND r.status = 'success'
  GROUP BY ap.account_id
),
balance_fails AS (
  SELECT
    ap.account_id,
    COUNT(*) AS recent_balance_fail_count,
    MAX(r.created_at) AS latest_balance_fail_at
  FROM account_plans ap
  JOIN scheduled_test_results r ON r.plan_id = ap.plan_id
  LEFT JOIN latest_success ls ON ls.account_id = ap.account_id
  WHERE r.created_at >= $2 AND r.created_at < $3
    AND r.status <> 'success'
    AND lower(COALESCE(r.error_message, '')) ~ '` + telemetry.BalanceInsufficientSQLPattern + `'
    AND (ls.latest_success_at IS NULL OR r.created_at > ls.latest_success_at)
  GROUP BY ap.account_id
)
SELECT
  ps.account_id,
  ps.plan_count,
  ps.has_enabled_plan,
  lr.latest_latency_ms,
  COALESCE(lr.latest_status, ''),
  COALESCE(lr.latest_error_message, ''),
  lr.latest_created_at,
  COALESCE(ws.window_total_count, 0),
  COALESCE(ws.window_success_count, 0),
  COALESCE(ws.window_fail_count, 0),
  COALESCE(ws.window_balance_fail_count, 0),
  ws.avg_latency_ms,
  ws.p50_latency_ms,
  ws.p95_latency_ms,
  rt.recent_samples,
  COALESCE(bf.recent_balance_fail_count, 0),
  bf.latest_balance_fail_at
FROM plan_summary ps
LEFT JOIN latest_res lr ON lr.account_id = ps.account_id
LEFT JOIN window_stats ws ON ws.account_id = ps.account_id
LEFT JOIN recent_top3 rt ON rt.account_id = ps.account_id
LEFT JOIN balance_fails bf ON bf.account_id = ps.account_id`

	rows, err := qer.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			row        ScheduledTestAggRow
			recentJSON []byte
		)
		if err := rows.Scan(
			&row.AccountID,
			&row.PlanCount,
			&row.HasEnabledPlan,
			&row.LatestLatencyMs,
			&row.LatestStatus,
			&row.LatestErrorMessage,
			&row.LatestCreatedAt,
			&row.WindowTotalCount,
			&row.WindowSuccessCount,
			&row.WindowFailCount,
			&row.WindowBalanceFailCount,
			&row.AvgLatencyMs,
			&row.P50LatencyMs,
			&row.P95LatencyMs,
			&recentJSON,
			&row.RecentBalanceFailCount,
			&row.LatestBalanceFailAt,
		); err != nil {
			return nil, err
		}
		if len(recentJSON) > 0 {
			var samples []ScheduledTestSample
			if unmarshalErr := json.Unmarshal(recentJSON, &samples); unmarshalErr == nil {
				row.RecentSamples = samples
			}
		}
		out[row.AccountID] = row
	}
	return out, rows.Err()
}

// QueryUsageMultiWindowBatch extracts short/medium/long usage_logs aggregates in ONE single
// index scan over usage_logs (account_id, created_at).
func (r *PostgresFeatureRepo) QueryUsageMultiWindowBatch(
	ctx context.Context,
	accountIDs []int64,
	longStart, medStart, shortStart, end time.Time,
	ttftSlowThresholdMs int,
) (map[int64]MultiWindowUsageRow, error) {
	return r.QueryUsageMultiWindowBatchWithWatermarks(ctx, accountIDs, longStart, medStart, shortStart, end, ttftSlowThresholdMs, nil)
}

func (r *PostgresFeatureRepo) QueryUsageMultiWindowBatchWithWatermarks(
	ctx context.Context,
	accountIDs []int64,
	longStart, medStart, shortStart, end time.Time,
	ttftSlowThresholdMs int,
	wm map[int64]time.Time,
) (map[int64]MultiWindowUsageRow, error) {
	out, _, err := r.QueryUsageMultiWindowBatchDualThresholds(ctx, accountIDs, longStart, medStart, shortStart, end, ttftSlowThresholdMs, nil, nil, wm)
	return out, err
}
func (r *PostgresFeatureRepo) QueryUsageMultiWindowBatchDualThresholds(ctx context.Context, accountIDs []int64, longStart, medStart, shortStart, end time.Time, ttftSlowThresholdMs int, base, cand map[int64]int, wm map[int64]time.Time) (map[int64]MultiWindowUsageRow, map[int64]MultiWindowUsageRow, error) {
	var alt map[int64]MultiWindowUsageRow
	if cand != nil {
		alt = make(map[int64]MultiWindowUsageRow, len(accountIDs))
	}
	out := make(map[int64]MultiWindowUsageRow, len(accountIDs))
	qer := r.activeQueryer()
	if len(accountIDs) == 0 || qer == nil {
		return out, alt, nil
	}
	if ttftSlowThresholdMs <= 0 {
		ttftSlowThresholdMs = 15000
	}

	args := []any{accountIDs, longStart, end, medStart, shortStart, ttftSlowThresholdMs}
	var join, fresh, extra string
	if base != nil || cand != nil {
		ids := make([]int64, 0, len(accountIDs))
		ts := make([]*time.Time, 0, len(accountIDs))
		bs, cs := []int{}, []int{}
		seen := map[int64]bool{}
		for _, id := range accountIDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
			var reset *time.Time
			if t, ok := wm[id]; ok {
				reset = &t
			}
			ts = append(ts, reset)
			b, c := base[id], cand[id]
			if b <= 0 {
				b = ttftSlowThresholdMs
			}
			if c <= 0 {
				c = ttftSlowThresholdMs
			}
			bs = append(bs, b)
			cs = append(cs, c)
		}
		args = append(args, ids, ts, bs, cs)
		join = ` u LEFT JOIN UNNEST($7::BIGINT[], $8::TIMESTAMPTZ[], $9::INT[], $10::INT[]) AS cfg(id,reset_at,base_ms,cand_ms) ON cfg.id=u.account_id`
		fresh = `(cfg.reset_at IS NULL OR u.created_at >= cfg.reset_at) AND `
		if cand != nil {
			args = append(args, ttftSlowThresholdMs)
			extra = `,
  COUNT(*) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= COALESCE(cfg.cand_ms, $11)) AS cand_s_ttft_slow_n,
  COALESCE(ROUND(EXTRACT(EPOCH FROM (
    MAX(created_at) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= COALESCE(cfg.cand_ms, $11))
    - MIN(created_at) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= COALESCE(cfg.cand_ms, $11))
  )))::BIGINT, 0) AS cand_s_ttft_slow_span_s,
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= COALESCE(cfg.cand_ms, $11)) AS cand_b_ttft_slow_n`
		}
	} else if len(wm) > 0 {
		ids, ts := marshalWatermarks(wm)
		args = append(args, ids, ts)
		join = ` u
LEFT JOIN UNNEST($7::BIGINT[], $8::TIMESTAMPTZ[]) AS wm(id,reset_at) ON wm.id=u.account_id`
		fresh = `(wm.reset_at IS NULL OR u.created_at >= wm.reset_at) AND `
	}
	q := `
SELECT
  account_id,
  -- Short window
  COUNT(*) FILTER (WHERE created_at >= $5) AS s_success,
  COUNT(*) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0) AS s_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS s_ttft_avg,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS s_ttft_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS s_ttft_p95,
  COUNT(*) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= $6) AS s_ttft_slow_n,
  COALESCE(ROUND(EXTRACT(EPOCH FROM (
    MAX(created_at) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= $6)
    - MIN(created_at) FILTER (WHERE created_at >= $5 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= $6)
  )))::BIGINT, 0) AS s_ttft_slow_span_s,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE created_at >= $5 AND duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS s_dur_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE created_at >= $5 AND duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS s_dur_p95,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)) FILTER (WHERE created_at >= $5), 0)::BIGINT AS s_out_tok,
  COUNT(*) FILTER (WHERE created_at >= $5 AND ` + telemetry.TPSDecodeValidSQL + `) AS s_tps_n,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE created_at >= $5 AND ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS s_tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE created_at >= $5 AND ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS s_tps_out,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE created_at >= $5 AND ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS s_tps_ms,
  COUNT(*) FILTER (WHERE created_at >= $5 AND ` + telemetry.TPSE2EValidSQL + `) AS s_e2e_tps_n,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE created_at >= $5 AND ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS s_e2e_tps_out,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE created_at >= $5 AND ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS s_e2e_tps_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)) FILTER (WHERE created_at >= $5), 0)::BIGINT AS s_in_tok,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE created_at >= $5), 0)::BIGINT AS s_cr_tok,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)) FILTER (WHERE created_at >= $5), 0)::BIGINT AS s_cc_tok,
  COUNT(*) FILTER (WHERE created_at >= $5 AND ` + cacheEligiblePredSQL + `) AS s_ce_reqs,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE created_at >= $5 AND ` + cacheEligiblePredSQL + `), 0)::BIGINT AS s_ce_in_tok,
  COUNT(*) FILTER (WHERE created_at >= $5 AND ` + largeColdSQL + `) AS s_cold_n,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE created_at >= $5 AND ` + largeColdSQL + `),0)::BIGINT AS s_cold_input,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE created_at >= $5 AND ` + largeColdSQL + `),0)::BIGINT AS s_cold_read,
  -- Medium window
  COUNT(*) FILTER (WHERE created_at >= $4) AS m_success,
  COUNT(*) FILTER (WHERE created_at >= $4 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0) AS m_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE created_at >= $4 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS m_ttft_avg,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $4 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS m_ttft_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $4 AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS m_ttft_p95,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE created_at >= $4 AND duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS m_dur_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE created_at >= $4 AND duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS m_dur_p95,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)) FILTER (WHERE created_at >= $4), 0)::BIGINT AS m_out_tok,
  COUNT(*) FILTER (WHERE created_at >= $4 AND ` + telemetry.TPSDecodeValidSQL + `) AS m_tps_n,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE created_at >= $4 AND ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS m_tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE created_at >= $4 AND ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS m_tps_out,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE created_at >= $4 AND ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS m_tps_ms,
  COUNT(*) FILTER (WHERE created_at >= $4 AND ` + telemetry.TPSE2EValidSQL + `) AS m_e2e_tps_n,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE created_at >= $4 AND ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS m_e2e_tps_out,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE created_at >= $4 AND ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS m_e2e_tps_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)) FILTER (WHERE created_at >= $4), 0)::BIGINT AS m_in_tok,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE created_at >= $4), 0)::BIGINT AS m_cr_tok,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)) FILTER (WHERE created_at >= $4), 0)::BIGINT AS m_cc_tok,
  COUNT(*) FILTER (WHERE created_at >= $4 AND ` + cacheEligiblePredSQL + `) AS m_ce_reqs,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE created_at >= $4 AND ` + cacheEligiblePredSQL + `), 0)::BIGINT AS m_ce_in_tok,
  COUNT(*) FILTER (WHERE created_at >= $4 AND ` + largeColdSQL + `) AS m_cold_n,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE created_at >= $4 AND ` + largeColdSQL + `),0)::BIGINT AS m_cold_input,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE created_at >= $4 AND ` + largeColdSQL + `),0)::BIGINT AS m_cold_read,
  -- Long window
  COUNT(*) AS l_success,
  COUNT(*) FILTER (WHERE ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0) AS l_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS l_ttft_avg,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS l_ttft_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS l_ttft_p95,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS l_dur_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS l_dur_p95,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS l_out_tok,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `) AS l_tps_n,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS l_tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS l_tps_out,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS l_tps_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `) AS l_e2e_tps_n,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS l_e2e_tps_out,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS l_e2e_tps_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS l_in_tok,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS l_cr_tok,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS l_cc_tok,
  COUNT(*) FILTER (WHERE ` + cacheEligiblePredSQL + `) AS l_ce_reqs,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS l_ce_in_tok,
  COUNT(*) FILTER (WHERE ` + largeColdSQL + `) AS l_cold_n,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + largeColdSQL + `),0)::BIGINT AS l_cold_input,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE ` + largeColdSQL + `),0)::BIGINT AS l_cold_read,
  -- 5m burst window (for sudden-outage & fresh-5m TTFT corroboration without extra SQL scan)
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes')) AS b_success,
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0) AS b_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS b_ttft_avg,
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms >= $6) AS b_ttft_slow_n` + extra + `
FROM usage_logs` + join + `
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id`

	if base != nil || cand != nil {
		q = strings.ReplaceAll(q, "first_token_ms >= $6", "first_token_ms >= COALESCE(cfg.base_ms, $6)")
	}
	rows, err := qer.Query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row MultiWindowUsageRow
		dest := []any{
			&row.AccountID,
			&row.Short.SuccessCount,
			&row.Short.TTFTSampleCount,
			&row.Short.TTFTAvgMs,
			&row.Short.TTFTP50Ms,
			&row.Short.TTFTP95Ms,
			&row.Short.TTFTSlowCount,
			&row.Short.TTFTSlowSpanSec,
			&row.Short.DurationP50Ms,
			&row.Short.DurationP95Ms,
			&row.Short.OutputTokens,
			&row.Short.TPSSampleCount,
			&row.Short.TPSP50,
			&row.Short.TPSOutputTokens,
			&row.Short.TPSDecodeMs,
			&row.Short.E2ETPSSampleCount,
			&row.Short.E2ETPSOutputTokens,
			&row.Short.E2ETPSDurationMs,
			&row.Short.InputTokens,
			&row.Short.CacheReadTokens,
			&row.Short.CacheCreationTokens,
			&row.Short.CacheEligibleRequests,
			&row.Short.CacheEligibleInputTokens,
			&row.Short.LargeCold.Requests, &row.Short.LargeCold.Input, &row.Short.LargeCold.Read,
			&row.Medium.SuccessCount,
			&row.Medium.TTFTSampleCount,
			&row.Medium.TTFTAvgMs,
			&row.Medium.TTFTP50Ms,
			&row.Medium.TTFTP95Ms,
			&row.Medium.DurationP50Ms,
			&row.Medium.DurationP95Ms,
			&row.Medium.OutputTokens,
			&row.Medium.TPSSampleCount,
			&row.Medium.TPSP50,
			&row.Medium.TPSOutputTokens,
			&row.Medium.TPSDecodeMs,
			&row.Medium.E2ETPSSampleCount,
			&row.Medium.E2ETPSOutputTokens,
			&row.Medium.E2ETPSDurationMs,
			&row.Medium.InputTokens,
			&row.Medium.CacheReadTokens,
			&row.Medium.CacheCreationTokens,
			&row.Medium.CacheEligibleRequests,
			&row.Medium.CacheEligibleInputTokens,
			&row.Medium.LargeCold.Requests, &row.Medium.LargeCold.Input, &row.Medium.LargeCold.Read,
			&row.Long.SuccessCount,
			&row.Long.TTFTSampleCount,
			&row.Long.TTFTAvgMs,
			&row.Long.TTFTP50Ms,
			&row.Long.TTFTP95Ms,
			&row.Long.DurationP50Ms,
			&row.Long.DurationP95Ms,
			&row.Long.OutputTokens,
			&row.Long.TPSSampleCount,
			&row.Long.TPSP50,
			&row.Long.TPSOutputTokens,
			&row.Long.TPSDecodeMs,
			&row.Long.E2ETPSSampleCount,
			&row.Long.E2ETPSOutputTokens,
			&row.Long.E2ETPSDurationMs,
			&row.Long.InputTokens,
			&row.Long.CacheReadTokens,
			&row.Long.CacheCreationTokens,
			&row.Long.CacheEligibleRequests,
			&row.Long.CacheEligibleInputTokens,
			&row.Long.LargeCold.Requests, &row.Long.LargeCold.Input, &row.Long.LargeCold.Read,
			&row.BurstSuccessCount,
			&row.BurstTTFTSampleCount,
			&row.BurstTTFTAvgMs,
			&row.BurstTTFTSlowCount,
		}
		var other MultiWindowUsageRow
		if cand != nil {
			dest = append(dest, &other.Short.TTFTSlowCount, &other.Short.TTFTSlowSpanSec, &other.BurstTTFTSlowCount)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		out[row.AccountID] = row
		if cand != nil {
			row.Short.TTFTSlowCount = other.Short.TTFTSlowCount
			row.Short.TTFTSlowSpanSec = other.Short.TTFTSlowSpanSec
			row.BurstTTFTSlowCount = other.BurstTTFTSlowCount
			alt[row.AccountID] = row
		}
	}
	return out, alt, rows.Err()
}

// QueryErrorsMultiWindowBatch reuses telemetry.ClassifiedEventsCTE to extract short/medium/long
// MECE 6-bucket error counts (with recovered failover breakdown) in ONE single pass.
func (r *PostgresFeatureRepo) QueryErrorsMultiWindowBatch(
	ctx context.Context,
	accountIDs []int64,
	longStart, medStart, shortStart, end time.Time,
	includeRecovered bool,
	exemptNonUpstream bool,
) (map[int64]MultiWindowErrorRow, error) {
	return r.QueryErrorsMultiWindowBatchWithWatermarks(ctx, accountIDs, longStart, medStart, shortStart, end, includeRecovered, exemptNonUpstream, nil)
}

func (r *PostgresFeatureRepo) QueryErrorsMultiWindowBatchWithWatermarks(
	ctx context.Context,
	accountIDs []int64,
	longStart, medStart, shortStart, end time.Time,
	includeRecovered bool,
	exemptNonUpstream bool,
	wm map[int64]time.Time,
) (map[int64]MultiWindowErrorRow, error) {
	out := make(map[int64]MultiWindowErrorRow, len(accountIDs))
	qer := r.activeQueryer()
	if len(accountIDs) == 0 || qer == nil {
		return out, nil
	}

	args := []any{accountIDs, longStart, end, includeRecovered, medStart, shortStart, exemptNonUpstream}
	var filter string
	if len(wm) > 0 {
		ids, ts := marshalWatermarks(wm)
		args = append(args, ids, ts)
		filter = ` c
LEFT JOIN UNNEST($8::BIGINT[], $9::TIMESTAMPTZ[]) AS wm(id, reset_at) ON wm.id=c.account_id
WHERE NOT (c.err_category='auth' AND NOT (c.is_exempt AND $7::BOOL)
           AND wm.reset_at IS NOT NULL AND c.created_at < wm.reset_at)`
	}
	suffix := `
SELECT
  account_id,
  -- Short window ($6), effective exempt toggle ($7)
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL)) AS s_err,
  COUNT(*) FILTER (WHERE created_at >= $6 AND (is_exempt AND $7::BOOL)) AS s_exempt,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND is_recovered) AS s_rec,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND NOT is_recovered) AS s_vis,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'auth') AS s_auth,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'auth' AND is_recovered) AS s_auth_rec,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND is_hard_auth) AS s_hard_auth,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'timeout') AS s_to,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'timeout' AND is_recovered) AS s_to_rec,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = '5xx') AS s_5xx,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = '5xx' AND is_recovered) AS s_5xx_rec,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = '429') AS s_429,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = '429' AND is_recovered) AS s_429_rec,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = '4xx') AS s_4xx,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = '4xx' AND is_recovered) AS s_4xx_rec,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'other') AS s_oth,
  COUNT(*) FILTER (WHERE created_at >= $6 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'other' AND is_recovered) AS s_oth_rec,
  -- Medium window ($5)
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL)) AS m_err,
  COUNT(*) FILTER (WHERE created_at >= $5 AND (is_exempt AND $7::BOOL)) AS m_exempt,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND is_recovered) AS m_rec,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND NOT is_recovered) AS m_vis,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'auth') AS m_auth,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'auth' AND is_recovered) AS m_auth_rec,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND is_hard_auth) AS m_hard_auth,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'timeout') AS m_to,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'timeout' AND is_recovered) AS m_to_rec,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = '5xx') AS m_5xx,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = '5xx' AND is_recovered) AS m_5xx_rec,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = '429') AS m_429,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = '429' AND is_recovered) AS m_429_rec,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = '4xx') AS m_4xx,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = '4xx' AND is_recovered) AS m_4xx_rec,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'other') AS m_oth,
  COUNT(*) FILTER (WHERE created_at >= $5 AND NOT (is_exempt AND $7::BOOL) AND err_category = 'other' AND is_recovered) AS m_oth_rec,
  -- Long window (full range)
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL)) AS l_err,
  COUNT(*) FILTER (WHERE (is_exempt AND $7::BOOL)) AS l_exempt,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND is_recovered) AS l_rec,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND NOT is_recovered) AS l_vis,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = 'auth') AS l_auth,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = 'auth' AND is_recovered) AS l_auth_rec,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND is_hard_auth) AS l_hard_auth,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = 'timeout') AS l_to,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = 'timeout' AND is_recovered) AS l_to_rec,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = '5xx') AS l_5xx,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = '5xx' AND is_recovered) AS l_5xx_rec,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = '429') AS l_429,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = '429' AND is_recovered) AS l_429_rec,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = '4xx') AS l_4xx,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = '4xx' AND is_recovered) AS l_4xx_rec,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = 'other') AS l_oth,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $7::BOOL) AND err_category = 'other' AND is_recovered) AS l_oth_rec,
  MAX(created_at) FILTER (WHERE NOT (is_exempt AND $7::BOOL)) AS l_last_err_at,
  -- 5m burst hard-error window (for fast outage circuit breaker & 1-error Canary abort)
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND NOT (is_exempt AND $7::BOOL) AND err_category IN ('auth', 'timeout', '5xx')) AS b_hard_err,
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND NOT (is_exempt AND $7::BOOL) AND NOT is_recovered AND err_category IN ('auth', 'timeout', '5xx')) AS b_vis_hard_err
FROM classified` + filter + `
GROUP BY account_id`

	rows, err := qer.Query(ctx, telemetry.ClassifiedEventsCTE+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row MultiWindowErrorRow
		if err := rows.Scan(
			&row.AccountID,
			&row.Short.ErrorCount, &row.Short.ExemptErrorCount, &row.Short.RecoveredFailoverCount, &row.Short.ClientVisibleErrorCount,
			&row.Short.ErrorAuthCount, &row.Short.ErrorAuthRecovered, &row.Short.ErrorHardAuthCount,
			&row.Short.ErrorTimeoutCount, &row.Short.ErrorTimeoutRecovered,
			&row.Short.Error5xxCount, &row.Short.Error5xxRecovered,
			&row.Short.Error429Count, &row.Short.Error429Recovered,
			&row.Short.ErrorOther4xxCount, &row.Short.ErrorOther4xxRecovered,
			&row.Short.ErrorOtherCount, &row.Short.ErrorOtherRecovered,
			&row.Medium.ErrorCount, &row.Medium.ExemptErrorCount, &row.Medium.RecoveredFailoverCount, &row.Medium.ClientVisibleErrorCount,
			&row.Medium.ErrorAuthCount, &row.Medium.ErrorAuthRecovered, &row.Medium.ErrorHardAuthCount,
			&row.Medium.ErrorTimeoutCount, &row.Medium.ErrorTimeoutRecovered,
			&row.Medium.Error5xxCount, &row.Medium.Error5xxRecovered,
			&row.Medium.Error429Count, &row.Medium.Error429Recovered,
			&row.Medium.ErrorOther4xxCount, &row.Medium.ErrorOther4xxRecovered,
			&row.Medium.ErrorOtherCount, &row.Medium.ErrorOtherRecovered,
			&row.Long.ErrorCount, &row.Long.ExemptErrorCount, &row.Long.RecoveredFailoverCount, &row.Long.ClientVisibleErrorCount,
			&row.Long.ErrorAuthCount, &row.Long.ErrorAuthRecovered, &row.Long.ErrorHardAuthCount,
			&row.Long.ErrorTimeoutCount, &row.Long.ErrorTimeoutRecovered,
			&row.Long.Error5xxCount, &row.Long.Error5xxRecovered,
			&row.Long.Error429Count, &row.Long.Error429Recovered,
			&row.Long.ErrorOther4xxCount, &row.Long.ErrorOther4xxRecovered,
			&row.Long.ErrorOtherCount, &row.Long.ErrorOtherRecovered,
			&row.Long.LastErrorAt,
			&row.BurstHardErrorCount, &row.BurstVisibleHardErrorCount,
		); err != nil {
			return nil, err
		}
		out[row.AccountID] = row
	}
	return out, rows.Err()
}

func hourlyUsageSQLForLevel(level int32) string {
	costCols := ""
	switch level {
	case finopsSchemaFullStatsCost:
		costCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec,
  COALESCE(SUM(COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)), 0)::TEXT AS account_cost_dec`
	case finopsSchemaFullMultiplier:
		costCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec,
  COALESCE(SUM(total_cost * COALESCE(account_rate_multiplier, 1)), 0)::TEXT AS account_cost_dec`
	case finopsSchemaActualOnly:
		costCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec`
	}

	return `
SELECT
  account_id,
  LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT, 0), 23) AS hour_idx,
  COUNT(*) AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `) AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `) AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens,
  COUNT(*) FILTER (WHERE ` + cacheEligiblePredSQL + `) AS cache_eligible_requests,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_eligible_input_tokens` + costCols + `
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id, hour_idx
ORDER BY account_id ASC, hour_idx ASC`
}

func queryHourlyUsageAtLevel(
	ctx context.Context,
	q pgQueryer,
	level int32,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, error) {
	out := make(map[int64][]HourlyUsageRow, len(accountIDs))
	rows, err := q.Query(ctx, hourlyUsageSQLForLevel(level), accountIDs, dayStart, dayEnd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row HourlyUsageRow
		var scanErr error
		switch level {
		case finopsSchemaFullStatsCost, finopsSchemaFullMultiplier:
			scanErr = rows.Scan(
				&row.AccountID,
				&row.HourIdx,
				&row.SuccessCount,
				&row.TTFTSampleCount,
				&row.TTFTAvgMs,
				&row.TTFTP50Ms,
				&row.TTFTP95Ms,
				&row.DurationP50Ms,
				&row.DurationP95Ms,
				&row.OutputTokens,
				&row.TPSSampleCount,
				&row.TPSP50,
				&row.TPSOutputTokens,
				&row.TPSDecodeMs,
				&row.E2ETPSSampleCount,
				&row.E2ETPSOutputTokens,
				&row.E2ETPSDurationMs,
				&row.InputTokens,
				&row.CacheReadTokens,
				&row.CacheCreationTokens,
				&row.CacheEligibleRequests,
				&row.CacheEligibleInputTokens,
				&row.ActualCostDec,
				&row.AccountCostDec,
			)
			row.HasActualCost = true
			row.HasAccountCost = true
		case finopsSchemaActualOnly:
			scanErr = rows.Scan(
				&row.AccountID,
				&row.HourIdx,
				&row.SuccessCount,
				&row.TTFTSampleCount,
				&row.TTFTAvgMs,
				&row.TTFTP50Ms,
				&row.TTFTP95Ms,
				&row.DurationP50Ms,
				&row.DurationP95Ms,
				&row.OutputTokens,
				&row.TPSSampleCount,
				&row.TPSP50,
				&row.TPSOutputTokens,
				&row.TPSDecodeMs,
				&row.E2ETPSSampleCount,
				&row.E2ETPSOutputTokens,
				&row.E2ETPSDurationMs,
				&row.InputTokens,
				&row.CacheReadTokens,
				&row.CacheCreationTokens,
				&row.CacheEligibleRequests,
				&row.CacheEligibleInputTokens,
				&row.ActualCostDec,
			)
			row.HasActualCost = true
		default:
			scanErr = rows.Scan(
				&row.AccountID,
				&row.HourIdx,
				&row.SuccessCount,
				&row.TTFTSampleCount,
				&row.TTFTAvgMs,
				&row.TTFTP50Ms,
				&row.TTFTP95Ms,
				&row.DurationP50Ms,
				&row.DurationP95Ms,
				&row.OutputTokens,
				&row.TPSSampleCount,
				&row.TPSP50,
				&row.TPSOutputTokens,
				&row.TPSDecodeMs,
				&row.E2ETPSSampleCount,
				&row.E2ETPSOutputTokens,
				&row.E2ETPSDurationMs,
				&row.InputTokens,
				&row.CacheReadTokens,
				&row.CacheCreationTokens,
				&row.CacheEligibleRequests,
				&row.CacheEligibleInputTokens,
			)
		}
		if scanErr != nil {
			return nil, scanErr
		}
		// Clamp hour_idx into [0, 23] so 25-hour DST fall-back days never drop the 25th hour.
		if row.HourIdx < 0 {
			row.HourIdx = 0
		} else if row.HourIdx >= 24 {
			row.HourIdx = 23
		}
		out[row.AccountID] = append(out[row.AccountID], row)
	}
	return out, rows.Err()
}

// QueryHourlyUsageBatch extracts 24 hourly usage buckets (plus exact NUMERIC::TEXT FinOps costs)
// per account in a single index scan, with monotonic CAS fail-open on PG 42703.
func (r *PostgresFeatureRepo) QueryHourlyUsageBatch(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, error) {
	out := make(map[int64][]HourlyUsageRow, len(accountIDs))
	q := r.activeQueryer()
	if len(accountIDs) == 0 || q == nil {
		return out, nil
	}

	level := r.finopsCostSchemaLevel.Load()
	for {
		res, err := queryHourlyUsageAtLevel(ctx, q, level, accountIDs, dayStart, dayEnd)
		if err == nil {
			return res, nil
		}
		if pgErrorCode(err) == "42703" && level < finopsSchemaUnavailable {
			next := level + 1
			prev, _ := advanceAtomicLevel(&r.finopsCostSchemaLevel, next)
			slog.Info("finops usage_logs cost schema fallback on hourly usage",
				"pg_code", "42703",
				"prev_level", prev,
				"next_level", next,
			)
			level = r.finopsCostSchemaLevel.Load()
			continue
		}
		return nil, err
	}
}

func dailyFinOpsBreakdownSQLForLevel(level int32) string {
	outerCostCols := ""
	innerCostCols := ""
	switch level {
	case finopsSchemaFullStatsCost:
		outerCostCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec,
  COALESCE(SUM(COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)), 0)::TEXT AS account_cost_dec`
		innerCostCols = `,
    actual_cost, total_cost, account_stats_cost, account_rate_multiplier`
	case finopsSchemaFullMultiplier:
		outerCostCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec,
  COALESCE(SUM(total_cost * COALESCE(account_rate_multiplier, 1)), 0)::TEXT AS account_cost_dec`
		innerCostCols = `,
    actual_cost, total_cost, account_rate_multiplier`
	case finopsSchemaActualOnly:
		outerCostCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec`
		innerCostCols = `,
    actual_cost`
	}

	return `
SELECT
  GROUPING(group_key) AS g_group,
  GROUPING(model_key) AS g_model,
  group_key,
  model_key,
  COUNT(*)::BIGINT AS requests,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens` + outerCostCols + `
FROM (
  SELECT
    COALESCE(group_id, 0)::BIGINT AS group_key,
    COALESCE(NULLIF(BTRIM(model), ''), 'unknown') AS model_key,
    input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens` + innerCostCols + `
  FROM usage_logs
  WHERE account_id = ANY($1)
    AND created_at >= $2 AND created_at < $3
) base
GROUP BY GROUPING SETS ((group_key), (model_key), ())`
}

func queryDailyFinOpsBreakdownAtLevel(
	ctx context.Context,
	q pgQueryer,
	level int32,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (*DailyFinOpsBreakdown, error) {
	rows, err := q.Query(ctx, dailyFinOpsBreakdownSQLForLevel(level), accountIDs, dayStart, dayEnd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	bd := &DailyFinOpsBreakdown{
		Capability:  finopsCapabilityFromLevel(level),
		CostFormula: finopsCostFormulaFromLevel(level),
		Groups:      []DailyFinOpsGroupRow{},
		Models:      []DailyFinOpsModelRow{},
	}

	hasActual := level <= finopsSchemaActualOnly
	hasAccount := level <= finopsSchemaFullMultiplier

	for rows.Next() {
		var (
			gGroup, gModel int
			groupKeyPtr    *int64
			modelKeyPtr    *string
			reqs           int64
			inTok, outTok  int64
			cRead, cCreate int64
			actualDec      string
			accountDec     string
			scanErr        error
		)
		switch level {
		case finopsSchemaFullStatsCost, finopsSchemaFullMultiplier:
			scanErr = rows.Scan(&gGroup, &gModel, &groupKeyPtr, &modelKeyPtr, &reqs, &inTok, &outTok, &cRead, &cCreate, &actualDec, &accountDec)
		case finopsSchemaActualOnly:
			scanErr = rows.Scan(&gGroup, &gModel, &groupKeyPtr, &modelKeyPtr, &reqs, &inTok, &outTok, &cRead, &cCreate, &actualDec)
		default:
			scanErr = rows.Scan(&gGroup, &gModel, &groupKeyPtr, &modelKeyPtr, &reqs, &inTok, &outTok, &cRead, &cCreate)
		}
		if scanErr != nil {
			return nil, scanErr
		}

		switch {
		case gGroup == 0 && gModel == 1:
			var gid int64
			if groupKeyPtr != nil {
				gid = *groupKeyPtr
			}
			bd.Groups = append(bd.Groups, DailyFinOpsGroupRow{
				GroupID:             gid,
				Requests:            reqs,
				InputTokens:         inTok,
				OutputTokens:        outTok,
				CacheReadTokens:     cRead,
				CacheCreationTokens: cCreate,
				ActualCostDec:       actualDec,
				AccountCostDec:      accountDec,
				HasActualCost:       hasActual,
				HasAccountCost:      hasAccount,
			})
		case gGroup == 1 && gModel == 0:
			model := "unknown"
			if modelKeyPtr != nil && strings.TrimSpace(*modelKeyPtr) != "" {
				model = strings.TrimSpace(*modelKeyPtr)
			}
			bd.Models = append(bd.Models, DailyFinOpsModelRow{
				Model:               model,
				Requests:            reqs,
				InputTokens:         inTok,
				OutputTokens:        outTok,
				CacheReadTokens:     cRead,
				CacheCreationTokens: cCreate,
				ActualCostDec:       actualDec,
				AccountCostDec:      accountDec,
				HasActualCost:       hasActual,
				HasAccountCost:      hasAccount,
			})
		case gGroup == 1 && gModel == 1:
			bd.PoolRequests = reqs
			bd.PoolActualCostDec = actualDec
			bd.PoolAccountCostDec = accountDec
			bd.HasPoolActualCost = hasActual
			bd.HasPoolAccountCost = hasAccount
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return bd, nil
}

type groupLedgerMetaRow struct {
	ID                int64
	Name              string
	Platform          string
	RateMultiplierDec string
	HasRateMultiplier bool
	IsDeleted         bool
	Status            string
}

// queryGroupsLedgerMeta performs a primary-key lookup on groups WITHOUT filtering out
// deleted_at IS NOT NULL or status != 'active', preserving 100% historical ledger fidelity.
func (r *PostgresFeatureRepo) queryGroupsLedgerMeta(
	ctx context.Context,
	q pgQueryer,
	groupIDs []int64,
) (map[int64]groupLedgerMetaRow, bool, error) {
	out := make(map[int64]groupLedgerMetaRow, len(groupIDs))
	if len(groupIDs) == 0 || q == nil {
		return out, false, nil
	}

	level := r.finopsGroupsSchemaLevel.Load()
	if level == finopsGroupsSchemaFull {
		const sqlFull = `
SELECT
  id,
  COALESCE(NULLIF(BTRIM(name), ''), '') AS name,
  COALESCE(NULLIF(BTRIM(platform), ''), '') AS platform,
  rate_multiplier::TEXT AS rate_multiplier_dec,
  (deleted_at IS NOT NULL) AS is_deleted,
  COALESCE(NULLIF(BTRIM(status), ''), 'active') AS status
FROM groups
WHERE id = ANY($1)
ORDER BY id ASC`
		rows, err := q.Query(ctx, sqlFull, groupIDs)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var (
					row     groupLedgerMetaRow
					ratePtr *string
				)
				if scanErr := rows.Scan(&row.ID, &row.Name, &row.Platform, &ratePtr, &row.IsDeleted, &row.Status); scanErr != nil {
					return nil, false, scanErr
				}
				if ratePtr != nil && strings.TrimSpace(*ratePtr) != "" {
					row.RateMultiplierDec = strings.TrimSpace(*ratePtr)
					row.HasRateMultiplier = true
				}
				out[row.ID] = row
			}
			if rowsErr := rows.Err(); rowsErr != nil {
				return nil, false, rowsErr
			}
			return out, false, nil
		}
		switch pgErrorCode(err) {
		case "42703":
			prev, _ := advanceAtomicLevel(&r.finopsGroupsSchemaLevel, finopsGroupsSchemaMinimal)
			slog.Info("finops groups ledger fallback to minimal columns",
				"pg_code", "42703", "prev_level", prev, "next_level", finopsGroupsSchemaMinimal)
			level = finopsGroupsSchemaMinimal
		case "42P01":
			prev, _ := advanceAtomicLevel(&r.finopsGroupsSchemaLevel, finopsGroupsSchemaNone)
			slog.Info("finops groups table missing; synthesizing group labels",
				"pg_code", "42P01", "prev_level", prev, "next_level", finopsGroupsSchemaNone)
			return out, true, nil
		default:
			return nil, false, err
		}
	}

	if level == finopsGroupsSchemaMinimal {
		const sqlMinimal = `
SELECT
  id,
  COALESCE(NULLIF(BTRIM(name), ''), '') AS name
FROM groups
WHERE id = ANY($1)
ORDER BY id ASC`
		rows, err := q.Query(ctx, sqlMinimal, groupIDs)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var row groupLedgerMetaRow
				if scanErr := rows.Scan(&row.ID, &row.Name); scanErr != nil {
					return nil, false, scanErr
				}
				row.Status = "active"
				out[row.ID] = row
			}
			if rowsErr := rows.Err(); rowsErr != nil {
				return nil, false, rowsErr
			}
			return out, false, nil
		}
		switch pgErrorCode(err) {
		case "42703", "42P01":
			prev, _ := advanceAtomicLevel(&r.finopsGroupsSchemaLevel, finopsGroupsSchemaNone)
			slog.Info("finops groups minimal query unsupported; synthesizing group labels",
				"pg_code", pgErrorCode(err), "prev_level", prev, "next_level", finopsGroupsSchemaNone)
			return out, true, nil
		default:
			return nil, false, err
		}
	}

	return out, true, nil
}

func (r *PostgresFeatureRepo) enrichFinOpsGroupMeta(ctx context.Context, q pgQueryer, bd *DailyFinOpsBreakdown) error {
	if bd == nil || len(bd.Groups) == 0 {
		return nil
	}

	seen := make(map[int64]struct{}, len(bd.Groups))
	posIDs := make([]int64, 0, len(bd.Groups))
	for _, g := range bd.Groups {
		if g.GroupID > 0 {
			if _, ok := seen[g.GroupID]; !ok {
				seen[g.GroupID] = struct{}{}
				posIDs = append(posIDs, g.GroupID)
			}
		}
	}
	sort.Slice(posIDs, func(i, j int) bool { return posIDs[i] < posIDs[j] })

	var (
		metaMap     map[int64]groupLedgerMetaRow
		tableAbsent bool
		err         error
	)
	if len(posIDs) > 0 {
		metaMap, tableAbsent, err = r.queryGroupsLedgerMeta(ctx, q, posIDs)
		if err != nil {
			return err
		}
	}

	for i := range bd.Groups {
		g := &bd.Groups[i]
		if g.GroupID <= 0 {
			g.GroupID = 0
			g.GroupName = "未归属分组"
			g.Platform = ""
			g.Status = "unassigned"
			g.IsUnassigned = true
			g.IsDeleted = false
			g.HasRateMultiplier = false
			g.RateMultiplierDec = ""
			continue
		}
		if meta, ok := metaMap[g.GroupID]; ok {
			name := strings.TrimSpace(meta.Name)
			if name == "" {
				name = fmt.Sprintf("Group #%d", g.GroupID)
			}
			g.GroupName = name
			g.Platform = strings.TrimSpace(meta.Platform)
			g.IsDeleted = meta.IsDeleted
			if meta.IsDeleted {
				g.Status = "deleted"
			} else if strings.TrimSpace(meta.Status) != "" {
				g.Status = strings.TrimSpace(meta.Status)
			} else {
				g.Status = "active"
			}
			g.RateMultiplierDec = meta.RateMultiplierDec
			g.HasRateMultiplier = meta.HasRateMultiplier
			continue
		}
		if tableAbsent {
			g.GroupName = fmt.Sprintf("Group #%d", g.GroupID)
			g.Status = "unknown"
			g.IsDeleted = false
			g.HasRateMultiplier = false
			continue
		}
		// Hard-deleted group: synthesize label while retaining 100% of historical financial amounts.
		g.GroupName = fmt.Sprintf("Group #%d (已删除)", g.GroupID)
		g.Status = "deleted"
		g.IsDeleted = true
		g.HasRateMultiplier = false
	}
	return nil
}

// QueryDailyFinOpsBreakdownBatch executes a single GROUPING SETS scan over usage_logs to obtain
// group, model, and pool-wide exact NUMERIC::TEXT financial totals, then enriches group metadata.
func (r *PostgresFeatureRepo) QueryDailyFinOpsBreakdownBatch(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (*DailyFinOpsBreakdown, error) {
	q := r.activeQueryer()
	if q == nil {
		return &DailyFinOpsBreakdown{
			Capability:  FinOpsCapabilityUnavailable,
			CostFormula: FinOpsCostFormulaUnavailable,
			Groups:      []DailyFinOpsGroupRow{},
			Models:      []DailyFinOpsModelRow{},
		}, nil
	}
	if len(accountIDs) == 0 {
		lvl := r.finopsCostSchemaLevel.Load()
		return &DailyFinOpsBreakdown{
			Capability:  finopsCapabilityFromLevel(lvl),
			CostFormula: finopsCostFormulaFromLevel(lvl),
			Groups:      []DailyFinOpsGroupRow{},
			Models:      []DailyFinOpsModelRow{},
		}, nil
	}

	level := r.finopsCostSchemaLevel.Load()
	var bd *DailyFinOpsBreakdown
	for {
		res, err := queryDailyFinOpsBreakdownAtLevel(ctx, q, level, accountIDs, dayStart, dayEnd)
		if err == nil {
			bd = res
			break
		}
		if pgErrorCode(err) == "42703" && level < finopsSchemaUnavailable {
			next := level + 1
			prev, _ := advanceAtomicLevel(&r.finopsCostSchemaLevel, next)
			slog.Info("finops usage_logs cost schema fallback on breakdown",
				"pg_code", "42703",
				"prev_level", prev,
				"next_level", next,
			)
			level = r.finopsCostSchemaLevel.Load()
			continue
		}
		return nil, err
	}

	if err := r.enrichFinOpsGroupMeta(ctx, q, bd); err != nil {
		return nil, err
	}
	return bd, nil
}

func dailyUsageAndFinOpsConsolidatedSQLForLevel(level int32) string {
	innerCostCols := ""
	outerCostCols := ""
	switch level {
	case finopsSchemaFullStatsCost:
		innerCostCols = `,
    actual_cost, total_cost, account_stats_cost, account_rate_multiplier`
		outerCostCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec,
  COALESCE(SUM(COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)), 0)::TEXT AS account_cost_dec`
	case finopsSchemaFullMultiplier:
		innerCostCols = `,
    actual_cost, total_cost, account_rate_multiplier`
		outerCostCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec,
  COALESCE(SUM(total_cost * COALESCE(account_rate_multiplier, 1)), 0)::TEXT AS account_cost_dec`
	case finopsSchemaActualOnly:
		innerCostCols = `,
    actual_cost`
		outerCostCols = `,
  COALESCE(SUM(actual_cost), 0)::TEXT AS actual_cost_dec`
	}

	return `
WITH day_usage AS MATERIALIZED (
  SELECT
    account_id,
    COALESCE(group_id, 0)::BIGINT AS group_key,
    COALESCE(NULLIF(BTRIM(model), ''), 'unknown') AS model_key,
    LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT, 0), 23) AS hour_idx,
    first_token_ms,
    duration_ms,
    input_tokens,
    output_tokens,
    cache_read_tokens,
    cache_creation_tokens,
    image_count,
    video_count` + innerCostCols + `
  FROM usage_logs
  WHERE account_id = ANY($1)
    AND created_at >= $2 AND created_at < $3
)
SELECT
  'hourly'::TEXT AS row_kind,
  account_id::BIGINT AS account_id,
  hour_idx::INT AS hour_idx,
  0::BIGINT AS group_key,
  ''::TEXT AS model_key,
  COUNT(*)::BIGINT AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0)::BIGINT AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `)::BIGINT AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `)::BIGINT AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens,
  COUNT(*) FILTER (WHERE ` + cacheEligiblePredSQL + `)::BIGINT AS cache_eligible_requests,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_eligible_input_tokens` + outerCostCols + `
FROM day_usage
GROUP BY account_id, hour_idx
UNION ALL
SELECT
  CASE
    WHEN GROUPING(group_key) = 0 AND GROUPING(model_key) = 1 THEN 'group'
    WHEN GROUPING(group_key) = 1 AND GROUPING(model_key) = 0 THEN 'model'
    ELSE 'pool'
  END::TEXT AS row_kind,
  0::BIGINT AS account_id,
  0::INT AS hour_idx,
  COALESCE(group_key, 0)::BIGINT AS group_key,
  COALESCE(model_key, '')::TEXT AS model_key,
  COUNT(*)::BIGINT AS success_count,
  0::BIGINT AS ttft_sample_count,
  NULL::INT AS ttft_avg_ms,
  NULL::INT AS ttft_p50_ms,
  NULL::INT AS ttft_p95_ms,
  NULL::INT AS duration_p50_ms,
  NULL::INT AS duration_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
  0::BIGINT AS tps_sample_count,
  NULL::DOUBLE PRECISION AS tps_p50,
  0::BIGINT AS tps_output_tokens,
  0::BIGINT AS tps_decode_ms,
  0::BIGINT AS e2e_tps_sample_count,
  0::BIGINT AS e2e_tps_output_tokens,
  0::BIGINT AS e2e_tps_duration_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens,
  0::BIGINT AS cache_eligible_requests,
  0::BIGINT AS cache_eligible_input_tokens` + outerCostCols + `
FROM day_usage
GROUP BY GROUPING SETS ((group_key), (model_key), ())`
}

func queryDailyUsageAndFinOpsConsolidatedAtLevel(
	ctx context.Context,
	q pgQueryer,
	level int32,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error) {
	rows, err := q.Query(ctx, dailyUsageAndFinOpsConsolidatedSQLForLevel(level), accountIDs, dayStart, dayEnd)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	hourly := make(map[int64][]HourlyUsageRow, len(accountIDs))
	bd := &DailyFinOpsBreakdown{
		Capability:  finopsCapabilityFromLevel(level),
		CostFormula: finopsCostFormulaFromLevel(level),
		Groups:      []DailyFinOpsGroupRow{},
		Models:      []DailyFinOpsModelRow{},
	}
	hasActual := level <= finopsSchemaActualOnly
	hasAccount := level <= finopsSchemaFullMultiplier

	for rows.Next() {
		var (
			rowKind    string
			groupKey   int64
			modelKey   string
			hRow       HourlyUsageRow
			actualDec  string
			accountDec string
			scanErr    error
		)
		switch level {
		case finopsSchemaFullStatsCost, finopsSchemaFullMultiplier:
			scanErr = rows.Scan(
				&rowKind,
				&hRow.AccountID,
				&hRow.HourIdx,
				&groupKey,
				&modelKey,
				&hRow.SuccessCount,
				&hRow.TTFTSampleCount,
				&hRow.TTFTAvgMs,
				&hRow.TTFTP50Ms,
				&hRow.TTFTP95Ms,
				&hRow.DurationP50Ms,
				&hRow.DurationP95Ms,
				&hRow.OutputTokens,
				&hRow.TPSSampleCount,
				&hRow.TPSP50,
				&hRow.TPSOutputTokens,
				&hRow.TPSDecodeMs,
				&hRow.E2ETPSSampleCount,
				&hRow.E2ETPSOutputTokens,
				&hRow.E2ETPSDurationMs,
				&hRow.InputTokens,
				&hRow.CacheReadTokens,
				&hRow.CacheCreationTokens,
				&hRow.CacheEligibleRequests,
				&hRow.CacheEligibleInputTokens,
				&actualDec,
				&accountDec,
			)
		case finopsSchemaActualOnly:
			scanErr = rows.Scan(
				&rowKind,
				&hRow.AccountID,
				&hRow.HourIdx,
				&groupKey,
				&modelKey,
				&hRow.SuccessCount,
				&hRow.TTFTSampleCount,
				&hRow.TTFTAvgMs,
				&hRow.TTFTP50Ms,
				&hRow.TTFTP95Ms,
				&hRow.DurationP50Ms,
				&hRow.DurationP95Ms,
				&hRow.OutputTokens,
				&hRow.TPSSampleCount,
				&hRow.TPSP50,
				&hRow.TPSOutputTokens,
				&hRow.TPSDecodeMs,
				&hRow.E2ETPSSampleCount,
				&hRow.E2ETPSOutputTokens,
				&hRow.E2ETPSDurationMs,
				&hRow.InputTokens,
				&hRow.CacheReadTokens,
				&hRow.CacheCreationTokens,
				&hRow.CacheEligibleRequests,
				&hRow.CacheEligibleInputTokens,
				&actualDec,
			)
		default:
			scanErr = rows.Scan(
				&rowKind,
				&hRow.AccountID,
				&hRow.HourIdx,
				&groupKey,
				&modelKey,
				&hRow.SuccessCount,
				&hRow.TTFTSampleCount,
				&hRow.TTFTAvgMs,
				&hRow.TTFTP50Ms,
				&hRow.TTFTP95Ms,
				&hRow.DurationP50Ms,
				&hRow.DurationP95Ms,
				&hRow.OutputTokens,
				&hRow.TPSSampleCount,
				&hRow.TPSP50,
				&hRow.TPSOutputTokens,
				&hRow.TPSDecodeMs,
				&hRow.E2ETPSSampleCount,
				&hRow.E2ETPSOutputTokens,
				&hRow.E2ETPSDurationMs,
				&hRow.InputTokens,
				&hRow.CacheReadTokens,
				&hRow.CacheCreationTokens,
				&hRow.CacheEligibleRequests,
				&hRow.CacheEligibleInputTokens,
			)
		}
		if scanErr != nil {
			return nil, nil, scanErr
		}

		switch rowKind {
		case "hourly":
			if hRow.HourIdx < 0 {
				hRow.HourIdx = 0
			} else if hRow.HourIdx >= 24 {
				hRow.HourIdx = 23
			}
			hRow.ActualCostDec = actualDec
			hRow.AccountCostDec = accountDec
			hRow.HasActualCost = hasActual
			hRow.HasAccountCost = hasAccount
			hourly[hRow.AccountID] = append(hourly[hRow.AccountID], hRow)
		case "group":
			bd.Groups = append(bd.Groups, DailyFinOpsGroupRow{
				GroupID:             groupKey,
				Requests:            hRow.SuccessCount,
				InputTokens:         hRow.InputTokens,
				OutputTokens:        hRow.OutputTokens,
				CacheReadTokens:     hRow.CacheReadTokens,
				CacheCreationTokens: hRow.CacheCreationTokens,
				ActualCostDec:       actualDec,
				AccountCostDec:      accountDec,
				HasActualCost:       hasActual,
				HasAccountCost:      hasAccount,
			})
		case "model":
			model := strings.TrimSpace(modelKey)
			if model == "" {
				model = "unknown"
			}
			bd.Models = append(bd.Models, DailyFinOpsModelRow{
				Model:               model,
				Requests:            hRow.SuccessCount,
				InputTokens:         hRow.InputTokens,
				OutputTokens:        hRow.OutputTokens,
				CacheReadTokens:     hRow.CacheReadTokens,
				CacheCreationTokens: hRow.CacheCreationTokens,
				ActualCostDec:       actualDec,
				AccountCostDec:      accountDec,
				HasActualCost:       hasActual,
				HasAccountCost:      hasAccount,
			})
		case "pool":
			bd.PoolRequests = hRow.SuccessCount
			bd.PoolActualCostDec = actualDec
			bd.PoolAccountCostDec = accountDec
			bd.HasPoolActualCost = hasActual
			bd.HasPoolAccountCost = hasAccount
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for accID, list := range hourly {
		if len(list) > 1 {
			sort.Slice(list, func(i, j int) bool { return list[i].HourIdx < list[j].HourIdx })
			hourly[accID] = list
		}
	}
	return hourly, bd, nil
}

// QueryDailyUsageAndFinOpsConsistent consolidates hourly usage buckets and FinOps group/model/pool
// breakdown into a SINGLE materialized usage_logs scan (atomic PostgreSQL MVCC snapshot, 1 query
// instead of 2) routed through the bulkhead queryer, preserving 4-level PG 42703 column fallback.
func (r *PostgresFeatureRepo) QueryDailyUsageAndFinOpsConsistent(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error) {
	q := r.activeQueryer()
	if len(accountIDs) == 0 {
		lvl := finopsSchemaUnavailable
		if q != nil {
			lvl = r.finopsCostSchemaLevel.Load()
		}
		return map[int64][]HourlyUsageRow{}, &DailyFinOpsBreakdown{
			Capability:  finopsCapabilityFromLevel(lvl),
			CostFormula: finopsCostFormulaFromLevel(lvl),
			Groups:      []DailyFinOpsGroupRow{},
			Models:      []DailyFinOpsModelRow{},
		}, nil
	}
	if q == nil {
		return map[int64][]HourlyUsageRow{}, &DailyFinOpsBreakdown{
			Capability:  FinOpsCapabilityUnavailable,
			CostFormula: FinOpsCostFormulaUnavailable,
			Groups:      []DailyFinOpsGroupRow{},
			Models:      []DailyFinOpsModelRow{},
		}, nil
	}

	level := r.finopsCostSchemaLevel.Load()
	for {
		hourly, bd, err := queryDailyUsageAndFinOpsConsolidatedAtLevel(ctx, q, level, accountIDs, dayStart, dayEnd)
		if err != nil {
			if pgErrorCode(err) == "42703" && level < finopsSchemaUnavailable {
				next := level + 1
				prev, _ := advanceAtomicLevel(&r.finopsCostSchemaLevel, next)
				slog.Info("finops consolidated daily usage fallback",
					"pg_code", "42703", "prev_level", prev, "next_level", next)
				level = r.finopsCostSchemaLevel.Load()
				continue
			}
			return nil, nil, err
		}
		if metaErr := r.enrichFinOpsGroupMeta(ctx, q, bd); metaErr != nil {
			return nil, nil, metaErr
		}
		return hourly, bd, nil
	}
}

// QueryHourlyErrorsBatch extracts 24 hourly MECE error buckets per account in a single pass,
// reusing telemetry.ClassifiedEventsCTE and clamping DST 25th-hour buckets (hour_idx=24 -> 23).
func (r *PostgresFeatureRepo) QueryHourlyErrorsBatch(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
	includeRecovered bool,
	exemptNonUpstream bool,
) (map[int64][]HourlyErrorRow, error) {
	out := make(map[int64][]HourlyErrorRow, len(accountIDs))
	q := r.activeQueryer()
	if len(accountIDs) == 0 || q == nil {
		return out, nil
	}

	const suffix = `
SELECT
  account_id,
  LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT, 0), 23) AS hour_idx,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL)) AS error_count,
  COUNT(*) FILTER (WHERE (is_exempt AND $5::BOOL)) AS exempt_error_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND is_recovered) AS recovered_failover_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND NOT is_recovered) AS client_visible_error_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = 'timeout') AS error_timeout_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = '429') AS error_429_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = 'auth') AS error_auth_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = '5xx') AS error_5xx_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = '4xx') AS error_other_4xx_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = 'other') AS error_other_count
FROM classified
GROUP BY account_id, hour_idx
ORDER BY account_id ASC, hour_idx ASC`

	rows, err := q.Query(ctx, telemetry.ClassifiedEventsCTE+suffix, accountIDs, dayStart, dayEnd, includeRecovered, exemptNonUpstream)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row HourlyErrorRow
		if err := rows.Scan(
			&row.AccountID,
			&row.HourIdx,
			&row.ErrorCount,
			&row.ExemptErrorCount,
			&row.RecoveredFailoverCount,
			&row.ClientVisibleErrorCount,
			&row.ErrorTimeoutCount,
			&row.Error429Count,
			&row.ErrorAuthCount,
			&row.Error5xxCount,
			&row.ErrorOther4xxCount,
			&row.ErrorOtherCount,
		); err != nil {
			return nil, err
		}
		// Clamp hour_idx into [0, 23] so 25-hour DST fall-back days never drop the 25th hour.
		if row.HourIdx < 0 {
			row.HourIdx = 0
		} else if row.HourIdx >= 24 {
			row.HourIdx = 23
		}
		out[row.AccountID] = append(out[row.AccountID], row)
	}
	return out, rows.Err()
}

func (r *PostgresFeatureRepo) advanceGroupsMetaSchemaLevel(target int32) {
	for {
		cur := r.groupsMetaSchemaLevel.Load()
		if cur >= target {
			return
		}
		if r.groupsMetaSchemaLevel.CompareAndSwap(cur, target) {
			return
		}
	}
}

// QueryAccountGroupsMeta fetches read-only active account->group memberships together with
// groups table metadata (zero ghost groups via INNER JOIN groups filtering deleted/inactive rows).
// Implements 3-level PG schema fail-open (42703 / 42P01) cached via monotonic CAS atomic.Int32.
func (r *PostgresFeatureRepo) QueryAccountGroupsMeta(ctx context.Context, accountIDs []int64) (*AccountGroupsMetaResult, error) {
	res := &AccountGroupsMetaResult{
		AccountGroupIDs: make(map[int64][]int64, len(accountIDs)),
		GroupsByID:      make(map[int64]GroupMeta),
	}
	q := r.activeQueryer()
	if len(accountIDs) == 0 || q == nil {
		return res, nil
	}

	level := r.groupsMetaSchemaLevel.Load()

	if level == 0 {
		out, err := queryAccountGroupsMetaFull(ctx, q, accountIDs)
		if err == nil {
			return out, nil
		}
		switch pgErrorCode(err) {
		case "42703":
			r.advanceGroupsMetaSchemaLevel(1)
			slog.Info("legacy schema fallback: groups missing rate_multiplier/status; using minimal_groups", "pg_code", "42703")
			level = 1
		case "42P01":
			r.advanceGroupsMetaSchemaLevel(2)
			slog.Info("legacy schema fallback: groups table missing; using account_groups_only", "pg_code", "42P01")
			level = 2
		default:
			return nil, err
		}
	}

	if level == 1 {
		out, err := queryAccountGroupsMetaMinimal(ctx, q, accountIDs)
		if err == nil {
			return out, nil
		}
		switch pgErrorCode(err) {
		case "42703", "42P01":
			r.advanceGroupsMetaSchemaLevel(2)
			slog.Info("legacy schema fallback: minimal_groups query unsupported; using account_groups_only", "pg_code", pgErrorCode(err))
			level = 2
		default:
			return nil, err
		}
	}

	return queryAccountGroupsMetaFallbackOnly(ctx, q, accountIDs)
}

func queryAccountGroupsMetaFull(ctx context.Context, q pgQueryer, accountIDs []int64) (*AccountGroupsMetaResult, error) {
	const sqlText = `
SELECT
  ag.account_id,
  g.id AS group_id,
  COALESCE(NULLIF(BTRIM(g.name), ''), '') AS group_name,
  COALESCE(NULLIF(BTRIM(g.platform), ''), '') AS group_platform,
  COALESCE(g.rate_multiplier, 1.0)::DOUBLE PRECISION AS rate_multiplier
FROM account_groups ag
INNER JOIN groups g ON g.id = ag.group_id
WHERE ag.account_id = ANY($1)
  AND g.deleted_at IS NULL
  AND COALESCE(g.status, 'active') = 'active'
ORDER BY ag.account_id ASC, g.id ASC`

	rows, err := q.Query(ctx, sqlText, accountIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := &AccountGroupsMetaResult{
		AccountGroupIDs: make(map[int64][]int64, len(accountIDs)),
		GroupsByID:      make(map[int64]GroupMeta),
	}
	seen := make(map[int64]map[int64]struct{}, len(accountIDs))
	for rows.Next() {
		var (
			accID, gid int64
			name, plat string
			rate       float64
		)
		if err := rows.Scan(&accID, &gid, &name, &plat, &rate); err != nil {
			return nil, err
		}
		appendDedupGroupID(res.AccountGroupIDs, seen, accID, gid)
		name = strings.TrimSpace(name)
		if name == "" {
			name = fmt.Sprintf("Group #%d", gid)
		}
		res.GroupsByID[gid] = GroupMeta{
			ID:             gid,
			Name:           name,
			Platform:       strings.TrimSpace(plat),
			RateMultiplier: rate,
			RateKnown:      true,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortAccountGroupIDs(res.AccountGroupIDs)
	return res, nil
}

func queryAccountGroupsMetaMinimal(ctx context.Context, q pgQueryer, accountIDs []int64) (*AccountGroupsMetaResult, error) {
	const sqlText = `
SELECT
  ag.account_id,
  g.id AS group_id,
  COALESCE(NULLIF(BTRIM(g.name), ''), '') AS group_name,
  COALESCE(NULLIF(BTRIM(g.platform), ''), '') AS group_platform
FROM account_groups ag
INNER JOIN groups g ON g.id = ag.group_id
WHERE ag.account_id = ANY($1)
  AND g.deleted_at IS NULL
  AND COALESCE(g.status, 'active') = 'active'
ORDER BY ag.account_id ASC, g.id ASC`

	rows, err := q.Query(ctx, sqlText, accountIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := &AccountGroupsMetaResult{
		AccountGroupIDs: make(map[int64][]int64, len(accountIDs)),
		GroupsByID:      make(map[int64]GroupMeta),
		SchemaFallback:  "minimal_groups",
	}
	seen := make(map[int64]map[int64]struct{}, len(accountIDs))
	for rows.Next() {
		var (
			accID, gid int64
			name, plat string
		)
		if err := rows.Scan(&accID, &gid, &name, &plat); err != nil {
			return nil, err
		}
		appendDedupGroupID(res.AccountGroupIDs, seen, accID, gid)
		name = strings.TrimSpace(name)
		if name == "" {
			name = fmt.Sprintf("Group #%d", gid)
		}
		res.GroupsByID[gid] = GroupMeta{
			ID:             gid,
			Name:           name,
			Platform:       strings.TrimSpace(plat),
			RateMultiplier: 1.0,
			RateKnown:      false,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortAccountGroupIDs(res.AccountGroupIDs)
	return res, nil
}

func queryAccountGroupsMetaFallbackOnly(ctx context.Context, q pgQueryer, accountIDs []int64) (*AccountGroupsMetaResult, error) {
	const sqlText = `
SELECT account_id, group_id
FROM account_groups
WHERE account_id = ANY($1)
ORDER BY account_id ASC, group_id ASC`

	rows, err := q.Query(ctx, sqlText, accountIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := &AccountGroupsMetaResult{
		AccountGroupIDs: make(map[int64][]int64, len(accountIDs)),
		GroupsByID:      make(map[int64]GroupMeta),
		SchemaFallback:  "account_groups_only",
	}
	seen := make(map[int64]map[int64]struct{}, len(accountIDs))
	for rows.Next() {
		var accID, gid int64
		if err := rows.Scan(&accID, &gid); err != nil {
			return nil, err
		}
		appendDedupGroupID(res.AccountGroupIDs, seen, accID, gid)
		if _, exists := res.GroupsByID[gid]; !exists {
			res.GroupsByID[gid] = GroupMeta{
				ID:             gid,
				Name:           fmt.Sprintf("Group #%d", gid),
				RateMultiplier: 1.0,
				RateKnown:      false,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortAccountGroupIDs(res.AccountGroupIDs)
	return res, nil
}

func appendDedupGroupID(out map[int64][]int64, seen map[int64]map[int64]struct{}, accID, gid int64) {
	s, ok := seen[accID]
	if !ok {
		s = make(map[int64]struct{})
		seen[accID] = s
	}
	if _, dup := s[gid]; dup {
		return
	}
	s[gid] = struct{}{}
	out[accID] = append(out[accID], gid)
}

func sortAccountGroupIDs(m map[int64][]int64) {
	for accID, gids := range m {
		if len(gids) > 1 {
			sort.Slice(gids, func(i, j int) bool { return gids[i] < gids[j] })
			m[accID] = gids
		}
	}
}

// QueryAccountGroupsMap fetches read-only active account_id -> []group_id memberships by
// delegating to QueryAccountGroupsMeta (inheriting zero-ghost filtering and schema fail-open).
func (r *PostgresFeatureRepo) QueryAccountGroupsMap(ctx context.Context, accountIDs []int64) (map[int64][]int64, error) {
	meta, err := r.QueryAccountGroupsMeta(ctx, accountIDs)
	if err != nil {
		return nil, err
	}
	return meta.AccountGroupIDs, nil
}

// QueryAccountModelStatsBatch extracts per-(account_id, model) TTFT and prompt-cache aggregates
// across [start, end) in a single index scan over usage_logs (account_id, created_at).
// Strictly read-only and fail-open at callers; enables model-normalized TTFT & cache peer baselines.
func (r *PostgresFeatureRepo) QueryAccountModelStatsBatch(
	ctx context.Context,
	accountIDs []int64,
	start, end time.Time,
) ([]AccountModelStatsRow, error) {
	return r.QueryAccountModelStatsBatchWithWatermarks(ctx, accountIDs, start, end, nil)
}

func (r *PostgresFeatureRepo) QueryAccountModelStatsBatchWithWatermarks(
	ctx context.Context,
	accountIDs []int64,
	start, end time.Time,
	wm map[int64]time.Time,
) ([]AccountModelStatsRow, error) {
	qer := r.activeQueryer()
	if len(accountIDs) == 0 || qer == nil {
		return nil, nil
	}

	args := []any{accountIDs, start, end}
	var join, fresh string
	if len(wm) > 0 {
		ids, ts := marshalWatermarks(wm)
		args = append(args, ids, ts)
		join = ` u
LEFT JOIN UNNEST($4::BIGINT[], $5::TIMESTAMPTZ[]) AS wm(id,reset_at) ON wm.id=u.account_id`
		fresh = `(wm.reset_at IS NULL OR u.created_at >= wm.reset_at) AND `
	}
	q := `
SELECT
  account_id,
  COALESCE(NULLIF(BTRIM(model), ''), 'unknown') AS model,
  COUNT(*) AS req_count,
  COUNT(*) FILTER (WHERE ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE ` + fresh + `first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_read_tokens,
  COUNT(*) FILTER (WHERE ` + cacheEligiblePredSQL + `) AS cache_eligible_requests,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_eligible_input_tokens,
 COUNT(*) FILTER (WHERE ` + cacheEligiblePredSQL + ` AND ` + largeColdSQL + `) AS large_cold_start_requests,
 COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + ` AND ` + largeColdSQL + `),0)::BIGINT AS large_cold_start_input_tokens,
 COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens,0),0)) FILTER (WHERE ` + cacheEligiblePredSQL + ` AND ` + largeColdSQL + `),0)::BIGINT AS large_cold_start_read_tokens
FROM usage_logs` + join + `
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id, COALESCE(NULLIF(BTRIM(model), ''), 'unknown')
ORDER BY account_id ASC, req_count DESC`

	rows, err := qer.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AccountModelStatsRow, 0, len(accountIDs)*2)
	for rows.Next() {
		var row AccountModelStatsRow
		if err := rows.Scan(
			&row.AccountID,
			&row.Model,
			&row.RequestCount,
			&row.TTFTSampleCount,
			&row.TTFTP50Ms,
			&row.TTFTP95Ms,
			&row.CacheReadTokens,
			&row.CacheEligibleRequests,
			&row.CacheEligibleInputTokens,
			&row.LargeColdStartRequests, &row.LargeColdStartInputTokens, &row.LargeColdStartReadTokens,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// QueryDailyModelStatsAndExactQuantiles consolidates per-model stats and exact full-day /
// 4-period quantiles into a SINGLE materialized usage_logs scan (reducing daily usage_logs
// scans from 4 to 2).
func (r *PostgresFeatureRepo) QueryDailyModelStatsAndExactQuantiles(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) ([]AccountModelStatsRow, []ExactUsageQuantileRow, error) {
	qer := r.activeQueryer()
	if len(accountIDs) == 0 || qer == nil {
		return nil, nil, nil
	}

	const q = `
WITH day_base AS MATERIALIZED (
  SELECT
    account_id,
    COALESCE(NULLIF(model, ''), 'unknown') AS model,
    LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 21600)::INT, 0), 3) AS period_idx,
    first_token_ms,
    duration_ms,
    input_tokens,
    output_tokens,
    cache_read_tokens,
    cache_creation_tokens,
    image_count,
    video_count
  FROM usage_logs
  WHERE account_id = ANY($1)
    AND created_at >= $2 AND created_at < $3
)
SELECT
  'model'::TEXT AS row_kind,
  account_id::BIGINT AS account_id,
  model::TEXT AS model,
  -1::INT AS period_idx,
  COUNT(*)::BIGINT AS req_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0)::BIGINT AS ttft_sample_count,
  NULL::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  NULL::INT AS duration_p50_ms,
  NULL::INT AS duration_p95_ms,
  0::BIGINT AS tps_sample_count,
  NULL::DOUBLE PRECISION AS tps_p50,
  0::BIGINT AS tps_output_tokens,
  0::BIGINT AS tps_decode_ms,
  0::BIGINT AS e2e_tps_sample_count,
  0::BIGINT AS e2e_tps_output_tokens,
  0::BIGINT AS e2e_tps_duration_ms,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COUNT(*) FILTER (WHERE ` + cacheEligiblePredSQL + `)::BIGINT AS cache_eligible_requests,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_eligible_input_tokens
FROM day_base
GROUP BY account_id, model
UNION ALL
SELECT
  'quantile'::TEXT AS row_kind,
  CASE WHEN GROUPING(account_id) = 1 THEN 0 ELSE account_id END::BIGINT AS account_id,
  ''::TEXT AS model,
  CASE WHEN GROUPING(period_idx) = 1 THEN -1 ELSE period_idx END::INT AS period_idx,
  COUNT(*)::BIGINT AS req_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0)::BIGINT AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `)::BIGINT AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `)::BIGINT AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
  0::BIGINT AS cache_read_tokens,
  0::BIGINT AS cache_eligible_requests,
  0::BIGINT AS cache_eligible_input_tokens
FROM day_base
GROUP BY GROUPING SETS ((account_id), (period_idx), (account_id, period_idx), ())`

	rows, err := qer.Query(ctx, q, accountIDs, dayStart, dayEnd)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	modelStats := make([]AccountModelStatsRow, 0, len(accountIDs)*2)
	quantiles := make([]ExactUsageQuantileRow, 0, len(accountIDs)*2+8)
	for rows.Next() {
		var (
			rowKind           string
			accID             int64
			model             string
			periodIdx         int
			reqCount          int64
			ttftSamples       int64
			ttftAvg           *int
			ttftP50           *int
			ttftP95           *int
			durP50            *int
			durP95            *int
			tpsSamples        int64
			tpsP50            *float64
			tpsOut            int64
			tpsDecodeMs       int64
			e2eSamples        int64
			e2eOut            int64
			e2eDurMs          int64
			cacheRead         int64
			cacheEligReqs     int64
			cacheEligInTokens int64
		)
		if scanErr := rows.Scan(
			&rowKind,
			&accID,
			&model,
			&periodIdx,
			&reqCount,
			&ttftSamples,
			&ttftAvg,
			&ttftP50,
			&ttftP95,
			&durP50,
			&durP95,
			&tpsSamples,
			&tpsP50,
			&tpsOut,
			&tpsDecodeMs,
			&e2eSamples,
			&e2eOut,
			&e2eDurMs,
			&cacheRead,
			&cacheEligReqs,
			&cacheEligInTokens,
		); scanErr != nil {
			return nil, nil, scanErr
		}
		switch rowKind {
		case "model":
			modelStats = append(modelStats, AccountModelStatsRow{
				AccountID:                accID,
				Model:                    model,
				RequestCount:             reqCount,
				TTFTSampleCount:          ttftSamples,
				TTFTP50Ms:                ttftP50,
				TTFTP95Ms:                ttftP95,
				CacheReadTokens:          cacheRead,
				CacheEligibleRequests:    cacheEligReqs,
				CacheEligibleInputTokens: cacheEligInTokens,
			})
		case "quantile":
			quantiles = append(quantiles, ExactUsageQuantileRow{
				AccountID:          accID,
				PeriodIdx:          periodIdx,
				SuccessCount:       reqCount,
				TTFTSampleCount:    ttftSamples,
				TTFTAvgMs:          ttftAvg,
				TTFTP50Ms:          ttftP50,
				TTFTP95Ms:          ttftP95,
				DurationP50Ms:      durP50,
				DurationP95Ms:      durP95,
				TPSSampleCount:     tpsSamples,
				TPSP50:             tpsP50,
				TPSOutputTokens:    tpsOut,
				TPSDecodeMs:        tpsDecodeMs,
				E2ETPSSampleCount:  e2eSamples,
				E2ETPSOutputTokens: e2eOut,
				E2ETPSDurationMs:   e2eDurMs,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	sort.Slice(modelStats, func(i, j int) bool {
		if modelStats[i].AccountID != modelStats[j].AccountID {
			return modelStats[i].AccountID < modelStats[j].AccountID
		}
		return modelStats[i].RequestCount > modelStats[j].RequestCount
	})
	return modelStats, quantiles, nil
}

// QueryDailyExactQuantilesBatch computes exact full-day and 4-period quantiles & TPS totals
// for both per-account and pool-wide rollups in ONE single index scan over usage_logs
// using GROUP BY GROUPING SETS ((account_id), (period_idx), (account_id, period_idx), ()).
// Eliminates the "weighted average of hourly/account quantiles" distortion.
func (r *PostgresFeatureRepo) QueryDailyExactQuantilesBatch(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) ([]ExactUsageQuantileRow, error) {
	qer := r.activeQueryer()
	if len(accountIDs) == 0 || qer == nil {
		return nil, nil
	}

	const q = `
WITH base AS (
  SELECT
    account_id,
    LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 21600)::INT, 0), 3) AS period_idx,
    first_token_ms,
    duration_ms,
    output_tokens,
    image_count,
    video_count
  FROM usage_logs
  WHERE account_id = ANY($1)
    AND created_at >= $2 AND created_at < $3
)
SELECT
  CASE WHEN GROUPING(account_id) = 1 THEN 0 ELSE account_id END::BIGINT AS account_id,
  CASE WHEN GROUPING(period_idx) = 1 THEN -1 ELSE period_idx END::INT AS period_idx,
  COUNT(*) AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `) AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `) AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms
FROM base
GROUP BY GROUPING SETS ((account_id), (period_idx), (account_id, period_idx), ())`

	rows, err := qer.Query(ctx, q, accountIDs, dayStart, dayEnd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ExactUsageQuantileRow, 0, len(accountIDs)*2+8)
	for rows.Next() {
		var row ExactUsageQuantileRow
		if err := rows.Scan(
			&row.AccountID,
			&row.PeriodIdx,
			&row.SuccessCount,
			&row.TTFTSampleCount,
			&row.TTFTAvgMs,
			&row.TTFTP50Ms,
			&row.TTFTP95Ms,
			&row.DurationP50Ms,
			&row.DurationP95Ms,
			&row.TPSSampleCount,
			&row.TPSP50,
			&row.TPSOutputTokens,
			&row.TPSDecodeMs,
			&row.E2ETPSSampleCount,
			&row.E2ETPSOutputTokens,
			&row.E2ETPSDurationMs,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// QueryPeriodExactQuantilesBatch computes exact per-account and pool-wide quantiles & TPS totals
// directly over [start, end) in ONE single index scan via GROUP BY GROUPING SETS ((account_id), ()).
// Eliminates cross-day weighted averaging of daily quantiles.
func (r *PostgresFeatureRepo) QueryPeriodExactQuantilesBatch(
	ctx context.Context,
	accountIDs []int64,
	start, end time.Time,
) ([]ExactUsageQuantileRow, error) {
	qer := r.activeQueryer()
	if len(accountIDs) == 0 || qer == nil {
		return nil, nil
	}

	const q = `
SELECT
  CASE WHEN GROUPING(account_id) = 1 THEN 0 ELSE account_id END::BIGINT AS account_id,
  -1::INT AS period_idx,
  COUNT(*) AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `) AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + telemetry.TPSDecodeExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + telemetry.TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + telemetry.TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `) AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + telemetry.TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY GROUPING SETS ((account_id), ())`

	rows, err := qer.Query(ctx, q, accountIDs, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ExactUsageQuantileRow, 0, len(accountIDs)+2)
	for rows.Next() {
		var row ExactUsageQuantileRow
		if err := rows.Scan(
			&row.AccountID,
			&row.PeriodIdx,
			&row.SuccessCount,
			&row.TTFTSampleCount,
			&row.TTFTAvgMs,
			&row.TTFTP50Ms,
			&row.TTFTP95Ms,
			&row.DurationP50Ms,
			&row.DurationP95Ms,
			&row.TPSSampleCount,
			&row.TPSP50,
			&row.TPSOutputTokens,
			&row.TPSDecodeMs,
			&row.E2ETPSSampleCount,
			&row.E2ETPSOutputTokens,
			&row.E2ETPSDurationMs,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

var _ WatermarkedFeatureRepository = (*PostgresFeatureRepo)(nil)

const authProbeErrorSQLPattern = "(401|403|unauthorized|forbidden|invalid[_ ]?api[_ ]?key|authentication|permission[_ ]?(error|denied)|account_auth|token[_ ]?expired|oauth|revoked|credential)"

func marshalWatermarks(wm map[int64]time.Time) ([]int64, []time.Time) {
	ids := make([]int64, 0, len(wm))
	for id := range wm {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	ts := make([]time.Time, len(ids))
	for i, id := range ids {
		ts[i] = wm[id].UTC()
	}
	return ids, ts
}
