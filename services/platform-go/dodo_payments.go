package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	dodoEnvVar               = "VERIFORGE_DODO_ENV"
	dodoAPIBaseURLEnvVar     = "VERIFORGE_DODO_API_BASE_URL"
	dodoAPIKeyEnvVar         = "VERIFORGE_DODO_API_KEY"
	dodoWebhookSecretEnvVar  = "VERIFORGE_DODO_WEBHOOK_SECRET"
	dodoProductProIDEnvVar   = "VERIFORGE_DODO_PRODUCT_PRO_ID"
	dodoProductTeamIDEnvVar  = "VERIFORGE_DODO_PRODUCT_TEAM_ID"
	dodoPublicBaseURLEnvVar  = "VERIFORGE_PUBLIC_BASE_URL"
	defaultDodoPublicBaseURL = "https://veriforge.sieralabs.com"
	dodoTestAPIBaseURL       = "https://test.dodopayments.com"
	dodoLiveAPIBaseURL       = "https://live.dodopayments.com"

	dodoHTTPTimeout          = 15 * time.Second
	dodoMaxAPIResponseBytes  = 256 * 1024
	dodoMaxWebhookBodyBytes  = 512 * 1024
	dodoWebhookMaxClockSkew  = 5 * time.Minute
	maxBillingInvoices       = 50
	maxProcessedWebhookIDs   = 200
	maxWebhookIDLen          = 256
	maxDodoReturnPathLen     = 128
)

type dodoPaymentsConfig struct {
	Env           string
	APIBaseURL    string
	APIKey        string
	WebhookSecret string
	ProductProID  string
	ProductTeamID string
	PublicBaseURL string
	HTTPClient    *http.Client
	Now           func() time.Time
}

type dodoPaymentsService struct {
	env                string // "test" or "live"
	apiBaseURL         string
	apiKey             string
	webhookSecretBytes []byte
	productProID       string
	productTeamID      string
	publicBaseURL      string
	testAllowedHost    string
	httpClient         *http.Client
	now                func() time.Time
}

type billingProviderMeta struct {
	Provider        string
	CheckoutEnabled bool
	CheckoutMode    string
}

func manualBillingProviderMeta() billingProviderMeta {
	return billingProviderMeta{
		Provider:        "manual",
		CheckoutEnabled: false,
		CheckoutMode:    "",
	}
}

func dodoPaymentsConfigFromEnv() dodoPaymentsConfig {
	return dodoPaymentsConfig{
		Env:           strings.TrimSpace(os.Getenv(dodoEnvVar)),
		APIBaseURL:    strings.TrimSpace(os.Getenv(dodoAPIBaseURLEnvVar)),
		APIKey:        strings.TrimSpace(os.Getenv(dodoAPIKeyEnvVar)),
		WebhookSecret: strings.TrimSpace(os.Getenv(dodoWebhookSecretEnvVar)),
		ProductProID:  strings.TrimSpace(os.Getenv(dodoProductProIDEnvVar)),
		ProductTeamID: strings.TrimSpace(os.Getenv(dodoProductTeamIDEnvVar)),
		PublicBaseURL: strings.TrimSpace(os.Getenv(dodoPublicBaseURLEnvVar)),
	}
}

func decodeStandardWebhookSecret(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty webhook secret")
	}
	trimmed = strings.TrimPrefix(trimmed, "whsec_")
	if trimmed == "" {
		return nil, errors.New("webhook secret missing key material")
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 webhook secret: %w", err)
		}
	}
	if len(decoded) == 0 {
		return nil, errors.New("decoded webhook secret is empty")
	}
	return decoded, nil
}

