package scoring

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/telemetry"
)

const (
	finOpsExportSchemaVersion = 1
	maxExportPayloadBytes     = 16 * 1024 * 1024 // 16 MiB hard cap
	maxExportFilenameLen      = 120
)

var (
	// ErrExportTooLarge is returned when the serialized CSV or JSON export exceeds maxExportPayloadBytes.
	ErrExportTooLarge = errors.New("export payload exceeds 16 MiB limit")

	exportTZWhitelistRe = regexp.MustCompile(`^[A-Za-z0-9_/+.-]{1,64}$`)
	utf8BOMBytes        = []byte{0xEF, 0xBB, 0xBF}
)

type finOpsExportParams struct {
	Scope      string // "daily" | "period"
	Format     string // "csv" | "json"
	View       string // "accounts" | "groups" | "models" | "daily_trend" | "full"
	Date       string // daily only
	Preset     string // period only
	StartDate  string // period only
	EndDate    string // period only
	Timezone   string
	IncludeBOM bool
}

// FinOpsExportDateRange describes the exported report's calendar span.
type FinOpsExportDateRange struct {
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	DaysCount int    `json:"days_count"`
}

// FinOpsExportDocument is the standalone self-describing JSON payload for GET /finops/export?format=json.
// Deliberately NOT wrapped in httpx.Envelope so offline financial/BI tooling can consume it directly.
type FinOpsExportDocument struct {
	ExportSchemaVersion int                     `json:"export_schema_version"`
	ExportedAt          string                  `json:"exported_at"`
	Scope               string                  `json:"scope"`
	View                string                  `json:"view"`
	Timezone            string                  `json:"timezone"`
	DateRange           FinOpsExportDateRange   `json:"date_range"`
	FinOps              FinOpsMetadata          `json:"finops"`
	PoolSummary         any                     `json:"pool_summary"`
	DailyTrend          *[]PeriodPoolDayBucket  `json:"daily_trend,omitempty"`
	ByGroup             *[]FinOpsGroupBreakdown `json:"by_group,omitempty"`
	ByModel             *[]FinOpsModelBreakdown `json:"by_model,omitempty"`
	Accounts            any                     `json:"accounts,omitempty"`
}

// limitedBufferWriter buffers export bytes up to maxBytes and aborts immediately with ErrExportTooLarge.
type limitedBufferWriter struct {
	buf      bytes.Buffer
	maxBytes int
	exceeded bool
}

func newLimitedBufferWriter(maxBytes int) *limitedBufferWriter {
	return &limitedBufferWriter{maxBytes: maxBytes}
}

func (w *limitedBufferWriter) Write(p []byte) (int, error) {
	if w.exceeded || w.buf.Len()+len(p) > w.maxBytes {
		w.exceeded = true
		return 0, ErrExportTooLarge
	}
	return w.buf.Write(p)
}

func (w *limitedBufferWriter) Bytes() []byte {
	return w.buf.Bytes()
}

func isFormulaTriggerByte(b byte) bool {
	switch b {
	case '=', '+', '-', '@', '|':
		return true
	default:
		return false
	}
}

func isRawLeadingDangerByte(b byte) bool {
	switch b {
	case '=', '+', '-', '@', '\t', '\r', '\n', '|':
		return true
	default:
		return false
	}
}

// SanitizeCSVCell applies strict spreadsheet formula-injection neutralization to text columns.
// NEVER call this on pure numeric columns (e.g. negative gross_margin_usd must remain numeric).
func SanitizeCSVCell(raw string) string {
	if raw == "" {
		return ""
	}
	// Step 1: Strip NUL bytes; detect whether raw leading byte or any embedded line begins with a formula trigger.
	noNul := strings.ReplaceAll(raw, "\x00", "")
	if noNul == "" {
		return ""
	}

	rawFirstDanger := isRawLeadingDangerByte(noNul[0])
	multilineFormulaDanger := false
	if strings.ContainsAny(noNul, "\r\n") {
		norm := strings.ReplaceAll(noNul, "\r\n", "\n")
		norm = strings.ReplaceAll(norm, "\r", "\n")
		for _, seg := range strings.Split(norm, "\n") {
			segTrimmed := strings.TrimLeftFunc(seg, func(r rune) bool {
				return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || unicode.IsControl(r)
			})
			if len(segTrimmed) > 0 && isFormulaTriggerByte(segTrimmed[0]) {
				multilineFormulaDanger = true
				break
			}
		}
	}

	// Replace embedded CRLF / CR / LF with single space to preserve strict single-line CSV boundaries.
	s := strings.ReplaceAll(noNul, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")

	// Step 2: Strip all leading whitespace, Unicode format characters (Cf, incl. BOM/ZWSP), and control chars to inspect visual first byte.
	trimmed := strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || unicode.IsControl(r)
	})
	trimmedDanger := len(trimmed) > 0 && isFormulaTriggerByte(trimmed[0])

	// Step 3: Prefix single ASCII apostrophe when any dangerous trigger is matched.
	if rawFirstDanger || trimmedDanger || multilineFormulaDanger {
		return "'" + s
	}
	return s
}

