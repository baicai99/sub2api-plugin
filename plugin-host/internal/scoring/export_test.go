package scoring

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/telemetry"
)

type finopsMockFeatureRepo struct {
	*mockFeatureRepo
	breakdown *DailyFinOpsBreakdown
	cap       string
}

func (r *finopsMockFeatureRepo) FinOpsCapability() string {
	if r.cap != "" {
		return r.cap
	}
	return FinOpsCapabilityFull
}

func (r *finopsMockFeatureRepo) QueryDailyUsageAndFinOpsConsistent(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error) {
	hourly, err := r.mockFeatureRepo.QueryHourlyUsageBatch(ctx, accountIDs, dayStart, dayEnd)
	if err != nil {
		return nil, nil, err
	}
	return hourly, r.breakdown, nil
}

func TestFinOpsExport_SecurityAuthParamsCSVInjectionAnd16MiBCap(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	ttft := 700
	base := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: `=CMD|' /C calc'!A0`, Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 1},
			{ID: 2, Name: "   +1+1", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 2},
			{ID: 3, Name: "\t-2+3", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 3},
			{ID: 4, Name: "\uFEFF@SUM(A1)", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 4},
			{ID: 5, Name: "|cmd", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 5},
			{ID: 6, Name: "foo\r\n=1+1", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 6},
		},
		hourlyUsage: map[int64][]HourlyUsageRow{
			1: {{AccountID: 1, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "10.000000", AccountCostDec: "22.345678", HasActualCost: true, HasAccountCost: true}},
			2: {{AccountID: 2, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "20.000000", AccountCostDec: "15.000000", HasActualCost: true, HasAccountCost: true}},
			3: {{AccountID: 3, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "5.000000", AccountCostDec: "4.000000", HasActualCost: true, HasAccountCost: true}},
			4: {{AccountID: 4, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "5.000000", AccountCostDec: "4.000000", HasActualCost: true, HasAccountCost: true}},
			5: {{AccountID: 5, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "5.000000", AccountCostDec: "4.000000", HasActualCost: true, HasAccountCost: true}},
			6: {{AccountID: 6, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "5.000000", AccountCostDec: "4.000000", HasActualCost: true, HasAccountCost: true}},
		},
	}
	repo := &finopsMockFeatureRepo{
		mockFeatureRepo: base,
		cap:             FinOpsCapabilityFull,
		breakdown: &DailyFinOpsBreakdown{
			Capability:         FinOpsCapabilityFull,
			CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
			PoolRequests:       600,
			PoolActualCostDec:  "50.000000",
			PoolAccountCostDec: "53.345678",
			HasPoolActualCost:  true,
			HasPoolAccountCost: true,
			Groups: []DailyFinOpsGroupRow{
				{GroupID: 10, GroupName: "=HYPERLINK(\"http://evil\")", Platform: "anthropic", Status: "active", RateMultiplierDec: "1.2000", HasRateMultiplier: true, Requests: 500, InputTokens: 10000, OutputTokens: 2000, ActualCostDec: "45.000000", AccountCostDec: "49.345678", HasActualCost: true, HasAccountCost: true},
				{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 100, InputTokens: 1000, OutputTokens: 200, ActualCostDec: "5.000000", AccountCostDec: "4.000000", HasActualCost: true, HasAccountCost: true},
			},
			Models: []DailyFinOpsModelRow{
				{Model: "+claude-sonnet-4-5", Requests: 600, InputTokens: 11000, OutputTokens: 2200, ActualCostDec: "50.000000", AccountCostDec: "53.345678", HasActualCost: true, HasAccountCost: true},
			},
		},
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	fixedNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	svc.nowFunc = func() time.Time { return fixedNow }

	// 1. Auth & plugin disabled/nil guard tests (401, 403, 404 PLUGIN_DISABLED).
	authMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			role := r.Header.Get("X-Test-Role")
			if role == "" {
				httpx.WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing auth")
				return
			}
			if role != "admin" {
				httpx.WriteError(w, http.StatusForbidden, "FORBIDDEN", "admin required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	muxNilPlugins := http.NewServeMux()
	NewHandler(svc, nil).RegisterRoutes(muxNilPlugins, authMW)
	req := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv", nil)
	req.Header.Set("X-Test-Role", "admin")
	rec := httptest.NewRecorder()
	muxNilPlugins.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "PLUGIN_DISABLED") {
		t.Fatalf("nil plugins must return 404 PLUGIN_DISABLED, got %d %s", rec.Code, rec.Body.String())
	}

	mux := http.NewServeMux()
	NewHandler(svc, &stubEnabledChecker{enabled: true}).RegisterRoutes(mux, authMW)

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request expected 401, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv", nil)
	req.Header.Set("X-Test-Role", "user")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin request expected 403, got %d", rec.Code)
	}

	// 2. Parameter whitelist matrix: every invalid parameter/combination MUST return 400 INVALID_ARGUMENT.
	badQueries := []string{
		"",                                                                              // missing scope & format
		"scope=weekly&format=csv",                                                       // bad scope
		"scope=daily&format=xlsx",                                                       // bad format
		"scope=daily&format=csv&view=full",                                              // csv + full
		"scope=daily&format=csv&view=daily_trend",                                       // daily + daily_trend
		"scope=daily&format=csv&view=bogus",                                             // bad view
		"scope=daily&format=json&bom=1",                                                 // json + bom=1
		"scope=daily&format=csv&bom=yes",                                                // bad bom
		"scope=daily&format=csv&tz=../../etc/passwd",                                    // bad tz
		"scope=daily&format=csv&tz=Invalid/Zone",                                        // unknown tz
		"scope=daily&format=csv&preset=7d",                                              // daily + preset
		"scope=daily&format=csv&start=2026-12-01&end=2026-12-02",                        // daily + start/end
		"scope=period&format=csv&date=2026-12-28",                                       // period + date
		"scope=period&format=csv&preset=custom&start=2026-12-20&end=2026-12-10",         // start > end
		"scope=period&format=csv&preset=custom&start=2026-10-01&end=2026-12-02",         // 63 days > 62
		"scope=period&format=csv&preset=custom&start=2026-12-01&start_date=2026-12-02&end=2026-12-05", // conflict
		"scope=period&format=csv&preset=custom&start=2026-12-01&end=2026-12-05&end_date=2026-12-06",   // conflict
		"scope=period&format=csv&preset=999d",                                           // bad preset
	}
	for _, q := range badQueries {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?"+q, nil)
		req.Header.Set("X-Test-Role", "admin")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("query %q: expected 400, got %d (%s)", q, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("query %q: missing nosniff header on 400", q)
		}
	}

	// 3. CSV accounts export (bom=1 default): verify headers, BOM, CRLF, formula injection neutralization,
	//    numeric negative margin exemption (-12.345678 without apostrophe), and exact sum reconciliation!
	req = httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv&view=accounts&date=2026-12-28&tz=Asia/Shanghai", nil)
	req.Header.Set("X-Test-Role", "admin")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("daily accounts csv expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	cd := rec.Header().Get("Content-Disposition")
	if !strings.Contains(cd, `filename="sub2api-finops-daily-2026-12-28-accounts.csv"`) || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Pragma") != "no-cache" ||
		rec.Header().Get("X-FinOps-Capability") != FinOpsCapabilityFull ||
		rec.Header().Get("X-FinOps-Reconciled") != "true" {
		t.Fatalf("missing or wrong security/finops headers: %+v", rec.Header())
	}
	rawBody := rec.Body.Bytes()
	if rec.Header().Get("Content-Length") != strconv.Itoa(len(rawBody)) {
		t.Fatalf("Content-Length mismatch: header=%s actual=%d", rec.Header().Get("Content-Length"), len(rawBody))
	}
	if !bytes.HasPrefix(rawBody, utf8BOMBytes) {
		t.Fatalf("expected UTF-8 BOM by default for CSV export")
	}
	if !bytes.Contains(rawBody, []byte("\r\n")) {
		t.Fatalf("expected RFC 4180 CRLF line endings")
	}

	cr := csv.NewReader(bytes.NewReader(rawBody[len(utf8BOMBytes):]))
	records, err := cr.ReadAll()
	if err != nil {
		t.Fatalf("csv.ReadAll failed: %v", err)
	}
	if len(records) != 7 || len(records[0]) != 26 {
		t.Fatalf("expected 7 rows (header+6 accounts) x 26 cols, got %d x %d", len(records), len(records[0]))
	}
	var sumMargin MicroUSD
	sawNegMargin := false
	for _, row := range records[1:] {
		acctName := row[3]
		if !strings.HasPrefix(acctName, "'") {
			t.Fatalf("injected account_name %q was NOT prefixed with single quote!", acctName)
		}
		if strings.ContainsAny(acctName, "\r\n\x00") {
			t.Fatalf("account_name %q contains raw CR/LF/NUL!", acctName)
		}
		marginStr := row[22] // gross_margin_usd
		if strings.HasPrefix(marginStr, "'") {
			t.Fatalf("numeric gross_margin_usd %q MUST NOT have single-quote prefix!", marginStr)
		}
		if marginStr == "-12.345678" {
			sawNegMargin = true
		}
		r, pErr := ParseDecimalToRat(marginStr)
		if pErr != nil {
			t.Fatalf("gross_margin_usd %q is not a clean decimal: %v", marginStr, pErr)
		}
		m, _ := RatToMicroUSD(r)
		sumMargin += m
	}
	if !sawNegMargin {
		t.Fatalf("expected negative margin -12.345678 in CSV accounts view")
	}
	if sumMargin != -3_345_678 { // 50.000000 - 53.345678 = -3.345678
		t.Fatalf("CSV gross_margin_usd sum = %d, want -3345678", sumMargin)
	}

	// 4. CSV bom=0, groups (18 cols), models (16 cols), and period daily_trend (18 cols).
	for _, tc := range []struct {
		query    string
		wantCols int
	}{
		{"scope=daily&format=csv&view=groups&date=2026-12-28&bom=0", 18},
		{"scope=daily&format=csv&view=models&date=2026-12-28&bom=0", 16},
		{"scope=period&format=csv&view=daily_trend&preset=custom&start=2026-12-27&end=2026-12-28&bom=0", 18},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?"+tc.query, nil)
		req.Header.Set("X-Test-Role", "admin")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("query %q expected 200, got %d: %s", tc.query, rec.Code, rec.Body.String())
		}
		if bytes.HasPrefix(rec.Body.Bytes(), utf8BOMBytes) {
			t.Fatalf("query %q: bom=0 must NOT emit UTF-8 BOM", tc.query)
		}
		rows, rErr := csv.NewReader(bytes.NewReader(rec.Body.Bytes())).ReadAll()
		if rErr != nil {
			t.Fatalf("query %q csv parse failed: %v", tc.query, rErr)
		}
		if len(rows) < 2 || len(rows[0]) != tc.wantCols {
			t.Fatalf("query %q: expected >=2 rows and %d cols, got %d x %d", tc.query, tc.wantCols, len(rows), len(rows[0]))
		}
		// Check formula sanitization on groups & models text columns.
		if strings.Contains(tc.query, "view=groups") && !strings.HasPrefix(rows[1][3], "'=") {
			t.Fatalf("expected sanitized group_name in groups CSV, got %q", rows[1][3])
		}
		if strings.Contains(tc.query, "view=models") && !strings.HasPrefix(rows[1][2], "'+") {
			t.Fatalf("expected sanitized model in models CSV, got %q", rows[1][2])
		}
	}

	// 5. Standalone JSON export (no httpx.Envelope wrapper, no BOM, non-null arrays).
	req = httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=period&format=json&view=full&preset=custom&start_date=2026-12-27&end_date=2026-12-28", nil)
	req.Header.Set("X-Test-Role", "admin")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("period json export expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.HasPrefix(rec.Body.Bytes(), utf8BOMBytes) {
		t.Fatalf("JSON export must never emit BOM")
	}
	var rawDoc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rawDoc); err != nil {
		t.Fatalf("JSON export unmarshal failed: %v", err)
	}
	if _, hasCode := rawDoc["code"]; hasCode {
		t.Fatalf("JSON export must be standalone offline document, not wrapped in httpx.Envelope")
	}
	if rawDoc["export_schema_version"] != float64(1) || rawDoc["scope"] != "period" || rawDoc["view"] != "full" {
		t.Fatalf("unexpected JSON export metadata: %+v", rawDoc)
	}
	for _, arrKey := range []string{"daily_trend", "by_group", "by_model", "accounts"} {
		if _, ok := rawDoc[arrKey].([]any); !ok {
			t.Fatalf("expected JSON export key %q to be a non-null array, got %T", arrKey, rawDoc[arrKey])
		}
	}

	// 6. Real 16 MiB hard cap -> 413 EXPORT_TOO_LARGE (no truncated 200).
	bigName := strings.Repeat("A", 8*1024) // 8 KiB per account name -> 2500 accounts > 20 MiB > 16 MiB
	bigAccounts := make([]DailyAccountReport, 2500)
	for i := range bigAccounts {
		bigAccounts[i] = DailyAccountReport{
			AccountID: int64(i + 1),
			Name:      bigName,
			Platform:  "anthropic",
			Status:    "active",
			RechargeRecommendation: RechargeRecommendation{
				Tier:            RechargeTierMaintain,
				BaseQualityTier: RechargeTierMaintain,
				FinOpsGuardrail: FinOpsGuardrailPass,
				Reasons:         []string{bigName},
			},
		}
	}
	bigReport := &DailyReport{
		SchemaVersion:    dailyReportSchemaVersion,
		Date:             "2026-12-28",
		Timezone:         "Asia/Shanghai",
		FinOpsCapability: FinOpsCapabilityFull,
		Accounts:         bigAccounts,
		ByGroup:          []FinOpsGroupBreakdown{},
		ByModel:          []FinOpsModelBreakdown{},
	}
	if _, err := renderDailyExportPayload(bigReport, finOpsExportParams{Scope: "daily", Format: "csv", View: "accounts", IncludeBOM: true}, fixedNow, maxExportPayloadBytes); err != ErrExportTooLarge {
		t.Fatalf("expected ErrExportTooLarge on >16 MiB CSV export, got %v", err)
	}
	if _, err := renderDailyExportPayload(bigReport, finOpsExportParams{Scope: "daily", Format: "json", View: "full"}, fixedNow, maxExportPayloadBytes); err != ErrExportTooLarge {
		t.Fatalf("expected ErrExportTooLarge on >16 MiB JSON export, got %v", err)
	}

	// Also verify HTTP 413 EXPORT_TOO_LARGE end-to-end through the handler!
	hugeRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   make([]telemetry.AccountRuntimeRow, 2500),
	}
	for i := range hugeRepo.accounts {
		hugeRepo.accounts[i] = telemetry.AccountRuntimeRow{
			ID:       int64(i + 1),
			Name:     fmt.Sprintf("%s-%d", bigName, i),
			Platform: "anthropic",
			Type:     "oauth",
			Status:   "active",
		}
	}
	hugeStore, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hugeSvc := NewService(hugeRepo, hugeStore, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hugeSvc.nowFunc = func() time.Time { return fixedNow }
	hugeMux := http.NewServeMux()
	NewHandler(hugeSvc, &stubEnabledChecker{enabled: true}).RegisterRoutes(hugeMux, authMW)

	req = httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv&view=accounts&date=2026-12-28", nil)
	req.Header.Set("X-Test-Role", "admin")
	rec = httptest.NewRecorder()
	hugeMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected HTTP 413 on >16 MiB export, got %d (%s)", rec.Code, rec.Body.String())
	}
	var errEnv map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &errEnv)
	if errEnv["reason"] != "EXPORT_TOO_LARGE" {
		t.Fatalf("expected reason EXPORT_TOO_LARGE, got %v", errEnv["reason"])
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected security headers on 413 response: %+v", rec.Header())
	}
}

