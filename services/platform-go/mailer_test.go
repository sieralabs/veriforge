package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMailerOutboxModeMasksEmailAndNeverLogsResetToken(t *testing.T) {
	dir := t.TempDir()
	m := newTransactionalMailer(mailerConfig{
		DataDir:       dir,
		PublicBaseURL: "https://veriforge.example.com",
	})
	if m.Provider() != emailProviderOutbox {
		t.Fatalf("Provider = %q, want %q", m.Provider(), emailProviderOutbox)
	}

	rawSecretToken := "super-secret-reset-token-DO-NOT-LOG-999"
	if err := m.SendPasswordReset(context.Background(), "alice.smith@example.com", rawSecretToken, 30*time.Minute); err != nil {
		t.Fatalf("SendPasswordReset: %v", err)
	}

	outboxPath := filepath.Join(dir, mailOutboxFileName)
	info, err := os.Stat(outboxPath)
	if err != nil {
		t.Fatalf("stat mail_outbox.ndjson: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mail_outbox.ndjson perms = %o, want 0600", info.Mode().Perm())
	}

	raw, err := os.ReadFile(outboxPath)
	if err != nil {
		t.Fatalf("read mail_outbox.ndjson: %v", err)
	}
	text := string(raw)
	if strings.Contains(text, rawSecretToken) || strings.Contains(text, "alice.smith@example.com") {
		t.Fatalf("mail_outbox.ndjson leaked raw token or full email: %s", text)
	}

	var entry mailOutboxEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &entry); err != nil {
		t.Fatalf("unmarshal outbox entry: %v", err)
	}
	if entry.Provider != emailProviderOutbox || entry.Template != "password_reset" || entry.ToMasked != "a***h@example.com" || entry.ID == "" {
		t.Fatalf("unexpected outbox entry: %+v", entry)
	}
}

func TestMailerResendMode(t *testing.T) {
	var authHeader string
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"re_123"}`))
	}))
	defer srv.Close()

	m := newTransactionalMailer(mailerConfig{
		ResendAPIKey:   "re_test_secret_key",
		ResendEndpoint: srv.URL,
		From:           "Veriforge <noreply@veriforge.sieralabs.com>",
		PublicBaseURL:  "https://veriforge.sieralabs.com",
	})
	if m.Provider() != emailProviderResend {
		t.Fatalf("Provider = %q, want %q", m.Provider(), emailProviderResend)
	}
	if err := m.SendPasswordReset(context.Background(), "bob@example.com", "tok_abc123", 30*time.Minute); err != nil {
		t.Fatalf("SendPasswordReset via Resend: %v", err)
	}
	if authHeader != "Bearer re_test_secret_key" {
		t.Fatalf("Authorization header = %q", authHeader)
	}
	if gotPayload["subject"] != "Reset your Veriforge password" {
		t.Fatalf("unexpected Resend subject: %+v", gotPayload)
	}
	textBody, _ := gotPayload["text"].(string)
	if !strings.Contains(textBody, "https://veriforge.sieralabs.com/reset-password?token=tok_abc123") {
		t.Fatalf("expected reset URL in Resend text body, got: %s", textBody)
	}
}

func TestMailerSMTPModeAndHeaderInjectionProtection(t *testing.T) {
	var capturedTo, capturedRaw string
	m := newTransactionalMailer(mailerConfig{
		SMTPHost: "smtp.example.com",
		SMTPPort: "587",
		SMTPUser: "veriforge",
		SMTPPass: "secret",
		smtpSendFunc: func(_ context.Context, _ mailerConfig, to, rawMessage string) error {
			capturedTo = to
			capturedRaw = rawMessage
			return nil
		},
	})
	if m.Provider() != emailProviderSMTP {
		t.Fatalf("Provider = %q, want %q", m.Provider(), emailProviderSMTP)
	}

	// Reject CRLF header injection.
	if err := m.Send(context.Background(), transactionalEmail{
		To:       "victim@example.com",
		Subject:  "Hello\r\nBcc: attacker@evil.com",
		TextBody: "hi",
	}); err == nil {
		t.Fatalf("expected CRLF injection in subject to be rejected")
	}

	if err := m.Send(context.Background(), transactionalEmail{
		To:       "dev@example.com",
		Subject:  "Veriforge Notification",
		TextBody: "Line 1\nLine 2",
	}); err != nil {
		t.Fatalf("SMTP Send failed: %v", err)
	}
	if capturedTo != "dev@example.com" || !strings.Contains(capturedRaw, "Subject: Veriforge Notification\r\n") {
		t.Fatalf("unexpected SMTP payload: to=%q raw=%q", capturedTo, capturedRaw)
	}
}

func TestSpendAlertNotificationIdempotentAndNonBlocking(t *testing.T) {
	dir := t.TempDir()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	defer store.wal.Close()
	svc := newUserAccountService(store)

	var sendCount int32
	svc.mailer = newTransactionalMailer(mailerConfig{
		SMTPHost: "smtp.local",
		smtpSendFunc: func(_ context.Context, _ mailerConfig, to, rawMessage string) error {
			atomic.AddInt32(&sendCount, 1)
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.registerRoutes(mux)

	// Signup on team plan ($49/mo) and enable spend alert with $50 monthly cap & 80% alert ($49/$50 = 98% >= 80%).
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "billing-alert@example.com",
		"password": "strong-password-123",
		"plan":     "team",
	}, nil, map[string]string{"Origin": "http://veriforge.local"})
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status=%d body=%s", signupRec.Code, signupRec.Body.String())
	}
	cookie := findSessionCookie(t, signupRec)

	patchRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"spend_alert": map[string]any{
			"enabled":         true,
			"monthly_cap_usd": 50,
			"alert_at_80_pct": true,
			"alert_email":     "finance@example.com",
		},
	}, cookie, map[string]string{"Origin": "http://veriforge.local"})
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /v1/me/billing status=%d body=%s", patchRec.Code, patchRec.Body.String())
	}
	svc.mailer.Wait()
	if got := atomic.LoadInt32(&sendCount); got != 1 {
		t.Fatalf("expected 1 spend alert email on 80%% threshold, got %d", got)
	}

	// Second update at same 80% threshold in same month MUST be idempotent (no duplicate email).
	patchRec2 := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"spend_alert": map[string]any{
			"enabled":         true,
			"monthly_cap_usd": 55,
			"alert_at_80_pct": true,
		},
	}, cookie, map[string]string{"Origin": "http://veriforge.local"})
	if patchRec2.Code != http.StatusOK {
		t.Fatalf("second PATCH /v1/me/billing status=%d", patchRec2.Code)
	}
	svc.mailer.Wait()
	if got := atomic.LoadInt32(&sendCount); got != 1 {
		t.Fatalf("expected idempotent spend alert (still 1), got %d", got)
	}

	// Lowering cap to $40 crosses 100% threshold -> sends 100% escalation alert once!
	patchRec3 := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"spend_alert": map[string]any{
			"enabled":         true,
			"monthly_cap_usd": 40,
			"alert_at_80_pct": true,
		},
	}, cookie, map[string]string{"Origin": "http://veriforge.local"})
	if patchRec3.Code != http.StatusOK {
		t.Fatalf("third PATCH /v1/me/billing status=%d", patchRec3.Code)
	}
	svc.mailer.Wait()
	if got := atomic.LoadInt32(&sendCount); got != 2 {
		t.Fatalf("expected 2nd spend alert on 100%% escalation, got %d", got)
	}
}
