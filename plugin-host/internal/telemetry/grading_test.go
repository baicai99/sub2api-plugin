package telemetry

import (
	"math"
	"slices"
	"strings"
	"testing"
)

func intPtr(v int) *int          { return &v }
func floatPtr(v float64) *float64 { return &v }

func TestClassifyErrorMECE_PriorityAndSumInvariant(t *testing.T) {
	cases := []struct {
		name string
		ev   RawErrorEvent
		want string
	}{
		{
			name: "explicit 408 timeout",
			ev:   RawErrorEvent{StatusCode: 408},
			want: CategoryTimeout,
		},
		{
			name: "explicit 504 timeout",
			ev:   RawErrorEvent{StatusCode: 504},
			want: CategoryTimeout,
		},
		{
			name: "first_output_timeout kind with status 0",
			ev:   RawErrorEvent{StatusCode: 0, Kind: "first_output_timeout"},
			want: CategoryTimeout,
		},
		{
			name: "request_error kind with status 0",
			ev:   RawErrorEvent{StatusCode: 0, Kind: "request_error"},
			want: CategoryTimeout,
		},
		{
			name: "network_error_type non-empty",
			ev:   RawErrorEvent{StatusCode: 502, NetErrType: "dial_timeout"},
			want: CategoryTimeout,
		},
		{
			name: "429 status",
			ev:   RawErrorEvent{StatusCode: 429, Message: "Too many requests"},
			want: Category429,
		},
		{
			name: "rate_limit_error type",
			ev:   RawErrorEvent{StatusCode: 0, ErrorType: "rate_limit_error"},
			want: Category429,
		},
		{
			name: "401 with timeout wording stays auth (not timeout)",
			ev:   RawErrorEvent{StatusCode: 401, Message: "OAuth token timeout expired"},
			want: CategoryAuth,
		},
		{
			name: "403 forbidden",
			ev:   RawErrorEvent{StatusCode: 403, ErrorType: "forbidden_error"},
			want: CategoryAuth,
		},
		{
			name: "credential_failover with status 0 and timeout msg stays auth",
			ev:   RawErrorEvent{StatusCode: 0, Kind: "credential_failover", Message: "deadline exceeded refreshing token"},
			want: CategoryAuth,
		},
		{
			name: "account_auth stage with status 0",
			ev:   RawErrorEvent{StatusCode: 0, Stage: "account_auth"},
			want: CategoryAuth,
		},
		{
			name: "502 with unexpected EOF becomes timeout",
			ev:   RawErrorEvent{StatusCode: 502, Message: "proxy error: unexpected EOF"},
			want: CategoryTimeout,
		},
		{
			name: "status 0 with tls handshake becomes timeout",
			ev:   RawErrorEvent{StatusCode: 0, Message: "TLS handshake timeout"},
			want: CategoryTimeout,
		},
		{
			name: "502 without timeout wording becomes 5xx",
			ev:   RawErrorEvent{StatusCode: 502, Message: "Bad Gateway from upstream"},
			want: Category5xx,
		},
		{
			name: "529 overloaded becomes 5xx",
			ev:   RawErrorEvent{StatusCode: 529, ErrorType: "overloaded_error"},
			want: Category5xx,
		},
		{
			name: "400 bad request becomes 4xx",
			ev:   RawErrorEvent{StatusCode: 400, Message: "invalid_request_error"},
			want: Category4xx,
		},
		{
			name: "404 model not found becomes 4xx",
			ev:   RawErrorEvent{StatusCode: 404, Message: "model not found"},
			want: Category4xx,
		},
		{
			name: "unknown status 0 without keywords becomes other",
			ev:   RawErrorEvent{StatusCode: 0, Message: "mystery failure"},
			want: CategoryOther,
		},
	}

	buckets := map[string]int64{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyErrorMECE(tc.ev)
			if got != tc.want {
				t.Fatalf("ClassifyErrorMECE(%+v) = %q, want %q", tc.ev, got, tc.want)
			}
			buckets[got]++
		})
	}

	sum := buckets[CategoryTimeout] + buckets[Category429] + buckets[CategoryAuth] +
		buckets[Category5xx] + buckets[Category4xx] + buckets[CategoryOther]
	if sum != int64(len(cases)) {
		t.Fatalf("MECE sum invariant broken: got %d, want %d", sum, len(cases))
	}
}

func TestComputeRates_NullAndSumInvariant(t *testing.T) {
	if e, s := ComputeRates(0, 0, true); e != nil || s != nil {
		t.Fatalf("expected nil rates for zero traffic, got %v / %v", e, s)
	}
	if e, s := ComputeRates(100, 5, false); e != nil || s != nil {
		t.Fatalf("expected nil rates when ops monitoring disabled, got %v / %v", e, s)
	}

	e, s := ComputeRates(248, 3, true)
	if e == nil || s == nil {
		t.Fatal("expected non-nil rates")
	}
	if *e != 1.21 || *s != 98.79 {
		t.Fatalf("got err=%.2f succ=%.2f, want 1.21 / 98.79", *e, *s)
	}
	if math.Abs((*e+*s)-100.0) > 1e-9 {
		t.Fatalf("sum invariant broken: %.4f + %.4f != 100", *e, *s)
	}
}

