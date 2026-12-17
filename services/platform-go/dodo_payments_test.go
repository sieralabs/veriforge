package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func signDodoWebhookForTest(rawSecret, webhookID string, ts int64, body []byte) string {
	key, err := decodeStandardWebhookSecret(rawSecret)
	if err != nil {
		panic(err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(webhookID))
	mac.Write([]byte("."))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func doDodoWebhookRequest(t *testing.T, handler http.Handler, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/webhooks/dodo", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestDodoStandardWebhookSignatureVerification(t *testing.T) {
	rawKey := []byte("0123456789abcdef0123456789abcdef")
	paddedSecret := "whsec_" + base64.StdEncoding.EncodeToString(rawKey)
	unpaddedSecret := "whsec_" + base64.RawStdEncoding.EncodeToString(rawKey)

	decodedPadded, err := decodeStandardWebhookSecret(paddedSecret)
	if err != nil || !bytes.Equal(decodedPadded, rawKey) {
		t.Fatalf("decode padded secret failed: err=%v len=%d", err, len(decodedPadded))
	}
	decodedUnpadded, err := decodeStandardWebhookSecret(unpaddedSecret)
	if err != nil || !bytes.Equal(decodedUnpadded, rawKey) {
		t.Fatalf("decode unpadded secret failed: err=%v len=%d", err, len(decodedUnpadded))
	}
	if _, err := decodeStandardWebhookSecret("whsec_!!!not-base64!!!"); err == nil {
		t.Fatal("expected error for malformed base64 secret")
	}

	now := time.Date(2026, 12, 17, 18, 30, 0, 0, time.UTC)
	body := []byte(`{"type":"subscription.active","data":{"subscription_id":"sub_1"}}`)
	validSig := signDodoWebhookForTest(paddedSecret, "msg_1", now.Unix(), body)

	// Valid single signature.
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_1", strconv.FormatInt(now.Unix(), 10), validSig, body, now); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}

	// Multiple rotated signatures (bad first, valid second, unknown version third).
	rotated := "v1,aW52YWxpZHNpZ25hdHVyZQ== " + validSig + " v2,ignored"
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_1", strconv.FormatInt(now.Unix(), 10), rotated, body, now); err != nil {
		t.Fatalf("rotated signature list rejected: %v", err)
	}

	// Bad signature.
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_1", strconv.FormatInt(now.Unix(), 10), "v1,aW52YWxpZA==", body, now); err == nil {
		t.Fatal("expected bad signature to be rejected")
	}

	// Tampered body.
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_1", strconv.FormatInt(now.Unix(), 10), validSig, []byte(`{"tampered":true}`), now); err == nil {
		t.Fatal("expected tampered body to be rejected")
	}

	// Expired timestamp (>5m old).
	oldTS := now.Add(-5*time.Minute - 1*time.Second).Unix()
	oldSig := signDodoWebhookForTest(paddedSecret, "msg_old", oldTS, body)
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_old", strconv.FormatInt(oldTS, 10), oldSig, body, now); err == nil {
		t.Fatal("expected expired timestamp to be rejected")
	}

	// Future timestamp (>5m ahead).
	futureTS := now.Add(5*time.Minute + 1*time.Second).Unix()
	futureSig := signDodoWebhookForTest(paddedSecret, "msg_future", futureTS, body)
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_future", strconv.FormatInt(futureTS, 10), futureSig, body, now); err == nil {
		t.Fatal("expected far-future timestamp to be rejected")
	}

	// Missing headers.
	if err := verifyStandardWebhookSignature(decodedPadded, "", strconv.FormatInt(now.Unix(), 10), validSig, body, now); err == nil {
		t.Fatal("expected empty webhook-id to be rejected")
	}
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_1", "", validSig, body, now); err == nil {
		t.Fatal("expected empty webhook-timestamp to be rejected")
	}
	if err := verifyStandardWebhookSignature(decodedPadded, "msg_1", strconv.FormatInt(now.Unix(), 10), "", body, now); err == nil {
		t.Fatal("expected empty webhook-signature to be rejected")
	}
}

