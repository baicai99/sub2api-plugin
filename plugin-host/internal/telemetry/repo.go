package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Exported single-source-of-truth SQL fragments for text output throughput (TPS) aggregation.
// Reused across telemetry queries, multi-window scoring queries, and daily hourly buckets.
const (
	// TPSDecodeValidSQL matches valid streaming text responses (output_tokens >= 32, first_token_ms > 0, duration_ms >= 200).
	// Reasoning / buffered pseudo-streaming requests whose post-TTFT decode_ms collapses are NOT dropped;
	// TPSEffectiveMsExprSQL falls them back to end-to-end duration_ms so both TPSP50 and TPSAvg stay aligned.
	TPSDecodeValidSQL = `COALESCE(image_count, 0) = 0 AND COALESCE(video_count, 0) = 0 AND COALESCE(output_tokens, 0) >= 32 AND first_token_ms IS NOT NULL AND first_token_ms > 0 AND duration_ms IS NOT NULL AND duration_ms >= 200`
	// TPSEffectiveMsExprSQL resolves the effective denominator (ms) for a streaming TPS sample:
	// post-TTFT decode_ms = (duration_ms - first_token_ms) when physically trustworthy
	// (>= max(500ms, 15% of duration_ms) and not >200 TPS with TTFT > 3*decode_ms),
	// otherwise full end-to-end duration_ms. Uses multiplication to guarantee zero division-by-zero risk.
	TPSEffectiveMsExprSQL = `(CASE WHEN (duration_ms - first_token_ms) >= GREATEST(500, (duration_ms::BIGINT * 15) / 100) AND NOT ((output_tokens::DOUBLE PRECISION * 1000.0) > (200.0 * (duration_ms - first_token_ms)::DOUBLE PRECISION) AND first_token_ms::BIGINT > 3 * (duration_ms - first_token_ms)::BIGINT) THEN (duration_ms - first_token_ms)::BIGINT ELSE duration_ms::BIGINT END)`
	// TPSDecodeExprSQL computes single-request effective Tokens/s using the exact same denominator as TPSEffectiveMsExprSQL,
	// guarded only by an extreme dirty-data sanity cap (2000 TPS).
	TPSDecodeExprSQL = `LEAST((output_tokens::DOUBLE PRECISION * 1000.0) / GREATEST(` + TPSEffectiveMsExprSQL + `::DOUBLE PRECISION, 1.0), 2000.0)`
	// TPSE2EValidSQL matches non-streaming text responses lacking TTFT as a guarded end-to-end fallback.
	TPSE2EValidSQL = `COALESCE(image_count, 0) = 0 AND COALESCE(video_count, 0) = 0 AND COALESCE(output_tokens, 0) >= 64 AND (first_token_ms IS NULL OR first_token_ms <= 0) AND duration_ms IS NOT NULL AND duration_ms >= 500`
)

// UsageAggRow holds per-account usage_logs aggregation results.
type UsageAggRow struct {
	AccountID                int64
	SuccessCount             int64
	TTFTSampleCount          int64
	TTFTAvgMs                *int
	TTFTP50Ms                *int
	TTFTP95Ms                *int
	TTFTP99Ms                *int
	DurationP50Ms            *int
	DurationP95Ms            *int
	OutputTokens             int64
	TPSSampleCount           int64
	TPSP50                   *float64
	TPSOutputTokens          int64
	TPSDecodeMs              int64
	E2ETPSSampleCount        int64
	E2ETPSOutputTokens       int64
	E2ETPSDurationMs         int64
	InputTokens              int64
	CacheReadTokens          int64
	CacheCreationTokens      int64
	CacheEligibleRequests    int64
	CacheEligibleInputTokens int64
	CacheHitRequests         int64
}

// ErrorAggRow holds per-account ops_error_logs MECE counts and latest error metadata.
type ErrorAggRow struct {
	AccountID               int64
	ErrorCount              int64
	RecoveredFailoverCount  int64
	ClientVisibleErrorCount int64
	ErrorTimeoutCount       int64
	Error429Count           int64
	ErrorAuthCount          int64
	Error5xxCount           int64
	ErrorOther4xxCount      int64
	ErrorOtherCount         int64
	ExemptErrorCount        int64
	LastErrorAt             *time.Time
	LastErrorStatus         *int
	LastErrorType           string
	LastErrorRecovered      bool
	LastErrorSummary        string
}

// AccountRuntimeRow holds live account status and metadata from accounts table.
type AccountRuntimeRow struct {
	ID                      int64
	Name                    string
	Platform                string
	Type                    string
	Status                  string
	Priority                int
	Schedulable             bool
	ErrorMessage            *string
	RateLimitResetAt        *time.Time
	OverloadUntil           *time.Time
	TempUnschedulableUntil  *time.Time
	TempUnschedulableReason *string
	LastUsedAt              *time.Time
	IsDeleted               bool
	Concurrency             int
	ConcurrencyKnown        bool
}

// TimeseriesUsageBucket holds per-bucket usage_logs stats.
type TimeseriesUsageBucket struct {
	BucketIndex         int
	SuccessCount        int64
	TTFTAvgMs           *int
	TTFTP50Ms           *int
	TTFTP95Ms           *int
	OutputTokens        int64
	TPSSampleCount      int64
	TPSP50              *float64
	TPSOutputTokens     int64
	TPSDecodeMs         int64
	E2ETPSSampleCount   int64
	E2ETPSOutputTokens  int64
	E2ETPSDurationMs    int64
	InputTokens         int64
	CacheReadTokens     int64
	CacheCreationTokens int64
}

// TimeseriesErrorBucket holds per-bucket ops_error_logs stats.
type TimeseriesErrorBucket struct {
	BucketIndex            int
	ErrorCount             int64
	RecoveredFailoverCount int64
	ExemptErrorCount       int64
}

// ModelUsageRow holds per-model usage_logs stats for an account.
type ModelUsageRow struct {
	Model                 string
	SuccessCount          int64
	TTFTSampleCount       int64
	TTFTAvgMs             *int
	TTFTP50Ms             *int
	TTFTP95Ms             *int
	OutputTokens          int64
	TPSSampleCount        int64
	TPSP50                *float64
	TPSOutputTokens       int64
	TPSDecodeMs           int64
	E2ETPSSampleCount     int64
	E2ETPSOutputTokens    int64
	E2ETPSDurationMs      int64
	InputTokens           int64
	CacheReadTokens       int64
	CacheCreationTokens   int64
	CacheEligibleRequests int64
}

// ModelErrorRow holds per-model error counts for an account.
type ModelErrorRow struct {
	VisibleErrorCount, RecoveredErrorCount int64
	Model                                  string
	ErrorCount                             int64
	ExemptErrorCount                       int64
}

type exemptNonUpstreamCtxKey struct{}

// withExemptNonUpstream attaches the effective exempt_non_upstream flag to ctx so PostgresRepo
// SQL queries apply (is_exempt AND $N::BOOL) accurately without breaking the Repository interface.
func withExemptNonUpstream(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, exemptNonUpstreamCtxKey{}, enabled)
}

// exemptNonUpstreamFromCtx returns the exempt_non_upstream policy from ctx (defaults to true).
func exemptNonUpstreamFromCtx(ctx context.Context) bool {
	if ctx == nil {
		return true
	}
	if v, ok := ctx.Value(exemptNonUpstreamCtxKey{}).(bool); ok {
		return v
	}
	return true
}