func TestEvaluateHealth_5LevelDecisionTreeAndScoreGuardrails(t *testing.T) {
	cfg := DefaultConfig()

	t.Run("AC-3 error runtime status with zero traffic is unhealthy score 0 (not idle)", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "error",
			TotalRequests:        0,
			Config:               cfg,
		})
		if grade != GradeUnhealthy {
			t.Fatalf("grade = %q, want unhealthy", grade)
		}
		if score == nil || *score != 0 {
			t.Fatalf("score = %v, want 0", score)
		}
		if !slices.Contains(reasons, "account_status_error") {
			t.Fatalf("reasons = %v, want account_status_error", reasons)
		}
	})

	t.Run("AC-2 single 401 below min_sample_count triggers immediate unhealthy score <= 25", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        2,
			ErrorAuthCount:       1,
			ErrorRatePct:         floatPtr(50.0),
			Config:               cfg,
		})
		if grade != GradeUnhealthy {
			t.Fatalf("grade = %q, want unhealthy", grade)
		}
		if score == nil || *score > 25 {
			t.Fatalf("score = %v, want <= 25", score)
		}
		if !slices.Contains(reasons, "auth_error_detected") {
			t.Fatalf("reasons = %v, want auth_error_detected", reasons)
		}
	})

	t.Run("high error rate triggers unhealthy with score <= 49", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        50,
			ErrorRatePct:         floatPtr(18.0),
			TTFTSampleCount:      44,
			TTFTP95Ms:            intPtr(900),
			Config:               cfg,
		})
		if grade != GradeUnhealthy {
			t.Fatalf("grade = %q, want unhealthy", grade)
		}
		if score == nil || *score > 49 {
			t.Fatalf("score = %v, want <= 49", score)
		}
		if !slices.Contains(reasons, "high_error_rate") {
			t.Fatalf("reasons = %v, want high_error_rate", reasons)
		}
	})

	t.Run("moderate high TTFT P95 alone is degraded (not unhealthy), while extreme stall triggers unhealthy even with ops disabled", func(t *testing.T) {
		// Reasoning-model tail latency (22s P95, 6s P50) on a clean channel -> degraded, not red unhealthy.
		gradeMod, scoreMod, reasonsMod := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        100,
			ErrorRatePct:         floatPtr(0.5),
			TTFTSampleCount:      100,
			TTFTP50Ms:            intPtr(6000),
			TTFTP95Ms:            intPtr(22000),
			Config:               cfg,
		})
		if gradeMod != GradeDegraded {
			t.Fatalf("moderate TTFT P95 (22s) with 99.5%% SR: grade = %q, want degraded", gradeMod)
		}
		if scoreMod == nil || *scoreMod < 50 || *scoreMod > 79 {
			t.Fatalf("score = %v, want 50..79", scoreMod)
		}
		if !slices.Contains(reasonsMod, "high_ttft_p95") {
			t.Fatalf("reasons = %v, want high_ttft_p95", reasonsMod)
		}

		// Extreme TTFT stall (50s P95 >= 45s) triggers unhealthy even when ops monitoring is disabled.
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: false,
			AccountRuntimeStatus: "active",
			TotalRequests:        20,
			ErrorRatePct:         nil,
			TTFTSampleCount:      20,
			TTFTP95Ms:            intPtr(50000),
			Config:               cfg,
		})
		if grade != GradeUnhealthy {
			t.Fatalf("grade = %q, want unhealthy", grade)
		}
		if score == nil || *score > 49 {
			t.Fatalf("score = %v, want <= 49", score)
		}
		if !slices.Contains(reasons, "high_ttft_p95") {
			t.Fatalf("reasons = %v, want high_ttft_p95", reasons)
		}
	})

	t.Run("rate limited now triggers degraded in 50..79", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			IsRateLimitedNow:     true,
			TotalRequests:        100,
			ErrorRatePct:         floatPtr(0.5),
			TTFTSampleCount:      100,
			TTFTP95Ms:            intPtr(800),
			Config:               cfg,
		})
		if grade != GradeDegraded {
			t.Fatalf("grade = %q, want degraded", grade)
		}
		if score == nil || *score < 50 || *score > 79 {
			t.Fatalf("score = %v, want 50..79", score)
		}
		if !slices.Contains(reasons, "rate_limited_now") {
			t.Fatalf("reasons = %v, want rate_limited_now", reasons)
		}
	})

	t.Run("elevated TTFT and elevated error rate triggers degraded in 50..79", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        100,
			ErrorRatePct:         floatPtr(8.0),
			TTFTSampleCount:      100,
			TTFTP95Ms:            intPtr(12000),
			Config:               cfg,
		})
		if grade != GradeDegraded {
			t.Fatalf("grade = %q, want degraded", grade)
		}
		if score == nil || *score < 50 || *score > 79 {
			t.Fatalf("score = %v, want 50..79", score)
		}
		if !slices.Contains(reasons, "elevated_error_rate") || !slices.Contains(reasons, "elevated_ttft_p95") {
			t.Fatalf("unexpected reasons: %v", reasons)
		}
	})

	t.Run("zero traffic active account is idle with nil score", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        0,
			Config:               cfg,
		})
		if grade != GradeIdle || score != nil || !slices.Equal(reasons, []string{"no_traffic"}) {
			t.Fatalf("got grade=%q score=%v reasons=%v", grade, score, reasons)
		}
	})

	t.Run("AC-4 ops_monitoring_enabled=false caps grade at insufficient (never healthy)", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: false,
			AccountRuntimeStatus: "active",
			TotalRequests:        100,
			ErrorRatePct:         nil,
			TTFTSampleCount:      100,
			TTFTP95Ms:            intPtr(700),
			Config:               cfg,
		})
		if grade != GradeInsufficient {
			t.Fatalf("grade = %q, want insufficient", grade)
		}
		if score != nil {
			t.Fatalf("score = %v, want nil", score)
		}
		if !slices.Contains(reasons, "ops_monitoring_disabled") {
			t.Fatalf("reasons = %v, want ops_monitoring_disabled", reasons)
		}
	})

	t.Run("low sample count below min_sample_count is insufficient", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        3,
			ErrorRatePct:         floatPtr(33.33),
			TTFTSampleCount:      2,
			TTFTP95Ms:            intPtr(9000),
			Config:               cfg,
		})
		if grade != GradeInsufficient || score != nil || !slices.Contains(reasons, "low_sample_count") {
			t.Fatalf("got grade=%q score=%v reasons=%v", grade, score, reasons)
		}
	})

	t.Run("healthy account scores 80..100 with empty reasons", func(t *testing.T) {
		grade, score, reasons := EvaluateHealth(GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        248,
			ErrorRatePct:         floatPtr(1.21),
			TTFTSampleCount:      230,
			TTFTP95Ms:            intPtr(1380),
			Config:               cfg,
		})
		if grade != GradeHealthy {
			t.Fatalf("grade = %q, want healthy", grade)
		}
		if score == nil || *score < 80 || *score > 100 {
			t.Fatalf("score = %v, want 80..100", score)
		}
		if len(reasons) != 0 {
			t.Fatalf("reasons = %v, want empty", reasons)
		}
	})

	t.Run("cache hit rate thresholds never affect EvaluateHealth outage grade", func(t *testing.T) {
		cfgStrictCache := DefaultConfig()
		cfgStrictCache.Scoring.Dimensions.CacheRate = BoolPtr(true)
		cfgStrictCache.Scoring.CacheRate = ScoringCacheRateCfg{
			GoodPct:        95.0,
			WarnPct:        80.0,
			MinInputTokens: 1024,
			MinRequests:    1,
		}

		baseIn := GradeInput{
			OpsMonitoringEnabled: true,
			AccountRuntimeStatus: "active",
			TotalRequests:        120,
			ErrorRatePct:         floatPtr(0.5),
			TTFTSampleCount:      120,
			TTFTP95Ms:            intPtr(900),
			Config:               cfg,
		}
		g1, s1, r1 := EvaluateHealth(baseIn)

		strictIn := baseIn
		strictIn.Config = cfgStrictCache
		g2, s2, r2 := EvaluateHealth(strictIn)

		if g1 != GradeHealthy || g2 != g1 {
			t.Fatalf("expected identical healthy grade regardless of cache config: g1=%q g2=%q", g1, g2)
		}
		if s1 == nil || s2 == nil || *s1 != *s2 {
			t.Fatalf("expected identical health score regardless of cache config: s1=%v s2=%v", s1, s2)
		}
		if !slices.Equal(r1, r2) || len(r2) != 0 {
			t.Fatalf("expected empty reasons regardless of cache config: r1=%v r2=%v", r1, r2)
		}
	})
}

