package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestUserAccountMux(t *testing.T, dir string) (*http.ServeMux, *userAccountService) {
	t.Helper()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore(%q): %v", dir, err)
	}
	svc := newUserAccountService(store)
	mux := http.NewServeMux()
	svc.registerRoutes(mux)
	return mux, svc
}

func doJSONRequest(t *testing.T, handler http.Handler, method, target string, body any, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader)
	req.RemoteAddr = "203.0.113.10:45678"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func findSessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatalf("expected %s cookie in Set-Cookie headers", sessionCookieName)
	return nil
}

func assertNoStoreHeader(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want %q", got, "no-store")
	}
}

func TestUserAccountsAuthLifecycle(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)

	// 1. Unauthenticated /v1/auth/me
	meRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/auth/me", nil, nil, nil)
	if meRec.Code != http.StatusOK {
		t.Fatalf("unauthenticated /v1/auth/me status = %d, want 200", meRec.Code)
	}
	assertNoStoreHeader(t, meRec)
	var meBody struct {
		Authenticated bool         `json:"authenticated"`
		User          *UserProfile `json:"user"`
	}
	if err := json.Unmarshal(meRec.Body.Bytes(), &meBody); err != nil {
		t.Fatalf("decode /v1/auth/me: %v", err)
	}
	if meBody.Authenticated || meBody.User != nil {
		t.Fatalf("expected unauthenticated response, got %+v", meBody)
	}

	// 2. Invalid signup inputs -> 400
	badSignups := []map[string]any{
		{"email": "not-an-email", "password": "correct-horse-battery"},
		{"email": "alice@example.com", "password": "short"},
		{"email": "alice@example.com", "password": "correct-horse-battery", "plan": "enterprise"},
		{"email": "alice@example.com", "password": "correct-horse-battery", "display_name": strings.Repeat("a", 65)},
	}
	for i, payload := range badSignups {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", payload, nil, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad signup #%d status = %d, body = %s; want 400", i, rec.Code, rec.Body.String())
		}
		assertNoStoreHeader(t, rec)
	}

	// 3. Valid signup over proxied HTTPS (omitted display_name derives from email local part)
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "  Alice.Dev@Example.COM ",
		"password": "correct-horse-battery",
		"plan":     "pro",
	}, nil, map[string]string{
		"X-Forwarded-Proto": "https",
	})
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status = %d, body = %s; want 201", signupRec.Code, signupRec.Body.String())
	}
	assertNoStoreHeader(t, signupRec)
	if strings.Contains(signupRec.Body.String(), "password_hash") || strings.Contains(signupRec.Body.String(), "password_salt") {
		t.Fatalf("signup response leaked password material: %s", signupRec.Body.String())
	}

	var signupResp struct {
		User UserProfile `json:"user"`
	}
	if err := json.Unmarshal(signupRec.Body.Bytes(), &signupResp); err != nil {
		t.Fatalf("decode signup response: %v", err)
	}
	if !userIDPattern.MatchString(signupResp.User.ID) {
		t.Fatalf("unexpected user id format: %q", signupResp.User.ID)
	}
	if signupResp.User.Email != "alice.dev@example.com" {
		t.Fatalf("normalized email = %q, want alice.dev@example.com", signupResp.User.Email)
	}
	if signupResp.User.DisplayName != "alice dev" {
		t.Fatalf("derived display_name = %q, want %q", signupResp.User.DisplayName, "alice dev")
	}
	if signupResp.User.Plan != "pro" {
		t.Fatalf("plan = %q, want pro", signupResp.User.Plan)
	}
	if !strings.HasPrefix(signupResp.User.WorkspaceSlug, "alice-dev-") {
		t.Fatalf("workspace_slug = %q, want prefix alice-dev-", signupResp.User.WorkspaceSlug)
	}

	signupCookie := findSessionCookie(t, signupRec)
	if !signupCookie.HttpOnly || !signupCookie.Secure || signupCookie.SameSite != http.SameSiteLaxMode || signupCookie.Path != "/" || signupCookie.MaxAge != sessionCookieMaxAge {
		t.Fatalf("unexpected cookie attributes: %+v", signupCookie)
	}

	// Verify sessions.json stores ONLY SHA-256 hex digest, NEVER raw token, and uses 0600 permissions.
	sessionsRaw, err := os.ReadFile(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatalf("read sessions.json: %v", err)
	}
	if strings.Contains(string(sessionsRaw), signupCookie.Value) {
		t.Fatalf("sessions.json stored plaintext session token!")
	}
	if !strings.Contains(string(sessionsRaw), sha256HexString(signupCookie.Value)) {
		t.Fatalf("sessions.json missing SHA-256 token hash")
	}
	for _, rel := range []string{
		"accounts.json",
		"sessions.json",
		filepath.Join("tenants", signupResp.User.ID, "dashboard.json"),
	} {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("file %s mode = %o, want 0600", rel, perm)
		}
	}
	tenantDirInfo, err := os.Stat(filepath.Join(dir, "tenants", signupResp.User.ID))
	if err != nil {
		t.Fatalf("stat tenant dir: %v", err)
	}
	if perm := tenantDirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("tenant dir mode = %o, want 0700", perm)
	}

	// 4. Duplicate email signup -> 409
	dupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "ALICE.DEV@example.com",
		"password": "another-strong-password",
	}, nil, nil)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate signup status = %d, want 409", dupRec.Code)
	}

	// 5. Authenticated /v1/auth/me
	meAuthRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/auth/me", nil, signupCookie, nil)
	if meAuthRec.Code != http.StatusOK {
		t.Fatalf("authenticated /v1/auth/me status = %d, want 200", meAuthRec.Code)
	}
	if err := json.Unmarshal(meAuthRec.Body.Bytes(), &meBody); err != nil {
		t.Fatalf("decode authenticated /v1/auth/me: %v", err)
	}
	if !meBody.Authenticated || meBody.User == nil || meBody.User.ID != signupResp.User.ID {
		t.Fatalf("unexpected authenticated /v1/auth/me payload: %+v", meBody)
	}

	// 6. Wrong password & unknown email login -> 401 with identical error shape
	for _, creds := range []map[string]string{
		{"email": "alice.dev@example.com", "password": "wrong-password-123"},
		{"email": "nonexistent@example.com", "password": "wrong-password-123"},
	} {
		badLogin := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", creds, nil, nil)
		if badLogin.Code != http.StatusUnauthorized {
			t.Fatalf("bad login status = %d, want 401", badLogin.Code)
		}
		var errBody map[string]string
		if err := json.Unmarshal(badLogin.Body.Bytes(), &errBody); err != nil {
			t.Fatalf("decode 401 body: %v", err)
		}
		if errBody["error"] != "invalid email or password" {
			t.Fatalf("401 error = %q, want %q", errBody["error"], "invalid email or password")
		}
	}

	// 7. Valid login over plain HTTP (Secure=false)
	loginRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]string{
		"email":    "ALICE.DEV@example.com",
		"password": "correct-horse-battery",
	}, nil, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s; want 200", loginRec.Code, loginRec.Body.String())
	}
	loginCookie := findSessionCookie(t, loginRec)
	if loginCookie.Secure {
		t.Fatalf("expected Secure=false on plain HTTP login")
	}

	// 8. Logout with empty body & no Content-Type clears cookie & invalidates session
	logoutReq := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/auth/logout", nil)
	logoutReq.AddCookie(loginCookie)
	logoutRec := httptest.NewRecorder()
	mux.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout status = %d, body = %s; want 200", logoutRec.Code, logoutRec.Body.String())
	}
	assertNoStoreHeader(t, logoutRec)
	cleared := findSessionCookie(t, logoutRec)
	if cleared.MaxAge != -1 {
		t.Fatalf("logout cookie MaxAge = %d, want -1", cleared.MaxAge)
	}

	// Verify logged-out token is no longer accepted.
	afterLogoutMe := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/auth/me", nil, loginCookie, nil)
	if err := json.Unmarshal(afterLogoutMe.Body.Bytes(), &meBody); err != nil {
		t.Fatalf("decode post-logout /v1/auth/me: %v", err)
	}
	if meBody.Authenticated || meBody.User != nil {
		t.Fatalf("expected logged-out session to be invalid, got %+v", meBody)
	}
	afterLogoutDash := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, loginCookie, nil)
	if afterLogoutDash.Code != http.StatusUnauthorized {
		t.Fatalf("post-logout /v1/me/dashboard status = %d, want 401", afterLogoutDash.Code)
	}
}

