package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testOpenBudget(hourly, daily, globalConcurrency, perIPConcurrency int) *openBudget {
	return &openBudget{
		hourlyLimit:       hourly,
		dailyLimit:        daily,
		globalConcurrency: globalConcurrency,
		perIPConcurrency:  perIPConcurrency,
		pending:           make(map[uint64]string),
		inFlight:          make(map[string]string),
		now:               func() time.Time { return time.Now().UTC() },
	}
}

// IP rotation must not reset the allowance: distinct source IPs share one
// global hourly budget.
func TestOpenBudgetIPRotationExhaustsGlobalHourly(t *testing.T) {
	budget := testOpenBudget(3, 100, 100, 100)
	for i := 0; i < 3; i++ {
		reservation, denial := budget.reserve(fmt.Sprintf("203.0.113.%d", i+1))
		if denial != nil {
			t.Fatalf("reserve %d denied: %+v", i, denial)
		}
		budget.release(reservation, false)
	}
	_, denial := budget.reserve("198.51.100.9")
	if denial == nil || denial.status != http.StatusTooManyRequests || denial.code != "open_budget_exhausted_hourly" {
		t.Fatalf("expected hourly budget 429, got %+v", denial)
	}
	if denial.retryAfter <= 0 || denial.retryAfter > time.Hour {
		t.Fatalf("retryAfter out of range: %v", denial.retryAfter)
	}
	if denial.budget.HourlyRemaining != 0 {
		t.Fatalf("expected 0 hourly remaining, got %+v", denial.budget)
	}
}

func TestOpenBudgetDailyCapAndWindowReset(t *testing.T) {
	budget := testOpenBudget(100, 2, 100, 100)
	now := time.Now().UTC()
	budget.now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		reservation, denial := budget.reserve("203.0.113.1")
		if denial != nil {
			t.Fatalf("reserve %d denied: %+v", i, denial)
		}
		budget.release(reservation, false)
	}
	_, denial := budget.reserve("203.0.113.2")
	if denial == nil || denial.code != "open_budget_exhausted_daily" {
		t.Fatalf("expected daily budget denial, got %+v", denial)
	}
	// After the 24h window slides past the charges, admission resumes.
	now = now.Add(24*time.Hour + time.Second)
	reservation, denial := budget.reserve("203.0.113.2")
	if denial != nil {
		t.Fatalf("reserve after window reset denied: %+v", denial)
	}
	budget.release(reservation, false)
}

func TestOpenBudgetConcurrencyLimits(t *testing.T) {
	budget := testOpenBudget(100, 100, 2, 1)
	first, denial := budget.reserve("203.0.113.1")
	if denial != nil {
		t.Fatalf("first reserve denied: %+v", denial)
	}
	// Same IP again: per-IP in-flight cap.
	if _, denial := budget.reserve("203.0.113.1"); denial == nil || denial.code != "open_concurrency_limit" {
		t.Fatalf("expected per-IP concurrency denial, got %+v", denial)
	}
	second, denial := budget.reserve("203.0.113.2")
	if denial != nil {
		t.Fatalf("second reserve denied: %+v", denial)
	}
	// Third distinct IP: global in-flight cap.
	if _, denial := budget.reserve("203.0.113.3"); denial == nil || denial.code != "open_concurrency_limit" {
		t.Fatalf("expected global concurrency denial, got %+v", denial)
	}
	// Finishing a job frees its slot.
	budget.attachJob(first, "open-aaaaaaaaaaaaaaaaaaaaaaaa")
	budget.finish("open-aaaaaaaaaaaaaaaaaaaaaaaa")
	third, denial := budget.reserve("203.0.113.3")
	if denial != nil {
		t.Fatalf("reserve after finish denied: %+v", denial)
	}
	budget.release(second, true)
	budget.release(third, true)
	// Refunds return the budget charges for second/third; first stands.
	if status := budget.status(); status.HourlyRemaining != 99 {
		t.Fatalf("expected 99 hourly remaining after refunds, got %+v", status)
	}
}

func TestOpenBudgetPersistenceAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "open-budget.json")
	t.Setenv("VERIFORGE_OPEN_BUDGET_STATE_PATH", path)
	t.Setenv("VERIFORGE_OPEN_BUDGET_HOURLY", "2")
	t.Setenv("VERIFORGE_OPEN_BUDGET_DAILY", "10")
	first := newOpenBudgetFromEnv()
	for i := 0; i < 2; i++ {
		reservation, denial := first.reserve(fmt.Sprintf("203.0.113.%d", i+1))
		if denial != nil {
			t.Fatalf("reserve %d denied: %+v", i, denial)
		}
		first.release(reservation, false)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("state file missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %o, want 600", info.Mode().Perm())
	}
	// A fresh instance (container recreate) sees the same spent budget.
	second := newOpenBudgetFromEnv()
	if _, denial := second.reserve("198.51.100.1"); denial == nil || denial.code != "open_budget_exhausted_hourly" {
		t.Fatalf("expected persisted hourly exhaustion, got %+v", denial)
	}
}

func TestOpenBudgetCorruptStateFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "open-budget.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERIFORGE_OPEN_BUDGET_STATE_PATH", path)
	budget := newOpenBudgetFromEnv()
	_, denial := budget.reserve("203.0.113.1")
	if denial == nil || denial.status != http.StatusServiceUnavailable || denial.code != "open_budget_unavailable" {
		t.Fatalf("expected fail-closed 503, got %+v", denial)
	}
}

func openBudgetTestDiff(name string) string {
	return fmt.Sprintf("diff --git a/%s.go b/%s.go\n--- a/%s.go\n+++ b/%s.go\n@@ -1,2 +1,3 @@\n package main\n+func %s() bool { return true }\n", name, name, name, name, name)
}

func postOpenBudgetReview(t *testing.T, handler http.Handler, remoteAddr, diff, apiKey string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"diff": diff, "mode": "review", "wait": false})
	req := httptest.NewRequest(http.MethodPost, "/v1/open/reviews", bytes.NewReader(body))
	req.RemoteAddr = remoteAddr
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// End to end: rotating IPs exhaust the global budget and get an honest 429;
// an authenticated API-key request still succeeds afterwards.
func TestOpenReviewGlobalBudget429AndAuthenticatedBypass(t *testing.T) {
	t.Setenv("VERIFORGE_OPEN_BUDGET_HOURLY", "2")
	t.Setenv("VERIFORGE_OPEN_BUDGET_DAILY", "100")
	t.Setenv("VERIFORGE_OPEN_BUDGET_GLOBAL_CONCURRENCY", "100")
	t.Setenv("VERIFORGE_OPEN_BUDGET_PER_IP_CONCURRENCY", "100")
	t.Setenv("VERIFORGE_OPEN_BUDGET_STATE_PATH", filepath.Join(t.TempDir(), "open-budget.json"))

	store, err := newUserAccountStore(t.TempDir())
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}
	defer store.wal.Close()
	user, _, err := store.signup("budget@example.com", "strong-pass-1234", "Budget", "pro")
	if err != nil {
		t.Fatalf("signup: %v", err)
	}
	_, reviewSecret, err := store.createAPIKey(user.ID, "Budget Key", []string{"review", "read"})
	if err != nil {
		t.Fatalf("createAPIKey: %v", err)
	}

	orch := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newIsolatedOpenReviewService(t, orch)
	service.setUserAccounts(newUserAccountService(store))
	handler := service.submitHandler()

	for i, ip := range []string{"203.0.113.1:1000", "203.0.113.2:1000"} {
		rec := postOpenBudgetReview(t, handler, ip, openBudgetTestDiff(fmt.Sprintf("Anon%d", i)), "")
		if rec.Code != http.StatusAccepted {
			t.Fatalf("anonymous submit %d status=%d body=%s", i, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Veriforge-Open-Budget-Hourly-Limit") != "2" {
			t.Fatalf("missing budget headers: %v", rec.Header())
		}
	}
	// Third anonymous submission from yet another IP: global budget spent.
	rec := postOpenBudgetReview(t, handler, "198.51.100.7:1000", openBudgetTestDiff("AnonThird"), "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "open_budget_exhausted_hourly") {
		t.Fatalf("expected hourly budget code, body=%s", rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header")
	}
	if rec.Header().Get("X-Veriforge-Open-Budget-Hourly-Remaining") != "0" {
		t.Fatalf("expected 0 remaining header, got %q", rec.Header().Get("X-Veriforge-Open-Budget-Hourly-Remaining"))
	}
	// Authenticated API-key traffic bypasses the anonymous global budget.
	rec = postOpenBudgetReview(t, handler, "198.51.100.7:1000", openBudgetTestDiff("Authed"), reviewSecret)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("authenticated submit status=%d body=%s", rec.Code, rec.Body.String())
	}
}
