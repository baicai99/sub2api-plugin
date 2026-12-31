package modelhealth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

type query struct {
	window, platform, group, model            string
	account                                   int64
	recovered, anomalies, refresh, probeAudit bool
}

type key struct {
	id    int64
	model string
}

type bridgeDataset struct {
	usage, faults []AccountModelCell
	traffic       map[int64]int64
}

type dataset struct {
	bridge      *bridgeDataset
	accounts    map[int64]AccountModelCell
	usage       []AccountModelCell // account 0 = grouping set for the whole model
	faults      []AccountModelCell
	plans       []ProbePlanAuditItem
	capability  string
	ops, probes bool
}

type source interface {
	load(context.Context, query, time.Time, time.Time, bool, bool) (dataset, error)
}

type repository struct {
	groups                *scoring.PostgresFeatureRepo
	db                    *telemetry.PGBulkhead
	costLevel, probeLevel atomic.Int32
	opsUnavailable        atomic.Bool
	settings              *telemetry.TTLCache[bool]
	// Run in an independent transaction per attempt, even on schema fallback.
	read func(context.Context, string, []any, func(pgx.Rows) error) error
}

func (r *repository) readTx(ctx context.Context, sql string, args []any, scan func(pgx.Rows) error) error {
	lease, release, err := r.db.Acquire(ctx, telemetry.PGClassOLAP)
	if err != nil {
		return err
	}
	defer release()
	qctx, cancel := context.WithTimeout(lease, 8*time.Second)
	defer cancel()
	tx, err := r.db.BeginReadOnlyTx(qctx)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(qctx), time.Second)
		defer stop()
		_ = tx.Rollback(cleanup)
	}()
	if _, err = tx.Exec(qctx, "SET LOCAL statement_timeout = '8000ms'"); err != nil {
		return err
	}
	rows, err := tx.Query(qctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func schemaError(err error) bool {
	switch pgCode(err) {
	case "42P01", "42703":
		return true
	}
	return false
}

// load caps foreground reads at two OLAP leases and keeps the watchdog
// serial. Wait before joining or consulting the results of concurrent reads.
func (r *repository) load(ctx context.Context, q query, start, end time.Time, exempt, background bool) (dataset, error) {
	d := dataset{accounts: map[int64]AccountModelCell{}, capability: capability(r.costLevel.Load()), probes: r.probeLevel.Load() < 2}
	ids, err := r.accounts(ctx, q, d.accounts)
	if err != nil {
		return dataset{}, err
	}
	if len(ids) == 0 {
		d.ops = !r.opsUnavailable.Load()
		if enabled, ok := r.settings.Get("ops"); ok {
			d.ops = d.ops && enabled
		}
		return d, nil
	}
	d.ops, err = r.opsEnabled(ctx)
	if err != nil {
		return d, err
	}
	group, gctx := errgroup.WithContext(ctx)
	if background {
		group.SetLimit(1)
	} else {
		group.SetLimit(2)
	}
	args := []any{ids, start, end}
	var dailyUsage, dailyFaults *[]AccountModelCell
	if background {
		// Retain the configured R9 observation window while aggregating a full
		// day for the bridge in the same two queries.
		d.bridge = &bridgeDataset{traffic: make(map[int64]int64)}
		dailyUsage, dailyFaults = &d.bridge.usage, &d.bridge.faults
		args[1] = end.Add(-24 * time.Hour)
	}
	group.Go(func() error {
		usageArgs := args
		if background {
			usageArgs = append(args, start)
		}
		rows, cap, err := r.usage(gctx, usageArgs, dailyUsage)
		d.usage, d.capability = rows, cap
		return err
	})
	if d.ops {
		group.Go(func() error {
			faultArgs := append(args, true, exempt)
			if background {
				faultArgs = append(faultArgs, start)
			}
			rows, err := r.faultsWithDaily(gctx, faultArgs, q.recovered, dailyFaults)
			if schemaError(err) {
				r.opsUnavailable.Store(true)
				d.ops = false
				return nil
			}
			d.faults = rows
			return err
		})
	}
	group.Go(func() error {
		plans, ok, err := r.plans(gctx, []any{ids, end.Add(-24 * time.Hour), end})
		d.plans, d.probes = plans, ok
		return err
	})
	if err := group.Wait(); err != nil {
		return dataset{}, err
	}
	if len(d.plans) > 0 {
		if err := r.trafficWithDaily(ctx, start, end, d.plans, d.usage, q.probeAudit, d.bridge); err != nil {
			return dataset{}, err
		}
	}
	return d, nil
}

func (r *repository) accounts(ctx context.Context, q query, accounts map[int64]AccountModelCell) ([]int64, error) {
	var ids []int64
	err := r.read(ctx, accountSQL, []any{q.platform}, func(rows pgx.Rows) error {
		var c AccountModelCell
		if err := rows.Scan(&c.AccountID, &c.AccountName, &c.Platform, &c.AccountType, &c.Status, &c.Priority, &c.Schedulable, nil, nil, nil, nil); err != nil {
			return err
		}
		ids = append(ids, c.AccountID)
		c.AccountName = clean(c.AccountName, 256)
		c.Platform = clean(c.Platform, 32)
		c.AccountType = clean(c.AccountType, 64)
		c.Status = clean(c.Status, 64)
		accounts[c.AccountID] = c
		return nil
	})
	if err != nil || len(ids) == 0 {
		return ids, err
	}
	// The existing group repository retains its stricter pool timeout and schema negotiation.
	lease, release, err := r.db.Acquire(ctx, telemetry.PGClassOLAP)
	if err != nil {
		return nil, err
	}
	defer release()
	scope, cancel := context.WithTimeout(lease, 8*time.Second)
	defer cancel()
	meta, err := r.groups.QueryAccountGroupsMeta(scope, ids)
	if err != nil {
		return nil, err
	}
	selected := ids[:0]
	for _, id := range ids {
		c := accounts[id]
		c.GroupIDs = append([]int64{}, meta.AccountGroupIDs[id]...)
		c.GroupKeys = []string{}
		c.GroupNames = []string{}
		for _, gid := range c.GroupIDs {
			c.GroupKeys = append(c.GroupKeys, fmt.Sprintf("group:%d", gid))
			c.GroupNames = append(c.GroupNames, clean(meta.GroupsByID[gid].Name, 256))
		}
		if len(c.GroupKeys) == 0 && c.Platform != "" {
			c.GroupKeys = append(c.GroupKeys, "platform:"+strings.ToLower(c.Platform))
		}
		if q.group != "" && !slices.Contains(c.GroupKeys, q.group) {
			delete(accounts, id)
			continue
		}
		accounts[id] = c
		selected = append(selected, id)
	}
	return selected, nil
}

func (r *repository) opsEnabled(ctx context.Context) (bool, error) {
	if r.opsUnavailable.Load() {
		return false, nil
	}
	if ok, hit := r.settings.Get("ops"); hit {
		return ok, nil
	}
	ok := true
	err := r.read(ctx, `SELECT value FROM settings WHERE key = 'ops_monitoring_enabled' LIMIT 1`, nil, func(rows pgx.Rows) error {
		var val string
		if err := rows.Scan(&val); err != nil {
			return err
		}
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "false", "0", "off", "no":
			ok = false
		}
		return nil
	})
	if schemaError(err) {
		r.opsUnavailable.Store(true)
		return false, nil
	}
	if err == nil {
		r.settings.Set("ops", ok, 15*time.Second)
	}
	return ok, err
}

