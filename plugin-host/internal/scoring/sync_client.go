package scoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultSyncRequestTimeout = 5 * time.Second
	defaultSyncConcurrency    = 4
	maxAdminVerifyBodyBytes   = 256 << 10 // 256 KiB
	maxCompensationTimeout    = 3 * time.Second
)

var (
	// ErrAdminCredentialRequired is returned when live priority apply is requested
	// without any forwarded Bearer token, forwarded API key, or default SUB2API_ADMIN_API_KEY.
	ErrAdminCredentialRequired = errors.New("admin credential required for live priority apply")

	// ErrUpstreamAuthFailed is returned when Sub2API Admin API rejects a priority update
	// with HTTP 401, 403, or 423, immediately aborting remaining account updates.
	ErrUpstreamAuthFailed = errors.New("sub2api admin api authentication or compliance failed")

	// ErrUpstreamComplianceLocked is returned when Sub2API Admin API returns HTTP 423 Locked,
	// indicating an admin compliance acknowledgement is required before automated writes.
	ErrUpstreamComplianceLocked = errors.New("sub2api admin compliance acknowledgement required")

	// ErrUpstreamUnreachable is returned when Sub2API cannot be reached to verify credentials.
	ErrUpstreamUnreachable = errors.New("sub2api upstream unreachable")
)

// UpstreamAuthError is a typed error returned when Sub2API Admin API rejects a request
// with a fatal authentication or compliance HTTP status (401, 403, 423).
type UpstreamAuthError struct {
	StatusCode int
}

func (e *UpstreamAuthError) Error() string {
	return fmt.Sprintf("%s (status=%d)", ErrUpstreamAuthFailed.Error(), e.StatusCode)
}

func (e *UpstreamAuthError) Unwrap() []error {
	if e != nil && e.StatusCode == http.StatusLocked {
		return []error{ErrUpstreamAuthFailed, ErrUpstreamComplianceLocked}
	}
	return []error{ErrUpstreamAuthFailed}
}

// HTTPStatusCode returns the upstream HTTP status code that triggered this auth error.
func (e *UpstreamAuthError) HTTPStatusCode() int {
	return e.StatusCode
}

var (
	_ PrioritySyncClient     = (*Sub2APIAdminClient)(nil)
	_ RuntimeAdminKeyManager = (*Sub2APIAdminClient)(nil)
)

func newNoRedirectHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = defaultSyncRequestTimeout
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Sub2APIAdminClient safely synchronizes projected account priorities to Sub2API
// strictly through its official Admin HTTP API (PUT /api/v1/admin/accounts/{id}).
type Sub2APIAdminClient struct {
	upstreamURL    string
	defaultAPIKey  string
	mu             sync.RWMutex
	runtimeAPIKey  string
	httpClient     *http.Client
	requestTimeout time.Duration
	maxConcurrency int
}

// NewSub2APIAdminClient creates a new Sub2API Admin API priority sync client.
func NewSub2APIAdminClient(upstreamURL, defaultAPIKey string) *Sub2APIAdminClient {
	return &Sub2APIAdminClient{
		upstreamURL:    strings.TrimRight(strings.TrimSpace(upstreamURL), "/"),
		defaultAPIKey:  strings.TrimSpace(defaultAPIKey),
		httpClient:     newNoRedirectHTTPClient(defaultSyncRequestTimeout),
		requestTimeout: defaultSyncRequestTimeout,
		maxConcurrency: defaultSyncConcurrency,
	}
}

// SetRuntimeAPIKey updates the UI-configured Admin API Key in memory (takes precedence over env).
func (c *Sub2APIAdminClient) SetRuntimeAPIKey(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.runtimeAPIKey = strings.TrimSpace(key)
	c.mu.Unlock()
}

func (c *Sub2APIAdminClient) effectiveDefaultAPIKey() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	rt := c.runtimeAPIKey
	c.mu.RUnlock()
	if rt != "" {
		return rt
	}
	return strings.TrimSpace(c.defaultAPIKey)
}