func TestDodoCheckoutEndpoint(t *testing.T) {
	dir := t.TempDir()
	mux, svc := newTestUserAccountMux(t, dir)
	user, cookie := signupTestUser(t, mux, "checkout@example.com")

	// 1. Unconfigured checkout returns 503.
	unconfRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/checkout", map[string]any{
		"plan": "pro",
	}, cookie, nil)
	if unconfRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured checkout status = %d, want 503 (body=%s)", unconfRec.Code, unconfRec.Body.String())
	}
	assertNoStoreHeader(t, unconfRec)

	// 2. Mock Dodo Payments API server.
	var mockMu sync.Mutex
	var lastAuth string
	var lastReq dodoCreateCheckoutPayload
	var mockCheckoutURL atomic.Value
	mockCheckoutURL.Store("https://test.checkout.dodopayments.com/session/cks_pro_1")

	dodoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/checkouts" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var decoded dodoCreateCheckoutPayload
		if err := json.NewDecoder(r.Body).Decode(&decoded); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mockMu.Lock()
		lastAuth = r.Header.Get("Authorization")
		lastReq = decoded
		mockMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{
			"session_id":   "cks_session_123",
			"checkout_url": mockCheckoutURL.Load().(string),
		})
	}))
	getLastCheckout := func() (string, dodoCreateCheckoutPayload) {
		mockMu.Lock()
		defer mockMu.Unlock()
		return lastAuth, lastReq
	}
	defer dodoServer.Close()

	svc.dodo = newDodoPaymentsService(dodoPaymentsConfig{
		Env:           "test",
		APIBaseURL:    dodoServer.URL,
		APIKey:        "dodo_test_secret_key",
		ProductProID:  "pdt_pro_001",
		ProductTeamID: "pdt_team_001",
		PublicBaseURL: "https://veriforge.sieralabs.com",
	})

	// 3. CSRF enforcement: cross-site blocked with 403.
	csrfRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/checkout", map[string]any{
		"plan": "pro",
	}, cookie, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site checkout status = %d, want 403", csrfRec.Code)
	}

	// 4. Unknown fields rejected (DisallowUnknownFields).
	unknownRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/checkout", map[string]any{
		"plan":    "pro",
		"ignored": true,
	}, cookie, nil)
	if unknownRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field checkout status = %d, want 400", unknownRec.Code)
	}

	// 5. Invalid plan rejected.
	badPlanRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/checkout", map[string]any{
		"plan": "free",
	}, cookie, nil)
	if badPlanRec.Code != http.StatusBadRequest {
		t.Fatalf("free plan checkout status = %d, want 400", badPlanRec.Code)
	}

	// 6. Pro checkout with external return_path injection attempt -> ignored, safe return_url used.
	proRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/checkout", map[string]any{
		"plan":        "pro",
		"return_path": "https://evil.example/steal?token=1",
	}, cookie, nil)
	if proRec.Code != http.StatusOK {
		t.Fatalf("pro checkout status = %d, want 200 (body=%s)", proRec.Code, proRec.Body.String())
	}
	assertNoStoreHeader(t, proRec)
	gotAuth, gotReq := getLastCheckout()
	if gotAuth != "Bearer dodo_test_secret_key" {
		t.Fatalf("unexpected Authorization header: %q", gotAuth)
	}
	if len(gotReq.ProductCart) != 1 || gotReq.ProductCart[0].ProductID != "pdt_pro_001" || gotReq.ProductCart[0].Quantity != 1 {
		t.Fatalf("unexpected product_cart: %+v", gotReq.ProductCart)
	}
	if gotReq.Customer.Email != user.Email || gotReq.Customer.Name != user.DisplayName || gotReq.Customer.CustomerID != "" {
		t.Fatalf("unexpected new customer payload: %+v", gotReq.Customer)
	}
	wantReturn := "https://veriforge.sieralabs.com/settings/billing?checkout=success&plan=pro"
	if gotReq.ReturnURL != wantReturn {
		t.Fatalf("return_url = %q, want %q", gotReq.ReturnURL, wantReturn)
	}
	if gotReq.Metadata["user_id"] != user.ID || gotReq.Metadata["workspace_slug"] != user.WorkspaceSlug || gotReq.Metadata["plan"] != "pro" {
		t.Fatalf("unexpected metadata: %+v", gotReq.Metadata)
	}

	var checkoutResp struct {
		SessionID   string `json:"session_id"`
		CheckoutURL string `json:"checkout_url"`
		Plan        string `json:"plan"`
		Mode        string `json:"mode"`
	}
	if err := json.Unmarshal(proRec.Body.Bytes(), &checkoutResp); err != nil {
		t.Fatalf("decode checkout response: %v", err)
	}
	if checkoutResp.SessionID != "cks_session_123" ||
		checkoutResp.CheckoutURL != "https://test.checkout.dodopayments.com/session/cks_pro_1" ||
		checkoutResp.Plan != "pro" || checkoutResp.Mode != "test" {
		t.Fatalf("unexpected checkout response: %+v", checkoutResp)
	}

	// 7. Team checkout reuses existing DodoCustomerID instead of sending email/name.
	svc.store.mu.Lock()
	comp, err := svc.store.ensureCompleteLocked(user.ID)
	if err != nil {
		svc.store.mu.Unlock()
		t.Fatalf("ensureCompleteLocked: %v", err)
	}
	comp.DodoCustomerID = "cus_existing_999"
	if err := svc.store.persistCompleteLocked(user.ID, comp); err != nil {
		svc.store.mu.Unlock()
		t.Fatalf("persistCompleteLocked: %v", err)
	}
	svc.store.mu.Unlock()

	teamRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/checkout", map[string]any{
		"plan":        "team",
		"return_path": "//evil.example/redirect",
	}, cookie, nil)
	if teamRec.Code != http.StatusOK {
		t.Fatalf("team checkout status = %d, want 200 (body=%s)", teamRec.Code, teamRec.Body.String())
	}
	_, gotTeamReq := getLastCheckout()
	if len(gotTeamReq.ProductCart) != 1 || gotTeamReq.ProductCart[0].ProductID != "pdt_team_001" {
		t.Fatalf("expected team product_id, got %+v", gotTeamReq.ProductCart)
	}
	if gotTeamReq.Customer.CustomerID != "cus_existing_999" || gotTeamReq.Customer.Email != "" || gotTeamReq.Customer.Name != "" {
		t.Fatalf("expected customer_id reuse without email/name, got %+v", gotTeamReq.Customer)
	}
	wantTeamReturn := "https://veriforge.sieralabs.com/settings/billing?checkout=success&plan=team"
	if gotTeamReq.ReturnURL != wantTeamReturn {
		t.Fatalf("team return_url = %q, want %q", gotTeamReq.ReturnURL, wantTeamReturn)
	}

	// 8. Upstream returning external / non-Dodo checkout_url MUST be rejected with 502.
	for _, badURL := range []string{
		"https://evil.example/phish",
		"https://dodopayments.com.evil.example/checkout",
		"http://checkout.dodopayments.com/insecure",
		"javascript:alert(1)",
	} {
		mockCheckoutURL.Store(badURL)
		badRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/checkout", map[string]any{
			"plan": "pro",
		}, cookie, nil)
		if badRec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 for bad checkout_url %q, got %d (body=%s)", badURL, badRec.Code, badRec.Body.String())
		}
	}
}

