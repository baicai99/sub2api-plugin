package modelhealth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"sub2api-plugin-host/internal/telemetry"
)

type mockRows struct {
	pgx.Rows
	scan func(...any) error
}

func (r mockRows) Scan(dst ...any) error { return r.scan(dst...) }

func TestRepoDegradeMissingProbesTableOrModelIDCol(t *testing.T) {
	for _, tc := range []struct {
		code  string
		calls int
	}{{"42P01", 1}, {"42703", 2}, {"57014", 1}} {
		r := &repository{}
		calls := 0
		r.read = func(_ context.Context, sql string, _ []any, _ func(pgx.Rows) error) error {
			calls++
			if strings.Contains(sql, "p.deleted_at") || !strings.Contains(sql, "p.model_id") || !strings.Contains(sql, "status = 'success'") {
				t.Fatalf("invalid probe projection")
			}
			return &pgconn.PgError{Code: tc.code}
		}
		_, ok, err := r.plans(context.Background(), nil)
		if tc.code == "57014" {
			if err == nil || r.probeLevel.Load() != 0 {
				t.Fatal(err, r.probeLevel.Load())
			}
		} else {
			if err != nil || ok || r.probeLevel.Load() != 2 {
				t.Fatal(err, ok, r.probeLevel.Load())
			}
			_, _, _ = r.plans(context.Background(), nil)
		}
		if calls != tc.calls {
			t.Fatal(calls, tc)
		}
	}
}

func TestRepoDegradeOpsDisabledAndMissingCostCols(t *testing.T) {
	for _, tc := range []struct {
		level int
		want  string
	}{{1, "full"}, {2, "actual_only"}, {3, "unavailable"}} {
		s := NewService(nil, nil, telemetry.NewPGBulkhead(nil, 1), nil)
		s.config = telemetry.DefaultConfig
		r := s.source.(*repository)
		var attempts atomic.Int32
		r.read = func(ctx context.Context, sql string, args []any, scan func(pgx.Rows) error) error {
			switch {
			case sql == accountSQL:
				return scan(mockRows{scan: func(dst ...any) error { *dst[0].(*int64) = 1; *dst[2].(*string) = "openai"; return nil }})
			case strings.Contains(sql, "ops_monitoring_enabled"):
				return scan(mockRows{scan: func(dst ...any) error { *dst[0].(*string) = "false"; return nil }})
			case strings.Contains(sql, "scheduled_test_plans"):
				return &pgconn.PgError{Code: "42P01"}
			case strings.Contains(sql, "usage_logs"):
				attempts.Add(1)
				col := []string{"", "account_stats_cost", "total_cost", "actual_cost"}[tc.level]
				if strings.Contains(sql, col+"::") || strings.Contains(sql, col+",") {
					return &pgconn.PgError{Code: "42703", ColumnName: col}
				}
				return scan(mockRows{scan: func(dst ...any) error {
					*dst[1].(*int64) = 1
					*dst[2].(*string) = "B"
					*dst[3].(*int64) = 10
					for _, v := range dst[24:] {
						*v.(*string) = "1.005000"
					}
					return nil
				}})
			default:
				return errors.New("Ops query attempted when disabled")
			}
		}
		w := request(s, "matrix?window=24h")
		var body struct{ Data ModelMatrixResponse }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 {
			t.Fatal(w.Body.String(), err)
		}
		m := body.Data
		if m.Summary.OpsAvailable || m.Summary.ProbesAvailable || m.Summary.FinOpsCapability != tc.want || m.Cells[0].ErrorRatePct != nil || r.costLevel.Load() != int32(tc.level) {
			t.Fatalf("%+v level=%d", m.Summary, r.costLevel.Load())
		}
		if w = request(s, "matrix?window=7d"); w.Code != 200 || int(attempts.Load()) != tc.level+2 {
			t.Fatalf("non-monotonic level %d: %d attempts", tc.level, attempts.Load())
		}
		_ = s.Shutdown(context.Background())
	}
	for _, e := range []*pgconn.PgError{{Code: "57014"}, {Code: "42703", ColumnName: "model"}, {Code: "42P01"}} {
		if costSchemaError(e) {
			t.Fatal("unrelated failure downgraded costs", e.Code)
		}
	}
}

func TestRepoSuccessAndRecoveredBindings(t *testing.T) {
	r := &repository{db: telemetry.NewPGBulkhead(nil, 1), settings: telemetry.NewTTLCache[bool](1)}
	var checked atomic.Bool
	r.read = func(_ context.Context, sql string, args []any, scan func(pgx.Rows) error) error {
		switch sql {
		case accountSQL:
			return scan(mockRows{scan: func(dst ...any) error { *dst[0].(*int64) = 1; return nil }})
		case errorSQL:
			if !strings.HasPrefix(sql, telemetry.ClassifiedEventsCTE) || len(args) != 5 || args[3] != true || args[4] != false {
				return errors.New("invalid CTE arguments")
			}
			checked.Store(true)
		}
		return nil
	}
	now := time.Now()
	if _, err := r.load(context.Background(), query{}, now.Add(-time.Hour), now, false, false); err != nil || !checked.Load() {
		t.Fatal(err)
	}
}

func TestRepoProbeAuditChecksHealthy7d(t *testing.T) {
	r := &repository{}
	var calls int
	r.read = func(_ context.Context, sql string, args []any, scan func(pgx.Rows) error) error {
		calls++
		if sql != trafficSQL || args[2].(time.Time).Sub(args[1].(time.Time)) != 7*24*time.Hour {
			t.Fatal(sql)
		}
		return scan(mockRows{scan: func(dst ...any) error {
			*dst[0].(*int64) = 1
			*dst[1].(*string) = "old"
			*dst[2].(*int64) = 20
			return nil
		}})
	}
	plans := []ProbePlanAuditItem{{AccountID: 1, ModelID: "old", Enabled: true, Success24h: 1}}
	now := time.Now()
	if err := r.traffic(context.Background(), now.Add(-24*time.Hour), now, plans, nil, true); err != nil || plans[0].Traffic7dSuccess != 20 {
		t.Fatal(err, plans)
	}
	if err := r.traffic(context.Background(), now.Add(-7*24*time.Hour), now, plans, []AccountModelCell{{AccountID: 1, Model: "old", SuccessCount: 21}}, true); err != nil || plans[0].Traffic7dSuccess != 21 || calls != 1 {
		t.Fatal(err, plans, calls)
	}
}
