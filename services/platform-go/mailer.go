package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	emailProviderResend = "resend"
	emailProviderSMTP   = "smtp"
	emailProviderOutbox = "outbox"

	defaultEmailFrom         = "Veriforge <noreply@veriforge.sieralabs.com>"
	defaultResendEndpoint    = "https://api.resend.com/emails"
	defaultSMTPPort          = "587"
	defaultPublicBaseURL     = "https://veriforge.sieralabs.com"
	mailOutboxFileName       = "mail_outbox.ndjson"
	mailerHTTPTimeout        = 10 * time.Second
	mailerMaxResponseBytes   = int64(64 << 10)
	maxInMemoryOutboxEntries = 200
	maxAsyncMailInFlight     = 16
	maxMailOutboxBytes       = int64(2 << 20) // 2 MiB
)

type mailerConfig struct {
	ResendAPIKey   string
	ResendEndpoint string
	SMTPHost       string
	SMTPPort       string
	SMTPUser       string
	SMTPPass       string
	From           string
	DataDir        string
	PublicBaseURL  string

	// Test hooks (unexported; never set from env).
	httpClient   *http.Client
	smtpSendFunc func(ctx context.Context, cfg mailerConfig, to, rawMessage string) error
}

func mailerConfigFromEnv(dataDir string) mailerConfig {
	from := strings.TrimSpace(os.Getenv("VERIFORGE_EMAIL_FROM"))
	if from == "" {
		from = defaultEmailFrom
	}
	port := strings.TrimSpace(os.Getenv("VERIFORGE_SMTP_PORT"))
	if port == "" {
		port = defaultSMTPPort
	}
	baseURL := strings.TrimSpace(os.Getenv("VERIFORGE_PUBLIC_BASE_URL"))
	if baseURL == "" {
		baseURL = defaultPublicBaseURL
	}
	return mailerConfig{
		ResendAPIKey:   strings.TrimSpace(os.Getenv("VERIFORGE_RESEND_API_KEY")),
		ResendEndpoint: defaultResendEndpoint,
		SMTPHost:       strings.TrimSpace(os.Getenv("VERIFORGE_SMTP_HOST")),
		SMTPPort:       port,
		SMTPUser:       strings.TrimSpace(os.Getenv("VERIFORGE_SMTP_USER")),
		SMTPPass:       os.Getenv("VERIFORGE_SMTP_PASS"),
		From:           from,
		DataDir:        strings.TrimSpace(dataDir),
		PublicBaseURL:  baseURL,
	}
}

func (c mailerConfig) provider() string {
	if strings.TrimSpace(c.ResendAPIKey) != "" {
		return emailProviderResend
	}
	if strings.TrimSpace(c.SMTPHost) != "" {
		return emailProviderSMTP
	}
	return emailProviderOutbox
}

func (c mailerConfig) resolvedFrom() string {
	from := strings.TrimSpace(c.From)
	if from == "" {
		return defaultEmailFrom
	}
	return from
}

func (c mailerConfig) resolvedResendEndpoint() string {
	ep := strings.TrimSpace(c.ResendEndpoint)
	if ep == "" {
		return defaultResendEndpoint
	}
	return ep
}

func (c mailerConfig) resolvedPublicBaseURL() string {
	raw := strings.TrimSpace(c.PublicBaseURL)
	if raw == "" {
		return defaultPublicBaseURL
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return defaultPublicBaseURL
	}
	host := strings.ToLower(parsed.Hostname())
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopback) {
		return defaultPublicBaseURL
	}
	return strings.TrimRight(parsed.Scheme+"://"+parsed.Host+parsed.Path, "/")
}

type transactionalEmail struct {
	To       string
	Subject  string
	Template string
	TextBody string
	HTMLBody string
}

// mailOutboxEntry records sanitized delivery audit metadata only.
// Raw message bodies, reset tokens, and full email addresses are never stored.
type mailOutboxEntry struct {
	ID        string    `json:"id"`
	ToMasked  string    `json:"to_masked"`
	Subject   string    `json:"subject"`
	Template  string    `json:"template"`
	Provider  string    `json:"provider"`
	Timestamp time.Time `json:"timestamp"`
}

type transactionalMailer struct {
	cfg           mailerConfig
	outboxMu      sync.Mutex
	inMemOutbox   []mailOutboxEntry
	now           func() time.Time
	asyncMu       sync.Mutex
	asyncCond     *sync.Cond
	asyncInFlight int
}