// Repository defines all read-only PostgreSQL telemetry queries.
type Repository interface {
	Ping(ctx context.Context) error
	IsOpsMonitoringEnabled(ctx context.Context) (bool, error)
	QueryAccountsRuntime(ctx context.Context, accountIDs []int64) (map[int64]AccountRuntimeRow, error)
	QueryUsageBatch(ctx context.Context, accountIDs []int64, start, end time.Time) (map[int64]UsageAggRow, error)
	QueryErrorsBatch(ctx context.Context, accountIDs []int64, start, end time.Time, includeRecovered bool) (map[int64]ErrorAggRow, error)
	QueryTimeseriesUsage(ctx context.Context, accountID int64, start, end time.Time, bucketSeconds int64) ([]TimeseriesUsageBucket, error)
	QueryTimeseriesErrors(ctx context.Context, accountID int64, start, end time.Time, bucketSeconds int64, includeRecovered bool) ([]TimeseriesErrorBucket, error)
	QueryErrorBreakdown(ctx context.Context, accountID int64, start, end time.Time, includeRecovered bool) ([]ErrorBreakdownItem, error)
	QueryModelUsage(ctx context.Context, accountID int64, start, end time.Time) ([]ModelUsageRow, error)
	QueryModelErrors(ctx context.Context, accountID int64, start, end time.Time, includeRecovered bool) ([]ModelErrorRow, error)
	QueryRecentErrors(ctx context.Context, accountID int64, start, end time.Time, includeRecovered bool, limit int) ([]RecentErrorItem, error)
}

// AccountDetailErrorsBundle holds all 5 error-derived sections of AccountDetail computed in a single CTE scan.
type AccountDetailErrorsBundle struct {
	Summary    ErrorAggRow
	Timeseries []TimeseriesErrorBucket
	Breakdown  []ErrorBreakdownItem
	Models     []ModelErrorRow
	Recent     []RecentErrorItem
}

// AccountDetailUsageBundle holds all 3 usage-derived sections of AccountDetail computed in a single usage_logs scan.
type AccountDetailUsageBundle struct {
	Summary    UsageAggRow
	Timeseries []TimeseriesUsageBucket
	Models     []ModelUsageRow
}

// accountDetailErrorsProvider is an optional capability interface implemented by PostgresRepo to
// consolidate the 5 account-detail error queries into a single classifiedEventsCTE scan.
type accountDetailErrorsProvider interface {
	QueryAccountDetailErrors(ctx context.Context, accountID int64, start, end time.Time, bucketSeconds int64, includeRecovered bool, recentLimit int) (*AccountDetailErrorsBundle, error)
}

// accountDetailUsageProvider is an optional capability interface implemented by PostgresRepo to
// consolidate the 3 account-detail usage queries into a single materialized usage_logs scan.
type accountDetailUsageProvider interface {
	QueryAccountDetailUsage(ctx context.Context, accountID int64, start, end time.Time, bucketSeconds int64) (*AccountDetailUsageBundle, error)
}

// PostgresRepo executes strictly read-only queries against Sub2API's PostgreSQL database.
type PostgresRepo struct {
	pool     *pgxpool.Pool
	bulkhead *PGBulkhead
}

// NewReadOnlyPool creates a pgxpool with default_transaction_read_only=on and statement_timeout=3000ms.
func NewReadOnlyPool(ctx context.Context, dsn string, maxConns, minConns int32) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database DSN: %w", err)
	}
	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	// STRICT RED LINE: enforce read-only sessions and 3s statement timeout on every connection.
	poolCfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = "3000"
	poolCfg.ConnConfig.RuntimeParams["application_name"] = "sub2api-plugin-host"
	poolCfg.ConnConfig.ConnectTimeout = 3 * time.Second

	if maxConns > 0 {
		poolCfg.MaxConns = maxConns
	}
	if minConns >= 0 {
		poolCfg.MinConns = minConns
	}
	poolCfg.MaxConnLifetime = 30 * time.Minute
	poolCfg.MaxConnIdleTime = 5 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("init read-only pgxpool: %w", err)
	}
	return pool, nil
}

// NewPostgresRepo wraps a read-only pgxpool with a leaf-level concurrency bulkhead.
func NewPostgresRepo(pool *pgxpool.Pool) *PostgresRepo {
	var maxConns int32
	if pool != nil && pool.Config() != nil {
		maxConns = pool.Config().MaxConns
	}
	return &PostgresRepo{
		pool:     pool,
		bulkhead: NewPGBulkhead(pool, maxConns),
	}
}

// Pool exposes the underlying strictly read-only pgxpool for incremental extension repos.
func (r *PostgresRepo) Pool() *pgxpool.Pool {
	return r.pool
}

// Bulkhead exposes the shared leaf-level PG bulkhead for extension repositories and diagnostics.
func (r *PostgresRepo) Bulkhead() *PGBulkhead {
	if r == nil {
		return nil
	}
	return r.bulkhead
}

// Diagnostics returns point-in-time read-only pool and OLAP bulkhead telemetry.
func (r *PostgresRepo) Diagnostics(now time.Time) DBDiagnostics {
	if r == nil || r.bulkhead == nil {
		return DBDiagnostics{}
	}
	return r.bulkhead.Diagnostics(now)
}

func (r *PostgresRepo) query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if r.bulkhead != nil {
		return r.bulkhead.Query(ctx, sql, args...)
	}
	return r.pool.Query(ctx, sql, args...)
}

func (r *PostgresRepo) queryRowScan(ctx context.Context, sql string, args []any, dest ...any) error {
	if r.bulkhead != nil {
		return r.bulkhead.QueryRowScan(ctx, sql, args, dest...)
	}
	return r.pool.QueryRow(ctx, sql, args...).Scan(dest...)
}

func (r *PostgresRepo) Ping(ctx context.Context) error {
	var one int
	return r.queryRowScan(WithPGClass(ctx, PGClassRealTime), "SELECT 1", nil, &one)
}

func (r *PostgresRepo) IsOpsMonitoringEnabled(ctx context.Context) (bool, error) {
	var val string
	err := r.queryRowScan(ctx, `SELECT value FROM settings WHERE key = 'ops_monitoring_enabled' LIMIT 1`, nil, &val)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Sub2API defaults ops_monitoring_enabled to true (fail-open).
			return true, nil
		}
		return true, err
	}
	v := strings.ToLower(strings.TrimSpace(val))
	switch v {
	case "false", "0", "off", "no":
		return false, nil
	default:
		return true, nil
	}
}