func TestComputeCacheTotalInputTokensAndHitRatePct(t *testing.T) {
	totalCases := []struct {
		name     string
		input    int64
		creation int64
		read     int64
		want     int64
	}{
		{name: "normal positive sum", input: 1000, creation: 2000, read: 7000, want: 10000},
		{name: "all zeros", input: 0, creation: 0, read: 0, want: 0},
		{name: "negative input clamped", input: -500, creation: 1000, read: 3000, want: 4000},
		{name: "negative creation clamped", input: 500, creation: -100, read: 1500, want: 2000},
		{name: "negative read clamped", input: 500, creation: 500, read: -999, want: 1000},
		{name: "all negative clamped to zero", input: -1, creation: -2, read: -3, want: 0},
	}
	for _, tc := range totalCases {
		t.Run("total/"+tc.name, func(t *testing.T) {
			got := ComputeCacheTotalInputTokens(tc.input, tc.creation, tc.read)
			if got != tc.want {
				t.Fatalf("ComputeCacheTotalInputTokens(%d,%d,%d) = %d, want %d",
					tc.input, tc.creation, tc.read, got, tc.want)
			}
		})
	}

	rateCases := []struct {
		name    string
		read    int64
		total   int64
		wantNil bool
		wantPct float64
	}{
		{name: "zero denominator returns nil", read: 0, total: 0, wantNil: true},
		{name: "negative denominator returns nil", read: 100, total: -50, wantNil: true},
		{name: "zero cache read is 0%", read: 0, total: 10000, wantPct: 0.0},
		{name: "50% hit rate", read: 5000, total: 10000, wantPct: 50.0},
		{name: "81.83% rounded to 2 decimals", read: 8183, total: 10000, wantPct: 81.83},
		{name: "100% hit rate", read: 12000, total: 12000, wantPct: 100.0},
		{name: "read exceeding total clamped to 100%", read: 15000, total: 10000, wantPct: 100.0},
		{name: "negative read clamped to 0%", read: -250, total: 10000, wantPct: 0.0},
	}
	for _, tc := range rateCases {
		t.Run("rate/"+tc.name, func(t *testing.T) {
			got := ComputeCacheHitRatePct(tc.read, tc.total)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("ComputeCacheHitRatePct(%d,%d) = %.2f, want nil", tc.read, tc.total, *got)
				}
				return
			}
			if got == nil {
				t.Fatalf("ComputeCacheHitRatePct(%d,%d) = nil, want %.2f", tc.read, tc.total, tc.wantPct)
			}
			if math.Abs(*got-tc.wantPct) > 1e-9 {
				t.Fatalf("ComputeCacheHitRatePct(%d,%d) = %.4f, want %.4f", tc.read, tc.total, *got, tc.wantPct)
			}
		})
	}
}