func newTransactionalMailer(cfg mailerConfig) *transactionalMailer {
	if strings.TrimSpace(cfg.From) == "" {
		cfg.From = defaultEmailFrom
	}
	if strings.TrimSpace(cfg.SMTPPort) == "" {
		cfg.SMTPPort = defaultSMTPPort
	}
	if strings.TrimSpace(cfg.ResendEndpoint) == "" {
		cfg.ResendEndpoint = defaultResendEndpoint
	}
	if strings.TrimSpace(cfg.PublicBaseURL) == "" {
		cfg.PublicBaseURL = defaultPublicBaseURL
	}
	m := &transactionalMailer{
		cfg: cfg,
		now: func() time.Time { return time.Now().UTC() },
	}
	m.asyncCond = sync.NewCond(&m.asyncMu)
	return m
}

func (m *transactionalMailer) Provider() string {
	if m == nil {
		return emailProviderOutbox
	}
	return m.cfg.provider()
}

func (m *transactionalMailer) Wait() {
	if m == nil {
		return
	}
	m.asyncMu.Lock()
	for m.asyncInFlight > 0 {
		m.asyncCond.Wait()
	}
	m.asyncMu.Unlock()
}

func (m *transactionalMailer) InMemoryOutbox() []mailOutboxEntry {
	if m == nil {
		return nil
	}
	m.outboxMu.Lock()
	defer m.outboxMu.Unlock()
	out := make([]mailOutboxEntry, len(m.inMemOutbox))
	copy(out, m.inMemOutbox)
	return out
}

func containsHeaderCRLF(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func maskEmailForAudit(email string) string {
	trimmed := strings.TrimSpace(strings.ToLower(email))
	at := strings.IndexByte(trimmed, '@')
	if at <= 0 || at >= len(trimmed)-1 {
		return "***"
	}
	local := trimmed[:at]
	domain := trimmed[at+1:]
	runes := []rune(local)
	if len(runes) <= 2 {
		return string(runes[0]) + "***@" + domain
	}
	return string(runes[0]) + "***" + string(runes[len(runes)-1]) + "@" + domain
}

func generateMailDeliveryID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("mail_%d", time.Now().UTC().UnixNano())
	}
	return "mail_" + hex.EncodeToString(b)
}

func (m *transactionalMailer) Send(ctx context.Context, msg transactionalEmail) error {
	if m == nil {
		return errors.New("mailer is not initialized")
	}
	to := strings.TrimSpace(msg.To)
	subject := strings.TrimSpace(msg.Subject)
	from := m.cfg.resolvedFrom()
	if to == "" || subject == "" {
		return errors.New("email recipient and subject are required")
	}
	if containsHeaderCRLF(to) || containsHeaderCRLF(subject) || containsHeaderCRLF(from) {
		return errors.New("email header contains forbidden control characters")
	}
	if _, err := mail.ParseAddress(to); err != nil {
		return fmt.Errorf("invalid recipient email: %w", err)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	switch m.Provider() {
	case emailProviderResend:
		return m.sendViaResend(ctx, from, to, msg)
	case emailProviderSMTP:
		return m.sendViaSMTP(ctx, from, to, msg)
	default:
		return m.writeToOutbox(to, subject, msg.Template)
	}
}

// SendAsync dispatches an email on a bounded background worker without blocking
// the caller. Errors are logged without leaking credentials or message bodies.
func (m *transactionalMailer) SendAsync(msg transactionalEmail) {
	if m == nil {
		return
	}
	m.asyncMu.Lock()
	if m.asyncInFlight >= maxAsyncMailInFlight {
		m.asyncMu.Unlock()
		log.Printf("veriforge platform: mailer async queue full, dropping non-blocking %q notification", sanitizeForLog(msg.Template))
		return
	}
	m.asyncInFlight++
	m.asyncMu.Unlock()
	go func() {
		defer func() {
			m.asyncMu.Lock()
			m.asyncInFlight--
			if m.asyncInFlight == 0 {
				m.asyncCond.Broadcast()
			}
			m.asyncMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), mailerHTTPTimeout)
		defer cancel()
		if err := m.Send(ctx, msg); err != nil {
			log.Printf("veriforge platform: async email delivery failed (provider=%s template=%s to=%s): %s",
				sanitizeForLog(m.Provider()), sanitizeForLog(msg.Template), sanitizeForLog(maskEmailForAudit(msg.To)), sanitizeForLog(err.Error()))
		}
	}()
}

