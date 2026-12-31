package plugin

import (
	"regexp"
	"strings"
	"time"
)

const (
	HealthStatusOK       = "ok"
	HealthStatusDegraded = "degraded"
	HealthStatusDisabled = "disabled"
	HealthStatusError    = "error"
)

var (
	diagCodePattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

	allowedSchedulerErrorCodes = map[string]struct{}{
		"upstream_auth_failed_401":    {},
		"upstream_auth_failed_403":    {},
		"upstream_auth_failed_423":    {},
		"admin_credential_required":   {},
		"upstream_unreachable":        {},
		"persistence_precheck_failed": {},
		"persistence_save_failed":     {},
		"state_load_degraded":         {},
		"db_query_failed":             {},
		"tick_timeout":                {},
		"auto_apply_exec_error":       {},
		"internal_error":              {},
	}

	allowedSafeGuardReasons = map[string]struct{}{
		"precheck_failed":     {},
		"state_load_degraded": {},
		"state_save_failed":   {},
		"audit_append_failed": {},
	}

	allowedPersistenceErrorOps = map[string]struct{}{
		"precheck":     {},
		"load_state":   {},
		"save_state":   {},
		"append_audit": {},
		"save_config":  {},
	}

	allowedPersistenceErrorCodes = map[string]struct{}{
		"disk_full":            {},
		"read_only_fs":         {},
		"permission_denied":    {},
		"too_many_open_files":  {},
		"quota_exceeded":       {},
		"io_error":             {},
		"path_missing":         {},
		"corrupt_state":        {},
		"persistence_io_error": {},
		"internal_error":       {},
	}
)