func TestClassifyErrorPolicy_ProductionCalibratedRules(t *testing.T) {
	cases := []struct {
		name       string
		ev         RawErrorEvent
		wantCat    string
		wantExempt bool
		wantReason string
	}{
		// --- Penalized upstream faults ---
		{
			name:       "429 real rate limit is penalized",
			ev:         RawErrorEvent{StatusCode: 429, ErrorType: "rate_limit_error", Message: "Rate limit exceeded, too many concurrent requests"},
			wantCat:    Category429,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "403 Cloudflare WAF 1010 is penalized 5xx (not fatal auth)",
			ev:         RawErrorEvent{StatusCode: 403, Message: "error code: 1010"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "403 Cloudflare WAF 1020 is penalized 5xx (not fatal auth)",
			ev:         RawErrorEvent{StatusCode: 403, Message: "Access denied: error code: 1020"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "403 group deleted is penalized auth",
			ev:         RawErrorEvent{StatusCode: 403, Message: "upstream group has been deleted"},
			wantCat:    CategoryAuth,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "403 group does not exist is penalized auth (not model_unsupported)",
			ev:         RawErrorEvent{StatusCode: 403, Message: "group does not exist"},
			wantCat:    CategoryAuth,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "403 disallowed is penalized auth",
			ev:         RawErrorEvent{StatusCode: 403, Message: "account is disallowed for this endpoint"},
			wantCat:    CategoryAuth,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "401 OAuth token expired is penalized auth",
			ev:         RawErrorEvent{StatusCode: 401, Message: "OAuth token timeout expired"},
			wantCat:    CategoryAuth,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "524 Cloudflare origin timeout is penalized timeout",
			ev:         RawErrorEvent{StatusCode: 524, Message: "A timeout occurred"},
			wantCat:    CategoryTimeout,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "408 timeout is penalized timeout",
			ev:         RawErrorEvent{StatusCode: 408, Message: "request timeout"},
			wantCat:    CategoryTimeout,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "504 gateway timeout is penalized timeout",
			ev:         RawErrorEvent{StatusCode: 504, Message: "Gateway Time-out"},
			wantCat:    CategoryTimeout,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "499 with timeout message stays penalized timeout even if error_owner=client",
			ev:         RawErrorEvent{StatusCode: 499, ErrorOwner: "client", Message: "context deadline exceeded while reading upstream"},
			wantCat:    CategoryTimeout,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "499 with connection reset stays penalized timeout",
			ev:         RawErrorEvent{StatusCode: 499, ErrorOwner: "client", Message: "read tcp: connection reset by peer"},
			wantCat:    CategoryTimeout,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "499 with dial error stays penalized timeout",
			ev:         RawErrorEvent{StatusCode: 499, Message: "dial tcp 1.2.3.4:443: i/o error"},
			wantCat:    CategoryTimeout,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "499 with stream error stays penalized timeout",
			ev:         RawErrorEvent{StatusCode: 499, Message: "http2: stream error: INTERNAL_ERROR"},
			wantCat:    CategoryTimeout,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "500 stream_failed is penalized 5xx",
			ev:         RawErrorEvent{StatusCode: 500, Message: "stream_failed: internal upstream error"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "502 bad gateway is penalized 5xx",
			ev:         RawErrorEvent{StatusCode: 502, Message: "Bad Gateway"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "520/521 Cloudflare origin error is penalized 5xx",
			ev:         RawErrorEvent{StatusCode: 521, Message: "Web server is down"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "529 overloaded is penalized 5xx",
			ev:         RawErrorEvent{StatusCode: 529, ErrorType: "overloaded_error", Message: "Overloaded"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "multi-hop safety: 403 WAF 1010 with outer error_owner=client stays penalized 5xx",
			ev:         RawErrorEvent{StatusCode: 403, ErrorOwner: "client", Message: "error code: 1010"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},
		{
			name:       "multi-hop safety: 500 with outer error_owner=client stays penalized 5xx",
			ev:         RawErrorEvent{StatusCode: 500, ErrorOwner: "client", Message: "upstream panic"},
			wantCat:    Category5xx,
			wantExempt: false,
			wantReason: "",
		},

		// --- E1: Balance / quota exhausted ---
		{
			name:       "403 Insufficient account balance is exempt (never auth hard-cap)",
			ev:         RawErrorEvent{StatusCode: 403, Message: "Insufficient account balance"},
			wantCat:    CategoryAuth,
			wantExempt: true,
			wantReason: ExemptReasonBalanceInsufficient,
		},
		{
			name:       "403 Insufficient user quota (NewAPI) is exempt balance_insufficient",
			ev:         RawErrorEvent{StatusCode: 403, Message: "Insufficient user quota, remaining quota: ¥-0.017902"},
			wantCat:    CategoryAuth,
			wantExempt: true,
			wantReason: ExemptReasonBalanceInsufficient,
		},
		{
			name:       "403 JSON insufficient_user_quota code is exempt balance_insufficient",
			ev:         RawErrorEvent{StatusCode: 403, Message: `{"error":{"code":"insufficient_user_quota","message":"quota exhausted"}}`},
			wantCat:    CategoryAuth,
			wantExempt: true,
			wantReason: ExemptReasonBalanceInsufficient,
		},
		{
			name:       "429 Not enough quota to pre-consume is exempt balance_insufficient",
			ev:         RawErrorEvent{StatusCode: 429, Message: "Not enough quota to pre-consume for this request"},
			wantCat:    Category429,
			wantExempt: true,
			wantReason: ExemptReasonBalanceInsufficient,
		},
		{
			name:       "403 Chinese balance message is exempt balance_insufficient",
			ev:         RawErrorEvent{StatusCode: 403, Message: "账户余额不足，本次请求需预留约 0.12 USD"},
			wantCat:    CategoryAuth,
			wantExempt: true,
			wantReason: ExemptReasonBalanceInsufficient,
		},
		{
			name:       "524 with balance exhausted message is exempt balance_insufficient",
			ev:         RawErrorEvent{StatusCode: 524, Message: "余额不足"},
			wantCat:    CategoryTimeout,
			wantExempt: true,
			wantReason: ExemptReasonBalanceInsufficient,
		},

		// --- E2: Unsupported model ---
		{
			name:       "404 not supported by any configured account",
			ev:         RawErrorEvent{StatusCode: 404, Message: "model claude-3-99 is not supported by any configured account"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonModelUnsupported,
		},
		{
			name:       "404 model not found",
			ev:         RawErrorEvent{StatusCode: 404, Message: "Model `gpt-5-turbo` not found"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonModelUnsupported,
		},
		{
			name:       "400 model is not available",
			ev:         RawErrorEvent{StatusCode: 400, Message: "The model o3-mini is not available on this tier"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonModelUnsupported,
		},
		{
			name:       "400 unknown provider for model",
			ev:         RawErrorEvent{StatusCode: 400, Message: "unknown provider for model: deepseek-x"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonModelUnsupported,
		},
		{
			name:       "404 does not exist",
			ev:         RawErrorEvent{StatusCode: 404, Message: "The model `claude-opus-99` does not exist"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonModelUnsupported,
		},

		// --- E3: Content / usage policy refusal ---
		{
			name:       "400 usage policy refusal",
			ev:         RawErrorEvent{StatusCode: 400, Message: "Request blocked due to usage policy violation"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonContentPolicy,
		},
		{
			name:       "403 flagged as potentially violating",
			ev:         RawErrorEvent{StatusCode: 403, Message: "Your prompt was flagged as potentially violating our safety rules"},
			wantCat:    CategoryAuth,
			wantExempt: true,
			wantReason: ExemptReasonContentPolicy,
		},
		{
			name:       "502 Chinese content audit hit",
			ev:         RawErrorEvent{StatusCode: 502, Message: "内容审计命中风险规则，请修改输入"},
			wantCat:    Category5xx,
			wantExempt: true,
			wantReason: ExemptReasonContentPolicy,
		},
		{
			name:       "400 Chinese content policy violation",
			ev:         RawErrorEvent{StatusCode: 400, Message: "您的请求违反了我们的内容政策"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonContentPolicy,
		},
		{
			name:       "403 Chinese fraud policy violation",
			ev:         RawErrorEvent{StatusCode: 403, Message: "该内容违反了关于潜在欺诈的规定"},
			wantCat:    CategoryAuth,
			wantExempt: true,
			wantReason: ExemptReasonContentPolicy,
		},
		{
			name:       "400 assistant refusal string with apostrophes",
			ev:         RawErrorEvent{StatusCode: 400, Message: "I'm sorry, I can't help with that request."},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonContentPolicy,
		},
		{
			name:       "502 cyber_policy refusal",
			ev:         RawErrorEvent{StatusCode: 502, Message: "blocked by cyber_policy filter"},
			wantCat:    Category5xx,
			wantExempt: true,
			wantReason: ExemptReasonContentPolicy,
		},

		// --- E4: Client request / protocol / param errors ---
		{
			name:       "502 encrypted content could not be verified",
			ev:         RawErrorEvent{StatusCode: 502, Message: "The encrypted content gAAAA... could not be verified"},
			wantCat:    Category5xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "403 cannot prove ownership of opaque conversation state",
			ev:         RawErrorEvent{StatusCode: 403, Message: "Cannot prove ownership of opaque conversation state"},
			wantCat:    CategoryAuth,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 function_call_output requires item_reference",
			ev:         RawErrorEvent{StatusCode: 400, Message: "function_call_output requires item_reference"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 invalid signature in thinking block",
			ev:         RawErrorEvent{StatusCode: 400, Message: "Invalid `signature` in `thinking` block"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 does not support top-level tool",
			ev:         RawErrorEvent{StatusCode: 400, Message: "model does not support top-level tool_choice"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 does not support temperature",
			ev:         RawErrorEvent{StatusCode: 400, Message: "This model does not support custom temperature"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 does not support prefill",
			ev:         RawErrorEvent{StatusCode: 400, Message: "This model does not support assistant prefill"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 invalid type for 'input'",
			ev:         RawErrorEvent{StatusCode: 400, Message: "Invalid type for 'input': expected array"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 one of input or previous_response_id",
			ev:         RawErrorEvent{StatusCode: 400, Message: `Must specify one of "input" or "previous_response_id"`},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "422 string should have at least",
			ev:         RawErrorEvent{StatusCode: 422, Message: "String should have at least 1 character"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 invalid json request body",
			ev:         RawErrorEvent{StatusCode: 400, Message: "invalid json request body: unexpected EOF"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "413 request payload is too large",
			ev:         RawErrorEvent{StatusCode: 413, Message: "Request payload is too large"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 model is required",
			ev:         RawErrorEvent{StatusCode: 400, Message: "model is required"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 image data is invalid",
			ev:         RawErrorEvent{StatusCode: 400, Message: "image data is invalid"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 mask/markup unsupported",
			ev:         RawErrorEvent{StatusCode: 400, Message: "mask/markup 暂不支持当前模型"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 context_length_exceeded",
			ev:         RawErrorEvent{StatusCode: 400, Message: "error: context_length_exceeded"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 maximum context length",
			ev:         RawErrorEvent{StatusCode: 400, Message: "This model's maximum context length is 200000 tokens"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 too many tokens",
			ev:         RawErrorEvent{StatusCode: 400, Message: "prompt has too many tokens"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "400 invalid value:",
			ev:         RawErrorEvent{StatusCode: 400, Message: "Invalid value: 'foo' is not a valid reasoning effort"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "499 plain client cancel with error_owner=client is exempt client_invalid_request",
			ev:         RawErrorEvent{StatusCode: 499, ErrorOwner: "client", Message: "context canceled"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},
		{
			name:       "0 with error_owner=client is exempt client_invalid_request",
			ev:         RawErrorEvent{StatusCode: 0, ErrorOwner: "client", Message: "client closed before response"},
			wantCat:    CategoryOther,
			wantExempt: true,
			wantReason: ExemptReasonClientInvalidReq,
		},

		// --- E5: Remaining non-timeout 4xx ---
		{
			name:       "400 generic bad request without error_owner is exempt client_4xx",
			ev:         RawErrorEvent{StatusCode: 400, Message: "malformed parameter xyz"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClient4xx,
		},
		{
			name:       "405 method not allowed is exempt client_4xx",
			ev:         RawErrorEvent{StatusCode: 405, Message: "Method Not Allowed"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClient4xx,
		},
		{
			name:       "499 plain cancel without error_owner is exempt client_4xx",
			ev:         RawErrorEvent{StatusCode: 499, Message: "client aborted request"},
			wantCat:    Category4xx,
			wantExempt: true,
			wantReason: ExemptReasonClient4xx,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCat, gotExempt, gotReason := ClassifyErrorPolicy(tc.ev)
			if gotCat != tc.wantCat || gotExempt != tc.wantExempt || gotReason != tc.wantReason {
				t.Fatalf("ClassifyErrorPolicy(%+v) = (%q, %v, %q), want (%q, %v, %q)",
					tc.ev, gotCat, gotExempt, gotReason, tc.wantCat, tc.wantExempt, tc.wantReason)
			}
			// ClassifyErrorMECE must always match ClassifyErrorPolicy's category.
			if mece := ClassifyErrorMECE(tc.ev); mece != gotCat {
				t.Fatalf("ClassifyErrorMECE(%+v) = %q, want %q", tc.ev, mece, gotCat)
			}
		})
	}
}

func TestClassifiedEventsCTE_ContractAndParity(t *testing.T) {
	requiredTokens := []string{
		"o.id AS log_id",
		"DISTINCT ON (log_id, account_id)",
		"o.upstream_error_detail",
		"AS err_match_text",
		"error[[:space:]]*code:[[:space:]]*(1010|1020)",
		"blocked access based on your browser''?s signature",
		"stream_failed_after_output",
		"encrypted (function output )?content.*could not be (verified|decrypted|decoded)",
		"insufficient_user_quota",
		"ev->>'detail'",
		"o.error_owner",
		"err_status IN (408, 504, 524)",
		"err_status = 499",
		"'balance_insufficient'",
		"'model_unsupported'",
		"'content_policy'",
		"'client_invalid_request'",
		"'client_4xx'",
		"AS exempt_reason",
		"AS is_exempt",
		"$1", "$2", "$3", "$4",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(ClassifiedEventsCTE, tok) {
			t.Fatalf("ClassifiedEventsCTE missing required token %q", tok)
		}
	}
	// Ensure CTE keeps exact $1..$4 parameters so callers appending $5/$6 never break.
	if strings.Contains(ClassifiedEventsCTE, "$5") {
		t.Fatal("ClassifiedEventsCTE must not reference $5 (reserved for caller suffixes)")
	}
}

func TestClassifyErrorPolicy_MidStream403WAFSignatureAndEncryptedReasoning(t *testing.T) {
	// 1. Mid-stream downstream relay 403 (stream_failed_after_output) -> 5xx, NOT fatal auth.
	cat, exempt, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 403,
		Kind:       "stream_failed_after_output",
		ErrorType:  "upstream_error",
		Message:    "Upstream access forbidden, please contact administrator",
	})
	if cat != Category5xx || exempt {
		t.Fatalf("mid-stream relay 403 got (%q, %v), want (%q, false)", cat, exempt, Category5xx)
	}

	// 2. Cloudflare 1010 human-readable browser signature block (image accounts) -> 5xx, NOT fatal auth.
	cat2, exempt2, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 403,
		Kind:       "failover",
		ErrorType:  "upstream_error",
		Message:    "The site owner has blocked access based on your browser's signature.",
	})
	if cat2 != Category5xx || exempt2 {
		t.Fatalf("Cloudflare browser signature 403 got (%q, %v), want (%q, false)", cat2, exempt2, Category5xx)
	}

	// 3. Cross-line encrypted reasoning 400/502 -> exempt client_invalid_request.
	cat3, exempt3, reason3 := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 400,
		ErrorType:  "invalid_request_error",
		Message:    "Encrypted function output content could not be decrypted or decoded. The conversation history carries encrypted reasoning from another line.",
	})
	if cat3 != Category4xx || !exempt3 || reason3 != ExemptReasonClientInvalidReq {
		t.Fatalf("encrypted reasoning error got (%q, %v, %q), want (%q, true, %q)", cat3, exempt3, reason3, Category4xx, ExemptReasonClientInvalidReq)
	}

	// 4. Genuine 401 Invalid API key & 403 No permission stay fatal auth.
	for _, tc := range []RawErrorEvent{
		{StatusCode: 401, Kind: "failover", Message: "Invalid API key"},
		{StatusCode: 403, Kind: "failover", Message: "No permission to access group Gemini"},
	} {
		c, ex, _ := ClassifyErrorPolicy(tc)
		if c != CategoryAuth || ex {
			t.Fatalf("real auth failure %+v got (%q, %v), want (%q, false)", tc, c, ex, CategoryAuth)
		}
	}
}

func TestEvaluateHealth_CounterEvidenceGuardrailsForAuthAndTTFT(t *testing.T) {
	cfg := DefaultConfig()

	// 1. Isolated 1 auth error out of 6,633 reqs (99.86% SR) -> degraded isolated_auth_error (NOT red unhealthy 25).
	grade, score, reasons := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        6633,
		ErrorAuthCount:       1,
		ErrorRatePct:         floatPtr(0.14),
		TTFTSampleCount:      6620,
		TTFTP50Ms:            intPtr(5580),
		TTFTP95Ms:            intPtr(11431),
		Config:               cfg,
	})
	if grade != GradeDegraded || score == nil || *score < 50 || *score > 79 {
		t.Fatalf("isolated 1/6633 auth error got grade=%q score=%v reasons=%v, want degraded (50..79)", grade, score, reasons)
	}
	if !slices.Contains(reasons, "isolated_auth_error") {
		t.Fatalf("expected isolated_auth_error reason, got %v", reasons)
	}

	// 2. Real auth outage (2%+ auth rate or <95% avail) -> stays red unhealthy <= 25.
	gradeBad, scoreBad, reasonsBad := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        100,
		ErrorAuthCount:       3,
		ErrorRatePct:         floatPtr(3.0),
		Config:               cfg,
	})
	if gradeBad != GradeUnhealthy || scoreBad == nil || *scoreBad > 25 || !slices.Contains(reasonsBad, "auth_error_detected") {
		t.Fatalf("3%% auth rate must stay unhealthy <= 25, got grade=%q score=%v reasons=%v", gradeBad, scoreBad, reasonsBad)
	}

	// 3. High TTFT P95 (25s) WITH elevated error rate (6% >= 5%) -> unhealthy <= 49.
	gradeCombo, scoreCombo, reasonsCombo := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        100,
		ErrorRatePct:         floatPtr(6.0),
		TTFTSampleCount:      94,
		TTFTP50Ms:            intPtr(6000),
		TTFTP95Ms:            intPtr(25000),
		Config:               cfg,
	})
	if gradeCombo != GradeUnhealthy || scoreCombo == nil || *scoreCombo > 49 || !slices.Contains(reasonsCombo, "high_ttft_p95") {
		t.Fatalf("high TTFT + elevated error rate must be unhealthy <= 49, got grade=%q score=%v reasons=%v", gradeCombo, scoreCombo, reasonsCombo)
	}

	// 4. Reasoning tail P95=53s with fast median P50=5.3s and 99.5% SR -> degraded (NOT unhealthy).
	gradeTail, scoreTail, _ := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        2836,
		ErrorRatePct:         floatPtr(0.53),
		TTFTSampleCount:      2800,
		TTFTP50Ms:            intPtr(5260),
		TTFTP95Ms:            intPtr(53787),
		Config:               cfg,
	})
	if gradeTail != GradeDegraded || scoreTail == nil || *scoreTail < 50 {
		t.Fatalf("fast-median reasoning tail (P50=5.3s, P95=53.8s, 99.5%% SR) want degraded, got grade=%q score=%v", gradeTail, scoreTail)
	}

	// 5. Extreme full-channel stall (P50=16s, P95=50s) -> unhealthy <= 49.
	gradeStall, scoreStall, _ := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        100,
		ErrorRatePct:         floatPtr(0.5),
		TTFTSampleCount:      100,
		TTFTP50Ms:            intPtr(16000),
		TTFTP95Ms:            intPtr(50000),
		Config:               cfg,
	})
	if gradeStall != GradeUnhealthy || scoreStall == nil || *scoreStall > 49 {
		t.Fatalf("extreme full-channel stall (P50=16s, P95=50s) want unhealthy <= 49, got grade=%q score=%v", gradeStall, scoreStall)
	}
}

func TestTPS_HelpersPenaltyAndHealthGrading(t *testing.T) {
	// 1. ComputeWeightedTPS bounds & sanity cap
	if got := ComputeWeightedTPS(0, 1000); got != nil {
		t.Fatalf("ComputeWeightedTPS(0, 1000) = %v, want nil", got)
	}
	if got := ComputeWeightedTPS(100, 0); got != nil {
		t.Fatalf("ComputeWeightedTPS(100, 0) = %v, want nil", got)
	}
	if got := ComputeWeightedTPS(400, 10000); got == nil || *got != 40.0 {
		t.Fatalf("ComputeWeightedTPS(400, 10000) = %v, want 40.0", got)
	}
	if got := ComputeWeightedTPS(50000, 1000); got == nil || *got != TPSMaxSanityCap {
		t.Fatalf("ComputeWeightedTPS sanity cap = %v, want %.1f", got, TPSMaxSanityCap)
	}

	// 2. ResolveEffectiveTPS: decode preferred (0.7*P50 + 0.3*Avg), E2E fallback when decode==0
	p50 := 30.0
	eff, avg, gotP50, n, src := ResolveEffectiveTPS(10, 4000, 100000, &p50, 5, 1000, 100000)
	if src != TPSSourceDecode || n != 10 || eff == nil || *eff != 33.0 || avg == nil || *avg != 40.0 || gotP50 == nil || *gotP50 != 30.0 {
		t.Fatalf("unexpected decode ResolveEffectiveTPS: eff=%v avg=%v p50=%v n=%d src=%q", eff, avg, gotP50, n, src)
	}
	effE2E, avgE2E, p50E2E, nE2E, srcE2E := ResolveEffectiveTPS(0, 0, 0, nil, 6, 1200, 60000)
	if srcE2E != TPSSourceE2EFallback || nE2E != 6 || effE2E == nil || *effE2E != 20.0 || avgE2E == nil || *avgE2E != 20.0 || p50E2E != nil {
		t.Fatalf("unexpected e2e fallback ResolveEffectiveTPS: eff=%v avg=%v p50=%v n=%d src=%q", effE2E, avgE2E, p50E2E, nE2E, srcE2E)
	}

	// 3. ComputeTPSPenalty: >=25 -> 0; monotonic increase as TPS drops below 25; E2E 0.7x factor
	if p := ComputeTPSPenalty(35.0, 25.0, 25.0, 20, TPSSourceDecode); p != 0 {
		t.Fatalf("expected 0 penalty at 35 TPS, got %.2f", p)
	}
	if p := ComputeTPSPenalty(25.0, 25.0, 25.0, 20, TPSSourceDecode); p != 0 {
		t.Fatalf("expected 0 penalty at exact warn threshold 25 TPS, got %.2f", p)
	}
	p20 := ComputeTPSPenalty(20.0, 25.0, 25.0, 20, TPSSourceDecode)
	p15 := ComputeTPSPenalty(15.0, 25.0, 25.0, 20, TPSSourceDecode)
	p10 := ComputeTPSPenalty(10.0, 25.0, 25.0, 20, TPSSourceDecode)
	p5 := ComputeTPSPenalty(5.0, 25.0, 25.0, 20, TPSSourceDecode)
	if !(0 < p20 && p20 < p15 && p15 < p10 && p10 < p5 && p5 <= 25.0) {
		t.Fatalf("expected strictly monotonic TPS penalty below 25: p20=%.2f p15=%.2f p10=%.2f p5=%.2f", p20, p15, p10, p5)
	}
	p15LowN := ComputeTPSPenalty(15.0, 25.0, 25.0, 3, TPSSourceDecode)
	if !(p15LowN > 0 && p15LowN < p15) {
		t.Fatalf("expected confidence damping at n=3 vs n=20: n3=%.2f n20=%.2f", p15LowN, p15)
	}
	p15E2E := ComputeTPSPenalty(15.0, 25.0, 25.0, 20, TPSSourceE2EFallback)
	if !(p15E2E > 0 && p15E2E < p15) {
		t.Fatalf("expected E2E fallback 0.7x gentle factor: e2e=%.2f decode=%.2f", p15E2E, p15)
	}

	// 4. EvaluateHealth: low TPS (<25 with >=3 samples) degrades healthy account; >=25 stays healthy; disabled toggle ignores
	cfg := DefaultConfig()
	gFast, sFast, rFast := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        50,
		ErrorRatePct:         floatPtr(0.0),
		TTFTSampleCount:      50,
		TTFTP95Ms:            intPtr(1200),
		TPSSampleCount:       20,
		TPSEffective:         floatPtr(35.0),
		TPSSource:            TPSSourceDecode,
		Config:               cfg,
	})
	if gFast != GradeHealthy || sFast == nil || *sFast < 90 || len(rFast) != 0 {
		t.Fatalf("35 TPS account must stay healthy: grade=%q score=%v reasons=%v", gFast, sFast, rFast)
	}

	gSlow, sSlow, rSlow := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        50,
		ErrorRatePct:         floatPtr(0.0),
		TTFTSampleCount:      50,
		TTFTP95Ms:            intPtr(1200),
		TPSSampleCount:       20,
		TPSEffective:         floatPtr(14.0),
		TPSSource:            TPSSourceDecode,
		Config:               cfg,
	})
	if gSlow != GradeDegraded || sSlow == nil || *sSlow < 50 || *sSlow > 79 || !slices.Contains(rSlow, "low_tps") {
		t.Fatalf("14 TPS account must be degraded with low_tps: grade=%q score=%v reasons=%v", gSlow, sSlow, rSlow)
	}

	// Low sample count (2 < min_samples=3) does not degrade
	gLowN, _, rLowN := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        50,
		ErrorRatePct:         floatPtr(0.0),
		TTFTSampleCount:      50,
		TTFTP95Ms:            intPtr(1200),
		TPSSampleCount:       2,
		TPSEffective:         floatPtr(10.0),
		TPSSource:            TPSSourceDecode,
		Config:               cfg,
	})
	if gLowN != GradeHealthy || slices.Contains(rLowN, "low_tps") {
		t.Fatalf("2 TPS samples (< min_samples=3) must not degrade: grade=%q reasons=%v", gLowN, rLowN)
	}

	// Disabling TPS penalty keeps account healthy
	cfgOff := cfg.Clone()
	cfgOff.Scoring.TPS.Enabled = BoolPtr(false)
	gOff, _, rOff := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true,
		AccountRuntimeStatus: "active",
		TotalRequests:        50,
		ErrorRatePct:         floatPtr(0.0),
		TTFTSampleCount:      50,
		TTFTP95Ms:            intPtr(1200),
		TPSSampleCount:       20,
		TPSEffective:         floatPtr(10.0),
		TPSSource:            TPSSourceDecode,
		Config:               cfgOff,
	})
	if gOff != GradeHealthy || slices.Contains(rOff, "low_tps") {
		t.Fatalf("disabled TPS must not degrade: grade=%q reasons=%v", gOff, rOff)
	}
}

func TestClassifyErrorPolicy_V2ProdHardening(t *testing.T) {
	// 1. Transient relay-busy 403 without credential-revocation markers -> 5xx, NOT fatal auth.
	cat, exempt, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 403,
		ErrorType:  "upstream_error",
		Message:    "Upstream service temporarily unavailable, please retry. Other lines were tried and failed.",
	})
	if cat != Category5xx || exempt {
		t.Fatalf("transient relay-busy 403 got (%q, %v), want (%q, false)", cat, exempt, Category5xx)
	}

	// 2. Real revoked / disabled-group 403 -> MUST remain auth & IsHardAuthMessage=true.
	msgRevoked := "API Key 所属分组已停用"
	catRev, exemptRev, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 403,
		ErrorType:  "upstream_error",
		Message:    msgRevoked,
	})
	if catRev != CategoryAuth || exemptRev || !IsHardAuthMessage(msgRevoked) {
		t.Fatalf("disabled-group 403 got (%q, %v, hardAuth=%v), want (%q, false, true)",
			catRev, exemptRev, IsHardAuthMessage(msgRevoked), CategoryAuth)
	}

	// 3. Explicit auth error mentioning "please retry" must NOT be downgraded to 5xx.
	catHard, exemptHard, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 403,
		ErrorType:  "upstream_error",
		Message:    "Invalid API key, please retry with a valid key",
	})
	if catHard != CategoryAuth || exemptHard {
		t.Fatalf("invalid_api_key 403 with retry text got (%q, %v), want (%q, false)", catHard, exemptHard, CategoryAuth)
	}

	// 4. Explicit stage=account_auth 403 must stay auth even if message says temporarily unavailable.
	catStage, _, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 403,
		Stage:      "account_auth",
		Message:    "Service temporarily unavailable",
	})
	if catStage != CategoryAuth {
		t.Fatalf("account_auth stage 403 got %q, want %q", catStage, CategoryAuth)
	}

	// 5. Recovered failover dial tcp timeout with fallback status=200 -> timeout, NOT other.
	catDial, exemptDial, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode:  200,
		ErrorType:   "upstream_error",
		IsRecovered: true,
		Message:     `Post "https://api.example.com/v1/responses": dial tcp: lookup api.example.com: i/o timeout`,
	})
	if catDial != CategoryTimeout || exemptDial {
		t.Fatalf("recovered dial tcp 200 timeout got (%q, %v), want (%q, false)", catDial, exemptDial, CategoryTimeout)
	}

	// 6. Verify SQL CTE contains exact new tokens for 1:1 parity.
	for _, tok := range []string{
		"AS is_hard_auth",
		TransientRelay403SQLPattern,
		HardAuthMessageSQLPattern,
		"err_status IN (0, 200, 502, 503)",
	} {
		if !strings.Contains(ClassifiedEventsCTE, tok) {
			t.Fatalf("ClassifiedEventsCTE missing required v2 parity token %q", tok)
		}
	}
}

