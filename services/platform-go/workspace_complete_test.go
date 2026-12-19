package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func TestWorkspaceCompleteAuthCSRFContentTypeAndBodyGuards(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)

	// 1. All 16 endpoints MUST reject unauthenticated requests with 401 + Cache-Control: no-store.
	unauthCases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/me/api-keys", nil},
		{http.MethodPost, "/v1/me/api-keys", map[string]any{"name": "CI Key"}},
		{http.MethodDelete, "/v1/me/api-keys/key_001122334455", nil},
		{http.MethodGet, "/v1/me/billing", nil},
		{http.MethodPatch, "/v1/me/billing", map[string]any{"plan": "pro"}},
		{http.MethodGet, "/v1/me/scopes", nil},
		{http.MethodPost, "/v1/me/scopes", map[string]any{"name": "Core"}},
		{http.MethodPatch, "/v1/me/scopes/scp_001122334455", map[string]any{"enabled": false}},
		{http.MethodDelete, "/v1/me/scopes/scp_001122334455", nil},
		{http.MethodGet, "/v1/me/security/surface", nil},
		{http.MethodPost, "/v1/me/security/surface", map[string]any{"lane": "entry_points", "title": "API", "repository": "acme/api", "path": "api/v1"}},
		{http.MethodDelete, "/v1/me/security/surface/srf_001122334455", nil},
		{http.MethodGet, "/v1/me/security/supply-chain", nil},
		{http.MethodPost, "/v1/me/security/supply-chain", map[string]any{"ecosystem": "npm", "package_name": "lodash", "version": "4.17.21", "repository": "acme/web"}},
		{http.MethodDelete, "/v1/me/security/supply-chain/pkg_001122334455", nil},
		{http.MethodGet, "/v1/me/security/export?format=sarif", nil},
	}
	for _, tc := range unauthCases {
		rec := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s status = %d, want 401 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		assertNoStoreHeader(t, rec)
	}

	_, cookie := signupTestUser(t, mux, "complete-guards@example.com")

	// 2. CSRF checks (cross-origin Origin & Sec-Fetch-Site: cross-site) -> 403 on all mutating endpoints.
	csrfCases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/me/api-keys", map[string]any{"name": "CI Key"}},
		{http.MethodDelete, "/v1/me/api-keys/key_001122334455", nil},
		{http.MethodPatch, "/v1/me/billing", map[string]any{"plan": "pro"}},
		{http.MethodPost, "/v1/me/scopes", map[string]any{"name": "Core"}},
		{http.MethodPatch, "/v1/me/scopes/scp_001122334455", map[string]any{"enabled": false}},
		{http.MethodDelete, "/v1/me/scopes/scp_001122334455", nil},
		{http.MethodPost, "/v1/me/security/surface", map[string]any{"lane": "entry_points", "title": "API", "repository": "acme/api", "path": "api/v1"}},
		{http.MethodDelete, "/v1/me/security/surface/srf_001122334455", nil},
		{http.MethodPost, "/v1/me/security/supply-chain", map[string]any{"ecosystem": "npm", "package_name": "lodash", "version": "4.17.21", "repository": "acme/web"}},
		{http.MethodDelete, "/v1/me/security/supply-chain/pkg_001122334455", nil},
	}
	for _, tc := range csrfCases {
		recOrigin := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, cookie, map[string]string{
			"Origin": "https://evil.example",
		})
		if recOrigin.Code != http.StatusForbidden {
			t.Fatalf("cross-origin %s %s status = %d, want 403", tc.method, tc.path, recOrigin.Code)
		}
		assertNoStoreHeader(t, recOrigin)

		recSite := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, cookie, map[string]string{
			"Sec-Fetch-Site": "cross-site",
		})
		if recSite.Code != http.StatusForbidden {
			t.Fatalf("cross-site %s %s status = %d, want 403", tc.method, tc.path, recSite.Code)
		}
	}

	// 3. Wrong Content-Type -> 415.
	reqCT := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/me/api-keys", strings.NewReader(`{"name":"CI"}`))
	reqCT.Header.Set("Content-Type", "text/plain")
	reqCT.AddCookie(cookie)
	recCT := httptest.NewRecorder()
	mux.ServeHTTP(recCT, reqCT)
	if recCT.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong content-type status = %d, want 415", recCT.Code)
	}

	// 4. Unknown fields (including client-supplied user_id) -> 400.
	unknownRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name":    "CI Key",
		"user_id": "usr_0123456789abcdef",
	}, cookie, nil)
	if unknownRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400 (body=%s)", unknownRec.Code, unknownRec.Body.String())
	}

	// 5. Trailing JSON token -> 400.
	reqTrailing := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/me/scopes", strings.NewReader(`{"name":"A"}{"name":"B"}`))
	reqTrailing.Header.Set("Content-Type", "application/json")
	reqTrailing.AddCookie(cookie)
	recTrailing := httptest.NewRecorder()
	mux.ServeHTTP(recTrailing, reqTrailing)
	if recTrailing.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON status = %d, want 400", recTrailing.Code)
	}

	// 6. Body > 64 KiB -> 413.
	oversized := `{"name":"big","custom_instructions":"` + strings.Repeat("a", 70*1024) + `"}`
	reqBig := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/me/scopes", strings.NewReader(oversized))
	reqBig.Header.Set("Content-Type", "application/json")
	reqBig.AddCookie(cookie)
	recBig := httptest.NewRecorder()
	mux.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", recBig.Code)
	}

	// 7. Invalid path IDs (>64 chars) -> 400.
	longID := strings.Repeat("a", 65)
	for _, p := range []string{
		"/v1/me/api-keys/" + longID,
		"/v1/me/scopes/" + longID,
		"/v1/me/security/surface/" + longID,
		"/v1/me/security/supply-chain/" + longID,
	} {
		rec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local"+p, nil, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid id DELETE %s status = %d, want 400", p, rec.Code)
		}
	}
}