// sanitizeExportFilename strips every character outside [A-Za-z0-9._-] and caps length at 120 bytes
// to completely block Content-Disposition header injection.
func sanitizeExportFilename(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw) && b.Len() < maxExportFilenameLen; i++ {
		c := raw[i]
		if (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "sub2api-finops-export"
	}
	return out
}

func parseFinOpsExportParams(q url.Values, defaultTZ string, now time.Time) (finOpsExportParams, error) {
	scope := strings.ToLower(strings.TrimSpace(q.Get("scope")))
	switch scope {
	case "daily", "period":
	default:
		return finOpsExportParams{}, fmt.Errorf("%w: scope must be daily or period", telemetry.ErrInvalidArgument)
	}

	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	switch format {
	case "csv", "json":
	default:
		return finOpsExportParams{}, fmt.Errorf("%w: format must be csv or json", telemetry.ErrInvalidArgument)
	}

	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	if view == "" {
		if format == "csv" {
			view = "accounts"
		} else {
			view = "full"
		}
	}
	switch view {
	case "accounts", "groups", "models", "daily_trend", "full":
	default:
		return finOpsExportParams{}, fmt.Errorf("%w: unsupported view %q", telemetry.ErrInvalidArgument, view)
	}
	if format == "csv" && view == "full" {
		return finOpsExportParams{}, fmt.Errorf("%w: view=full is not supported for format=csv", telemetry.ErrInvalidArgument)
	}
	if scope == "daily" && view == "daily_trend" {
		return finOpsExportParams{}, fmt.Errorf("%w: view=daily_trend is only supported for scope=period", telemetry.ErrInvalidArgument)
	}

	// Validate tz against strict whitelist before calling time.LoadLocation.
	tzRaw := strings.TrimSpace(q.Get("tz"))
	tz := tzRaw
	if tz != "" {
		if !exportTZWhitelistRe.MatchString(tz) || strings.Contains(tz, "..") {
			return finOpsExportParams{}, fmt.Errorf("%w: invalid timezone %q", telemetry.ErrInvalidArgument, tz)
		}
	} else {
		tz = resolveReportTimezone("", defaultTZ)
	}
	loc, locErr := time.LoadLocation(tz)
	if locErr != nil {
		return finOpsExportParams{}, fmt.Errorf("%w: invalid timezone %q: %v", telemetry.ErrInvalidArgument, tz, locErr)
	}

	bomRaw := strings.TrimSpace(q.Get("bom"))
	var includeBOM bool
	switch bomRaw {
	case "":
		includeBOM = format == "csv"
	case "1":
		if format == "json" {
			return finOpsExportParams{}, fmt.Errorf("%w: bom=1 is not allowed for format=json", telemetry.ErrInvalidArgument)
		}
		includeBOM = true
	case "0":
		includeBOM = false
	default:
		return finOpsExportParams{}, fmt.Errorf("%w: bom must be 0 or 1", telemetry.ErrInvalidArgument)
	}

	dateRaw := strings.TrimSpace(q.Get("date"))
	presetRaw := strings.TrimSpace(q.Get("preset"))
	startShort := strings.TrimSpace(q.Get("start"))
	startLong := strings.TrimSpace(q.Get("start_date"))
	endShort := strings.TrimSpace(q.Get("end"))
	endLong := strings.TrimSpace(q.Get("end_date"))

	if startShort != "" && startLong != "" && startShort != startLong {
		return finOpsExportParams{}, fmt.Errorf("%w: conflicting start (%q) and start_date (%q)", telemetry.ErrInvalidArgument, startShort, startLong)
	}
	if endShort != "" && endLong != "" && endShort != endLong {
		return finOpsExportParams{}, fmt.Errorf("%w: conflicting end (%q) and end_date (%q)", telemetry.ErrInvalidArgument, endShort, endLong)
	}
	startStr := startShort
	if startStr == "" {
		startStr = startLong
	}
	endStr := endShort
	if endStr == "" {
		endStr = endLong
	}

	if scope == "daily" {
		if presetRaw != "" || startStr != "" || endStr != "" {
			return finOpsExportParams{}, fmt.Errorf("%w: preset, start, and end are not allowed for scope=daily", telemetry.ErrInvalidArgument)
		}
		nowLocal := now.In(loc)
		if dateRaw == "" {
			dateRaw = nowLocal.Format("2006-01-02")
		}
		if err := ValidateDateKey(dateRaw); err != nil {
			return finOpsExportParams{}, fmt.Errorf("%w: %v", telemetry.ErrInvalidArgument, err)
		}
		parsedDate, _ := time.Parse("2006-01-02", dateRaw)
		dayStartLocal := time.Date(parsedDate.Year(), parsedDate.Month(), parsedDate.Day(), 0, 0, 0, 0, loc)
		todayStartLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
		if dayStartLocal.After(todayStartLocal.AddDate(0, 0, 1)) {
			return finOpsExportParams{}, fmt.Errorf("%w: date %q cannot be more than 1 day in the future", telemetry.ErrInvalidArgument, dateRaw)
		}
		return finOpsExportParams{
			Scope:      scope,
			Format:     format,
			View:       view,
			Date:       dateRaw,
			Timezone:   tz,
			IncludeBOM: includeBOM,
		}, nil
	}

	// scope == "period"
	if dateRaw != "" {
		return finOpsExportParams{}, fmt.Errorf("%w: date is not allowed for scope=period", telemetry.ErrInvalidArgument)
	}
	presetNorm := strings.ToLower(presetRaw)
	if presetNorm != "" && presetNorm != PeriodPresetCustom && (startStr != "" || endStr != "") {
		return finOpsExportParams{}, fmt.Errorf("%w: start/end are only allowed with preset=custom", telemetry.ErrInvalidArgument)
	}
	rng, rngErr := ResolvePeriodRange(presetRaw, startStr, endStr, tz, defaultTZ, now)
	if rngErr != nil {
		return finOpsExportParams{}, rngErr
	}
	return finOpsExportParams{
		Scope:      scope,
		Format:     format,
		View:       view,
		Preset:     rng.Preset,
		StartDate:  rng.StartDate,
		EndDate:    rng.EndDate,
		Timezone:   rng.Timezone,
		IncludeBOM: includeBOM,
	}, nil
}

