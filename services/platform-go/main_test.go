package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOrchestratorFromEnvUsesDurableStoreOnlyWhenConfigured(t *testing.T) {
	t.Setenv("VERIFORGE_PLATFORM_STATE_PATH", "")
	processLocal, err := orchestratorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if processLocal.store != nil {
		t.Fatal("empty state path must retain process-local orchestration")
	}

	statePath := filepath.Join(t.TempDir(), "lifecycle.json")
	t.Setenv("VERIFORGE_PLATFORM_STATE_PATH", statePath)
	t.Setenv("VERIFORGE_PLATFORM_MAX_JOBS", "7")
	durable, err := orchestratorFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if durable.store == nil || durable.store.path != statePath || durable.store.options.MaxJobs != 7 {
		t.Fatalf("unexpected durable bootstrap: %#v", durable.store)
	}
}

func TestReviewRouteAcceptsValidJobsAndReturnsTypedResult(t *testing.T) {
	for _, mode := range []string{"review", "security", "qa"} {
		t.Run(mode, func(t *testing.T) {
			body := fmt.Sprintf(`{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":%q,"pull_request":1,"files":["main.go"]}`, mode)
			req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
			rec := httptest.NewRecorder()
			newHandler().ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var result ReviewResult
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.JobID != "job-1" || result.Status != "queued" || result.Findings == nil || len(result.Findings) != 0 {
				t.Fatalf("unexpected typed result: %#v", result)
			}
		})
	}
}

