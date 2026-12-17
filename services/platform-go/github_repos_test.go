package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestGitHubReposPickerEndpoint(t *testing.T) {
	var requestedPath string
	var gotAuth string
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.RequestURI()
		gotAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/users/octocat/repos":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{
					"full_name": "octocat/hello-world",
					"description": "Demo repo",
					"default_branch": "main",
					"language": "Go",
					"stargazers_count": 42,
					"private": false,
					"html_url": "https://github.com/octocat/hello-world",
					"updated_at": "2026-12-17T10:00:00Z"
				},
				{
					"full_name": "octocat/connected-repo",
					"description": "Already linked",
					"default_branch": "trunk",
					"language": "TypeScript",
					"stargazers_count": 7,
					"private": false,
					"html_url": "https://github.com/octocat/connected-repo",
					"updated_at": "2026-12-16T09:00:00Z"
				}
			]`))
		case "/users/ghost-missing/repos":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case "/users/ratelimited/repos":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghServer.Close()

	dir := t.TempDir()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	defer store.wal.Close()

	svc := newUserAccountService(store)
	svc.githubReposAPIBaseURL = ghServer.URL
	svc.githubReposToken = "ghp_test_server_token"
	svc.githubAppInstallURL = "https://github.com/apps/veriforge-staging"

	mux := http.NewServeMux()
	svc.registerRoutes(mux)

	// 1. Unauthenticated -> 401
	unauthRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/github/repos", nil, nil, nil)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d, want 401", unauthRec.Code)
	}
	assertNoStoreHeader(t, unauthRec)

	// 2. Email-only user with no ?owner -> 200 github_linked=false, empty list
	signupRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    "emailonly@example.com",
		"password": "strong-password-123",
	}, nil, map[string]string{"Origin": "http://veriforge.local"})
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status=%d", signupRec.Code)
	}
	emailCookie := findSessionCookie(t, signupRec)

	emptyRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/github/repos", nil, emailCookie, nil)
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("email-only status=%d body=%s", emptyRec.Code, emptyRec.Body.String())
	}
	assertNoStoreHeader(t, emptyRec)
	var emptyResp GitHubRepoPickerResponse
	if err := json.Unmarshal(emptyRec.Body.Bytes(), &emptyResp); err != nil {
		t.Fatalf("unmarshal emptyResp: %v", err)
	}
	if emptyResp.GitHubLinked || emptyResp.Owner != "" || len(emptyResp.Repositories) != 0 || emptyResp.GitHubAppInstallURL != "https://github.com/apps/veriforge-staging" {
		t.Fatalf("unexpected email-only response: %+v", emptyResp)
	}

	// 3. Invalid ?owner -> 400
	for _, badOwner := range []string{"../evil", "foo--bar", "-leading", "bad/slash", "has space"} {
		badRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/github/repos?owner="+url.QueryEscape(badOwner), nil, emailCookie, nil)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("bad owner %q status=%d, want 400", badOwner, badRec.Code)
		}
	}

	// 4. Connect one repo, then email-only user queries ?owner=octocat -> marks already_connected=true!
	addRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name":      "OctoCat/Connected-Repo",
		"default_branch": "trunk",
		"auto_review":    true,
	}, emailCookie, map[string]string{"Origin": "http://veriforge.local"})
	if addRec.Code != http.StatusCreated {
		t.Fatalf("add repo status=%d body=%s", addRec.Code, addRec.Body.String())
	}

	okRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/github/repos?owner=octocat", nil, emailCookie, nil)
	if okRec.Code != http.StatusOK {
		t.Fatalf("owner=octocat status=%d body=%s", okRec.Code, okRec.Body.String())
	}
	if requestedPath != "/users/octocat/repos?sort=updated&per_page=30" {
		t.Fatalf("unexpected github API path: %q", requestedPath)
	}
	if gotAuth != "Bearer ghp_test_server_token" {
		t.Fatalf("expected server GITHUB_TOKEN bearer header, got %q", gotAuth)
	}
	var okResp GitHubRepoPickerResponse
	if err := json.Unmarshal(okRec.Body.Bytes(), &okResp); err != nil {
		t.Fatalf("unmarshal okResp: %v", err)
	}
	if okResp.Owner != "octocat" || okResp.GitHubLinked || len(okResp.Repositories) != 2 {
		t.Fatalf("unexpected okResp: %+v", okResp)
	}
	if okResp.Repositories[0].AlreadyConnected || !okResp.Repositories[1].AlreadyConnected {
		t.Fatalf("expected connected-repo already_connected=true, got %+v", okResp.Repositories)
	}

	// 5. GitHub-linked user without ?owner auto-uses their GitHubLogin.
	_, ghToken, err := store.loginOrCreateGitHubUser(9001, "octocat", "Octo Cat", "octocat@example.com", "https://avatars.githubusercontent.com/u/9001", "pro")
	if err != nil {
		t.Fatalf("loginOrCreateGitHubUser: %v", err)
	}
	ghCookie := &http.Cookie{Name: sessionCookieName, Value: ghToken}
	ghRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/github/repos", nil, ghCookie, nil)
	if ghRec.Code != http.StatusOK {
		t.Fatalf("github-linked user status=%d body=%s", ghRec.Code, ghRec.Body.String())
	}
	var ghResp GitHubRepoPickerResponse
	if err := json.Unmarshal(ghRec.Body.Bytes(), &ghResp); err != nil {
		t.Fatalf("unmarshal ghResp: %v", err)
	}
	if !ghResp.GitHubLinked || ghResp.Owner != "octocat" || len(ghResp.Repositories) != 2 {
		t.Fatalf("unexpected ghResp: %+v", ghResp)
	}

	// 6. Upstream 404 and 429 handling.
	notFoundRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/github/repos?owner=ghost-missing", nil, emailCookie, nil)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("404 upstream status=%d, want 404", notFoundRec.Code)
	}
	rlRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/github/repos?owner=ratelimited", nil, emailCookie, nil)
	if rlRec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited upstream status=%d, want 429", rlRec.Code)
	}
}