func formatOptionalFloat(p *float64, prec int) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', prec, 64)
}

func formatOptionalInt(p *int) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(*p)
}

func formatOptionalMicroUSD(p *MicroUSD) string {
	if p == nil {
		return ""
	}
	return p.DecimalString()
}

var (
	csvHeaderAccounts = []string{
		"start_date", "end_date", "account_id", "account_name", "platform", "account_type",
		"status", "is_deleted", "requests", "success_count", "error_count", "availability_pct",
		"ttft_p95_ms", "quality_score", "quality_grade", "base_quality_tier", "final_tier",
		"final_tier_label", "finops_guardrail", "roi_priority_tag", "actual_cost_usd",
		"account_cost_usd", "gross_margin_usd", "gross_margin_pct", "roi_pct", "reasons",
	}
	csvHeaderGroups = []string{
		"start_date", "end_date", "group_id", "group_name", "platform", "status",
		"is_deleted", "is_unassigned", "rate_multiplier", "requests", "total_tokens",
		"actual_cost_usd", "account_cost_usd", "gross_margin_usd", "gross_margin_pct",
		"roi_pct", "revenue_share_pct", "cost_share_pct",
	}
	csvHeaderModels = []string{
		"start_date", "end_date", "model", "requests", "total_tokens", "input_tokens",
		"output_tokens", "cache_read_tokens", "cache_creation_tokens", "actual_cost_usd",
		"account_cost_usd", "gross_margin_usd", "gross_margin_pct", "roi_pct",
		"revenue_share_pct", "cost_share_pct",
	}
	csvHeaderDailyTrend = []string{
		"date", "is_partial_day", "is_finalized", "requests", "success_count", "error_count",
		"availability_pct", "ttft_p95_ms", "avg_daily_score", "active_accounts",
		"healthy_accounts", "degraded_accounts", "unhealthy_accounts", "actual_cost_usd",
		"account_cost_usd", "gross_margin_usd", "gross_margin_pct", "roi_pct",
	}
)