func TestSanitizeExportFilename_HeaderInjectionBlocked(t *testing.T) {
	got := sanitizeExportFilename("report\r\nSet-Cookie: evil=1; \"../../etc/passwd.csv")
	if strings.ContainsAny(got, "\r\n\"/\\:; ") {
		t.Fatalf("sanitizeExportFilename leaked dangerous chars: %q", got)
	}
}

func TestSanitizeCSVCell_UnicodeFormatControlsCf(t *testing.T) {
	// P2-5: Zero-width and Unicode format control characters (unicode.Cf) before formula triggers MUST be neutralized.
	dangerous := []string{
		"\u200B=1+1",
		"\u200C+1+1",
		"\u200D-2+3",
		"\u2060@SUM(A1)",
		"\uFEFF|cmd",
		"  \u200B\u200C=CMD|' /C calc'!A0",
		"safe\n\u200B=1+1",
		"safe\r\n\u2060+HYPERLINK(\"http://evil\")",
	}
	for _, raw := range dangerous {
		got := SanitizeCSVCell(raw)
		if !strings.HasPrefix(got, "'") {
			t.Fatalf("SanitizeCSVCell(%q) = %q, expected leading single quote neutralization", raw, got)
		}
		if strings.ContainsAny(got, "\r\n\x00") {
			t.Fatalf("SanitizeCSVCell(%q) retained CR/LF/NUL: %q", raw, got)
		}
	}

	// Normal safe strings must NOT be prefixed.
	for _, safe := range []string{"Claude-Pro", "正常分组", "acct_01", "100.25"} {
		if got := SanitizeCSVCell(safe); got != safe {
			t.Fatalf("SanitizeCSVCell(%q) = %q, expected untouched", safe, got)
		}
	}
}

