package modelhealth

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sub2api-plugin-host/internal/scoring"
)

const MaxExportBytes = 16 << 20

type boundedBuffer struct{ bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > MaxExportBytes {
		return 0, scoring.ErrExportTooLarge
	}
	return b.Buffer.Write(p)
}

func writeExport(w http.ResponseWriter, p params, data any) error {
	var b boundedBuffer
	now := time.Now().UTC()
	var start, end, capability string
	switch v := data.(type) {
	case *ModelMatrixResponse:
		start, end, capability = v.WindowStart, v.WindowEnd, v.Summary.FinOpsCapability
	case *ModelProbesResponse:
		start, end, capability = v.WindowStart, v.WindowEnd, v.FinOpsCapability
	}
	if p.format == "json" {
		doc := map[string]any{"export_schema_version": 1, "exported_at": now.Format(time.RFC3339), "scope": p.scope, "view": p.view, "window": p.window, "window_start": start, "window_end": end, "data": data}
		if err := json.NewEncoder(&b).Encode(doc); err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	} else {
		if p.bom {
			b.WriteString("\uFEFF")
		}
		writer := csv.NewWriter(&b)
		writer.UseCRLF = true
		if err := writeCSV(writer, p, data); err != nil {
			return err
		}
		writer.Flush()
		if err := writer.Error(); err != nil {
			return err
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	}
	if v, ok := data.(*ModelMatrixResponse); ok {
		w.Header().Set("X-ModelHealth-Truncated", strconv.FormatBool(v.Summary.Truncated))
	}
	w.Header().Set("X-FinOps-Capability", capability)
	// All name components are enums checked by parse(), never operator text.
	name := fmt.Sprintf("sub2api-model-%s-%s-%s-%s.%s", p.scope, p.window, p.view, now.Format("20060102"), p.format)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	_, _ = w.Write(b.Bytes())
	return nil
}

func number[T int | float64 | scoring.MicroUSD](v *T) string {
	if v == nil {
		return ""
	}
	if f, ok := any(*v).(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(*v)
}

func text(s string) string { return scoring.SanitizeCSVCell(s) }
func recommendedIDs(accounts []RecommendedAccountRef) string {
	ids := make([]string, 0, len(accounts))
	for _, a := range accounts {
		ids = append(ids, strconv.FormatInt(a.AccountID, 10))
	}
	return text(strings.Join(ids, "|"))
}

func writeCSV(w *csv.Writer, p params, data any) error {
	switch p.view {
	case "cells":
		if err := w.Write([]string{
			"window", "window_start", "window_end", "account_id",
			"account_name", "platform", "account_type", "status",
			"priority", "schedulable", "group_keys", "model",
			"cell_status", "flags", "total_requests", "success_count",
			"visible_error_count", "recovered_error_count", "exempt_error_count", "error_rate_pct",
			"silent_failover_rate_pct", "ttft_p50_ms", "ttft_p95_ms", "tps_effective",
			"cache_hit_rate_pct", "tearing_error_gap_pp", "tearing_ttft_ratio", "actual_cost_usd",
			"account_cost_usd", "gross_margin_usd", "gross_margin_pct", "probe_status",
			"probe_consecutive_failures",
		}); err != nil {
			return err
		}
		r := data.(*ModelMatrixResponse)
		for _, x := range r.Cells {
			if err := w.Write([]string{
				text(r.Window),
				text(r.WindowStart),
				text(r.WindowEnd),
				fmt.Sprint(x.AccountID),
				text(x.AccountName),
				text(x.Platform),
				text(x.AccountType),
				text(x.Status),
				fmt.Sprint(x.Priority),
				fmt.Sprint(x.Schedulable),
				text(strings.Join(x.GroupKeys, "|")),
				text(x.Model),
				text(x.CellStatus),
				text(strings.Join(x.Flags, "|")),
				fmt.Sprint(x.TotalRequests),
				fmt.Sprint(x.SuccessCount),
				fmt.Sprint(x.VisibleErrorCount),
				fmt.Sprint(x.RecoveredErrorCount),
				fmt.Sprint(x.ExemptErrorCount),
				number(x.ErrorRatePct),
				number(x.SilentFailoverRatePct),
				number(x.TTFTP50Ms),
				number(x.TTFTP95Ms),
				number(x.TPSEffective),
				number(x.CacheHitRatePct),
				number(x.TearingErrorGapPP),
				number(x.TearingTTFTRatio),
				number(x.ActualCost),
				number(x.AccountCost),
				number(x.GrossMargin),
				number(x.GrossMarginPct),
				text(x.Probe.Status),
				fmt.Sprint(x.Probe.ConsecutiveFailures),
			}); err != nil {
				return err
			}
		}
	case "models":
		if err := w.Write([]string{
			"window", "window_start", "window_end", "model",
			"platforms", "account_count", "anomaly_account_count", "critical_account_count",
			"tearing_account_count", "total_requests", "success_count", "visible_error_count",
			"recovered_error_count", "error_rate_pct", "ttft_p50_ms", "ttft_p95_ms",
			"tps_effective", "cache_hit_rate_pct", "actual_cost_usd", "account_cost_usd",
			"gross_margin_usd", "gross_margin_pct", "revenue_share_pct", "probe_coverage_status",
			"probe_covered_accounts", "probe_zombie_plans",
		}); err != nil {
			return err
		}
		r := data.(*ModelMatrixResponse)
		for _, x := range r.Models {
			if err := w.Write([]string{
				text(r.Window),
				text(r.WindowStart),
				text(r.WindowEnd),
				text(x.Model),
				text(strings.Join(x.Platforms, "|")),
				fmt.Sprint(x.AccountCount),
				fmt.Sprint(x.AnomalyAccountCount),
				fmt.Sprint(x.CriticalAccountCount),
				fmt.Sprint(x.TearingAccountCount),
				fmt.Sprint(x.TotalRequests),
				fmt.Sprint(x.SuccessCount),
				fmt.Sprint(x.VisibleErrorCount),
				fmt.Sprint(x.RecoveredErrorCount),
				number(x.ErrorRatePct),
				number(x.TTFTP50Ms),
				number(x.TTFTP95Ms),
				number(x.TPSEffective),
				number(x.CacheHitRatePct),
				number(x.ActualCost),
				number(x.AccountCost),
				number(x.GrossMargin),
				number(x.GrossMarginPct),
				number(x.RevenueSharePct),
				text(x.ProbeCoverageStatus),
				fmt.Sprint(x.ProbeCoveredAccounts),
				fmt.Sprint(x.ProbeZombiePlans),
			}); err != nil {
				return err
			}
		}
	case "plans":
		if err := w.Write([]string{
			"window", "plan_id", "account_id", "account_name",
			"account_status", "platform", "group_keys", "model_id",
			"cron_expression", "enabled", "status", "consecutive_failures",
			"total_24h", "success_24h", "fail_24h", "latest_status",
			"latest_latency_ms", "last_run_at", "traffic_7d_success", "diagnosis_code",
			"latest_error_summary",
		}); err != nil {
			return err
		}
		r := data.(*ModelProbesResponse)
		for _, x := range r.Plans {
			if err := w.Write([]string{
				text(r.Window),
				fmt.Sprint(x.PlanID),
				fmt.Sprint(x.AccountID),
				text(x.AccountName),
				text(x.AccountStatus),
				text(x.Platform),
				text(strings.Join(x.GroupKeys, "|")),
				text(x.ModelID),
				text(x.CronExpression),
				fmt.Sprint(x.Enabled),
				text(x.Status),
				fmt.Sprint(x.ConsecutiveFailures),
				fmt.Sprint(x.Total24h),
				fmt.Sprint(x.Success24h),
				fmt.Sprint(x.Fail24h),
				text(x.LatestStatus),
				number(x.LatestLatencyMs),
				optionalText(x.LastRunAt),
				fmt.Sprint(x.Traffic7dSuccess),
				text(x.DiagnosisCode),
				text(x.LatestErrorSummary),
			}); err != nil {
				return err
			}
		}
	case "uncovered":
		if err := w.Write([]string{
			"window", "model", "platforms", "total_requests",
			"request_share_pct", "actual_cost_usd", "revenue_share_pct", "active_account_count",
			"recommended_account_ids",
		}); err != nil {
			return err
		}
		r := data.(*ModelProbesResponse)
		for _, x := range r.UncoveredModels {
			if err := w.Write([]string{
				text(r.Window),
				text(x.Model),
				text(strings.Join(x.Platforms, "|")),
				fmt.Sprint(x.TotalRequests),
				number(x.RequestSharePct),
				number(x.ActualCost),
				number(x.RevenueSharePct),
				fmt.Sprint(x.ActiveAccountCount),
				recommendedIDs(x.RecommendedAccounts),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func optionalText(s *string) string {
	if s == nil {
		return ""
	}
	return text(*s)
}