func newDodoPaymentsService(cfg dodoPaymentsConfig) *dodoPaymentsService {
	env := strings.ToLower(strings.TrimSpace(cfg.Env))
	switch env {
	case "live":
		// valid
	case "", "test":
		env = "test"
	default:
		log.Printf("veriforge platform: unrecognized %s %q; defaulting to test", dodoEnvVar, cfg.Env)
		env = "test"
	}

	apiBase := dodoTestAPIBaseURL
	if env == "live" {
		apiBase = dodoLiveAPIBaseURL
	}
	testAllowedHost := ""
	if rawBase := strings.TrimSpace(cfg.APIBaseURL); rawBase != "" {
		validated, err := validateHTTPSOrLoopbackHTTPURL(rawBase)
		if err != nil {
			log.Printf("veriforge platform: invalid %s; using default %s", dodoAPIBaseURLEnvVar, apiBase)
		} else {
			apiBase = strings.TrimRight(validated, "/")
			if parsed, parseErr := url.Parse(apiBase); parseErr == nil && isLoopbackHost(parsed.Hostname()) {
				testAllowedHost = strings.ToLower(parsed.Hostname())
			}
		}
	}

	publicBase := defaultDodoPublicBaseURL
	if rawPublic := strings.TrimSpace(cfg.PublicBaseURL); rawPublic != "" {
		validated, err := validatePublicBaseURL(rawPublic)
		if err != nil {
			log.Printf("veriforge platform: invalid %s for billing return URL; using default", dodoPublicBaseURLEnvVar)
		} else {
			publicBase = strings.TrimRight(validated, "/")
		}
	}

	var secretBytes []byte
	if rawSecret := strings.TrimSpace(cfg.WebhookSecret); rawSecret != "" {
		decoded, err := decodeStandardWebhookSecret(rawSecret)
		if err != nil {
			log.Printf("veriforge platform: invalid %s; Dodo webhooks disabled", dodoWebhookSecretEnvVar)
		} else {
			secretBytes = decoded
		}
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: dodoHTTPTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	return &dodoPaymentsService{
		env:                env,
		apiBaseURL:         apiBase,
		apiKey:             strings.TrimSpace(cfg.APIKey),
		webhookSecretBytes: secretBytes,
		productProID:       strings.TrimSpace(cfg.ProductProID),
		productTeamID:      strings.TrimSpace(cfg.ProductTeamID),
		publicBaseURL:      publicBase,
		testAllowedHost:    testAllowedHost,
		httpClient:         client,
		now:                cfg.Now,
	}
}

func (d *dodoPaymentsService) checkoutEnabled() bool {
	if d == nil {
		return false
	}
	return d.apiKey != "" && (d.productProID != "" || d.productTeamID != "")
}

func (d *dodoPaymentsService) webhookEnabled() bool {
	return d != nil && len(d.webhookSecretBytes) > 0
}

func (d *dodoPaymentsService) providerMeta() billingProviderMeta {
	if !d.checkoutEnabled() {
		return manualBillingProviderMeta()
	}
	return billingProviderMeta{
		Provider:        "dodo",
		CheckoutEnabled: true,
		CheckoutMode:    d.env,
	}
}

func (d *dodoPaymentsService) productIDForPlan(plan string) string {
	if d == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "pro":
		return d.productProID
	case "team":
		return d.productTeamID
	default:
		return ""
	}
}

func (d *dodoPaymentsService) planForProductID(productID string) string {
	if d == nil {
		return ""
	}
	pid := strings.TrimSpace(productID)
	if pid == "" {
		return ""
	}
	if d.productProID != "" && pid == d.productProID {
		return "pro"
	}
	if d.productTeamID != "" && pid == d.productTeamID {
		return "team"
	}
	return ""
}

func sanitizeDodoReturnPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxDodoReturnPathLen {
		return "/settings/billing"
	}
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return "/settings/billing"
	}
	if strings.ContainsAny(trimmed, "\\?#\r\n\t ") || strings.Contains(trimmed, "..") || strings.Contains(trimmed, "://") {
		return "/settings/billing"
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '/' || c == '-' || c == '_'
		if !valid {
			return "/settings/billing"
		}
	}
	return trimmed
}

func (d *dodoPaymentsService) buildCheckoutReturnURL(plan, returnPath string) string {
	safePath := sanitizeDodoReturnPath(returnPath)
	q := url.Values{}
	q.Set("checkout", "success")
	q.Set("plan", plan)
	return fmt.Sprintf("%s%s?%s", strings.TrimRight(d.publicBaseURL, "/"), safePath, q.Encode())
}

func (d *dodoPaymentsService) buildPortalReturnURL() string {
	return strings.TrimRight(d.publicBaseURL, "/") + "/settings/billing"
}

