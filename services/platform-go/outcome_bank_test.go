package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/outcomebank"
)

func setupOutcomeTestHandler(t *testing.T, includeSeed bool) (http.Handler, *Orchestrator, *outcomebank.Store, *userAccountService) {
	t.Helper()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "outcome-bank.json")
	store, err := outcomebank.OpenStore(outcomebank.StoreConfig{
		Path:               storePath,
		IncludeDogfoodSeed: includeSeed,
	})
	if err != nil {
		t.Fatalf("open outcome store: %v", err)
	}
	t.Setenv("VERIFORGE_USERS_DIR", filepath.Join(dir, "users"))
	t.Setenv("VERIFORGE_OUTCOME_WEIGHTS_ENABLED", "false")
	t.Setenv("VERIFORGE_RATE_LIMIT_ALLOWLIST", "")
	t.Setenv("VERIFORGE_OUTCOME_RATE_LIMIT", "5")
	t.Setenv("VERIFORGE_GITHUB_APP_WEBHOOK_SECRET", "test-ghapp-secret")

	auth, err := NewAuthorizer([]configuredPrincipal{{
		Token: "platform-bearer-token",
		Principal: Principal{
			ID:         "svc-1",
			TenantID:   "tenant-1",
			Repository: "veriforgeai/veriforge",
			Role:       RoleOwner,
		},
	}})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}
	users, err := newUserAccountServiceFromEnv()
	if err != nil {
		t.Fatalf("new user account service: %v", err)
	}
	orch := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newHandlerWithOrchestratorUsersAndOutcomes(orch, auth, users, store)
	return handler, orch, store, users
}

func TestOutcomeSubmitRequiresAuthAndRejectsCodeFields(t *testing.T) {
	handler, _, _, _ := setupOutcomeTestHandler(t, false)

	fp := outcomebank.HashFindingFingerprint("open-1", "a.go", 12, "Unchecked error")
	validBody := `{"finding_fingerprint":"` + fp + `","outcome":"fixed","category":"error-handling","language":"Go","pattern_ids":["pb-go-unchecked-err"],"source":"cli"}`

	// Unauthenticated -> 401.
	req := httptest.NewRequest(http.MethodPost, "/v1/outcomes", strings.NewReader(validBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d: %s", rec.Code, rec.Body.String())
	}

	// Authenticated with platform bearer token, but payload contains source code -> 400.
	codeBody := `{"finding_fingerprint":"` + fp + `","outcome":"fixed","code":"func bad() {}"}`
	req2 := httptest.NewRequest(http.MethodPost, "/v1/outcomes", strings.NewReader(codeBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer platform-bearer-token")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when code field present, got %d: %s", rec2.Code, rec2.Body.String())
	}

	// Authenticated, spoofing source=seed_dogfood or github_app -> 400.
	spoofBody := `{"finding_fingerprint":"` + fp + `","outcome":"fixed","source":"seed_dogfood"}`
	req3 := httptest.NewRequest(http.MethodPost, "/v1/outcomes", strings.NewReader(spoofBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Authorization", "Bearer platform-bearer-token")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on spoofed source, got %d: %s", rec3.Code, rec3.Body.String())
	}

	// Valid authenticated submission -> 201 Created.
	req4 := httptest.NewRequest(http.MethodPost, "/v1/outcomes", strings.NewReader(validBody))
	req4.Header.Set("Content-Type", "application/json")
	req4.Header.Set("Authorization", "Bearer platform-bearer-token")
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec4.Code, rec4.Body.String())
	}

	// Public outcome-stats reflects the exact recorded outcome without private fields.
	statsRec := httptest.NewRecorder()
	handler.ServeHTTP(statsRec, httptest.NewRequest(http.MethodGet, "/v1/open/outcome-stats", nil))
	if statsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on outcome-stats, got %d", statsRec.Code)
	}
	if strings.Contains(statsRec.Body.String(), fp) || strings.Contains(statsRec.Body.String(), "tenant-1") {
		t.Fatalf("public outcome-stats must never leak fingerprints or actor IDs: %s", statsRec.Body.String())
	}
	var stats outcomeStatsResponse
	if err := json.Unmarshal(statsRec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 || stats.ByOutcome["fixed"] != 1 || stats.AcceptanceRate != 1.0 || stats.WeightsEnabled {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	// bank-stats includes outcome_bank while preserving bug_bank and security_bank.
	bankRec := httptest.NewRecorder()
	handler.ServeHTTP(bankRec, httptest.NewRequest(http.MethodGet, "/v1/open/bank-stats", nil))
	if bankRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on bank-stats, got %d", bankRec.Code)
	}
	var bankBody struct {
		BugBank     bankAggregate              `json:"bug_bank"`
		OutcomeBank outcomebank.AggregateStats `json:"outcome_bank"`
	}
	if err := json.Unmarshal(bankRec.Body.Bytes(), &bankBody); err != nil {
		t.Fatal(err)
	}
	if !bankBody.BugBank.Available || bankBody.BugBank.Total <= 0 {
		t.Fatalf("bug_bank must remain intact: %+v", bankBody.BugBank)
	}
	if !bankBody.OutcomeBank.Available || bankBody.OutcomeBank.Total != 1 {
		t.Fatalf("outcome_bank in bank-stats mismatch: %+v", bankBody.OutcomeBank)
	}
}