func (r *PostgresRepo) QueryAccountsRuntime(ctx context.Context, accountIDs []int64) (map[int64]AccountRuntimeRow, error) {
	out := make(map[int64]AccountRuntimeRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	const q = `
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
WHERE id = ANY($1)
  AND deleted_at IS NULL`

	rows, err := r.query(ctx, q, accountIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row AccountRuntimeRow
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
		out[row.ID] = row
	}
	return out, rows.Err()
}

func (r *PostgresRepo) QueryUsageBatch(ctx context.Context, accountIDs []int64, start, end time.Time) (map[int64]UsageAggRow, error) {
	out := make(map[int64]UsageAggRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	const q = `
SELECT
  account_id,
  COUNT(*) AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  ROUND((percentile_cont(0.99) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p99_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
  COUNT(*) FILTER (WHERE ` + TPSDecodeValidSQL + `) AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + TPSDecodeExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + TPSE2EValidSQL + `) AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens,
  COUNT(*) FILTER (WHERE (GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0) AS cache_eligible_requests,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE (GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0), 0)::BIGINT AS cache_eligible_input_tokens,
  COUNT(*) FILTER (WHERE COALESCE(cache_read_tokens, 0) > 0) AS cache_hit_requests
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id`

	rows, err := r.query(ctx, q, accountIDs, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row UsageAggRow
		if err := rows.Scan(
			&row.AccountID,
			&row.SuccessCount,
			&row.TTFTSampleCount,
			&row.TTFTAvgMs,
			&row.TTFTP50Ms,
			&row.TTFTP95Ms,
			&row.TTFTP99Ms,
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
			&row.CacheHitRequests,
		); err != nil {
			return nil, err
		}
		out[row.AccountID] = row
	}
	return out, rows.Err()
}

// ClassifiedEventsCTE is exported so extension repositories reuse the exact single-source-of-truth
// MECE 6-bucket + multi-hop failover CTE without SQL duplication.
const ClassifiedEventsCTE = classifiedEventsCTE

// classifiedEventsCTE is the single-source-of-truth SQL CTE implementing multi-hop failover
// expansion via LATERAL jsonb_array_elements, MECE 6-bucket error classification, and
// production-calibrated non-upstream error exemption (1:1 parity with ClassifyErrorPolicy).
// Parameters:
//
//	$1: account_ids (BIGINT[])
//	$2: window_start (TIMESTAMPTZ)
//	$3: window_end (TIMESTAMPTZ)
//	$4: include_recovered (BOOL)
const classifiedEventsCTE = `
WITH raw_events AS (
  SELECT
    o.id AS log_id,
    CASE
      WHEN (ev->>'account_id') ~ '^0*[0-9]{1,19}$' THEN
        CASE
          WHEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::NUMERIC <= 9223372036854775807
          THEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::BIGINT
          ELSE 0
        END
      ELSE 0
    END AS account_id,
    COALESCE(
      CASE
        WHEN (ev->>'upstream_status_code') ~ '^0*[0-9]{1,4}$'
        THEN COALESCE(NULLIF(ltrim(ev->>'upstream_status_code', '0'), ''), '0')::INT
        ELSE NULL
      END,
      o.upstream_status_code,
      o.status_code,
      0
    ) AS err_status,
    COALESCE(NULLIF(ev->>'kind', ''), '') AS err_kind,
    COALESCE(NULLIF(ev->>'stage', ''), '') AS err_stage,
    COALESCE(o.error_phase, '') AS err_phase,
    COALESCE(NULLIF(o.error_type, ''), NULLIF(ev->>'kind', ''), 'upstream_error') AS err_type,
    COALESCE(o.error_owner, '') AS err_owner,
    COALESCE(NULLIF(ev->>'message', ''), NULLIF(ev->>'detail', ''), NULLIF(o.upstream_error_message, ''), NULLIF(o.error_message, ''), NULLIF(o.upstream_error_detail, ''), '') AS err_msg,
    concat_ws(' ',
      NULLIF(ev->>'message', ''),
      NULLIF(ev->>'detail', ''),
      NULLIF(o.upstream_error_message, ''),
      CASE WHEN COALESCE(ev->>'message', '') = '' AND COALESCE(ev->>'detail', '') = ''
        THEN NULLIF(o.upstream_error_detail, '') ELSE NULL END,
      NULLIF(o.error_message, '')
    ) AS err_match_text,
    (COALESCE(o.status_code, 0) < 400) AS is_recovered,
    COALESCE(o.network_error_type, '') AS net_err_type,
    COALESCE(NULLIF(o.model, ''), 'unknown') AS model,
    COALESCE(o.request_id, '') AS request_id,
    o.created_at
  FROM ops_error_logs o
  CROSS JOIN LATERAL jsonb_array_elements(o.upstream_errors) AS ev
  WHERE o.created_at >= $2 AND o.created_at < $3
    AND ($4::BOOL = true OR COALESCE(o.status_code, 0) >= 400)
    AND o.upstream_errors IS NOT NULL
    AND jsonb_typeof(o.upstream_errors) = 'array'
    AND jsonb_array_length(o.upstream_errors) > 0
    AND COALESCE(o.is_count_tokens, false) = false
    AND NOT (COALESCE(o.is_business_limited, false) = true AND COALESCE(o.error_owner, '') = 'client')
    AND (
      CASE
        WHEN (ev->>'account_id') ~ '^0*[0-9]{1,19}$' THEN
          CASE
            WHEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::NUMERIC <= 9223372036854775807
            THEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::BIGINT
            ELSE NULL
          END
        ELSE NULL
      END
    ) = ANY($1)

  UNION ALL

  SELECT
    o.id AS log_id,
    o.account_id,
    COALESCE(o.upstream_status_code, o.status_code, 0) AS err_status,
    '' AS err_kind,
    '' AS err_stage,
    COALESCE(o.error_phase, '') AS err_phase,
    COALESCE(NULLIF(o.error_type, ''), 'error') AS err_type,
    COALESCE(o.error_owner, '') AS err_owner,
    COALESCE(NULLIF(o.upstream_error_message, ''), NULLIF(o.error_message, ''), NULLIF(o.upstream_error_detail, ''), '') AS err_msg,
    concat_ws(' ',
      NULLIF(o.upstream_error_message, ''),
      NULLIF(o.upstream_error_detail, ''),
      NULLIF(o.error_message, '')
    ) AS err_match_text,
    (COALESCE(o.status_code, 0) < 400) AS is_recovered,
    COALESCE(o.network_error_type, '') AS net_err_type,
    COALESCE(NULLIF(o.model, ''), 'unknown') AS model,
    COALESCE(o.request_id, '') AS request_id,
    o.created_at
  FROM ops_error_logs o
  WHERE o.created_at >= $2 AND o.created_at < $3
    AND o.account_id = ANY($1)
    AND (o.upstream_errors IS NULL OR jsonb_typeof(o.upstream_errors) <> 'array' OR jsonb_array_length(o.upstream_errors) = 0)
    AND COALESCE(o.status_code, 0) >= 400
    AND COALESCE(o.is_count_tokens, false) = false
    AND NOT (COALESCE(o.is_business_limited, false) = true AND COALESCE(o.error_owner, '') = 'client')
),
categorized AS (
  SELECT
    *,
    CASE
      WHEN err_status IN (408, 504, 524)
        OR err_kind IN ('request_error', 'first_output_timeout')
        OR net_err_type <> ''
        THEN 'timeout'
      WHEN err_status = 429 OR err_type = 'rate_limit_error'
        THEN '429'
      WHEN err_status = 403
        AND (
          lower(err_match_text) ~ '(\yerror[[:space:]]*code:[[:space:]]*(1010|1020)\y|blocked access based on your browser''?s signature)'
          OR err_kind IN ('stream_failed_after_output', 'stream_failed')
          OR (
            err_stage <> 'account_auth'
            AND err_phase <> 'account_auth'
            AND err_kind <> 'credential_failover'
            AND err_type NOT IN ('authentication_error', 'permission_error', 'forbidden_error')
            AND lower(err_match_text) ~ '` + TransientRelay403SQLPattern + `'
            AND NOT (lower(err_match_text) ~ '` + HardAuthMessageSQLPattern + `')
          )
        )
        THEN '5xx'
      WHEN err_status IN (401, 403)
        OR err_stage = 'account_auth'
        OR err_kind = 'credential_failover'
        OR err_phase = 'account_auth'
        OR err_type IN ('authentication_error', 'permission_error', 'forbidden_error')
        THEN 'auth'
      WHEN (err_status IN (0, 200, 502, 503)
          AND lower(err_match_text) ~ '` + TimeoutMessageSQLPattern + `')
        OR (err_status = 499
          AND lower(err_match_text) ~ '` + Timeout499MessageSQLPattern + `')
        THEN 'timeout'
      WHEN (err_status >= 500 AND err_status < 600)
        OR err_type IN ('overloaded_error', 'service_unavailable', 'service_unavailable_error')
        THEN '5xx'
      WHEN err_status >= 400 AND err_status < 500
        THEN '4xx'
      ELSE 'other'
    END AS err_category
  FROM raw_events
  WHERE account_id = ANY($1)
    AND ($4::BOOL = true OR is_recovered = false)
),
policy_eval AS (
  SELECT
    *,
    (
      err_category = 'auth'
      AND (
        err_stage = 'account_auth'
        OR err_kind = 'credential_failover'
        OR err_phase = 'account_auth'
        OR err_type IN ('authentication_error', 'permission_error', 'forbidden_error')
        OR lower(err_match_text) ~ '` + HardAuthMessageSQLPattern + `'
      )
    ) AS is_hard_auth,
    CASE
      WHEN lower(err_match_text) ~ '` + BalanceInsufficientSQLPattern + `'
        THEN 'balance_insufficient'
      WHEN err_status IN (400, 404)
        AND lower(err_match_text) ~ '` + ModelUnsupportedSQLPattern + `'
        THEN 'model_unsupported'
      WHEN err_status IN (400, 403, 502)
        AND lower(err_match_text) ~ '(usage policy|flagged as potentially violating|内容审计命中风险规则|违反了我们的内容政策|违反了关于潜在欺诈|i''m sorry, i can''t help with that request|cyber_policy)'
        THEN 'content_policy'
      WHEN (err_status IN (400, 403, 413, 422, 502)
          AND lower(err_match_text) ~ '(encrypted (function output )?content.*could not be (verified|decrypted|decoded)|cannot prove ownership of opaque conversation state|function_call_output requires item_reference|invalid .*signature.*thinking|does not support top-level tool|does not support.*temperature|does not support.*prefill|invalid type for ''input''|one of "input" or "previous_response_id"|string should have at least|invalid json request body|request payload is too large|model is required|image data is invalid|mask/markup 暂不支持|context_length_exceeded|maximum context length|too many tokens|invalid value:)')
        OR (lower(btrim(err_owner)) = 'client'
          AND err_category NOT IN ('timeout', 'auth', '429', '5xx'))
        THEN 'client_invalid_request'
      WHEN err_category = '4xx'
        AND err_status >= 400 AND err_status < 500
        AND err_status NOT IN (401, 403, 408, 429)
        THEN 'client_4xx'
      ELSE ''
    END AS exempt_reason
  FROM categorized
),
classified AS (
  SELECT DISTINCT ON (log_id, account_id)
    *,
    (exempt_reason <> '') AS is_exempt
  FROM policy_eval
  ORDER BY
    log_id,
    account_id,
    (exempt_reason <> '') ASC,
    CASE err_category
      WHEN 'auth' THEN 1
      WHEN 'timeout' THEN 2
      WHEN '5xx' THEN 3
      WHEN '429' THEN 4
      WHEN 'other' THEN 5
      ELSE 6
    END ASC
)`

func (r *PostgresRepo) QueryErrorsBatch(ctx context.Context, accountIDs []int64, start, end time.Time, includeRecovered bool) (map[int64]ErrorAggRow, error) {
	out := make(map[int64]ErrorAggRow, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	exemptEnabled := exemptNonUpstreamFromCtx(ctx)

	const suffix = `,
agg AS (
  SELECT
    account_id,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL)) AS error_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND is_recovered) AS recovered_failover_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND NOT is_recovered) AS client_visible_error_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = 'timeout') AS error_timeout_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = '429') AS error_429_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = 'auth') AS error_auth_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = '5xx') AS error_5xx_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = '4xx') AS error_other_4xx_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND err_category = 'other') AS error_other_count,
    COUNT(*) FILTER (WHERE is_exempt AND $5::BOOL) AS exempt_error_count
  FROM classified
  GROUP BY account_id
),
latest AS (
  SELECT DISTINCT ON (account_id)
    account_id,
    created_at,
    err_status,
    err_type,
    is_recovered,
    err_msg
  FROM classified
  WHERE NOT (is_exempt AND $5::BOOL)
  ORDER BY account_id, created_at DESC
)
SELECT
  a.account_id,
  a.error_count,
  a.recovered_failover_count,
  a.client_visible_error_count,
  a.error_timeout_count,
  a.error_429_count,
  a.error_auth_count,
  a.error_5xx_count,
  a.error_other_4xx_count,
  a.error_other_count,
  a.exempt_error_count,
  l.created_at,
  l.err_status,
  COALESCE(l.err_type, ''),
  COALESCE(l.is_recovered, false),
  COALESCE(l.err_msg, '')
