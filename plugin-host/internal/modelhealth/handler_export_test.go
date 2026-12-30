package modelhealth

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

type enabledPlugin bool

func (e enabledPlugin) IsEnabled(string) bool { return bool(e) }
func request(s *Service, path string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	NewHandler(s, enabledPlugin(true)).RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/models/"+path, nil))
	return w
}

func TestHandler503ServiceBusyOnOLAPTimeout(t *testing.T) {
	for _, err := range []error{telemetry.ErrOLAPBulkheadBusy, &pgconn.PgError{Code: "57014", Message: "must-not-leak"}} {
		s := testService(t, &fakeSource{err: err})
		for _, path := range []string{"matrix", "probes", "export?scope=probes&format=csv"} {
			w := request(s, path)
			if w.Code != 503 || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "SERVICE_BUSY") || strings.Contains(w.Body.String(), "must-not-leak") {
				t.Fatal(w.Code, w.Body.String(), w.Header())
			}
		}
	}
}

func TestModelsExportCSVFormulaInjectionAndCap(t *testing.T) {
	d := sampleData()
	d.usage[0].ActualCost = scoring.MicroUSDPtr(1)
	d.usage[0].AccountCost = scoring.MicroUSDPtr(2000001)
	d.plans = []ProbePlanAuditItem{{AccountID: 1, PlanID: 1, ModelID: "old", Enabled: true, LatestErrorSummary: "=CMD"}}
	for _, name := range []string{"=CMD|x", "\t+1", "\r\n@SUM", "\ufeff+=foo"} {
		a := d.accounts[1]
		a.AccountName = name
		d.accounts[1] = a
		f := &fakeSource{data: d}
		s := testService(t, f)
		for _, tc := range []struct {
			scope, view string
			cols        int
		}{{"matrix", "cells", 33}, {"matrix", "models", 26}, {"probes", "plans", 21}, {"probes", "uncovered", 9}} {
			w := request(s, "export?refresh=1&format=csv&scope="+tc.scope+"&view="+tc.view)
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Pragma") != "no-cache" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !regexp.MustCompile(`^attachment; filename="[A-Za-z0-9._-]{1,120}"$`).MatchString(w.Header().Get("Content-Disposition")) {
				t.Fatal(w.Code, w.Header(), w.Body.String())
			}
			body := w.Body.String()
			if !strings.HasPrefix(body, "\ufeff") || !strings.Contains(body, "\r\n") {
				t.Fatal(body)
			}
			rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(body, "\ufeff"))).ReadAll()
			if err != nil || len(rows) < 2 || len(rows[0]) != tc.cols {
				t.Fatal(err, body)
			}
			if tc.view == "cells" && (!strings.HasPrefix(rows[1][4], "'") || rows[2][29] != "-2.000000") {
				t.Fatal(body)
			}
			if tc.view == "plans" && rows[1][20] != "'=CMD" {
				t.Fatal(body)
			}
		}
		for _, scope := range []string{"matrix", "probes"} {
			w := request(s, "export?scope="+scope+"&format=json&refresh=true&view=full")
			if !json.Valid(w.Body.Bytes()) || !strings.Contains(w.Body.String(), `"export_schema_version":1`) {
				t.Fatal(w.Body.String())
			}
		}
		if f.calls.Load() != 2 {
			t.Fatal("export must reuse normal cache", f.calls.Load())
		}
	}
	// Inject an oversized cache snapshot to exercise the wire-level 413.
	s := testService(t, &fakeSource{})
	p, _ := parse("scope=matrix&format=csv", "export", true)
	key := cacheKey("matrix", p.query, s.config(), s.policy())
	s.matrices.Set(key, &ModelMatrixResponse{Summary: ModelMatrixSummary{Truncated: true, FinOpsCapability: "full"}, Cells: []AccountModelCell{{Model: strings.Repeat("x", MaxExportBytes+1)}}}, time.Minute)
	for _, format := range []string{"json", "csv"} {
		w := request(s, "export?scope=matrix&format="+format)
		if w.Header().Get("X-ModelHealth-Truncated") != "" || w.Header().Get("X-FinOps-Capability") != "" || w.Header().Get("Content-Disposition") != "" || w.Code != 413 || !strings.Contains(w.Body.String(), "EXPORT_TOO_LARGE") {
			t.Fatal(w.Code, w.Body.Len())
		}
	}
}

func TestModelHandlerRejectsInvalidArguments(t *testing.T) {
	f := &fakeSource{}
	s := testService(t, f)
	for _, path := range []string{"matrix?window=8d", "matrix?window=6h&window=1h", "matrix?account_id=0", "matrix?model=%00", "matrix?model=%ff", "matrix?group_key=group:0", "matrix?platform=bad%20value", "matrix?only_anomalies=2", "matrix?include_recovered=yes", "matrix?model=" + strings.Repeat("a", 129), "probes?window=1h", "probes?model=m", "export?scope=matrix&format=json&bom=1", "export?scope=matrix&format=csv&view=plans", "export?scope=matrix%0a&format=json", "export?format=json"} {
		if w := request(s, path); w.Code != 400 || !strings.Contains(w.Body.String(), "INVALID_ARGUMENT") {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	if f.calls.Load() != 0 {
		t.Fatal("invalid requests reached source")
	}
}

func TestExportFloatDecimalPrecision(t *testing.T) {
	for v, want := range map[float64]string{0.0000000123456789: "0.0000000123456789", 123456789.123456: "123456789.123456", -0.00000001: "-0.00000001"} {
		if got := number(&v); got != want {
			t.Errorf("%s want %s", got, want)
		}
	}
}

func TestModelMethodsStayBehindAdminWithProxyFallback(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(http.ResponseWriter, *http.Request) { t.Fatal("reached proxy") })
	s := testService(t, &fakeSource{data: sampleData()})
	NewHandler(s, enabledPlugin(true)).RegisterRoutes(mux, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Role") != "admin" {
				w.WriteHeader(401)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	for _, path := range []string{"matrix", "probes", "export?scope=matrix&format=json"} {
		for _, tc := range []struct {
			method, role string
			status       int
		}{{"POST", "", 401}, {"POST", "admin", 405}, {"PUT", "admin", 405}, {"GET", "admin", 200}, {"HEAD", "admin", 200}} {
			req := httptest.NewRequest(tc.method, "/api/plugins/account-quality/models/"+path, nil)
			req.Header.Set("X-Test-Role", tc.role)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.status || tc.status == 405 && w.Header().Get("Allow") != "GET, HEAD" {
				t.Fatal(path, tc, w.Code, w.Header())
			}
		}
	}
}
