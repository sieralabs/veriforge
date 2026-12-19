package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestChangePasswordFlowAndGitHubOAuthInitialPassword(t *testing.T) {
	dir := t.TempDir()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	defer store.wal.Close()
	svc := newUserAccountService(store)
	mux := http.NewServeMux()
	svc.registerRoutes(mux)

	headers := map[string]string{"Origin": "http://veriforge.local"}

	// Create password user + two concurrent sessions.
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "changepw@example.com",
		"password": "initial-password-123",
	}, nil, headers)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status=%d", signupRec.Code)
	}
	sess1 := findSessionCookie(t, signupRec)

	loginRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]any{
		"email":    "changepw@example.com",
		"password": "initial-password-123",
	}, nil, headers)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("second login status=%d", loginRec.Code)
	}
	sess2 := findSessionCookie(t, loginRec)

	// Wrong current password -> 401
	wrongRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/account/password", map[string]any{
		"current_password": "wrong-password-999",
		"new_password":     "updated-password-456",
	}, sess1, headers)
	if wrongRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password status=%d, want 401", wrongRec.Code)
	}

	// Weak new password -> 400
	weakRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/account/password", map[string]any{
		"current_password": "initial-password-123",
		"new_password":     "short",
	}, sess1, headers)
	if weakRec.Code != http.StatusBadRequest {
		t.Fatalf("weak new password status=%d, want 400", weakRec.Code)
	}

	// Valid password change -> keeps sess1 active, revokes sess2!
	okRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/account/password", map[string]any{
		"current_password": "initial-password-123",
		"new_password":     "updated-password-456",
	}, sess1, headers)
	if okRec.Code != http.StatusOK {
		t.Fatalf("change password status=%d body=%s", okRec.Code, okRec.Body.String())
	}
	assertNoStoreHeader(t, okRec)

	// sess1 still authenticated!
	me1 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, sess1, nil)
	if me1.Code != http.StatusOK {
		t.Fatalf("current session should remain active, got status=%d", me1.Code)
	}
	// sess2 revoked!
	me2 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, sess2, nil)
	if me2.Code != http.StatusUnauthorized {
		t.Fatalf("other session should be revoked, got status=%d", me2.Code)
	}

	// Old password login fails, new password succeeds.
	oldLogin := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]any{
		"email":    "changepw@example.com",
		"password": "initial-password-123",
	}, nil, headers)
	if oldLogin.Code != http.StatusUnauthorized {
		t.Fatalf("old password login should fail, got %d", oldLogin.Code)
	}
	newLogin := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]any{
		"email":    "changepw@example.com",
		"password": "updated-password-456",
	}, nil, headers)
	if newLogin.Code != http.StatusOK {
		t.Fatalf("new password login should succeed, got %d", newLogin.Code)
	}

	// GitHub OAuth user (no initial password) can set initial password without current_password.
	_, ghToken, err := store.loginOrCreateGitHubUser(777, "ghdev", "GH Dev", "ghdev@example.com", "", "free")
	if err != nil {
		t.Fatalf("loginOrCreateGitHubUser: %v", err)
	}
	ghCookie := &http.Cookie{Name: sessionCookieName, Value: ghToken}

	setInitRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/account/password", map[string]any{
		"new_password": "first-password-789",
	}, ghCookie, headers)
	if setInitRec.Code != http.StatusOK {
		t.Fatalf("GitHub OAuth set initial password status=%d body=%s", setInitRec.Code, setInitRec.Body.String())
	}
	ghLoginRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]any{
		"email":    "ghdev@example.com",
		"password": "first-password-789",
	}, nil, headers)
	if ghLoginRec.Code != http.StatusOK {
		t.Fatalf("GitHub OAuth user password login failed: status=%d", ghLoginRec.Code)
	}
}

