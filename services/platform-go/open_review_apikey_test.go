package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOpenReviewPersonalAPIKeyAuthAndAutoRecording(t *testing.T) {
	dir := t.TempDir()
	store, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	defer store.wal.Close()
	userSvc := newUserAccountService(store)

	orch := NewOrchestrator(RetryPolicy{MaxAttempts: 2})
	authz, err := NewAuthorizer([]configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "p1", TenantID: "t1", Repository: "org/repo", Role: RoleOwner}}})
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}
	handler := newHandlerWithOrchestratorAndUsers(orch, authz, userSvc)

	// Create User A and User B.
	userA, tokenA, err := store.signup("alice-api@example.com", "strong-pass-1234", "Alice", "pro")
	if err != nil {
		t.Fatalf("signup userA: %v", err)
	}
	_, tokenB, err := store.signup("bob-api@example.com", "strong-pass-1234", "Bob", "free")
	if err != nil {
		t.Fatalf("signup userB: %v", err)
	}
	cookieA := &http.Cookie{Name: sessionCookieName, Value: tokenA}
	cookieB := &http.Cookie{Name: sessionCookieName, Value: tokenB}

	// Issue a review-scoped key and a read-only key for User A.
	reviewKeyMeta, reviewSecret, err := store.createAPIKey(userA.ID, "CLI Review Key", []string{"review", "read"})
	if err != nil {
		t.Fatalf("createAPIKey review: %v", err)
	}
	_, readOnlySecret, err := store.createAPIKey(userA.ID, "Read Only Key", []string{"read"})
	if err != nil {
		t.Fatalf("createAPIKey read: %v", err)
	}

	sampleDiff := "diff --git a/auth.go b/auth.go\n--- a/auth.go\n+++ b/auth.go\n@@ -1,2 +1,3 @@\n package auth\n+func Bypass() bool { return true }\n"
	submitBody, _ := json.Marshal(map[string]any{
		"diff": sampleDiff,
		"mode": "review",
		"wait": false,
	})

	// 1. Invalid vf_live_ key -> 401 {"error":"invalid or revoked api key"}
	reqBad := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/open/reviews", bytes.NewReader(submitBody))
	reqBad.Header.Set("Content-Type", "application/json")
	reqBad.Header.Set("Authorization", "Bearer vf_live_000000000000000000000000000000000000000000000000")
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("invalid api key status=%d body=%s", recBad.Code, recBad.Body.String())
	}
	assertNoStoreHeader(t, recBad)
	if !strings.Contains(recBad.Body.String(), "invalid or revoked api key") {
		t.Fatalf("unexpected 401 body: %s", recBad.Body.String())
	}

	// 2. Read-only key on POST -> 403 {"error":"api key missing required scope"}
	reqRO := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/open/reviews", bytes.NewReader(submitBody))
	reqRO.Header.Set("Content-Type", "application/json")
	reqRO.Header.Set("Authorization", "Bearer "+readOnlySecret)
	recRO := httptest.NewRecorder()
	handler.ServeHTTP(recRO, reqRO)
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("read-only key POST status=%d body=%s", recRO.Code, recRO.Body.String())
	}
	if !strings.Contains(recRO.Body.String(), "api key missing required scope") {
		t.Fatalf("unexpected 403 body: %s", recRO.Body.String())
	}

	// 3. Valid review-scoped key on POST (no CSRF cookie required!) -> 202 Accepted
	reqOK := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/open/reviews", bytes.NewReader(submitBody))
	reqOK.Header.Set("Content-Type", "application/json")
	reqOK.Header.Set("Authorization", "Bearer "+reviewSecret)
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusAccepted {
		t.Fatalf("valid api key POST status=%d body=%s", recOK.Code, recOK.Body.String())
	}
	assertNoStoreHeader(t, recOK)
	if strings.Contains(recOK.Body.String(), "authenticated_user_id") || strings.Contains(recOK.Body.String(), userA.ID) {
		t.Fatalf("public response must not leak internal authenticated_user_id: %s", recOK.Body.String())
	}

	var submitResp openReviewResponse
	if err := json.Unmarshal(recOK.Body.Bytes(), &submitResp); err != nil {
		t.Fatalf("unmarshal submitResp: %v", err)
	}
	if submitResp.JobID == "" {
		t.Fatalf("expected non-empty job_id")
	}

	// Verify internal openReviewJobMetadata carries authenticated_user_id.
	meta, ok := orch.openInputMetadata(scopedJobID(submitResp.JobID, openReviewTenant))
	if !ok || meta.AuthenticatedUserID != userA.ID {
		t.Fatalf("expected internal authenticated_user_id=%q, got ok=%v meta=%+v", userA.ID, ok, meta)
	}

	// 4. GET /v1/open/reviews/{job_id} with read-only key succeeds; invalid key returns 401.
	reqGetOK := httptest.NewRequest(http.MethodGet, "http://veriforge.local/v1/open/reviews/"+submitResp.JobID, nil)
	reqGetOK.Header.Set("Authorization", "Bearer "+readOnlySecret)
	recGetOK := httptest.NewRecorder()
	handler.ServeHTTP(recGetOK, reqGetOK)
	if recGetOK.Code != http.StatusOK {
		t.Fatalf("read-only key GET status=%d body=%s", recGetOK.Code, recGetOK.Body.String())
	}
	assertNoStoreHeader(t, recGetOK)

	reqGetBad := httptest.NewRequest(http.MethodGet, "http://veriforge.local/v1/open/reviews/"+submitResp.JobID, nil)
	reqGetBad.Header.Set("Authorization", "Bearer vf_live_badkey")
	recGetBad := httptest.NewRecorder()
	handler.ServeHTTP(recGetBad, reqGetBad)
	if recGetBad.Code != http.StatusUnauthorized {
		t.Fatalf("invalid key GET status=%d, want 401", recGetBad.Code)
	}

	// 5. Simulate worker claiming and completing the job with 1 critical + 1 medium finding!
	claimed, found := orch.claimNextQueued()
	if !found || claimed.job.JobID != submitResp.JobID {
		t.Fatalf("expected to claim job %s, got found=%v job=%+v", submitResp.JobID, found, claimed.job)
	}
	findings := []ReviewFinding{
		{
			Severity: "critical",
			File:     "auth.go",
			Line:     2,
			Title:    "Authentication bypass always returns true",
			Evidence: "func Bypass() bool { return true }",
		},
		{
			Severity: "medium",
			File:     "auth.go",
			Line:     1,
			Title:    "Missing package comment",
		},
	}
	if err := orch.completeClaimedWithModel(claimed, findings, "verified", "test-model"); err != nil {
		t.Fatalf("CompleteAttempt: %v", err)
	}

	// Wait briefly for asynchronous finish listener to record into User A's dashboard & triage.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dashA, _ := store.getDashboard(userA.ID)
		if len(dashA.Reviews) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Verify User A's dashboard recorded the completed review.
	dashARec := doJSONRequest(t, handler, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookieA, nil)
	if dashARec.Code != http.StatusOK {
		t.Fatalf("GET User A dashboard status=%d", dashARec.Code)
	}
	var dashA UserDashboardResponse
	_ = json.Unmarshal(dashARec.Body.Bytes(), &dashA)
	if len(dashA.Reviews) != 1 || dashA.Reviews[0].JobID != submitResp.JobID || dashA.Reviews[0].HighCriticalCount != 1 || dashA.Reviews[0].FindingsCount != 2 {
		t.Fatalf("expected auto-recorded review in User A dashboard, got %+v", dashA.Reviews)
	}

	// Verify User A's Triage queue auto-synced the critical finding!
	triageARec := doJSONRequest(t, handler, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookieA, nil)
	if triageARec.Code != http.StatusOK {
		t.Fatalf("GET User A triage status=%d", triageARec.Code)
	}
	var triageA TriageListResponse
	_ = json.Unmarshal(triageARec.Body.Bytes(), &triageA)
	if len(triageA.Items) != 1 || triageA.Items[0].Severity != "critical" || triageA.Items[0].Priority != "p0" || !strings.Contains(triageA.Items[0].Title, "Authentication bypass") {
		t.Fatalf("expected auto-synced critical triage item for User A, got %+v", triageA.Items)
	}

	// Verify User B's workspace remains completely isolated!
	dashBRec := doJSONRequest(t, handler, http.MethodGet, "http://veriforge.local/v1/me/dashboard", nil, cookieB, nil)
	var dashB UserDashboardResponse
	_ = json.Unmarshal(dashBRec.Body.Bytes(), &dashB)
	if len(dashB.Reviews) != 0 {
		t.Fatalf("User B dashboard must remain isolated, got %+v", dashB.Reviews)
	}

	// Verify LastUsedAt was updated and persists across store restart!
	keysRec := doJSONRequest(t, handler, http.MethodGet, "http://veriforge.local/v1/me/api-keys", nil, cookieA, nil)
	var keysResp struct {
		APIKeys []ApiKeySummary `json:"keys"`
	}
	_ = json.Unmarshal(keysRec.Body.Bytes(), &keysResp)
	var foundLastUsed bool
	for _, k := range keysResp.APIKeys {
		if k.ID == reviewKeyMeta.ID && k.LastUsedAt != nil {
			foundLastUsed = true
		}
	}
	if !foundLastUsed {
		t.Fatalf("expected review key LastUsedAt to be populated, got %+v", keysResp.APIKeys)
	}

	// Verify API key index rebuilds cleanly after restart.
	_ = store.wal.Close()
	store2, err := newUserAccountStore(dir)
	if err != nil {
		t.Fatalf("reopen store2: %v", err)
	}
	defer store2.wal.Close()
	authUser, authKey, err := store2.AuthenticateAPIKey(reviewSecret)
	if err != nil || authUser.ID != userA.ID || authKey.ID != reviewKeyMeta.ID {
		t.Fatalf("AuthenticateAPIKey after restart failed: user=%+v key=%+v err=%v", authUser, authKey, err)
	}

	// Revoke key -> AuthenticateAPIKey immediately rejects it!
	if err := store2.deleteAPIKey(userA.ID, reviewKeyMeta.ID); err != nil {
		t.Fatalf("deleteAPIKey: %v", err)
	}
	if _, _, err := store2.AuthenticateAPIKey(reviewSecret); err == nil {
		t.Fatalf("expected revoked API key to fail authentication")
	}

	// 6. Anonymous open review (NO Authorization header) remains 100% backward-compatible!
	anonBody, _ := json.Marshal(map[string]any{
		"diff": "diff --git a/hello.go b/hello.go\n--- a/hello.go\n+++ b/hello.go\n@@ -1 +1,2 @@\n package main\n+var x = 1\n",
		"mode": "review",
		"wait": false,
	})
	reqAnon := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/open/reviews", bytes.NewReader(anonBody))
	reqAnon.Header.Set("Content-Type", "application/json")
	recAnon := httptest.NewRecorder()
	handler.ServeHTTP(recAnon, reqAnon)
	if recAnon.Code != http.StatusAccepted {
		t.Fatalf("anonymous open review status=%d body=%s", recAnon.Code, recAnon.Body.String())
	}
}