func (d *dodoPaymentsService) validateRedirectURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("empty redirect URL")
	}
	if strings.ContainsAny(trimmed, "\r\n\t") {
		return "", errors.New("redirect URL contains control characters")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("malformed redirect URL")
	}
	if u.User != nil {
		return "", errors.New("redirect URL must not contain userinfo")
	}
	host := strings.ToLower(u.Hostname())
	scheme := strings.ToLower(u.Scheme)
	if host == "" {
		return "", errors.New("redirect URL missing host")
	}
	if scheme == "https" && (host == "dodopayments.com" || strings.HasSuffix(host, ".dodopayments.com")) {
		return u.String(), nil
	}
	if d != nil && d.testAllowedHost != "" && strings.EqualFold(host, d.testAllowedHost) {
		if scheme == "https" || (scheme == "http" && isLoopbackHost(host)) {
			return u.String(), nil
		}
	}
	return "", fmt.Errorf("disallowed redirect URL host %q", host)
}

// Standard Webhooks verification (https://www.standardwebhooks.com/)
// Signature = base64(HMAC-SHA256(secretBytes, webhook-id + "." + webhook-timestamp + "." + rawBody))
func verifyStandardWebhookSignature(secretBytes []byte, webhookID, webhookTimestamp, webhookSignature string, rawBody []byte, now time.Time) error {
	if len(secretBytes) == 0 {
		return errors.New("webhook secret not configured")
	}
	id := strings.TrimSpace(webhookID)
	tsRaw := strings.TrimSpace(webhookTimestamp)
	sigHeader := strings.TrimSpace(webhookSignature)
	if id == "" || tsRaw == "" || sigHeader == "" {
		return errors.New("missing required webhook signature headers")
	}
	if len(id) > maxWebhookIDLen || strings.ContainsAny(id, "\r\n\x00") {
		return errors.New("invalid webhook id")
	}
	if err := parseWebhookTimestamp(tsRaw, now, dodoWebhookMaxClockSkew); err != nil {
		return err
	}

	mac := hmac.New(sha256.New, secretBytes)
	mac.Write([]byte(id))
	mac.Write([]byte("."))
	mac.Write([]byte(tsRaw))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	expectedBytes := []byte(expected)

	for _, token := range strings.Fields(sigHeader) {
		if !strings.HasPrefix(token, "v1,") {
			continue
		}
		candidate := token[len("v1,"):]
		if candidate == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(candidate), expectedBytes) == 1 {
			return nil
		}
	}
	return errors.New("webhook signature mismatch")
}

// Dodo Payments API client methods

type dodoProductCartItem struct {
	ProductID string `json:"product_id"`
	Quantity  int    `json:"quantity"`
}

type dodoCheckoutCustomerPayload struct {
	CustomerID string `json:"customer_id,omitempty"`
	Email      string `json:"email,omitempty"`
	Name       string `json:"name,omitempty"`
}

type dodoCreateCheckoutPayload struct {
	ProductCart []dodoProductCartItem       `json:"product_cart"`
	Customer    dodoCheckoutCustomerPayload `json:"customer"`
	ReturnURL   string                      `json:"return_url"`
	Metadata    map[string]string           `json:"metadata"`
}

type dodoCreateCheckoutResponse struct {
	SessionID   string `json:"session_id"`
	CheckoutURL string `json:"checkout_url"`
}

type dodoPortalSessionResponse struct {
	Link string `json:"link"`
}