FROM agg a
LEFT JOIN latest l ON l.account_id = a.account_id`

	rows, err := r.query(ctx, classifiedEventsCTE+suffix, accountIDs, start, end, includeRecovered, exemptEnabled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row ErrorAggRow
		if err := rows.Scan(
			&row.AccountID,
			&row.ErrorCount,
			&row.RecoveredFailoverCount,
			&row.ClientVisibleErrorCount,
			&row.ErrorTimeoutCount,
			&row.Error429Count,
			&row.ErrorAuthCount,
			&row.Error5xxCount,
			&row.ErrorOther4xxCount,
			&row.ErrorOtherCount,
			&row.ExemptErrorCount,
			&row.LastErrorAt,
			&row.LastErrorStatus,
			&row.LastErrorType,
			&row.LastErrorRecovered,
			&row.LastErrorSummary,
		); err != nil {
			return nil, err
		}
		out[row.AccountID] = row
	}
	return out, rows.Err()
}

func (r *PostgresRepo) QueryTimeseriesUsage(ctx context.Context, accountID int64, start, end time.Time, bucketSeconds int64) ([]TimeseriesUsageBucket, error) {
	const q = `
SELECT
  FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / $4)::INT AS bucket_idx,
  COUNT(*) AS success_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
  COUNT(*) FILTER (WHERE ` + TPSDecodeValidSQL + `) AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + TPSDecodeExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + TPSE2EValidSQL + `) AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens
FROM usage_logs
WHERE account_id = $1
  AND created_at >= $2 AND created_at < $3
GROUP BY bucket_idx
ORDER BY bucket_idx ASC`

	rows, err := r.query(ctx, q, accountID, start, end, bucketSeconds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TimeseriesUsageBucket
	for rows.Next() {
		var b TimeseriesUsageBucket
		if err := rows.Scan(
			&b.BucketIndex,
			&b.SuccessCount,
			&b.TTFTAvgMs,
			&b.TTFTP50Ms,
			&b.TTFTP95Ms,
			&b.OutputTokens,
			&b.TPSSampleCount,
			&b.TPSP50,
			&b.TPSOutputTokens,
			&b.TPSDecodeMs,
			&b.E2ETPSSampleCount,
			&b.E2ETPSOutputTokens,
			&b.E2ETPSDurationMs,
			&b.InputTokens,
			&b.CacheReadTokens,
			&b.CacheCreationTokens,
		); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *PostgresRepo) QueryTimeseriesErrors(ctx context.Context, accountID int64, start, end time.Time, bucketSeconds int64, includeRecovered bool) ([]TimeseriesErrorBucket, error) {
	exemptEnabled := exemptNonUpstreamFromCtx(ctx)
	const suffix = `
SELECT
  FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / $5)::INT AS bucket_idx,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL)) AS error_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND is_recovered) AS recovered_failover_count,
  COUNT(*) FILTER (WHERE is_exempt AND $6::BOOL) AS exempt_error_count
FROM classified
GROUP BY bucket_idx
ORDER BY bucket_idx ASC`

	rows, err := r.query(ctx, classifiedEventsCTE+suffix, []int64{accountID}, start, end, includeRecovered, bucketSeconds, exemptEnabled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TimeseriesErrorBucket
	for rows.Next() {
		var b TimeseriesErrorBucket
		if err := rows.Scan(&b.BucketIndex, &b.ErrorCount, &b.RecoveredFailoverCount, &b.ExemptErrorCount); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *PostgresRepo) QueryErrorBreakdown(ctx context.Context, accountID int64, start, end time.Time, includeRecovered bool) ([]ErrorBreakdownItem, error) {
	exemptEnabled := exemptNonUpstreamFromCtx(ctx)
	const suffix = `
SELECT
  err_category,
  err_status,
  err_type,
  (is_exempt AND $5::BOOL) AS eff_exempt,
  CASE WHEN $5::BOOL THEN exempt_reason ELSE '' END AS eff_exempt_reason,
  COUNT(*) AS cnt,
  COUNT(*) FILTER (WHERE is_recovered) AS recovered_cnt
FROM classified
GROUP BY
  err_category,
  err_status,
  err_type,
  (is_exempt AND $5::BOOL),
  CASE WHEN $5::BOOL THEN exempt_reason ELSE '' END
ORDER BY eff_exempt ASC, cnt DESC, err_status ASC
LIMIT 50`

	rows, err := r.query(ctx, classifiedEventsCTE+suffix, []int64{accountID}, start, end, includeRecovered, exemptEnabled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ErrorBreakdownItem, 0)
	for rows.Next() {
		var item ErrorBreakdownItem
		if err := rows.Scan(&item.Category, &item.StatusCode, &item.ErrorType, &item.Exempt, &item.ExemptReason, &item.Count, &item.RecoveredCount); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *PostgresRepo) QueryModelUsage(ctx context.Context, accountID int64, start, end time.Time) ([]ModelUsageRow, error) {
	const q = `
SELECT
  COALESCE(NULLIF(model, ''), 'unknown') AS model_name,
  COUNT(*) AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
  COUNT(*) FILTER (WHERE ` + TPSDecodeValidSQL + `) AS tps_sample_count,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + TPSDecodeExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
  COALESCE(SUM(` + TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
  COUNT(*) FILTER (WHERE ` + TPSE2EValidSQL + `) AS e2e_tps_sample_count,
  COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
  COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
  COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens,
  COUNT(*) FILTER (WHERE (GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0) AS cache_eligible_requests
FROM usage_logs
WHERE account_id = $1
  AND created_at >= $2 AND created_at < $3
GROUP BY model_name`

	rows, err := r.query(ctx, q, accountID, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ModelUsageRow
	for rows.Next() {
		var item ModelUsageRow
		if err := rows.Scan(
			&item.Model,
			&item.SuccessCount,
			&item.TTFTSampleCount,
			&item.TTFTAvgMs,
			&item.TTFTP50Ms,
			&item.TTFTP95Ms,
			&item.OutputTokens,
			&item.TPSSampleCount,
			&item.TPSP50,
			&item.TPSOutputTokens,
			&item.TPSDecodeMs,
			&item.E2ETPSSampleCount,
			&item.E2ETPSOutputTokens,
			&item.E2ETPSDurationMs,
			&item.InputTokens,
			&item.CacheReadTokens,
			&item.CacheCreationTokens,
			&item.CacheEligibleRequests,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *PostgresRepo) QueryModelErrors(ctx context.Context, accountID int64, start, end time.Time, includeRecovered bool) ([]ModelErrorRow, error) {
	exemptEnabled := exemptNonUpstreamFromCtx(ctx)
	const suffix = `
SELECT
  model,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND ($6::BOOL OR NOT is_recovered)) AS error_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND NOT is_recovered) AS visible_error_count,
  COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND is_recovered) AS recovered_error_count,
  COUNT(*) FILTER (WHERE is_exempt AND $5::BOOL AND ($6::BOOL OR NOT is_recovered)) AS exempt_error_count
FROM classified
GROUP BY model`

	rows, err := r.query(ctx, classifiedEventsCTE+suffix, []int64{accountID}, start, end, true, exemptEnabled, includeRecovered)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ModelErrorRow
	for rows.Next() {
		var item ModelErrorRow
		if err := rows.Scan(&item.Model, &item.ErrorCount, &item.VisibleErrorCount, &item.RecoveredErrorCount, &item.ExemptErrorCount); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *PostgresRepo) QueryRecentErrors(ctx context.Context, accountID int64, start, end time.Time, includeRecovered bool, limit int) ([]RecentErrorItem, error) {
	if limit <= 0 {
		limit = 20
	}
	exemptEnabled := exemptNonUpstreamFromCtx(ctx)
	const suffix = `
SELECT
  created_at,
  request_id,
  model,
  err_status,
  err_category,
  err_type,
  is_recovered,
  (is_exempt AND $6::BOOL) AS eff_exempt,
  CASE WHEN $6::BOOL THEN exempt_reason ELSE '' END AS eff_exempt_reason,
  err_msg
FROM classified
ORDER BY created_at DESC
LIMIT $5`

	rows, err := r.query(ctx, classifiedEventsCTE+suffix, []int64{accountID}, start, end, includeRecovered, limit, exemptEnabled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]RecentErrorItem, 0, limit)
	for rows.Next() {
		var (
			createdAt time.Time
			item      RecentErrorItem
			msg       string
		)
		if err := rows.Scan(
			&createdAt,
			&item.RequestID,
			&item.Model,
			&item.StatusCode,
			&item.ErrorCategory,
			&item.ErrorType,
			&item.RecoveredByFailover,
			&item.Exempt,
			&item.ExemptReason,
			&msg,
		); err != nil {
			return nil, err
		}
		item.OccurredAt = createdAt.UTC().Format(time.RFC3339)
		item.Message = SanitizeAndTruncate(msg, 300)
		out = append(out, item)
	}
	return out, rows.Err()
}

var (
	_ Repository                  = (*PostgresRepo)(nil)
	_ accountDetailErrorsProvider = (*PostgresRepo)(nil)
	_ accountDetailUsageProvider  = (*PostgresRepo)(nil)
)

// Keep recovered events for model flags even when excluded from the legacy
// detail projections. $4 includes both kinds in the shared scan, $8 controls totals.
const accountDetailErrorsSQL = classifiedEventsCTE + `,
summary_agg AS (
  SELECT
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL)) AS error_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND is_recovered) AS recovered_failover_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND NOT is_recovered) AS client_visible_error_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND err_category = 'timeout') AS error_timeout_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND err_category = '429') AS error_429_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND err_category = 'auth') AS error_auth_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND err_category = '5xx') AS error_5xx_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND err_category = '4xx') AS error_other_4xx_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND err_category = 'other') AS error_other_count,
    COUNT(*) FILTER (WHERE is_exempt AND $6::BOOL) AS exempt_error_count
  FROM classified
  WHERE $8::BOOL OR NOT is_recovered
),
latest_err AS (
  SELECT
    created_at,
    err_status,
    err_type,
    is_recovered,
    err_msg
  FROM classified
  WHERE ($8::BOOL OR NOT is_recovered) AND NOT (is_exempt AND $6::BOOL)
  ORDER BY created_at DESC
  LIMIT 1
),
ts_agg AS (
  SELECT
    FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / $5)::INT AS bucket_idx,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL)) AS error_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND is_recovered) AS recovered_failover_count,
    COUNT(*) FILTER (WHERE is_exempt AND $6::BOOL) AS exempt_error_count
  FROM classified
  WHERE $8::BOOL OR NOT is_recovered
  GROUP BY bucket_idx
  ORDER BY bucket_idx ASC
),
breakdown_agg AS (
  SELECT
    err_category,
    err_status,
    err_type,
    (is_exempt AND $6::BOOL) AS eff_exempt,
    CASE WHEN $6::BOOL THEN exempt_reason ELSE '' END AS eff_exempt_reason,
    COUNT(*) AS cnt,
    COUNT(*) FILTER (WHERE is_recovered) AS recovered_cnt
  FROM classified
  WHERE $8::BOOL OR NOT is_recovered
  GROUP BY
    err_category,
    err_status,
    err_type,
    (is_exempt AND $6::BOOL),
    CASE WHEN $6::BOOL THEN exempt_reason ELSE '' END
  ORDER BY eff_exempt ASC, cnt DESC, err_status ASC
  LIMIT 50
),
model_agg AS (
  SELECT
    model,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND ($8::BOOL OR NOT is_recovered)) AS error_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND NOT is_recovered) AS visible_error_count,
    COUNT(*) FILTER (WHERE NOT (is_exempt AND $6::BOOL) AND is_recovered) AS recovered_error_count,
    COUNT(*) FILTER (WHERE is_exempt AND $6::BOOL AND ($8::BOOL OR NOT is_recovered)) AS exempt_error_count
  FROM classified
  GROUP BY model
),
recent_agg AS (
  SELECT
    created_at,
    request_id,
    model,
    err_status,
    err_category,
    err_type,
    is_recovered,
    (is_exempt AND $6::BOOL) AS eff_exempt,
    CASE WHEN $6::BOOL THEN exempt_reason ELSE '' END AS eff_exempt_reason,
    err_msg
  FROM classified
  WHERE $8::BOOL OR NOT is_recovered
  ORDER BY created_at DESC
  LIMIT $7
)
SELECT
  jsonb_build_object(
    'error_count', s.error_count,
    'recovered_failover_count', s.recovered_failover_count,
    'client_visible_error_count', s.client_visible_error_count,
    'error_timeout_count', s.error_timeout_count,
    'error_429_count', s.error_429_count,
    'error_auth_count', s.error_auth_count,
    'error_5xx_count', s.error_5xx_count,
    'error_other_4xx_count', s.error_other_4xx_count,
    'error_other_count', s.error_other_count,
    'exempt_error_count', s.exempt_error_count,
    'last_error_at', to_char(l.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    'last_error_status', l.err_status,
    'last_error_type', COALESCE(l.err_type, ''),
    'last_error_recovered', COALESCE(l.is_recovered, false),
    'last_error_summary', COALESCE(l.err_msg, '')
  ) AS summary_json,
  COALESCE((SELECT jsonb_agg(to_jsonb(t) ORDER BY t.bucket_idx ASC) FROM ts_agg t), '[]'::jsonb) AS ts_json,
  COALESCE((SELECT jsonb_agg(
    jsonb_build_object(
      'category', b.err_category,
      'status_code', b.err_status,
      'error_type', b.err_type,
      'count', b.cnt,
      'recovered_count', b.recovered_cnt,
      'exempt', b.eff_exempt,
      'exempt_reason', b.eff_exempt_reason
    ) ORDER BY b.eff_exempt ASC, b.cnt DESC, b.err_status ASC
  ) FROM breakdown_agg b), '[]'::jsonb) AS breakdown_json,
  COALESCE((SELECT jsonb_agg(to_jsonb(m)) FROM model_agg m), '[]'::jsonb) AS model_json,
  COALESCE((SELECT jsonb_agg(
    jsonb_build_object(
      'created_at', to_char(r.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
      'request_id', r.request_id,
      'model', r.model,
      'status_code', r.err_status,
      'error_category', r.err_category,
      'error_type', r.err_type,
      'recovered_by_failover', r.is_recovered,
      'exempt', r.eff_exempt,
      'exempt_reason', r.eff_exempt_reason,
      'message', r.err_msg
    ) ORDER BY r.created_at DESC
  ) FROM recent_agg r), '[]'::jsonb) AS recent_json
FROM summary_agg s
LEFT JOIN latest_err l ON true`

const accountDetailUsageSQL = `
WITH base_usage AS MATERIALIZED (
  SELECT
    created_at,
    COALESCE(NULLIF(model, ''), 'unknown') AS model_name,
    first_token_ms,
    duration_ms,
    image_count,
    video_count,
    output_tokens,
    input_tokens,
    cache_read_tokens,
    cache_creation_tokens
  FROM usage_logs
  WHERE account_id = $1
    AND created_at >= $2 AND created_at < $3
),
summary_agg AS (
  SELECT
    COUNT(*) AS success_count,
    COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
    ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
    ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
    ROUND((percentile_cont(0.99) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p99_ms,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
    ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
    COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
    COUNT(*) FILTER (WHERE ` + TPSDecodeValidSQL + `) AS tps_sample_count,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + TPSDecodeExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
    COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
    COALESCE(SUM(` + TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
    COUNT(*) FILTER (WHERE ` + TPSE2EValidSQL + `) AS e2e_tps_sample_count,
    COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
    COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
    COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
    COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
    COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens,
    COUNT(*) FILTER (WHERE (GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0) AS cache_eligible_requests,
    COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE (GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0), 0)::BIGINT AS cache_eligible_input_tokens,
    COUNT(*) FILTER (WHERE COALESCE(cache_read_tokens, 0) > 0) AS cache_hit_requests
  FROM base_usage
),
ts_agg AS (
  SELECT
    FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / $4)::INT AS bucket_idx,
    COUNT(*) AS success_count,
    ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
    ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
    COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
    COUNT(*) FILTER (WHERE ` + TPSDecodeValidSQL + `) AS tps_sample_count,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + TPSDecodeExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
    COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
    COALESCE(SUM(` + TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
    COUNT(*) FILTER (WHERE ` + TPSE2EValidSQL + `) AS e2e_tps_sample_count,
    COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
    COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
    COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
    COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
    COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens
  FROM base_usage
  GROUP BY bucket_idx
  ORDER BY bucket_idx ASC
),
model_agg AS (
  SELECT
    model_name AS model,
    COUNT(*) AS success_count,
    COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
    ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
    ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
    COALESCE(SUM(GREATEST(COALESCE(output_tokens, 0), 0)), 0)::BIGINT AS output_tokens,
    COUNT(*) FILTER (WHERE ` + TPSDecodeValidSQL + `) AS tps_sample_count,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY ` + TPSDecodeExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `))::numeric, 2)::DOUBLE PRECISION AS tps_p50,
    COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_output_tokens,
    COALESCE(SUM(` + TPSEffectiveMsExprSQL + `) FILTER (WHERE ` + TPSDecodeValidSQL + `), 0)::BIGINT AS tps_decode_ms,
    COUNT(*) FILTER (WHERE ` + TPSE2EValidSQL + `) AS e2e_tps_sample_count,
    COALESCE(SUM(output_tokens::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_output_tokens,
    COALESCE(SUM(duration_ms::BIGINT) FILTER (WHERE ` + TPSE2EValidSQL + `), 0)::BIGINT AS e2e_tps_duration_ms,
    COALESCE(SUM(GREATEST(COALESCE(input_tokens, 0), 0)), 0)::BIGINT AS input_tokens,
    COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)), 0)::BIGINT AS cache_read_tokens,
    COALESCE(SUM(GREATEST(COALESCE(cache_creation_tokens, 0), 0)), 0)::BIGINT AS cache_creation_tokens,
    COUNT(*) FILTER (WHERE (GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0) AS cache_eligible_requests
  FROM base_usage
  GROUP BY model_name
)
SELECT
  to_jsonb(s) AS summary_json,
  COALESCE((SELECT jsonb_agg(to_jsonb(t) ORDER BY t.bucket_idx ASC) FROM ts_agg t), '[]'::jsonb) AS ts_json,
  COALESCE((SELECT jsonb_agg(to_jsonb(m)) FROM model_agg m), '[]'::jsonb) AS model_json
FROM summary_agg s`

type detailErrorSummaryJSON struct {
	ErrorCount              int64      `json:"error_count"`
	RecoveredFailoverCount  int64      `json:"recovered_failover_count"`
	ClientVisibleErrorCount int64      `json:"client_visible_error_count"`
	ErrorTimeoutCount       int64      `json:"error_timeout_count"`
	Error429Count           int64      `json:"error_429_count"`
	ErrorAuthCount          int64      `json:"error_auth_count"`
	Error5xxCount           int64      `json:"error_5xx_count"`
	ErrorOther4xxCount      int64      `json:"error_other_4xx_count"`
	ErrorOtherCount         int64      `json:"error_other_count"`
	ExemptErrorCount        int64      `json:"exempt_error_count"`
	LastErrorAt             *time.Time `json:"last_error_at"`
	LastErrorStatus         *int       `json:"last_error_status"`
	LastErrorType           string     `json:"last_error_type"`
	LastErrorRecovered      bool       `json:"last_error_recovered"`
	LastErrorSummary        string     `json:"last_error_summary"`
}

type detailTimeseriesErrorJSON struct {
	BucketIndex            int   `json:"bucket_idx"`
	ErrorCount             int64 `json:"error_count"`
	RecoveredFailoverCount int64 `json:"recovered_failover_count"`
	ExemptErrorCount       int64 `json:"exempt_error_count"`
}

type detailModelErrorJSON struct {
	VisibleErrorCount   int64  `json:"visible_error_count"`
	RecoveredErrorCount int64  `json:"recovered_error_count"`
	Model               string `json:"model"`
	ErrorCount          int64  `json:"error_count"`
	ExemptErrorCount    int64  `json:"exempt_error_count"`
}

type detailRecentErrorJSON struct {
	CreatedAt           time.Time `json:"created_at"`
	RequestID           string    `json:"request_id"`
	Model               string    `json:"model"`
	StatusCode          int       `json:"status_code"`
	ErrorCategory       string    `json:"error_category"`
	ErrorType           string    `json:"error_type"`
	RecoveredByFailover bool      `json:"recovered_by_failover"`
	Exempt              bool      `json:"exempt"`
	ExemptReason        string    `json:"exempt_reason"`
	Message             string    `json:"message"`
}

type detailUsageSummaryJSON struct {
	SuccessCount             int64    `json:"success_count"`
	TTFTSampleCount          int64    `json:"ttft_sample_count"`
	TTFTAvgMs                *int     `json:"ttft_avg_ms"`
	TTFTP50Ms                *int     `json:"ttft_p50_ms"`
	TTFTP95Ms                *int     `json:"ttft_p95_ms"`
	TTFTP99Ms                *int     `json:"ttft_p99_ms"`
	DurationP50Ms            *int     `json:"duration_p50_ms"`
	DurationP95Ms            *int     `json:"duration_p95_ms"`
	OutputTokens             int64    `json:"output_tokens"`
	TPSSampleCount           int64    `json:"tps_sample_count"`
	TPSP50                   *float64 `json:"tps_p50"`
	TPSOutputTokens          int64    `json:"tps_output_tokens"`
	TPSDecodeMs              int64    `json:"tps_decode_ms"`
	E2ETPSSampleCount        int64    `json:"e2e_tps_sample_count"`
	E2ETPSOutputTokens       int64    `json:"e2e_tps_output_tokens"`
	E2ETPSDurationMs         int64    `json:"e2e_tps_duration_ms"`
	InputTokens              int64    `json:"input_tokens"`
	CacheReadTokens          int64    `json:"cache_read_tokens"`
	CacheCreationTokens      int64    `json:"cache_creation_tokens"`
	CacheEligibleRequests    int64    `json:"cache_eligible_requests"`
	CacheEligibleInputTokens int64    `json:"cache_eligible_input_tokens"`
	CacheHitRequests         int64    `json:"cache_hit_requests"`
}

type detailTimeseriesUsageJSON struct {
	BucketIndex         int      `json:"bucket_idx"`
	SuccessCount        int64    `json:"success_count"`
	TTFTAvgMs           *int     `json:"ttft_avg_ms"`
	TTFTP50Ms           *int     `json:"ttft_p50_ms"`
	TTFTP95Ms           *int     `json:"ttft_p95_ms"`
	OutputTokens        int64    `json:"output_tokens"`
	TPSSampleCount      int64    `json:"tps_sample_count"`
	TPSP50              *float64 `json:"tps_p50"`
	TPSOutputTokens     int64    `json:"tps_output_tokens"`
	TPSDecodeMs         int64    `json:"tps_decode_ms"`
	E2ETPSSampleCount   int64    `json:"e2e_tps_sample_count"`
	E2ETPSOutputTokens  int64    `json:"e2e_tps_output_tokens"`
	E2ETPSDurationMs    int64    `json:"e2e_tps_duration_ms"`
	InputTokens         int64    `json:"input_tokens"`
	CacheReadTokens     int64    `json:"cache_read_tokens"`
	CacheCreationTokens int64    `json:"cache_creation_tokens"`
}

type detailModelUsageJSON struct {
	Model                 string   `json:"model"`
	SuccessCount          int64    `json:"success_count"`
	TTFTSampleCount       int64    `json:"ttft_sample_count"`
	TTFTAvgMs             *int     `json:"ttft_avg_ms"`
	TTFTP50Ms             *int     `json:"ttft_p50_ms"`
	TTFTP95Ms             *int     `json:"ttft_p95_ms"`
	OutputTokens          int64    `json:"output_tokens"`
	TPSSampleCount        int64    `json:"tps_sample_count"`
	TPSP50                *float64 `json:"tps_p50"`
	TPSOutputTokens       int64    `json:"tps_output_tokens"`
	TPSDecodeMs           int64    `json:"tps_decode_ms"`
	E2ETPSSampleCount     int64    `json:"e2e_tps_sample_count"`
	E2ETPSOutputTokens    int64    `json:"e2e_tps_output_tokens"`
	E2ETPSDurationMs      int64    `json:"e2e_tps_duration_ms"`
	InputTokens           int64    `json:"input_tokens"`
	CacheReadTokens       int64    `json:"cache_read_tokens"`
	CacheCreationTokens   int64    `json:"cache_creation_tokens"`
	CacheEligibleRequests int64    `json:"cache_eligible_requests"`
}

func decodeAccountDetailErrorsJSON(
	accountID int64,
	summaryJSON, tsJSON, breakdownJSON, modelJSON, recentJSON []byte,
) (*AccountDetailErrorsBundle, error) {
	var rawSummary detailErrorSummaryJSON
	if len(summaryJSON) > 0 {
		if err := json.Unmarshal(summaryJSON, &rawSummary); err != nil {
			return nil, fmt.Errorf("decode account detail error summary: %w", err)
		}
	}
	var rawTS []detailTimeseriesErrorJSON
	if len(tsJSON) > 0 {
		if err := json.Unmarshal(tsJSON, &rawTS); err != nil {
			return nil, fmt.Errorf("decode account detail error timeseries: %w", err)
		}
	}
	breakdown := make([]ErrorBreakdownItem, 0)
	if len(breakdownJSON) > 0 {
		if err := json.Unmarshal(breakdownJSON, &breakdown); err != nil {
			return nil, fmt.Errorf("decode account detail error breakdown: %w", err)
		}
		if breakdown == nil {
			breakdown = make([]ErrorBreakdownItem, 0)
		}
	}
	var rawModels []detailModelErrorJSON
	if len(modelJSON) > 0 {
		if err := json.Unmarshal(modelJSON, &rawModels); err != nil {
			return nil, fmt.Errorf("decode account detail error models: %w", err)
		}
	}
	var rawRecent []detailRecentErrorJSON
	if len(recentJSON) > 0 {
		if err := json.Unmarshal(recentJSON, &rawRecent); err != nil {
			return nil, fmt.Errorf("decode account detail recent errors: %w", err)
		}
	}

	ts := make([]TimeseriesErrorBucket, len(rawTS))
	for i, b := range rawTS {
		ts[i] = TimeseriesErrorBucket{
			BucketIndex:            b.BucketIndex,
			ErrorCount:             b.ErrorCount,
			RecoveredFailoverCount: b.RecoveredFailoverCount,
			ExemptErrorCount:       b.ExemptErrorCount,
		}
	}

	models := make([]ModelErrorRow, len(rawModels))
	for i, m := range rawModels {
		models[i] = ModelErrorRow{
			VisibleErrorCount:   m.VisibleErrorCount,
			RecoveredErrorCount: m.RecoveredErrorCount,
			Model:               m.Model,
			ErrorCount:          m.ErrorCount,
			ExemptErrorCount:    m.ExemptErrorCount,
		}
	}

	recent := make([]RecentErrorItem, len(rawRecent))
	for i, r := range rawRecent {
		recent[i] = RecentErrorItem{
			OccurredAt:          r.CreatedAt.UTC().Format(time.RFC3339),
			RequestID:           r.RequestID,
			Model:               r.Model,
			StatusCode:          r.StatusCode,
			ErrorCategory:       r.ErrorCategory,
			ErrorType:           r.ErrorType,
			RecoveredByFailover: r.RecoveredByFailover,
			Exempt:              r.Exempt,
			ExemptReason:        r.ExemptReason,
			Message:             SanitizeAndTruncate(r.Message, 300),
		}
	}

	return &AccountDetailErrorsBundle{
		Summary: ErrorAggRow{
			AccountID:               accountID,
			ErrorCount:              rawSummary.ErrorCount,
			RecoveredFailoverCount:  rawSummary.RecoveredFailoverCount,
			ClientVisibleErrorCount: rawSummary.ClientVisibleErrorCount,
			ErrorTimeoutCount:       rawSummary.ErrorTimeoutCount,
			Error429Count:           rawSummary.Error429Count,
			ErrorAuthCount:          rawSummary.ErrorAuthCount,
			Error5xxCount:           rawSummary.Error5xxCount,
			ErrorOther4xxCount:      rawSummary.ErrorOther4xxCount,
			ErrorOtherCount:         rawSummary.ErrorOtherCount,
			ExemptErrorCount:        rawSummary.ExemptErrorCount,
			LastErrorAt:             rawSummary.LastErrorAt,
			LastErrorStatus:         rawSummary.LastErrorStatus,
			LastErrorType:           rawSummary.LastErrorType,
			LastErrorRecovered:      rawSummary.LastErrorRecovered,
			LastErrorSummary:        rawSummary.LastErrorSummary,
		},
		Timeseries: ts,
		Breakdown:  breakdown,
		Models:     models,
		Recent:     recent,
	}, nil
}

func decodeAccountDetailUsageJSON(
	accountID int64,
	summaryJSON, tsJSON, modelJSON []byte,
) (*AccountDetailUsageBundle, error) {
	var rawSummary detailUsageSummaryJSON
	if len(summaryJSON) > 0 {
		if err := json.Unmarshal(summaryJSON, &rawSummary); err != nil {
			return nil, fmt.Errorf("decode account detail usage summary: %w", err)
		}
	}
	var rawTS []detailTimeseriesUsageJSON
	if len(tsJSON) > 0 {
		if err := json.Unmarshal(tsJSON, &rawTS); err != nil {
			return nil, fmt.Errorf("decode account detail usage timeseries: %w", err)
		}
	}
	var rawModels []detailModelUsageJSON
	if len(modelJSON) > 0 {
		if err := json.Unmarshal(modelJSON, &rawModels); err != nil {
			return nil, fmt.Errorf("decode account detail usage models: %w", err)
		}
	}

	ts := make([]TimeseriesUsageBucket, len(rawTS))
	for i, b := range rawTS {
		ts[i] = TimeseriesUsageBucket{
			BucketIndex:         b.BucketIndex,
			SuccessCount:        b.SuccessCount,
			TTFTAvgMs:           b.TTFTAvgMs,
			TTFTP50Ms:           b.TTFTP50Ms,
			TTFTP95Ms:           b.TTFTP95Ms,
			OutputTokens:        b.OutputTokens,
			TPSSampleCount:      b.TPSSampleCount,
			TPSP50:              b.TPSP50,
			TPSOutputTokens:     b.TPSOutputTokens,
			TPSDecodeMs:         b.TPSDecodeMs,
			E2ETPSSampleCount:   b.E2ETPSSampleCount,
			E2ETPSOutputTokens:  b.E2ETPSOutputTokens,
			E2ETPSDurationMs:    b.E2ETPSDurationMs,
			InputTokens:         b.InputTokens,
			CacheReadTokens:     b.CacheReadTokens,
			CacheCreationTokens: b.CacheCreationTokens,
		}
	}

	models := make([]ModelUsageRow, len(rawModels))
	for i, m := range rawModels {
		models[i] = ModelUsageRow{
			Model:                 m.Model,
			SuccessCount:          m.SuccessCount,
			TTFTSampleCount:       m.TTFTSampleCount,
			TTFTAvgMs:             m.TTFTAvgMs,
			TTFTP50Ms:             m.TTFTP50Ms,
			TTFTP95Ms:             m.TTFTP95Ms,
			OutputTokens:          m.OutputTokens,
			TPSSampleCount:        m.TPSSampleCount,
			TPSP50:                m.TPSP50,
			TPSOutputTokens:       m.TPSOutputTokens,
			TPSDecodeMs:           m.TPSDecodeMs,
			E2ETPSSampleCount:     m.E2ETPSSampleCount,
			E2ETPSOutputTokens:    m.E2ETPSOutputTokens,
			E2ETPSDurationMs:      m.E2ETPSDurationMs,
			InputTokens:           m.InputTokens,
			CacheReadTokens:       m.CacheReadTokens,
			CacheCreationTokens:   m.CacheCreationTokens,
			CacheEligibleRequests: m.CacheEligibleRequests,
		}
	}

	return &AccountDetailUsageBundle{
		Summary: UsageAggRow{
			AccountID:                accountID,
			SuccessCount:             rawSummary.SuccessCount,
			TTFTSampleCount:          rawSummary.TTFTSampleCount,
			TTFTAvgMs:                rawSummary.TTFTAvgMs,
			TTFTP50Ms:                rawSummary.TTFTP50Ms,
			TTFTP95Ms:                rawSummary.TTFTP95Ms,
			TTFTP99Ms:                rawSummary.TTFTP99Ms,
			DurationP50Ms:            rawSummary.DurationP50Ms,
			DurationP95Ms:            rawSummary.DurationP95Ms,
			OutputTokens:             rawSummary.OutputTokens,
			TPSSampleCount:           rawSummary.TPSSampleCount,
			TPSP50:                   rawSummary.TPSP50,
			TPSOutputTokens:          rawSummary.TPSOutputTokens,
			TPSDecodeMs:              rawSummary.TPSDecodeMs,
			E2ETPSSampleCount:        rawSummary.E2ETPSSampleCount,
			E2ETPSOutputTokens:       rawSummary.E2ETPSOutputTokens,
			E2ETPSDurationMs:         rawSummary.E2ETPSDurationMs,
			InputTokens:              rawSummary.InputTokens,
			CacheReadTokens:          rawSummary.CacheReadTokens,
			CacheCreationTokens:      rawSummary.CacheCreationTokens,
			CacheEligibleRequests:    rawSummary.CacheEligibleRequests,
			CacheEligibleInputTokens: rawSummary.CacheEligibleInputTokens,
			CacheHitRequests:         rawSummary.CacheHitRequests,
		},
		Timeseries: ts,
		Models:     models,
	}, nil
}

// QueryAccountDetailErrors computes all 5 account-detail error projections in a single classifiedEventsCTE scan.
func (r *PostgresRepo) QueryAccountDetailErrors(
	ctx context.Context,
	accountID int64,
	start, end time.Time,
	bucketSeconds int64,
	includeRecovered bool,
	recentLimit int,
) (*AccountDetailErrorsBundle, error) {
	if recentLimit <= 0 {
		recentLimit = 20
	}
	if bucketSeconds <= 0 {
		bucketSeconds = 300
	}
	exemptEnabled := exemptNonUpstreamFromCtx(ctx)

	var summaryJSON, tsJSON, breakdownJSON, modelJSON, recentJSON []byte
	err := r.queryRowScan(
		ctx,
		accountDetailErrorsSQL,
		[]any{[]int64{accountID}, start, end, true, bucketSeconds, exemptEnabled, recentLimit, includeRecovered},
		&summaryJSON,
		&tsJSON,
		&breakdownJSON,
		&modelJSON,
		&recentJSON,
	)
	if err != nil {
		return nil, err
	}
	return decodeAccountDetailErrorsJSON(accountID, summaryJSON, tsJSON, breakdownJSON, modelJSON, recentJSON)
}

// QueryAccountDetailUsage computes all 3 account-detail usage projections in a single materialized usage_logs scan.
func (r *PostgresRepo) QueryAccountDetailUsage(
	ctx context.Context,
	accountID int64,
	start, end time.Time,
	bucketSeconds int64,
) (*AccountDetailUsageBundle, error) {
	if bucketSeconds <= 0 {
		bucketSeconds = 300
	}

	var summaryJSON, tsJSON, modelJSON []byte
	err := r.queryRowScan(
		ctx,
		accountDetailUsageSQL,
		[]any{accountID, start, end, bucketSeconds},
		&summaryJSON,
		&tsJSON,
		&modelJSON,
	)
	if err != nil {
		return nil, err
	}
	return decodeAccountDetailUsageJSON(accountID, summaryJSON, tsJSON, modelJSON)
}