func TestPasswordResetFlowZeroEnumerationSingleUseAndExpiry(t *testing.T) {
	dir := t.TempDir()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	defer store.wal.Close()

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	svc := newUserAccountService(store)
	svc.now = func() time.Time { return now }

	var capturedResetToken string
	tokenRe := regexp.MustCompile(`token=([^\s&"<]+)`)
	svc.mailer = newTransactionalMailer(mailerConfig{
		SMTPHost:      "smtp.test.local",
		PublicBaseURL: "https://veriforge.sieralabs.com",
		smtpSendFunc: func(_ context.Context, _ mailerConfig, _ string, rawMessage string) error {
			if m := tokenRe.FindStringSubmatch(rawMessage); len(m) == 2 {
				decoded, _ := url.QueryUnescape(m[1])
				capturedResetToken = decoded
			}
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.registerRoutes(mux)
	headers := map[string]string{"Origin": "http://veriforge.local"}

	// Create user + active session.
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "resetme@example.com",
		"password": "old-password-1234",
	}, nil, headers)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status=%d", signupRec.Code)
	}
	sess := findSessionCookie(t, signupRec)

	// 1. Unknown email returns identical 200 response and sends no token.
	unknownRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/password-reset/request", map[string]any{
		"email": "nobody@example.com",
	}, nil, headers)
	if unknownRec.Code != http.StatusOK {
		t.Fatalf("unknown email reset request status=%d, want 200", unknownRec.Code)
	}
	if capturedResetToken != "" {
		t.Fatalf("expected no token sent for unknown email")
	}

	// 2. Existing email returns identical 200 body and dispatches reset link.
	knownRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/password-reset/request", map[string]any{
		"email": "resetme@example.com",
	}, nil, headers)
	if knownRec.Code != http.StatusOK {
		t.Fatalf("known email reset request status=%d, want 200", knownRec.Code)
	}
	if knownRec.Body.String() != unknownRec.Body.String() {
		t.Fatalf("reset request body differs between known and unknown email: known=%q unknown=%q", knownRec.Body.String(), unknownRec.Body.String())
	}
	if capturedResetToken == "" {
		t.Fatalf("expected reset token to be dispatched via mailer")
	}
	firstToken := capturedResetToken

	// 3. Test expiry: advance clock past 30m -> token rejected.
	now = now.Add(31 * time.Minute)
	expiredRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/password-reset/confirm", map[string]any{
		"token":        firstToken,
		"new_password": "brand-new-password-999",
	}, nil, headers)
	if expiredRec.Code != http.StatusBadRequest {
		t.Fatalf("expired token status=%d, want 400", expiredRec.Code)
	}

	// 4. Request fresh token and confirm within TTL -> updates password, invalidates all sessions, single-use!
	capturedResetToken = ""
	req2 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/password-reset/request", map[string]any{
		"email": "resetme@example.com",
	}, nil, headers)
	if req2.Code != http.StatusOK || capturedResetToken == "" {
		t.Fatalf("second reset request failed: status=%d token=%q", req2.Code, capturedResetToken)
	}
	freshToken := capturedResetToken

	confirmRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/password-reset/confirm", map[string]any{
		"token":        freshToken,
		"new_password": "brand-new-password-999",
	}, nil, headers)
	if confirmRec.Code != http.StatusOK {
		t.Fatalf("confirm reset status=%d body=%s", confirmRec.Code, confirmRec.Body.String())
	}

	// Replaying the same token MUST fail (single-use).
	replayRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/password-reset/confirm", map[string]any{
		"token":        freshToken,
		"new_password": "another-password-999",
	}, nil, headers)
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("replayed reset token status=%d, want 400", replayRec.Code)
	}

	// Prior session MUST be invalidated!
	dashRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, sess, nil)
	if dashRec.Code != http.StatusUnauthorized {
		t.Fatalf("prior session should be invalidated after password reset, got %d", dashRec.Code)
	}

	// Login with new password succeeds.
	loginRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/login", map[string]any{
		"email":    "resetme@example.com",
		"password": "brand-new-password-999",
	}, nil, headers)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login with reset password failed: status=%d", loginRec.Code)
	}
}