func (d *dodoPaymentsService) createCheckoutSession(
	ctx context.Context,
	user UserProfile,
	existingCustomerID string,
	plan string,
	returnPath string,
) (dodoCreateCheckoutResponse, error) {
	productID := d.productIDForPlan(plan)
	if !d.checkoutEnabled() || productID == "" {
		return dodoCreateCheckoutResponse{}, errors.New("checkout is not configured")
	}

	customer := dodoCheckoutCustomerPayload{}
	if cid := strings.TrimSpace(existingCustomerID); cid != "" {
		customer.CustomerID = cid
	} else {
		customer.Email = user.Email
		customer.Name = user.DisplayName
	}

	payload := dodoCreateCheckoutPayload{
		ProductCart: []dodoProductCartItem{
			{ProductID: productID, Quantity: 1},
		},
		Customer:  customer,
		ReturnURL: d.buildCheckoutReturnURL(plan, returnPath),
		Metadata: map[string]string{
			"user_id":        user.ID,
			"workspace_slug": user.WorkspaceSlug,
			"plan":           plan,
		},
	}

	rawReq, err := json.Marshal(payload)
	if err != nil {
		return dodoCreateCheckoutResponse{}, fmt.Errorf("encode checkout request: %w", err)
	}

	endpoint := d.apiBaseURL + "/checkouts"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return dodoCreateCheckoutResponse{}, fmt.Errorf("build checkout request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+d.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return dodoCreateCheckoutResponse{}, fmt.Errorf("dodo checkout request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, dodoMaxAPIResponseBytes))
	if err != nil {
		return dodoCreateCheckoutResponse{}, fmt.Errorf("read dodo checkout response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return dodoCreateCheckoutResponse{}, fmt.Errorf("dodo checkout API returned HTTP %d", resp.StatusCode)
	}

	var parsed dodoCreateCheckoutResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return dodoCreateCheckoutResponse{}, fmt.Errorf("decode dodo checkout response: %w", err)
	}
	validatedURL, err := d.validateRedirectURL(parsed.CheckoutURL)
	if err != nil {
		return dodoCreateCheckoutResponse{}, fmt.Errorf("invalid checkout_url from provider: %w", err)
	}
	parsed.CheckoutURL = validatedURL
	parsed.SessionID = strings.TrimSpace(parsed.SessionID)
	return parsed, nil
}

func (d *dodoPaymentsService) createPortalSession(ctx context.Context, customerID string) (string, error) {
	if !d.checkoutEnabled() {
		return "", errors.New("checkout is not configured")
	}
	cid := strings.TrimSpace(customerID)
	if cid == "" {
		return "", errors.New("customer_id is required")
	}
	endpoint := fmt.Sprintf(
		"%s/customers/%s/customer-portal/session?return_url=%s",
		d.apiBaseURL,
		url.PathEscape(cid),
		url.QueryEscape(d.buildPortalReturnURL()),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("build portal request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+d.apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("dodo portal request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, dodoMaxAPIResponseBytes))
	if err != nil {
		return "", fmt.Errorf("read dodo portal response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("dodo portal API returned HTTP %d", resp.StatusCode)
	}

	var parsed dodoPortalSessionResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode dodo portal response: %w", err)
	}
	validatedURL, err := d.validateRedirectURL(parsed.Link)
	if err != nil {
		return "", fmt.Errorf("invalid portal link from provider: %w", err)
	}
	return validatedURL, nil
}

// Webhook payload structures and normalization

type dodoWebhookEnvelope struct {
	BusinessID string          `json:"business_id,omitempty"`
	Type       string          `json:"type"`
	Timestamp  string          `json:"timestamp,omitempty"`
	Data       dodoWebhookData `json:"data"`
}

type dodoWebhookCustomer struct {
	CustomerID string `json:"customer_id,omitempty"`
	Email      string `json:"email,omitempty"`
	Name       string `json:"name,omitempty"`
}

type dodoWebhookData struct {
	SubscriptionID        string                `json:"subscription_id,omitempty"`
	PaymentID             string                `json:"payment_id,omitempty"`
	ProductID             string                `json:"product_id,omitempty"`
	ProductCart           []dodoProductCartItem `json:"product_cart,omitempty"`
	CustomerID            string                `json:"customer_id,omitempty"`
	Customer              *dodoWebhookCustomer  `json:"customer,omitempty"`
	CustomerEmail         string                `json:"customer_email,omitempty"`
	Metadata              map[string]any        `json:"metadata,omitempty"`
	Status                string                `json:"status,omitempty"`
	TotalAmount           *int64                `json:"total_amount,omitempty"`
	RecurringPreTaxAmount *int64                `json:"recurring_pre_tax_amount,omitempty"`
	Currency              string                `json:"currency,omitempty"`
	NextBillingDate       string                `json:"next_billing_date,omitempty"`
	CreatedAt             string                `json:"created_at,omitempty"`
}

type normalizedDodoWebhookEvent struct {
	WebhookID          string
	EventType          string
	SubscriptionID     string
	PaymentID          string
	ProductID          string
	CustomerID         string
	CustomerEmail      string
	MetaUserID         string
	MetaPlan           string
	AuthoritativePlan  string
	ResolvedPlan       string
	AmountCents        int64
	HasAmount          bool
	NextBillingDate    *time.Time
	IssuedAt           time.Time
}

