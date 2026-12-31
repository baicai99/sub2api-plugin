package scoring

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"sub2api-plugin-host/internal/telemetry"
)

func TestR10FinOpsCacheCollapseAntiNoise(t *testing.T) {
	d := testDetector()
	r := watchdogRow{BaseEligible: 40, BaseTokens: 2000000, BaseReads: 1400000, Eligible: 20, Tokens: 1000000, Reads: 120000}
	if s := d.cache(r); !s.Active || s.Resolved || s.Stale {
		t.Fatal(s)
	}
	r.ColdReqs, r.ColdInput = 7, 800000
	s := d.cache(r)
	if s.Active || !s.Resolved || math.Abs(s.Details["recent_hit_pct"].(float64)-100.0/3) > 1e-9 {
		t.Fatal(s)
	}
	for _, n := range []int64{0, 1, 4, 5, 7, 12, 13, 14, 19, 20} {
		got := ratioValue(finopsDampedCacheHitPct(20, 1000000, 120000, n, 800000, 0))
		want, _, _ := v2DampedCacheRate(20, 1000000, 120000, n, 800000, 0, true)
		if math.Abs(got-want) > 1e-8 {
			t.Fatal(n, got, want)
		}
	}
	// A non-cacheable model contributes no eligible samples to the filtered row.
	r.ColdReqs, r.ColdInput, r.Reads, r.Tokens = 0, 0, 0, 0
	for _, n := range []int64{0, 0, 4} {
		r.Eligible = n
		s = d.cache(r)
		if !s.Stale || s.Active || s.Resolved || s.StaleExpireHours != 6 {
			t.Fatal(s)
		}
	}
	r.Eligible, r.Tokens, r.Reads = 5, 100000, 24999
	if d.cache(r).Resolved {
		t.Fatal("early recovery")
	}
	r.Reads++
	if s := d.cache(r); !s.Resolved || s.Stale || s.ResolveTicks != 2 {
		t.Fatal(s)
	}
	t.Log("35% cold: raw 12% → 33.33%, false positives=0; filtered model/zero traffic: no recovery; 5 eligible at 25%: recovered")
}

type r10FinOpsSource struct {
	pgQueryer
	tx *r10FinOpsTx
}

func (s r10FinOpsSource) BeginTx(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	if o.AccessMode != pgx.ReadOnly || telemetry.PGClassFromContext(ctx) != telemetry.PGClassOLAP {
		return nil, fmt.Errorf("unsafe tx: %+v", o)
	}
	return s.tx, nil
}

type r10FinOpsTx struct {
	pgx.Tx
	timeout, closed bool
	scans           int
}

func (s *r10FinOpsTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if sql != "SET LOCAL statement_timeout = '8000ms'" {
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", sql)
	}
	s.timeout = true
	return pgconn.CommandTag{}, nil
}
func (s *r10FinOpsTx) Rollback(context.Context) error { s.closed = true; return nil }
func (s *r10FinOpsTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if !s.timeout || !strings.HasPrefix(sql, "WITH base AS MATERIALIZED") || strings.Count(sql, "FROM usage_logs") != 1 || strings.Count(sql, "FILTER (WHERE model_supports_cache AND") != 12 {
		return nil, fmt.Errorf("invalid single scan or missing filters")
	}
	for _, fragment := range []string{"PERCENTILE_CONT(0.50)", "HAVING COUNT(*) >= 2", "mp.peer_accounts IS NULL OR mp.median_hit_pct >= 25.0", "SUM(is_cache_eligible) >= 5 AND SUM(cache_eligible_input) >= 8192", largeColdSQL, "GROUPING SETS"} {
		if !strings.Contains(sql, fragment) {
			return nil, fmt.Errorf("missing SQL fragment: %s", fragment)
		}
	}
	s.scans++
	return &r10FinOpsRows{}, nil
}

type r10FinOpsRows struct {
	pgx.Rows
	done bool
}

func (r *r10FinOpsRows) Next() bool {
	if r.done {
		return false
	}
	r.done = true
	return true
}
func (r *r10FinOpsRows) Close()     {}
func (r *r10FinOpsRows) Err() error { return nil }
func (r *r10FinOpsRows) Scan(dest ...any) error {
	for i := 13; i <= 18; i++ {
		*dest[i].(*int64) = int64(i)
	}
	for _, v := range dest[21:] {
		*v.(*string) = "1"
	}
	return nil
}
func TestR10FinOpsReadOnlySingleScan(t *testing.T) {
	for level := int32(0); level <= finopsSchemaUnavailable; level++ {
		tx := &r10FinOpsTx{}
		rows, err := watchdogReadLevel(telemetry.WithPGClass(context.Background(), telemetry.PGClassOLAP), r10FinOpsSource{tx: tx}, level)
		if err != nil || !tx.closed || tx.scans != 1 || len(rows) != 1 || rows[0].ColdReqs != 13 || rows[0].BaseColdRead != 18 {
			t.Fatal(level, tx, rows, err)
		}
	}
	t.Log("4 schema levels, each 1 SELECT; mock read-only OLAP transaction, 8000ms LOCAL timeout and rollback")
}
