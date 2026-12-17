package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultGitHubReposAPIBaseURL = "https://api.github.com"
	defaultGitHubAppInstallURL   = "https://github.com/apps/veriforge"
	githubReposFetchTimeout      = 8 * time.Second
	githubReposMaxBodyBytes      = int64(2 << 20) // 2 MiB
	githubReposPerPage           = 30
	githubReposRateLimitMax      = 30
	githubReposRateLimitWindow   = time.Minute
)

var githubOwnerParamPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

type GitHubRepoPickerItem struct {
	FullName         string `json:"full_name"`
	Description      string `json:"description"`
	DefaultBranch    string `json:"default_branch"`
	Language         string `json:"language"`
	StargazersCount  int    `json:"stargazers_count"`
	Private          bool   `json:"private"`
	HTMLURL          string `json:"html_url"`
	UpdatedAt        string `json:"updated_at"`
	AlreadyConnected bool   `json:"already_connected"`
}

type GitHubRepoPickerResponse struct {
	Owner               string                 `json:"owner"`
	GitHubLinked        bool                   `json:"github_linked"`
	GitHubAppInstallURL string                 `json:"github_app_install_url"`
	Repositories        []GitHubRepoPickerItem `json:"repositories"`
}

type githubAPIRepoEntry struct {
	FullName        string `json:"full_name"`
	Description     string `json:"description"`
	DefaultBranch   string `json:"default_branch"`
	Language        string `json:"language"`
	StargazersCount int    `json:"stargazers_count"`
	Private         bool   `json:"private"`
	HTMLURL         string `json:"html_url"`
	UpdatedAt       string `json:"updated_at"`
}

func validateGitHubOwnerParam(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 39 || strings.Contains(trimmed, "--") {
		return "", false
	}
	if !githubOwnerParamPattern.MatchString(trimmed) {
		return "", false
	}
	return trimmed, true
}

func (svc *userAccountService) resolvedGitHubAppInstallURL() string {
	raw := strings.TrimSpace(svc.githubAppInstallURL)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("VERIFORGE_GITHUB_APP_INSTALL_URL"))
	}
	if raw == "" {
		return defaultGitHubAppInstallURL
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return defaultGitHubAppInstallURL
	}
	return parsed.String()
}

func (svc *userAccountService) resolvedGitHubReposToken() string {
	if tok := strings.TrimSpace(svc.githubReposToken); tok != "" {
		return tok
	}
	return strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
}

func (svc *userAccountService) buildGitHubReposHTTPClient(allowedScheme, allowedHost string) *http.Client {
	if svc.githubReposHTTPClient != nil {
		return svc.githubReposHTTPClient
	}
	return &http.Client{
		Timeout: githubReposFetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 2 {
				return errors.New("too many redirects")
			}
			if !strings.EqualFold(req.URL.Scheme, allowedScheme) || !strings.EqualFold(req.URL.Hostname(), allowedHost) {
				return errors.New("cross-host or scheme-downgrade redirect blocked")
			}
			return nil
		},
	}
}

func sanitizeGitHubRepoHTMLURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme != "https" || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return ""
	}
	return parsed.String()
}

func (svc *userAccountService) registerGitHubRepoRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/me/github/repos", svc.withNoStore(svc.handleListGitHubRepos))
}