func (m *transactionalMailer) httpClient() *http.Client {
	if m.cfg.httpClient != nil {
		return m.cfg.httpClient
	}
	return &http.Client{
		Timeout: mailerHTTPTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (m *transactionalMailer) sendViaResend(ctx context.Context, from, to string, msg transactionalEmail) error {
	endpoint := m.cfg.resolvedResendEndpoint()
	payload := map[string]any{
		"from":    from,
		"to":      []string{to},
		"subject": strings.TrimSpace(msg.Subject),
		"text":    msg.TextBody,
	}
	if strings.TrimSpace(msg.HTMLBody) != "" {
		payload["html"] = msg.HTMLBody
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal resend payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("create resend request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+m.cfg.ResendAPIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "veriforge-platform/1.0")

	resp, err := m.httpClient().Do(req)
	if err != nil {
		return errors.New("resend delivery request failed")
	}
	defer resp.Body.Close()
	_, _ = readBoundedHTTPBody(resp.Body, mailerMaxResponseBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("resend API returned status %d", resp.StatusCode)
	}
	return nil
}

func buildRFC822Message(from, to, subject, textBody string, now time.Time) string {
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: " + subject + "\r\n")
	b.WriteString("Date: " + now.UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	normalizedBody := strings.ReplaceAll(strings.ReplaceAll(textBody, "\r\n", "\n"), "\n", "\r\n")
	b.WriteString(normalizedBody)
	if !strings.HasSuffix(normalizedBody, "\r\n") {
		b.WriteString("\r\n")
	}
	return b.String()
}

func extractEnvelopeAddress(headerAddr string) (string, error) {
	parsed, err := mail.ParseAddress(headerAddr)
	if err != nil {
		return "", err
	}
	return parsed.Address, nil
}

func (m *transactionalMailer) sendViaSMTP(ctx context.Context, from, to string, msg transactionalEmail) error {
	rawMessage := buildRFC822Message(from, to, strings.TrimSpace(msg.Subject), msg.TextBody, m.now())
	if m.cfg.smtpSendFunc != nil {
		return m.cfg.smtpSendFunc(ctx, m.cfg, to, rawMessage)
	}
	return defaultSMTPSend(ctx, m.cfg, from, to, rawMessage)
}

func defaultSMTPSend(ctx context.Context, cfg mailerConfig, from, to, rawMessage string) error {
	host := strings.TrimSpace(cfg.SMTPHost)
	port := strings.TrimSpace(cfg.SMTPPort)
	if port == "" {
		port = defaultSMTPPort
	}
	fromAddr, err := extractEnvelopeAddress(from)
	if err != nil {
		return fmt.Errorf("parse from address: %w", err)
	}
	toAddr, err := extractEnvelopeAddress(to)
	if err != nil {
		return fmt.Errorf("parse to address: %w", err)
	}

	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: mailerHTTPTimeout}
	tlsCfg := &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}

	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(mailerHTTPTimeout)
	}

	var conn net.Conn
	var client *smtp.Client
	if port == "465" {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return errors.New("smtp TLS dial failed")
		}
		_ = conn.SetDeadline(deadline)
		client, err = smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return errors.New("smtp TLS handshake failed")
		}
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return errors.New("smtp dial failed")
		}
		_ = conn.SetDeadline(deadline)
		client, err = smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return errors.New("smtp client init failed")
		}
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			_ = client.Close()
			return errors.New("smtp server does not advertise STARTTLS; refusing plaintext delivery")
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			_ = client.Close()
			return errors.New("smtp STARTTLS failed")
		}
	}
	defer client.Close()

	if cfg.SMTPUser != "" {
		auth := smtp.PlainAuth("", cfg.SMTPUser, cfg.SMTPPass, host)
		if err := client.Auth(auth); err != nil {
			return errors.New("smtp authentication failed")
		}
	}
	if err := client.Mail(fromAddr); err != nil {
		return errors.New("smtp MAIL FROM failed")
	}
	if err := client.Rcpt(toAddr); err != nil {
		return errors.New("smtp RCPT TO failed")
	}
	wc, err := client.Data()
	if err != nil {
		return errors.New("smtp DATA failed")
	}
	if _, err := io.WriteString(wc, rawMessage); err != nil {
		_ = wc.Close()
		return errors.New("smtp message write failed")
	}
	if err := wc.Close(); err != nil {
		return errors.New("smtp message close failed")
	}
	return client.Quit()
}

