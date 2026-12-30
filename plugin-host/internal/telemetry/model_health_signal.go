package telemetry

import "time"

// ModelHealthEvaluation is a complete, untruncated watchdog observation.
// Missing capabilities must not resolve open incidents.
type ModelHealthEvaluation struct {
	Now                           time.Time
	PolicyVersion                 int64
	OpsAvailable, ProbesAvailable bool
	MinSamples                    int
	Cells                         []ModelHealthSignal
	Plans                         []ModelProbeSignal
}

type ModelHealthSignal struct {
	AccountID                                                           int64
	AccountName, Platform, Model                                        string
	GroupKeys                                                           []string
	TotalRequests, SuccessCount, VisibleErrorCount, RecoveredErrorCount int64
	ErrorRatePct, SilentFailoverRatePct                                 *float64
	TTFTSampleCount                                                     int64
	TTFTP50Ms, TTFTP95Ms                                                *int
	Flags                                                               []string
	TearingErrorGapPP, TearingTTFTRatio                                 *float64
}

type ModelProbeSignal struct {
	AccountID, PlanID                     int64
	AccountName, Platform, Model          string
	GroupKeys                             []string
	Enabled                               bool
	ConsecutiveFailures                   int
	Success24h, Fail24h, Traffic7dSuccess int64
	DiagnosisCode                         string
	BalanceInsufficient                   bool
}
