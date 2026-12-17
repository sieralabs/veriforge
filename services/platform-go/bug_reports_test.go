package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newBugReportTestHandler(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("VERIFORGE_BUG_REPORTS_DIR", dir)
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordingsTempDir(t))
	// Use a clean allowlist so tests can exercise per-IP rate limits on 203.0.113.x.
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "159.89.197.202,localhost")
	a, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{{Token: "secret-token", Principal: Principal{ID: "u", TenantID: "t", Repository: "org/repo", Role: RoleOwner}}}, defaultTenantQuota)
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}
	return newHandlerWithAuthorizer(a), dir
}

func TestBugReportCreateAndGetRoundTrip(t *testing.T) {
	handler, dir := newBugReportTestHandler(t)

	payload := map[string]any{
		"title":       "  Missed null check in parser  ",
		"description": "Empty input causes nil dereference in parseHeader.",
		"category":    "missed-bug",
		"review_id":   "open-0123456789abcdef01234567",
		"repo":        "owner/repo",
		"url":         "https://github.com/owner/repo/pull/42",
		"contact":     "dev@example.com",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/open/bug-reports", bytes.NewReader(raw))
	req.RemoteAddr = "203.0.113.10:12345"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}
	var created bugReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if !bugReportIDPattern.MatchString(created.ID) {
		t.Fatalf("unexpected bug report id %q", created.ID)
	}
	if created.Status != bugReportStatusReceived {
		t.Fatalf("expected status %q, got %q", bugReportStatusReceived, created.Status)
	}
	if created.Title != "Missed null check in parser" {
		t.Fatalf("expected trimmed title, got %q", created.Title)
	}
	if created.Category != "missed-bug" {
		t.Fatalf("expected category missed-bug, got %q", created.Category)
	}
	if created.ReviewID != "open-0123456789abcdef01234567" || created.Repo != "owner/repo" || created.URL != "https://github.com/owner/repo/pull/42" {
		t.Fatalf("unexpected optional fields in response: %+v", created)
	}
	if rec.Header().Get("Location") != "/v1/open/bug-reports/"+created.ID {
		t.Fatalf("unexpected Location header %q", rec.Header().Get("Location"))
	}
	if rec.Header().Get("RateLimit-Limit") == "" || rec.Header().Get("RateLimit-Remaining") == "" {
		t.Fatalf("expected RateLimit headers on POST response")
	}
	// Contact is persisted on disk for triage, not echoed in public HTTP responses.
	if strings.Contains(rec.Body.String(), "dev@example.com") {
		t.Fatalf("contact should not be echoed in public response: %s", rec.Body.String())
	}

	// Verify persisted record on disk including contact.
	onDiskPath := filepath.Join(dir, created.ID+".json")
	diskBytes, err := os.ReadFile(onDiskPath)
	if err != nil {
		t.Fatalf("expected persisted file at %s: %v", onDiskPath, err)
	}
	var persisted bugReportRecord
	if err := json.Unmarshal(diskBytes, &persisted); err != nil {
		t.Fatalf("decode persisted record: %v", err)
	}
	if persisted.ID != created.ID || persisted.Contact != "dev@example.com" || persisted.Status != bugReportStatusReceived {
		t.Fatalf("unexpected persisted record: %+v", persisted)
	}

	// Verify GET /v1/open/bug-reports/{id} works without auth and across a fresh handler instance.
	freshHandler := newHandler()
	getReq := httptest.NewRequest(http.MethodGet, "/v1/open/bug-reports/"+created.ID, nil)
	getReq.RemoteAddr = "203.0.113.10:12346"
	getRec := httptest.NewRecorder()
	freshHandler.ServeHTTP(getRec, getReq)

	if getRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on GET, got %d: %s", getRec.Code, getRec.Body.String())
	}
	var fetched bugReportResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &fetched); err != nil {
		t.Fatalf("decode GET response: %v", err)
	}
	if fetched.ID != created.ID || fetched.Status != bugReportStatusReceived || fetched.Title != created.Title || fetched.Category != "missed-bug" {
		t.Fatalf("unexpected GET response: %+v", fetched)
	}
	if strings.Contains(getRec.Body.String(), "dev@example.com") {
		t.Fatalf("contact should not be leaked on GET: %s", getRec.Body.String())
	}
}

func TestBugReportDefaultsAndAllCategories(t *testing.T) {
	handler, _ := newBugReportTestHandler(t)

	// Default category when omitted.
	req := httptest.NewRequest(http.MethodPost, "/v1/open/bug-reports", strings.NewReader(`{"title":"Crash on empty diff","description":"CLI crashed when diff was empty."}`))
	req.RemoteAddr = "127.0.0.1:4000"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp bugReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Category != "other" {
		t.Fatalf("expected default category 'other', got %q", resp.Category)
	}

	for _, category := range []string{"missed-bug", "false-positive", "product-bug", "other"} {
		body, _ := json.Marshal(map[string]string{
			"title":       "Report for " + category,
			"description": "Details for " + category,
			"category":    category,
		})
		r := httptest.NewRequest(http.MethodPost, "/v1/open/bug-reports", bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:4001"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("category %q: expected 201, got %d: %s", category, w.Code, w.Body.String())
		}
		var out bugReportResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("category %q: decode: %v", category, err)
		}
		if out.Category != category {
			t.Fatalf("expected category %q, got %q", category, out.Category)
		}
	}
}

