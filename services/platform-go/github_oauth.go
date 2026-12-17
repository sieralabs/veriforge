package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	githubOAuthClientIDEnv     = "VERIFORGE_GITHUB_OAUTH_CLIENT_ID"
	githubOAuthClientSecretEnv = "VERIFORGE_GITHUB_OAUTH_CLIENT_SECRET"
	githubOAuthRedirectURIEnv  = "VERIFORGE_GITHUB_OAUTH_REDIRECT_URI"

	defaultGitHubAuthorizeURL = "https://github.com/login/oauth/authorize"
	defaultGitHubTokenURL     = "https://github.com/login/oauth/access_token"
	defaultGitHubAPIBaseURL   = "https://api.github.com"

	githubOAuthStateCookieName   = "veriforge_oauth_state"
	githubOAuthCallbackPath      = "/v1/auth/github/callback"
	githubOAuthDefaultNextPath   = "/dashboard"
	githubOAuthStateBytes        = 32
	githubOAuthStateTTL          = 10 * time.Minute
	githubOAuthStateCookieMaxAge = 600 // 10 minutes in seconds
	githubOAuthStateMaxEntries   = 5000
	githubOAuthMaxStateLen       = 256
	githubOAuthMaxCodeLen        = 512
	githubOAuthMaxNextLen        = 256
	githubOAuthMaxLoginLen       = 64
	githubOAuthMaxAvatarURLLen   = 512
	githubOAuthMaxBodyBytes      = int64(64 << 10) // 64 KiB
	githubOAuthHTTPTimeout       = 15 * time.Second
	githubOAuthUserAgent         = "Veriforge-OAuth"
	githubOAuthScope             = "read:user user:email"
	githubOAuthAPIVersion        = "2022-11-28"
)

var (
	errGitHubEmailUnverified = errors.New("github account has no verified email address")
	errGitHubAccountConflict = errors.New("email is already linked to a different github account")
)

type githubOAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
	AuthorizeURL string
	TokenURL     string
	APIBaseURL   string
}

func githubOAuthConfigFromEnv() githubOAuthConfig {
	return githubOAuthConfig{
		ClientID:     strings.TrimSpace(os.Getenv(githubOAuthClientIDEnv)),
		ClientSecret: strings.TrimSpace(os.Getenv(githubOAuthClientSecretEnv)),
		RedirectURI:  strings.TrimSpace(os.Getenv(githubOAuthRedirectURIEnv)),
		AuthorizeURL: defaultGitHubAuthorizeURL,
		TokenURL:     defaultGitHubTokenURL,
		APIBaseURL:   defaultGitHubAPIBaseURL,
	}
}

func (c githubOAuthConfig) enabled() bool {
	return strings.TrimSpace(c.ClientID) != "" && strings.TrimSpace(c.ClientSecret) != ""
}

func (c githubOAuthConfig) authorizeURL() string {
	if u := strings.TrimSpace(c.AuthorizeURL); u != "" {
		return u
	}
	return defaultGitHubAuthorizeURL
}

func (c githubOAuthConfig) tokenURL() string {
	if u := strings.TrimSpace(c.TokenURL); u != "" {
		return u
	}
	return defaultGitHubTokenURL
}

func (c githubOAuthConfig) apiBaseURL() string {
	if u := strings.TrimSpace(c.APIBaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	return defaultGitHubAPIBaseURL
}

func isSecureUserRequest(r *http.Request) bool {
	return isHTTPSRequest(r)
}

func (c githubOAuthConfig) resolveRedirectURI(r *http.Request) (string, bool) {
	if configured := strings.TrimSpace(c.RedirectURI); configured != "" {
		if containsWhitespaceOrControl(configured) {
			return "", false
		}
		parsed, err := url.Parse(configured)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
			return "", false
		}
		return configured, true
	}
	host := strings.TrimSpace(r.Host)
	if host == "" || containsWhitespaceOrControl(host) || strings.ContainsAny(host, "/\\?#@") {
		return "", false
	}
	scheme := "http"
	if isSecureUserRequest(r) {
		scheme = "https"
	}
	u := &url.URL{
		Scheme: scheme,
		Host:   host,
		Path:   githubOAuthCallbackPath,
	}
	derived := u.String()
	parsed, err := url.Parse(derived)
	if err != nil || parsed.Host != host || parsed.Path != githubOAuthCallbackPath {
		return "", false
	}
	return derived, true
}