func (m *transactionalMailer) writeToOutbox(to, subject, template string) error {
	if strings.TrimSpace(template) == "" {
		template = "transactional"
	}
	entry := mailOutboxEntry{
		ID:        generateMailDeliveryID(),
		ToMasked:  maskEmailForAudit(to),
		Subject:   subject,
		Template:  template,
		Provider:  emailProviderOutbox,
		Timestamp: m.now().UTC(),
	}

	m.outboxMu.Lock()
	defer m.outboxMu.Unlock()

	dataDir := strings.TrimSpace(m.cfg.DataDir)
	if dataDir != "" {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return fmt.Errorf("create mail outbox dir: %w", err)
		}
		outboxPath := filepath.Join(dataDir, mailOutboxFileName)
		encoded, err := json.Marshal(entry)
		if err != nil {
			return fmt.Errorf("marshal mail outbox entry: %w", err)
		}
		encoded = append(encoded, '\n')

		// Bound audit outbox size by atomically rotating when reaching maxMailOutboxBytes.
		if info, statErr := os.Stat(outboxPath); statErr == nil && info.Size()+int64(len(encoded)) > maxMailOutboxBytes {
			if err := writeFileAtomic0600(outboxPath, encoded); err != nil {
				return err
			}
		} else {
			f, err := os.OpenFile(outboxPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				return fmt.Errorf("open mail outbox: %w", err)
			}
			if err := f.Chmod(0o600); err != nil {
				_ = f.Close()
				return fmt.Errorf("chmod mail outbox: %w", err)
			}
			if _, err := f.Write(encoded); err != nil {
				_ = f.Close()
				return fmt.Errorf("write mail outbox: %w", err)
			}
			if err := f.Sync(); err != nil {
				_ = f.Close()
				return fmt.Errorf("sync mail outbox: %w", err)
			}
			if err := f.Close(); err != nil {
				return fmt.Errorf("close mail outbox: %w", err)
			}
		}
	}

	m.inMemOutbox = append(m.inMemOutbox, entry)
	if len(m.inMemOutbox) > maxInMemoryOutboxEntries {
		m.inMemOutbox = m.inMemOutbox[len(m.inMemOutbox)-maxInMemoryOutboxEntries:]
	}
	return nil
}

func (m *transactionalMailer) SendPasswordReset(ctx context.Context, toEmail, rawToken string, ttl time.Duration) error {
	resetURL := fmt.Sprintf("%s/reset-password?token=%s", m.cfg.resolvedPublicBaseURL(), url.QueryEscape(rawToken))
	minutes := int(ttl / time.Minute)
	if minutes < 1 {
		minutes = 30
	}
	textBody := fmt.Sprintf(
		"You requested a Veriforge password reset.\n\nUse the link below within %d minutes to choose a new password:\n%s\n\nIf you did not request this, you can safely ignore this email.",
		minutes, resetURL,
	)
	htmlBody := fmt.Sprintf(
		"<p>You requested a Veriforge password reset.</p><p><a href=\"%s\">Reset your password</a> (expires in %d minutes).</p><p>If you did not request this, you can safely ignore this email.</p>",
		resetURL, minutes,
	)
	return m.Send(ctx, transactionalEmail{
		To:       toEmail,
		Subject:  "Reset your Veriforge password",
		Template: "password_reset",
		TextBody: textBody,
		HTMLBody: htmlBody,
	})
}

func (m *transactionalMailer) SendSpendAlertAsync(toEmail, planLabel string, thresholdPct, currentSpendUSD, monthlyCapUSD, reviewsUsed, reviewsLimit int) {
	subject := fmt.Sprintf("Veriforge spend alert: %d%% threshold reached (%s plan)", thresholdPct, planLabel)
	textBody := fmt.Sprintf(
		"Your Veriforge workspace reached the %d%% spend/usage alert threshold.\n\nPlan: %s ($%d/mo)\nConfigured monthly cap: $%d\nReviews used: %d / %d\n\nReview your billing settings in the Veriforge dashboard.",
		thresholdPct, planLabel, currentSpendUSD, monthlyCapUSD, reviewsUsed, reviewsLimit,
	)
	m.SendAsync(transactionalEmail{
		To:       toEmail,
		Subject:  subject,
		Template: "spend_alert",
		TextBody: textBody,
	})
}
