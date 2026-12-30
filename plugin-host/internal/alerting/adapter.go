package alerting

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"sub2api-plugin-host/internal/redact"
)

const (
	defaultTelegramAPIBase = "https://api.telegram.org"
	alertUserAgent         = "sub2api-plugin-host/1.0.0"
	maxTelegramRunes       = 3900
)

var (
	reTelegramBotToken = regexp.MustCompile(`(?i)/bot[0-9]+:[A-Za-z0-9_-]+`)
	reQuerySecretParam = regexp.MustCompile(`(?i)((?:[?&]|\\u0026)(?:access_token|token|sign|secret|key|api_key|apikey|auth|password|passwd|sig|signature|webhook_key)=)[^&\s"'\\]+`)
	reTelegramChatID   = regexp.MustCompile(`^(?:-?[0-9]{1,20}|@[A-Za-z0-9_]{5,64})$`)
)

// -----------------------------------------------------------------------------
// Secret Masking & Sanitization
// -----------------------------------------------------------------------------

// MaskSecret masks a secret string with tightened short-secret exposure:
// <=8 runes => "****", <=10 runes => 2+2, >10 runes => 4+4.
func MaskSecret(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= 8 {
		return "****"
	}
	if len(runes) <= 10 {
		return string(runes[:2]) + "****" + string(runes[len(runes)-2:])
	}
	return string(runes[:4]) + "****" + string(runes[len(runes)-4:])
}

// MaskBotToken masks a Telegram bot token "<id>:<secret>" on both sides of ':'.
func MaskBotToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, ':'); idx > 0 {
		return MaskSecret(s[:idx]) + ":" + MaskSecret(s[idx+1:])
	}
	return MaskSecret(s)
}

// MaskWebhookURL masks the final path segment (e.g. Feishu hook token) and all query parameter values.
func MaskWebhookURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return MaskSecret(s)
	}

	pathOut := u.Path
	if pathOut != "" && pathOut != "/" {
		trimmed := strings.TrimSuffix(pathOut, "/")
		parts := strings.Split(trimmed, "/")
		if len(parts) > 0 {
			last := parts[len(parts)-1]
			// If path has only a single short segment (<=8 chars) and query carries the token (e.g. /send?access_token=...),
			// preserve the path; otherwise mask the last path segment.
			shouldKeepShortPath := len(parts) == 2 && len([]rune(last)) <= 8 && u.RawQuery != ""
			if last != "" && !shouldKeepShortPath {
				parts[len(parts)-1] = MaskSecret(last)
				pathOut = strings.Join(parts, "/")
				if strings.HasSuffix(u.Path, "/") {
					pathOut += "/"
				}
			}
		}
	}

	queryOut := ""
	if u.RawQuery != "" {
		rawPairs := strings.Split(u.RawQuery, "&")
		maskedPairs := make([]string, 0, len(rawPairs))
		for _, pair := range rawPairs {
			if pair == "" {
				continue
			}
			if eq := strings.IndexByte(pair, '='); eq >= 0 {
				k := pair[:eq]
				v := pair[eq+1:]
				if dec, decErr := url.QueryUnescape(v); decErr == nil {
					v = dec
				}
				maskedPairs = append(maskedPairs, k+"="+MaskSecret(v))
			} else {
				v := pair
				if dec, decErr := url.QueryUnescape(pair); decErr == nil {
					v = dec
				}
				maskedPairs = append(maskedPairs, MaskSecret(v))
			}
		}
		queryOut = strings.Join(maskedPairs, "&")
	}

	out := u.Scheme + "://" + u.Host + pathOut
	if queryOut != "" {
		out += "?" + queryOut
	}
	return out
}

// ChannelTargetMasked returns a secret-free display target for channel cards & history entries.
func ChannelTargetMasked(ch Channel) string {
	if ch.Type == ChannelTypeTelegram {
		base := strings.TrimRight(strings.TrimSpace(ch.APIBaseURL), "/")
		if base == "" {
			base = defaultTelegramAPIBase
		}
		if ch.ThreadID > 0 {
			return fmt.Sprintf("%s · chat %s (topic %d)", base, ch.ChatID, ch.ThreadID)
		}
		return fmt.Sprintf("%s · chat %s", base, ch.ChatID)
	}
	return MaskWebhookURL(ch.WebhookURL)
}