func TestUserAccountsStrictCrossTenantIsolation(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)

	// Unauthenticated /v1/me/* calls all return 401.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/me/dashboard", nil},
		{http.MethodPost, "/v1/me/reviews", map[string]any{"job_id": "j1", "kind": "pr", "status": "completed"}},
		{http.MethodDelete, "/v1/me/reviews/j1", nil},
		{http.MethodPost, "/v1/me/repositories", map[string]any{"full_name": "acme/repo"}},
		{http.MethodDelete, "/v1/me/repositories/repo_0123456789ab", nil},
		{http.MethodPatch, "/v1/me/preferences", map[string]any{"plan": "pro"}},
	} {
		rec := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s status = %d, want 401", tc.method, tc.path, rec.Code)
		}
		assertNoStoreHeader(t, rec)
	}

	// Sign up User A and User B.
	recA := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":        "alice@tenant-a.test",
		"password":     "password-user-a-123",
		"display_name": "Alice Tenant A",
	}, nil, nil)
	if recA.Code != http.StatusCreated {
		t.Fatalf("signup A failed: %d %s", recA.Code, recA.Body.String())
	}
	cookieA := findSessionCookie(t, recA)
	var signupA struct {
		User UserProfile `json:"user"`
	}
	_ = json.Unmarshal(recA.Body.Bytes(), &signupA)

	recB := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":        "bob@tenant-b.test",
		"password":     "password-user-b-123",
		"display_name": "Bob Tenant B",
	}, nil, nil)
	if recB.Code != http.StatusCreated {
		t.Fatalf("signup B failed: %d %s", recB.Code, recB.Body.String())
	}
	cookieB := findSessionCookie(t, recB)
	var signupB struct {
		User UserProfile `json:"user"`
	}
	_ = json.Unmarshal(recB.Body.Bytes(), &signupB)

	// Empty dashboard must serialize reviews and repositories as [] (never null).
	emptyDashA := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookieA, nil)
	if emptyDashA.Code != http.StatusOK {
		t.Fatalf("empty dashboard A status = %d, want 200", emptyDashA.Code)
	}
	rawEmpty := emptyDashA.Body.String()
	if !strings.Contains(rawEmpty, `"reviews":[]`) || !strings.Contains(rawEmpty, `"repositories":[]`) {
		t.Fatalf("expected empty JSON arrays [] in dashboard, got: %s", rawEmpty)
	}

	// User A adds two reviews, upserts one, adds a repository, and updates preferences.
	prNum := 42
	citVer := 3
	up1 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":              "job-a-1",
		"kind":                "pr",
		"repository":          "acme/secret-a",
		"pull_request":        prNum,
		"pull_request_url":    "https://github.com/acme/secret-a/pull/42",
		"mode":                "security",
		"status":              "running",
		"findings_count":      1,
		"high_critical_count": 0,
	}, cookieA, nil)
	if up1.Code != http.StatusOK {
		t.Fatalf("upsert review 1 status = %d, body = %s", up1.Code, up1.Body.String())
	}

	up2 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":              "job-a-2",
		"kind":                "diff",
		"repository":          "acme/diff-a",
		"mode":                "review",
		"status":              "completed",
		"findings_count":      4,
		"high_critical_count": 2,
		"citations_verified":  citVer,
		"model_status":        "reviewed",
	}, cookieA, nil)
	if up2.Code != http.StatusOK {
		t.Fatalf("upsert review 2 status = %d, body = %s", up2.Code, up2.Body.String())
	}

	// Upsert job-a-1 to completed (should move to index 0 and update counts).
	up1Updated := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":              "job-a-1",
		"kind":                "pr",
		"repository":          "acme/secret-a",
		"pull_request":        prNum,
		"pull_request_url":    "https://github.com/acme/secret-a/pull/42",
		"mode":                "security",
		"status":              "completed",
		"findings_count":      5,
		"high_critical_count": 3,
		"citations_verified":  citVer,
		"model_status":        "reviewed",
	}, cookieA, nil)
	if up1Updated.Code != http.StatusOK {
		t.Fatalf("upsert review 1 update status = %d, body = %s", up1Updated.Code, up1Updated.Body.String())
	}

	autoFalse := false
	repoAddA := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name":      "acme/secret-a",
		"default_branch": "develop",
		"auto_review":    autoFalse,
	}, cookieA, nil)
	if repoAddA.Code != http.StatusCreated {
		t.Fatalf("add repo A status = %d, body = %s; want 201", repoAddA.Code, repoAddA.Body.String())
	}
	var repoRespA struct {
		Repository UserRepositoryRecord `json:"repository"`
	}
	if err := json.Unmarshal(repoAddA.Body.Bytes(), &repoRespA); err != nil {
		t.Fatalf("decode repo A: %v", err)
	}
	if !strings.HasPrefix(repoRespA.Repository.ID, "repo_") || repoRespA.Repository.AutoReview != false || repoRespA.Repository.DefaultBranch != "develop" {
		t.Fatalf("unexpected repo A: %+v", repoRespA.Repository)
	}

	// Duplicate repo for User A -> 409 (case-insensitive)
	dupRepoA := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name": "ACME/SECRET-A",
	}, cookieA, nil)
	if dupRepoA.Code != http.StatusConflict {
		t.Fatalf("duplicate repo A status = %d, want 409", dupRepoA.Code)
	}

	// User A updates preferences & profile
	prefPatchA := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/preferences", map[string]any{
		"display_name": "Alice Updated",
		"plan":         "team",
		"preferences": map[string]any{
			"severity_threshold": "high",
			"auto_review_prs":    false,
			"email_digest":       true,
		},
	}, cookieA, nil)
	if prefPatchA.Code != http.StatusOK {
		t.Fatalf("patch preferences A status = %d, body = %s", prefPatchA.Code, prefPatchA.Body.String())
	}

	// Verify User A's dashboard state & summary.
	dashARec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookieA, nil)
	var dashA UserDashboardResponse
	if err := json.Unmarshal(dashARec.Body.Bytes(), &dashA); err != nil {
		t.Fatalf("decode dashA: %v", err)
	}
	if dashA.Summary.TotalReviews != 2 || dashA.Summary.CompletedReviews != 2 || dashA.Summary.TotalFindings != 9 || dashA.Summary.HighCriticalFindings != 5 || dashA.Summary.RepositoriesCount != 1 {
		t.Fatalf("unexpected dashA summary: %+v", dashA.Summary)
	}
	if len(dashA.Reviews) != 2 || dashA.Reviews[0].JobID != "job-a-1" || dashA.Reviews[1].JobID != "job-a-2" {
		t.Fatalf("unexpected dashA review ordering: %+v", dashA.Reviews)
	}
	if dashA.User.DisplayName != "Alice Updated" || dashA.User.Plan != "team" || dashA.Preferences.SeverityThreshold != "high" || dashA.Preferences.AutoReviewPRs || !dashA.Preferences.EmailDigest {
		t.Fatalf("unexpected dashA user/preferences: user=%+v prefs=%+v", dashA.User, dashA.Preferences)
	}

	// Verify User B's dashboard is completely isolated from User A.
	dashBRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookieB, nil)
	var dashB UserDashboardResponse
	if err := json.Unmarshal(dashBRec.Body.Bytes(), &dashB); err != nil {
		t.Fatalf("decode dashB: %v", err)
	}
	if dashB.User.ID != signupB.User.ID || len(dashB.Reviews) != 0 || len(dashB.Repositories) != 0 || dashB.Summary.TotalReviews != 0 || dashB.Preferences.SeverityThreshold != "medium" {
		t.Fatalf("cross-tenant data leaked into User B dashboard: %+v", dashB)
	}

	// User B can add the SAME repository name without conflicting with User A.
	repoAddB := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name": "acme/secret-a",
	}, cookieB, nil)
	if repoAddB.Code != http.StatusCreated {
		t.Fatalf("User B should be able to connect same repo name independently; status = %d", repoAddB.Code)
	}

	// Cross-user DELETE attempts by User B targeting User A's resources MUST return 404.
	delReviewCross := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/reviews/job-a-1", nil, cookieB, nil)
	if delReviewCross.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant review delete status = %d, want 404", delReviewCross.Code)
	}
	delRepoCross := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/repositories/"+repoRespA.Repository.ID, nil, cookieB, nil)
	if delRepoCross.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant repo delete status = %d, want 404", delRepoCross.Code)
	}

	// Verify User A's data is untouched, then User A deletes their own review & repo.
	delReviewOwn := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/reviews/job-a-1", nil, cookieA, nil)
	if delReviewOwn.Code != http.StatusOK {
		t.Fatalf("own review delete status = %d, want 200", delReviewOwn.Code)
	}
	delReviewAgain := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/reviews/job-a-1", nil, cookieA, nil)
	if delReviewAgain.Code != http.StatusNotFound {
		t.Fatalf("second review delete status = %d, want 404", delReviewAgain.Code)
	}

	delRepoOwn := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/repositories/"+repoRespA.Repository.ID, nil, cookieA, nil)
	if delRepoOwn.Code != http.StatusOK {
		t.Fatalf("own repo delete status = %d, want 200", delRepoOwn.Code)
	}

	// Verify isolated on-disk files exist separately per tenant.
	if _, err := os.Stat(filepath.Join(dir, "tenants", signupA.User.ID, "dashboard.json")); err != nil {
		t.Fatalf("missing tenant A dashboard file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tenants", signupB.User.ID, "dashboard.json")); err != nil {
		t.Fatalf("missing tenant B dashboard file: %v", err)
	}
}