func TestReviewRouteRejectsInvalidJobs(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"missing job_id", `{"repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`},
		{"missing repository", `{"job_id":"job-1","commit_sha":"abcdef1","mode":"review"}`},
		{"short commit", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef","mode":"review"}`},
		{"invalid mode", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"deploy"}`},
		{"zero pull request", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","pull_request":0}`},
		{"negative pull request", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","pull_request":-1}`},
		{"wrong pull request type", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","pull_request":"1"}`},
		{"wrong files type", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","files":"main.go"}`},
		{"wrong file item type", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","files":[1]}`},
		{"unknown field", `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","extra":true}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			newHandler().ServeHTTP(rec, req)
			assertErrorResponse(t, rec, http.StatusBadRequest)
		})
	}
}

func TestReviewRouteRejectsMalformedAndTrailingJSON(t *testing.T) {
	for _, body := range []string{
		`{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"`,
		`{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"} {"extra":true}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
		rec := httptest.NewRecorder()
		newHandler().ServeHTTP(rec, req)
		assertErrorResponse(t, rec, http.StatusBadRequest)
	}
}

func TestReviewRouteRejectsTrailingByteBeforeCompleteValue(t *testing.T) {
	body := `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"} {`
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
}

func TestReviewRouteRejectsNonJSONWhitespaceSuffix(t *testing.T) {
	body := "{\"job_id\":\"job-1\",\"repository\":\"org/repo\",\"commit_sha\":\"abcdef1\",\"mode\":\"review\"}\v"
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
}

func TestReviewRouteUsesBoundedErrorMessage(t *testing.T) {
	body := `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","` + strings.Repeat("x", 10000) + `":true}`
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
	if strings.Contains(rec.Body.String(), strings.Repeat("x", 100)) {
		t.Fatal("error response exposed caller-controlled decoder text")
	}
}

func TestReviewRouteValidatesBeforeReadingTrailingBody(t *testing.T) {
	reader := &readOnceThenError{data: []byte(`{"repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`)}
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", reader)
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusBadRequest)
	if reader.reads != 1 {
		t.Fatalf("body was read %d times; want validation before trailing-body read", reader.reads)
	}
}

type readOnceThenError struct {
	data  []byte
	reads int
}

func (r *readOnceThenError) Read(p []byte) (int, error) {
	r.reads++
	if r.reads > 1 {
		return 0, io.ErrUnexpectedEOF
	}
	return copy(p, r.data), nil
}

func TestReviewRouteRejectsOversizedBody(t *testing.T) {
	body := `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review","files":["` + strings.Repeat("x", int(maxReviewBodyBytes)) + `"]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusRequestEntityTooLarge)
}

func TestReviewRouteRejectsOversizedDeclaredBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(`{}`))
	req.ContentLength = maxReviewBodyBytes + 1
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusRequestEntityTooLarge)
}

func TestReviewStatusRouteReconcilesAcceptedSubmission(t *testing.T) {
	handler := newHandler()
	submit := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(`{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`))
	submitRecorder := httptest.NewRecorder()
	handler.ServeHTTP(submitRecorder, submit)
	if submitRecorder.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d, body = %s", submitRecorder.Code, submitRecorder.Body.String())
	}

	status := httptest.NewRequest(http.MethodGet, "/v1/reviews/job-1", nil)
	statusRecorder := httptest.NewRecorder()
	handler.ServeHTTP(statusRecorder, status)
	if statusRecorder.Code != http.StatusOK {
		t.Fatalf("status lookup = %d, body = %s", statusRecorder.Code, statusRecorder.Body.String())
	}
	var result ReviewResult
	if err := json.Unmarshal(statusRecorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.JobID != "job-1" || result.Status != StateQueued || len(result.Findings) != 0 {
		t.Fatalf("unexpected status result: %#v", result)
	}
}

func TestReviewStatusRouteReturnsNotFoundForUnknownJob(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/reviews/missing", nil)
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, req)
	assertErrorResponse(t, rec, http.StatusNotFound)
}

func TestRoutesAreExact(t *testing.T) {
	tests := []struct {
		method string
		path   string
		status int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/reviews", http.StatusBadRequest},
		{http.MethodGet, "/v1/reviews", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/reviews/job-1", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/reviews/", http.StatusNotFound},
		{http.MethodPost, "/v1/review", http.StatusNotFound},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		newHandler().ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s %s: status = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
	}
}

func assertErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, body = %s; want %d", rec.Code, rec.Body.String(), wantStatus)
	}
	var envelope ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error.Code == "" || envelope.Error.Message == "" {
		t.Fatalf("untyped or empty error envelope: %#v", envelope)
	}
}

func TestWebhookTenantQuotaBoundsBothQueueBackends(t *testing.T) {
	for _, mode := range []string{"in-memory", "persistent"} {
		t.Run(mode, func(t *testing.T) {
			var orchestrator *Orchestrator
			if mode == "persistent" {
				var err error
				orchestrator, err = NewPersistentOrchestrator(RetryPolicy{}, filepath.Join(t.TempDir(), "lifecycle.json"), PersistenceOptions{MaxJobs: 10})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				orchestrator = NewOrchestrator(RetryPolicy{})
			}
			authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{{
				Token: "webhook-identity", Principal: Principal{ID: "github", TenantID: "tenant-github", Repository: "org/repo", Role: RoleService},
			}}, 1)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Unix(1_700_000_000, 0)
			handler := githubWebhookHandlerWithAuthorizer(orchestrator, authorizer, GitHubWebhookConfig{
				Secret: []byte(webhookSecret), Clock: func() time.Time { return now },
				AllowedRepos: map[string]bool{"org/repo": true}, TenantID: "tenant-github", TrustedRelayFreshness: true,
			})
			first := httptest.NewRecorder()
			handler.ServeHTTP(first, signedWebhookRequest(t, "pull_request", mode+"-delivery-a", now, pullRequestPayload))
			second := httptest.NewRecorder()
			handler.ServeHTTP(second, signedWebhookRequest(t, "pull_request", mode+"-delivery-b", now, pullRequestPayload))
			if first.Code != http.StatusAccepted || second.Code != http.StatusForbidden {
				t.Fatalf("%s webhook quota statuses = %d and %d; want 202 then 403", mode, first.Code, second.Code)
			}
		})
	}
}