func TestDodoPortalEndpoint(t *testing.T) {
	dir := t.TempDir()
	mux, svc := newTestUserAccountMux(t, dir)
	user, cookie := signupTestUser(t, mux, "portal@example.com")

	// 1. Unconfigured returns 503.
	unconfRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/portal", nil, cookie, nil)
	if unconfRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured portal status = %d, want 503", unconfRec.Code)
	}

	var portalMu sync.Mutex
	var gotPath, gotReturnURL, gotAuth string
	var portalLink atomic.Value
	portalLink.Store("https://customer.dodopayments.com/portal/sess_abc")

	dodoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		portalMu.Lock()
		gotPath = r.URL.Path
		gotReturnURL = r.URL.Query().Get("return_url")
		gotAuth = r.Header.Get("Authorization")
		portalMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{
			"link": portalLink.Load().(string),
		})
	}))
	defer dodoServer.Close()

	svc.dodo = newDodoPaymentsService(dodoPaymentsConfig{
		Env:           "live",
		APIBaseURL:    dodoServer.URL,
		APIKey:        "dodo_live_key",
		ProductProID:  "pdt_pro_live",
		PublicBaseURL: "https://veriforge.sieralabs.com",
	})

	// 2. Missing DodoCustomerID -> 400.
	noCustRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/portal", nil, cookie, nil)
	if noCustRec.Code != http.StatusBadRequest {
		t.Fatalf("portal without customer status = %d, want 400 (body=%s)", noCustRec.Code, noCustRec.Body.String())
	}
	if !strings.Contains(noCustRec.Body.String(), "no billing portal available until you subscribe to a paid plan") {
		t.Fatalf("unexpected error body: %s", noCustRec.Body.String())
	}

	// 3. Persist DodoCustomerID and request portal link -> 200.
	svc.store.mu.Lock()
	comp, err := svc.store.ensureCompleteLocked(user.ID)
	if err != nil {
		svc.store.mu.Unlock()
		t.Fatalf("ensureCompleteLocked: %v", err)
	}
	comp.DodoCustomerID = "cus_portal_777"
	if err := svc.store.persistCompleteLocked(user.ID, comp); err != nil {
		svc.store.mu.Unlock()
		t.Fatalf("persistCompleteLocked: %v", err)
	}
	svc.store.mu.Unlock()

	okRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/portal", nil, cookie, nil)
	if okRec.Code != http.StatusOK {
		t.Fatalf("portal status = %d, want 200 (body=%s)", okRec.Code, okRec.Body.String())
	}
	assertNoStoreHeader(t, okRec)
	portalMu.Lock()
	pPath, pReturn, pAuth := gotPath, gotReturnURL, gotAuth
	portalMu.Unlock()
	if pPath != "/customers/cus_portal_777/customer-portal/session" {
		t.Fatalf("portal upstream path = %q", pPath)
	}
	if pReturn != "https://veriforge.sieralabs.com/settings/billing" {
		t.Fatalf("portal return_url = %q", pReturn)
	}
	if pAuth != "Bearer dodo_live_key" {
		t.Fatalf("portal auth = %q", pAuth)
	}
	var resp struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode portal response: %v", err)
	}
	if resp.URL != "https://customer.dodopayments.com/portal/sess_abc" {
		t.Fatalf("portal url = %q", resp.URL)
	}

	// 4. Reject non-Dodo portal URL.
	portalLink.Store("https://attacker.example/portal")
	badRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/billing/portal", nil, cookie, nil)
	if badRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for invalid portal link, got %d", badRec.Code)
	}
}