func TestUserAccountsRestartPersistence(t *testing.T) {
	dir := t.TempDir()
	mux1, _ := newTestUserAccountMux(t, dir)

	signupRec := doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":        "persist@example.com",
		"password":     "persist-pass-1234",
		"display_name": "Persist User",
	}, nil, nil)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status = %d, body = %s", signupRec.Code, signupRec.Body.String())
	}
	cookie := findSessionCookie(t, signupRec)

	if rec := doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":              "job-persist-1",
		"kind":                "pr",
		"repository":          "sieralabs/veriforge",
		"mode":                "review",
		"status":              "completed",
		"findings_count":      3,
		"high_critical_count": 1,
	}, cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("upsert review status = %d, body = %s", rec.Code, rec.Body.String())
	}

	if rec := doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name": "sieralabs/veriforge",
	}, cookie, nil); rec.Code != http.StatusCreated {
		t.Fatalf("add repo status = %d, body = %s", rec.Code, rec.Body.String())
	}

	if rec := doJSONRequest(t, mux1, http.MethodPatch, "http://veriforge.local/v1/me/preferences", map[string]any{
		"display_name": "Persist Renamed",
		"plan":         "pro",
		"preferences": map[string]any{
			"severity_threshold": "critical",
			"email_digest":       true,
		},
	}, cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("patch preferences status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Simulate full process restart: brand-new store & handler from same TempDir.
	mux2, _ := newTestUserAccountMux(t, dir)

	meRec := doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/auth/me", nil, cookie, nil)
	if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), `"authenticated":true`) {
		t.Fatalf("session did not persist across restart: %d %s", meRec.Code, meRec.Body.String())
	}

	dashRec := doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookie, nil)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("dashboard after restart status = %d, body = %s", dashRec.Code, dashRec.Body.String())
	}
	var dash UserDashboardResponse
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dash); err != nil {
		t.Fatalf("decode dashboard after restart: %v", err)
	}
	if dash.User.DisplayName != "Persist Renamed" || dash.User.Plan != "pro" {
		t.Fatalf("profile did not persist: %+v", dash.User)
	}
	if len(dash.Reviews) != 1 || dash.Reviews[0].JobID != "job-persist-1" {
		t.Fatalf("reviews did not persist: %+v", dash.Reviews)
	}
	if len(dash.Repositories) != 1 || dash.Repositories[0].FullName != "sieralabs/veriforge" {
		t.Fatalf("repositories did not persist: %+v", dash.Repositories)
	}
	if dash.Preferences.SeverityThreshold != "critical" || !dash.Preferences.EmailDigest {
		t.Fatalf("preferences did not persist: %+v", dash.Preferences)
	}

	// Verify password login still works after restart.
	loginRec := doJSONRequest(t, mux2, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]string{
		"email":    "persist@example.com",
		"password": "persist-pass-1234",
	}, nil, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login after restart failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
}