func TestFinOpsExport_FutureDate400RefreshUsesCacheAndDegradedModes(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	fixedNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC) // 2026-12-28 18:00 Asia/Shanghai
	ttft := 500
	base := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "acct-1", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 1}},
		hourlyUsage: map[int64][]HourlyUsageRow{
			1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "15.000000", AccountCostDec: "10.000000", HasActualCost: true, HasAccountCost: true}},
		},
	}
	var finopsCalls int
	repo := &countingFinOpsMockRepo{
		finopsMockFeatureRepo: &finopsMockFeatureRepo{
			mockFeatureRepo: base,
			cap:             FinOpsCapabilityFull,
			breakdown: &DailyFinOpsBreakdown{
				Capability:         FinOpsCapabilityFull,
				CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
				PoolRequests:       50,
				PoolActualCostDec:  "15.000000",
				PoolAccountCostDec: "10.000000",
				HasPoolActualCost:  true,
				HasPoolAccountCost: true,
				Groups:             []DailyFinOpsGroupRow{{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 50, ActualCostDec: "15.000000", AccountCostDec: "10.000000", HasActualCost: true, HasAccountCost: true}},
				Models:             []DailyFinOpsModelRow{{Model: "claude-sonnet-4-5", Requests: 50, ActualCostDec: "15.000000", AccountCostDec: "10.000000", HasActualCost: true, HasAccountCost: true}},
			},
		},
		onCall: func() { finopsCalls++ },
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return fixedNow }

	mux := http.NewServeMux()
	NewHandler(svc, &stubEnabledChecker{enabled: true}).RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 1. date > today+1d MUST return 400 INVALID_ARGUMENT; date == today+1d is allowed.
	recFuture := httptest.NewRecorder()
	mux.ServeHTTP(recFuture, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv&date=2026-12-30&tz=Asia/Shanghai", nil))
	if recFuture.Code != http.StatusBadRequest {
		t.Fatalf("date > today+1d expected 400, got %d: %s", recFuture.Code, recFuture.Body.String())
	}

	recTomorrow := httptest.NewRecorder()
	mux.ServeHTTP(recTomorrow, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv&date=2026-12-29&tz=Asia/Shanghai", nil))
	if recTomorrow.Code != http.StatusOK {
		t.Fatalf("date == today+1d expected 200, got %d: %s", recTomorrow.Code, recTomorrow.Body.String())
	}

	// 2. refresh=true query param on /finops/export MUST ride cache and never penetrate DB!
	finopsCalls = 0
	recWarmDaily := httptest.NewRecorder()
	mux.ServeHTTP(recWarmDaily, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv&date=2026-12-28&tz=Asia/Shanghai", nil))
	if recWarmDaily.Code != http.StatusOK || finopsCalls != 1 {
		t.Fatalf("daily warm export failed: code=%d calls=%d", recWarmDaily.Code, finopsCalls)
	}
	recDailyRefresh := httptest.NewRecorder()
	mux.ServeHTTP(recDailyRefresh, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv&date=2026-12-28&tz=Asia/Shanghai&refresh=true", nil))
	if recDailyRefresh.Code != http.StatusOK || finopsCalls != 1 {
		t.Fatalf("daily export with refresh=true must hit cache without penetrating DB: code=%d calls=%d", recDailyRefresh.Code, finopsCalls)
	}

	// Same check for period export with refresh=true (rides 30s periodCache!).
	recWarmPeriod := httptest.NewRecorder()
	mux.ServeHTTP(recWarmPeriod, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=period&preset=today&format=csv&tz=Asia/Shanghai", nil))
	if recWarmPeriod.Code != http.StatusOK {
		t.Fatalf("period warm export failed: code=%d", recWarmPeriod.Code)
	}
	callsAfterWarmPeriod := finopsCalls
	recPeriodRefresh := httptest.NewRecorder()
	mux.ServeHTTP(recPeriodRefresh, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=period&preset=today&format=csv&tz=Asia/Shanghai&refresh=true", nil))
	if recPeriodRefresh.Code != http.StatusOK || finopsCalls != callsAfterWarmPeriod {
		t.Fatalf("period export with refresh=true must hit periodCache without penetrating DB: code=%d before=%d after=%d", recPeriodRefresh.Code, callsAfterWarmPeriod, finopsCalls)
	}

	// 3. Degraded actual_only & unavailable exports (CSV + JSON): blank CSV cells & literal JSON nulls, never "0" or "100"!
	for _, tc := range []struct {
		name           string
		cap            string
		formula        string
		hasActual      bool
		wantReconciled string
	}{
		{name: "actual_only", cap: FinOpsCapabilityActualOnly, formula: FinOpsCostFormulaActualOnly, hasActual: true, wantReconciled: "true"},
		{name: "unavailable", cap: FinOpsCapabilityUnavailable, formula: FinOpsCostFormulaUnavailable, hasActual: false, wantReconciled: "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dStore, _ := NewStore(t.TempDir())
			dBase := &mockFeatureRepo{
				opsEnabled: true,
				accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "acct-1", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 1}},
				hourlyUsage: map[int64][]HourlyUsageRow{
					1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "15.000000", HasActualCost: tc.hasActual, HasAccountCost: false}},
				},
			}
			dRepo := &finopsMockFeatureRepo{
				mockFeatureRepo: dBase,
				cap:             tc.cap,
				breakdown: &DailyFinOpsBreakdown{
					Capability:        tc.cap,
					CostFormula:       tc.formula,
					PoolRequests:      50,
					PoolActualCostDec: "15.000000",
					HasPoolActualCost: tc.hasActual,
					Groups:            []DailyFinOpsGroupRow{{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 50, ActualCostDec: "15.000000", HasActualCost: tc.hasActual}},
					Models:            []DailyFinOpsModelRow{{Model: "claude-sonnet-4-5", Requests: 50, ActualCostDec: "15.000000", HasActualCost: tc.hasActual}},
				},
			}
			dSvc := NewService(dRepo, dStore, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			dSvc.nowFunc = func() time.Time { return fixedNow }
			dMux := http.NewServeMux()
			NewHandler(dSvc, &stubEnabledChecker{enabled: true}).RegisterRoutes(dMux, func(next http.Handler) http.Handler { return next })

			// CSV accounts check
			recCSV := httptest.NewRecorder()
			dMux.ServeHTTP(recCSV, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv&view=accounts&date=2026-12-28&bom=0", nil))
			if recCSV.Code != http.StatusOK {
				t.Fatalf("%s csv expected 200, got %d: %s", tc.name, recCSV.Code, recCSV.Body.String())
			}
			if recCSV.Header().Get("X-FinOps-Capability") != tc.cap || recCSV.Header().Get("X-FinOps-Reconciled") != tc.wantReconciled {
				t.Fatalf("%s csv headers cap=%q reconciled=%q", tc.name, recCSV.Header().Get("X-FinOps-Capability"), recCSV.Header().Get("X-FinOps-Reconciled"))
			}
			rows, rErr := csv.NewReader(bytes.NewReader(recCSV.Body.Bytes())).ReadAll()
			if rErr != nil || len(rows) != 2 {
				t.Fatalf("%s csv parse failed: rows=%d err=%v", tc.name, len(rows), rErr)
			}
			if tc.hasActual {
				if rows[1][20] != "15.000000" {
					t.Fatalf("actual_only actual_cost_usd = %q, want 15.000000", rows[1][20])
				}
			} else if rows[1][20] != "" {
				t.Fatalf("unavailable actual_cost_usd must be empty, got %q", rows[1][20])
			}
			for _, idx := range []int{21, 22, 23, 24} {
				if rows[1][idx] != "" {
					t.Fatalf("%s csv col %d (%s) must be empty, got %q", tc.name, idx, rows[0][idx], rows[1][idx])
				}
			}

			// JSON full check
			recJSON := httptest.NewRecorder()
			dMux.ServeHTTP(recJSON, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=json&view=full&date=2026-12-28", nil))
			if recJSON.Code != http.StatusOK {
				t.Fatalf("%s json expected 200, got %d: %s", tc.name, recJSON.Code, recJSON.Body.String())
			}
			var doc map[string]any
			if err := json.Unmarshal(recJSON.Body.Bytes(), &doc); err != nil {
				t.Fatalf("%s json unmarshal failed: %v", tc.name, err)
			}
			ps := doc["pool_summary"].(map[string]any)
			if tc.hasActual {
				if ps["actual_cost"] != 15.0 {
					t.Fatalf("actual_only json actual_cost = %v, want 15", ps["actual_cost"])
				}
			} else if ps["actual_cost"] != nil {
				t.Fatalf("unavailable json actual_cost must be null, got %v", ps["actual_cost"])
			}
			for _, k := range []string{"account_cost", "gross_margin", "gross_margin_pct", "roi_pct"} {
				if v, ok := ps[k]; !ok || v != nil {
					t.Fatalf("%s json pool_summary.%s must be literal null, got ok=%v v=%v", tc.name, k, ok, v)
				}
			}
		})
	}
}

type countingFinOpsMockRepo struct {
	*finopsMockFeatureRepo
	onCall func()
}

func (r *countingFinOpsMockRepo) QueryDailyUsageAndFinOpsConsistent(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error) {
	if r.onCall != nil {
		r.onCall()
	}
	return r.finopsMockFeatureRepo.QueryDailyUsageAndFinOpsConsistent(ctx, accountIDs, dayStart, dayEnd)
}