// HasDefaultAPIKey reports whether a UI-configured or env fallback SUB2API_ADMIN_API_KEY is available.
func (c *Sub2APIAdminClient) HasDefaultAPIKey() bool {
	return c.effectiveDefaultAPIKey() != ""
}

// VerifyDefaultAPIKey probes Sub2API using the currently active default (UI or env) Admin API key.
func (c *Sub2APIAdminClient) VerifyDefaultAPIKey(ctx context.Context) error {
	key := c.effectiveDefaultAPIKey()
	if key == "" {
		return ErrAdminCredentialRequired
	}
	return c.VerifyAdminAPIKey(ctx, key)
}

// AdminKeyInfo reports non-sensitive status metadata about configured Admin API keys.
func (c *Sub2APIAdminClient) AdminKeyInfo() (source string, masked string, uiConfigured bool, envConfigured bool) {
	if c == nil {
		return "none", "", false, false
	}
	c.mu.RLock()
	rt := c.runtimeAPIKey
	c.mu.RUnlock()
	envKey := strings.TrimSpace(c.defaultAPIKey)
	uiConfigured = rt != ""
	envConfigured = envKey != ""
	switch {
	case uiConfigured:
		return "ui", maskAPIKey(rt), true, envConfigured
	case envConfigured:
		return "env", maskAPIKey(envKey), false, true
	default:
		return "none", "", false, false
	}
}

func isJSONContentType(headerVal string) bool {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(headerVal))
	return err == nil && strings.EqualFold(mediaType, "application/json")
}

func parseBoundedJSONObject(r io.Reader) (map[string]json.RawMessage, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxAdminVerifyBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxAdminVerifyBodyBytes {
		return nil, errors.New("response body exceeds limit")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("response body is not a JSON object")
	}
	var obj map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("null JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("unexpected trailing JSON token")
	}
	return obj, nil
}

func decodeStrictJSONInt(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	i := 0
	if trimmed[0] == '-' {
		i = 1
		if len(trimmed) == 1 {
			return 0, false
		}
	}
	for ; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(string(trimmed))
	if err != nil {
		return 0, false
	}
	return n, true
}

func decodeNonEmptyJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	return s, true
}

func validateAdminAccountsJSON200(obj map[string]json.RawMessage) error {
	if rawCode, hasCode := obj["code"]; hasCode {
		code, ok := decodeStrictJSONInt(rawCode)
		if !ok || code != 0 {
			return errors.New("unexpected non-zero or non-integer code")
		}
	}
	if rawData, hasData := obj["data"]; hasData {
		trimmed := bytes.TrimSpace(rawData)
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			return nil
		}
	}
	if rawItems, hasItems := obj["items"]; hasItems {
		trimmed := bytes.TrimSpace(rawItems)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			return nil
		}
	}
	return errors.New("missing object/array data or items payload")
}

func isValidComplianceLock423(obj map[string]json.RawMessage) bool {
	if len(obj) == 0 {
		return false
	}
	rawCode, hasCode := obj["code"]
	var code int
	if hasCode {
		var ok bool
		code, ok = decodeStrictJSONInt(rawCode)
		if !ok {
			return false
		}
	}
	reason, hasReason := decodeNonEmptyJSONString(obj["reason"])
	_, hasMessage := decodeNonEmptyJSONString(obj["message"])

	if hasReason && reason == "ADMIN_COMPLIANCE_ACK_REQUIRED" {
		return !hasCode || code == http.StatusLocked || code == 0
	}
	return hasCode && code == http.StatusLocked && (hasReason || hasMessage)
}