// SanitizeText redacts operator credentials, URL query secrets and channel secrets.
func SanitizeText(msg string, channelSecrets ...string) string {
	if msg == "" {
		return ""
	}
	out := msg
	for _, sec := range channelSecrets {
		sec = strings.TrimSpace(sec)
		if len(sec) >= 4 {
			out = strings.ReplaceAll(out, sec, "***REDACTED***")
			if esc := url.QueryEscape(sec); esc != sec && len(esc) >= 4 {
				out = strings.ReplaceAll(out, esc, "***REDACTED***")
			}
		}
	}
	out = reTelegramBotToken.ReplaceAllString(out, "/bot***REDACTED***")
	out = reQuerySecretParam.ReplaceAllString(out, "${1}***REDACTED***")
	return redact.Credentials(out)
}

// SanitizeError strips *url.Error.URL (which embeds Telegram /bot<TOKEN>!) and redacts all secrets.
func SanitizeError(err error, channelSecrets ...string) string {
	if err == nil {
		return ""
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr != nil {
		inner := ""
		if urlErr.Err != nil {
			inner = urlErr.Err.Error()
		} else {
			inner = "request failed"
		}
		op := urlErr.Op
		if op == "" {
			op = "HTTP"
		}
		return TruncateUTF8(SanitizeText(op+": "+inner, channelSecrets...), MaxHistoryErrorBytes)
	}
	return TruncateUTF8(SanitizeText(err.Error(), channelSecrets...), MaxHistoryErrorBytes)
}

// TruncateUTF8 safely truncates a string to at most maxBytes on a valid UTF-8 rune boundary.
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		n = i
	}
	if n == 0 && maxBytes > 0 {
		_, size := utf8.DecodeRuneInString(s)
		if size <= maxBytes {
			return s[:size]
		}
		return ""
	}
	return s[:n]
}