func TestComputeTTFTPenalty_And_EvaluateHealthHighTTFTAvg(t *testing.T) {
	// 1. Strict penalize-only semantics: <= 10s incurs ZERO penalty.
	for _, ms := range []float64{0, 1500, 6000, 9999, 10000} {
		if p := ComputeTTFTPenalty(ms, 10000, 35, 25); p != 0 {
			t.Fatalf("ComputeTTFTPenalty(%.0fms) = %.2f, want 0", ms, p)
		}
	}
	// 2. Monotonic accelerating curve across 10.3s -> 11s -> 12s -> 14.4s -> 15s+.
	p103 := ComputeTTFTPenalty(10315, 10000, 35, 21)
	p110 := ComputeTTFTPenalty(11000, 10000, 35, 20)
	p120 := ComputeTTFTPenalty(12000, 10000, 35, 20)
	p144 := ComputeTTFTPenalty(14440, 10000, 35, 68)
	p160 := ComputeTTFTPenalty(16000, 10000, 35, 50)
	if !(p103 >= 5.0 && p103 < p110 && p110 < p120 && p120 >= 15.0 && p120 < p144 && p144 >= 28.0 && p144 <= p160 && p160 <= 35.0) {
		t.Fatalf("unexpected TTFT penalty progression: 10.3s=%.2f 11s=%.2f 12s=%.2f 14.4s=%.2f 16s=%.2f",
			p103, p110, p120, p144, p160)
	}
	// 3. Confidence damping: small sample (n=3) penalized more conservatively than high sample (n=30).
	pSmall := ComputeTTFTPenalty(12000, 10000, 35, 3)
	pLarge := ComputeTTFTPenalty(12000, 10000, 35, 30)
	if !(pSmall > 0 && pSmall < pLarge) {
		t.Fatalf("expected small-sample damping: n=3 (%.2f) < n=30 (%.2f)", pSmall, pLarge)
	}

	// 4. EvaluateHealth marks TTFTAvgMs > 10s as degraded ("high_ttft_avg") and deducts health_score.
	cfg := DefaultConfig()
	errZero := 0.0
	avgFast := 7500
	avgSlow := 12500
	p50 := 10000
	p95 := 14000
	gFast, sFast, _ := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true, AccountRuntimeStatus: "active", TotalRequests: 25,
		ErrorRatePct: &errZero, TTFTSampleCount: 25, TTFTAvgMs: &avgFast, TTFTP50Ms: &p50, TTFTP95Ms: &p95, Config: cfg,
	})
	gSlow, sSlow, rSlow := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: true, AccountRuntimeStatus: "active", TotalRequests: 25,
		ErrorRatePct: &errZero, TTFTSampleCount: 25, TTFTAvgMs: &avgSlow, TTFTP50Ms: &p50, TTFTP95Ms: &p95, Config: cfg,
	})
	if gSlow != GradeDegraded || sSlow == nil || sFast == nil || *sSlow >= *sFast-10 {
		t.Fatalf("expected TTFT Avg 12.5s degraded with heavy score drop vs 7.5s: fast=(%s,%v) slow=(%s,%v,%v)", gFast, sFast, gSlow, sSlow, rSlow)
	}
	foundReason := false
	for _, r := range rSlow {
		if r == "high_ttft_avg" {
			foundReason = true
		}
	}
	if !foundReason {
		t.Fatalf("expected high_ttft_avg in degraded reasons, got %v", rSlow)
	}
}