func TestUserAccountsCSRFAndSecurity(t *testing.T) {
	dir := t.TempDir()
	mux, svc := newTestUserAccountMux(t, dir)

	// Path traversal validation on user_id (CWE-22).
	badUserIDs := []string{
		"",
		"../etc/passwd",
		"usr_0123456789abcdef/../other",
		"usr_0123456789abcdef/sub",
		"usr_0123456789ABCDEF",
		"usr_short",
		"usr_0123456789abcdef0",
		"../../root",
	}
	for _, bad := range badUserIDs {
		if err := validateUserID(bad); err == nil {
			t.Fatalf("validateUserID(%q) succeeded, want error", bad)
		}
		if _, err := svc.store.tenantDashboardPath(bad); err == nil {
			t.Fatalf("tenantDashboardPath(%q) succeeded, want error", bad)
		}
	}
	if _, err := svc.store.tenantDashboardPath("usr_0123456789abcdef"); err != nil {
		t.Fatalf("valid user_id rejected: %v", err)
	}

	// Sign up a valid user first.
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "sec@example.com",
		"password": "security-pass-123",
	}, nil, map[string]string{
		"Origin": "http://veriforge.local",
	})
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("same-origin signup failed: %d %s", signupRec.Code, signupRec.Body.String())
	}
	cookie := findSessionCookie(t, signupRec)

	// Cross-origin Origin header rejected with 403 on state-changing routes.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/auth/login", map[string]string{"email": "sec@example.com", "password": "security-pass-123"}},
		{http.MethodPost, "/v1/auth/logout", nil},
		{http.MethodPost, "/v1/me/reviews", map[string]any{"job_id": "j1", "kind": "pr", "status": "completed"}},
		{http.MethodDelete, "/v1/me/reviews/j1", nil},
		{http.MethodPatch, "/v1/me/preferences", map[string]any{"plan": "pro"}},
	} {
		rec := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, cookie, map[string]string{
			"Origin": "https://evil.attacker.example",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cross-origin %s %s status = %d, want 403", tc.method, tc.path, rec.Code)
		}
		assertNoStoreHeader(t, rec)

		// Origin: null also rejected with 403.
		recNull := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, cookie, map[string]string{
			"Origin": "null",
		})
		if recNull.Code != http.StatusForbidden {
			t.Fatalf("null-origin %s %s status = %d, want 403", tc.method, tc.path, recNull.Code)
		}

		// Sec-Fetch-Site: cross-site rejected with 403.
		recSecFetch := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, cookie, map[string]string{
			"Sec-Fetch-Site": "cross-site",
		})
		if recSecFetch.Code != http.StatusForbidden {
			t.Fatalf("Sec-Fetch-Site cross-site %s %s status = %d, want 403", tc.method, tc.path, recSecFetch.Code)
		}
	}

	// Non-JSON Content-Type rejected with 415 on JSON mutation routes.
	formReq := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/auth/login", strings.NewReader("email=sec@example.com&password=security-pass-123"))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	formRec := httptest.NewRecorder()
	mux.ServeHTTP(formRec, formReq)
	if formRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form Content-Type status = %d, want 415", formRec.Code)
	}

	// Oversized request body (> 64 KiB) rejected with 413.
	bigBody := bytes.NewReader([]byte(`{"email":"sec@example.com","password":"` + strings.Repeat("x", 70*1024) + `"}`))
	bigReq := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/auth/login", bigBody)
	bigReq.Header.Set("Content-Type", "application/json")
	bigRec := httptest.NewRecorder()
	mux.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", bigRec.Code)
	}

	// Unsafe pull_request_url scheme rejected with 400.
	xssReview := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":           "job-xss",
		"kind":             "pr",
		"repository":       "acme/repo",
		"pull_request_url": "javascript:alert(1)",
		"status":           "completed",
	}, cookie, nil)
	if xssReview.Code != http.StatusBadRequest {
		t.Fatalf("javascript: URL status = %d, want 400", xssReview.Code)
	}

	// Invalid repository full_name rejected with 400.
	for _, badRepo := range []string{"../evil", "noslash", "a/b/c", "./repo", "owner/.."} {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
			"full_name": badRepo,
		}, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad repo %q status = %d, want 400", badRepo, rec.Code)
		}
	}
}