func (svc *userAccountService) handleListGitHubRepos(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}

	githubLinked := strings.TrimSpace(user.GitHubLogin) != ""
	installURL := svc.resolvedGitHubAppInstallURL()

	rawOwner := strings.TrimSpace(r.URL.Query().Get("owner"))
	var owner string
	if rawOwner != "" {
		validOwner, valid := validateGitHubOwnerParam(rawOwner)
		if !valid {
			writeUserError(w, http.StatusBadRequest, "invalid github owner")
			return
		}
		owner = validOwner
	} else if githubLinked {
		validOwner, valid := validateGitHubOwnerParam(user.GitHubLogin)
		if !valid {
			writeUserError(w, http.StatusBadRequest, "invalid github owner")
			return
		}
		owner = validOwner
	} else {
		writeJSON(w, http.StatusOK, GitHubRepoPickerResponse{
			Owner:               "",
			GitHubLinked:        false,
			GitHubAppInstallURL: installURL,
			Repositories:        []GitHubRepoPickerItem{},
		})
		return
	}

	baseURL := strings.TrimRight(strings.TrimSpace(svc.githubReposAPIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultGitHubReposAPIBaseURL
	}
	parsedBase, err := url.Parse(baseURL)
	if err != nil || (parsedBase.Scheme != "https" && parsedBase.Scheme != "http") || parsedBase.Host == "" {
		writeUserError(w, http.StatusInternalServerError, "invalid github api configuration")
		return
	}
	if strings.EqualFold(parsedBase.Hostname(), "api.github.com") && parsedBase.Scheme != "https" {
		writeUserError(w, http.StatusInternalServerError, "invalid github api scheme")
		return
	}

	if svc.githubReposLimiter != nil {
		allowed, retryAfter := svc.githubReposLimiter.allow(user.ID, svc.now())
		if !allowed {
			secs := int(retryAfter.Seconds())
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeUserError(w, http.StatusTooManyRequests, "too many github repository requests, please try again shortly")
			return
		}
	}

	endpoint := fmt.Sprintf("%s/users/%s/repos?sort=updated&per_page=%d", baseURL, url.PathEscape(owner), githubReposPerPage)
	ctx, cancel := context.WithTimeout(r.Context(), githubReposFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to prepare github request")
		return
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "veriforge-platform/1.0")
	if tok := svc.resolvedGitHubReposToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	client := svc.buildGitHubReposHTTPClient(parsedBase.Scheme, parsedBase.Hostname())
	resp, err := client.Do(req)
	if err != nil {
		writeUserError(w, http.StatusBadGateway, "failed to fetch repositories from github")
		return
	}
	defer resp.Body.Close()

	body, err := readBoundedHTTPBody(resp.Body, githubReposMaxBodyBytes)
	if err != nil {
		writeUserError(w, http.StatusBadGateway, "github repository response exceeded size limit")
		return
	}

	switch {
	case resp.StatusCode == http.StatusNotFound:
		writeUserError(w, http.StatusNotFound, "github user or organization not found")
		return
	case resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0"):
		writeUserError(w, http.StatusTooManyRequests, "github api rate limit exceeded, please try again shortly")
		return
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		writeUserError(w, http.StatusBadGateway, "failed to fetch repositories from github")
		return
	}

	var apiRepos []githubAPIRepoEntry
	if err := json.Unmarshal(stripUTF8BOM(body), &apiRepos); err != nil {
		writeUserError(w, http.StatusBadGateway, "invalid repository payload from github")
		return
	}

	dash, err := svc.store.getDashboard(user.ID)
	if err != nil {
		log.Printf("veriforge platform: failed to load connected repositories for %s: %v", sanitizeForLog(user.ID), err)
		writeUserError(w, http.StatusInternalServerError, "failed to load connected repositories")
		return
	}
	connectedSet := make(map[string]struct{}, len(dash.Repositories))
	for _, repo := range dash.Repositories {
		connectedSet[strings.ToLower(strings.TrimSpace(repo.FullName))] = struct{}{}
	}

	items := make([]GitHubRepoPickerItem, 0, len(apiRepos))
	for _, entry := range apiRepos {
		fullName := strings.TrimSpace(entry.FullName)
		if fullName == "" {
			continue
		}
		branch := strings.TrimSpace(entry.DefaultBranch)
		if branch == "" {
			branch = "main"
		}
		_, connected := connectedSet[strings.ToLower(fullName)]
		items = append(items, GitHubRepoPickerItem{
			FullName:         fullName,
			Description:      strings.TrimSpace(entry.Description),
			DefaultBranch:    branch,
			Language:         strings.TrimSpace(entry.Language),
			StargazersCount:  entry.StargazersCount,
			Private:          entry.Private,
			HTMLURL:          sanitizeGitHubRepoHTMLURL(entry.HTMLURL),
			UpdatedAt:        strings.TrimSpace(entry.UpdatedAt),
			AlreadyConnected: connected,
		})
	}

	writeJSON(w, http.StatusOK, GitHubRepoPickerResponse{
		Owner:               owner,
		GitHubLinked:        githubLinked,
		GitHubAppInstallURL: installURL,
		Repositories:        items,
	})
}
