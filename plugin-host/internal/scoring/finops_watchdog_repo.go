package scoring

import (
	"context"
	"fmt"
	"math/bits"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"sub2api-plugin-host/internal/telemetry"
)

type watchdogRow struct {
	ColdReqs, ColdInput, ColdRead, BaseColdReqs, BaseColdInput, BaseColdRead                                       int64
	Scope, Key, Name, Platform, GroupKey                                                                           string
	GroupKeys                                                                                                      []string
	AccountID, GroupID                                                                                             int64
	Requests, Input, Output, Reads, Creation, Eligible, Tokens, BaseReads, BaseEligible, BaseTokens, TodayRequests int64
	Hours                                                                                                          int
	Recent, Today, Hour, Baseline                                                                                  watchdogCost
	Overflow                                                                                                       bool
}
type watchdogCost struct{ Actual, Account MicroUSD }
type watchdogData struct {
	Level int32
	Rows  []watchdogRow
}

// Membership is metadata only. Grouping sets aggregate each ledger entry
// once per dimension, including unassigned usage in the pool.
func finopsWatchdogSQLForLevel(level int32) string {
	inner, outer := "", ""
	if level < finopsSchemaUnavailable {
		inner = ", actual_cost::numeric AS actual"
		cols := []string{"actual"}
		if level < finopsSchemaActualOnly {
			expr := "total_cost"
			if level == finopsSchemaFullStatsCost {
				expr = "COALESCE(account_stats_cost,total_cost)"
			}
			inner += ", " + expr + "::numeric * COALESCE(account_rate_multiplier,1)::numeric AS account"
			cols = append(cols, "account")
		}
		for _, where := range []string{"created_at >= $4", "created_at >= $7", "created_at >= $5", "created_at >= $6 AND created_at < $5"} {
			for _, col := range cols {
				outer += ", COALESCE(SUM(" + col + ") FILTER (WHERE " + where + "),0)::text"
			}
		}
	}
	return `WITH base AS MATERIALIZED (
  SELECT
    account_id,
    COALESCE(group_id, 0)::BIGINT AS group_key,
    created_at,
    COALESCE(NULLIF(BTRIM(model), ''), 'unknown') AS model,
    CASE WHEN ` + largeColdSQL + ` THEN 1 ELSE 0 END AS is_large_cold,
    CASE WHEN ` + largeColdSQL + ` THEN (` + cacheTotalInputTokensExprSQL + `)::BIGINT ELSE 0 END AS large_cold_input,
    CASE WHEN ` + largeColdSQL + ` THEN GREATEST(COALESCE(cache_read_tokens,0),0)::BIGINT ELSE 0 END AS large_cold_read,
    GREATEST(COALESCE(input_tokens, 0), 0)::BIGINT AS input_tokens,
    GREATEST(COALESCE(output_tokens, 0), 0)::BIGINT AS output_tokens,
    GREATEST(COALESCE(cache_read_tokens, 0), 0)::BIGINT AS cache_read_tokens,
    GREATEST(COALESCE(cache_creation_tokens, 0), 0)::BIGINT AS cache_creation_tokens,
    (CASE WHEN ` + cacheEligiblePredSQL + ` THEN 1 ELSE 0 END) AS is_cache_eligible,
    (CASE WHEN ` + cacheEligiblePredSQL + ` THEN (` + cacheTotalInputTokensExprSQL + `)::BIGINT ELSE 0 END) AS cache_eligible_input,
    LEAST(GREATEST(FLOOR(EXTRACT(EPOCH FROM (created_at - $6::timestamptz)) / 3600)::INT, 0), 22) AS baseline_hour_bucket
    ` + inner + `
  FROM usage_logs
  WHERE account_id = ANY($1)
    AND created_at >= $2 AND created_at < $3
), acct_model_cache AS (
  SELECT account_id, model, SUM(cache_read_tokens) AS elig_read, SUM(cache_eligible_input) AS elig_input
  FROM base WHERE created_at >= $6
  GROUP BY account_id, model
  HAVING SUM(is_cache_eligible) >= 5 AND SUM(cache_eligible_input) >= 8192
), model_peer_median AS (
  SELECT model, COUNT(*) AS peer_accounts,
         PERCENTILE_CONT(0.50) WITHIN GROUP (ORDER BY 100.0 * elig_read / NULLIF(elig_input, 0)) AS median_hit_pct
  FROM acct_model_cache GROUP BY model HAVING COUNT(*) >= 2
), base_annotated AS (
  SELECT b.*, (mp.peer_accounts IS NULL OR mp.median_hit_pct >= 25.0) AS model_supports_cache
  FROM base b LEFT JOIN model_peer_median mp ON mp.model = b.model
)
SELECT
  CASE
    WHEN GROUPING(account_id) = 0 THEN 'account'
    WHEN GROUPING(group_key) = 0 THEN 'group'
    ELSE 'pool'
  END::TEXT AS row_kind,
  CASE WHEN GROUPING(account_id) = 0 THEN account_id ELSE 0 END::BIGINT AS account_id,
  CASE WHEN GROUPING(group_key) = 0 THEN group_key ELSE 0 END::BIGINT AS group_key,
  COUNT(*) FILTER (WHERE created_at >= $4)::BIGINT AS recent_requests,
  COALESCE(SUM(input_tokens) FILTER (WHERE created_at >= $4), 0)::BIGINT AS recent_input_tokens,
  COALESCE(SUM(output_tokens) FILTER (WHERE created_at >= $4), 0)::BIGINT AS recent_output_tokens,
  COALESCE(SUM(cache_read_tokens) FILTER (WHERE model_supports_cache AND created_at >= $4), 0)::BIGINT AS recent_cache_read_tokens,
  COALESCE(SUM(cache_creation_tokens) FILTER (WHERE created_at >= $4), 0)::BIGINT AS recent_cache_creation_tokens,
  COALESCE(SUM(is_cache_eligible) FILTER (WHERE model_supports_cache AND created_at >= $4), 0)::BIGINT AS recent_cache_eligible_reqs,
  COALESCE(SUM(cache_eligible_input) FILTER (WHERE model_supports_cache AND created_at >= $4), 0)::BIGINT AS recent_cache_eligible_input_tokens,
  COALESCE(SUM(cache_read_tokens) FILTER (WHERE model_supports_cache AND created_at >= $6 AND created_at < $4), 0)::BIGINT AS baseline_cache_read_tokens,
  COALESCE(SUM(is_cache_eligible) FILTER (WHERE model_supports_cache AND created_at >= $6 AND created_at < $4), 0)::BIGINT AS baseline_cache_eligible_reqs,
  COALESCE(SUM(cache_eligible_input) FILTER (WHERE model_supports_cache AND created_at >= $6 AND created_at < $4), 0)::BIGINT AS baseline_cache_eligible_input_tokens,
  COALESCE(SUM(is_large_cold) FILTER (WHERE model_supports_cache AND created_at >= $4), 0)::BIGINT AS recent_is_large_cold,
  COALESCE(SUM(large_cold_input) FILTER (WHERE model_supports_cache AND created_at >= $4), 0)::BIGINT AS recent_large_cold_input,
  COALESCE(SUM(large_cold_read) FILTER (WHERE model_supports_cache AND created_at >= $4), 0)::BIGINT AS recent_large_cold_read,
  COALESCE(SUM(is_large_cold) FILTER (WHERE model_supports_cache AND created_at >= $6 AND created_at < $4), 0)::BIGINT AS baseline_is_large_cold,
  COALESCE(SUM(large_cold_input) FILTER (WHERE model_supports_cache AND created_at >= $6 AND created_at < $4), 0)::BIGINT AS baseline_large_cold_input,
  COALESCE(SUM(large_cold_read) FILTER (WHERE model_supports_cache AND created_at >= $6 AND created_at < $4), 0)::BIGINT AS baseline_large_cold_read,
  COALESCE(BIT_OR((1::INT << baseline_hour_bucket)) FILTER (WHERE created_at >= $6 AND created_at < $5), 0)::INT AS baseline_hour_mask,
  COUNT(*) FILTER (WHERE created_at >= $7)::BIGINT AS today_requests
  ` + outer + `
FROM base_annotated
GROUP BY GROUPING SETS ((account_id), (group_key), ())
`
}