func TestUserAccountsRateLimiterAndCaps(t *testing.T) {
	// 1. Bounded map size on authRateLimiter prevents OOM DoS.
	limiter := newAuthRateLimiter(20, 15*time.Minute, 50)
	baseTime := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 200; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i)
		ok, _ := limiter.allow(ip, baseTime.Add(time.Duration(i)*time.Second))
		if !ok {
			t.Fatalf("fresh IP %s unexpectedly denied", ip)
		}
		if len(limiter.entries) > 50 {
			t.Fatalf("rate limiter map size = %d, exceeded cap 50", len(limiter.entries))
		}
	}

	// 2. Per-IP 20 attempts/15m limit returns 429 on 21st attempt.
	mux, svc := newTestUserAccountMux(t, "")
	svc.limiter = newAuthRateLimiter(3, 15*time.Minute, 100)
	for i := 0; i < 3; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]string{
			"email":    "nobody@example.com",
			"password": "",
		}, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i+1, rec.Code)
		}
	}
	rec429 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]string{
		"email":    "nobody@example.com",
		"password": "",
	}, nil, nil)
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("4th attempt status = %d, want 429", rec429.Code)
	}
	if rec429.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429")
	}

	// 3. Caps: 200 reviews, 100 repositories, 20 sessions per user.
	store, err := newUserAccountStore("")
	if err != nil {
		t.Fatalf("newUserAccountStore in-memory: %v", err)
	}
	user, firstToken, err := store.signup("caps@example.com", "caps-password-123", "Caps User", "team")
	if err != nil {
		t.Fatalf("signup: %v", err)
	}

	// Create 24 more sessions (total 25) -> oldest 5 evicted, newest 20 valid.
	tokens := []string{firstToken}
	now := time.Now().UTC()
	for i := 1; i < 25; i++ {
		store.now = func() time.Time { return now.Add(time.Duration(i) * time.Second) }
		store.mu.Lock()
		tok, err := store.createSessionLocked(user.ID, store.now())
		store.mu.Unlock()
		if err != nil {
			t.Fatalf("createSessionLocked #%d: %v", i, err)
		}
		tokens = append(tokens, tok)
	}
	if _, ok := store.authenticateSession(tokens[0]); ok {
		t.Fatalf("expected oldest session to be evicted once >20 sessions exist")
	}
	if _, ok := store.authenticateSession(tokens[len(tokens)-1]); !ok {
		t.Fatalf("expected newest session to remain valid")
	}

	// Upsert 205 reviews -> capped at 200 newest.
	for i := 0; i < 205; i++ {
		_, err := store.upsertReview(user.ID, UserReviewRecord{
			JobID:      fmt.Sprintf("job-%03d", i),
			Kind:       "diff",
			Repository: "acme/caps",
			Mode:       "review",
			Status:     "completed",
		})
		if err != nil {
			t.Fatalf("upsertReview #%d: %v", i, err)
		}
	}
	dash, err := store.getDashboard(user.ID)
	if err != nil {
		t.Fatalf("getDashboard: %v", err)
	}
	if len(dash.Reviews) != maxUserReviews {
		t.Fatalf("reviews len = %d, want %d", len(dash.Reviews), maxUserReviews)
	}
	if dash.Reviews[0].JobID != "job-204" {
		t.Fatalf("newest review = %q, want job-204", dash.Reviews[0].JobID)
	}

	// Add 100 repositories -> 101st fails with errUserRepositoryLimit.
	for i := 0; i < maxUserRepositories; i++ {
		if _, err := store.addRepository(user.ID, fmt.Sprintf("acme/repo-%d", i), "main", true); err != nil {
			t.Fatalf("addRepository #%d: %v", i, err)
		}
	}
	if _, err := store.addRepository(user.ID, "acme/repo-overflow", "main", true); err != errUserRepositoryLimit {
		t.Fatalf("101st repository error = %v, want errUserRepositoryLimit", err)
	}
}