func TestWorkspaceCompleteAPIKeysLifecycleAndSecretHardening(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)
	user, cookie := signupTestUser(t, mux, "apikeys@example.com")

	// Empty list must serialize as [] not null.
	listRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/api-keys", nil, cookie, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/api-keys status = %d, want 200", listRec.Code)
	}
	assertNoStoreHeader(t, listRec)
	if !strings.Contains(listRec.Body.String(), `"keys":[]`) {
		t.Fatalf("expected non-null empty keys array, got: %s", listRec.Body.String())
	}

	// Create key with default scopes.
	createRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name": "GitHub Actions CI",
	}, cookie, nil)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/me/api-keys status = %d, want 201 (body=%s)", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Key    ApiKeySummary `json:"key"`
		Secret string        `json:"secret"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create api key response: %v", err)
	}
	if !regexp.MustCompile(`^key_[0-9a-f]{12}$`).MatchString(created.Key.ID) {
		t.Fatalf("unexpected key id format: %q", created.Key.ID)
	}
	if !regexp.MustCompile(`^vf_live_[0-9a-f]{48}$`).MatchString(created.Secret) {
		t.Fatalf("unexpected secret format: %q", created.Secret)
	}
	expectedPrefix := created.Secret[:len("vf_live_")+8]
	if created.Key.Prefix != expectedPrefix {
		t.Fatalf("prefix = %q, want %q", created.Key.Prefix, expectedPrefix)
	}
	if len(created.Key.Scopes) != 2 || created.Key.Scopes[0] != "review" || created.Key.Scopes[1] != "read" {
		t.Fatalf("default scopes = %#v, want [review read]", created.Key.Scopes)
	}

	// Verify GET /v1/me/api-keys never returns raw secret or SHA-256 hash.
	secretHash := sha256HexString(created.Secret)
	listRec2 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/api-keys", nil, cookie, nil)
	if listRec2.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/api-keys status = %d, want 200", listRec2.Code)
	}
	bodyStr := listRec2.Body.String()
	if strings.Contains(bodyStr, created.Secret) {
		t.Fatalf("GET /v1/me/api-keys leaked raw secret!")
	}
	if strings.Contains(bodyStr, secretHash) || strings.Contains(bodyStr, "secret_hash") {
		t.Fatalf("GET /v1/me/api-keys leaked secret hash!")
	}

	// Verify on-disk complete.json has 0600 perms, stores ONLY hash (never raw secret).
	completePath := filepath.Join(dir, "tenants", user.ID, "complete.json")
	info, err := os.Stat(completePath)
	if err != nil {
		t.Fatalf("stat complete.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("complete.json mode = %o, want 0600", perm)
	}
	diskBytes, err := os.ReadFile(completePath)
	if err != nil {
		t.Fatalf("read complete.json: %v", err)
	}
	if strings.Contains(string(diskBytes), created.Secret) {
		t.Fatalf("complete.json stored raw secret on disk!")
	}
	if !strings.Contains(string(diskBytes), secretHash) {
		t.Fatalf("complete.json missing sha256 secret_hash")
	}

	// Validation errors: bad scope & empty name.
	badScopeRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name":   "Bad Scope",
		"scopes": []string{"admin"},
	}, cookie, nil)
	if badScopeRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid scope status = %d, want 400", badScopeRec.Code)
	}
	emptyNameRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name": "   ",
	}, cookie, nil)
	if emptyNameRec.Code != http.StatusBadRequest {
		t.Fatalf("empty name status = %d, want 400", emptyNameRec.Code)
	}

	// Create up to Pro plan limit (15 total), verify 16th fails with 400.
	for i := 1; i < 15; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
			"name":   fmt.Sprintf("Key %d", i),
			"scopes": []string{"security", "review", "security"},
		}, cookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create key #%d status = %d, want 201 (body=%s)", i+1, rec.Code, rec.Body.String())
		}
	}
	overProCapRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name": "Key 16",
	}, cookie, nil)
	if overProCapRec.Code != http.StatusBadRequest {
		t.Fatalf("over-pro-cap create api key status = %d, want 400", overProCapRec.Code)
	}

	// Upgrade to Team plan (25 keys allowed) and verify 25th succeeds while 26th fails with 400.
	upgradeTeamRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"plan": "team",
	}, cookie, nil)
	if upgradeTeamRec.Code != http.StatusOK {
		t.Fatalf("upgrade to team status = %d, want 200", upgradeTeamRec.Code)
	}
	for i := 15; i < maxUserAPIKeys; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
			"name": fmt.Sprintf("Team Key %d", i),
		}, cookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create team key #%d status = %d, want 201", i+1, rec.Code)
		}
	}
	overCapRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name": "Key 26",
	}, cookie, nil)
	if overCapRec.Code != http.StatusBadRequest {
		t.Fatalf("over-cap create api key status = %d, want 400", overCapRec.Code)
	}

	// Also verify Free plan enforces its 3-key limit.
	freeSignup := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "free-keys@example.com",
		"password": "correct-horse-battery",
		"plan":     "free",
	}, nil, nil)
	if freeSignup.Code != http.StatusCreated {
		t.Fatalf("signup free-keys status = %d", freeSignup.Code)
	}
	freeCookie := findSessionCookie(t, freeSignup)
	for i := 0; i < 3; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
			"name": fmt.Sprintf("Free Key %d", i),
		}, freeCookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create free key #%d status = %d, want 201", i+1, rec.Code)
		}
	}
	overFreeCap := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name": "Free Key 4",
	}, freeCookie, nil)
	if overFreeCap.Code != http.StatusBadRequest {
		t.Fatalf("over-free-cap create api key status = %d, want 400", overFreeCap.Code)
	}

	// Reload from disk and verify persistence.
	muxReloaded, _ := newTestUserAccountMux(t, dir)
	reloadedList := doJSONRequest(t, muxReloaded, http.MethodGet, "http://veriforge.local/v1/me/api-keys", nil, cookie, nil)
	if reloadedList.Code != http.StatusOK {
		t.Fatalf("reloaded GET /v1/me/api-keys status = %d, want 200", reloadedList.Code)
	}
	var listResp struct {
		Keys []ApiKeySummary `json:"keys"`
	}
	if err := json.Unmarshal(reloadedList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode reloaded keys: %v", err)
	}
	if len(listResp.Keys) != maxUserAPIKeys {
		t.Fatalf("reloaded keys len = %d, want %d", len(listResp.Keys), maxUserAPIKeys)
	}

	// Delete key -> 200, second delete -> 404.
	delRec := doJSONRequest(t, muxReloaded, http.MethodDelete, "http://veriforge.local/v1/me/api-keys/"+created.Key.ID, nil, cookie, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/me/api-keys/{id} status = %d, want 200", delRec.Code)
	}
	delAgain := doJSONRequest(t, muxReloaded, http.MethodDelete, "http://veriforge.local/v1/me/api-keys/"+created.Key.ID, nil, cookie, nil)
	if delAgain.Code != http.StatusNotFound {
		t.Fatalf("second DELETE /v1/me/api-keys/{id} status = %d, want 404", delAgain.Code)
	}
}

func TestWorkspaceCompleteBillingUsageAndRollback(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "billing@example.com",
		"password": "correct-horse-battery",
		"plan":     "free",
	}, nil, nil)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup free user status = %d, body = %s", signupRec.Code, signupRec.Body.String())
	}
	var signupResp struct {
		User UserProfile `json:"user"`
	}
	if err := json.Unmarshal(signupRec.Body.Bytes(), &signupResp); err != nil {
		t.Fatalf("decode signup response: %v", err)
	}
	user := signupResp.User
	cookie := findSessionCookie(t, signupRec)

	// Default free plan billing response.
	getRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/billing status = %d, want 200", getRec.Code)
	}
	assertNoStoreHeader(t, getRec)
	if !strings.Contains(getRec.Body.String(), `"invoices":[]`) {
		t.Fatalf("expected non-null empty invoices array, got: %s", getRec.Body.String())
	}
	var billing BillingPayload
	if err := json.Unmarshal(getRec.Body.Bytes(), &billing); err != nil {
		t.Fatalf("decode billing: %v", err)
	}
	if billing.Plan != "free" || billing.PlanLabel != "Free" || billing.MonthlyPriceUSD != 0 {
		t.Fatalf("unexpected default plan: %+v", billing)
	}
	if billing.Usage.ReviewsLimit != 50 || billing.Usage.SecurityScansLimit != 10 || billing.Usage.APIKeysLimit != 3 || billing.Usage.RepositoriesLimit != 5 {
		t.Fatalf("unexpected free limits: %+v", billing.Usage)
	}
	if billing.Usage.ReviewsUsed != 0 || billing.Usage.SecurityScansUsed != 0 || billing.Usage.APIKeysCount != 0 || billing.Usage.RepositoriesCount != 0 {
		t.Fatalf("expected zero usage for new user, got: %+v", billing.Usage)
	}
	if billing.SpendAlert.Enabled || billing.SpendAlert.MonthlyCapUSD != 50 || !billing.SpendAlert.AlertAt80Pct || billing.SpendAlert.AlertEmail != user.Email {
		t.Fatalf("unexpected default spend_alert: %+v", billing.SpendAlert)
	}

	// Populate real usage: 1 completed review + 1 queued review (not counted as completed scan),
	// 1 repo, 1 triage item (not a scan), 1 custom surface point (not a scan), 1 API key, 1 supply-chain item.
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name": "acme/core",
	}, cookie, nil)
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":     "job_sec_1",
		"kind":       "pr",
		"repository": "acme/core",
		"mode":       "security",
		"status":     "completed",
	}, cookie, nil)
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":     "job_queued_2",
		"kind":       "pr",
		"repository": "acme/core",
		"mode":       "review",
		"status":     "queued",
	}, cookie, nil)
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title":      "Check token expiry",
		"repository": "acme/core",
		"severity":   "high",
	}, cookie, nil)
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name": "Deploy Key",
	}, cookie, nil)
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/security/supply-chain", map[string]any{
		"ecosystem":    "npm",
		"package_name": "lodash",
		"version":      "4.17.15",
		"repository":   "acme/core",
	}, cookie, nil)
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/security/surface", map[string]any{
		"lane":       "entry_points",
		"title":      "Public Webhook",
		"repository": "acme/core",
		"path":       "webhooks/github",
	}, cookie, nil)

	// Upgrade to pro + update spend alert.
	patchRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"plan": "pro",
		"spend_alert": map[string]any{
			"enabled":         true,
			"monthly_cap_usd": 120,
			"alert_at_80_pct": false,
			"alert_email":     "finance@example.com",
		},
	}, cookie, nil)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /v1/me/billing status = %d, want 200 (body=%s)", patchRec.Code, patchRec.Body.String())
	}
	var updated BillingPayload
	if err := json.Unmarshal(patchRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated billing: %v", err)
	}
	if updated.Plan != "pro" || updated.PlanLabel != "Pro" || updated.MonthlyPriceUSD != 15 {
		t.Fatalf("unexpected pro plan: %+v", updated)
	}
	if updated.Usage.ReviewsUsed != 2 || updated.Usage.ReviewsLimit != 200 ||
		updated.Usage.RepositoriesCount != 1 || updated.Usage.RepositoriesLimit != 50 ||
		updated.Usage.APIKeysCount != 1 || updated.Usage.APIKeysLimit != 15 ||
		updated.Usage.SecurityScansUsed != 2 || updated.Usage.SecurityScansLimit != 150 {
		t.Fatalf("unexpected pro usage (want reviews=2, security_scans=2): %+v", updated.Usage)
	}
	if !updated.SpendAlert.Enabled || updated.SpendAlert.MonthlyCapUSD != 120 || updated.SpendAlert.AlertAt80Pct || updated.SpendAlert.AlertEmail != "finance@example.com" {
		t.Fatalf("unexpected spend alert: %+v", updated.SpendAlert)
	}

	// Validation errors.
	for _, badBody := range []map[string]any{
		{"plan": "enterprise"},
		{"spend_alert": map[string]any{"monthly_cap_usd": -1}},
		{"spend_alert": map[string]any{"monthly_cap_usd": 100001}},
		{"spend_alert": map[string]any{"alert_email": "not-an-email"}},
	} {
		rec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", badBody, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid billing patch %#v status = %d, want 400", badBody, rec.Code)
		}
	}

	// Atomic rollback test 1: complete.json write fails BEFORE accounts.json is touched.
	completePath := filepath.Join(dir, "tenants", user.ID, "complete.json")
	savedCompleteBytes, err := os.ReadFile(completePath)
	if err != nil {
		t.Fatalf("read complete.json before rollback test: %v", err)
	}
	if err := os.Remove(completePath); err != nil {
		t.Fatalf("remove complete.json: %v", err)
	}
	if err := os.MkdirAll(completePath, 0o700); err != nil {
		t.Fatalf("create blocking dir at complete.json: %v", err)
	}
	failRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"plan": "team",
		"spend_alert": map[string]any{
			"monthly_cap_usd": 999,
		},
	}, cookie, nil)
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when complete.json write fails, got %d (body=%s)", failRec.Code, failRec.Body.String())
	}
	if err := os.Remove(completePath); err != nil {
		t.Fatalf("cleanup blocking dir: %v", err)
	}
	if err := os.WriteFile(completePath, savedCompleteBytes, 0o600); err != nil {
		t.Fatalf("restore complete.json: %v", err)
	}
	afterFail := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	var rolledBack BillingPayload
	if err := json.Unmarshal(afterFail.Body.Bytes(), &rolledBack); err != nil {
		t.Fatalf("decode after rollback: %v", err)
	}
	if rolledBack.Plan != "pro" || rolledBack.SpendAlert.MonthlyCapUSD != 120 {
		t.Fatalf("rollback failed in memory: plan=%s cap=%d", rolledBack.Plan, rolledBack.SpendAlert.MonthlyCapUSD)
	}

	// Atomic rollback test 2: complete.json succeeds, then accounts.json fails -> complete.json rolls back on disk!
	accountsPath := filepath.Join(dir, "accounts.json")
	savedAccountsBytes, err := os.ReadFile(accountsPath)
	if err != nil {
		t.Fatalf("read accounts.json: %v", err)
	}
	if err := os.Remove(accountsPath); err != nil {
		t.Fatalf("remove accounts.json: %v", err)
	}
	if err := os.MkdirAll(accountsPath, 0o700); err != nil {
		t.Fatalf("create blocking dir at accounts.json: %v", err)
	}
	failAcctRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"plan": "team",
		"spend_alert": map[string]any{
			"monthly_cap_usd": 777,
		},
	}, cookie, nil)
	if failAcctRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when accounts.json write fails, got %d", failAcctRec.Code)
	}
	if err := os.Remove(accountsPath); err != nil {
		t.Fatalf("cleanup accounts blocking dir: %v", err)
	}
	if err := os.WriteFile(accountsPath, savedAccountsBytes, 0o600); err != nil {
		t.Fatalf("restore accounts.json: %v", err)
	}
	reloadedMux, _ := newTestUserAccountMux(t, dir)
	reloadedBillingRec := doJSONRequest(t, reloadedMux, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookie, nil)
	var reloadedBilling BillingPayload
	if err := json.Unmarshal(reloadedBillingRec.Body.Bytes(), &reloadedBilling); err != nil {
		t.Fatalf("decode reloaded billing: %v", err)
	}
	if reloadedBilling.Plan != "pro" || reloadedBilling.SpendAlert.MonthlyCapUSD != 120 {
		t.Fatalf("complete.json or accounts.json did not roll back: plan=%s cap=%d, want pro/120",
			reloadedBilling.Plan, reloadedBilling.SpendAlert.MonthlyCapUSD)
	}

	// Upgrade to team plan and verify team limits.
	teamRec := doJSONRequest(t, reloadedMux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"plan": "team",
	}, cookie, nil)
	if teamRec.Code != http.StatusOK {
		t.Fatalf("PATCH team plan status = %d, want 200", teamRec.Code)
	}
	var teamBilling BillingPayload
	if err := json.Unmarshal(teamRec.Body.Bytes(), &teamBilling); err != nil {
		t.Fatalf("decode team billing: %v", err)
	}
	if teamBilling.Plan != "team" || teamBilling.PlanLabel != "Team" || teamBilling.MonthlyPriceUSD != 30 ||
		teamBilling.Usage.ReviewsLimit != 1000 || teamBilling.Usage.SecurityScansLimit != 1000 ||
		teamBilling.Usage.APIKeysLimit != 25 || teamBilling.Usage.RepositoriesLimit != 200 {
		t.Fatalf("unexpected team billing payload: %+v", teamBilling)
	}
}

func TestWorkspaceCompleteScopesLifecycleYAMLAndSeeding(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)
	_, cookie := signupTestUser(t, mux, "scopes@example.com")

	// First GET auto-seeds Default Organization Rules.
	getRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/scopes", nil, cookie, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/scopes status = %d, want 200", getRec.Code)
	}
	var listResp struct {
		Scopes      []WorkspaceScope `json:"scopes"`
		YAMLPreview string           `json:"yaml_preview"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode scopes: %v", err)
	}
	if len(listResp.Scopes) != 1 {
		t.Fatalf("expected 1 auto-seeded default scope, got %d", len(listResp.Scopes))
	}
	def := listResp.Scopes[0]
	if def.Name != "Default Organization Rules" || def.RepoPattern != "*" || def.ReviewProfile != "balanced" || !def.Enabled {
		t.Fatalf("unexpected default scope: %+v", def)
	}
	if !regexp.MustCompile(`^scp_[0-9a-f]{12}$`).MatchString(def.ID) {
		t.Fatalf("unexpected default scope id: %q", def.ID)
	}
	if !strings.HasPrefix(listResp.YAMLPreview, "version: 1\nscopes:\n") || !strings.Contains(listResp.YAMLPreview, `"Default Organization Rules"`) {
		t.Fatalf("unexpected yaml_preview:\n%s", listResp.YAMLPreview)
	}

	// Create custom scope with YAML-sensitive characters.
	createRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/scopes", map[string]any{
		"name":                `Security: "Strict" Go`,
		"description":         "Strict backend review rules",
		"repo_pattern":        "acme/*",
		"include_paths":       []string{"services/**", "pkg/**"},
		"exclude_paths":       []string{"vendor/**"},
		"language_presets":    []string{"go", "sql", "docker", "go"},
		"review_profile":      "strict",
		"custom_instructions": "Verify context timeouts.\nNever log \"secrets\".",
	}, cookie, nil)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/me/scopes status = %d, want 201 (body=%s)", createRec.Code, createRec.Body.String())
	}
	var createdResp struct {
		Scope       WorkspaceScope `json:"scope"`
		YAMLPreview string         `json:"yaml_preview"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdResp); err != nil {
		t.Fatalf("decode created scope: %v", err)
	}
	if !regexp.MustCompile(`^scp_[0-9a-f]{12}$`).MatchString(createdResp.Scope.ID) {
		t.Fatalf("unexpected scope id: %q", createdResp.Scope.ID)
	}
	if len(createdResp.Scope.LanguagePresets) != 3 {
		t.Fatalf("expected deduplicated 3 presets, got %#v", createdResp.Scope.LanguagePresets)
	}
	if !strings.Contains(createdResp.YAMLPreview, `\"Strict\"`) || !strings.Contains(createdResp.YAMLPreview, `\nNever log \"secrets\".`) {
		t.Fatalf("yaml_preview did not safely escape quotes/newlines:\n%s", createdResp.YAMLPreview)
	}

	// Validation errors.
	for _, bad := range []map[string]any{
		{"name": ""},
		{"name": "Bad Preset", "language_presets": []string{"cobol"}},
		{"name": "Bad Profile", "review_profile": "turbo"},
		{"name": "Bad Pattern", "repo_pattern": "a/b/c"},
		{"name": "Too Long", "custom_instructions": strings.Repeat("x", 1001)},
	} {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/scopes", bad, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid scope %#v status = %d, want 400", bad, rec.Code)
		}
	}

	// PATCH scope.
	patchRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/scopes/"+createdResp.Scope.ID, map[string]any{
		"review_profile":   "fast",
		"enabled":          false,
		"language_presets": []string{"rust", "python"},
	}, cookie, nil)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /v1/me/scopes/{id} status = %d, want 200 (body=%s)", patchRec.Code, patchRec.Body.String())
	}
	var patchedResp struct {
		Scope       WorkspaceScope `json:"scope"`
		YAMLPreview string         `json:"yaml_preview"`
	}
	if err := json.Unmarshal(patchRec.Body.Bytes(), &patchedResp); err != nil {
		t.Fatalf("decode patched scope: %v", err)
	}
	if patchedResp.Scope.ReviewProfile != "fast" || patchedResp.Scope.Enabled || len(patchedResp.Scope.LanguagePresets) != 2 {
		t.Fatalf("unexpected patched scope: %+v", patchedResp.Scope)
	}
	if !strings.Contains(patchedResp.YAMLPreview, "enabled: false") {
		t.Fatalf("expected updated enabled: false in yaml_preview:\n%s", patchedResp.YAMLPreview)
	}

	// Delete both scopes and verify GET returns [] without re-seeding.
	for _, id := range []string{def.ID, createdResp.Scope.ID} {
		delRec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/scopes/"+id, nil, cookie, nil)
		if delRec.Code != http.StatusOK {
			t.Fatalf("DELETE /v1/me/scopes/%s status = %d, want 200", id, delRec.Code)
		}
	}
	emptyRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/scopes", nil, cookie, nil)
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/scopes after deleting all status = %d", emptyRec.Code)
	}
	if !strings.Contains(emptyRec.Body.String(), `"scopes":[]`) {
		t.Fatalf("expected empty scopes [] without re-seeding, got: %s", emptyRec.Body.String())
	}

	// Cap test: 30 allowed, 31st -> 400.
	for i := 0; i < maxWorkspaceScopes; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/scopes", map[string]any{
			"name": fmt.Sprintf("Scope %d", i),
		}, cookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create scope %d status = %d, want 201", i, rec.Code)
		}
	}
	overCap := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/scopes", map[string]any{
		"name": "Scope 31",
	}, cookie, nil)
	if overCap.Code != http.StatusBadRequest {
		t.Fatalf("31st scope status = %d, want 400", overCap.Code)
	}
}

