package telemetry

import "time"

// FinOpsPolicySnapshot keeps a single consistent policy and previous-day
// observations for all rows, without coupling scoring to the alert engine.
type FinOpsPolicySnapshot struct {
	StaleExpireHours                                                                                          int
	Version                                                                                                   int64
	MinRequests, MinActiveHours, MinEligibleReqs, MinEligibleTokens                                           int
	MinLossUSD, SpikeMultiplier, MinSpikeCostUSD, BudgetWarnPct, MinBaselineHitPct, CollapseHitPct, MinDropPP float64
	Previous                                                                                                  map[string]FinOpsObservation
}
type FinOpsObservation struct {
	DayKey, TriggerBasis string
	TodayLoss            int64
}
type FinOpsSignal struct {
	Stale                                               bool
	StaleExpireHours                                    int
	EventType, EntityKey, EntityName, Platform, Summary string
	GroupKeys                                           []string
	Active, Resolved, Critical                          bool
	ConfirmTicks, ResolveTicks                          int
	Details                                             map[string]any
	Observation                                         FinOpsObservation
}
type FinOpsAlertSnapshot struct {
	ObservedAt          time.Time
	Capability          string
	Skipped             bool
	SuspendedEventTypes map[string]bool
	Signals             []FinOpsSignal
	Preserve            map[string]bool
	PolicyVersion       int64
}
type FinOpsState struct {
	ObservingStale  bool
	Severity        string
	Pending, Firing bool
	FirstFiredAt    *time.Time
}