func TestUserAccountsConcurrencyAndMainWiring(t *testing.T) {
	t.Setenv(userAccountsDirEnv, t.TempDir())
	auth, err := NewAuthorizer([]configuredPrincipal{{
		Token:     "test-token",
		Principal: Principal{ID: "p1", TenantID: "t1", Repository: "org/repo", Role: RoleOwner},
	}})
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}
	handler := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), auth)

	// Sign up one user via the main platform handler and run concurrent dashboard reads + review upserts.
	signupRec := doJSONRequest(t, handler, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "race@example.com",
		"password": "race-test-password",
	}, nil, nil)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("main handler signup status = %d, body = %s", signupRec.Code, signupRec.Body.String())
	}
	cookie := findSessionCookie(t, signupRec)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := doJSONRequest(t, handler, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
				"job_id":     fmt.Sprintf("concurrent-%d", idx),
				"kind":       "diff",
				"repository": "acme/race",
				"status":     "completed",
			}, cookie, nil)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent upsert #%d status = %d, body = %s", idx, rec.Code, rec.Body.String())
			}
			dashRec := doJSONRequest(t, handler, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookie, nil)
			if dashRec.Code != http.StatusOK {
				t.Errorf("concurrent dashboard #%d status = %d", idx, dashRec.Code)
			}
		}(i)
	}
	wg.Wait()
}

func blockFileWithNonEmptyDir(t *testing.T, target string) {
	t.Helper()
	_ = os.Remove(target)
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir blocker %s: %v", target, err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
}