// SchedulerDiagnostics is a decoupled value snapshot of the background scoring scheduler.
type SchedulerDiagnostics struct {
	PluginEnabled       bool       `json:"plugin_enabled"`
	Mode                string     `json:"mode"`
	AutoApplyReady      bool       `json:"auto_apply_ready"`
	LastTickAt          *time.Time `json:"last_tick_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	LastErrorCode       string     `json:"last_error_code,omitempty"`
}

// PersistenceDiagnostics is a decoupled value snapshot of local state/audit persistence health.
type PersistenceDiagnostics struct {
	StateHealthy      bool       `json:"state_healthy"`
	AuditHealthy      bool       `json:"audit_healthy"`
	StateLoadDegraded bool       `json:"state_load_degraded"`
	SafeGuardActive   bool       `json:"safe_guard_active"`
	SafeGuardReason   string     `json:"safe_guard_reason,omitempty"`
	LastErrorCode     string     `json:"last_error_code,omitempty"`
	LastErrorOp       string     `json:"last_error_op,omitempty"`
	LastErrorAt       *time.Time `json:"last_error_at,omitempty"`
}

// DatabaseDiagnostics is a decoupled value snapshot of the read-only PostgreSQL pool and OLAP bulkhead.
type DatabaseDiagnostics struct {
	Status       string `json:"status"`
	PoolAcquired int32  `json:"pool_acquired"`
	PoolMax      int32  `json:"pool_max"`
	OLAPInflight int64  `json:"olap_inflight"`
	OLAPMax      int    `json:"olap_max"`
	Timeouts1h   int64  `json:"timeouts_1h"`
}

// AlertingDiagnostics is a decoupled value snapshot of proactive alerting engine/dispatcher health.
type AlertingDiagnostics struct {
	Enabled             bool  `json:"enabled"`
	FiringCount         int   `json:"firing_count"`
	QueueDroppedTotal   int64 `json:"queue_dropped_total"`
	DeliveryFailures24h int64 `json:"delivery_failures_24h"`
}

// DiagnosticsProviders injects pure-value runtime diagnostics providers into Handler without reverse imports.
type DiagnosticsProviders struct {
	ModelTearingBridge  func() ModelTearingBridgeDiagnostics
	ModelHealthWatchdog func() ModelHealthWatchdogDiagnostics
	FinOpsWatchdog      func() FinOpsWatchdogDiagnostics
	Scheduler           func() SchedulerDiagnostics
	Persistence         func() PersistenceDiagnostics
	Database            func() DatabaseDiagnostics
	Alerting            func() AlertingDiagnostics
}

type subsystemStatuses struct {
	Scheduler   string `json:"scheduler"`
	Persistence string `json:"persistence"`
	Alerting    string `json:"alerting"`
}

func sanitizeTriStateSubsystem(s string) string {
	switch strings.TrimSpace(s) {
	case HealthStatusOK, HealthStatusDegraded, HealthStatusDisabled:
		return strings.TrimSpace(s)
	default:
		return HealthStatusDegraded
	}
}

func sanitizeBiStateSubsystem(s string) string {
	switch strings.TrimSpace(s) {
	case HealthStatusOK, HealthStatusDegraded:
		return strings.TrimSpace(s)
	default:
		return HealthStatusDegraded
	}
}

func sanitizePublicDBStatus(s string) string {
	switch strings.TrimSpace(s) {
	case HealthStatusOK, HealthStatusError, HealthStatusDisabled:
		return strings.TrimSpace(s)
	default:
		return HealthStatusError
	}
}

func sanitizeDiagnosticDBStatus(s string) string {
	switch strings.TrimSpace(s) {
	case HealthStatusOK, HealthStatusDegraded, HealthStatusError, HealthStatusDisabled:
		return strings.TrimSpace(s)
	default:
		return HealthStatusError
	}
}

func sanitizeSchedulerMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case "auto", "dry_run", "disabled":
		return strings.TrimSpace(mode)
	default:
		return "disabled"
	}
}

func sanitizeCodeWithWhitelist(code string, allow map[string]struct{}) string {
	c := strings.TrimSpace(code)
	if c == "" {
		return ""
	}
	if !diagCodePattern.MatchString(c) {
		return "internal_error"
	}
	if _, ok := allow[c]; !ok {
		return "internal_error"
	}
	return c
}

func normalizeUTCTimePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func sanitizeSchedulerDiagnostics(in SchedulerDiagnostics) SchedulerDiagnostics {
	out := SchedulerDiagnostics{
		PluginEnabled:       in.PluginEnabled,
		Mode:                sanitizeSchedulerMode(in.Mode),
		AutoApplyReady:      in.AutoApplyReady,
		LastTickAt:          normalizeUTCTimePtr(in.LastTickAt),
		LastSuccessAt:       normalizeUTCTimePtr(in.LastSuccessAt),
		ConsecutiveFailures: in.ConsecutiveFailures,
		LastErrorCode:       sanitizeCodeWithWhitelist(in.LastErrorCode, allowedSchedulerErrorCodes),
	}
	if out.ConsecutiveFailures < 0 {
		out.ConsecutiveFailures = 0
	}
	return out
}

func sanitizePersistenceDiagnostics(in PersistenceDiagnostics) PersistenceDiagnostics {
	return PersistenceDiagnostics{
		StateHealthy:      in.StateHealthy,
		AuditHealthy:      in.AuditHealthy,
		StateLoadDegraded: in.StateLoadDegraded,
		SafeGuardActive:   in.SafeGuardActive,
		SafeGuardReason:   sanitizeCodeWithWhitelist(in.SafeGuardReason, allowedSafeGuardReasons),
		LastErrorCode:     sanitizeCodeWithWhitelist(in.LastErrorCode, allowedPersistenceErrorCodes),
		LastErrorOp:       sanitizeCodeWithWhitelist(in.LastErrorOp, allowedPersistenceErrorOps),
		LastErrorAt:       normalizeUTCTimePtr(in.LastErrorAt),
	}
}

func sanitizeDatabaseDiagnostics(in DatabaseDiagnostics, pingStatus string, hasDB bool) (DatabaseDiagnostics, string) {
	out := DatabaseDiagnostics{
		PoolAcquired: in.PoolAcquired,
		PoolMax:      in.PoolMax,
		OLAPInflight: in.OLAPInflight,
		OLAPMax:      in.OLAPMax,
		Timeouts1h:   in.Timeouts1h,
	}
	if out.PoolAcquired < 0 {
		out.PoolAcquired = 0
	}
	if out.PoolMax < 0 {
		out.PoolMax = 0
	}
	if out.OLAPInflight < 0 {
		out.OLAPInflight = 0
	}
	if out.OLAPMax < 0 {
		out.OLAPMax = 0
	}
	if out.Timeouts1h < 0 {
		out.Timeouts1h = 0
	}

	rawStatus := strings.TrimSpace(in.Status)
	var publicStatus string
	if hasDB {
		publicStatus = sanitizePublicDBStatus(pingStatus)
		if rawStatus == HealthStatusError {
			publicStatus = HealthStatusError
		}
		if publicStatus == HealthStatusError {
			out.Status = HealthStatusError
		} else if out.Timeouts1h > 0 || rawStatus == HealthStatusDegraded {
			out.Status = HealthStatusDegraded
		} else {
			out.Status = HealthStatusOK
		}
	} else {
		if rawStatus == "" {
			out.Status = HealthStatusDisabled
			publicStatus = HealthStatusDisabled
		} else {
			out.Status = sanitizeDiagnosticDBStatus(rawStatus)
			if out.Status == HealthStatusOK && out.Timeouts1h > 0 {
				out.Status = HealthStatusDegraded
			}
			switch out.Status {
			case HealthStatusOK, HealthStatusDegraded:
				publicStatus = HealthStatusOK
			case HealthStatusDisabled:
				publicStatus = HealthStatusDisabled
			default:
				publicStatus = HealthStatusError
			}
		}
	}
	return out, sanitizePublicDBStatus(publicStatus)
}

func sanitizeAlertingDiagnostics(in AlertingDiagnostics) AlertingDiagnostics {
	out := AlertingDiagnostics{
		Enabled:             in.Enabled,
		FiringCount:         in.FiringCount,
		QueueDroppedTotal:   in.QueueDroppedTotal,
		DeliveryFailures24h: in.DeliveryFailures24h,
	}
	if out.FiringCount < 0 {
		out.FiringCount = 0
	}
	if out.QueueDroppedTotal < 0 {
		out.QueueDroppedTotal = 0
	}
	if out.DeliveryFailures24h < 0 {
		out.DeliveryFailures24h = 0
	}
	return out
}

func computeSchedulerSubsystemStatus(d SchedulerDiagnostics, hasProvider bool) string {
	if !hasProvider || !d.PluginEnabled || d.Mode == "disabled" {
		return HealthStatusDisabled
	}
	if d.ConsecutiveFailures > 0 || (d.Mode == "auto" && !d.AutoApplyReady) {
		return HealthStatusDegraded
	}
	return HealthStatusOK
}

func computePersistenceSubsystemStatus(d PersistenceDiagnostics, hasProvider bool) string {
	if !hasProvider {
		return HealthStatusOK
	}
	if !d.StateHealthy || !d.AuditHealthy || d.StateLoadDegraded || d.SafeGuardActive {
		return HealthStatusDegraded
	}
	return HealthStatusOK
}

func computeAlertingSubsystemStatus(d AlertingDiagnostics, hasProvider bool, schedulerProviderSet bool, pluginEnabled bool) string {
	if !hasProvider || (schedulerProviderSet && !pluginEnabled) || !d.Enabled {
		return HealthStatusDisabled
	}
	if d.QueueDroppedTotal > 0 || d.DeliveryFailures24h > 0 {
		return HealthStatusDegraded
	}
	return HealthStatusOK
}

type FinOpsWatchdogDiagnostics struct {
	Enabled           bool       `json:"enabled"`
	Capability        string     `json:"capability"`
	LastRunAt         *time.Time `json:"last_run_at"`
	LastStatus        string     `json:"last_status"`
	OLAPDeferredCount int64      `json:"olap_deferred_count"`
	ActiveAnomalies   int        `json:"active_anomalies"`
	Stale             bool       `json:"stale"`
}

func sanitizeWatchdog(d FinOpsWatchdogDiagnostics) FinOpsWatchdogDiagnostics {
	switch d.Capability {
	case "full", "actual_only", "unavailable":
	default:
		d.Capability = "unavailable"
	}
	switch d.LastStatus {
	case "idle", "ok", "deferred_olap", "timeout", "error", "degraded", "disabled":
	default:
		d.LastStatus = "error"
	}
	return d
}

// ModelHealthWatchdogDiagnostics contains only admin-visible snapshot fields.
type ModelHealthWatchdogDiagnostics struct {
	Enabled           bool       `json:"enabled"`
	OpsAvailable      bool       `json:"ops_available"`
	ProbesAvailable   bool       `json:"probes_available"`
	LastRunAt         *time.Time `json:"last_run_at"`
	LastStatus        string     `json:"last_status"`
	LastErrorCode     string     `json:"last_error_code"`
	OLAPDeferredCount int64      `json:"olap_deferred_count"`
	ActiveAnomalies   int        `json:"active_anomalies"`
	ZombiePlans       int        `json:"zombie_plans"`
	Stale             bool       `json:"stale"`
}

func sanitizeModelHealthWatchdog(d ModelHealthWatchdogDiagnostics) ModelHealthWatchdogDiagnostics {
	switch d.LastStatus {
	case "idle", "ok", "deferred_olap", "timeout", "error", "degraded", "disabled":
	default:
		d.LastStatus = "error"
	}
	switch d.LastErrorCode {
	case "", "olap_busy_deferred", "query_timeout", "query_error", "ops_unavailable", "probes_unavailable", "ops_and_probes_unavailable", "schema_cost_degraded", "micro_usd_overflow", "policy_version_changed", "internal_error":
	default:
		d.LastErrorCode = "internal_error"
	}
	d.LastRunAt = normalizeUTCTimePtr(d.LastRunAt)
	d.OLAPDeferredCount = max(0, d.OLAPDeferredCount)
	d.ActiveAnomalies = max(0, d.ActiveAnomalies)
	d.ZombiePlans = max(0, d.ZombiePlans)
	return d
}

type ModelTearingBridgeDiagnostics struct {
	Enabled              bool   `json:"enabled"`
	Status               string `json:"status"`
	SnapshotAgeSec       *int64 `json:"snapshot_age_sec"`
	LastWatchdogStatus   string `json:"last_watchdog_status"`
	BlockedT1Count       int    `json:"blocked_t1_count"`
	CappedT3Count        int    `json:"capped_t3_count"`
	FallbackLeaderGroups int    `json:"fallback_leader_groups"`
	ZombieDampedCount    int    `json:"zombie_damped_count"`
	LastEvaluatedAt      string `json:"last_evaluated_at,omitempty"`
}