func queryWatchdogLevel(ctx context.Context, q pgQueryer, level int32, args ...any) ([]watchdogRow, error) {
	rows, err := q.Query(ctx, finopsWatchdogSQLForLevel(level), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []watchdogRow
	for rows.Next() {
		var v watchdogRow
		var mask int32
		dst := []any{&v.Scope, &v.AccountID, &v.GroupID, &v.Requests, &v.Input, &v.Output, &v.Reads, &v.Creation, &v.Eligible, &v.Tokens, &v.BaseReads, &v.BaseEligible, &v.BaseTokens, &v.ColdReqs, &v.ColdInput, &v.ColdRead, &v.BaseColdReqs, &v.BaseColdInput, &v.BaseColdRead, &mask, &v.TodayRequests}
		var raw [8]string
		var money []*MicroUSD
		for _, pair := range []*watchdogCost{&v.Recent, &v.Today, &v.Hour, &v.Baseline} {
			if level < finopsSchemaUnavailable {
				money = append(money, &pair.Actual)
			}
			if level < finopsSchemaActualOnly {
				money = append(money, &pair.Account)
			}
		}
		for i := range money {
			dst = append(dst, &raw[i])
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		for i, m := range money {
			rat, e := ParseDecimalToRat(raw[i])
			if e != nil {
				return nil, e
			}
			*m, e = RatToMicroUSD(rat)
			if e != nil {
				v.Overflow = true
				break
			}
		}
		v.Hours = bits.OnesCount32(uint32(mask))
		out = append(out, v)
	}
	return out, rows.Err()
}

type watchdogTx struct{ pgx.Tx }

type watchdogTxSource interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

func (q pgxPoolQueryer) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return q.pool.BeginTx(ctx, options)
}

func (t watchdogTx) Query(ctx context.Context, sql string, args ...any) (pgRows, error) {
	return t.Tx.Query(ctx, sql, args...)
}

// A failed schema probe aborts its PostgreSQL transaction. Each retry needs
// a fresh read-only transaction and must release its OLAP slot first.
func watchdogReadLevel(ctx context.Context, q pgQueryer, level int32, args ...any) ([]watchdogRow, error) {
	var tx pgx.Tx
	var err error
	switch src := q.(type) {
	case pgBulkheadQueryer:
		tx, err = src.bh.BeginReadOnlyTx(ctx)
	case watchdogTxSource:
		tx, err = src.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	default:
		// In-memory queryers have no PG connection.
		return queryWatchdogLevel(ctx, q, level, args...)
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if _, err = tx.Exec(ctx, "SET LOCAL statement_timeout = '8000ms'"); err != nil {
		return nil, err
	}
	return queryWatchdogLevel(ctx, watchdogTx{tx}, level, args...)
}

func (r *PostgresFeatureRepo) watchdogQuery(ctx context.Context, q pgQueryer, args ...any) (watchdogData, error) {
	for {
		level := r.finopsCostSchemaLevel.Load()
		rows, err := watchdogReadLevel(ctx, q, level, args...)
		if pgErrorCode(err) != "42703" || level >= finopsSchemaUnavailable {
			return watchdogData{level, rows}, err
		}
		advanceAtomicLevel(&r.finopsCostSchemaLevel, level+1)
	}
}
func (r *PostgresFeatureRepo) QueryFinOpsWatchdogSnapshot(ctx context.Context, now, today time.Time, minutes int) (watchdogData, error) {
	ctx, cancel := context.WithTimeout(telemetry.WithPGClass(ctx, telemetry.PGClassOLAP), 10*time.Second)
	defer cancel()
	base := now.Add(-24 * time.Hour)
	start := base
	if today.Before(start) {
		start = today
	}
	accounts, err := r.QueryAccountsForWindow(ctx, start, now)
	if err != nil && pgErrorCode(err) == "57014" && ctx.Err() == nil {
		accounts, err = r.QueryAllActiveAccounts(ctx)
	}
	if err != nil {
		return watchdogData{}, err
	}
	byID := map[int64]telemetry.AccountRuntimeRow{}
	ids := make([]int64, 0, len(accounts))
	for _, a := range accounts {
		ids = append(ids, a.ID)
		byID[a.ID] = a
	}
	groups, err := r.QueryAccountGroupsMap(ctx, ids)
	if err != nil {
		return watchdogData{}, err
	}
	q := r.activeQueryer()
	if q == nil {
		return watchdogData{}, fmt.Errorf("missing watchdog repository")
	}
	d, err := r.watchdogQuery(ctx, q, ids, start, now, now.Add(-time.Duration(minutes)*time.Minute), now.Add(-time.Hour), base, today)
	if err != nil {
		return watchdogData{}, err
	}
	var gids []int64
	for _, v := range d.Rows {
		if v.GroupID > 0 {
			gids = append(gids, v.GroupID)
		}
	}
	meta, _, err := r.queryGroupsLedgerMeta(ctx, q, gids)
	if err != nil {
		return watchdogData{}, err
	}
	out := d.Rows[:0]
	for _, v := range d.Rows {
		switch v.Scope {
		case "pool":
			v.Key = "finops:pool"
			v.Name = "全池"
		case "group":
			if v.GroupID <= 0 {
				continue
			}
			v.GroupKey = CanonicalGroupKey(v.GroupID)
			v.GroupKeys = []string{v.GroupKey}
			v.Key = "finops:group:" + v.GroupKey
			g := meta[v.GroupID]
			v.Name = g.Name
			v.Platform = g.Platform
		case "account":
			a := byID[v.AccountID]
			v.Name = a.Name
			v.Platform = a.Platform
			v.Key = fmt.Sprintf("finops:account:%d", v.AccountID)
			v.GroupKeys = financeGroupKeys(groups[v.AccountID])
			if len(v.GroupKeys) == 0 && v.Platform != "" {
				v.GroupKeys = []string{CanonicalPlatformGroupKey(v.Platform)}
			}
		}
		if v.Name == "" {
			v.Name = v.Key
		}
		v.Platform = strings.ToLower(v.Platform)
		out = append(out, v)
	}
	d.Rows = out
	return d, nil
}