type oauthStateEntry struct {
	Plan        string
	Next        string
	RedirectURI string
	ExpiresAt   time.Time
}

// oauthStateStore holds bounded, single-use OAuth CSRF state nonces indexed by
// SHA-256 hash so raw state tokens are never stored in memory longer than needed.
type oauthStateStore struct {
	mu         sync.Mutex
	maxEntries int
	ttl        time.Duration
	entries    map[string]oauthStateEntry
}

func newOAuthStateStore(maxEntries int, ttl time.Duration) *oauthStateStore {
	if maxEntries < 1 {
		maxEntries = githubOAuthStateMaxEntries
	}
	if ttl <= 0 {
		ttl = githubOAuthStateTTL
	}
	return &oauthStateStore{
		maxEntries: maxEntries,
		ttl:        ttl,
		entries:    make(map[string]oauthStateEntry),
	}
}

func generateOAuthStateToken() (string, error) {
	raw := make([]byte, githubOAuthStateBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (s *oauthStateStore) issue(plan, next, redirectURI string, now time.Time) (string, error) {
	state, err := generateOAuthStateToken()
	if err != nil {
		return "", err
	}
	stateHash := sha256HexString(state)

	s.mu.Lock()
	defer s.mu.Unlock()

	// Prune expired entries on write to keep memory bounded.
	for k, entry := range s.entries {
		if !entry.ExpiresAt.After(now) {
			delete(s.entries, k)
		}
	}
	// If still at capacity, evict the earliest-expiring entry.
	for len(s.entries) >= s.maxEntries {
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, entry := range s.entries {
			if first || entry.ExpiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = entry.ExpiresAt
				first = false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.entries, oldestKey)
	}

	s.entries[stateHash] = oauthStateEntry{
		Plan:        plan,
		Next:        next,
		RedirectURI: redirectURI,
		ExpiresAt:   now.Add(s.ttl),
	}
	return state, nil
}

func (s *oauthStateStore) consume(rawState string, now time.Time) (oauthStateEntry, bool) {
	if rawState == "" {
		return oauthStateEntry{}, false
	}
	stateHash := sha256HexString(rawState)

	s.mu.Lock()
	entry, ok := s.entries[stateHash]
	if ok {
		delete(s.entries, stateHash)
	}
	s.mu.Unlock()

	if !ok || !entry.ExpiresAt.After(now) {
		return oauthStateEntry{}, false
	}
	return entry, true
}

type githubOAuthService struct {
	cfg        githubOAuthConfig
	states     *oauthStateStore
	httpClient *http.Client
}

func newGitHubOAuthService(cfg githubOAuthConfig) *githubOAuthService {
	return &githubOAuthService{
		cfg:    cfg,
		states: newOAuthStateStore(githubOAuthStateMaxEntries, githubOAuthStateTTL),
		httpClient: &http.Client{
			Timeout: githubOAuthHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (g *githubOAuthService) enabled() bool {
	return g != nil && g.cfg.enabled()
}

func (g *githubOAuthService) client() *http.Client {
	if g != nil && g.httpClient != nil {
		return g.httpClient
	}
	return &http.Client{
		Timeout: githubOAuthHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type githubTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

type githubOAuthUser struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

type githubEmailRecord struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

func readBoundedHTTPBody(body io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("upstream response exceeded %d bytes", maxBytes)
	}
	return data, nil
}

func (g *githubOAuthService) exchangeCode(ctx context.Context, code, redirectURI string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, githubOAuthHTTPTimeout)
	defer cancel()

	form := url.Values{}
	form.Set("client_id", strings.TrimSpace(g.cfg.ClientID))
	form.Set("client_secret", strings.TrimSpace(g.cfg.ClientSecret))
	form.Set("code", code)
	if redirectURI != "" {
		form.Set("redirect_uri", redirectURI)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.tokenURL(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("failed to build github token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", githubOAuthUserAgent)

	resp, err := g.client().Do(req)
	if err != nil {
		return "", errors.New("github token exchange request failed")
	}
	defer resp.Body.Close()

	body, err := readBoundedHTTPBody(resp.Body, githubOAuthMaxBodyBytes)
	if err != nil {
		return "", errors.New("failed to read github token response")
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github token exchange returned status %d", resp.StatusCode)
	}

	var tokenResp githubTokenResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", errors.New("invalid github token response")
	}
	if tokenResp.Error != "" {
		return "", fmt.Errorf("github token exchange rejected: %s", tokenResp.Error)
	}
	accessToken := strings.TrimSpace(tokenResp.AccessToken)
	if accessToken == "" {
		return "", errors.New("github token exchange returned empty access token")
	}
	return accessToken, nil
}

func (g *githubOAuthService) fetchUser(ctx context.Context, accessToken string) (githubOAuthUser, error) {
	ctx, cancel := context.WithTimeout(ctx, githubOAuthHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.apiBaseURL()+"/user", nil)
	if err != nil {
		return githubOAuthUser{}, errors.New("failed to build github user request")
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", githubOAuthUserAgent)
	req.Header.Set("X-GitHub-Api-Version", githubOAuthAPIVersion)

	resp, err := g.client().Do(req)
	if err != nil {
		return githubOAuthUser{}, errors.New("github user profile request failed")
	}
	defer resp.Body.Close()

	body, err := readBoundedHTTPBody(resp.Body, githubOAuthMaxBodyBytes)
	if err != nil {
		return githubOAuthUser{}, errors.New("failed to read github user profile response")
	}
	if resp.StatusCode != http.StatusOK {
		return githubOAuthUser{}, fmt.Errorf("github user profile returned status %d", resp.StatusCode)
	}

	var ghUser githubOAuthUser
	if err := json.Unmarshal(body, &ghUser); err != nil {
		return githubOAuthUser{}, errors.New("invalid github user profile response")
	}
	if ghUser.ID <= 0 {
		return githubOAuthUser{}, errors.New("github user profile missing valid id")
	}
	cleanLogin, ok := sanitizeGitHubLogin(ghUser.Login)
	if !ok {
		return githubOAuthUser{}, errors.New("github user profile missing valid login")
	}
	ghUser.Login = cleanLogin
	return ghUser, nil
}

func (g *githubOAuthService) fetchVerifiedEmail(ctx context.Context, accessToken string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, githubOAuthHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.apiBaseURL()+"/user/emails", nil)
	if err != nil {
		return "", errors.New("failed to build github emails request")
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", githubOAuthUserAgent)
	req.Header.Set("X-GitHub-Api-Version", githubOAuthAPIVersion)

	resp, err := g.client().Do(req)
	if err != nil {
		return "", errors.New("github emails request failed")
	}
	defer resp.Body.Close()

	body, err := readBoundedHTTPBody(resp.Body, githubOAuthMaxBodyBytes)
	if err != nil {
		return "", errors.New("failed to read github emails response")
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github emails returned status %d", resp.StatusCode)
	}

	var records []githubEmailRecord
	if err := json.Unmarshal(body, &records); err != nil {
		return "", errors.New("invalid github emails response")
	}

	// Pass 1: primary AND verified email.
	for _, rec := range records {
		if rec.Primary && rec.Verified {
			if norm, err := normalizeAndValidateEmail(rec.Email); err == nil {
				return norm, nil
			}
		}
	}
	// Pass 2: fallback to first verified email.
	for _, rec := range records {
		if rec.Verified {
			if norm, err := normalizeAndValidateEmail(rec.Email); err == nil {
				return norm, nil
			}
		}
	}
	return "", errGitHubEmailUnverified
}

// HTTP handlers on userAccountService

func (svc *userAccountService) isGitHubOAuthEnabled() bool {
	return svc.githubOAuth != nil && svc.githubOAuth.enabled()
}

func (svc *userAccountService) emailProvider() string {
	if svc == nil || svc.mailer == nil {
		return emailProviderOutbox
	}
	return svc.mailer.Provider()
}

func (svc *userAccountService) handleAuthProviders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"github":         svc.isGitHubOAuthEnabled(),
		"email_provider": svc.emailProvider(),
	})
}

func (svc *userAccountService) handleGitHubOAuthStart(w http.ResponseWriter, r *http.Request) {
	if !svc.checkAuthRateLimit(w, r) {
		return
	}
	if !svc.isGitHubOAuthEnabled() {
		redirectLoginError(w, r, "github_not_configured")
		return
	}
	redirectURI, ok := svc.githubOAuth.cfg.resolveRedirectURI(r)
	if !ok {
		redirectLoginError(w, r, "github_not_configured")
		return
	}

	plan := sanitizeOAuthPlan(r.URL.Query().Get("plan"))
	nextPath := sanitizeOAuthNext(r.URL.Query().Get("next"))

	state, err := svc.githubOAuth.states.issue(plan, nextPath, redirectURI, svc.now())
	if err != nil {
		log.Printf("veriforge platform: failed to generate github oauth state: %v", err)
		redirectLoginError(w, r, "github_oauth_failed")
		return
	}

	authURL, err := url.Parse(svc.githubOAuth.cfg.authorizeURL())
	if err != nil {
		log.Printf("veriforge platform: invalid github authorize url configuration")
		redirectLoginError(w, r, "github_not_configured")
		return
	}
	q := authURL.Query()
	q.Set("client_id", strings.TrimSpace(svc.githubOAuth.cfg.ClientID))
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", githubOAuthScope)
	q.Set("state", state)
	authURL.RawQuery = q.Encode()

	setOAuthStateCookie(w, r, state)
	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

func (svc *userAccountService) handleGitHubOAuthCallback(w http.ResponseWriter, r *http.Request) {
	// Always clear the short-lived OAuth state cookie on every callback hit.
	clearOAuthStateCookie(w, r)

	if !svc.checkAuthRateLimit(w, r) {
		return
	}
	if !svc.isGitHubOAuthEnabled() {
		redirectLoginError(w, r, "github_not_configured")
		return
	}

	query := r.URL.Query()
	queryState := strings.TrimSpace(query.Get("state"))
	cookieState := readOAuthStateCookie(r)

	if strings.TrimSpace(query.Get("error")) != "" {
		// Consume matching state if present so a cancelled flow cannot be replayed.
		if queryState != "" && cookieState != "" && subtle.ConstantTimeCompare([]byte(queryState), []byte(cookieState)) == 1 {
			_, _ = svc.githubOAuth.states.consume(queryState, svc.now())
		}
		redirectLoginError(w, r, "github_cancelled")
		return
	}

	if queryState == "" || cookieState == "" || len(queryState) > githubOAuthMaxStateLen || len(cookieState) > githubOAuthMaxStateLen {
		redirectLoginError(w, r, "github_state_invalid")
		return
	}
	if subtle.ConstantTimeCompare([]byte(queryState), []byte(cookieState)) != 1 {
		redirectLoginError(w, r, "github_state_invalid")
		return
	}

	stateEntry, ok := svc.githubOAuth.states.consume(queryState, svc.now())
	if !ok {
		redirectLoginError(w, r, "github_state_invalid")
		return
	}

	code := strings.TrimSpace(query.Get("code"))
	if code == "" || len(code) > githubOAuthMaxCodeLen || containsWhitespaceOrControl(code) {
		redirectLoginError(w, r, "github_oauth_failed")
		return
	}

	accessToken, err := svc.githubOAuth.exchangeCode(r.Context(), code, stateEntry.RedirectURI)
	if err != nil {
		log.Printf("veriforge platform: github oauth token exchange failed: %v", err)
		redirectLoginError(w, r, "github_oauth_failed")
		return
	}

	ghUser, err := svc.githubOAuth.fetchUser(r.Context(), accessToken)
	if err != nil {
		log.Printf("veriforge platform: github oauth user lookup failed: %v", err)
		redirectLoginError(w, r, "github_oauth_failed")
		return
	}

	verifiedEmail, err := svc.githubOAuth.fetchVerifiedEmail(r.Context(), accessToken)
	if err != nil {
		if errors.Is(err, errGitHubEmailUnverified) {
			redirectLoginError(w, r, "github_email_unverified")
			return
		}
		log.Printf("veriforge platform: github oauth email lookup failed: %v", err)
		redirectLoginError(w, r, "github_oauth_failed")
		return
	}

	avatarURL := sanitizeGitHubAvatarURL(ghUser.AvatarURL)
	displayName := sanitizeGitHubDisplayName(ghUser.Name, ghUser.Login, verifiedEmail)

	_, rawToken, err := svc.store.loginOrCreateGitHubUser(
		ghUser.ID,
		ghUser.Login,
		displayName,
		verifiedEmail,
		avatarURL,
		stateEntry.Plan,
	)
	if err != nil {
		log.Printf("veriforge platform: github oauth account provisioning failed: %v", err)
		redirectLoginError(w, r, "github_oauth_failed")
		return
	}

	setSessionCookie(w, r, rawToken)
	http.Redirect(w, r, sanitizeOAuthNext(stateEntry.Next), http.StatusFound)
}

// Cookie & sanitization helpers

func setOAuthStateCookie(w http.ResponseWriter, r *http.Request, state string) {
	http.SetCookie(w, &http.Cookie{
		Name:     githubOAuthStateCookieName,
		Value:    state,
		Path:     githubOAuthCallbackPath,
		MaxAge:   githubOAuthStateCookieMaxAge,
		HttpOnly: true,
		Secure:   isSecureUserRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearOAuthStateCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     githubOAuthStateCookieName,
		Value:    "",
		Path:     githubOAuthCallbackPath,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   isSecureUserRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func readOAuthStateCookie(r *http.Request) string {
	cookie, err := r.Cookie(githubOAuthStateCookieName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

func redirectLoginError(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/login?error="+url.QueryEscape(code), http.StatusFound)
}

func sanitizeOAuthPlan(raw string) string {
	plan := strings.ToLower(strings.TrimSpace(raw))
	if validUserPlan(plan) {
		return plan
	}
	return "free"
}

func sanitizeOAuthNext(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > githubOAuthMaxNextLen {
		return githubOAuthDefaultNextPath
	}
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/\\") {
		return githubOAuthDefaultNextPath
	}
	if containsControlChars(trimmed) || strings.Contains(trimmed, "\\") {
		return githubOAuthDefaultNextPath
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Opaque != "" || parsed.User != nil {
		return githubOAuthDefaultNextPath
	}
	return trimmed
}

func sanitizeGitHubLogin(raw string) (string, bool) {
	login := strings.TrimSpace(raw)
	if login == "" || len(login) > githubOAuthMaxLoginLen || containsWhitespaceOrControl(login) {
		return "", false
	}
	for _, r := range login {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !isAlphaNum && r != '-' && r != '_' {
			return "", false
		}
	}
	return login, true
}

func sanitizeGitHubAvatarURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > githubOAuthMaxAvatarURLLen || containsWhitespaceOrControl(trimmed) {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return ""
	}
	allowedHost := host == "github.com" ||
		strings.HasSuffix(host, ".github.com") ||
		host == "githubusercontent.com" ||
		strings.HasSuffix(host, ".githubusercontent.com")
	if !allowedHost {
		return ""
	}
	return trimmed
}

func sanitizeGitHubDisplayName(name, login, email string) string {
	cleaned := sanitizeDisplayName(name)
	if cleaned == "" {
		cleaned = sanitizeDisplayName(login)
	}
	if cleaned == "" {
		return deriveDisplayNameFromEmail(email)
	}
	runes := []rune(cleaned)
	if len(runes) > maxUserDisplayNameRunes {
		cleaned = strings.TrimSpace(string(runes[:maxUserDisplayNameRunes]))
	}
	if cleaned == "" {
		return deriveDisplayNameFromEmail(email)
	}
	return cleaned
}