func renderDailyExportPayload(rep *DailyReport, params finOpsExportParams, exportedAt time.Time, maxBytes int) ([]byte, error) {
	if rep == nil {
		return nil, errors.New("daily report is nil")
	}
	bw := newLimitedBufferWriter(maxBytes)

	if params.Format == "json" {
		byGroup := rep.ByGroup
		if byGroup == nil {
			byGroup = []FinOpsGroupBreakdown{}
		}
		byModel := rep.ByModel
		if byModel == nil {
			byModel = []FinOpsModelBreakdown{}
		}
		accounts := rep.Accounts
		if accounts == nil {
			accounts = []DailyAccountReport{}
		}
		doc := FinOpsExportDocument{
			ExportSchemaVersion: finOpsExportSchemaVersion,
			ExportedAt:          exportedAt.UTC().Format(time.RFC3339),
			Scope:               "daily",
			View:                params.View,
			Timezone:            rep.Timezone,
			DateRange: FinOpsExportDateRange{
				StartDate: rep.Date,
				EndDate:   rep.Date,
				DaysCount: 1,
			},
			FinOps:      rep.FinOps,
			PoolSummary: rep.PoolSummary,
		}
		switch params.View {
		case "full":
			doc.ByGroup = &byGroup
			doc.ByModel = &byModel
			doc.Accounts = accounts
		case "accounts":
			doc.Accounts = accounts
		case "groups":
			doc.ByGroup = &byGroup
		case "models":
			doc.ByModel = &byModel
		}
		enc := json.NewEncoder(bw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(doc); err != nil {
			if bw.exceeded || errors.Is(err, ErrExportTooLarge) {
				return nil, ErrExportTooLarge
			}
			return nil, err
		}
		return bw.Bytes(), nil
	}

	// CSV rendering
	if params.IncludeBOM {
		if _, err := bw.Write(utf8BOMBytes); err != nil {
			return nil, ErrExportTooLarge
		}
	}
	cw := csv.NewWriter(bw)
	cw.UseCRLF = true

	var writeErr error
	switch params.View {
	case "accounts":
		writeErr = writeDailyAccountsCSV(cw, rep)
	case "groups":
		writeErr = writeGroupsCSV(cw, rep.Date, rep.Date, rep.ByGroup)
	case "models":
		writeErr = writeModelsCSV(cw, rep.Date, rep.Date, rep.ByModel)
	default:
		return nil, fmt.Errorf("%w: unsupported daily csv view %q", telemetry.ErrInvalidArgument, params.View)
	}
	if writeErr != nil {
		if bw.exceeded || errors.Is(writeErr, ErrExportTooLarge) {
			return nil, ErrExportTooLarge
		}
		return nil, writeErr
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		if bw.exceeded || errors.Is(err, ErrExportTooLarge) {
			return nil, ErrExportTooLarge
		}
		return nil, err
	}
	return bw.Bytes(), nil
}

func renderPeriodExportPayload(rep *PeriodReport, params finOpsExportParams, exportedAt time.Time, maxBytes int) ([]byte, error) {
	if rep == nil {
		return nil, errors.New("period report is nil")
	}
	bw := newLimitedBufferWriter(maxBytes)

	if params.Format == "json" {
		dailyTrend := rep.DailyTrend
		if dailyTrend == nil {
			dailyTrend = []PeriodPoolDayBucket{}
		}
		byGroup := rep.ByGroup
		if byGroup == nil {
			byGroup = []FinOpsGroupBreakdown{}
		}
		byModel := rep.ByModel
		if byModel == nil {
			byModel = []FinOpsModelBreakdown{}
		}
		accounts := rep.Accounts
		if accounts == nil {
			accounts = []PeriodAccountReport{}
		}
		doc := FinOpsExportDocument{
			ExportSchemaVersion: finOpsExportSchemaVersion,
			ExportedAt:          exportedAt.UTC().Format(time.RFC3339),
			Scope:               "period",
			View:                params.View,
			Timezone:            rep.Timezone,
			DateRange: FinOpsExportDateRange{
				StartDate: rep.StartDate,
				EndDate:   rep.EndDate,
				DaysCount: rep.DaysCount,
			},
			FinOps:      rep.FinOps,
			PoolSummary: rep.PoolSummary,
		}
		switch params.View {
		case "full":
			doc.DailyTrend = &dailyTrend
			doc.ByGroup = &byGroup
			doc.ByModel = &byModel
			doc.Accounts = accounts
		case "accounts":
			doc.Accounts = accounts
		case "groups":
			doc.ByGroup = &byGroup
		case "models":
			doc.ByModel = &byModel
		case "daily_trend":
			doc.DailyTrend = &dailyTrend
		}
		enc := json.NewEncoder(bw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(doc); err != nil {
			if bw.exceeded || errors.Is(err, ErrExportTooLarge) {
				return nil, ErrExportTooLarge
			}
			return nil, err
		}
		return bw.Bytes(), nil
	}

	// CSV rendering
	if params.IncludeBOM {
		if _, err := bw.Write(utf8BOMBytes); err != nil {
			return nil, ErrExportTooLarge
		}
	}
	cw := csv.NewWriter(bw)
	cw.UseCRLF = true

	var writeErr error
	switch params.View {
	case "accounts":
		writeErr = writePeriodAccountsCSV(cw, rep)
	case "groups":
		writeErr = writeGroupsCSV(cw, rep.StartDate, rep.EndDate, rep.ByGroup)
	case "models":
		writeErr = writeModelsCSV(cw, rep.StartDate, rep.EndDate, rep.ByModel)
	case "daily_trend":
		writeErr = writeDailyTrendCSV(cw, rep.DailyTrend)
	default:
		return nil, fmt.Errorf("%w: unsupported period csv view %q", telemetry.ErrInvalidArgument, params.View)
	}
	if writeErr != nil {
		if bw.exceeded || errors.Is(writeErr, ErrExportTooLarge) {
			return nil, ErrExportTooLarge
		}
		return nil, writeErr
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		if bw.exceeded || errors.Is(err, ErrExportTooLarge) {
			return nil, ErrExportTooLarge
		}
		return nil, err
	}
	return bw.Bytes(), nil
}

func writeDailyAccountsCSV(cw *csv.Writer, rep *DailyReport) error {
	if err := cw.Write(csvHeaderAccounts); err != nil {
		return err
	}
	for _, a := range rep.Accounts {
		rec := a.RechargeRecommendation
		row := []string{
			rep.Date,
			rep.Date,
			strconv.FormatInt(a.AccountID, 10),
			SanitizeCSVCell(a.Name),
			SanitizeCSVCell(a.Platform),
			SanitizeCSVCell(a.Type),
			SanitizeCSVCell(a.Status),
			strconv.FormatBool(a.IsDeleted),
			strconv.FormatInt(a.Totals.TotalRequests, 10),
			strconv.FormatInt(a.Totals.SuccessCount, 10),
			strconv.FormatInt(a.Totals.ErrorCount, 10),
			formatOptionalFloat(a.Totals.AvailabilityPct, 2),
			formatOptionalInt(a.Totals.TTFTP95Ms),
			formatOptionalFloat(a.DailyScore, 2),
			SanitizeCSVCell(a.DailyGrade),
			SanitizeCSVCell(rec.BaseQualityTier),
			SanitizeCSVCell(rec.Tier),
			SanitizeCSVCell(rec.Label),
			SanitizeCSVCell(rec.FinOpsGuardrail),
			SanitizeCSVCell(rec.ROIPriorityTag),
			formatOptionalMicroUSD(a.Totals.ActualCost),
			formatOptionalMicroUSD(a.Totals.AccountCost),
			formatOptionalMicroUSD(a.Totals.GrossMargin),
			formatOptionalFloat(a.Totals.GrossMarginPct, 4),
			formatOptionalFloat(a.Totals.ROIPct, 4),
			SanitizeCSVCell(strings.Join(rec.Reasons, "; ")),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	return nil
}

func writePeriodAccountsCSV(cw *csv.Writer, rep *PeriodReport) error {
	if err := cw.Write(csvHeaderAccounts); err != nil {
		return err
	}
	for _, a := range rep.Accounts {
		rec := a.RechargeRecommendation
		row := []string{
			rep.StartDate,
			rep.EndDate,
			strconv.FormatInt(a.AccountID, 10),
			SanitizeCSVCell(a.Name),
			SanitizeCSVCell(a.Platform),
			SanitizeCSVCell(a.Type),
			SanitizeCSVCell(a.Status),
			strconv.FormatBool(a.IsDeleted),
			strconv.FormatInt(a.Totals.TotalRequests, 10),
			strconv.FormatInt(a.Totals.SuccessCount, 10),
			strconv.FormatInt(a.Totals.ErrorCount, 10),
			formatOptionalFloat(a.Totals.AvailabilityPct, 2),
			formatOptionalInt(a.Totals.TTFTP95Ms),
			formatOptionalFloat(a.PeriodScore, 2),
			SanitizeCSVCell(a.PeriodGrade),
			SanitizeCSVCell(rec.BaseQualityTier),
			SanitizeCSVCell(rec.Tier),
			SanitizeCSVCell(rec.Label),
			SanitizeCSVCell(rec.FinOpsGuardrail),
			SanitizeCSVCell(rec.ROIPriorityTag),
			formatOptionalMicroUSD(a.Totals.ActualCost),
			formatOptionalMicroUSD(a.Totals.AccountCost),
			formatOptionalMicroUSD(a.Totals.GrossMargin),
			formatOptionalFloat(a.Totals.GrossMarginPct, 4),
			formatOptionalFloat(a.Totals.ROIPct, 4),
			SanitizeCSVCell(strings.Join(rec.Reasons, "; ")),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	return nil
}

func writeGroupsCSV(cw *csv.Writer, startDate, endDate string, groups []FinOpsGroupBreakdown) error {
	if err := cw.Write(csvHeaderGroups); err != nil {
		return err
	}
	for _, g := range groups {
		row := []string{
			startDate,
			endDate,
			strconv.FormatInt(g.GroupID, 10),
			SanitizeCSVCell(g.GroupName),
			SanitizeCSVCell(g.Platform),
			SanitizeCSVCell(g.Status),
			strconv.FormatBool(g.IsDeleted),
			strconv.FormatBool(g.IsUnassigned),
			formatOptionalFloat(g.RateMultiplier, 4),
			strconv.FormatInt(g.Requests, 10),
			strconv.FormatInt(g.TotalTokens, 10),
			formatOptionalMicroUSD(g.ActualCost),
			formatOptionalMicroUSD(g.AccountCost),
			formatOptionalMicroUSD(g.GrossMargin),
			formatOptionalFloat(g.GrossMarginPct, 4),
			formatOptionalFloat(g.ROIPct, 4),
			formatOptionalFloat(g.RevenueSharePct, 4),
			formatOptionalFloat(g.CostSharePct, 4),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	return nil
}

func writeModelsCSV(cw *csv.Writer, startDate, endDate string, models []FinOpsModelBreakdown) error {
	if err := cw.Write(csvHeaderModels); err != nil {
		return err
	}
	for _, m := range models {
		row := []string{
			startDate,
			endDate,
			SanitizeCSVCell(m.Model),
			strconv.FormatInt(m.Requests, 10),
			strconv.FormatInt(m.TotalTokens, 10),
			strconv.FormatInt(m.InputTokens, 10),
			strconv.FormatInt(m.OutputTokens, 10),
			strconv.FormatInt(m.CacheReadTokens, 10),
			strconv.FormatInt(m.CacheCreationTokens, 10),
			formatOptionalMicroUSD(m.ActualCost),
			formatOptionalMicroUSD(m.AccountCost),
			formatOptionalMicroUSD(m.GrossMargin),
			formatOptionalFloat(m.GrossMarginPct, 4),
			formatOptionalFloat(m.ROIPct, 4),
			formatOptionalFloat(m.RevenueSharePct, 4),
			formatOptionalFloat(m.CostSharePct, 4),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	return nil
}

func writeDailyTrendCSV(cw *csv.Writer, trend []PeriodPoolDayBucket) error {
	if err := cw.Write(csvHeaderDailyTrend); err != nil {
		return err
	}
	for _, d := range trend {
		row := []string{
			d.Date,
			strconv.FormatBool(d.IsPartialDay),
			strconv.FormatBool(d.IsFinalized),
			strconv.FormatInt(d.TotalRequests, 10),
			strconv.FormatInt(d.SuccessCount, 10),
			strconv.FormatInt(d.ErrorCount, 10),
			formatOptionalFloat(d.AvailabilityPct, 2),
			formatOptionalInt(d.TTFTP95Ms),
			formatOptionalFloat(d.AvgDailyScore, 2),
			strconv.Itoa(d.ActiveAccounts),
			strconv.Itoa(d.HealthyAccounts),
			strconv.Itoa(d.DegradedAccounts),
			strconv.Itoa(d.UnhealthyAccounts),
			formatOptionalMicroUSD(d.ActualCost),
			formatOptionalMicroUSD(d.AccountCost),
			formatOptionalMicroUSD(d.GrossMargin),
			formatOptionalFloat(d.GrossMarginPct, 4),
			formatOptionalFloat(d.ROIPct, 4),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	return nil
}

func writeExportSecurityError(w http.ResponseWriter, status int, reason, msg string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	httpx.WriteError(w, status, reason, msg)
}

func (h *Handler) handleFinOpsExport(w http.ResponseWriter, r *http.Request) {
	now := h.service.NowUTC()
	params, err := parseFinOpsExportParams(r.URL.Query(), h.service.DefaultReportTimezone(), now)
	if err != nil {
		writeExportSecurityError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}

	var (
		payload    []byte
		rawName    string
		capability string
		reconciled bool
	)

	olapCtx := telemetry.WithPGClass(r.Context(), telemetry.PGClassOLAP)
	if params.Scope == "daily" {
		// Export strictly enforces refresh=false to prevent cache-bypass DB flooding.
		rep, repErr := h.service.GetDailyReport(olapCtx, params.Date, params.Timezone, false)
		if repErr != nil {
			if errors.Is(repErr, telemetry.ErrInvalidArgument) || errors.Is(repErr, ErrInvalidDate) {
				writeExportSecurityError(w, http.StatusBadRequest, "INVALID_ARGUMENT", repErr.Error())
				return
			}
			writeExportSecurityError(w, http.StatusInternalServerError, "FINOPS_EXPORT_FAILED", repErr.Error())
			return
		}
		payload, err = renderDailyExportPayload(rep, params, now, maxExportPayloadBytes)
		if err != nil {
			if errors.Is(err, ErrExportTooLarge) {
				writeExportSecurityError(w, http.StatusRequestEntityTooLarge, "EXPORT_TOO_LARGE", ErrExportTooLarge.Error())
				return
			}
			writeExportSecurityError(w, http.StatusInternalServerError, "FINOPS_EXPORT_FAILED", err.Error())
			return
		}
		rawName = fmt.Sprintf("sub2api-finops-daily-%s-%s.%s", rep.Date, params.View, params.Format)
		capability = rep.FinOpsCapability
		reconciled = rep.FinOps.ReconciliationOK
	} else {
		// Export strictly enforces refresh=false so it rides periodCache + periodSFGroup + v3 snapshots.
		rep, repErr := h.service.GetPeriodReport(olapCtx, params.Preset, params.StartDate, params.EndDate, params.Timezone, false)
		if repErr != nil {
			if errors.Is(repErr, telemetry.ErrInvalidArgument) || errors.Is(repErr, ErrInvalidDate) {
				writeExportSecurityError(w, http.StatusBadRequest, "INVALID_ARGUMENT", repErr.Error())
				return
			}
			writeExportSecurityError(w, http.StatusInternalServerError, "FINOPS_EXPORT_FAILED", repErr.Error())
			return
		}
		payload, err = renderPeriodExportPayload(rep, params, now, maxExportPayloadBytes)
		if err != nil {
			if errors.Is(err, ErrExportTooLarge) {
				writeExportSecurityError(w, http.StatusRequestEntityTooLarge, "EXPORT_TOO_LARGE", ErrExportTooLarge.Error())
				return
			}
			writeExportSecurityError(w, http.StatusInternalServerError, "FINOPS_EXPORT_FAILED", err.Error())
			return
		}
		rawName = fmt.Sprintf("sub2api-finops-period-%s_to_%s-%s.%s", rep.StartDate, rep.EndDate, params.View, params.Format)
		capability = rep.FinOpsCapability
		reconciled = rep.FinOps.ReconciliationOK
	}

	safeFilename := sanitizeExportFilename(rawName)
	contentType := "application/json; charset=utf-8"
	if params.Format == "csv" {
		contentType = "text/csv; charset=utf-8"
	}
	if capability == "" {
		capability = FinOpsCapabilityUnavailable
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q; filename*=UTF-8''%s", safeFilename, safeFilename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-FinOps-Capability", capability)
	w.Header().Set("X-FinOps-Reconciled", strconv.FormatBool(reconciled))
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}