func TestUserAccountsHardeningRegressions(t *testing.T) {
	// 1. Corrupt configured VERIFORGE_USERS_DIR must fail startup (never silently fall back to in-memory).
	t.Run("configured_dir_error_fails_closed", func(t *testing.T) {
		badDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(badDir, "accounts.json"), []byte("{not-valid-json"), 0o600); err != nil {
			t.Fatalf("write corrupt accounts.json: %v", err)
		}
		t.Setenv(userAccountsDirEnv, badDir)
		if _, err := newUserAccountServiceFromEnv(); err == nil {
			t.Fatalf("expected newUserAccountServiceFromEnv to return error for corrupt accounts.json")
		}

		auth, err := NewAuthorizer([]configuredPrincipal{{
			Token:     "test-token",
			Principal: Principal{ID: "p1", TenantID: "t1", Repository: "org/repo", Role: RoleOwner},
		}})
		if err != nil {
			t.Fatalf("NewAuthorizer: %v", err)
		}
		h := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), auth)
		rec := doJSONRequest(t, h, http.MethodGet, "http://veriforge.local/v1/auth/me", nil, nil, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("broken store /v1/auth/me status = %d, want 503", rec.Code)
		}
		assertNoStoreHeader(t, rec)
	})

	// 2. PATCH /v1/me/preferences rolls back BOTH account & dashboard state on either write failure.
	t.Run("preferences_rollback_on_persistence_failure", func(t *testing.T) {
		dir := t.TempDir()
		store, err := newUserAccountStore(dir)
		if err != nil {
			t.Fatalf("newUserAccountStore: %v", err)
		}
		user, _, err := store.signup("prefs-rb@example.com", "strong-password-1", "Original Name", "free")
		if err != nil {
			t.Fatalf("signup: %v", err)
		}

		// Case A: accounts.json write fails while both display_name and preferences are patched.
		accountsPath := filepath.Join(dir, "accounts.json")
		origAccountsBytes, err := os.ReadFile(accountsPath)
		if err != nil {
			t.Fatalf("read accounts.json: %v", err)
		}
		blockFileWithNonEmptyDir(t, accountsPath)

		newName := "Should Rollback"
		newSev := "critical"
		if _, _, err := store.updatePreferences(user.ID, preferencesPatch{
			DisplayName:       &newName,
			SeverityThreshold: &newSev,
		}); err == nil {
			t.Fatalf("expected updatePreferences error when accounts.json is blocked")
		}
		dash, err := store.getDashboard(user.ID)
		if err != nil {
			t.Fatalf("getDashboard after Case A: %v", err)
		}
		if dash.User.DisplayName != "Original Name" || dash.Preferences.SeverityThreshold != "medium" {
			t.Fatalf("in-memory state diverged after accounts.json failure: user=%+v prefs=%+v", dash.User, dash.Preferences)
		}

		// Restore accounts.json for Case B.
		if err := os.RemoveAll(accountsPath); err != nil {
			t.Fatalf("remove accounts blocker: %v", err)
		}
		if err := os.WriteFile(accountsPath, origAccountsBytes, 0o600); err != nil {
			t.Fatalf("restore accounts.json: %v", err)
		}

		// Case B: dashboard.json write fails AFTER accounts.json succeeds -> both memory & accounts.json roll back.
		dashPath, err := store.tenantDashboardPath(user.ID)
		if err != nil {
			t.Fatalf("tenantDashboardPath: %v", err)
		}
		blockFileWithNonEmptyDir(t, dashPath)

		if _, _, err := store.updatePreferences(user.ID, preferencesPatch{
			DisplayName:       &newName,
			SeverityThreshold: &newSev,
		}); err == nil {
			t.Fatalf("expected updatePreferences error when dashboard.json is blocked")
		}
		// Reload fresh store from disk to verify accounts.json rolled back cleanly on disk too.
		reloaded, err := newUserAccountStore(dir)
		if err != nil {
			t.Fatalf("reload store: %v", err)
		}
		if reloaded.accountsByID[user.ID].DisplayName != "Original Name" {
			t.Fatalf("persisted display_name = %q, want %q after rollback", reloaded.accountsByID[user.ID].DisplayName, "Original Name")
		}
		if store.dashboards[user.ID].Preferences.SeverityThreshold != "medium" {
			t.Fatalf("in-memory severity_threshold = %q, want medium after rollback", store.dashboards[user.ID].Preferences.SeverityThreshold)
		}
	})

	// 3. Signup rolls back account & tenant dashboard cleanly if session creation fails.
	t.Run("signup_rolls_back_on_session_failure", func(t *testing.T) {
		dir := t.TempDir()
		store, err := newUserAccountStore(dir)
		if err != nil {
			t.Fatalf("newUserAccountStore: %v", err)
		}
		sessionsPath := filepath.Join(dir, "sessions.json")
		blockFileWithNonEmptyDir(t, sessionsPath)

		if _, _, err := store.signup("rollback@example.com", "strong-password-1", "Rollback User", "free"); err == nil {
			t.Fatalf("expected signup error when sessions.json is blocked")
		}
		if len(store.accountsByID) != 0 || len(store.emailToID) != 0 || len(store.dashboards) != 0 {
			t.Fatalf("signup left partial in-memory state: accounts=%d emails=%d dashboards=%d", len(store.accountsByID), len(store.emailToID), len(store.dashboards))
		}
		entries, err := os.ReadDir(filepath.Join(dir, "tenants"))
		if err != nil {
			t.Fatalf("readdir tenants: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("signup rollback left tenant directories behind: %d", len(entries))
		}

		// Unblock sessions.json and verify the same email can now sign up cleanly.
		if err := os.RemoveAll(sessionsPath); err != nil {
			t.Fatalf("remove sessions blocker: %v", err)
		}
		if _, _, err := store.signup("rollback@example.com", "strong-password-1", "Rollback User", "free"); err != nil {
			t.Fatalf("retry signup after rollback failed: %v", err)
		}
	})

	// 4. Logout returns HTTP 500 when session revocation persistence fails.
	t.Run("logout_returns_500_on_persistence_failure", func(t *testing.T) {
		dir := t.TempDir()
		mux, _ := newTestUserAccountMux(t, dir)
		signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
			"email":    "logout-err@example.com",
			"password": "strong-password-1",
		}, nil, nil)
		if signupRec.Code != http.StatusCreated {
			t.Fatalf("signup status = %d", signupRec.Code)
		}
		cookie := findSessionCookie(t, signupRec)

		blockFileWithNonEmptyDir(t, filepath.Join(dir, "sessions.json"))

		logoutReq := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/auth/logout", nil)
		logoutReq.AddCookie(cookie)
		logoutRec := httptest.NewRecorder()
		mux.ServeHTTP(logoutRec, logoutReq)
		if logoutRec.Code != http.StatusInternalServerError {
			t.Fatalf("logout persistence failure status = %d, want 500", logoutRec.Code)
		}
		assertNoStoreHeader(t, logoutRec)
		// Session remains valid in memory to match unrevoked disk state.
		meRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/auth/me", nil, cookie, nil)
		if !strings.Contains(meRec.Body.String(), `"authenticated":true`) {
			t.Fatalf("expected session to remain intact after failed revocation, got %s", meRec.Body.String())
		}
	})

	// 5. Strict JSON decoding rejects unknown fields and trailing tokens.
	t.Run("strict_json_decoding", func(t *testing.T) {
		mux, _ := newTestUserAccountMux(t, "")
		unknownReq := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/auth/signup",
			strings.NewReader(`{"email":"strict@example.com","password":"strong-password-1","is_admin":true}`))
		unknownReq.Header.Set("Content-Type", "application/json")
		unknownRec := httptest.NewRecorder()
		mux.ServeHTTP(unknownRec, unknownReq)
		if unknownRec.Code != http.StatusBadRequest {
			t.Fatalf("unknown JSON field status = %d, want 400", unknownRec.Code)
		}

		trailingReq := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/auth/login",
			strings.NewReader(`{"email":"strict@example.com","password":"strong-password-1"}{"extra":1}`))
		trailingReq.Header.Set("Content-Type", "application/json")
		trailingRec := httptest.NewRecorder()
		mux.ServeHTTP(trailingRec, trailingReq)
		if trailingRec.Code != http.StatusBadRequest {
			t.Fatalf("trailing JSON token status = %d, want 400", trailingRec.Code)
		}
	})

	// 6. UTF-8 BOM stripping when loading accounts.json, sessions.json, and dashboard.json.
	t.Run("utf8_bom_stripped_on_disk_load", func(t *testing.T) {
		dir := t.TempDir()
		store1, err := newUserAccountStore(dir)
		if err != nil {
			t.Fatalf("newUserAccountStore: %v", err)
		}
		user, token, err := store1.signup("bom@example.com", "strong-password-1", "BOM User", "pro")
		if err != nil {
			t.Fatalf("signup: %v", err)
		}
		if _, err := store1.addRepository(user.ID, "acme/bom-repo", "main", true); err != nil {
			t.Fatalf("addRepository: %v", err)
		}

		bom := []byte{0xEF, 0xBB, 0xBF}
		for _, p := range []string{
			filepath.Join(dir, "accounts.json"),
			filepath.Join(dir, "sessions.json"),
			filepath.Join(dir, "tenants", user.ID, "dashboard.json"),
		} {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("read %s: %v", p, err)
			}
			if err := os.WriteFile(p, append(append([]byte(nil), bom...), raw...), 0o600); err != nil {
				t.Fatalf("write BOM %s: %v", p, err)
			}
		}

		store2, err := newUserAccountStore(dir)
		if err != nil {
			t.Fatalf("reload store with UTF-8 BOM files failed: %v", err)
		}
		if _, ok := store2.authenticateSession(token); !ok {
			t.Fatalf("failed to authenticate session from BOM-prefixed sessions.json")
		}
		dash, err := store2.getDashboard(user.ID)
		if err != nil {
			t.Fatalf("getDashboard from BOM-prefixed dashboard.json failed: %v", err)
		}
		if len(dash.Repositories) != 1 || dash.Repositories[0].FullName != "acme/bom-repo" {
			t.Fatalf("unexpected dashboard repos after BOM load: %+v", dash.Repositories)
		}
	})
}