func TestSharedSQLRegexPatterns_ParityWithClassifiedEventsCTE(t *testing.T) {
	for name, pat := range map[string]string{
		"TimeoutMessageSQLPattern":      TimeoutMessageSQLPattern,
		"Timeout499MessageSQLPattern":   Timeout499MessageSQLPattern,
		"ModelUnsupportedSQLPattern":    ModelUnsupportedSQLPattern,
		"BalanceInsufficientSQLPattern": BalanceInsufficientSQLPattern,
		"TransientRelay403SQLPattern":   TransientRelay403SQLPattern,
		"HardAuthMessageSQLPattern":     HardAuthMessageSQLPattern,
	} {
		if pat == "" {
			t.Fatalf("%s must not be empty", name)
		}
		if !strings.Contains(ClassifiedEventsCTE, pat) {
			t.Fatalf("ClassifiedEventsCTE must reference shared constant %s (%q)", name, pat)
		}
	}

	// Verify compiled Go regexes built from the shared constants classify matching events accurately.
	cat, exempt, _ := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 502,
		Message:    "upstream tls handshake error",
	})
	if cat != CategoryTimeout || exempt {
		t.Fatalf("TimeoutMessageSQLPattern 502 tls handshake got (%q, %v), want (%q, false)", cat, exempt, CategoryTimeout)
	}

	cat, exempt, _ = ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 499,
		Message:    "client closed stream while awaiting response",
	})
	if cat != CategoryTimeout || exempt {
		t.Fatalf("Timeout499MessageSQLPattern 499 stream got (%q, %v), want (%q, false)", cat, exempt, CategoryTimeout)
	}

	cat, exempt, reason := ClassifyErrorPolicy(RawErrorEvent{
		StatusCode: 404,
		Message:    "The model `gpt-nonexistent` does not exist",
	})
	if cat != Category4xx || !exempt || reason != ExemptReasonModelUnsupported {
		t.Fatalf("ModelUnsupportedSQLPattern 404 got (%q, %v, %q), want (%q, true, %q)",
			cat, exempt, reason, Category4xx, ExemptReasonModelUnsupported)
	}
}