func TestBugReportValidationAndBodyCap(t *testing.T) {
	handler, _ := newBugReportTestHandler(t)

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "missing title",
			body:       `{"description":"details"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "blank title",
			body:       `{"title":"   ","description":"details"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "missing description",
			body:       `{"title":"bug"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "title over cap",
			body:       `{"title":"` + strings.Repeat("a", maxBugReportTitleChars+1) + `","description":"ok"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "description over cap",
			body:       `{"title":"ok","description":"` + strings.Repeat("b", maxBugReportDescriptionChars+1) + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "invalid category",
			body:       `{"title":"ok","description":"ok","category":"feature-request"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "review_id over cap",
			body:       `{"title":"ok","description":"ok","review_id":"` + strings.Repeat("r", maxBugReportReviewIDChars+1) + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "repo over cap",
			body:       `{"title":"ok","description":"ok","repo":"` + strings.Repeat("x", maxBugReportRepoChars+1) + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "contact over cap",
			body:       `{"title":"ok","description":"ok","contact":"` + strings.Repeat("c", maxBugReportContactChars+1) + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "invalid url scheme",
			body:       `{"title":"ok","description":"ok","url":"javascript:alert(1)"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "url with credentials",
			body:       `{"title":"ok","description":"ok","url":"https://user:pass@example.com/pr/1"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "unknown field",
			body:       `{"title":"ok","description":"ok","extra":"nope"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "trailing json",
			body:       `{"title":"ok","description":"ok"}{"title":"second"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "nul byte in title",
			body:       `{"title":"ok\u0000bad","description":"ok"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_bug_report",
		},
		{
			name:       "body exceeds 64 KiB cap",
			body:       `{"title":"ok","description":"` + strings.Repeat("z", int(maxBugReportBodyBytes)+100) + `"}`,
			wantStatus: http.StatusRequestEntityTooLarge,
			wantCode:   "request_too_large",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/open/bug-reports", strings.NewReader(tc.body))
			req.RemoteAddr = "127.0.0.1:4100"
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("expected status %d, got %d: %s", tc.wantStatus, rec.Code, rec.Body.String())
			}
			var errResp ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if errResp.Error.Code != tc.wantCode {
				t.Fatalf("expected error code %q, got %q (%s)", tc.wantCode, errResp.Error.Code, errResp.Error.Message)
			}
		})
	}
}

func TestBugReportGetNotFoundAndInvalidID(t *testing.T) {
	handler, _ := newBugReportTestHandler(t)

	for _, path := range []string{
		"/v1/open/bug-reports/bug-0123456789abcdef01234567",
		"/v1/open/bug-reports/not-a-valid-id",
		"/v1/open/bug-reports/open-0123456789abcdef01234567",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:4200"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d: %s", path, rec.Code, rec.Body.String())
		}
		var errResp ErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
			t.Fatalf("%s: decode error: %v", path, err)
		}
		if errResp.Error.Code != "bug_report_not_found" {
			t.Fatalf("%s: expected bug_report_not_found, got %q", path, errResp.Error.Code)
		}
	}
}

func TestBugReportRateLimitAndStorageRefund(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_RATE_LIMIT_PER_IP", "2")
	t.Setenv("VERIFORGE_OPEN_RATE_WINDOW", "1h")
	handler, _ := newBugReportTestHandler(t)

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/bug-reports", strings.NewReader(`{"title":"bug","description":"desc"}`))
		req.RemoteAddr = "203.0.113.55:5000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("request %d: expected 201, got %d: %s", i+1, rec.Code, rec.Body.String())
		}
	}

	// Third submission from the same non-allowlisted IP should be rate limited.
	req := httptest.NewRequest(http.MethodPost, "/v1/open/bug-reports", strings.NewReader(`{"title":"bug 3","description":"desc 3"}`))
	req.RemoteAddr = "203.0.113.55:5001"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429")
	}

	// Persistence failure should return 503 and refund the rate-limit charge.
	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("file"), 0o600); err != nil {
		t.Fatalf("write blocking file: %v", err)
	}
	t.Setenv("VERIFORGE_BUG_REPORTS_DIR", blockingFile)
	failingHandler := newHandler()

	failReq := httptest.NewRequest(http.MethodPost, "/v1/open/bug-reports", strings.NewReader(`{"title":"bug","description":"desc"}`))
	failReq.RemoteAddr = "203.0.113.77:5002"
	failRec := httptest.NewRecorder()
	failingHandler.ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on storage failure, got %d: %s", failRec.Code, failRec.Body.String())
	}
	if failRec.Header().Get("RateLimit-Remaining") != "2" {
		t.Fatalf("expected refunded RateLimit-Remaining=2, got %q", failRec.Header().Get("RateLimit-Remaining"))
	}
}

func TestBugReportStoreQuotaEvictsOldest(t *testing.T) {
	dir := t.TempDir()
	store := newBugReportStore(dir, defaultBugReportsMaxBytes, 2)

	ids := []string{
		"bug-000000000000000000000001",
		"bug-000000000000000000000002",
		"bug-000000000000000000000003",
	}
	baseTime := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	for i, id := range ids {
		rec := bugReportRecord{
			Version:     bugReportVersion,
			ID:          id,
			Status:      bugReportStatusReceived,
			Title:       "title",
			Description: "description",
			Category:    "other",
			CreatedAt:   baseTime.Add(time.Duration(i) * time.Minute),
		}
		if err := store.save(rec); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
		// Give files deterministic increasing mtimes so oldest eviction is unambiguous.
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(filepath.Join(dir, id+".json"), ts, ts)
	}

	if _, exists, err := store.load(ids[0]); err != nil || exists {
		t.Fatalf("expected oldest report %s to be evicted, got exists=%v err=%v", ids[0], exists, err)
	}
	for _, kept := range ids[1:] {
		if _, exists, err := store.load(kept); err != nil || !exists {
			t.Fatalf("expected %s to remain, got exists=%v err=%v", kept, exists, err)
		}
	}
}