// VerifyAdminAPIKey validates a candidate Sub2API Admin API Key against Sub2API's admin accounts endpoint.
// Rejects 3xx redirects, non-JSON responses, malformed/non-accounts 200 payloads, and HTTP 423 compliance locks.
func (c *Sub2APIAdminClient) VerifyAdminAPIKey(ctx context.Context, apiKey string) error {
	trimmed := strings.TrimSpace(apiKey)
	if trimmed == "" {
		return ErrAdminCredentialRequired
	}
	if c == nil || c.upstreamURL == "" {
		return ErrUpstreamUnreachable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := c.requestTimeout
	if timeout <= 0 {
		timeout = defaultSyncRequestTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	targetURL := fmt.Sprintf("%s/api/v1/admin/accounts?page=1&page_size=1", c.upstreamURL)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUpstreamUnreachable, err)
	}
	req.Header.Set("x-api-key", trimmed)
	req.Header.Set("Accept", "application/json")

	client := c.httpClient
	if client == nil {
		client = newNoRedirectHTTPClient(timeout)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUpstreamUnreachable, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("%w (unexpected redirect status=%d)", ErrUpstreamUnreachable, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &UpstreamAuthError{StatusCode: resp.StatusCode}
	}
	if resp.StatusCode == http.StatusLocked {
		if !isJSONContentType(resp.Header.Get("Content-Type")) {
			return fmt.Errorf("%w (non-json status=423)", ErrUpstreamUnreachable)
		}
		obj, parseErr := parseBoundedJSONObject(resp.Body)
		if parseErr != nil {
			return fmt.Errorf("%w (invalid json status=423)", ErrUpstreamUnreachable)
		}
		if !isValidComplianceLock423(obj) {
			return fmt.Errorf("%w (unexpected json shape status=423)", ErrUpstreamUnreachable)
		}
		return &UpstreamAuthError{StatusCode: http.StatusLocked}
	}
	if resp.StatusCode == http.StatusOK {
		if !isJSONContentType(resp.Header.Get("Content-Type")) {
			return fmt.Errorf("%w (non-json status=200)", ErrUpstreamUnreachable)
		}
		obj, parseErr := parseBoundedJSONObject(resp.Body)
		if parseErr != nil {
			return fmt.Errorf("%w (invalid json status=200)", ErrUpstreamUnreachable)
		}
		if err := validateAdminAccountsJSON200(obj); err != nil {
			return fmt.Errorf("%w (unexpected json shape status=200)", ErrUpstreamUnreachable)
		}
		return nil
	}
	return fmt.Errorf("%w (status=%d)", ErrUpstreamUnreachable, resp.StatusCode)
}

func maskAPIKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	runes := []rune(k)
	if len(runes) <= 8 {
		return "****"
	}
	return string(runes[:4]) + "****" + string(runes[len(runes)-4:])
}

type priorityUpdatePayload struct {
	Priority int `json:"priority"`
}

type schedulableUpdatePayload struct {
	Schedulable bool `json:"schedulable"`
}

func boolPtr(v bool) *bool {
	return &v
}