func metadataStringValue(m map[string]any, key string) string {
	if len(m) == 0 {
		return ""
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case fmt.Stringer:
		return strings.TrimSpace(v.String())
	default:
		return ""
	}
}

func parseFlexibleTimestamp(raw string) *time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, trimmed); err == nil {
			utc := ts.UTC()
			return &utc
		}
	}
	return nil
}

func (d *dodoPaymentsService) normalizeWebhookEvent(webhookID string, env dodoWebhookEnvelope, now time.Time) normalizedDodoWebhookEvent {
	data := env.Data

	productID := strings.TrimSpace(data.ProductID)
	if productID == "" {
		for _, item := range data.ProductCart {
			if pid := strings.TrimSpace(item.ProductID); pid != "" {
				productID = pid
				break
			}
		}
	}

	customerID := strings.TrimSpace(data.CustomerID)
	customerEmail := strings.TrimSpace(data.CustomerEmail)
	if data.Customer != nil {
		if customerID == "" {
			customerID = strings.TrimSpace(data.Customer.CustomerID)
		}
		if customerEmail == "" {
			customerEmail = strings.TrimSpace(data.Customer.Email)
		}
	}

	metaUserID := metadataStringValue(data.Metadata, "user_id")
	metaPlan := strings.ToLower(metadataStringValue(data.Metadata, "plan"))
	if metaPlan != "pro" && metaPlan != "team" {
		metaPlan = ""
	}

	authoritativePlan := d.planForProductID(productID)
	resolvedPlan := authoritativePlan
	if resolvedPlan == "" {
		resolvedPlan = metaPlan
	}

	var amountCents int64
	hasAmount := false
	if data.TotalAmount != nil {
		amountCents = *data.TotalAmount
		hasAmount = true
	} else if data.RecurringPreTaxAmount != nil {
		amountCents = *data.RecurringPreTaxAmount
		hasAmount = true
	}
	if amountCents < 0 {
		amountCents = 0
	}

	issuedAt := now.UTC()
	if ts := parseFlexibleTimestamp(data.CreatedAt); ts != nil {
		issuedAt = *ts
	} else if ts := parseFlexibleTimestamp(env.Timestamp); ts != nil {
		issuedAt = *ts
	}

	return normalizedDodoWebhookEvent{
		WebhookID:         strings.TrimSpace(webhookID),
		EventType:         strings.ToLower(strings.TrimSpace(env.Type)),
		SubscriptionID:    strings.TrimSpace(data.SubscriptionID),
		PaymentID:         strings.TrimSpace(data.PaymentID),
		ProductID:         productID,
		CustomerID:        customerID,
		CustomerEmail:     customerEmail,
		MetaUserID:        metaUserID,
		MetaPlan:          metaPlan,
		AuthoritativePlan: authoritativePlan,
		ResolvedPlan:      resolvedPlan,
		AmountCents:       amountCents,
		HasAmount:         hasAmount,
		NextBillingDate:   parseFlexibleTimestamp(data.NextBillingDate),
		IssuedAt:          issuedAt,
	}
}

func normalizeSubscriptionStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "active":
		return "active"
	case "past_due", "on_hold", "failed":
		return "past_due"
	case "cancelled", "canceled":
		return "cancelled"
	case "expired":
		return "expired"
	default:
		return "none"
	}
}

func cloneBillingInvoices(in []BillingInvoice) []BillingInvoice {
	if len(in) == 0 {
		return []BillingInvoice{}
	}
	out := make([]BillingInvoice, len(in))
	copy(out, in)
	return out
}

func containsString(slice []string, target string) bool {
	for _, item := range slice {
		if item == target {
			return true
		}
	}
	return false
}

func appendBoundedWebhookID(ids []string, webhookID string) []string {
	if webhookID == "" || containsString(ids, webhookID) {
		return ids
	}
	out := append(ids, webhookID)
	if len(out) > maxProcessedWebhookIDs {
		out = out[len(out)-maxProcessedWebhookIDs:]
	}
	return out
}