func TestAccountExportAndDeleteAccountLifecycle(t *testing.T) {
	dir := t.TempDir()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	defer store.wal.Close()
	svc := newUserAccountService(store)
	mux := http.NewServeMux()
	svc.registerRoutes(mux)
	headers := map[string]string{"Origin": "http://veriforge.local"}

	// Signup + populate repos, reviews, Slack webhook, API key, supply chain.
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":        "exportdel@example.com",
		"password":     "export-pass-1234",
		"display_name": "Export User",
	}, nil, headers)
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status=%d", signupRec.Code)
	}
	var signupBody struct {
		User UserProfile `json:"user"`
	}
	_ = json.Unmarshal(signupRec.Body.Bytes(), &signupBody)
	cookie := findSessionCookie(t, signupRec)

	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name": "veriforge/demo",
	}, cookie, headers)
	slackRec := doJSONRequest(t, mux, http.MethodPut, "http://veriforge.local/v1/me/slack", map[string]any{
		"channel_name": "#sec-alerts",
		"min_severity": "high",
		"webhook_url":  "https://hooks.slack.com/services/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9",
	}, cookie, headers)
	if slackRec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/slack status=%d body=%s", slackRec.Code, slackRec.Body.String())
	}
	keyRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/api-keys", map[string]any{
		"name":   "CI Key",
		"scopes": []string{"review", "read"},
	}, cookie, headers)
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("create api key status=%d body=%s", keyRec.Code, keyRec.Body.String())
	}
	var keyBody struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyBody)

	// 1. Export account -> check headers, completeness, and ZERO secret leakage!
	expRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/account/export", nil, cookie, nil)
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/account/export status=%d body=%s", expRec.Code, expRec.Body.String())
	}
	assertNoStoreHeader(t, expRec)
	if got := expRec.Header().Get("Content-Disposition"); !strings.Contains(got, `veriforge-account-export.json`) {
		t.Fatalf("unexpected Content-Disposition: %q", got)
	}
	rawExport := expRec.Body.String()
	for _, forbidden := range []string{"password_hash", "password_salt", "secret_hash", "SUPERSECRETWEBHOOKTOKEN99", keyBody.Secret} {
		if forbidden != "" && strings.Contains(rawExport, forbidden) {
			t.Fatalf("account export leaked sensitive field %q", forbidden)
		}
	}
	var snap AccountExportSnapshot
	if err := json.Unmarshal(expRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal export snapshot: %v", err)
	}
	if snap.Profile.Email != "exportdel@example.com" || len(snap.Repositories) != 1 || len(snap.APIKeys) != 1 || !snap.Slack.Connected {
		t.Fatalf("unexpected export snapshot: %+v", snap)
	}

	// 2. Delete account with wrong confirm_email -> 400
	badDel := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/account", map[string]any{
		"confirm_email": "wrong@example.com",
	}, cookie, headers)
	if badDel.Code != http.StatusBadRequest {
		t.Fatalf("delete mismatch status=%d, want 400", badDel.Code)
	}

	// 3. Delete account with matching confirm_email (case-insensitive) -> 200 {"deleted":true}
	delRec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/account", map[string]any{
		"confirm_email": "EXPORTDEL@EXAMPLE.COM",
	}, cookie, headers)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete account status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	// Session cleared & revoked.
	if c := findSessionCookie(t, delRec); c == nil || c.MaxAge != -1 {
		t.Fatalf("expected cleared session cookie on account delete, got %+v", c)
	}
	dashAfter := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookie, nil)
	if dashAfter.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after account deletion, got %d", dashAfter.Code)
	}
	// API key index cleaned up!
	if _, _, err := store.AuthenticateAPIKey(keyBody.Secret); err == nil {
		t.Fatalf("expected API key to be invalidated after account deletion")
	}
	// Tenant directory removed from disk!
	tenantDir := filepath.Join(dir, "tenants", signupBody.User.ID)
	if _, err := os.Stat(tenantDir); !os.IsNotExist(err) {
		t.Fatalf("expected tenant directory %s to be deleted", tenantDir)
	}
}
