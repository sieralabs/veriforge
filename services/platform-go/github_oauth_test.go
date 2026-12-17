package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockGitHubState struct {
	mu             sync.Mutex
	tokenStatus    int
	tokenResp      map[string]any
	userStatus     int
	userResp       map[string]any
	emailsStatus   int
	emailsResp     []githubEmailRecord
	lastTokenForm  url.Values
	lastUserAuth   string
	lastEmailsAuth string
	lastUserAgent  string
}

func newMockGitHubServer(t *testing.T, state *mockGitHubState) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/oauth/access_token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			state.lastTokenForm = r.PostForm
			state.lastUserAgent = r.Header.Get("User-Agent")
			status := state.tokenStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(state.tokenResp)
		case "/user":
			state.lastUserAuth = r.Header.Get("Authorization")
			state.lastUserAgent = r.Header.Get("User-Agent")
			status := state.userStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(state.userResp)
		case "/user/emails":
			state.lastEmailsAuth = r.Header.Get("Authorization")
			state.lastUserAgent = r.Header.Get("User-Agent")
			status := state.emailsStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(state.emailsResp)
		default:
			http.NotFound(w, r)
		}
	}))
}

func newTestGitHubOAuthMux(t *testing.T, dir string, cfg githubOAuthConfig) (*http.ServeMux, *userAccountService) {
	t.Helper()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore(%q): %v", dir, err)
	}
	svc := newUserAccountService(store)
	svc.githubOAuth = newGitHubOAuthService(cfg)
	mux := http.NewServeMux()
	svc.registerRoutes(mux)
	return mux, svc
}

func findCookieByName(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func performGitHubStart(t *testing.T, mux http.Handler, rawTarget string, headers map[string]string) (*httptest.ResponseRecorder, *http.Cookie, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, rawTarget, nil)
	req.RemoteAddr = "203.0.113.55:12345"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assertNoStoreHeader(t, rec)

	stateCookie := findCookieByName(rec, githubOAuthStateCookieName)
	var stateParam string
	if loc := rec.Header().Get("Location"); loc != "" {
		if u, err := url.Parse(loc); err == nil {
			stateParam = u.Query().Get("state")
		}
	}
	return rec, stateCookie, stateParam
}