func normalizeBillingInvoices(invoices []BillingInvoice) []BillingInvoice {
	if len(invoices) == 0 {
		return []BillingInvoice{}
	}
	sorted := cloneBillingInvoices(invoices)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].IssuedAt.After(sorted[j].IssuedAt)
	})
	seen := make(map[string]struct{}, len(sorted))
	out := make([]BillingInvoice, 0, len(sorted))
	for _, inv := range sorted {
		if inv.ID == "" {
			continue
		}
		if _, dup := seen[inv.ID]; dup {
			continue
		}
		seen[inv.ID] = struct{}{}
		out = append(out, inv)
		if len(out) >= maxBillingInvoices {
			break
		}
	}
	return out
}

func upsertBillingInvoice(invoices []BillingInvoice, inv BillingInvoice) ([]BillingInvoice, bool) {
	if inv.ID == "" {
		return invoices, false
	}
	for _, existing := range invoices {
		if existing.ID == inv.ID {
			return invoices, false
		}
	}
	out := make([]BillingInvoice, 0, len(invoices)+1)
	out = append(out, inv)
	out = append(out, invoices...)
	if len(out) > maxBillingInvoices {
		out = out[:maxBillingInvoices]
	}
	return out, true
}

// Store operations for Dodo Payments billing state

func (s *userAccountStore) getDodoCustomerID(userID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return "", errUserNotFound
	}
	comp, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(comp.DodoCustomerID), nil
}

func (s *userAccountStore) resolveDodoWebhookUserLocked(ev normalizedDodoWebhookEvent) (*userAccountRecord, *userCompleteRecord, error) {
	// 1. Authoritative metadata.user_id match.
	if ev.MetaUserID != "" {
		if acct, ok := s.accountsByID[ev.MetaUserID]; ok {
			comp, err := s.ensureCompleteLocked(acct.ID)
			if err != nil {
				return nil, nil, err
			}
			return acct, comp, nil
		}
	}

	// 2. Match by persisted DodoSubscriptionID (priority) or DodoCustomerID across tenants.
	if ev.CustomerID != "" || ev.SubscriptionID != "" {
		var custAcct *userAccountRecord
		var custComp *userCompleteRecord
		for uid, acct := range s.accountsByID {
			comp, err := s.ensureCompleteLocked(uid)
			if err != nil {
				continue
			}
			if ev.SubscriptionID != "" && comp.DodoSubscriptionID != "" && comp.DodoSubscriptionID == ev.SubscriptionID {
				return acct, comp, nil
			}
			if custAcct == nil && ev.CustomerID != "" && comp.DodoCustomerID != "" && comp.DodoCustomerID == ev.CustomerID {
				custAcct = acct
				custComp = comp
			}
		}
		if custAcct != nil {
			return custAcct, custComp, nil
		}
	}

	// 3. Exact normalized email match fallback.
	if ev.CustomerEmail != "" {
		normEmail := strings.ToLower(strings.TrimSpace(ev.CustomerEmail))
		if uid, ok := s.emailToID[normEmail]; ok {
			if acct, exists := s.accountsByID[uid]; exists {
				comp, err := s.ensureCompleteLocked(acct.ID)
				if err != nil {
					return nil, nil, err
				}
				return acct, comp, nil
			}
		}
	}

	return nil, nil, nil
}

type dodoWebhookApplyResult struct {
	Matched          bool
	AlreadyProcessed bool
	UserID           string
	PlanChanged      bool
}

