package alerting

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAdapters_SignaturesHTMLAndSanitization(t *testing.T) {
	now := time.Date(2026, 12, 28, 7, 10, 0, 0, time.UTC)
	batch := AlertBatch{
		DeliveryID:      "dlv-20261228T071000Z-a1b2c3d4",
		CreatedAt:       now,
		BatchKind:       ActionFiring,
		HighestSeverity: SeverityCritical,
		Title:           "[Sub2API 告警][CRITICAL] 账号认证失效 — <script>alert('x&y')</script>",
		TotalEvents:     1,
		CountsByType:    map[string]int{EventAccountAuthDead: 1},
		Events: []AlertEventItem{
			{
				EventType:  EventAccountAuthDead,
				Action:     ActionFiring,
				Severity:   SeverityCritical,
				EntityKey:  "account:42",
				EntityName: `<script>alert("xss")&'test'</script>`,
				Platform:   "anthropic",
				Summary:    `401 <invalid> & "bad" 'key'`,
				ObservedAt: now,
			},
		},
	}

	// 1. Feishu HMAC-SHA256(key="ts\nsecret", msg="") Base64 + response code check
	feishuCh := Channel{
		ID:         "ch_feishu",
		Name:       "Feishu Ops",
		Type:       ChannelTypeFeishu,
		WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/secret-hook-123456",
		Secret:     "feishu-sign-secret",
	}
	req, err := BuildChannelRequest(context.Background(), feishuCh, batch, now)
	if err != nil {
		t.Fatalf("BuildChannelRequest feishu: %v", err)
	}
	raw, _ := io.ReadAll(req.Body)
	var feishuPayload map[string]any
	if err := json.Unmarshal(raw, &feishuPayload); err != nil {
		t.Fatalf("unmarshal feishu payload: %v", err)
	}
	tsSec := strconv.FormatInt(now.Unix(), 10)
	expectedFeishuMac := hmac.New(sha256.New, []byte(tsSec+"\n"+feishuCh.Secret))
	expectedFeishuSign := base64.StdEncoding.EncodeToString(expectedFeishuMac.Sum(nil))
	if feishuPayload["timestamp"] != tsSec || feishuPayload["sign"] != expectedFeishuSign {
		t.Fatalf("feishu signature mismatch: got ts=%v sign=%v want ts=%s sign=%s",
			feishuPayload["timestamp"], feishuPayload["sign"], tsSec, expectedFeishuSign)
	}
	if chk := VerifyChannelResponse(ChannelTypeFeishu, 200, []byte(`{"code":0,"msg":"success"}`)); !chk.Success {
		t.Fatalf("expected feishu code=0 success, got %+v", chk)
	}
	if chk := VerifyChannelResponse(ChannelTypeFeishu, 200, []byte(`{"code":19021,"msg":"sign mismatch"}`)); chk.Success || chk.Retryable {
		t.Fatalf("expected feishu code=19021 non-retryable failure, got %+v", chk)
	}
	if chk := VerifyChannelResponse(ChannelTypeFeishu, 200, []byte(`{"code":11232,"msg":"rate limited"}`)); chk.Success || !chk.Retryable {
		t.Fatalf("expected feishu code=11232 retryable failure, got %+v", chk)
	}

	// 2. DingTalk url.QueryEscape(Base64(HMAC-SHA256(key=secret, msg="tsMs\nsecret"))) + errcode check
	dingCh := Channel{
		ID:         "ch_ding",
		Name:       "DingTalk Ops",
		Type:       ChannelTypeDingTalk,
		WebhookURL: "https://oapi.dingtalk.com/robot/send?access_token=dingtoken987654",
		Secret:     "SEC1234567890abcdef",
	}
	dingReq, err := BuildChannelRequest(context.Background(), dingCh, batch, now)
	if err != nil {
		t.Fatalf("BuildChannelRequest dingtalk: %v", err)
	}
	tsMs := strconv.FormatInt(now.UnixMilli(), 10)
	dingMac := hmac.New(sha256.New, []byte(dingCh.Secret))
	dingMac.Write([]byte(tsMs + "\n" + dingCh.Secret))
	expectedDingSign := url.QueryEscape(base64.StdEncoding.EncodeToString(dingMac.Sum(nil)))
	if !strings.Contains(dingReq.URL.RawQuery, "access_token=dingtoken987654") {
		t.Fatalf("dingtalk query lost access_token: %s", dingReq.URL.RawQuery)
	}
	if !strings.Contains(dingReq.URL.RawQuery, "timestamp="+tsMs) || !strings.Contains(dingReq.URL.RawQuery, "sign="+expectedDingSign) {
		t.Fatalf("dingtalk sign query mismatch: got %s, want sign=%s", dingReq.URL.RawQuery, expectedDingSign)
	}
	if chk := VerifyChannelResponse(ChannelTypeDingTalk, 200, []byte(`{"errcode":310000,"errmsg":"sign not match"}`)); chk.Success || chk.Retryable {
		t.Fatalf("expected dingtalk errcode=310000 non-retryable failure, got %+v", chk)
	}
	if chk := VerifyChannelResponse(ChannelTypeDingTalk, 200, []byte(`{"errcode":130101,"errmsg":"rate limit"}`)); chk.Success || !chk.Retryable {
		t.Fatalf("expected dingtalk errcode=130101 retryable failure, got %+v", chk)
	}

	// 3. Webhook HMAC-SHA256 & Bearer
	whHMAC := Channel{
		ID:         "ch_wh_hmac",
		Name:       "Webhook HMAC",
		Type:       ChannelTypeWebhook,
		WebhookURL: "https://alerts.example.com/ingest",
		Secret:     "wh-hmac-secret",
		AuthMode:   AuthModeHMAC,
	}
	whReq, err := BuildChannelRequest(context.Background(), whHMAC, batch, now)
	if err != nil {
		t.Fatalf("BuildChannelRequest webhook hmac: %v", err)
	}
	whBody, _ := io.ReadAll(whReq.Body)
	expectedWHMac := hmac.New(sha256.New, []byte(whHMAC.Secret))
	expectedWHMac.Write([]byte(tsSec + "."))
	expectedWHMac.Write(whBody)
	expectedWHSig := "sha256=" + hex.EncodeToString(expectedWHMac.Sum(nil))
	if whReq.Header.Get("X-S2P-Timestamp") != tsSec || whReq.Header.Get("X-S2P-Signature") != expectedWHSig {
		t.Fatalf("webhook HMAC mismatch: ts=%q sig=%q want sig=%q",
			whReq.Header.Get("X-S2P-Timestamp"), whReq.Header.Get("X-S2P-Signature"), expectedWHSig)
	}

	whBearer := whHMAC
	whBearer.AuthMode = AuthModeBearer
	whBearer.Secret = "bearer-tok-xyz"
	whBReq, err := BuildChannelRequest(context.Background(), whBearer, batch, now)
	if err != nil {
		t.Fatalf("BuildChannelRequest webhook bearer: %v", err)
	}
	if whBReq.Header.Get("Authorization") != "Bearer bearer-tok-xyz" {
		t.Fatalf("webhook Bearer header mismatch: %q", whBReq.Header.Get("Authorization"))
	}

	// 4. Telegram HTML escaping + *url.Error bot<TOKEN> zero-leak sanitization
	tgCh := Channel{
		ID:       "ch_tg",
		Name:     "TG Ops",
		Type:     ChannelTypeTelegram,
		BotToken: "123456789:AAH_SUPER_SECRET_BOT_TOKEN_XYZ",
		ChatID:   "-100192837465",
		ThreadID: 42,
	}
	tgReq, err := BuildChannelRequest(context.Background(), tgCh, batch, now)
	if err != nil {
		t.Fatalf("BuildChannelRequest telegram: %v", err)
	}
	tgRaw, _ := io.ReadAll(tgReq.Body)
	var tgPayload struct {
		ChatID          string `json:"chat_id"`
		ParseMode       string `json:"parse_mode"`
		MessageThreadID int64  `json:"message_thread_id"`
		Text            string `json:"text"`
	}
	if err := json.Unmarshal(tgRaw, &tgPayload); err != nil {
		t.Fatalf("unmarshal telegram payload: %v", err)
	}
	if tgPayload.ParseMode != "HTML" || tgPayload.MessageThreadID != 42 {
		t.Fatalf("unexpected telegram payload meta: %+v", tgPayload)
	}
	if strings.Contains(tgPayload.Text, "<script>") {
		t.Fatalf("unescaped <script> found in Telegram HTML text: %s", tgPayload.Text)
	}
	if !strings.Contains(tgPayload.Text, "&lt;script&gt;") {
		t.Fatalf("expected HTML-escaped &lt;script&gt; in Telegram text: %s", tgPayload.Text)
	}

	// Simulate *url.Error containing /bot<TOKEN> in URL -> MUST be completely stripped!
	simURL := "https://api.telegram.org/bot" + tgCh.BotToken + "/sendMessage"
	simErr := &url.Error{
		Op:  "Post",
		URL: simURL,
		Err: errors.New("dial tcp timeout on " + simURL),
	}
	sanitized := SanitizeError(simErr, ChannelSecrets(tgCh)...)
	if strings.Contains(sanitized, tgCh.BotToken) || strings.Contains(sanitized, "AAH_SUPER_SECRET") {
		t.Fatalf("Telegram bot token leaked in SanitizeError: %q", sanitized)
	}
	if !strings.Contains(sanitized, "***REDACTED***") {
		t.Fatalf("expected redaction marker in sanitized error, got %q", sanitized)
	}

	// Verify MaskWebhookURL masks both path hook token and query access_token.
	maskedFeishu := MaskWebhookURL(feishuCh.WebhookURL)
	if strings.Contains(maskedFeishu, "secret-hook-123456") {
		t.Fatalf("feishu hook token leaked in MaskWebhookURL: %s", maskedFeishu)
	}
	maskedDing := MaskWebhookURL(dingCh.WebhookURL)
	if strings.Contains(maskedDing, "dingtoken987654") {
		t.Fatalf("dingtalk access_token leaked in MaskWebhookURL: %s", maskedDing)
	}
}