// ChannelSecrets extracts all sensitive credential strings from a channel for redaction.
func ChannelSecrets(ch Channel) []string {
	out := make([]string, 0, 8)
	seen := make(map[string]struct{}, 8)
	add := func(v string, minLen int) {
		v = strings.TrimSpace(v)
		if len(v) < minLen {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}

	add(ch.Secret, 1)
	if tok := strings.TrimSpace(ch.BotToken); tok != "" {
		add(tok, 1)
		if idx := strings.IndexByte(tok, ':'); idx >= 0 {
			add(tok[idx+1:], 4)
		}
	}
	if rawURL := strings.TrimSpace(ch.WebhookURL); rawURL != "" {
		add(rawURL, 1)
		if u, err := url.Parse(rawURL); err == nil {
			// Final non-empty path segment (both raw escaped and unescaped) if len >= 6.
			if rawPath := strings.TrimRight(u.EscapedPath(), "/"); rawPath != "" {
				if idx := strings.LastIndexByte(rawPath, '/'); idx >= 0 && idx+1 < len(rawPath) {
					rawSeg := rawPath[idx+1:]
					add(rawSeg, 6)
					if decSeg, decErr := url.PathUnescape(rawSeg); decErr == nil {
						add(decSeg, 6)
					}
				}
			}
			if decPath := strings.TrimRight(u.Path, "/"); decPath != "" {
				if idx := strings.LastIndexByte(decPath, '/'); idx >= 0 && idx+1 < len(decPath) {
					add(decPath[idx+1:], 6)
				}
			}
			// All query values (k=v and bare segments without '=') if len >= 4.
			if u.RawQuery != "" {
				for _, pair := range strings.Split(u.RawQuery, "&") {
					if pair == "" {
						continue
					}
					if eq := strings.IndexByte(pair, '='); eq >= 0 {
						rawVal := pair[eq+1:]
						add(rawVal, 4)
						if decVal, decErr := url.QueryUnescape(rawVal); decErr == nil {
							add(decVal, 4)
						}
					} else {
						add(pair, 4)
						if decVal, decErr := url.QueryUnescape(pair); decErr == nil {
							add(decVal, 4)
						}
					}
				}
			}
		}
	}
	return out
}

// MaskChannel converts an internal Channel into a strictly masked ChannelView.
func MaskChannel(ch Channel, lastDelivery *ChannelLastDelivery) ChannelView {
	events := append([]string(nil), ch.Events...)
	if events == nil {
		events = []string{}
	}
	authMode := ch.AuthMode
	if ch.Type == ChannelTypeWebhook && authMode == "" {
		if strings.TrimSpace(ch.Secret) != "" {
			authMode = AuthModeHMAC
		} else {
			authMode = AuthModeNone
		}
	}
	return ChannelView{RouteScope: ch.RouteScope.clone(),
		ID:               ch.ID,
		Name:             ch.Name,
		Type:             ch.Type,
		Enabled:          ch.Enabled,
		WebhookURLMasked: MaskWebhookURL(ch.WebhookURL),
		HasWebhookURL:    strings.TrimSpace(ch.WebhookURL) != "",
		SecretMasked:     MaskSecret(ch.Secret),
		HasSecret:        strings.TrimSpace(ch.Secret) != "",
		BotTokenMasked:   MaskBotToken(ch.BotToken),
		HasBotToken:      strings.TrimSpace(ch.BotToken) != "",
		ChatID:           ch.ChatID,
		ThreadID:         ch.ThreadID,
		APIBaseURL:       ch.APIBaseURL,
		AuthMode:         authMode,
		Events:           events,
		MinSeverity:      ch.MinSeverity,
		LastDelivery:     lastDelivery,
		CreatedAt:        ch.CreatedAt,
		UpdatedAt:        ch.UpdatedAt,
	}
}

// -----------------------------------------------------------------------------
// Channel Adapters: Request Building & Response Verification
// -----------------------------------------------------------------------------

type DeliveryResponseCheck struct {
	Success   bool
	Retryable bool
	ErrorMsg  string
}

// BuildChannelRequest constructs the HTTP request for one of the 4 supported channel types.
func BuildChannelRequest(ctx context.Context, ch Channel, batch AlertBatch, now time.Time) (*http.Request, error) {
	nowUTC := now.UTC()
	switch ch.Type {
	case ChannelTypeFeishu:
		return buildFeishuRequest(ctx, ch, batch, nowUTC)
	case ChannelTypeDingTalk:
		return buildDingTalkRequest(ctx, ch, batch, nowUTC)
	case ChannelTypeTelegram:
		return buildTelegramRequest(ctx, ch, batch, nowUTC)
	case ChannelTypeWebhook:
		return buildWebhookRequest(ctx, ch, batch, nowUTC)
	default:
		return nil, fmt.Errorf("%w: unsupported channel type %q", ErrInvalidArgument, ch.Type)
	}
}

// VerifyChannelResponse evaluates HTTP status and platform-specific JSON business codes.
func VerifyChannelResponse(chType string, httpStatus int, body []byte) DeliveryResponseCheck {
	if httpStatus == http.StatusTooManyRequests {
		return DeliveryResponseCheck{
			Success:   false,
			Retryable: true,
			ErrorMsg:  fmt.Sprintf("HTTP %d rate limited", httpStatus),
		}
	}
	if httpStatus >= 500 && httpStatus <= 599 {
		return DeliveryResponseCheck{
			Success:   false,
			Retryable: true,
			ErrorMsg:  fmt.Sprintf("HTTP %d upstream server error", httpStatus),
		}
	}
	if httpStatus < 200 || httpStatus >= 300 {
		return DeliveryResponseCheck{
			Success:   false,
			Retryable: false,
			ErrorMsg:  fmt.Sprintf("HTTP %d rejected", httpStatus),
		}
	}

	trimmed := bytes.TrimSpace(body)
	switch chType {
	case ChannelTypeFeishu:
		if len(trimmed) == 0 {
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: false,
				ErrorMsg:  "feishu returned empty non-JSON response",
			}
		}
		var parsed struct {
			Code       *int   `json:"code"`
			StatusCode *int   `json:"StatusCode"`
			Msg        string `json:"msg"`
			StatusMsg  string `json:"StatusMessage"`
		}
		if err := json.Unmarshal(trimmed, &parsed); err != nil {
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: false,
				ErrorMsg:  "feishu returned non-JSON response",
			}
		}
		code := 0
		if parsed.Code != nil && *parsed.Code != 0 {
			code = *parsed.Code
		} else if parsed.StatusCode != nil && *parsed.StatusCode != 0 {
			code = *parsed.StatusCode
		}
		if code != 0 {
			msg := parsed.Msg
			if msg == "" {
				msg = parsed.StatusMsg
			}
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: code == 11232,
				ErrorMsg:  fmt.Sprintf("feishu error code=%d %s", code, strings.TrimSpace(msg)),
			}
		}
		return DeliveryResponseCheck{Success: true}

	case ChannelTypeDingTalk:
		if len(trimmed) == 0 {
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: false,
				ErrorMsg:  "dingtalk returned empty non-JSON response",
			}
		}
		var parsed struct {
			ErrCode *int   `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if err := json.Unmarshal(trimmed, &parsed); err != nil {
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: false,
				ErrorMsg:  "dingtalk returned non-JSON response",
			}
		}
		if parsed.ErrCode != nil && *parsed.ErrCode != 0 {
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: *parsed.ErrCode == 130101,
				ErrorMsg:  fmt.Sprintf("dingtalk errcode=%d %s", *parsed.ErrCode, strings.TrimSpace(parsed.ErrMsg)),
			}
		}
		return DeliveryResponseCheck{Success: true}

	case ChannelTypeTelegram:
		var parsed struct {
			OK          *bool  `json:"ok"`
			ErrorCode   int    `json:"error_code"`
			Description string `json:"description"`
		}
		if err := json.Unmarshal(trimmed, &parsed); err != nil {
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: false,
				ErrorMsg:  "telegram returned non-JSON response",
			}
		}
		if parsed.OK == nil || !*parsed.OK {
			return DeliveryResponseCheck{
				Success:   false,
				Retryable: parsed.ErrorCode == 429 || parsed.ErrorCode >= 500,
				ErrorMsg:  fmt.Sprintf("telegram error %d: %s", parsed.ErrorCode, strings.TrimSpace(parsed.Description)),
			}
		}
		return DeliveryResponseCheck{Success: true}

	default: // webhook: any 2xx is success
		return DeliveryResponseCheck{Success: true}
	}
}

// -----------------------------------------------------------------------------
// 1. Feishu Interactive Card + Signature
// -----------------------------------------------------------------------------

func computeFeishuSign(tsSec, secret string) string {
	stringToSign := tsSec + "\n" + secret
	mac := hmac.New(sha256.New, []byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func feishuHeaderTemplate(batch AlertBatch) string {
	switch {
	case batch.BatchKind == ActionTest:
		return "blue"
	case batch.BatchKind == ActionResolved:
		return "green"
	case batch.HighestSeverity == SeverityCritical:
		return "red"
	case batch.HighestSeverity == SeverityHigh:
		return "orange"
	default:
		return "blue"
	}
}

func buildFeishuRequest(ctx context.Context, ch Channel, batch AlertBatch, now time.Time) (*http.Request, error) {
	var md strings.Builder
	md.WriteString(fmt.Sprintf("**状态**: %s (%d 项) | **时间**: %s\n", batchKindLabel(batch.BatchKind), batch.TotalEvents, now.Format(time.RFC3339)))
	for _, ev := range batch.Events {
		tag := "触发"
		if ev.Action == ActionResolved {
			tag = "恢复"
		} else if ev.Action == ActionTest {
			tag = "测试"
		}
		name := ev.EntityName
		if name == "" {
			name = ev.EntityKey
		}
		summary := markdownText(ev.Summary)
		if IsFinOpsDomainEventType(ev.EventType) {
			summary = "\n  " + summary
		}
		md.WriteString(fmt.Sprintf("- **[%s][%s]** `%s` (%s) — %s\n",
			strings.ToUpper(ev.Severity), tag, markdownText(name), EventDisplayName(ev.EventType), summary))
	}
	if batch.OverflowCount > 0 {
		md.WriteString(fmt.Sprintf("\n……及其他 **%d** 项异常，请前往 Sub2API 账号质量面板查看完整明细。", batch.OverflowCount))
	}

	payload := map[string]any{
		"msg_type": "interactive",
		"card": map[string]any{
			"config": map[string]any{"wide_screen_mode": true},
			"header": map[string]any{
				"template": feishuHeaderTemplate(batch),
				"title": map[string]any{
					"tag":     "plain_text",
					"content": batch.Title,
				},
			},
			"elements": []any{
				map[string]any{
					"tag":     "markdown",
					"content": md.String(),
				},
				map[string]any{
					"tag": "note",
					"elements": []any{
						map[string]any{
							"tag":     "plain_text",
							"content": fmt.Sprintf("Delivery: %s · sub2api-plugin-host", batch.DeliveryID),
						},
					},
				},
			},
		},
	}

	if secret := strings.TrimSpace(ch.Secret); secret != "" {
		tsSec := strconv.FormatInt(now.Unix(), 10)
		payload["timestamp"] = tsSec
		payload["sign"] = computeFeishuSign(tsSec, secret)
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ch.WebhookURL, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", alertUserAgent)
	return req, nil
}

// -----------------------------------------------------------------------------
// 2. DingTalk Markdown + Query Signature
// -----------------------------------------------------------------------------

func computeDingTalkSign(tsMs, secret string) string {
	stringToSign := tsMs + "\n" + secret
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(stringToSign))
	return url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
}

func buildDingTalkRequest(ctx context.Context, ch Channel, batch AlertBatch, now time.Time) (*http.Request, error) {
	targetURL := ch.WebhookURL
	if secret := strings.TrimSpace(ch.Secret); secret != "" {
		u, err := url.Parse(ch.WebhookURL)
		if err != nil {
			return nil, err
		}
		tsMs := strconv.FormatInt(now.UnixMilli(), 10)
		sign := computeDingTalkSign(tsMs, secret)
		extra := "timestamp=" + tsMs + "&sign=" + sign
		if u.RawQuery == "" {
			u.RawQuery = extra
		} else {
			u.RawQuery = u.RawQuery + "&" + extra
		}
		targetURL = u.String()
	}

	var md strings.Builder
	md.WriteString("### " + markdownText(batch.Title) + "\n\n")
	md.WriteString(fmt.Sprintf("> **状态**: %s (%d 项) · **时间**: %s\n\n", batchKindLabel(batch.BatchKind), batch.TotalEvents, now.Format(time.RFC3339)))
	for _, ev := range batch.Events {
		name := ev.EntityName
		if name == "" {
			name = ev.EntityKey
		}
		md.WriteString(fmt.Sprintf("- **%s** (`%s`) — %s: %s\n",
			EventDisplayName(ev.EventType), markdownText(name), strings.ToUpper(ev.Severity), markdownText(ev.Summary)))
	}
	if batch.OverflowCount > 0 {
		md.WriteString(fmt.Sprintf("\n……及其他 %d 项异常，请前往 Sub2API 账号质量面板查看完整明细。\n", batch.OverflowCount))
	}
	md.WriteString(fmt.Sprintf("\n`Delivery: %s`", batch.DeliveryID))

	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": batch.Title,
			"text":  md.String(),
		},
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", alertUserAgent)
	return req, nil
}

// -----------------------------------------------------------------------------
// 3. Telegram sendMessage (HTML-escaped + <= 3900 runes)
// -----------------------------------------------------------------------------

func buildTelegramRequest(ctx context.Context, ch Channel, batch AlertBatch, now time.Time) (*http.Request, error) {
	base := strings.TrimRight(strings.TrimSpace(ch.APIBaseURL), "/")
	if base == "" {
		base = defaultTelegramAPIBase
	}
	endpoint := base + "/bot" + strings.TrimSpace(ch.BotToken) + "/sendMessage"

	lines := make([]string, 0, len(batch.Events)+4)
	lines = append(lines, "<b>"+html.EscapeString(batch.Title)+"</b>")
	lines = append(lines, fmt.Sprintf("<i>%s (%d 项) · %s</i>",
		html.EscapeString(batchKindLabel(batch.BatchKind)), batch.TotalEvents, html.EscapeString(now.Format(time.RFC3339))))

	for _, ev := range batch.Events {
		name := ev.EntityName
		if name == "" {
			name = ev.EntityKey
		}
		line := fmt.Sprintf("• <code>%s</code> — <b>%s</b> (%s): %s",
			html.EscapeString(name),
			html.EscapeString(EventDisplayName(ev.EventType)),
			html.EscapeString(strings.ToUpper(ev.Severity)),
			html.EscapeString(ev.Summary),
		)
		lines = append(lines, line)
	}
	if batch.OverflowCount > 0 {
		lines = append(lines, fmt.Sprintf("……及其他 %d 项异常，请前往 Sub2API 账号质量面板查看完整明细。", batch.OverflowCount))
	}
	footer := fmt.Sprintf("<code>Delivery: %s</code>", html.EscapeString(batch.DeliveryID))

	// Assemble lines while strictly respecting maxTelegramRunes without splitting inside HTML tags.
	var sb strings.Builder
	footerRunes := utf8.RuneCountInString("\n" + footer)
	budget := maxTelegramRunes - footerRunes - 32
	truncated := false
	for i, line := range lines {
		add := line
		if i > 0 {
			add = "\n" + line
		}
		if utf8.RuneCountInString(sb.String())+utf8.RuneCountInString(add) > budget {
			truncated = true
			break
		}
		sb.WriteString(add)
	}
	if truncated {
		sb.WriteString("\n<i>(内容过长已截断)</i>")
	}
	sb.WriteString("\n" + footer)

	payload := map[string]any{
		"chat_id":                  strings.TrimSpace(ch.ChatID),
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
		"text":                     sb.String(),
	}
	if ch.ThreadID > 0 {
		payload["message_thread_id"] = ch.ThreadID
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", alertUserAgent)
	return req, nil
}

// -----------------------------------------------------------------------------
// 4. Generic Webhook (s2p.alert.v1 + X-S2P-Timestamp + HMAC-SHA256 / Bearer)
// -----------------------------------------------------------------------------

func computeWebhookSignature(tsSec string, rawBody []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(tsSec))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(rawBody)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func buildWebhookRequest(ctx context.Context, ch Channel, batch AlertBatch, now time.Time) (*http.Request, error) {
	eventHeader := "alert_batch"
	if len(batch.CountsByType) == 1 {
		for k := range batch.CountsByType {
			eventHeader = k
		}
	} else if len(batch.Events) == 1 {
		eventHeader = batch.Events[0].EventType
	}

	payload := map[string]any{
		"schema_version":   AlertPayloadSchema,
		"delivery_id":      batch.DeliveryID,
		"sent_at":          now.Format(time.RFC3339),
		"source":           "sub2api-plugin-host",
		"plugin":           "account-quality",
		"batch_kind":       batch.BatchKind,
		"highest_severity": batch.HighestSeverity,
		"title":            batch.Title,
		"total_events":     batch.TotalEvents,
		"overflow_count":   batch.OverflowCount,
		"events":           batch.Events,
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ch.WebhookURL, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	tsSec := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", alertUserAgent)
	req.Header.Set("X-S2P-Delivery-ID", batch.DeliveryID)
	req.Header.Set("X-S2P-Timestamp", tsSec)
	req.Header.Set("X-S2P-Event", eventHeader)

	secret := strings.TrimSpace(ch.Secret)
	mode := strings.ToLower(strings.TrimSpace(ch.AuthMode))
	if mode == "" && secret != "" {
		mode = AuthModeHMAC
	}
	if secret != "" {
		switch mode {
		case AuthModeHMAC:
			req.Header.Set("X-S2P-Signature", computeWebhookSignature(tsSec, rawBody, secret))
		case AuthModeBearer:
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	}
	return req, nil
}

func batchKindLabel(kind string) string {
	switch kind {
	case ActionFiring:
		return "告警触发"
	case ActionResolved:
		return "故障恢复"
	case ActionMixed:
		return "触发与恢复"
	case ActionTest:
		return "连通性测试"
	default:
		return kind
	}
}