func TestWorkspaceCompleteSecuritySurfaceSupplyChainAndExports(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)
	_, cookie := signupTestUser(t, mux, "security@example.com")

	// Empty surface has non-null empty arrays for all 4 lanes.
	emptySurface := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/surface", nil, cookie, nil)
	if emptySurface.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/security/surface status = %d, want 200", emptySurface.Code)
	}
	for _, want := range []string{`"entry_points":[]`, `"auth_controls":[]`, `"data_sinks":[]`, `"secrets_config":[]`} {
		if !strings.Contains(emptySurface.Body.String(), want) {
			t.Fatalf("expected %s in empty surface response: %s", want, emptySurface.Body.String())
		}
	}

	// Empty supply-chain has non-null items array and omits last_checked_at.
	emptySC := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/supply-chain", nil, cookie, nil)
	if emptySC.Code != http.StatusOK || !strings.Contains(emptySC.Body.String(), `"items":[]`) {
		t.Fatalf("unexpected empty supply-chain response: status=%d body=%s", emptySC.Code, emptySC.Body.String())
	}
	if strings.Contains(emptySC.Body.String(), "last_checked_at") {
		t.Fatalf("expected empty supply-chain summary to omit last_checked_at, got: %s", emptySC.Body.String())
	}

	// Add repo with auto_review=true but NO completed review yet -> auto repo surface points must be verified=false!
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name":   "acme/payments",
		"auto_review": true,
	}, cookie, nil)
	beforeReviewSurf := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/surface", nil, cookie, nil)
	var surfBefore SurfaceResponse
	if err := json.Unmarshal(beforeReviewSurf.Body.Bytes(), &surfBefore); err != nil {
		t.Fatalf("decode surface before review: %v", err)
	}
	if surfBefore.KPIs.VerifiedPct != 0 {
		t.Fatalf("repo without completed review should have 0%% verified, got %d%%", surfBefore.KPIs.VerifiedPct)
	}

	// Now add a completed review for acme/payments -> auto repo points flip to verified=true.
	prNum := 42
	citVerified := 5
	doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":              "job_pay_42",
		"kind":                "pr",
		"repository":          "acme/payments",
		"pull_request":        prNum,
		"mode":                "security",
		"status":              "completed",
		"findings_count":      4,
		"high_critical_count": 3,
		"citations_verified":  citVerified,
	}, cookie, nil)

	// Add a dismissed triage item and verify it is excluded from all exports.
	dismissedCreate := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title":      "DISMISSED_FALSE_POSITIVE_MARKER",
		"repository": "acme/payments",
		"severity":   "high",
	}, cookie, nil)
	var dismissedTriage struct {
		Item TriageItem `json:"item"`
	}
	if err := json.Unmarshal(dismissedCreate.Body.Bytes(), &dismissedTriage); err != nil {
		t.Fatalf("decode dismissed triage: %v", err)
	}
	dismissPatch := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/triage/"+dismissedTriage.Item.ID, map[string]any{
		"status": "dismissed",
	}, cookie, nil)
	if dismissPatch.Code != http.StatusOK {
		t.Fatalf("dismiss triage status = %d", dismissPatch.Code)
	}

	// Add triage items testing lane classification & CSV formula injection vectors (=, +, -, @, \t, leading space + =).
	formulaTitles := []struct {
		title string
		notes string
	}{
		{"=SUM(1,2) Hardcoded API secret in env config", "+cmd|' /C calc'!A0"},
		{"-SQL injection in billing query", "@SUM(1+1)"},
		{" =IMPORTXML('http://evil') OAuth session bypass", "\t=1+1"},
	}
	for _, ft := range formulaTitles {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
			"title":      ft.title,
			"repository": "acme/payments",
			"severity":   "critical",
			"notes":      ft.notes,
		}, cookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create triage %q status = %d (body=%s)", ft.title, rec.Code, rec.Body.String())
		}
	}

	// Create custom surface point.
	surfCreate := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/security/surface", map[string]any{
		"lane":       "secrets_config",
		"title":      "KMS Signing Key Mount",
		"repository": "acme/payments",
		"path":       "deploy/kms.yaml",
		"risk":       "high",
		"verified":   true,
		"notes":      "Rotated quarterly",
	}, cookie, nil)
	if surfCreate.Code != http.StatusCreated {
		t.Fatalf("POST /v1/me/security/surface status = %d, want 201 (body=%s)", surfCreate.Code, surfCreate.Body.String())
	}
	var createdSurf struct {
		Point SurfacePoint `json:"point"`
	}
	if err := json.Unmarshal(surfCreate.Body.Bytes(), &createdSurf); err != nil {
		t.Fatalf("decode surface point: %v", err)
	}
	if !regexp.MustCompile(`^srf_[0-9a-f]{12}$`).MatchString(createdSurf.Point.ID) || createdSurf.Point.Source != "custom" {
		t.Fatalf("unexpected custom surface point: %+v", createdSurf.Point)
	}

	// GET surface and verify combined auto + custom points & KPIs.
	surfGet := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/surface", nil, cookie, nil)
	if surfGet.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/security/surface status = %d", surfGet.Code)
	}
	var surface SurfaceResponse
	if err := json.Unmarshal(surfGet.Body.Bytes(), &surface); err != nil {
		t.Fatalf("decode surface: %v", err)
	}
	if surface.KPIs.MappedPoints < 6 || surface.KPIs.MonitoredRepos != 1 || surface.KPIs.HighCriticalFindings < 4 {
		t.Fatalf("unexpected surface KPIs: %+v", surface.KPIs)
	}
	if len(surface.Lanes.EntryPoints) == 0 || len(surface.Lanes.AuthControls) == 0 || len(surface.Lanes.DataSinks) == 0 || len(surface.Lanes.SecretsConfig) == 0 {
		t.Fatalf("expected all 4 lanes populated, got: entry=%d auth=%d sinks=%d secrets=%d",
			len(surface.Lanes.EntryPoints), len(surface.Lanes.AuthControls), len(surface.Lanes.DataSinks), len(surface.Lanes.SecretsConfig))
	}

	// Add flagged & clean supply-chain packages.
	flaggedCases := []struct {
		eco, pkg, ver string
	}{
		{"npm", "event-stream", "3.3.6"},
		{"npm", "lodash", "4.17.15"},
		{"npm", "ua-parser-js", "0.7.29"},
		{"npm", "colors", "1.4.44-liberty-2"},
		{"pypi", "urllib3", "1.26.4"},
		{"go", "golang.org/x/net", "v0.17.0"},
	}
	var firstPkgID string
	for _, fc := range flaggedCases {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/security/supply-chain", map[string]any{
			"ecosystem":    fc.eco,
			"package_name": fc.pkg,
			"version":      fc.ver,
			"repository":   "acme/payments",
		}, cookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create flagged package %s@%s status = %d", fc.pkg, fc.ver, rec.Code)
		}
		var resp struct {
			Item SupplyChainItem `json:"item"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode supply chain item: %v", err)
		}
		if resp.Item.Status != "flagged" || !strings.HasPrefix(resp.Item.AdvisoryID, "GHSA-") {
			t.Fatalf("expected flagged GHSA item for %s@%s, got %+v", fc.pkg, fc.ver, resp.Item)
		}
		if firstPkgID == "" {
			firstPkgID = resp.Item.ID
		}
	}
	cleanRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/security/supply-chain", map[string]any{
		"ecosystem":    "npm",
		"package_name": "react",
		"version":      "19.0.0",
		"repository":   "acme/payments",
	}, cookie, nil)
	if cleanRec.Code != http.StatusCreated {
		t.Fatalf("create clean package status = %d", cleanRec.Code)
	}
	var cleanResp struct {
		Item SupplyChainItem `json:"item"`
	}
	if err := json.Unmarshal(cleanRec.Body.Bytes(), &cleanResp); err != nil {
		t.Fatalf("decode clean item: %v", err)
	}
	if cleanResp.Item.Status != "clean" || cleanResp.Item.Severity != "none" || cleanResp.Item.AdvisoryID != "" {
		t.Fatalf("expected clean item, got %+v", cleanResp.Item)
	}

	scList := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/supply-chain", nil, cookie, nil)
	var scResp SupplyChainResponse
	if err := json.Unmarshal(scList.Body.Bytes(), &scResp); err != nil {
		t.Fatalf("decode supply chain list: %v", err)
	}
	if scResp.Summary.TotalPackages != 7 || scResp.Summary.FlaggedCount != 6 || scResp.Summary.CleanCount != 1 || scResp.Summary.LastCheckedAt == "" {
		t.Fatalf("unexpected supply chain summary: %+v", scResp.Summary)
	}

	// Test exports: invalid format -> 400.
	for _, badPath := range []string{
		"/v1/me/security/export",
		"/v1/me/security/export?format=xml",
		"/v1/me/security/export?format=sarif&format=csv",
	} {
		rec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local"+badPath, nil, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid export %s status = %d, want 400", badPath, rec.Code)
		}
	}

	// SARIF 2.1.0 export.
	sarifRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/export?format=sarif", nil, cookie, nil)
	if sarifRec.Code != http.StatusOK {
		t.Fatalf("SARIF export status = %d, want 200", sarifRec.Code)
	}
	assertNoStoreHeader(t, sarifRec)
	if ct := sarifRec.Header().Get("Content-Type"); ct != "application/sarif+json; charset=utf-8" {
		t.Fatalf("SARIF Content-Type = %q", ct)
	}
	if cd := sarifRec.Header().Get("Content-Disposition"); cd != `attachment; filename="veriforge-security.sarif"` {
		t.Fatalf("SARIF Content-Disposition = %q", cd)
	}
	var sarif sarifLog
	if err := json.Unmarshal(sarifRec.Body.Bytes(), &sarif); err != nil {
		t.Fatalf("decode SARIF: %v", err)
	}
	if sarif.Version != "2.1.0" || len(sarif.Runs) != 1 || sarif.Runs[0].Tool.Driver.Name != "Veriforge" {
		t.Fatalf("unexpected SARIF header: %+v", sarif)
	}
	if len(sarif.Runs[0].Results) < 10 {
		t.Fatalf("expected >=10 SARIF results (triage+supply_chain+surface+review), got %d", len(sarif.Runs[0].Results))
	}
	if strings.Contains(sarifRec.Body.String(), "DISMISSED_FALSE_POSITIVE_MARKER") {
		t.Fatalf("SARIF export must exclude dismissed triage items")
	}

	// JSON export.
	jsonRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/export?format=json", nil, cookie, nil)
	if jsonRec.Code != http.StatusOK {
		t.Fatalf("JSON export status = %d, want 200", jsonRec.Code)
	}
	if cd := jsonRec.Header().Get("Content-Disposition"); cd != `attachment; filename="veriforge-security.json"` {
		t.Fatalf("JSON Content-Disposition = %q", cd)
	}
	if strings.Contains(jsonRec.Body.String(), "DISMISSED_FALSE_POSITIVE_MARKER") {
		t.Fatalf("JSON export must exclude dismissed triage items")
	}
	var jsonReport SecurityJSONExportReport
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &jsonReport); err != nil {
		t.Fatalf("decode JSON export: %v", err)
	}
	if jsonReport.Tool != "Veriforge" || jsonReport.Summary.FlaggedPackages != 6 || jsonReport.Summary.TotalFindings != len(jsonReport.Findings) {
		t.Fatalf("unexpected JSON export report: %+v", jsonReport.Summary)
	}

	// CSV export & formula-injection neutralization check.
	csvRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/security/export?format=csv", nil, cookie, nil)
	if csvRec.Code != http.StatusOK {
		t.Fatalf("CSV export status = %d, want 200", csvRec.Code)
	}
	if strings.Contains(csvRec.Body.String(), "DISMISSED_FALSE_POSITIVE_MARKER") {
		t.Fatalf("CSV export must exclude dismissed triage items")
	}
	if ct := csvRec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("CSV Content-Type = %q", ct)
	}
	if cd := csvRec.Header().Get("Content-Disposition"); cd != `attachment; filename="veriforge-security.csv"` {
		t.Fatalf("CSV Content-Disposition = %q", cd)
	}
	rows, err := csv.NewReader(bytes.NewReader(csvRec.Body.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("parse exported CSV: %v", err)
	}
	if len(rows) != len(jsonReport.Findings)+1 {
		t.Fatalf("CSV row count = %d, want %d", len(rows), len(jsonReport.Findings)+1)
	}
	foundSanitizedFormula := 0
	for rIdx := 1; rIdx < len(rows); rIdx++ {
		for _, cell := range rows[rIdx] {
			if cell == "" {
				continue
			}
			trimmed := strings.TrimLeft(cell, " ")
			if trimmed != "" {
				switch trimmed[0] {
				case '=', '+', '-', '@', '\t', '\r':
					t.Fatalf("unsanitized formula cell found in CSV row %d: %q", rIdx, cell)
				}
			}
			if strings.HasPrefix(cell, "'=") || strings.HasPrefix(cell, "'-") || strings.HasPrefix(cell, "' =") {
				foundSanitizedFormula++
			}
		}
	}
	if foundSanitizedFormula < 3 {
		t.Fatalf("expected >=3 sanitized formula cells in CSV, found %d", foundSanitizedFormula)
	}

	// Direct unit check for sanitizeCSVCell covering leading whitespace/tabs/newlines + formula prefixes.
	csvCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"normal value", "normal value"},
		{"=SUM(1,2)", "'=SUM(1,2)"},
		{"+cmd|' /C calc'!A0", "'+cmd|' /C calc'!A0"},
		{"-1+1", "'-1+1"},
		{"@SUM(1+1)", "'@SUM(1+1)"},
		{"\t=1+1", "'\t=1+1"},
		{"\r=1+1", "'\r=1+1"},
		{"\n=1+1", "'\n=1+1"},
		{" \t\r\n=IMPORTXML()", "' \t\r\n=IMPORTXML()"},
		{"  +HYPERLINK()", "'  +HYPERLINK()"},
	}
	for _, tc := range csvCases {
		if got := sanitizeCSVCell(tc.in); got != tc.want {
			t.Fatalf("sanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Delete custom surface point & supply-chain item.
	if rec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/security/surface/"+createdSurf.Point.ID, nil, cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete surface point status = %d, want 200", rec.Code)
	}
	if rec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/security/surface/"+createdSurf.Point.ID, nil, cookie, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete surface point status = %d, want 404", rec.Code)
	}
	if rec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/security/supply-chain/"+firstPkgID, nil, cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete supply chain item status = %d, want 200", rec.Code)
	}
	if rec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/security/supply-chain/"+firstPkgID, nil, cookie, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete supply chain item status = %d, want 404", rec.Code)
	}
}

func TestWorkspaceCompleteCrossTenantIsolationSymlinkBOMAndRace(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)

	userA, cookieA := signupTestUser(t, mux, "tenant-a@example.com")
	userB, cookieB := signupTestUser(t, mux, "tenant-b@example.com")

	// User A populates every resource type.
	keyRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{"name": "Tenant A Secret Key"}, cookieA, nil)
	var keyA struct {
		Key ApiKeySummary `json:"key"`
	}
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyA)

	doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/billing", map[string]any{
		"plan": "team",
		"spend_alert": map[string]any{
			"enabled":         true,
			"monthly_cap_usd": 500,
		},
	}, cookieA, nil)

	scopeRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/scopes", map[string]any{
		"name": "Tenant A Private Scope",
	}, cookieA, nil)
	var scopeA struct {
		Scope WorkspaceScope `json:"scope"`
	}
	_ = json.Unmarshal(scopeRec.Body.Bytes(), &scopeA)

	surfRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/security/surface", map[string]any{
		"lane":       "data_sinks",
		"title":      "Tenant A Vault",
		"repository": "tenant-a/vault",
		"path":       "vault/db.go",
		"risk":       "critical",
	}, cookieA, nil)
	var surfA struct {
		Point SurfacePoint `json:"point"`
	}
	_ = json.Unmarshal(surfRec.Body.Bytes(), &surfA)

	pkgRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/security/supply-chain", map[string]any{
		"ecosystem":    "npm",
		"package_name": "event-stream",
		"version":      "3.3.6",
		"repository":   "tenant-a/vault",
	}, cookieA, nil)
	var pkgA struct {
		Item SupplyChainItem `json:"item"`
	}
	_ = json.Unmarshal(pkgRec.Body.Bytes(), &pkgA)

	// User B MUST NOT see any of User A's records in GET or exports.
	for _, endpoint := range []string{
		"/v1/me/api-keys",
		"/v1/me/billing",
		"/v1/me/scopes",
		"/v1/me/security/surface",
		"/v1/me/security/supply-chain",
		"/v1/me/security/export?format=sarif",
		"/v1/me/security/export?format=json",
		"/v1/me/security/export?format=csv",
	} {
		recB := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local"+endpoint, nil, cookieB, nil)
		if recB.Code != http.StatusOK {
			t.Fatalf("User B GET %s status = %d", endpoint, recB.Code)
		}
		body := recB.Body.String()
		for _, forbidden := range []string{"Tenant A", "tenant-a", keyA.Key.ID, scopeA.Scope.ID, surfA.Point.ID, pkgA.Item.ID, "event-stream"} {
			if forbidden != "" && strings.Contains(body, forbidden) {
				t.Fatalf("cross-tenant leak in %s: found %q in User B response", endpoint, forbidden)
			}
		}
	}

	// User B MUST get 404 when attempting to mutate/delete User A's resources.
	crossMutations := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodDelete, "/v1/me/api-keys/" + keyA.Key.ID, nil},
		{http.MethodPatch, "/v1/me/scopes/" + scopeA.Scope.ID, map[string]any{"name": "Hijacked"}},
		{http.MethodDelete, "/v1/me/scopes/" + scopeA.Scope.ID, nil},
		{http.MethodDelete, "/v1/me/security/surface/" + surfA.Point.ID, nil},
		{http.MethodDelete, "/v1/me/security/supply-chain/" + pkgA.Item.ID, nil},
	}
	for _, cm := range crossMutations {
		rec := doJSONRequest(t, mux, cm.method, "http://veriforge.local"+cm.path, cm.body, cookieB, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant %s %s status = %d, want 404", cm.method, cm.path, rec.Code)
		}
	}

	// UTF-8 BOM handling on complete.json reload.
	completePathA := filepath.Join(dir, "tenants", userA.ID, "complete.json")
	rawA, err := os.ReadFile(completePathA)
	if err != nil {
		t.Fatalf("read userA complete.json: %v", err)
	}
	bommed := append([]byte{0xEF, 0xBB, 0xBF}, rawA...)
	if err := os.WriteFile(completePathA, bommed, 0o600); err != nil {
		t.Fatalf("write BOM complete.json: %v", err)
	}
	muxBOM, _ := newTestUserAccountMux(t, dir)
	bomList := doJSONRequest(t, muxBOM, http.MethodGet, "http://veriforge.local/v1/me/api-keys", nil, cookieA, nil)
	if bomList.Code != http.StatusOK || !strings.Contains(bomList.Body.String(), keyA.Key.ID) {
		t.Fatalf("BOM complete.json failed to load: status=%d body=%s", bomList.Code, bomList.Body.String())
	}

	// Symlink escape containment test on complete.json.
	outsideFile := filepath.Join(t.TempDir(), "escape.json")
	if err := os.WriteFile(outsideFile, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	tenantDirB := filepath.Join(dir, "tenants", userB.ID)
	if err := os.MkdirAll(tenantDirB, 0o700); err != nil {
		t.Fatalf("mkdir tenantB: %v", err)
	}
	completePathB := filepath.Join(tenantDirB, "complete.json")
	_ = os.Remove(completePathB)
	if err := os.Symlink(outsideFile, completePathB); err != nil {
		t.Fatalf("symlink complete.json: %v", err)
	}
	muxSym, _ := newTestUserAccountMux(t, dir)
	symRec := doJSONRequest(t, muxSym, http.MethodGet, "http://veriforge.local/v1/me/api-keys", nil, cookieB, nil)
	if symRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected symlink escape to be rejected with 500, got %d", symRec.Code)
	}

	// Concurrency / -race stress test on User A.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			doJSONRequest(t, muxBOM, http.MethodGet, "http://veriforge.local/v1/me/billing", nil, cookieA, nil)
			doJSONRequest(t, muxBOM, http.MethodGet, "http://veriforge.local/v1/me/scopes", nil, cookieA, nil)
			doJSONRequest(t, muxBOM, http.MethodGet, "http://veriforge.local/v1/me/security/surface", nil, cookieA, nil)
			doJSONRequest(t, muxBOM, http.MethodGet, "http://veriforge.local/v1/me/security/export?format=sarif", nil, cookieA, nil)
			doJSONRequest(t, muxBOM, http.MethodPost, "http://veriforge.local/v1/me/security/surface", map[string]any{
				"lane":       "entry_points",
				"title":      fmt.Sprintf("Concurrent Endpoint %d", i),
				"repository": "tenant-a/vault",
				"path":       fmt.Sprintf("api/v%d", i),
			}, cookieA, nil)
			doJSONRequest(t, muxBOM, http.MethodPost, "http://veriforge.local/v1/me/security/supply-chain", map[string]any{
				"ecosystem":    "npm",
				"package_name": fmt.Sprintf("pkg-%d", i),
				"version":      "1.0.0",
				"repository":   "tenant-a/vault",
			}, cookieA, nil)
		}()
	}
	wg.Wait()
}