func (s *userAccountStore) applyDodoWebhookEvent(ev normalizedDodoWebhookEvent) (dodoWebhookApplyResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, comp, err := s.resolveDodoWebhookUserLocked(ev)
	if err != nil {
		return dodoWebhookApplyResult{}, err
	}
	if acct == nil || comp == nil {
		return dodoWebhookApplyResult{Matched: false}, nil
	}

	if ev.WebhookID != "" && containsString(comp.ProcessedWebhookIDs, ev.WebhookID) {
		return dodoWebhookApplyResult{
			Matched:          true,
			AlreadyProcessed: true,
			UserID:           acct.ID,
		}, nil
	}

	prevAcct := *acct
	prevComp := cloneUserCompleteRecord(comp)

	accountChanged := false
	if ev.CustomerID != "" {
		comp.DodoCustomerID = ev.CustomerID
	}

	switch ev.EventType {
	case "subscription.active", "subscription.renewed":
		if ev.SubscriptionID != "" {
			comp.DodoSubscriptionID = ev.SubscriptionID
		}
		if ev.ResolvedPlan == "pro" || ev.ResolvedPlan == "team" {
			if acct.Plan != ev.ResolvedPlan {
				acct.Plan = ev.ResolvedPlan
				accountChanged = true
			}
		}
		comp.SubscriptionStatus = "active"
		if ev.NextBillingDate != nil {
			comp.CurrentPeriodEnd = cloneTimePtr(ev.NextBillingDate)
		}

	case "subscription.on_hold", "subscription.failed":
		if ev.SubscriptionID != "" && comp.DodoSubscriptionID == "" {
			comp.DodoSubscriptionID = ev.SubscriptionID
		}
		// Ignore stale events from a superseded subscription while a newer one is active.
		if comp.DodoSubscriptionID == "" || ev.SubscriptionID == "" || comp.DodoSubscriptionID == ev.SubscriptionID || comp.SubscriptionStatus != "active" {
			comp.SubscriptionStatus = "past_due"
		}

	case "subscription.cancelled", "subscription.expired":
		targetStatus := "cancelled"
		if ev.EventType == "subscription.expired" {
			targetStatus = "expired"
		}
		// Protect against out-of-order cancellation of an older subscription when a newer one is active.
		staleSub := comp.DodoSubscriptionID != "" && ev.SubscriptionID != "" && comp.DodoSubscriptionID != ev.SubscriptionID && comp.SubscriptionStatus == "active"
		if !staleSub {
			if ev.SubscriptionID != "" && comp.DodoSubscriptionID == "" {
				comp.DodoSubscriptionID = ev.SubscriptionID
			}
			comp.SubscriptionStatus = targetStatus
			if acct.Plan != "free" {
				acct.Plan = "free"
				accountChanged = true
			}
		}

	case "payment.succeeded":
		if ev.SubscriptionID != "" && (comp.DodoSubscriptionID == "" || comp.SubscriptionStatus != "active") {
			comp.DodoSubscriptionID = ev.SubscriptionID
		}
		invoiceID := ev.PaymentID
		if invoiceID == "" {
			invoiceID = ev.WebhookID
		}
		amountUSD := math.Round(float64(ev.AmountCents)) / 100.0
		if !ev.HasAmount && (ev.AuthoritativePlan == "pro" || ev.AuthoritativePlan == "team") {
			amountUSD = float64(planSpecFor(ev.AuthoritativePlan).MonthlyPriceUSD)
		}
		inv := BillingInvoice{
			ID:        invoiceID,
			Period:    ev.IssuedAt.UTC().Format("2006-01"),
			AmountUSD: amountUSD,
			Status:    "paid",
			IssuedAt:  ev.IssuedAt.UTC(),
		}
		comp.Invoices, _ = upsertBillingInvoice(comp.Invoices, inv)

		// If product_id authoritatively matches a paid plan and user is still free, activate it.
		if (ev.AuthoritativePlan == "pro" || ev.AuthoritativePlan == "team") && acct.Plan == "free" {
			acct.Plan = ev.AuthoritativePlan
			accountChanged = true
			comp.SubscriptionStatus = "active"
		}
	default:
		// Verified unknown event type: record webhook ID for idempotency and acknowledge 200.
	}

	comp.ProcessedWebhookIDs = appendBoundedWebhookID(comp.ProcessedWebhookIDs, ev.WebhookID)

	if err := s.persistCompleteLocked(acct.ID, comp); err != nil {
		*acct = prevAcct
		s.complete[acct.ID] = prevComp
		return dodoWebhookApplyResult{}, err
	}
	if accountChanged {
		if err := s.persistAccountsLocked(); err != nil {
			*acct = prevAcct
			s.complete[acct.ID] = prevComp
			if rbErr := s.persistCompleteLocked(acct.ID, prevComp); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back complete.json after Dodo webhook accounts failure for %s: %v", acct.ID, rbErr)
			}
			return dodoWebhookApplyResult{}, err
		}
	}

	return dodoWebhookApplyResult{
		Matched:     true,
		UserID:      acct.ID,
		PlanChanged: accountChanged,
	}, nil
}

// HTTP handlers on userAccountService

func (svc *userAccountService) dodoCheckoutEnabled() bool {
	return svc != nil && svc.dodo != nil && svc.dodo.checkoutEnabled()
}