func performGitHubCallback(t *testing.T, mux http.Handler, rawTarget string, stateCookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, rawTarget, nil)
	req.RemoteAddr = "203.0.113.55:12345"
	if stateCookie != nil {
		req.AddCookie(stateCookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assertNoStoreHeader(t, rec)
	return rec
}

func assertStateCookieCleared(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	c := findCookieByName(rec, githubOAuthStateCookieName)
	if c == nil {
		t.Fatalf("expected %s clear cookie in Set-Cookie headers", githubOAuthStateCookieName)
	}
	if c.MaxAge != -1 {
		t.Fatalf("expected state cookie MaxAge=-1, got %d", c.MaxAge)
	}
	if c.Path != githubOAuthCallbackPath {
		t.Fatalf("expected state cookie Path=%q, got %q", githubOAuthCallbackPath, c.Path)
	}
}

func TestGitHubOAuthProvidersEndpoint(t *testing.T) {
	dir := t.TempDir()

	// Unconfigured -> github: false
	muxOff, _ := newTestGitHubOAuthMux(t, dir, githubOAuthConfig{})
	rec := doJSONRequest(t, muxOff, http.MethodGet, "http://veriforge.local/v1/auth/providers", nil, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/auth/providers status=%d, want 200", rec.Code)
	}
	assertNoStoreHeader(t, rec)
	var body struct {
		GitHub        bool   `json:"github"`
		EmailProvider string `json:"email_provider"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal providers: %v", err)
	}
	if body.GitHub {
		t.Fatalf("expected github=false when unconfigured")
	}
	if body.EmailProvider == "" {
		t.Fatalf("expected email_provider to be populated")
	}

	// Only client ID set (missing secret) -> still false
	muxHalf, _ := newTestGitHubOAuthMux(t, dir, githubOAuthConfig{ClientID: "cid-only"})
	recHalf := doJSONRequest(t, muxHalf, http.MethodGet, "http://veriforge.local/v1/auth/providers", nil, nil, nil)
	body.GitHub = false
	body.EmailProvider = ""
	if err := json.Unmarshal(recHalf.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal half providers: %v", err)
	}
	if body.GitHub {
		t.Fatalf("expected github=false when client secret is missing")
	}

	// Start when unconfigured -> 302 to /login?error=github_not_configured
	startRec, _, _ := performGitHubStart(t, muxOff, "http://veriforge.local/v1/auth/github/start", nil)
	if startRec.Code != http.StatusFound {
		t.Fatalf("start unconfigured status=%d, want 302", startRec.Code)
	}
	if got := startRec.Header().Get("Location"); got != "/login?error=github_not_configured" {
		t.Fatalf("start unconfigured Location=%q, want /login?error=github_not_configured", got)
	}

	// Configured -> github: true
	muxOn, _ := newTestGitHubOAuthMux(t, dir, githubOAuthConfig{
		ClientID:     "gh-client-id",
		ClientSecret: "gh-client-secret",
	})
	recOn := doJSONRequest(t, muxOn, http.MethodGet, "http://veriforge.local/v1/auth/providers", nil, nil, nil)
	assertNoStoreHeader(t, recOn)
	body.GitHub = false
	body.EmailProvider = ""
	if err := json.Unmarshal(recOn.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal providers: %v", err)
	}
	if !body.GitHub {
		t.Fatalf("expected github=true when both client id and secret are set")
	}
	if body.EmailProvider == "" {
		t.Fatalf("expected email_provider to be populated")
	}
}

func TestGitHubOAuthHappyPathAndIsolation(t *testing.T) {
	dir := t.TempDir()
	mockState := &mockGitHubState{
		tokenResp: map[string]any{
			"access_token": "gho_secret_token_never_log_me",
			"token_type":   "bearer",
			"scope":        "read:user,user:email",
		},
		userResp: map[string]any{
			"id":         int64(424242),
			"login":      "octo-alice",
			"name":       "Alice Octocat",
			"avatar_url": "https://avatars.githubusercontent.com/u/424242?v=4",
			"email":      "untrusted-public-email@example.com",
		},
		emailsResp: []githubEmailRecord{
			{Email: "unverified@example.com", Primary: false, Verified: false},
			{Email: "Alice.Verified@Example.COM", Primary: true, Verified: true},
		},
	}
	ghSrv := newMockGitHubServer(t, mockState)
	defer ghSrv.Close()

	cfg := githubOAuthConfig{
		ClientID:     "cid_test_123",
		ClientSecret: "csec_never_log_me_456",
		RedirectURI:  "https://veriforge.sieralabs.com/v1/auth/github/callback",
		AuthorizeURL: ghSrv.URL + "/login/oauth/authorize",
		TokenURL:     ghSrv.URL + "/login/oauth/access_token",
		APIBaseURL:   ghSrv.URL,
	}
	mux, _ := newTestGitHubOAuthMux(t, dir, cfg)

	// Step 1: Start OAuth flow with plan=pro and safe next path.
	startRec, stateCookie, stateParam := performGitHubStart(
		t,
		mux,
		"http://veriforge.sieralabs.com/v1/auth/github/start?plan=pro&next=%2Fdashboard%3Ftab%3Drepos",
		map[string]string{"X-Forwarded-Proto": "https"},
	)
	if startRec.Code != http.StatusFound {
		t.Fatalf("start status=%d, want 302", startRec.Code)
	}
	if stateCookie == nil || stateParam == "" || stateCookie.Value != stateParam {
		t.Fatalf("expected matching state cookie and query state")
	}
	if !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode || stateCookie.Path != githubOAuthCallbackPath || stateCookie.MaxAge != 600 {
		t.Fatalf("unexpected state cookie flags: %+v", stateCookie)
	}
	locURL, err := url.Parse(startRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect Location: %v", err)
	}
	if got := locURL.Query().Get("client_id"); got != "cid_test_123" {
		t.Fatalf("client_id=%q, want cid_test_123", got)
	}
	if got := locURL.Query().Get("redirect_uri"); got != "https://veriforge.sieralabs.com/v1/auth/github/callback" {
		t.Fatalf("redirect_uri=%q", got)
	}
	if got := locURL.Query().Get("scope"); got != "read:user user:email" {
		t.Fatalf("scope=%q, want 'read:user user:email'", got)
	}

	// Capture log output to assert no secrets leak.
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	// Step 2: Callback exchanges code and sets veriforge_session cookie.
	cbURL := "http://veriforge.sieralabs.com/v1/auth/github/callback?code=code_secret_789&state=" + url.QueryEscape(stateParam)
	cbRec := performGitHubCallback(t, mux, cbURL, stateCookie, map[string]string{"X-Forwarded-Proto": "https"})
	if cbRec.Code != http.StatusFound {
		t.Fatalf("callback status=%d, want 302 (loc=%q)", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if got := cbRec.Header().Get("Location"); got != "/dashboard?tab=repos" {
		t.Fatalf("callback Location=%q, want /dashboard?tab=repos", got)
	}
	assertStateCookieCleared(t, cbRec)

	sessCookie := findSessionCookie(t, cbRec)
	if !sessCookie.HttpOnly || !sessCookie.Secure || sessCookie.SameSite != http.SameSiteLaxMode || sessCookie.Path != "/" || sessCookie.MaxAge != sessionCookieMaxAge {
		t.Fatalf("unexpected session cookie flags: %+v", sessCookie)
	}

	// Verify outbound requests to GitHub mock.
	mockState.mu.Lock()
	if mockState.lastTokenForm.Get("code") != "code_secret_789" || mockState.lastTokenForm.Get("client_secret") != "csec_never_log_me_456" {
		t.Fatalf("unexpected token exchange form: %v", mockState.lastTokenForm)
	}
	if mockState.lastUserAuth != "Bearer gho_secret_token_never_log_me" || mockState.lastEmailsAuth != "Bearer gho_secret_token_never_log_me" {
		t.Fatalf("unexpected bearer auth headers: user=%q emails=%q", mockState.lastUserAuth, mockState.lastEmailsAuth)
	}
	if mockState.lastUserAgent != "Veriforge-OAuth" {
		t.Fatalf("User-Agent=%q, want Veriforge-OAuth", mockState.lastUserAgent)
	}
	mockState.mu.Unlock()

	// Step 3: Authenticated /v1/me/dashboard returns isolated dashboard with GitHub metadata and NO internal github_id.
	dashRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.sieralabs.com/v1/me/dashboard", nil, sessCookie, nil)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/dashboard status=%d, body=%s", dashRec.Code, dashRec.Body.String())
	}
	if strings.Contains(dashRec.Body.String(), "github_id") || strings.Contains(dashRec.Body.String(), "password_hash") {
		t.Fatalf("dashboard response leaked internal fields: %s", dashRec.Body.String())
	}
	var dash UserDashboardResponse
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dash); err != nil {
		t.Fatalf("unmarshal dashboard: %v", err)
	}
	if !userIDPattern.MatchString(dash.User.ID) {
		t.Fatalf("unexpected user ID: %q", dash.User.ID)
	}
	if dash.User.Email != "alice.verified@example.com" {
		t.Fatalf("email=%q, want alice.verified@example.com (from /user/emails, not /user)", dash.User.Email)
	}
	if dash.User.GitHubLogin != "octo-alice" {
		t.Fatalf("github_login=%q, want octo-alice", dash.User.GitHubLogin)
	}
	if dash.User.AvatarURL != "https://avatars.githubusercontent.com/u/424242?v=4" {
		t.Fatalf("avatar_url=%q", dash.User.AvatarURL)
	}
	if dash.User.AuthProvider != "github" {
		t.Fatalf("auth_provider=%q, want github", dash.User.AuthProvider)
	}
	if dash.User.Plan != "pro" {
		t.Fatalf("plan=%q, want pro", dash.User.Plan)
	}

	// Add a review to Alice's isolated dashboard.
	revRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.sieralabs.com/v1/me/reviews", map[string]any{
		"job_id":     "job_alice_1",
		"kind":       "pr",
		"repository": "octo-alice/veriforge",
		"mode":       "review",
		"status":     "completed",
	}, sessCookie, nil)
	if revRec.Code != http.StatusOK {
		t.Fatalf("upsert review status=%d, body=%s", revRec.Code, revRec.Body.String())
	}

	// Step 4: GitHub-only user CANNOT log in via email/password endpoint.
	for _, pw := range []string{"", "any-password-123"} {
		pwRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.sieralabs.com/v1/auth/login", map[string]string{
			"email":    "alice.verified@example.com",
			"password": pw,
		}, nil, nil)
		if pwRec.Code != http.StatusUnauthorized {
			t.Fatalf("GitHub-only password login with pw=%q returned %d, want 401", pw, pwRec.Code)
		}
	}

	// Step 5: Re-login as same github_id with changed email, name, login, and avatar -> reuses SAME isolated dashboard!
	mockState.mu.Lock()
	mockState.userResp = map[string]any{
		"id":         int64(424242),
		"login":      "octo-alice-renamed",
		"name":       "Alice Renamed",
		"avatar_url": "https://avatars.githubusercontent.com/u/424242?v=5",
	}
	mockState.emailsResp = []githubEmailRecord{
		{Email: "new-github-email@example.com", Primary: true, Verified: true},
	}
	mockState.mu.Unlock()

	_, sc2, sp2 := performGitHubStart(t, mux, "http://veriforge.sieralabs.com/v1/auth/github/start", nil)
	cbRec2 := performGitHubCallback(t, mux, "http://veriforge.sieralabs.com/v1/auth/github/callback?code=code_2&state="+url.QueryEscape(sp2), sc2, nil)
	if cbRec2.Code != http.StatusFound || cbRec2.Header().Get("Location") != "/dashboard" {
		t.Fatalf("re-login callback status=%d loc=%q", cbRec2.Code, cbRec2.Header().Get("Location"))
	}
	sessCookie2 := findSessionCookie(t, cbRec2)

	dashRec2 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.sieralabs.com/v1/me/dashboard", nil, sessCookie2, nil)
	var dash2 UserDashboardResponse
	if err := json.Unmarshal(dashRec2.Body.Bytes(), &dash2); err != nil {
		t.Fatalf("unmarshal dashboard 2: %v", err)
	}
	if dash2.User.ID != dash.User.ID {
		t.Fatalf("re-login created different user %q, want same %q", dash2.User.ID, dash.User.ID)
	}
	if dash2.User.GitHubLogin != "octo-alice-renamed" {
		t.Fatalf("expected updated github_login, got %q", dash2.User.GitHubLogin)
	}
	if dash2.User.AvatarURL != "https://avatars.githubusercontent.com/u/424242?v=5" {
		t.Fatalf("expected updated avatar_url, got %q", dash2.User.AvatarURL)
	}
	if len(dash2.Reviews) != 1 || dash2.Reviews[0].JobID != "job_alice_1" {
		t.Fatalf("expected existing isolated dashboard review to persist, got %+v", dash2.Reviews)
	}

	// Step 6: Second GitHub user gets a completely isolated dashboard.
	mockState.mu.Lock()
	mockState.userResp = map[string]any{
		"id":         int64(999001),
		"login":      "octo-bob",
		"name":       "Bob Builder",
		"avatar_url": "https://avatars.githubusercontent.com/u/999001?v=4",
	}
	mockState.emailsResp = []githubEmailRecord{
		{Email: "bob@example.com", Primary: false, Verified: true},
	}
	mockState.mu.Unlock()

	_, scBob, spBob := performGitHubStart(t, mux, "http://veriforge.sieralabs.com/v1/auth/github/start", nil)
	cbBob := performGitHubCallback(t, mux, "http://veriforge.sieralabs.com/v1/auth/github/callback?code=code_bob&state="+url.QueryEscape(spBob), scBob, nil)
	sessBob := findSessionCookie(t, cbBob)
	dashBobRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.sieralabs.com/v1/me/dashboard", nil, sessBob, nil)
	var dashBob UserDashboardResponse
	_ = json.Unmarshal(dashBobRec.Body.Bytes(), &dashBob)
	if dashBob.User.ID == dash.User.ID {
		t.Fatalf("expected distinct user ID for Bob")
	}
	if len(dashBob.Reviews) != 0 {
		t.Fatalf("Bob must not see Alice's reviews, got %+v", dashBob.Reviews)
	}

	// Assert no secrets were ever logged.
	logs := logBuf.String()
	for _, secret := range []string{"gho_secret_token_never_log_me", "csec_never_log_me_456", "code_secret_789"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("secret %q leaked into logs: %s", secret, logs)
		}
	}
}

func TestGitHubOAuthVerifiedEmailLinkingAndConflict(t *testing.T) {
	dir := t.TempDir()
	mockState := &mockGitHubState{
		tokenResp: map[string]any{"access_token": "gho_link_token"},
		userResp: map[string]any{
			"id":         int64(777111),
			"login":      "linked-carol",
			"name":       "Carol GitHub",
			"avatar_url": "https://avatars.githubusercontent.com/u/777111?v=4",
		},
		emailsResp: []githubEmailRecord{
			{Email: "unverified-primary@example.com", Primary: true, Verified: false},
			{Email: "CAROL@example.com", Primary: false, Verified: true},
		},
	}
	ghSrv := newMockGitHubServer(t, mockState)
	defer ghSrv.Close()

	cfg := githubOAuthConfig{
		ClientID:     "cid_link",
		ClientSecret: "csec_link",
		AuthorizeURL: ghSrv.URL + "/login/oauth/authorize",
		TokenURL:     ghSrv.URL + "/login/oauth/access_token",
		APIBaseURL:   ghSrv.URL,
	}
	mux, _ := newTestGitHubOAuthMux(t, dir, cfg)

	// 1. Carol signs up via email/password and stores a private review.
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]string{
		"email":        "carol@example.com",
		"password":     "CorrectHorseBattery99!",
		"display_name": "Carol Password",
	}, nil, nil)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status=%d body=%s", signupRec.Code, signupRec.Body.String())
	}
	pwCookie := findSessionCookie(t, signupRec)
	var signupBody struct {
		User UserProfile `json:"user"`
	}
	_ = json.Unmarshal(signupRec.Body.Bytes(), &signupBody)

	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":     "job_carol_pw",
		"kind":       "diff",
		"repository": "carol/app",
		"mode":       "review",
		"status":     "completed",
	}, pwCookie, nil)

	// 2. Carol signs in via GitHub with verified email matching her existing account -> links & lands in same dashboard!
	_, sc, sp := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	cbRec := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=code_carol&state="+url.QueryEscape(sp), sc, nil)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/dashboard" {
		t.Fatalf("link callback status=%d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	ghCookie := findSessionCookie(t, cbRec)

	dashRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, ghCookie, nil)
	var dash UserDashboardResponse
	_ = json.Unmarshal(dashRec.Body.Bytes(), &dash)
	if dash.User.ID != signupBody.User.ID {
		t.Fatalf("expected GitHub link to reuse existing user %q, got %q", signupBody.User.ID, dash.User.ID)
	}
	if dash.User.GitHubLogin != "linked-carol" || dash.User.AvatarURL != "https://avatars.githubusercontent.com/u/777111?v=4" {
		t.Fatalf("expected linked github metadata, got %+v", dash.User)
	}
	if len(dash.Reviews) != 1 || dash.Reviews[0].JobID != "job_carol_pw" {
		t.Fatalf("expected Carol's pre-existing review in linked dashboard, got %+v", dash.Reviews)
	}

	// 3. Carol can STILL sign in with her password after linking GitHub.
	loginRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]string{
		"email":    "carol@example.com",
		"password": "CorrectHorseBattery99!",
	}, nil, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected password login to keep working after GitHub link, got %d", loginRec.Code)
	}

	// 4. A DIFFERENT github_id claiming carol@example.com must fail closed and NOT overwrite the link.
	mockState.mu.Lock()
	mockState.userResp = map[string]any{
		"id":         int64(888222),
		"login":      "imposter-carol",
		"name":       "Imposter",
		"avatar_url": "https://avatars.githubusercontent.com/u/888222?v=4",
	}
	mockState.mu.Unlock()
	_, scBad, spBad := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	cbBad := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=code_bad&state="+url.QueryEscape(spBad), scBad, nil)
	if cbBad.Code != http.StatusFound || cbBad.Header().Get("Location") != "/login?error=github_oauth_failed" {
		t.Fatalf("expected conflict failure redirect, got %d loc=%q", cbBad.Code, cbBad.Header().Get("Location"))
	}
	if findCookieByName(cbBad, sessionCookieName) != nil {
		t.Fatalf("conflict must not set session cookie")
	}
}

func TestGitHubOAuthSecurityGuards(t *testing.T) {
	dir := t.TempDir()
	mockState := &mockGitHubState{
		tokenResp: map[string]any{"access_token": "gho_guard_token"},
		userResp: map[string]any{
			"id":         int64(555001),
			"login":      "guard-user",
			"name":       "Guard User",
			"avatar_url": "http://insecure.example.com/evil.png", // must be stripped!
		},
		emailsResp: []githubEmailRecord{
			{Email: "victim@example.com", Primary: true, Verified: false},
		},
	}
	ghSrv := newMockGitHubServer(t, mockState)
	defer ghSrv.Close()

	cfg := githubOAuthConfig{
		ClientID:     "cid_guard",
		ClientSecret: "csec_guard",
		AuthorizeURL: ghSrv.URL + "/login/oauth/authorize",
		TokenURL:     ghSrv.URL + "/login/oauth/access_token",
		APIBaseURL:   ghSrv.URL,
	}
	mux, svc := newTestGitHubOAuthMux(t, dir, cfg)
	// Raise rate limit for this security matrix test (rate limiting is tested separately).
	svc.limiter = newAuthRateLimiter(100, 15*time.Minute, 1000)

	// 1. Unverified email MUST be rejected with /login?error=github_email_unverified and never hijack an existing account.
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]string{
		"email":    "victim@example.com",
		"password": "VictimPassword123!",
	}, nil, nil)

	_, sc1, sp1 := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	cb1 := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=c1&state="+url.QueryEscape(sp1), sc1, nil)
	if cb1.Code != http.StatusFound || cb1.Header().Get("Location") != "/login?error=github_email_unverified" {
		t.Fatalf("unverified email got status=%d loc=%q, want /login?error=github_email_unverified", cb1.Code, cb1.Header().Get("Location"))
	}
	assertStateCookieCleared(t, cb1)
	if findCookieByName(cb1, sessionCookieName) != nil {
		t.Fatalf("unverified email must not issue session cookie")
	}

	// 2. State replay (single-use) MUST fail with /login?error=github_state_invalid.
	cbReplay := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=c1&state="+url.QueryEscape(sp1), sc1, nil)
	if cbReplay.Code != http.StatusFound || cbReplay.Header().Get("Location") != "/login?error=github_state_invalid" {
		t.Fatalf("state replay got status=%d loc=%q, want /login?error=github_state_invalid", cbReplay.Code, cbReplay.Header().Get("Location"))
	}
	assertStateCookieCleared(t, cbReplay)

	// 3. State mismatch (query != cookie, missing cookie) -> /login?error=github_state_invalid.
	_, scMismatch, spMismatch := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	cbMismatch := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=c2&state=wrong-state", scMismatch, nil)
	if cbMismatch.Code != http.StatusFound || cbMismatch.Header().Get("Location") != "/login?error=github_state_invalid" {
		t.Fatalf("state mismatch got status=%d loc=%q", cbMismatch.Code, cbMismatch.Header().Get("Location"))
	}
	cbNoCookie := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=c2&state="+url.QueryEscape(spMismatch), nil, nil)
	if cbNoCookie.Code != http.StatusFound || cbNoCookie.Header().Get("Location") != "/login?error=github_state_invalid" {
		t.Fatalf("missing cookie got status=%d loc=%q", cbNoCookie.Code, cbNoCookie.Header().Get("Location"))
	}

	// 4. Expired state (>10m) -> /login?error=github_state_invalid.
	baseNow := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return baseNow }
	_, scExp, spExp := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	svc.now = func() time.Time { return baseNow.Add(11 * time.Minute) }
	cbExp := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=c3&state="+url.QueryEscape(spExp), scExp, nil)
	if cbExp.Code != http.StatusFound || cbExp.Header().Get("Location") != "/login?error=github_state_invalid" {
		t.Fatalf("expired state got status=%d loc=%q", cbExp.Code, cbExp.Header().Get("Location"))
	}
	svc.now = func() time.Time { return time.Now().UTC() }

	// 5. GitHub access_denied -> /login?error=github_cancelled & clears cookie.
	_, scCancel, spCancel := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	cbCancel := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?error=access_denied&state="+url.QueryEscape(spCancel), scCancel, nil)
	if cbCancel.Code != http.StatusFound || cbCancel.Header().Get("Location") != "/login?error=github_cancelled" {
		t.Fatalf("access_denied got status=%d loc=%q", cbCancel.Code, cbCancel.Header().Get("Location"))
	}
	assertStateCookieCleared(t, cbCancel)

	// 6. Open redirect neutralization + untrusted avatar_url stripped.
	mockState.mu.Lock()
	mockState.emailsResp = []githubEmailRecord{
		{Email: "guard-verified@example.com", Primary: true, Verified: true},
	}
	mockState.mu.Unlock()

	maliciousNexts := []string{
		"https://evil.com",
		"//evil.com/phish",
		"/\\evil.com",
		"javascript:alert(1)",
		"/dashboard\r\nSet-Cookie: evil=1",
		"/" + strings.Repeat("a", 300),
	}
	for _, badNext := range maliciousNexts {
		startURL := "http://veriforge.local/v1/auth/github/start?next=" + url.QueryEscape(badNext)
		_, scN, spN := performGitHubStart(t, mux, startURL, nil)
		cbN := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?code=c_next&state="+url.QueryEscape(spN), scN, nil)
		if cbN.Code != http.StatusFound || cbN.Header().Get("Location") != "/dashboard" {
			t.Fatalf("next=%q redirected to %q (status=%d), want /dashboard", badNext, cbN.Header().Get("Location"), cbN.Code)
		}
		sess := findSessionCookie(t, cbN)
		meRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/auth/me", nil, sess, nil)
		var meResp struct {
			User UserProfile `json:"user"`
		}
		_ = json.Unmarshal(meRec.Body.Bytes(), &meResp)
		if meResp.User.AvatarURL != "" {
			t.Fatalf("untrusted http avatar_url should be blank, got %q", meResp.User.AvatarURL)
		}
	}

	// 7. Derived redirect_uri when RedirectURI config is empty uses scheme + r.Host.
	startDerived, _, _ := performGitHubStart(t, mux, "http://veriforge.example.com/v1/auth/github/start", map[string]string{
		"X-Forwarded-Proto": "https",
	})
	locDerived, _ := url.Parse(startDerived.Header().Get("Location"))
	if got := locDerived.Query().Get("redirect_uri"); got != "https://veriforge.example.com/v1/auth/github/callback" {
		t.Fatalf("derived redirect_uri=%q, want https://veriforge.example.com/v1/auth/github/callback", got)
	}
}

func TestGitHubOAuthRestartPersistenceAndRollback(t *testing.T) {
	dir := t.TempDir()
	mockState := &mockGitHubState{
		tokenResp: map[string]any{"access_token": "gho_persist_token"},
		userResp: map[string]any{
			"id":         int64(314159),
			"login":      "pi-dev",
			"name":       "Pi Developer",
			"avatar_url": "https://avatars.githubusercontent.com/u/314159?v=4",
		},
		emailsResp: []githubEmailRecord{
			{Email: "pi@example.com", Primary: true, Verified: true},
		},
	}
	ghSrv := newMockGitHubServer(t, mockState)
	defer ghSrv.Close()

	cfg := githubOAuthConfig{
		ClientID:     "cid_persist",
		ClientSecret: "csec_persist",
		AuthorizeURL: ghSrv.URL + "/login/oauth/authorize",
		TokenURL:     ghSrv.URL + "/login/oauth/access_token",
		APIBaseURL:   ghSrv.URL,
	}

	// Instance 1: sign in via GitHub and record a repository.
	mux1, _ := newTestGitHubOAuthMux(t, dir, cfg)
	_, sc1, sp1 := performGitHubStart(t, mux1, "http://veriforge.local/v1/auth/github/start?plan=team", nil)
	cb1 := performGitHubCallback(t, mux1, "http://veriforge.local/v1/auth/github/callback?code=c_p1&state="+url.QueryEscape(sp1), sc1, nil)
	sess1 := findSessionCookie(t, cb1)

	addRepoRec := doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name": "pi-dev/veriforge-demo",
	}, sess1, nil)
	if addRepoRec.Code != http.StatusCreated {
		t.Fatalf("add repo status=%d body=%s", addRepoRec.Code, addRepoRec.Body.String())
	}
	dash1Rec := doJSONRequest(t, mux1, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, sess1, nil)
	var dash1 UserDashboardResponse
	_ = json.Unmarshal(dash1Rec.Body.Bytes(), &dash1)

	// Instance 2 (simulated server restart from same dir): existing session still valid & github_id index restored!
	mux2, svc2 := newTestGitHubOAuthMux(t, dir, cfg)
	dash2Rec := doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, sess1, nil)
	if dash2Rec.Code != http.StatusOK {
		t.Fatalf("post-restart dashboard status=%d", dash2Rec.Code)
	}
	var dash2 UserDashboardResponse
	_ = json.Unmarshal(dash2Rec.Body.Bytes(), &dash2)
	if dash2.User.ID != dash1.User.ID || dash2.User.GitHubLogin != "pi-dev" || dash2.User.AvatarURL != "https://avatars.githubusercontent.com/u/314159?v=4" || dash2.User.AuthProvider != "github" {
		t.Fatalf("post-restart user mismatch: %+v", dash2.User)
	}
	if len(dash2.Repositories) != 1 || dash2.Repositories[0].FullName != "pi-dev/veriforge-demo" {
		t.Fatalf("post-restart repositories mismatch: %+v", dash2.Repositories)
	}

	// Re-login after restart with a DIFFERENT verified email must STILL match by persisted github_id!
	mockState.mu.Lock()
	mockState.emailsResp = []githubEmailRecord{
		{Email: "pi-new-email@example.com", Primary: true, Verified: true},
	}
	mockState.mu.Unlock()

	_, sc2, sp2 := performGitHubStart(t, mux2, "http://veriforge.local/v1/auth/github/start", nil)
	cb2 := performGitHubCallback(t, mux2, "http://veriforge.local/v1/auth/github/callback?code=c_p2&state="+url.QueryEscape(sp2), sc2, nil)
	sess2 := findSessionCookie(t, cb2)
	dash3Rec := doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, sess2, nil)
	var dash3 UserDashboardResponse
	_ = json.Unmarshal(dash3Rec.Body.Bytes(), &dash3)
	if dash3.User.ID != dash1.User.ID {
		t.Fatalf("expected persisted github_id lookup to reuse user %q, got %q", dash1.User.ID, dash3.User.ID)
	}

	// Rollback test: block sessions.json writes by replacing it with a non-empty directory;
	// creating a new GitHub user must fail and roll back accounts.json & in-memory maps cleanly.
	sessionsPath := filepath.Join(dir, "sessions.json")
	origSessions, err := os.ReadFile(sessionsPath)
	if err != nil {
		t.Fatalf("read sessions.json: %v", err)
	}
	if err := os.Remove(sessionsPath); err != nil {
		t.Fatalf("remove sessions.json: %v", err)
	}
	if err := os.Mkdir(sessionsPath, 0o700); err != nil {
		t.Fatalf("mkdir blocker sessions.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sessionsPath, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker sentinel: %v", err)
	}

	if _, _, err := svc2.store.loginOrCreateGitHubUser(909090, "rollback-user", "Rollback", "rollback@example.com", "https://avatars.githubusercontent.com/u/909090?v=4", "free"); err == nil {
		t.Fatalf("expected loginOrCreateGitHubUser to fail when sessions.json cannot be written")
	}

	svc2.store.mu.RLock()
	_, hasEmail := svc2.store.emailToID["rollback@example.com"]
	_, hasGH := svc2.store.githubIDToID[909090]
	svc2.store.mu.RUnlock()
	if hasEmail || hasGH {
		t.Fatalf("rollback failed: in-memory indexes still contain rollback user (email=%v gh=%v)", hasEmail, hasGH)
	}

	// Restore sessions.json and verify accounts.json on disk does not contain rollback-user.
	_ = os.RemoveAll(sessionsPath)
	if err := os.WriteFile(sessionsPath, origSessions, 0o600); err != nil {
		t.Fatalf("restore sessions.json: %v", err)
	}
	accountsRaw, err := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatalf("read accounts.json: %v", err)
	}
	if strings.Contains(string(accountsRaw), "rollback@example.com") {
		t.Fatalf("accounts.json was not rolled back on disk")
	}
}

func TestGitHubOAuthStateStoreCapAndRateLimit(t *testing.T) {
	// 1. State store enforces maxEntries cap & prunes expired entries on write.
	store := newOAuthStateStore(3, 10*time.Minute)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	s1, err := store.issue("free", "/dashboard", "https://veriforge.local/v1/auth/github/callback", base)
	if err != nil {
		t.Fatalf("issue s1: %v", err)
	}
	s2, err := store.issue("pro", "/dashboard", "https://veriforge.local/v1/auth/github/callback", base.Add(1*time.Minute))
	if err != nil {
		t.Fatalf("issue s2: %v", err)
	}
	s3, err := store.issue("team", "/dashboard", "https://veriforge.local/v1/auth/github/callback", base.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("issue s3: %v", err)
	}
	// Issuing a 4th state must evict the earliest-expiring (s1) to respect cap=3.
	s4, err := store.issue("free", "/dashboard", "https://veriforge.local/v1/auth/github/callback", base.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("issue s4: %v", err)
	}
	if len(store.entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(store.entries))
	}
	if _, ok := store.consume(s1, base.Add(4*time.Minute)); ok {
		t.Fatalf("expected oldest state s1 to be evicted")
	}
	for _, s := range []string{s2, s3, s4} {
		if _, ok := store.consume(s, base.Add(4*time.Minute)); !ok {
			t.Fatalf("expected state %q to be valid", s)
		}
	}

	// 2. Rate limiting on start and callback.
	dir := t.TempDir()
	mux, svc := newTestGitHubOAuthMux(t, dir, githubOAuthConfig{
		ClientID:     "cid_rl",
		ClientSecret: "csec_rl",
	})
	svc.limiter = newAuthRateLimiter(2, 15*time.Minute, 100)

	r1, _, _ := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	r2, _, _ := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	r3, _, _ := performGitHubStart(t, mux, "http://veriforge.local/v1/auth/github/start", nil)
	if r1.Code != http.StatusFound || r2.Code != http.StatusFound || r3.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 302, 302, 429 on start rate limit, got %d, %d, %d", r1.Code, r2.Code, r3.Code)
	}
	if r3.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429")
	}

	// Callback from same IP is also rate-limited AND still clears state cookie.
	cbRL := performGitHubCallback(t, mux, "http://veriforge.local/v1/auth/github/callback?state=x&code=y", nil, nil)
	if cbRL.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on rate-limited callback, got %d", cbRL.Code)
	}
	assertStateCookieCleared(t, cbRL)
}
