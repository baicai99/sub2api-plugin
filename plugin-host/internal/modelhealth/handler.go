package modelhealth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

type Handler struct {
	service *Service
	plugins telemetry.EnabledChecker
}

func NewHandler(service *Service, plugins telemetry.EnabledChecker) *Handler {
	return &Handler{service, plugins}
}

func (h *Handler) enabled(fn http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.plugins == nil || !h.plugins.IsEnabled(telemetry.PluginIDAccountQuality) {
			httpx.WriteError(w, 404, "PLUGIN_DISABLED", "plugin account-quality is not enabled")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "expected GET or HEAD")
			return
		}
		fn(w, r)
	})
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux, adminWrap func(http.Handler) http.Handler) {
	for _, endpoint := range []string{"matrix", "probes", "export"} {
		protected := adminWrap(h.enabled(func(w http.ResponseWriter, r *http.Request) { h.serve(w, r, endpoint) }))
		mux.HandleFunc("/api/plugins/account-quality/models/"+endpoint, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Pragma", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			protected.ServeHTTP(w, r)
		})
	}
}

var platformPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

type params struct {
	query
	scope, format, view string
	bom                 bool
}

func parse(raw, endpoint string, recovered bool) (params, bool) {
	v, err := url.ParseQuery(raw)
	if err != nil {
		return params{}, false
	}
	p := params{scope: endpoint, query: query{window: "24h", recovered: recovered}}
	if endpoint == "export" {
		p.scope, p.format, p.view = v.Get("scope"), v.Get("format"), v.Get("view")
		if p.scope != "matrix" && p.scope != "probes" {
			return p, false
		}
		switch p.format {
		case "csv":
			p.bom = v.Get("bom") != "0"
			if p.scope == "matrix" {
				if p.view == "" {
					p.view = "cells"
				}
				if p.view != "cells" && p.view != "models" {
					return p, false
				}
			} else {
				if p.view == "" {
					p.view = "plans"
				}
				if p.view != "plans" && p.view != "uncovered" {
					return p, false
				}
			}
		case "json":
			if v.Get("bom") == "1" || p.view != "" && p.view != "full" {
				return p, false
			}
			p.view = "full"
		default:
			return p, false
		}
	}
	if p.scope == "probes" {
		p.window = "7d"
		p.probeAudit = true
	}
	for k, values := range v {
		if len(values) != 1 || values[0] == "" {
			return p, false
		}
		x := values[0]
		switch k {
		case "scope", "format", "view", "bom":
			if endpoint != "export" || k == "bom" && x != "0" && x != "1" {
				return p, false
			}
		case "window":
			if windows[x] == 0 || p.scope == "probes" && x != "24h" && x != "7d" {
				return p, false
			}
			p.window = x
		case "platform":
			if !platformPattern.MatchString(x) {
				return p, false
			}
			p.platform = x
		case "group_key":
			if !telemetry.ReCanonicalGroupKey.MatchString(x) {
				return p, false
			}
			p.group = x
		case "model":
			if p.scope != "matrix" || !utf8.ValidString(x) || utf8.RuneCountInString(x) > 128 || strings.IndexFunc(x, unicode.IsControl) >= 0 {
				return p, false
			}
			p.model = modelName(x)
		case "account_id":
			id, err := strconv.ParseInt(x, 10, 64)
			if err != nil || id <= 0 || x[0] == '+' || p.scope != "matrix" {
				return p, false
			}
			p.account = id
		case "include_recovered", "only_anomalies", "refresh":
			if p.scope == "probes" && k != "refresh" {
				return p, false
			}
			if x != "0" && x != "1" && x != "true" && x != "false" {
				return p, false
			}
			on := x == "1" || x == "true"
			switch k {
			case "refresh":
				p.refresh = on && endpoint != "export"
			case "include_recovered":
				p.recovered = on
			case "only_anomalies":
				p.anomalies = on
			}
		default:
			return p, false
		}
	}
	return p, true
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request, endpoint string) {
	cfg := h.service.config()
	p, ok := parse(r.URL.RawQuery, endpoint, cfg.IncludeRecoveredFailovers)
	if !ok {
		httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid model health query")
		return
	}
	var data any
	var err error
	if p.scope == "matrix" {
		data, err = h.service.matrix(r.Context(), p.query, cfg)
	} else {
		data, err = h.service.probeReport(r.Context(), p.query, cfg)
	}
	if err == nil {
		if endpoint != "export" {
			httpx.WriteJSON(w, data)
			return
		}
		err = writeExport(w, p, data)
		if err == nil {
			return
		}
	}
	switch {
	case errors.Is(err, scoring.ErrExportTooLarge):
		httpx.WriteError(w, 413, "EXPORT_TOO_LARGE", "export exceeds 16 MiB")
	case errors.Is(err, telemetry.ErrOLAPBulkheadBusy):
		w.Header().Set("Retry-After", "3")
		httpx.WriteError(w, 503, "SERVICE_BUSY", "analysis capacity is busy")
	case errors.Is(err, context.DeadlineExceeded) || pgCode(err) == "57014":
		w.Header().Set("Retry-After", "5")
		httpx.WriteError(w, 503, "SERVICE_BUSY", "analysis timed out")
	default:
		httpx.WriteError(w, 500, "MODEL_HEALTH_ERROR", "model health query failed")
	}
}