// A missing common metric cannot be repaired by retrying a cheaper cost
// projection. Avoid permanently degrading finances for unrelated columns.
func costSchemaError(err error) bool {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "42703" {
		return false
	}
	for _, column := range []string{"account_stats_cost", "actual_cost", "total_cost", "account_rate_multiplier"} {
		if pe.ColumnName == column || strings.Contains(pe.Message, column) {
			return true
		}
	}
	return pe.ColumnName == "" && pe.Message == ""
}

func capability(level int32) string {
	switch level {
	case 0, 1:
		return scoring.FinOpsCapabilityFull
	case 2:
		return scoring.FinOpsCapabilityActualOnly
	}
	return scoring.FinOpsCapabilityUnavailable
}

func money(raw string) (*scoring.MicroUSD, error) {
	value, err := scoring.ParseDecimalToRat(raw)
	if err != nil {
		return nil, err
	}
	micros, err := scoring.RatToMicroUSD(value)
	if err != nil {
		return nil, err
	}
	return &micros, nil
}

func (r *repository) usage(ctx context.Context, args []any, daily *[]AccountModelCell) ([]AccountModelCell, string, error) {
	for {
		level := r.costLevel.Load()
		var result []AccountModelCell
		if daily != nil {
			*daily = nil
		}
		err := r.read(ctx, usageWindowSQL(level, daily != nil), args, func(rows pgx.Rows) error {
			var day bool
			var c AccountModelCell
			var samples, out, ms, e2eN, e2eOut, e2eMs, read, coldInput, coldRead int64
			var p50 *float64
			var actual, cost string
			fields := []any{
				nil, &c.AccountID, &c.Model, &c.SuccessCount, &c.TTFTSampleCount,
				&c.TTFTAvgMs, &c.TTFTP50Ms, &c.TTFTP95Ms, nil, &samples,
				&p50, &out, &ms, &e2eN, &e2eOut,
				&e2eMs, nil, &read, nil, &c.CacheEligibleRequests,
				&c.CacheEligibleInputTokens, &c.LargeColdStartRequests, &coldInput, &coldRead,
			}
			if level < 3 {
				fields = append(fields, &actual)
			}
			if level < 2 {
				fields = append(fields, &cost)
			}
			if daily != nil {
				fields = append(fields, &day)
			}
			if err := rows.Scan(fields...); err != nil {
				return err
			}
			var err error
			if level < 3 {
				c.ActualCost, err = money(actual)
				if err != nil {
					return err
				}
			}
			if level < 2 {
				c.AccountCost, err = money(cost)
				if err != nil {
					return err
				}
			}
			c.TPSEffective, _, _, c.TPSSampleCount, c.TPSSource = telemetry.ResolveEffectiveTPS(samples, out, ms, p50, e2eN, e2eOut, e2eMs)
			c.CacheHitRatePct = cacheRate(&c, read, coldInput, coldRead)
			if day {
				*daily = append(*daily, c)
			} else {
				result = append(result, c)
			}
			return nil
		})
		if level >= 3 || !costSchemaError(err) {
			return result, capability(level), err
		}
		r.costLevel.CompareAndSwap(level, level+1)
	}
}

