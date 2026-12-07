package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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

func TestAuthorizationDeniesMissingAndCrossTenantCredentials(t *testing.T) {
	authorizer := testAuthorizer()
	handler := newHandlerWithAuthorizer(authorizer)
	body := `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`
	for name, headers := range map[string]map[string]string{
		"missing bearer": {},
		"wrong token":    {"Authorization": "Bearer wrong-token", "X-Veriforge-Tenant": "test-tenant"},
		"wrong tenant":   {"Authorization": "Bearer test-token", "X-Veriforge-Tenant": "other-tenant"},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
			for key, value := range headers {
				req.Header.Set(key, value)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			assertErrorResponse(t, rec, http.StatusForbidden)
		})
	}
	if records := authorizer.AuditRecords(); len(records) < 3 {
		t.Fatalf("audit records = %d, want denied attempts recorded", len(records))
	}
	for _, record := range authorizer.AuditRecords() {
		if strings.Contains(record.Principal, "wrong-token") || strings.Contains(record.TenantID, "wrong-token") {
			t.Fatal("audit retained credential material")
		}
	}
}

func TestRoleAuthorizationDeniesReviewerCancellation(t *testing.T) {
	authorizer, err := NewAuthorizer([]configuredPrincipal{
		{Token: "reviewer-token", Principal: Principal{ID: "reviewer-1", TenantID: "tenant-1", Repository: "org/repo", Role: RoleReviewer}},
		{Token: "service-token", Principal: Principal{ID: "svc-1", TenantID: "tenant-1", Repository: "org/repo", Role: RoleService}},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerWithAuthorizer(authorizer)
	body := `{"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer service-token")
	req.Header.Set("X-Veriforge-Tenant", "tenant-1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d, body = %s", rec.Code, rec.Body.String())
	}
	cancel := httptest.NewRequest(http.MethodPost, "/v1/reviews/job-1/cancel", nil)
	cancel.Header.Set("Authorization", "Bearer reviewer-token")
	cancel.Header.Set("X-Veriforge-Tenant", "tenant-1")
	cancelRec := httptest.NewRecorder()
	handler.ServeHTTP(cancelRec, cancel)
	assertErrorResponse(t, cancelRec, http.StatusForbidden)
}