func (svc *userAccountService) dodoWebhookEnabled() bool {
	return svc != nil && svc.dodo != nil && svc.dodo.webhookEnabled()
}

func (svc *userAccountService) billingProviderMeta() billingProviderMeta {
	if svc == nil || svc.dodo == nil {
		return manualBillingProviderMeta()
	}
	return svc.dodo.providerMeta()
}

type billingCheckoutRequest struct {
	Plan       string `json:"plan"`
	ReturnPath string `json:"return_path,omitempty"`
}

func (svc *userAccountService) handleCreateBillingCheckout(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req billingCheckoutRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	plan := strings.ToLower(strings.TrimSpace(req.Plan))
	if plan != "pro" && plan != "team" {
		writeUserError(w, http.StatusBadRequest, "plan must be pro or team")
		return
	}
	if !svc.dodoCheckoutEnabled() || svc.dodo.productIDForPlan(plan) == "" {
		writeUserError(w, http.StatusServiceUnavailable, "checkout is not configured")
		return
	}

	existingCustomerID, err := svc.store.getDodoCustomerID(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load billing account")
		return
	}

	resp, err := svc.dodo.createCheckoutSession(r.Context(), user, existingCustomerID, plan, req.ReturnPath)
	if err != nil {
		log.Printf("veriforge platform: dodo checkout creation failed for user %s: %v", user.ID, err)
		writeUserError(w, http.StatusBadGateway, "failed to create checkout session")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":   resp.SessionID,
		"checkout_url": resp.CheckoutURL,
		"plan":         plan,
		"mode":         svc.dodo.env,
	})
}

func (svc *userAccountService) handleCreateBillingPortal(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	if !svc.dodoCheckoutEnabled() {
		writeUserError(w, http.StatusServiceUnavailable, "checkout is not configured")
		return
	}

	customerID, err := svc.store.getDodoCustomerID(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load billing account")
		return
	}
	if customerID == "" {
		writeUserError(w, http.StatusBadRequest, "no billing portal available until you subscribe to a paid plan")
		return
	}

	portalURL, err := svc.dodo.createPortalSession(r.Context(), customerID)
	if err != nil {
		log.Printf("veriforge platform: dodo portal creation failed for user %s: %v", user.ID, err)
		writeUserError(w, http.StatusBadGateway, "failed to create billing portal session")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"url": portalURL,
	})
}

func (svc *userAccountService) handleDodoWebhook(w http.ResponseWriter, r *http.Request) {
	if !svc.dodoWebhookEnabled() {
		writeUserError(w, http.StatusServiceUnavailable, "dodo webhook is not configured")
		return
	}

	rawBody, err := readWebhookBody(w, r, dodoMaxWebhookBodyBytes)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeUserError(w, http.StatusRequestEntityTooLarge, "webhook body exceeds maximum allowed size")
			return
		}
		writeUserError(w, http.StatusBadRequest, "unable to read webhook body")
		return
	}

	webhookID := strings.TrimSpace(r.Header.Get("webhook-id"))
	webhookTimestamp := strings.TrimSpace(r.Header.Get("webhook-timestamp"))
	webhookSignature := strings.TrimSpace(r.Header.Get("webhook-signature"))
	now := svc.now()
	if svc.dodo.now != nil {
		now = svc.dodo.now()
	}

	if err := verifyStandardWebhookSignature(svc.dodo.webhookSecretBytes, webhookID, webhookTimestamp, webhookSignature, rawBody, now); err != nil {
		writeUserError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}

	var env dodoWebhookEnvelope
	if err := json.Unmarshal(rawBody, &env); err != nil {
		writeUserError(w, http.StatusBadRequest, "invalid webhook JSON payload")
		return
	}

	normalized := svc.dodo.normalizeWebhookEvent(webhookID, env, now)
	res, err := svc.store.applyDodoWebhookEvent(normalized)
	if err != nil {
		log.Printf("veriforge platform: failed to persist Dodo webhook %s (%s): %v", webhookID, normalized.EventType, err)
		writeUserError(w, http.StatusInternalServerError, "failed to process webhook event")
		return
	}
	if res.Matched && res.PlanChanged && res.UserID != "" {
		svc.maybeNotifySpendAlert(res.UserID)
	}

	writeJSON(w, http.StatusOK, map[string]bool{"received": true})
}
