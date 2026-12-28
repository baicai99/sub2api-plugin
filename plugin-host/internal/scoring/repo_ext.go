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

	// cacheEligiblePredSQL matches requests with >= 1024 total input tokens or explicit prompt-cache activity.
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

// PostgresFeatureRepo executes strictly read-only feature extraction SQL queries
// against Sub2API's PostgreSQL database via the shared read-only pgxpool.
type PostgresFeatureRepo struct {
	*telemetry.PostgresRepo
	pool                  *pgxpool.Pool
	queryer               pgQueryer    // optional test override
	groupsMetaSchemaLevel atomic.Int32 // 0=full, 1=minimal_groups, 2=account_groups_only
	noConcurrencyCol      atomic.Bool  // true after PG 42703 on accounts.concurrency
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
// within [start, end). Uses a single materialized index scan on ops_error_logs and per-deleted-account
// index-only probes on usage_logs so even 62d windows stay well below statement_timeout.
func (r *PostgresFeatureRepo) QueryAccountsForWindow(
	ctx context.Context,
	start, end time.Time,
) ([]telemetry.AccountRuntimeRow, error) {
	if r.pool == nil || !end.After(start) {
		return nil, nil
	}
	const q = `
WITH deleted_usage_ids AS (
  SELECT a.id AS account_id
  FROM accounts a
  WHERE a.deleted_at IS NOT NULL
    AND EXISTS (
      SELECT 1 FROM usage_logs u
      WHERE u.account_id = a.id
        AND u.created_at >= $1 AND u.created_at < $2
    )
),
ops_window AS MATERIALIZED (
  SELECT o.account_id, o.status_code, o.upstream_errors
  FROM ops_error_logs o
  WHERE o.created_at >= $1 AND o.created_at < $2
    AND COALESCE(o.is_count_tokens, false) = false
    AND NOT (COALESCE(o.is_business_limited, false) = true AND COALESCE(o.error_owner, '') = 'client')
),
ops_err_ids AS (
  SELECT DISTINCT o.account_id
  FROM ops_window o
  WHERE o.account_id IS NOT NULL
    AND COALESCE(o.status_code, 0) >= 400
    AND (o.upstream_errors IS NULL OR jsonb_typeof(o.upstream_errors) <> 'array' OR jsonb_array_length(o.upstream_errors) = 0)
  UNION
  SELECT DISTINCT (ev->>'account_id')::BIGINT AS account_id
  FROM ops_window o
  CROSS JOIN LATERAL jsonb_array_elements(o.upstream_errors) AS ev
  WHERE o.upstream_errors IS NOT NULL
    AND jsonb_typeof(o.upstream_errors) = 'array'
    AND jsonb_array_length(o.upstream_errors) > 0
    AND (ev->>'account_id') ~ '^[0-9]+$'
),
window_deleted_ids AS (
  SELECT account_id FROM deleted_usage_ids
  UNION
  SELECT account_id FROM ops_err_ids
)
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
FROM accounts a
WHERE a.deleted_at IS NULL
   OR a.id IN (SELECT account_id FROM window_deleted_ids)
ORDER BY (a.deleted_at IS NOT NULL) ASC, COALESCE(a.priority, 50) ASC, a.id ASC
LIMIT 2000`

	rows, err := r.pool.Query(ctx, q, start, end)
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
			&row.IsDeleted,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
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
	out := make(map[int64]ScheduledTestAggRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	if latestLookback.After(windowStart) {
		latestLookback = windowStart
	}

	const q = `
WITH account_plans AS (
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
  WHERE r.created_at >= $4 AND r.created_at < $3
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
        'created_at', to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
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
  WHERE r.created_at >= $2 AND r.created_at < $3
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

	rows, err := r.pool.Query(ctx, q, accountIDs, windowStart, windowEnd, latestLookback)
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
	out := make(map[int64]MultiWindowUsageRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	if ttftSlowThresholdMs <= 0 {
		ttftSlowThresholdMs = 15000
	}

	const q = `
SELECT
  account_id,
  -- Short window
  COUNT(*) FILTER (WHERE created_at >= $5) AS s_success,
  COUNT(*) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms > 0) AS s_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS s_ttft_avg,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS s_ttft_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS s_ttft_p95,
  COUNT(*) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms >= $6) AS s_ttft_slow_n,
  COALESCE(ROUND(EXTRACT(EPOCH FROM (
    MAX(created_at) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms >= $6)
    - MIN(created_at) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms >= $6)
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
  -- Medium window
  COUNT(*) FILTER (WHERE created_at >= $4) AS m_success,
  COUNT(*) FILTER (WHERE created_at >= $4 AND first_token_ms IS NOT NULL AND first_token_ms > 0) AS m_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE created_at >= $4 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS m_ttft_avg,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $4 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS m_ttft_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $4 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS m_ttft_p95,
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
  -- Long window
  COUNT(*) AS l_success,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS l_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS l_ttft_avg,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS l_ttft_p50,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS l_ttft_p95,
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
  -- 5m burst window (for sudden-outage & fresh-5m TTFT corroboration without extra SQL scan)
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes')) AS b_success,
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND first_token_ms IS NOT NULL AND first_token_ms > 0) AS b_ttft_n,
  ROUND((AVG(first_token_ms) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS b_ttft_avg,
  COUNT(*) FILTER (WHERE created_at >= ($3::TIMESTAMPTZ - INTERVAL '5 minutes') AND first_token_ms IS NOT NULL AND first_token_ms >= $6) AS b_ttft_slow_n
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id`

	rows, err := r.pool.Query(ctx, q, accountIDs, longStart, end, medStart, shortStart, ttftSlowThresholdMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row MultiWindowUsageRow
		if err := rows.Scan(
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
			&row.BurstSuccessCount,
			&row.BurstTTFTSampleCount,
			&row.BurstTTFTAvgMs,
			&row.BurstTTFTSlowCount,
		); err != nil {
			return nil, err
		}
		out[row.AccountID] = row
	}
	return out, rows.Err()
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
	out := make(map[int64]MultiWindowErrorRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}

	const suffix = `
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
FROM classified
GROUP BY account_id`

	rows, err := r.pool.Query(ctx, telemetry.ClassifiedEventsCTE+suffix, accountIDs, longStart, end, includeRecovered, medStart, shortStart, exemptNonUpstream)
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

// QueryHourlyUsageBatch extracts 24 hourly usage buckets per account in a single index scan.
// Caller computes exact UTC dayStart/dayEnd for the target timezone so created_at stays sargable.
func (r *PostgresFeatureRepo) QueryHourlyUsageBatch(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, error) {
	out := make(map[int64][]HourlyUsageRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}

	const q = `
SELECT
  account_id,
  FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT AS hour_idx,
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
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_eligible_input_tokens
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id, hour_idx
ORDER BY account_id ASC, hour_idx ASC`

	rows, err := r.pool.Query(ctx, q, accountIDs, dayStart, dayEnd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row HourlyUsageRow
		if err := rows.Scan(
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
		); err != nil {
			return nil, err
		}
		if row.HourIdx < 0 || row.HourIdx >= 24 {
			continue
		}
		out[row.AccountID] = append(out[row.AccountID], row)
	}
	return out, rows.Err()
}

// QueryHourlyErrorsBatch extracts 24 hourly MECE error buckets per account in a single pass,
// reusing telemetry.ClassifiedEventsCTE.
func (r *PostgresFeatureRepo) QueryHourlyErrorsBatch(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
	includeRecovered bool,
	exemptNonUpstream bool,
) (map[int64][]HourlyErrorRow, error) {
	out := make(map[int64][]HourlyErrorRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}

	const suffix = `
SELECT
  account_id,
  FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT AS hour_idx,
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

	rows, err := r.pool.Query(ctx, telemetry.ClassifiedEventsCTE+suffix, accountIDs, dayStart, dayEnd, includeRecovered, exemptNonUpstream)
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
		if row.HourIdx < 0 || row.HourIdx >= 24 {
			continue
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
	if len(accountIDs) == 0 || r.pool == nil {
		return nil, nil
	}

	const q = `
SELECT
  account_id,
  COALESCE(NULLIF(model, ''), 'unknown') AS model,
  COUNT(*) AS req_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COUNT(*) FILTER (WHERE ` + cacheEligiblePredSQL + `) AS cache_eligible_requests,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_eligible_input_tokens
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id, COALESCE(NULLIF(model, ''), 'unknown')
ORDER BY account_id ASC, req_count DESC`

	rows, err := r.pool.Query(ctx, q, accountIDs, start, end)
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
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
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
	if len(accountIDs) == 0 || r.pool == nil {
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

	rows, err := r.pool.Query(ctx, q, accountIDs, dayStart, dayEnd)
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
	if len(accountIDs) == 0 || r.pool == nil {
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

	rows, err := r.pool.Query(ctx, q, accountIDs, start, end)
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