func TestDodoWebhookFullLifecycleAndPersistence(t *testing.T) {
	dir := t.TempDir()
	mux, svc := newTestUserAccountMux(t, dir)
	user, cookie := signupTestUser(t, mux, "lifecycle@example.com")

	// 1. Unconfigured webhook -> 503.
	unconf := doDodoWebhookRequest(t, mux, []byte(`{"type":"subscription.active"}`), nil)
	if unconf.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured webhook status = %d, want 503", unconf.Code)
	}

	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("super-secret-dodo-webhook-key-32"))
	fixedNow := time.Date(2026, 12, 17, 19, 0, 0, 0, time.UTC)
	configureDodo := func(s *userAccountService) {
		s.now = func() time.Time { return fixedNow }
		s.dodo = newDodoPaymentsService(dodoPaymentsConfig{
			Env:           "test",
			APIKey:        "dodo_key_test",
			WebhookSecret: secret,
			ProductProID:  "pdt_pro_lc",
			ProductTeamID: "pdt_team_lc",
			PublicBaseURL: "https://veriforge.sieralabs.com",
		})
	}
	configureDodo(svc)

	sendSigned := func(h http.Handler, webhookID string, payload any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal webhook payload: %v", err)
		}
		sig := signDodoWebhookForTest(secret, webhookID, fixedNow.Unix(), raw)
		return doDodoWebhookRequest(t, h, raw, map[string]string{
			"webhook-id":        webhookID,
			"webhook-timestamp": strconv.FormatInt(fixedNow.Unix(), 10),
			"webhook-signature": sig,
		})
	}

	// 2. Bad signature -> 401.
	badSig := doDodoWebhookRequest(t, mux, []byte(`{"type":"subscription.active"}`), map[string]string{
		"webhook-id":        "msg_bad",
		"webhook-timestamp": strconv.FormatInt(fixedNow.Unix(), 10),
		"webhook-signature": "v1,bm90dmFsaWQ=",
	})
	if badSig.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status = %d, want 401", badSig.Code)
	}

	// 3. subscription.active -> upgrades user to Pro, raises API key limit from 3 to 15.
	nextBilling := fixedNow.Add(30 * 24 * time.Hour).Format(time.RFC3339)
	activeRec := sendSigned(mux, "msg_sub_active_1", map[string]any{
		"type":      "subscription.active",
		"timestamp": fixedNow.Format(time.RFC3339),
		"data": map[string]any{
			"subscription_id":   "sub_lc_001",
			"product_id":        "pdt_pro_lc",
			"next_billing_date": nextBilling,
			"customer": map[string]any{
				"customer_id": "cus_lc_001",
				"email":       user.Email,
			},
			"metadata": map[string]any{
				"user_id": user.ID,
				"plan":    "pro",
			},
		},
	})
	if activeRec.Code != http.StatusOK {
		t.Fatalf("subscription.active status = %d, want 200 (body=%s)", activeRec.Code, activeRec.Body.String())
	}

	// Verify GET /v1/me/billing reflects Pro + active + portal_enabled.
	getRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/billing status = %d", getRec.Code)
	}
	var billing BillingPayload
	if err := json.Unmarshal(getRec.Body.Bytes(), &billing); err != nil {
		t.Fatalf("decode billing: %v", err)
	}
	if billing.Plan != "pro" || billing.PlanLabel != "Pro" || billing.MonthlyPriceUSD != 15 ||
		billing.Provider != "dodo" || !billing.CheckoutEnabled || billing.CheckoutMode != "test" ||
		!billing.PortalEnabled || billing.SubscriptionStatus != "active" || billing.CurrentPeriodEnd == nil ||
		billing.Usage.APIKeysLimit != 15 {
		t.Fatalf("unexpected billing after subscription.active: %+v", billing)
	}

	// Prove API key limit actually raised above Free (3) by creating 4 API keys!
	for i := 1; i <= 4; i++ {
		keyRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
			"name":   fmt.Sprintf("Pro Key %d", i),
			"scopes": []string{"review"},
		}, cookie, nil)
		if keyRec.Code != http.StatusCreated {
			t.Fatalf("create API key #%d on pro plan status = %d, want 201 (body=%s)", i, keyRec.Code, keyRec.Body.String())
		}
	}

	// 4. payment.succeeded -> records paid invoice ($15.00), dedups on webhook-id and payment_id.
	payPayload := map[string]any{
		"type":      "payment.succeeded",
		"timestamp": fixedNow.Format(time.RFC3339),
		"data": map[string]any{
			"payment_id":      "pay_lc_001",
			"subscription_id": "sub_lc_001",
			"product_id":      "pdt_pro_lc",
			"customer_id":     "cus_lc_001",
			"total_amount":    1500,
			"currency":        "USD",
		},
	}
	payRec1 := sendSigned(mux, "msg_pay_1", payPayload)
	if payRec1.Code != http.StatusOK {
		t.Fatalf("payment.succeeded #1 status = %d", payRec1.Code)
	}
	// Exact duplicate webhook-id -> idempotent 200, no duplicate invoice.
	payRecDupID := sendSigned(mux, "msg_pay_1", payPayload)
	if payRecDupID.Code != http.StatusOK {
		t.Fatalf("payment.succeeded duplicate webhook-id status = %d", payRecDupID.Code)
	}
	// New webhook-id with same payment_id -> idempotent 200, still no duplicate invoice.
	payRecDupPay := sendSigned(mux, "msg_pay_1_retry", payPayload)
	if payRecDupPay.Code != http.StatusOK {
		t.Fatalf("payment.succeeded duplicate payment_id status = %d", payRecDupPay.Code)
	}

	// Reload store from disk (tests WAL + atomic snapshot persistence!) and verify invoice & state survived.
	reloadedMux, reloadedSvc := newTestUserAccountMux(t, dir)
	configureDodo(reloadedSvc)

	getReloaded := doJSONRequest(t, reloadedMux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	if getReloaded.Code != http.StatusOK {
		t.Fatalf("reloaded GET /v1/me/billing status = %d", getReloaded.Code)
	}
	var reloadedBilling BillingPayload
	if err := json.Unmarshal(getReloaded.Body.Bytes(), &reloadedBilling); err != nil {
		t.Fatalf("decode reloaded billing: %v", err)
	}
	if len(reloadedBilling.Invoices) != 1 ||
		reloadedBilling.Invoices[0].ID != "pay_lc_001" ||
		reloadedBilling.Invoices[0].AmountUSD != 15 ||
		reloadedBilling.Invoices[0].Status != "paid" {
		t.Fatalf("unexpected persisted invoices: %+v", reloadedBilling.Invoices)
	}

	// 5. subscription.on_hold (matched ONLY by subscription_id after restart!) -> past_due.
	holdRec := sendSigned(reloadedMux, "msg_hold_1", map[string]any{
		"type": "subscription.on_hold",
		"data": map[string]any{
			"subscription_id": "sub_lc_001",
		},
	})
	if holdRec.Code != http.StatusOK {
		t.Fatalf("subscription.on_hold status = %d", holdRec.Code)
	}
	getHold := doJSONRequest(t, reloadedMux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	var holdBilling BillingPayload
	if err := json.Unmarshal(getHold.Body.Bytes(), &holdBilling); err != nil {
		t.Fatalf("decode hold billing: %v", err)
	}
	if holdBilling.SubscriptionStatus != "past_due" || !holdBilling.PortalEnabled || holdBilling.Plan != "pro" {
		t.Fatalf("expected past_due preserving portal and plan, got: %+v", holdBilling)
	}

	// 6. subscription.cancelled -> downgrades to free, status cancelled, portal still enabled.
	cancelRec := sendSigned(reloadedMux, "msg_cancel_1", map[string]any{
		"type": "subscription.cancelled",
		"data": map[string]any{
			"subscription_id": "sub_lc_001",
		},
	})
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("subscription.cancelled status = %d", cancelRec.Code)
	}
	getCancel := doJSONRequest(t, reloadedMux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	var cancelBilling BillingPayload
	if err := json.Unmarshal(getCancel.Body.Bytes(), &cancelBilling); err != nil {
		t.Fatalf("decode cancel billing: %v", err)
	}
	if cancelBilling.Plan != "free" || cancelBilling.SubscriptionStatus != "cancelled" || !cancelBilling.PortalEnabled {
		t.Fatalf("expected free/cancelled/portal_enabled, got: %+v", cancelBilling)
	}

	// 7. payment.succeeded with Team product_id on free user (matched by customer.email fallback!) activates Team plan!
	teamPayRec := sendSigned(reloadedMux, "msg_team_pay_1", map[string]any{
		"type":      "payment.succeeded",
		"timestamp": fixedNow.Add(time.Hour).Format(time.RFC3339),
		"data": map[string]any{
			"payment_id": "pay_team_001",
			"product_cart": []map[string]any{
				{"product_id": "pdt_team_lc", "quantity": 1},
			},
			"customer": map[string]any{
				"email": user.Email,
			},
			"total_amount": 4900,
			"currency":     "USD",
		},
	})
	if teamPayRec.Code != http.StatusOK {
		t.Fatalf("team payment.succeeded status = %d", teamPayRec.Code)
	}
	getTeam := doJSONRequest(t, reloadedMux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	var teamBilling BillingPayload
	if err := json.Unmarshal(getTeam.Body.Bytes(), &teamBilling); err != nil {
		t.Fatalf("decode team billing: %v", err)
	}
	if teamBilling.Plan != "team" || teamBilling.SubscriptionStatus != "active" || len(teamBilling.Invoices) != 2 || teamBilling.Invoices[0].AmountUSD != 49 {
		t.Fatalf("expected team activation + 2 invoices, got: %+v", teamBilling)
	}

	// 8. Unknown event type and unmatched user still return 200 {"received": true}.
	unkRec := sendSigned(reloadedMux, "msg_unknown_1", map[string]any{
		"type": "refund.succeeded",
		"data": map[string]any{"customer_id": "cus_does_not_exist"},
	})
	if unkRec.Code != http.StatusOK || !strings.Contains(unkRec.Body.String(), `"received":true`) {
		t.Fatalf("unknown/unmatched webhook status=%d body=%s", unkRec.Code, unkRec.Body.String())
	}
}

func TestDodoPatchBillingSecurityGuard(t *testing.T) {
	dir := t.TempDir()
	mux, svc := newTestUserAccountMux(t, dir)

	// Enable Dodo checkout.
	svc.dodo = newDodoPaymentsService(dodoPaymentsConfig{
		Env:           "test",
		APIKey:        "dodo_key_guard",
		ProductProID:  "pdt_pro_guard",
		ProductTeamID: "pdt_team_guard",
	})

	// Signup attempting to claim "pro" while checkout is enabled must start on "free".
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "guard@example.com",
		"password": "correct-horse-battery",
		"plan":     "pro",
	}, nil, nil)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status = %d, want 201", signupRec.Code)
	}
	var signupResp struct {
		User UserProfile `json:"user"`
	}
	if err := json.Unmarshal(signupRec.Body.Bytes(), &signupResp); err != nil {
		t.Fatalf("decode signup: %v", err)
	}
	if signupResp.User.Plan != "free" {
		t.Fatalf("expected signup plan coerced to free when checkout enabled, got %q", signupResp.User.Plan)
	}
	cookie := findSessionCookie(t, signupRec)

	// Raw PATCH /v1/me/billing attempting upgrade to "pro" or "team" -> 402.
	for _, targetPlan := range []string{"pro", "team"} {
		rec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
			"plan": targetPlan,
		}, cookie, nil)
		if rec.Code != http.StatusPaymentRequired {
			t.Fatalf("PATCH /v1/me/billing plan=%s status = %d, want 402 (body=%s)", targetPlan, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "paid plan upgrades require checkout") {
			t.Fatalf("unexpected 402 body: %s", rec.Body.String())
		}
	}

	// Raw PATCH /v1/me/preferences attempting upgrade to "pro" -> 402.
	prefRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/preferences", map[string]any{
		"plan": "pro",
	}, cookie, nil)
	if prefRec.Code != http.StatusPaymentRequired {
		t.Fatalf("PATCH /v1/me/preferences plan=pro status = %d, want 402 (body=%s)", prefRec.Code, prefRec.Body.String())
	}

	// Updating spend_alert via PATCH /v1/me/billing STILL works 200!
	alertRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"spend_alert": map[string]any{
			"enabled":         true,
			"monthly_cap_usd": 75,
			"alert_at_80_pct": true,
			"alert_email":     "ops@example.com",
		},
	}, cookie, nil)
	if alertRec.Code != http.StatusOK {
		t.Fatalf("PATCH spend_alert status = %d, want 200 (body=%s)", alertRec.Code, alertRec.Body.String())
	}
	var updated BillingPayload
	if err := json.Unmarshal(alertRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated billing: %v", err)
	}
	if updated.Plan != "free" || !updated.SpendAlert.Enabled || updated.SpendAlert.MonthlyCapUSD != 75 ||
		updated.Provider != "dodo" || !updated.CheckoutEnabled || updated.CheckoutMode != "test" || updated.PortalEnabled {
		t.Fatalf("unexpected spend_alert billing payload: %+v", updated)
	}

	// Downgrade to "free" via PATCH remains allowed -> 200.
	downRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"plan": "free",
	}, cookie, nil)
	if downRec.Code != http.StatusOK {
		t.Fatalf("PATCH plan=free status = %d, want 200", downRec.Code)
	}
}