func TestOutcomeSubmitWithPersonalAPIKeyAndJobIDLookup(t *testing.T) {
	handler, orch, _, users := setupOutcomeTestHandler(t, false)

	// Create user + personal API key with review scope.
	profile, _, err := users.store.signup("dev@example.com", "strongpassword123", "Dev", "free")
	if err != nil {
		t.Fatalf("signup: %v", err)
	}
	_, rawSecret, err := users.store.createAPIKey(profile.ID, "cli-key", []string{"review"})
	if err != nil {
		t.Fatalf("createAPIKey: %v", err)
	}

	// Admit and complete a synthetic open review job with 1 finding + bug_bank hint.
	jobID := "open-0123456789abcdef01234567"
	_, _, err = orch.SubmitOwnedDeterministic(ReviewJob{
		JobID:      jobID,
		Repository: "veriforgeai/veriforge",
		CommitSHA:  strings.Repeat("a", 40),
		Mode:       "review",
	}, "det-key-1", openReviewTenant, openReviewJobMetadata{})
	if err != nil {
		t.Fatalf("submit job: %v", err)
	}
	claimed, ok := orch.claimNextQueued()
	if !ok {
		t.Fatal("claimNextQueued returned false")
	}
	err = orch.finishClaimed(claimed, StateCompleted, []ReviewFinding{{
		Severity:  "high",
		File:      "pkg/handler.go",
		Line:      42,
		Title:     "Missing nil check",
		Validated: true,
	}}, "reviewed", "test-model", nil, nil, &BugBankMetadata{
		Assisted: true,
		Entries: []BugBankInjectedEntry{{
			ID:         "pb-go-nil-deref",
			Class:      "nil-deref",
			Language:   "Go",
			Similarity: 0.88,
		}},
	})
	if err != nil {
		t.Fatalf("finishClaimed: %v", err)
	}

	payload := `{"job_id":"` + jobID + `","finding_index":0,"outcome":"accepted","category":"error-handling","repo":"veriforgeai/veriforge","source":"mcp"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/outcomes", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+rawSecret)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created via vf_live_ key, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp outcomeSubmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Language != "Go" || len(resp.PatternIDs) != 1 || resp.PatternIDs[0] != "pb-go-nil-deref" {
		t.Fatalf("expected auto-derived language=Go and pattern_ids=[pb-go-nil-deref], got %+v", resp)
	}
	if resp.Source != outcomebank.SourceMCP {
		t.Fatalf("expected source=mcp, got %q", resp.Source)
	}
}

func TestOutcomeRateLimitEnforced(t *testing.T) {
	handler, _, _, _ := setupOutcomeTestHandler(t, false)
	// Rate limit configured to 5 in setupOutcomeTestHandler.
	for i := 0; i < 6; i++ {
		fp := outcomebank.HashFindingFingerprint("open-rl", "a.go", i, "finding")
		body := `{"finding_fingerprint":"` + fp + `","outcome":"accepted"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/outcomes", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer platform-bearer-token")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if i < 5 && rec.Code != http.StatusCreated {
			t.Fatalf("req %d expected 201, got %d", i, rec.Code)
		}
		if i == 5 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("req 5 expected 429 rate limit, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}

func TestGitHubAppSignedWebhookOutcomeCommand(t *testing.T) {
	handler, _, _, _ := setupOutcomeTestHandler(t, false)

	sign := func(body []byte) string {
		mac := hmac.New(sha256.New, []byte("test-ghapp-secret"))
		mac.Write(body)
		return "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}

	// Normal comment (not a /veriforge outcome command) preserves existing ignored behavior.
	normalBody := []byte(`{"action":"created","installation":{"id":42},"repository":{"full_name":"veriforgeai/veriforge"},"sender":{"login":"dev","type":"User"},"pull_request":{"number":99},"comment":{"id":1001,"body":"LGTM!","path":"pkg/a.go"}}`)
	reqNormal := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github-app", bytes.NewReader(normalBody))
	reqNormal.Header.Set("X-GitHub-Event", "pull_request_review_comment")
	reqNormal.Header.Set("X-Hub-Signature-256", sign(normalBody))
	recNormal := httptest.NewRecorder()
	handler.ServeHTTP(recNormal, reqNormal)
	if recNormal.Code != http.StatusOK || !strings.Contains(recNormal.Body.String(), `"ignored"`) {
		t.Fatalf("normal comment should remain ignored, got %d: %s", recNormal.Code, recNormal.Body.String())
	}

	// Signed /veriforge outcome command records outcome with source=github_app.
	cmdBody := []byte(`{"action":"created","installation":{"id":42},"repository":{"full_name":"veriforgeai/veriforge"},"sender":{"login":"dev","type":"User"},"pull_request":{"number":99},"comment":{"id":1002,"in_reply_to_id":900,"body":"/veriforge outcome false_positive category=security patterns=pb-go-auth-01\nsome extra discussion that must never be stored","path":"services/platform-go/auth.go"}}`)
	reqCmd := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github-app", bytes.NewReader(cmdBody))
	reqCmd.Header.Set("X-GitHub-Event", "pull_request_review_comment")
	reqCmd.Header.Set("X-Hub-Signature-256", sign(cmdBody))
	recCmd := httptest.NewRecorder()
	handler.ServeHTTP(recCmd, reqCmd)
	if recCmd.Code != http.StatusCreated {
		t.Fatalf("expected 201 for signed outcome command, got %d: %s", recCmd.Code, recCmd.Body.String())
	}

	// Verify aggregate reflects github_app source and Go language.
	statsRec := httptest.NewRecorder()
	handler.ServeHTTP(statsRec, httptest.NewRequest(http.MethodGet, "/v1/open/outcome-stats", nil))
	var stats outcomeStatsResponse
	if err := json.Unmarshal(statsRec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 || stats.ByOutcome["false_positive"] != 1 || stats.BySource["github_app"] != 1 || stats.ByLanguage["Go"] != 1 {
		t.Fatalf("unexpected stats after github_app command: %+v", stats)
	}
	_ = time.Second
}