// ExecutePriorityPlan executes a priority change plan in either dry-run or live mode.
// When dryRun is true, zero HTTP requests are performed.
func (c *Sub2APIAdminClient) ExecutePriorityPlan(
	ctx context.Context,
	plan []PriorityChangePlan,
	auth ForwardedAuth,
	dryRun bool,
) ([]PriorityApplyChange, error) {
	return c.ExecutePriorityPlanWithGuard(ctx, plan, auth, dryRun, nil)
}
func (c *Sub2APIAdminClient) ExecutePriorityPlanWithGuard(ctx context.Context, plan []PriorityChangePlan, auth ForwardedAuth, dryRun bool, guard func(int64) string) ([]PriorityApplyChange, error) {
	changes := make([]PriorityApplyChange, len(plan))

	// Dry-Run guardrail: never touch credentials or issue any network call.
	if dryRun {
		for i, item := range plan {
			changes[i] = newBaseApplyChange(item)
			if item.SkipReason != "" {
				changes[i].Status = "skipped"
				changes[i].Reason = item.SkipReason
			} else {
				changes[i].Status = "dry_run"
				changes[i].Reason = defaultPriorityChangeReasonForPlan(item)
			}
		}
		return changes, nil
	}

	// Live apply: resolve credentials BEFORE issuing any upstream HTTP request.
	headerName, headerValue, ok := resolveSyncAuthHeader(auth, c.effectiveDefaultAPIKey())
	if !ok {
		return nil, ErrAdminCredentialRequired
	}
	if c == nil || c.upstreamURL == "" {
		return nil, errors.New("sub2api upstream url is not configured")
	}

	if ctx == nil {
		ctx = context.Background()
	}

	eligibleIndices := make([]int, 0, len(plan))
	for i, item := range plan {
		changes[i] = newBaseApplyChange(item)
		if item.SkipReason != "" {
			changes[i].Status = "skipped"
			changes[i].Reason = item.SkipReason
			continue
		}
		eligibleIndices = append(eligibleIndices, i)
	}

	if len(eligibleIndices) == 0 {
		return changes, nil
	}

	concurrency := c.maxConcurrency
	if concurrency <= 0 {
		concurrency = defaultSyncConcurrency
	}
	sem := make(chan struct{}, concurrency)

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var (
		aborted     atomic.Bool
		abortMu     sync.Mutex
		abortStatus int
		wg          sync.WaitGroup
	)

	recordAbort := func(statusCode int) {
		abortMu.Lock()
		if abortStatus == 0 {
			abortStatus = statusCode
		}
		abortMu.Unlock()
		aborted.Store(true)
		cancelRun()
	}

	getAbortStatus := func() int {
		abortMu.Lock()
		defer abortMu.Unlock()
		return abortStatus
	}

	for _, idx := range eligibleIndices {
		// Fast-path skip launching new HTTP calls if batch already aborted.
		if aborted.Load() {
			changes[idx].Status = "failed"
			changes[idx].Reason = fmt.Sprintf("aborted_upstream_auth_%d", getAbortStatus())
			continue
		}
		if ctx.Err() != nil {
			changes[idx].Status = "failed"
			changes[idx].Reason = "context_canceled"
			continue
		}

		// Acquire semaphore slot while respecting cancellation/abort.
		select {
		case sem <- struct{}{}:
		case <-runCtx.Done():
			changes[idx].Status = "failed"
			if aborted.Load() {
				changes[idx].Reason = fmt.Sprintf("aborted_upstream_auth_%d", getAbortStatus())
			} else {
				changes[idx].Reason = "context_canceled"
			}
			continue
		}

		// Re-check abort immediately after acquiring semaphore so queued items do not fire.
		if aborted.Load() {
			<-sem
			changes[idx].Status = "failed"
			changes[idx].Reason = fmt.Sprintf("aborted_upstream_auth_%d", getAbortStatus())
			continue
		}

		wg.Add(1)
		go func(i int, item PriorityChangePlan) {
			defer wg.Done()
			defer func() { <-sem }()

			if aborted.Load() {
				changes[i].Status = "failed"
				changes[i].Reason = fmt.Sprintf("aborted_upstream_auth_%d", getAbortStatus())
				return
			}

			if guard != nil {
				if reason := guard(item.AccountID); reason != "" {
					changes[i].Status = "skipped"
					changes[i].Reason = reason
					return
				}
			}
			// Idempotent ordering for both circuit-break OFF (priority=600 then schedulable=false)
			// and gradual recovery ON (priority=150 then schedulable=true):
			// 1) Update priority FIRST (when priority changes or no schedulable toggle is requested),
			// 2) Toggle schedulable SECOND (only after priority succeeds).
			// If Step 1 mutated priority and Step 2 fails, perform exactly 1 best-effort compensation
			// PUT back to OldPriority; if compensation fails, record status="partial_failed" with
			// PriorityApplied=true & SchedulableApplied=false so RollbackScheduling can cleanly undo Step 1.
			needPriority := item.NewPriority != item.OldPriority || item.TargetSchedulable == nil
			priorityMutated := false
			lastStatusCode := 0

			if needPriority {
				statusCode, err := c.putAccountPriority(runCtx, item.AccountID, item.NewPriority, headerName, headerValue)
				if err != nil {
					changes[i].Status = "failed"
					changes[i].HTTPStatus = statusCode
					changes[i].PriorityApplied = boolPtr(false)
					if item.TargetSchedulable != nil {
						changes[i].SchedulableApplied = boolPtr(false)
					}
					if aborted.Load() {
						changes[i].Reason = fmt.Sprintf("aborted_upstream_auth_%d", getAbortStatus())
					} else if errors.Is(err, context.Canceled) {
						changes[i].Reason = "context_canceled"
					} else if errors.Is(err, context.DeadlineExceeded) {
						changes[i].Reason = "request_timeout"
					} else {
						if statusCode >= 200 && statusCode < 300 {
							changes[i].Reason = sanitizeCausalText(err.Error(), 240)
						} else {
							changes[i].Reason = "request_error"
						}
					}
					return
				}
				lastStatusCode = statusCode
				changes[i].HTTPStatus = statusCode
				if statusCode < 200 || statusCode >= 300 {
					changes[i].PriorityApplied = boolPtr(false)
					if item.TargetSchedulable != nil {
						changes[i].SchedulableApplied = boolPtr(false)
					}
					if isFatalUpstreamAuthStatus(statusCode) {
						changes[i].Status = "failed"
						changes[i].Reason = fmt.Sprintf("upstream_auth_failed_%d", statusCode)
						recordAbort(statusCode)
						return
					}
					changes[i].Status = "failed"
					changes[i].Reason = fmt.Sprintf("upstream_http_%d", statusCode)
					return
				}
				if item.NewPriority != item.OldPriority {
					priorityMutated = true
				}
			}

			if item.TargetSchedulable != nil {
				// Pin/pause can arrive while the first PUT is in flight.
				// Never issue the second write on a stale plan. Undo a completed
				// priority change via the same single compensation path below.
				var statusCode int
				var err error
				var stopped string
				if priorityMutated && guard != nil {
					stopped = guard(item.AccountID)
				}
				if stopped == "" {
					statusCode, err = c.postAccountSchedulable(runCtx, item.AccountID, *item.TargetSchedulable, headerName, headerValue)
				}
				step2Failed := err != nil || statusCode < 200 || statusCode >= 300
				if step2Failed {
					changes[i].HTTPStatus = statusCode
					changes[i].SchedulableApplied = boolPtr(false)
					var step2Reason string
					if stopped != "" {
						step2Reason = stopped
					} else if err != nil {
						if aborted.Load() {
							step2Reason = fmt.Sprintf("aborted_upstream_auth_%d", getAbortStatus())
						} else if errors.Is(err, context.Canceled) {
							step2Reason = "context_canceled"
						} else if errors.Is(err, context.DeadlineExceeded) {
							step2Reason = "request_timeout"
						} else {
							if statusCode >= 200 && statusCode < 300 {
								step2Reason = sanitizeCausalText(err.Error(), 240)
							} else {
								step2Reason = "schedulable_request_error"
							}
						}
					} else {
						if isFatalUpstreamAuthStatus(statusCode) {
							step2Reason = fmt.Sprintf("upstream_auth_failed_%d", statusCode)
							recordAbort(statusCode)
						} else {
							step2Reason = fmt.Sprintf("schedulable_upstream_http_%d", statusCode)
						}
					}

					if !priorityMutated {
						changes[i].Status = "failed"
						if needPriority {
							changes[i].PriorityApplied = boolPtr(false)
						}
						changes[i].Reason = step2Reason
						return
					}

					// Step 1 mutated priority and Step 2 failed -> strictly 1 best-effort compensation PUT.
					compTimeout := c.requestTimeout
					if compTimeout <= 0 || compTimeout > maxCompensationTimeout {
						compTimeout = maxCompensationTimeout
					}
					compCtx, compCancel := context.WithTimeout(context.WithoutCancel(ctx), compTimeout)
					compStatus, compErr := c.putAccountPriority(compCtx, item.AccountID, item.OldPriority, headerName, headerValue)
					compCancel()

					if compErr == nil && compStatus >= 200 && compStatus < 300 {
						changes[i].Status = "failed"
						// A veto with no net mutation is not an upstream failure.
						if stopped != "" {
							changes[i].Status = "skipped"
						}
						changes[i].PriorityApplied = boolPtr(false)
						changes[i].SchedulableApplied = boolPtr(false)
						changes[i].Reason = step2Reason + "; priority_compensated"
						return
					}

					var compTag string
					switch {
					case compErr != nil && errors.Is(compErr, context.DeadlineExceeded):
						compTag = "timeout"
					case compErr != nil:
						compTag = "error"
					default:
						compTag = fmt.Sprintf("http_%d", compStatus)
					}
					changes[i].Status = "partial_failed"
					changes[i].PriorityApplied = boolPtr(true)
					changes[i].SchedulableApplied = boolPtr(false)
					changes[i].Reason = step2Reason + "; compensation_failed_" + compTag
					return
				}
				lastStatusCode = statusCode
				changes[i].SchedulableApplied = boolPtr(true)
			}

			changes[i].HTTPStatus = lastStatusCode
			changes[i].Status = "applied"
			if priorityMutated {
				changes[i].PriorityApplied = boolPtr(true)
			}
			changes[i].Reason = defaultPriorityChangeReasonForPlan(item)
		}(idx, plan[idx])
	}

	wg.Wait()

	if aborted.Load() {
		return changes, &UpstreamAuthError{StatusCode: getAbortStatus()}
	}
	return changes, nil
}