func (r *repository) faults(ctx context.Context, args []any, recovered bool) ([]AccountModelCell, error) {
	return r.faultsWithDaily(ctx, args, recovered, nil)
}

func (r *repository) faultsWithDaily(ctx context.Context, args []any, recovered bool, daily *[]AccountModelCell) ([]AccountModelCell, error) {
	var result []AccountModelCell
	sql := errorSQL
	if daily != nil {
		sql = errorDailySQL
	}
	err := r.read(ctx, sql, args, func(rows pgx.Rows) error {
		var day bool
		var c AccountModelCell
		var visibleStatus *int
		var visibleType string
		fields := []any{
			&c.AccountID, &c.Model, &c.VisibleErrorCount, &c.RecoveredErrorCount, &c.ExemptErrorCount,
			&c.TopErrorStatus, &c.TopErrorType, &visibleStatus, &visibleType, nil,
			nil, nil, nil, &c.LatestErrorSummary,
		}
		if daily != nil {
			fields = append(fields, &day)
		}
		if err := rows.Scan(fields...); err != nil {
			return err
		}
		if !recovered {
			c.TopErrorStatus, c.TopErrorType = visibleStatus, visibleType
		}
		c.TopErrorType = clean(c.TopErrorType, 128)
		c.LatestErrorSummary = clean(c.LatestErrorSummary, 200)
		if day {
			*daily = append(*daily, c)
		} else {
			result = append(result, c)
		}
		return nil
	})
	return result, err
}