func TestComputeEffectiveTPSMs_ReasoningAndPseudoStreamingFallback(t *testing.T) {
	cases := []struct {
		name      string
		outTok    int64
		ttftMs    int64
		durMs     int64
		wantMs    int64
		wantE2E   bool
		minTPS    float64
		maxTPS    float64
	}{
		{
			// Prod #481 sample 1503542: buffered reasoning (dec=363ms, dur=31694ms) previously clamped to 500 TPS!
			name:    "buffered_reasoning_ratio_collapse_481",
			outTok:  1320,
			ttftMs:  31331,
			durMs:   31694,
			wantMs:  31694,
			wantE2E: true,
			minTPS:  41.0,
			maxTPS:  42.0,
		},
		{
			// Prod #481 sample 1503545: dec=153ms (<200ms), previously silently dropped!
			name:    "buffered_reasoning_lt200ms_not_dropped_481",
			outTok:  315,
			ttftMs:  17591,
			durMs:   17744,
			wantMs:  17744,
			wantE2E: true,
			minTPS:  17.5,
			maxTPS:  18.0,
		},
		{
			// Anomaly guard: dec_ms >= 15% of dur_ms (20% here, 2000ms vs 10000ms) BUT decode_tps=250 > 200 AND ttft=8000 > 3*2000
			name:    "anomaly_high_decode_tps_with_dominant_ttft",
			outTok:  500,
			ttftMs:  8000,
			durMs:   10000,
			wantMs:  10000,
			wantE2E: true,
			minTPS:  49.9,
			maxTPS:  50.1,
		},
		{
			// Normal streaming: dec_ms = 12000ms (80% of 15000ms), 600 tokens -> 50.0 decode TPS
			name:    "normal_streaming_keeps_decode_ms",
			outTok:  600,
			ttftMs:  3000,
			durMs:   15000,
			wantMs:  12000,
			wantE2E: false,
			minTPS:  49.9,
			maxTPS:  50.1,
		},
		{
			// Legitimate fast model (gemini-4-hydrogen): ttft=21116, dec=46098 (68.6% ratio), out=15514 -> 336.5 TPS preserved!
			name:    "legitimate_fast_model_not_penalized_or_clamped_at_500",
			outTok:  15514,
			ttftMs:  21116,
			durMs:   67214,
			wantMs:  46098,
			wantE2E: false,
			minTPS:  336.0,
			maxTPS:  337.0,
		},
		{
			// Dirty data: first_token_ms >= duration_ms -> safe E2E fallback, no div-by-zero
			name:    "dirty_ttft_ge_duration_safe_fallback",
			outTok:  100,
			ttftMs:  5000,
			durMs:   5000,
			wantMs:  5000,
			wantE2E: true,
			minTPS:  19.9,
			maxTPS:  20.1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotMs, usedE2E := ComputeEffectiveTPSMs(tc.outTok, tc.ttftMs, tc.durMs)
			if gotMs != tc.wantMs || usedE2E != tc.wantE2E {
				t.Fatalf("ComputeEffectiveTPSMs(%d,%d,%d) = (%d, %v), want (%d, %v)",
					tc.outTok, tc.ttftMs, tc.durMs, gotMs, usedE2E, tc.wantMs, tc.wantE2E)
			}
			tps := ComputeWeightedTPS(tc.outTok, gotMs)
			if tps == nil || *tps < tc.minTPS || *tps > tc.maxTPS {
				t.Fatalf("ComputeWeightedTPS(%d, %d) = %v, want in [%.1f, %.1f]",
					tc.outTok, gotMs, tps, tc.minTPS, tc.maxTPS)
			}
		})
	}

	// Verify SQL constants stay aligned and do not drop decode_ms < 200ms or blind-cap at 500.0.
	if strings.Contains(TPSDecodeValidSQL, "(duration_ms - first_token_ms) >= 200") {
		t.Fatalf("TPSDecodeValidSQL must not silently drop streaming requests with decode_ms < 200ms")
	}
	if !strings.Contains(TPSDecodeExprSQL, TPSEffectiveMsExprSQL) {
		t.Fatalf("TPSDecodeExprSQL must reuse TPSEffectiveMsExprSQL so P50 and Avg share identical effective duration")
	}
	if strings.Contains(TPSDecodeExprSQL, "500.0") {
		t.Fatalf("TPSDecodeExprSQL must not blindly clamp at 500.0")
	}
}