func (c *Sub2APIAdminClient) putAccountPriority(
	ctx context.Context,
	accountID int64,
	newPriority int,
	headerName, headerValue string,
) (int, error) {
	timeout := c.requestTimeout
	if timeout <= 0 {
		timeout = defaultSyncRequestTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bodyBytes, err := json.Marshal(priorityUpdatePayload{Priority: newPriority})
	if err != nil {
		return 0, err
	}

	targetURL := fmt.Sprintf("%s/api/v1/admin/accounts/%d", c.upstreamURL, accountID)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPut, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(headerName, headerValue)

	client := c.httpClient
	if client == nil {
		client = newNoRedirectHTTPClient(timeout)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, validationErr := validateSyncWriteResponse(resp.StatusCode, resp.Header.Get("Content-Type"), resp.Body)
	// Preserve the caller's existing fatal-auth abort and HTTP failure paths.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, validationErr
}

func (c *Sub2APIAdminClient) postAccountSchedulable(
	ctx context.Context,
	accountID int64,
	schedulable bool,
	headerName, headerValue string,
) (int, error) {
	timeout := c.requestTimeout
	if timeout <= 0 {
		timeout = defaultSyncRequestTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bodyBytes, err := json.Marshal(schedulableUpdatePayload{Schedulable: schedulable})
	if err != nil {
		return 0, err
	}

	targetURL := fmt.Sprintf("%s/api/v1/admin/accounts/%d/schedulable", c.upstreamURL, accountID)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(headerName, headerValue)

	client := c.httpClient
	if client == nil {
		client = newNoRedirectHTTPClient(timeout)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, validationErr := validateSyncWriteResponse(resp.StatusCode, resp.Header.Get("Content-Type"), resp.Body)
	// Preserve the caller's existing fatal-auth abort and HTTP failure paths.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, validationErr
}

func resolveSyncAuthHeader(auth ForwardedAuth, defaultAPIKey string) (name, value string, ok bool) {
	if tok := strings.TrimSpace(auth.BearerToken); tok != "" {
		if len(tok) >= 7 && strings.EqualFold(tok[:7], "bearer ") {
			return "Authorization", tok, true
		}
		return "Authorization", "Bearer " + tok, true
	}
	if key := strings.TrimSpace(auth.APIKey); key != "" {
		return "x-api-key", key, true
	}
	if key := strings.TrimSpace(defaultAPIKey); key != "" {
		return "x-api-key", key, true
	}
	return "", "", false
}

func isFatalUpstreamAuthStatus(code int) bool {
	return code == http.StatusUnauthorized ||
		code == http.StatusForbidden ||
		code == http.StatusLocked
}

func newBaseApplyChange(item PriorityChangePlan) PriorityApplyChange {
	ch := PriorityApplyChange{Causal: item.Causal,
		AccountID:     item.AccountID,
		AccountName:   item.AccountName,
		OldPriority:   item.OldPriority,
		NewPriority:   item.NewPriority,
		PriorityDelta: item.PriorityDelta,
		DynamicScore:  item.DynamicScore,
	}
	if item.TargetSchedulable != nil {
		oldS := item.OldSchedulable
		newS := *item.TargetSchedulable
		ch.OldSchedulable = &oldS
		ch.NewSchedulable = &newS
		ch.SchedulableChanged = newS != oldS
	}
	return ch
}

func defaultPriorityChangeReasonForPlan(item PriorityChangePlan) string {
	if strings.TrimSpace(item.Action) == PriorityActionRollback {
		if item.TargetSchedulable != nil {
			if *item.TargetSchedulable {
				return "rollback_restore_schedulable"
			}
			return "rollback_disable_schedulable"
		}
		return "rollback_restore_priority"
	}
	if item.TargetSchedulable != nil {
		if !*item.TargetSchedulable {
			return "ttft_circuit_break_disabled"
		}
		return "circuit_break_gradual_recovery"
	}
	return defaultPriorityChangeReason(item.Action)
}

func defaultPriorityChangeReason(action string) string {
	switch strings.TrimSpace(action) {
	case PriorityActionPromote:
		return "score_promoted"
	case PriorityActionDemote:
		return "score_demoted"
	case PriorityActionProbeRecover:
		return "anti_starvation_probe"
	case PriorityActionCircuitBreak:
		return "ttft_circuit_break"
	case PriorityActionPinned:
		return "pinned"
	case PriorityActionRollback:
		return "rollback_restore_priority"
	case PriorityActionKeep:
		return "keep"
	case "":
		return "priority_sync"
	default:
		return action
	}
}

const maxSyncWriteBodyBytes = 64 << 10

func validateSyncWriteResponse(status int, ct string, body io.Reader) (string, error) {
	fail := func(code string) (string, error) { return code, errors.New(code) }
	raw, err := io.ReadAll(io.LimitReader(body, maxSyncWriteBodyBytes+1))
	if err != nil {
		return fail("upstream_response_read_error")
	}
	if len(raw) > maxSyncWriteBodyBytes {
		return fail("upstream_response_too_large")
	}
	if isFatalUpstreamAuthStatus(status) {
		return fail(fmt.Sprintf("upstream_auth_failed_%d", status))
	}
	if status < 200 || status >= 300 {
		return fail(fmt.Sprintf("upstream_http_%d", status))
	}
	if ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt == "application/problem+json" || mt == "application/+json" || !(mt == "application/json" || strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json")) {
			return fail("upstream_non_json_response")
		}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		if status == 204 || ct == "" {
			return "", nil
		}
		return fail("upstream_empty_json_response")
	}
	var obj map[string]json.RawMessage
	if raw[0] != '{' || json.Unmarshal(raw, &obj) != nil {
		return fail("upstream_invalid_json_response")
	}
	if v, ok := obj["code"]; ok {
		n, valid := decodeStrictJSONInt(v)
		if !valid {
			return fail("upstream_invalid_json_response")
		}
		if n != 0 {
			return fail(fmt.Sprintf("upstream_business_error_%d", n))
		}
	}
	return "", nil
}