func timeString(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func (r *repository) plans(ctx context.Context, args []any) ([]ProbePlanAuditItem, bool, error) {
	for {
		level := r.probeLevel.Load()
		if level >= 2 {
			return nil, false, nil
		}
		var result []ProbePlanAuditItem
		err := r.read(ctx, planSQL(level), args, func(rows pgx.Rows) error {
			var p ProbePlanAuditItem
			var run, fail *time.Time
			if err := rows.Scan(
				&p.PlanID, &p.AccountID, &p.ModelID, &p.CronExpression, &p.Enabled,
				&run, &p.Total24h, &p.Success24h, &p.Fail24h, &p.ConsecutiveFailures,
				&p.LatestStatus, &p.LatestLatencyMs, &fail, &p.LatestErrorSummary,
			); err != nil {
				return err
			}
			p.LastRunAt, p.LastFailureAt = timeString(run), timeString(fail)
			p.LatestStatus = clean(p.LatestStatus, 64)
			p.CronExpression = clean(p.CronExpression, 128)
			p.LatestErrorSummary = clean(p.LatestErrorSummary, 200)
			result = append(result, p)
			return nil
		})
		if !schemaError(err) {
			return result, true, err
		}
		next := level + 1
		if pgCode(err) == "42P01" {
			next = 2
		}
		r.probeLevel.CompareAndSwap(level, next)
	}
}

// The audit table exposes exact seven-day traffic for every plan. The
// matrix only needs to cross-check accounts with failures.
func (r *repository) traffic(ctx context.Context, start, end time.Time, plans []ProbePlanAuditItem, usage []AccountModelCell, allPlans bool) error {
	return r.trafficWithDaily(ctx, start, end, plans, usage, allPlans, nil)
}

func (r *repository) trafficWithDaily(ctx context.Context, start, end time.Time, plans []ProbePlanAuditItem, usage []AccountModelCell, allPlans bool, daily *bridgeDataset) error {
	traffic := map[key]int64{}
	for _, c := range usage {
		traffic[key{c.AccountID, c.Model}] = c.SuccessCount
	}
	if end.Sub(start) < 7*24*time.Hour {
		ids := []int64{}
		seen := map[int64]bool{}
		for _, p := range plans {
			if (allPlans || p.Fail24h > 0) && !seen[p.AccountID] {
				ids = append(ids, p.AccountID)
				seen[p.AccountID] = true
			}
		}
		if len(ids) > 0 {
			err := r.read(ctx, trafficSQL, []any{ids, end.Add(-7 * 24 * time.Hour), end}, func(rows pgx.Rows) error {
				var k key
				var count int64
				if err := rows.Scan(&k.id, &k.model, &count); err != nil {
					return err
				}
				traffic[k] = count
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	if daily != nil {
		// Keep zero distinct from unknown. The existing traffic SQL includes
		// every model for selected accounts, even models without a probe.
		for _, p := range plans {
			if allPlans || p.Fail24h > 0 {
				daily.traffic[p.AccountID] = 0
			}
		}
		for k, n := range traffic {
			if _, known := daily.traffic[k.id]; known {
				daily.traffic[k.id] += n
			}
		}
	}
	for i, p := range plans {
		plans[i].Traffic7dSuccess = traffic[key{p.AccountID, p.ModelID}]
	}
	return nil
}

const accountSQL = `SELECT
  id,
  name,
  platform,
  type,
  status,
  COALESCE(priority, 50) AS priority,
  schedulable,
  rate_limit_reset_at,
  overload_until,
  temp_unschedulable_until,
  last_used_at
FROM accounts
WHERE deleted_at IS NULL
  AND ($1::TEXT = '' OR LOWER(BTRIM(platform)) = LOWER($1::TEXT))
ORDER BY COALESCE(priority, 50) ASC, id ASC
LIMIT 2000;
`
const trafficSQL = `SELECT account_id, COALESCE(NULLIF(BTRIM(model), ''), 'unknown') AS model, COUNT(*)::BIGINT AS traffic_7d_success FROM usage_logs WHERE account_id = ANY($1) AND created_at >= $2 AND created_at < $3 GROUP BY 1, 2;`
const errorSQL = telemetry.ClassifiedEventsCTE + "," + normalizedErrorsSQL + errorWindowSQL
const errorDailySQL = telemetry.ClassifiedEventsCTE + `,
window_errors AS (
WITH ` + normalizedErrorsSQL + ` WHERE created_at >= $6` + errorWindowSQL + `
)
SELECT w.*, false AS bridge_day FROM window_errors w
UNION ALL
SELECT account_id, COALESCE(NULLIF(BTRIM(model), ''), 'unknown'),
       COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND NOT is_recovered),
       COUNT(*) FILTER (WHERE NOT (is_exempt AND $5::BOOL) AND is_recovered),
       COUNT(*) FILTER (WHERE is_exempt AND $5::BOOL),
       NULL, '', NULL, '', NULL, NULL, '', false, '', true
FROM classified GROUP BY 1,2`

const normalizedErrorsSQL = `
norm_classified AS (
  SELECT account_id, COALESCE(NULLIF(BTRIM(model), ''), 'unknown') AS model,
         err_status, err_type, err_category, err_msg, is_recovered,
         (is_exempt AND $5::BOOL) AS eff_exempt, created_at
  FROM classified`
const errorWindowSQL = `
),
agg AS (
  SELECT account_id, model,
    COUNT(*) FILTER (WHERE NOT eff_exempt AND NOT is_recovered)::BIGINT AS visible_error_count,
    COUNT(*) FILTER (WHERE NOT eff_exempt AND is_recovered)::BIGINT AS recovered_error_count,
    COUNT(*) FILTER (WHERE eff_exempt)::BIGINT AS exempt_error_count
  FROM norm_classified
  GROUP BY account_id, model
),
err_freq AS (
  SELECT account_id, model, err_status, err_type,
    COUNT(*)::BIGINT AS cnt_all,
    COUNT(*) FILTER (WHERE NOT is_recovered)::BIGINT AS cnt_vis
  FROM norm_classified WHERE NOT eff_exempt
  GROUP BY account_id, model, err_status, err_type
),
top_err_all AS (
  SELECT DISTINCT ON (account_id, model) account_id, model,
    err_status AS top_error_status_all, err_type AS top_error_type_all
  FROM err_freq ORDER BY account_id, model, cnt_all DESC, err_status ASC, err_type ASC
),
top_err_vis AS (
  SELECT DISTINCT ON (account_id, model) account_id, model,
    err_status AS top_error_status_vis, err_type AS top_error_type_vis
  FROM err_freq WHERE cnt_vis > 0 ORDER BY account_id, model, cnt_vis DESC, err_status ASC, err_type ASC
),
latest_err AS (
  SELECT DISTINCT ON (account_id, model) account_id, model,
    created_at AS latest_error_at, err_status AS latest_error_status,
    err_type AS latest_error_type, is_recovered AS latest_error_recovered,
    err_msg AS latest_error_raw
  FROM norm_classified WHERE NOT eff_exempt
  ORDER BY account_id, model, created_at DESC
)
SELECT a.account_id, a.model, a.visible_error_count, a.recovered_error_count, a.exempt_error_count,
       ta.top_error_status_all, COALESCE(ta.top_error_type_all, '') AS top_error_type_all,
       tv.top_error_status_vis, COALESCE(tv.top_error_type_vis, '') AS top_error_type_vis,
       l.latest_error_at, l.latest_error_status, COALESCE(l.latest_error_type, '') AS latest_error_type,
       COALESCE(l.latest_error_recovered, false) AS latest_error_recovered,
       COALESCE(l.latest_error_raw, '') AS latest_error_raw
FROM agg a
LEFT JOIN top_err_all ta ON ta.account_id = a.account_id AND ta.model = a.model
LEFT JOIN top_err_vis tv ON tv.account_id = a.account_id AND tv.model = a.model
LEFT JOIN latest_err l ON l.account_id = a.account_id AND l.model = a.model
ORDER BY a.account_id ASC, (a.visible_error_count + a.recovered_error_count) DESC, a.model ASC
`

func planSQL(level int32) string {
	cols := `p.id AS plan_id,p.account_id, COALESCE(NULLIF(BTRIM(p.model_id), ''), 'unknown') AS model_id, COALESCE(p.enabled,false) AS enabled`
	if level == 0 {
		cols += `,COALESCE(p.cron_expression,'') AS cron_expression,p.last_run_at`
	} else {
		cols += `,''::text AS cron_expression,NULL::timestamptz AS last_run_at`
	}
	return `WITH account_plans AS (
  SELECT ` + cols + `
  FROM scheduled_test_plans p
  WHERE p.account_id = ANY($1)
),
plan_results AS MATERIALIZED (
  SELECT ap.plan_id, r.latency_ms, COALESCE(r.status, '') AS status,
         COALESCE(r.error_message, '') AS error_message, r.created_at,
         ROW_NUMBER() OVER (
           PARTITION BY ap.plan_id
           ORDER BY r.created_at DESC, (COALESCE(r.status, '') = 'success') DESC
         ) AS rn
  FROM account_plans ap
  JOIN scheduled_test_results r ON r.plan_id = ap.plan_id
  WHERE r.created_at >= $2 AND r.created_at < $3
),
first_success AS (
  SELECT plan_id, MIN(rn) AS first_success_rn
  FROM plan_results WHERE status = 'success' GROUP BY plan_id
),
plan_agg AS (
  SELECT pr.plan_id,
    COUNT(*)::BIGINT AS total_24h,
    COUNT(*) FILTER (WHERE pr.status = 'success')::BIGINT AS success_24h,
    COUNT(*) FILTER (WHERE pr.status <> 'success')::BIGINT AS fail_24h,
    COUNT(*) FILTER (
      WHERE pr.status <> 'success' AND (fs.first_success_rn IS NULL OR pr.rn < fs.first_success_rn)
    )::BIGINT AS consecutive_failures,
    MAX(pr.created_at) FILTER (WHERE pr.status <> 'success') AS latest_fail_at
  FROM plan_results pr
  LEFT JOIN first_success fs ON fs.plan_id = pr.plan_id
  GROUP BY pr.plan_id
),
latest_run AS (
  SELECT plan_id, status AS latest_status, latency_ms AS latest_latency_ms, created_at AS latest_run_at
  FROM plan_results WHERE rn = 1
),
latest_fail AS (
  SELECT DISTINCT ON (plan_id) plan_id, error_message AS latest_error_raw
  FROM plan_results WHERE status <> 'success' ORDER BY plan_id, rn ASC
)
SELECT ap.plan_id, ap.account_id, ap.model_id, ap.cron_expression, ap.enabled,
       COALESCE(ap.last_run_at, lr.latest_run_at) AS last_run_at,
       COALESCE(pa.total_24h, 0)::BIGINT AS total_24h,
       COALESCE(pa.success_24h, 0)::BIGINT AS success_24h,
       COALESCE(pa.fail_24h, 0)::BIGINT AS fail_24h,
       COALESCE(pa.consecutive_failures, 0)::BIGINT AS consecutive_failures,
       COALESCE(lr.latest_status, '') AS latest_status,
       lr.latest_latency_ms, pa.latest_fail_at,
       COALESCE(lf.latest_error_raw, '') AS latest_error_raw
FROM account_plans ap
LEFT JOIN plan_agg pa ON pa.plan_id = ap.plan_id
LEFT JOIN latest_run lr ON lr.plan_id = ap.plan_id
LEFT JOIN latest_fail lf ON lf.plan_id = ap.plan_id
ORDER BY ap.enabled DESC, COALESCE(pa.consecutive_failures, 0) DESC, ap.account_id ASC, ap.plan_id ASC;
`
}

// Keep prompt cache eligibility and large cold starts aligned with v1.8.1.
const (
	cacheTotalInputTokensExprSQL = `GREATEST(COALESCE(input_tokens, 0), 0) + GREATEST(COALESCE(cache_creation_tokens, 0), 0) + GREATEST(COALESCE(cache_read_tokens, 0), 0)`
	largeColdSQL                 = `((` + cacheTotalInputTokensExprSQL + `) >= 65536 AND 10 * GREATEST(COALESCE(cache_read_tokens,0),0)::bigint < (` + cacheTotalInputTokensExprSQL + `))`
	cacheEligiblePredSQL         = `((` + cacheTotalInputTokensExprSQL + `) >= 1024 OR COALESCE(cache_read_tokens, 0) > 0 OR COALESCE(cache_creation_tokens, 0) > 0)`
)

func usageWindowSQL(level int32, daily bool) string {
	var base, costs string
	switch level {
	case 0:
		base = ", actual_cost, account_stats_cost, total_cost, account_rate_multiplier"
		costs = `, COALESCE(SUM(actual_cost::NUMERIC), 0)::TEXT AS actual_cost_dec, COALESCE(SUM(COALESCE(account_stats_cost, total_cost)::NUMERIC * COALESCE(account_rate_multiplier, 1)::NUMERIC), 0)::TEXT AS account_cost_dec`
	case 1:
		base = ", actual_cost, total_cost, account_rate_multiplier"
		costs = `, COALESCE(SUM(actual_cost::NUMERIC), 0)::TEXT AS actual_cost_dec, COALESCE(SUM(total_cost::NUMERIC * COALESCE(account_rate_multiplier, 1)::NUMERIC), 0)::TEXT AS account_cost_dec`
	case 2:
		base = ", actual_cost"
		costs = `, COALESCE(SUM(actual_cost::NUMERIC), 0)::TEXT AS actual_cost_dec`
	}
	var rangeColumn, rangeJoin string
	groupKey := "(GROUPING(account_id) = 1) AS is_model_total, COALESCE(account_id, 0)::BIGINT AS account_id"
	grouping := "GROUPING SETS ((account_id, model_norm), (model_norm))"
	if daily {
		rangeColumn = ", bridge_day"
		// R9 uses account and pool percentiles. Only account cells are consumed
		// by the daily bridge, so expand to exactly these three groups.
		rangeJoin = " CROSS JOIN (VALUES (true,false), (false,false), (false,true)) AS windows(bridge_day, pool_total) WHERE bridge_day OR created_at >= $4"
		groupKey = "pool_total AS is_model_total, CASE WHEN pool_total THEN 0 ELSE account_id END::BIGINT AS account_id"
		grouping = "bridge_day, pool_total, CASE WHEN pool_total THEN 0 ELSE account_id END, model_norm"
	}
	return `WITH base AS (
 SELECT
 created_at,
    account_id,
    COALESCE(NULLIF(BTRIM(model), ''), 'unknown') AS model_norm,
    first_token_ms,
    duration_ms,
    input_tokens,
    output_tokens,
    cache_read_tokens,
    cache_creation_tokens,
    image_count,
    video_count` + base + `
  FROM usage_logs
  WHERE account_id = ANY($1)
    AND created_at >= $2 AND created_at < $3
)
SELECT
  ` + groupKey + `,
  model_norm AS model,
  COUNT(*)::BIGINT AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0)::BIGINT AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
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
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + cacheEligiblePredSQL + `), 0)::BIGINT AS cache_eligible_input_tokens,
  COUNT(*) FILTER (WHERE ` + largeColdSQL + `)::BIGINT AS large_cold_start_requests,
  COALESCE(SUM(` + cacheTotalInputTokensExprSQL + `) FILTER (WHERE ` + largeColdSQL + `), 0)::BIGINT AS large_cold_start_input_tokens,
  COALESCE(SUM(GREATEST(COALESCE(cache_read_tokens, 0), 0)) FILTER (WHERE ` + largeColdSQL + `), 0)::BIGINT AS large_cold_start_read_tokens
  ` + costs + rangeColumn + `
FROM base` + rangeJoin + `
GROUP BY ` + grouping + `
ORDER BY is_model_total ASC, account_id ASC, success_count DESC, model_norm ASC;
`
}
