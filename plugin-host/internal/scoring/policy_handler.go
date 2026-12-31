package scoring

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/telemetry"
	"time"
)

func readPolicyJSON(w http.ResponseWriter, r *http.Request, limit int64, out any) bool {
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var tooBig *http.MaxBytesError
	if errors.As(e, &tooBig) {
		httpx.WriteError(w, 413, "REQUEST_BODY_TOO_LARGE", "request too large")
		return false
	}
	if e != nil || strings.TrimSpace(string(raw)) == "null" || decodeStrictJSON(raw, out) != nil {
		httpx.WriteError(w, 400, "INVALID_JSON", "invalid request")
		return false
	}
	return true
}

func (h *Handler) handleWhatIf(w http.ResponseWriter, r *http.Request) {
	select {
	case h.whatIfSlots <- struct{}{}:
		defer func() { <-h.whatIfSlots }()
	default:
		httpx.WriteError(w, 429, "WHAT_IF_BUSY", "预演繁忙")
		return
	}
	// Overlay sparse nested drafts on a copy of the same baseline used for comparison.
	base := h.service.cfgStore.Get()
	sc := base.EffectiveScoring().Clone()
	anti := sc.EffectiveAntiNoiseV2()
	q := WhatIfRequest{AntiNoiseV2: &anti, CurvePreviewRequest: CurvePreviewRequest{
		V2: sc.V2, Curve: sc.Curve, Weights: &sc.Weights,
		CacheRate: &sc.CacheRate, TPS: &sc.TPS, TTFTPenalty: &sc.TTFTPenalty,
	}}
	if !readPolicyJSON(w, r, 256<<10, &q) {
		return
	}
	if q.AntiNoiseV2 == nil || telemetry.ValidateAntiNoiseV2Config(*q.AntiNoiseV2) != nil {
		httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid anti_noise_v2")
		return
	}
	v, err := h.service.runWhatIf(r.Context(), q, base)
	if errors.Is(err, telemetry.ErrInvalidArgument) {
		httpx.WriteError(w, 400, "INVALID_ARGUMENT", err.Error())
		return
	}
	if err != nil {
		httpx.WriteError(w, 503, "SCORING_QUERY_FAILED", "预演暂不可用")
		return
	}
	httpx.WriteJSON(w, v)
}

type groupWrite struct {
	Policy   *telemetry.GroupSLAPolicyOverride `json:"policy"`
	Expected *int64                            `json:"expected_config_version"`
	Reason   string                            `json:"reason"`
	Ack      bool                              `json:"high_risk_ack"`
	Gate     *bool                             `json:"enforce_what_if_gate"`
}

var errPolicyNoop = errors.New("group policy unchanged")

func (h *Handler) handleGroupPolicy(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("groupKey")
	bad := func() { httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid group policy or version") }
	if !telemetry.ReCanonicalGroupKey.MatchString(key) {
		bad()
		return
	}
	var q groupWrite
	if r.Method == http.MethodPut {
		if !readPolicyJSON(w, r, 64<<10, &q) {
			return
		}
		if q.Policy == nil {
			bad()
			return
		}
	} else {
		v := r.URL.Query()
		for k, values := range v {
			switch k {
			case "expected_config_version", "high_risk_ack", "enforce_what_if_gate", "reason":
				if len(values) != 1 || k == "expected_config_version" && values[0] == "" {
					bad()
					return
				}
			default:
				bad()
				return
			}
		}
		q.Reason = v.Get("reason")
		for _, k := range []string{"high_risk_ack", "enforce_what_if_gate"} {
			if v.Has(k) {
				if k == "enforce_what_if_gate" && v.Get(k) != "true" && v.Get(k) != "false" {
					bad()
					return
				}
				b, e := strconv.ParseBool(v.Get(k))
				if e != nil {
					bad()
					return
				}
				if k == "high_risk_ack" {
					q.Ack = b
				} else {
					q.Gate = &b
				}
			}
		}
	}
	ver, err := telemetry.ResolveExpectedConfigVersion(q.Expected, r.URL.Query().Get("expected_config_version"), r.Header.Get("If-Match"))
	if err != nil {
		bad()
		return
	}
	o := telemetry.UpdateConfigOptions{
		ExpectedConfigVersion: ver,
		ActorAuthType:         extractForwardedAuth(r).AuthType,
		HighRiskAck:           q.Ack,
		EnforceWhatIfGate:     q.Gate == nil || *q.Gate,
		ChangeReason:          q.Reason,
	}
	s := h.service
	saved, e := s.cfgStore.CommitConfigChange(r.Context(), o, s, s, func(c *telemetry.AccountQualityConfig) error {
		m := c.Scoring.GroupPolicies
		old, exists := m[key]
		if q.Policy == nil {
			if !exists {
				return errPolicyNoop
			}
			delete(m, key)
		} else {
			draft := telemetry.ScoringConfig{GroupPolicies: map[string]telemetry.GroupSLAPolicyOverride{key: *q.Policy}}
			telemetry.NormalizeGroupPolicies(&draft)
			if exists && reflect.DeepEqual(old, draft.GroupPolicies[key]) {
				return errPolicyNoop
			}
			m[key] = *q.Policy
		}
		return nil
	})
	if telemetry.WriteConflict(w, e) {
		return
	}
	if errors.Is(e, telemetry.ErrInvalidArgument) {
		bad()
		return
	}
	if e != nil && !errors.Is(e, errPolicyNoop) {
		httpx.WriteError(w, 500, "CONFIG_SAVE_FAILED", "配置保存失败")
		return
	}
	if e == nil {
		s.InvalidateCache()
		s.notifyPriorityApplied()
	}
	resp := map[string]any{"config_version": saved.ConfigVersion, "group_key": key, "changed": e == nil, "effective_policy": ResolveEffectiveGroupPolicy(key, *saved.Scoring), "updated_at": s.nowFunc().UTC().Format(time.RFC3339), "persistence_warnings": []string{}}
	if p, ok := saved.Scoring.GroupPolicies[key]; ok {
		resp["policy"] = p
	}
	httpx.WriteJSON(w, resp)
}

func (s *Service) ConfigAuditGeneration() uint64 {
	if s.store == nil {
		return 0
	}
	return s.store.PurgeGen()
}
func (s *Service) RecordConfigChangeAudit(b, c telemetry.AccountQualityConfig, o telemetry.UpdateConfigOptions) {
	if s.store == nil {
		return
	}
	gen := s.store.PurgeGen()
	if o.AuditGeneration != nil {
		gen = *o.AuditGeneration
	}
	sections := []string{}
	keys := []string{}
	diff := func(before, after any, prefix string, dst *[]string) {
		read := func(v any) map[string]json.RawMessage {
			raw, _ := json.Marshal(v)
			var m map[string]json.RawMessage
			_ = json.Unmarshal(raw, &m)
			return m
		}
		x, y := read(before), read(after)
		for k := range x {
			if _, ok := y[k]; !ok {
				y[k] = nil
			}
		}
		for k, v := range y {
			if k != "config_version" && k != "scoring" && string(x[k]) != string(v) {
				*dst = append(*dst, prefix+k)
			}
		}
		sort.Strings(*dst)
	}
	diff(b, c, "", &sections)
	diff(b.Scoring, c.Scoring, "scoring.", &sections)
	if sliceContainsString(sections, "scoring.anti_noise_v2") {
		sections = append(sections, "anti_noise_v2")
	}
	diff(b.Scoring.GroupPolicies, c.Scoring.GroupPolicies, "", &keys)
	now := s.nowFunc().UTC()
	rec := PriorityAuditRecord{SchemaVersion: 2, AlgorithmVersion: c.EffectiveScoring().EffectiveAlgorithmVersion(), RunID: generateRunID(now), ExecutedAt: now.Format(time.RFC3339Nano), Trigger: "config_change", Reason: sanitizeInterventionReason(o.ChangeReason), ActorAuthType: o.ActorAuthType, ConfigVersionBefore: &b.ConfigVersion, ConfigVersionAfter: &c.ConfigVersion, HighRiskAck: o.HighRiskAck, ChangedSections: sections, ChangedGroupKeys: keys, Changes: []PriorityApplyChange{}}
	if e := s.store.AppendAuditIfGen(gen, rec); e != nil && !errors.Is(e, ErrStorePurged) {
		s.persistHealth.RecordAuditAppendFailure(e, now)
	}
}
