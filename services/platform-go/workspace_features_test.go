package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func signupTestUser(t *testing.T, mux http.Handler, email string) (UserProfile, *http.Cookie) {
	t.Helper()
	rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/auth/signup", map[string]any{
		"email":    email,
		"password": "correct-horse-battery",
		"plan":     "pro",
	}, nil, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("signup %s status = %d, body = %s", email, rec.Code, rec.Body.String())
	}
	var resp struct {
		User UserProfile `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode signup response: %v", err)
	}
	return resp.User, findSessionCookie(t, rec)
}

func TestWorkspaceFeaturesAuthCSRFAndBodyGuards(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)

	// 1. All 14 endpoints MUST reject unauthenticated requests with 401 + Cache-Control: no-store.
	unauthCases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/me/triage", nil},
		{http.MethodPost, "/v1/me/triage", map[string]any{"title": "Bug", "repository": "acme/api"}},
		{http.MethodPatch, "/v1/me/triage/trg_001122334455", map[string]any{"status": "resolved"}},
		{http.MethodDelete, "/v1/me/triage/trg_001122334455", nil},
		{http.MethodGet, "/v1/me/automations", nil},
		{http.MethodPost, "/v1/me/automations", map[string]any{"name": "Rule", "trigger": "pr_opened", "action": "auto_review"}},
		{http.MethodPatch, "/v1/me/automations/aut_001122334455", map[string]any{"enabled": false}},
		{http.MethodPost, "/v1/me/automations/aut_001122334455/test", nil},
		{http.MethodDelete, "/v1/me/automations/aut_001122334455", nil},
		{http.MethodGet, "/v1/me/slack", nil},
		{http.MethodPut, "/v1/me/slack", map[string]any{"webhook_url": "https://hooks.slack.com/services/T1/B1/abcd1234", "channel_name": "#sec", "min_severity": "high"}},
		{http.MethodPost, "/v1/me/slack/test", nil},
		{http.MethodDelete, "/v1/me/slack", nil},
		{http.MethodGet, "/v1/me/analytics", nil},
	}
	for _, tc := range unauthCases {
		rec := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s status = %d, want 401 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		assertNoStoreHeader(t, rec)
	}

	_, cookie := signupTestUser(t, mux, "guards@example.com")

	// 2. CSRF checks (cross-origin Origin & Sec-Fetch-Site: cross-site) -> 403.
	csrfCases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/me/triage", map[string]any{"title": "Bug", "repository": "acme/api"}},
		{http.MethodPatch, "/v1/me/triage/trg_001122334455", map[string]any{"status": "resolved"}},
		{http.MethodDelete, "/v1/me/triage/trg_001122334455", nil},
		{http.MethodPost, "/v1/me/automations", map[string]any{"name": "Rule", "trigger": "pr_opened", "action": "auto_review"}},
		{http.MethodPatch, "/v1/me/automations/aut_001122334455", map[string]any{"enabled": false}},
		{http.MethodPost, "/v1/me/automations/aut_001122334455/test", nil},
		{http.MethodDelete, "/v1/me/automations/aut_001122334455", nil},
		{http.MethodPut, "/v1/me/slack", map[string]any{"channel_name": "#sec", "min_severity": "high"}},
		{http.MethodPost, "/v1/me/slack/test", nil},
		{http.MethodDelete, "/v1/me/slack", nil},
	}
	for _, tc := range csrfCases {
		recOrigin := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, cookie, map[string]string{
			"Origin": "https://evil.example",
		})
		if recOrigin.Code != http.StatusForbidden {
			t.Fatalf("cross-origin %s %s status = %d, want 403", tc.method, tc.path, recOrigin.Code)
		}
		recSite := doJSONRequest(t, mux, tc.method, "http://veriforge.local"+tc.path, tc.body, cookie, map[string]string{
			"Sec-Fetch-Site": "cross-site",
		})
		if recSite.Code != http.StatusForbidden {
			t.Fatalf("cross-site %s %s status = %d, want 403", tc.method, tc.path, recSite.Code)
		}
	}

	// 3. Content-Type check (text/plain -> 415).
	reqCT := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/me/triage", strings.NewReader(`{"title":"x","repository":"a/b"}`))
	reqCT.Header.Set("Content-Type", "text/plain")
	reqCT.AddCookie(cookie)
	recCT := httptest.NewRecorder()
	mux.ServeHTTP(recCT, reqCT)
	if recCT.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong content-type status = %d, want 415", recCT.Code)
	}

	// 4. Unknown fields (including client-supplied user_id) -> 400.
	unknownRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title":      "Valid",
		"repository": "acme/api",
		"user_id":    "usr_0000000000000000",
	}, cookie, nil)
	if unknownRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown user_id field status = %d, want 400", unknownRec.Code)
	}

	// 5. Trailing garbage after JSON object -> 400.
	reqTrail := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/me/triage", strings.NewReader(`{"title":"Valid","repository":"acme/api"}{"extra":1}`))
	reqTrail.Header.Set("Content-Type", "application/json")
	reqTrail.AddCookie(cookie)
	recTrail := httptest.NewRecorder()
	mux.ServeHTTP(recTrail, reqTrail)
	if recTrail.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON status = %d, want 400", recTrail.Code)
	}

	// 6. Oversized body (> 64 KiB) -> 413.
	hugeBody := `{"title":"` + strings.Repeat("a", 70*1024) + `","repository":"acme/api"}`
	reqBig := httptest.NewRequest(http.MethodPost, "http://veriforge.local/v1/me/triage", strings.NewReader(hugeBody))
	reqBig.Header.Set("Content-Type", "application/json")
	reqBig.AddCookie(cookie)
	recBig := httptest.NewRecorder()
	mux.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", recBig.Code)
	}

	// 7. Unavailable service -> 503 + no-store.
	unavailSvc := newUnavailableUserAccountService(nil)
	unavailMux := http.NewServeMux()
	unavailSvc.registerRoutes(unavailMux)
	unavailRec := doJSONRequest(t, unavailMux, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookie, nil)
	if unavailRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable service status = %d, want 503", unavailRec.Code)
	}
	assertNoStoreHeader(t, unavailRec)
}

func TestWorkspaceFeaturesEmptyJSONArraysNotNull(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)
	_, cookie := signupTestUser(t, mux, "empty@example.com")

	endpoints := []struct {
		path   string
		needle string
	}{
		{"/v1/me/triage", `"items":[]`},
		{"/v1/me/automations", `"rules":[]`},
		{"/v1/me/automations", `"runs":[]`},
		{"/v1/me/slack", `"deliveries":[]`},
		{"/v1/me/analytics", `"top_repositories":[]`},
	}
	for _, ep := range endpoints {
		rec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local"+ep.path, nil, cookie, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", ep.path, rec.Code, rec.Body.String())
		}
		assertNoStoreHeader(t, rec)
		compact := strings.ReplaceAll(strings.ReplaceAll(rec.Body.String(), " ", ""), "\n", "")
		if !strings.Contains(compact, ep.needle) {
			t.Fatalf("GET %s expected %s in body, got %s", ep.path, ep.needle, rec.Body.String())
		}
		if strings.Contains(compact, ":null") {
			t.Fatalf("GET %s must not contain null arrays/fields, got %s", ep.path, rec.Body.String())
		}
	}
}

func TestWorkspaceFeaturesTriageLifecycleAndReviewSync(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)
	_, cookie := signupTestUser(t, mux, "triage@example.com")

	// Seed 3 reviews: one clean (0 findings), one high-severity, one critical (3+ high/critical).
	pr107 := 107
	pr108 := 108
	reviews := []map[string]any{
		{
			"job_id":              "job-clean",
			"kind":                "pr",
			"repository":          "acme/clean",
			"pull_request":        106,
			"mode":                "review",
			"status":              "completed",
			"findings_count":      0,
			"high_critical_count": 0,
		},
		{
			"job_id":              "job-high",
			"kind":                "pr",
			"repository":          "acme/payments",
			"pull_request":        pr107,
			"pull_request_url":    "https://github.com/acme/payments/pull/107",
			"mode":                "review",
			"status":              "completed",
			"findings_count":      3,
			"high_critical_count": 1,
		},
		{
			"job_id":              "job-crit",
			"kind":                "pr",
			"repository":          "acme/auth",
			"pull_request":        pr108,
			"mode":                "review",
			"status":              "completed",
			"findings_count":      5,
			"high_critical_count": 3,
		},
	}
	for _, rev := range reviews {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", rev, cookie, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("seed review %v failed: %d %s", rev["job_id"], rec.Code, rec.Body.String())
		}
	}

	// GET /v1/me/triage auto-surfaces the 2 reviews with findings_count > 0.
	listRec1 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookie, nil)
	if listRec1.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/triage status = %d, body = %s", listRec1.Code, listRec1.Body.String())
	}
	var list1 TriageListResponse
	if err := json.Unmarshal(listRec1.Body.Bytes(), &list1); err != nil {
		t.Fatalf("decode triage list: %v", err)
	}
	if len(list1.Items) != 2 {
		t.Fatalf("expected 2 auto-surfaced triage items, got %d (%+v)", len(list1.Items), list1.Items)
	}
	if list1.Summary.Open != 2 || list1.Summary.HighPriority != 2 {
		t.Fatalf("unexpected triage summary: %+v", list1.Summary)
	}

	var highItemID, critItemID string
	for _, item := range list1.Items {
		if !strings.HasPrefix(item.ID, "trg_") || len(item.ID) != 16 {
			t.Fatalf("unexpected triage ID format: %q", item.ID)
		}
		if item.Source != "review" {
			t.Fatalf("expected source=review, got %q", item.Source)
		}
		if item.JobID == "job-high" {
			highItemID = item.ID
			if item.Severity != "high" || item.Priority != "p1" {
				t.Fatalf("expected job-high severity=high priority=p1, got %s/%s", item.Severity, item.Priority)
			}
		}
		if item.JobID == "job-crit" {
			critItemID = item.ID
			if item.Severity != "critical" || item.Priority != "p0" {
				t.Fatalf("expected job-crit severity=critical priority=p0, got %s/%s", item.Severity, item.Priority)
			}
		}
	}
	if highItemID == "" || critItemID == "" {
		t.Fatalf("missing synced review IDs: high=%q crit=%q", highItemID, critItemID)
	}

	// Deterministic IDs across repeated GETs.
	listRec2 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookie, nil)
	var list2 TriageListResponse
	_ = json.Unmarshal(listRec2.Body.Bytes(), &list2)
	if list2.Items[0].ID != list1.Items[0].ID || list2.Items[1].ID != list1.Items[1].ID {
		t.Fatalf("synced review IDs were not deterministic: %+v vs %+v", list1.Items, list2.Items)
	}

	// PATCH synced review item -> materializes and sticks cleanly.
	patchRec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/triage/"+highItemID, map[string]any{
		"status":   "in_progress",
		"priority": "p0",
		"assignee": "alice",
		"notes":    "Fixing SQL query parameterization\nETA: today",
	}, cookie, nil)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH synced triage status = %d, body = %s", patchRec.Code, patchRec.Body.String())
	}
	var patchResp struct {
		Item TriageItem `json:"item"`
	}
	_ = json.Unmarshal(patchRec.Body.Bytes(), &patchResp)
	if patchResp.Item.Status != "in_progress" || patchResp.Item.Priority != "p0" || patchResp.Item.Assignee != "alice" || !strings.Contains(patchResp.Item.Notes, "SQL query") {
		t.Fatalf("unexpected patched item: %+v", patchResp.Item)
	}

	// Verify no duplicate after PATCH.
	listRec3 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookie, nil)
	var list3 TriageListResponse
	_ = json.Unmarshal(listRec3.Body.Bytes(), &list3)
	if len(list3.Items) != 2 || list3.Summary.InProgress != 1 || list3.Summary.Open != 1 {
		t.Fatalf("expected 2 items (1 open, 1 in_progress), got %d summary=%+v", len(list3.Items), list3.Summary)
	}

	// POST manual triage item (invalid inputs -> 400).
	badCreates := []map[string]any{
		{"title": "", "repository": "acme/api"},
		{"title": strings.Repeat("x", 161), "repository": "acme/api"},
		{"title": "Valid", "repository": ""},
		{"title": "Valid", "repository": "acme/api", "pull_request": 0},
		{"title": "Valid", "repository": "acme/api", "pull_request_url": "javascript:alert(1)"},
		{"title": "Valid", "repository": "acme/api", "severity": "ultra"},
		{"title": "Valid", "repository": "acme/api", "priority": "p9"},
		{"title": "Valid", "repository": "acme/api", "assignee": strings.Repeat("a", 65)},
		{"title": "Valid", "repository": "acme/api", "notes": strings.Repeat("n", 501)},
	}
	for i, bad := range badCreates {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", bad, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad triage create #%d status = %d, want 400 (body=%s)", i, rec.Code, rec.Body.String())
		}
	}

	// Valid manual create -> 201.
	createRec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title":            "Audit token rotation path",
		"repository":       "acme/api",
		"pull_request":     55,
		"pull_request_url": "https://github.com/acme/api/pull/55",
		"severity":         "high",
		"assignee":         "bob",
		"notes":            "Check PBKDF2 salt length",
	}, cookie, nil)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/me/triage status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var createdResp struct {
		Item TriageItem `json:"item"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &createdResp)
	if !strings.HasPrefix(createdResp.Item.ID, "trg_") || createdResp.Item.Source != "manual" || createdResp.Item.Priority != "p1" || createdResp.Item.Status != "open" {
		t.Fatalf("unexpected created manual item: %+v", createdResp.Item)
	}

	// DELETE synced review item (job-crit) -> suppressed and does NOT resurrect on GET!
	delCrit := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/triage/"+critItemID, nil, cookie, nil)
	if delCrit.Code != http.StatusOK {
		t.Fatalf("DELETE synced item status = %d, body = %s", delCrit.Code, delCrit.Body.String())
	}
	delCritAgain := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/triage/"+critItemID, nil, cookie, nil)
	if delCritAgain.Code != http.StatusNotFound {
		t.Fatalf("repeat DELETE synced item status = %d, want 404", delCritAgain.Code)
	}

	listAfterDel := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookie, nil)
	var afterDel TriageListResponse
	_ = json.Unmarshal(listAfterDel.Body.Bytes(), &afterDel)
	for _, it := range afterDel.Items {
		if it.JobID == "job-crit" {
			t.Fatalf("deleted review-synced triage item resurrected: %+v", it)
		}
	}
	if len(afterDel.Items) != 2 {
		t.Fatalf("expected 2 items remaining (job-high + manual), got %d", len(afterDel.Items))
	}

	// DELETE manual item -> 200 then 404.
	delManual := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/triage/"+createdResp.Item.ID, nil, cookie, nil)
	if delManual.Code != http.StatusOK {
		t.Fatalf("DELETE manual item status = %d", delManual.Code)
	}
	delManualAgain := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/triage/"+createdResp.Item.ID, nil, cookie, nil)
	if delManualAgain.Code != http.StatusNotFound {
		t.Fatalf("repeat DELETE manual item status = %d, want 404", delManualAgain.Code)
	}

	// Verify 200-item cap (1 item currently persisted: job-high).
	for i := 1; i < maxTriageItems; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
			"title":      fmt.Sprintf("Item %d", i),
			"repository": "acme/cap",
		}, cookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("cap item %d failed with %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	overCap := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title":      "Over cap",
		"repository": "acme/cap",
	}, cookie, nil)
	if overCap.Code != http.StatusBadRequest {
		t.Fatalf("201st triage item status = %d, want 400", overCap.Code)
	}
}

func TestWorkspaceFeaturesAutomationsLifecycleAndTestRun(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)
	_, cookie := signupTestUser(t, mux, "auto@example.com")

	// Seed reviews and repos.
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{
		"full_name": "acme/payments",
	}, cookie, nil)
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":              "job-pay-1",
		"kind":                "pr",
		"repository":          "acme/payments",
		"pull_request":        12,
		"mode":                "review",
		"status":              "completed",
		"findings_count":      4,
		"high_critical_count": 2,
	}, cookie, nil)
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id":              "job-pay-2",
		"kind":                "pr",
		"repository":          "acme/billing",
		"pull_request":        19,
		"mode":                "review",
		"status":              "completed",
		"findings_count":      1,
		"high_critical_count": 0,
	}, cookie, nil)

	// Invalid rule inputs -> 400.
	badRules := []map[string]any{
		{"name": "", "trigger": "pr_opened", "action": "auto_review"},
		{"name": "Bad trigger", "trigger": "on_coffee", "action": "auto_review"},
		{"name": "Bad action", "trigger": "pr_opened", "action": "launch_missiles"},
		{"name": "Bad pattern", "trigger": "pr_opened", "action": "auto_review", "repo_pattern": "a/b/c"},
		{"name": "Dot pattern", "trigger": "pr_opened", "action": "auto_review", "repo_pattern": "../secret"},
		{"name": "Wildcard bomb", "trigger": "pr_opened", "action": "auto_review", "repo_pattern": "acme/*****"},
		{"name": "Bad sev", "trigger": "pr_opened", "action": "auto_review", "severity_min": "extreme"},
	}
	for i, bad := range badRules {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations", bad, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad automation #%d status = %d, want 400 (body=%s)", i, rec.Code, rec.Body.String())
		}
	}

	// Create rule 1: high_severity_finding on acme/* -> should match job-pay-1 (1 match).
	create1 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
		"name":         "Alert on Acme High Findings",
		"trigger":      "high_severity_finding",
		"repo_pattern": "acme/*",
		"action":       "notify_slack",
		"severity_min": "high",
	}, cookie, nil)
	if create1.Code != http.StatusCreated {
		t.Fatalf("create rule 1 status = %d, body = %s", create1.Code, create1.Body.String())
	}
	var rule1Resp struct {
		Rule AutomationRule `json:"rule"`
	}
	_ = json.Unmarshal(create1.Body.Bytes(), &rule1Resp)
	if !strings.HasPrefix(rule1Resp.Rule.ID, "aut_") || !rule1Resp.Rule.Enabled || rule1Resp.Rule.RunCount != 0 || rule1Resp.Rule.LastRunAt != nil {
		t.Fatalf("unexpected created rule: %+v", rule1Resp.Rule)
	}

	// Test rule 1 -> matched (1).
	test1 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID+"/test", nil, cookie, nil)
	if test1.Code != http.StatusOK {
		t.Fatalf("test rule 1 status = %d, body = %s", test1.Code, test1.Body.String())
	}
	var test1Resp struct {
		Rule AutomationRule `json:"rule"`
		Run  AutomationRun  `json:"run"`
	}
	_ = json.Unmarshal(test1.Body.Bytes(), &test1Resp)
	if test1Resp.Run.Status != "matched" || test1Resp.Run.MatchedCount != 1 || !strings.HasPrefix(test1Resp.Run.ID, "run_") {
		t.Fatalf("unexpected test 1 run: %+v", test1Resp.Run)
	}
	if test1Resp.Rule.RunCount != 1 || test1Resp.Rule.LastRunAt == nil {
		t.Fatalf("expected run_count=1 and last_run_at set: %+v", test1Resp.Rule)
	}

	// PATCH rule 1 to a non-matching pattern -> test -> no_match.
	patchNoMatch := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID, map[string]any{
		"repo_pattern": "otherorg/*",
	}, cookie, nil)
	if patchNoMatch.Code != http.StatusOK {
		t.Fatalf("patch rule status = %d", patchNoMatch.Code)
	}
	test2 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID+"/test", nil, cookie, nil)
	var test2Resp struct {
		Rule AutomationRule `json:"rule"`
		Run  AutomationRun  `json:"run"`
	}
	_ = json.Unmarshal(test2.Body.Bytes(), &test2Resp)
	if test2Resp.Run.Status != "no_match" || test2Resp.Run.MatchedCount != 0 || test2Resp.Rule.RunCount != 2 {
		t.Fatalf("unexpected no_match test result: %+v", test2Resp)
	}

	// Disable rule -> test -> skipped.
	patchDisable := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID, map[string]any{
		"enabled": false,
	}, cookie, nil)
	if patchDisable.Code != http.StatusOK {
		t.Fatalf("disable rule status = %d", patchDisable.Code)
	}
	test3 := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID+"/test", nil, cookie, nil)
	var test3Resp struct {
		Rule AutomationRule `json:"rule"`
		Run  AutomationRun  `json:"run"`
	}
	_ = json.Unmarshal(test3.Body.Bytes(), &test3Resp)
	if test3Resp.Run.Status != "skipped" || test3Resp.Rule.RunCount != 3 {
		t.Fatalf("unexpected skipped test result: %+v", test3Resp)
	}

	// Verify run history cap (100 runs).
	for i := 0; i < 102; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID+"/test", nil, cookie, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("run %d failed: %d", i, rec.Code)
		}
	}
	listRec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/automations", nil, cookie, nil)
	var listResp AutomationsListResponse
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Runs) != maxAutomationRuns {
		t.Fatalf("expected runs capped at %d, got %d", maxAutomationRuns, len(listResp.Runs))
	}

	// Verify 50-rule cap.
	for i := 1; i < maxAutomationRules; i++ {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
			"name":    fmt.Sprintf("Rule %d", i),
			"trigger": "pr_opened",
			"action":  "label_pr",
		}, cookie, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("rule %d create status = %d", i, rec.Code)
		}
	}
	overCap := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
		"name":    "Rule 51",
		"trigger": "pr_opened",
		"action":  "label_pr",
	}, cookie, nil)
	if overCap.Code != http.StatusBadRequest {
		t.Fatalf("51st rule status = %d, want 400", overCap.Code)
	}

	// DELETE rule -> 200 then 404.
	delRec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID, nil, cookie, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE rule status = %d", delRec.Code)
	}
	delAgain := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/automations/"+rule1Resp.Rule.ID, nil, cookie, nil)
	if delAgain.Code != http.StatusNotFound {
		t.Fatalf("repeat DELETE rule status = %d, want 404", delAgain.Code)
	}
}

func TestWorkspaceFeaturesSlackSSRFAndDelivery(t *testing.T) {
	// 1. Direct SSRF unit tests on validateSlackWebhookURL (production mode: nil allowedHosts).
	badWebhookURLs := []string{
		"",
		"http://hooks.slack.com/services/T0001/B0001/secret1234",
		"https://hooks.slack.com:443/services/T0001/B0001/secret1234",
		"https://hooks.slack.com./services/T0001/B0001/secret1234",
		"https://evil.hooks.slack.com/services/T0001/B0001/secret1234",
		"https://hooks.slack.com.evil.com/services/T0001/B0001/secret1234",
		"https://hooks.slack.com@127.0.0.1/services/T0001/B0001/secret1234",
		"https://@hooks.slack.com/services/T0001/B0001/secret1234",
		"https://127.0.0.1/services/T0001/B0001/secret1234",
		"https://169.254.169.254/services/T0001/B0001/secret1234",
		"https://[::1]/services/T0001/B0001/secret1234",
		"https://hooks.slack.com/services/T0001/B0001",
		"https://hooks.slack.com/services/T0001/B0001/secret1234/extra",
		"https://hooks.slack.com/services/T0001/../B0001/secret1234",
		"https://hooks.slack.com/services/T0001/B0001/sec%2f1234",
		"https://hooks.slack.com/services/T0001/B0001/secret1234?foo=bar",
		"https://hooks.slack.com/services/T0001/B0001/secret1234?",
		"https://hooks.slack.com/services/T0001/B0001/secret1234#frag",
		"https://hooks.slack.com/services/T0001/B0001/" + strings.Repeat("a", 230),
		"file:///etc/passwd",
		"javascript:alert(1)",
	}
	for _, raw := range badWebhookURLs {
		if got, err := validateSlackWebhookURL(raw, nil); err == nil {
			t.Fatalf("expected SSRF URL %q to be rejected, got %q", raw, got)
		}
	}

	validProd := "https://hooks.slack.com/services/T01234567/B01234567/SuperSecretToken9876"
	if _, err := validateSlackWebhookURL(validProd, nil); err != nil {
		t.Fatalf("expected valid Slack webhook to pass: %v", err)
	}
	if masked := maskSlackWebhookURL(validProd); masked != "https://hooks.slack.com/services/••••/9876" {
		t.Fatalf("maskSlackWebhookURL = %q, want %q", masked, "https://hooks.slack.com/services/••••/9876")
	}

	// 2. End-to-end HTTP tests with mock Slack server + redirect canary.
	var canaryHits atomic.Int32
	canaryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		canaryHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer canaryServer.Close()

	var receivedPayload []byte
	var returnRedirect atomic.Bool
	slackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if returnRedirect.Load() {
			http.Redirect(w, r, canaryServer.URL+"/internal-metadata", http.StatusFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		receivedPayload = body
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer slackServer.Close()

	slackParsed, _ := url.Parse(slackServer.URL)
	dir := t.TempDir()
	mux, svc := newTestUserAccountMux(t, dir)
	svc.slackHTTPClient = slackServer.Client()
	svc.slackAllowedHosts = []string{slackParsed.Host}

	_, cookie := signupTestUser(t, mux, "slack@example.com")

	// PUT without webhook_url when not connected -> 400.
	putMissing := doJSONRequest(t, mux, http.MethodPut, "http://veriforge.local/v1/me/slack", map[string]any{
		"channel_name": "#security-alerts",
		"min_severity": "high",
	}, cookie, nil)
	if putMissing.Code != http.StatusBadRequest {
		t.Fatalf("PUT slack without webhook when disconnected status = %d, want 400", putMissing.Code)
	}

	// POST /v1/me/slack/test when not connected -> 400.
	testDisconnected := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/slack/test", nil, cookie, nil)
	if testDisconnected.Code != http.StatusBadRequest {
		t.Fatalf("POST slack/test when disconnected status = %d, want 400", testDisconnected.Code)
	}

	// PUT with SSRF host (not in allowedHosts) -> 400.
	putSSRF := doJSONRequest(t, mux, http.MethodPut, "http://veriforge.local/v1/me/slack", map[string]any{
		"webhook_url":  "https://169.254.169.254/services/T1/B1/abcd1234",
		"channel_name": "#security-alerts",
		"min_severity": "high",
	}, cookie, nil)
	if putSSRF.Code != http.StatusBadRequest {
		t.Fatalf("PUT slack SSRF URL status = %d, want 400", putSSRF.Code)
	}

	// PUT with valid webhook -> 200 and NEVER returns raw webhook!
	secretToken := "VerySecretSlackTokenXY78"
	mockWebhookURL := slackServer.URL + "/services/T123456/B123456/" + secretToken
	putOK := doJSONRequest(t, mux, http.MethodPut, "http://veriforge.local/v1/me/slack", map[string]any{
		"webhook_url":  mockWebhookURL,
		"channel_name": "#security-alerts",
		"min_severity": "high",
		"events": map[string]any{
			"high_critical_findings": true,
			"review_completed":       true,
			"triage_escalations":     false,
			"daily_digest":           true,
		},
	}, cookie, nil)
	if putOK.Code != http.StatusOK {
		t.Fatalf("PUT slack valid status = %d, body = %s", putOK.Code, putOK.Body.String())
	}
	if strings.Contains(putOK.Body.String(), secretToken) || strings.Contains(putOK.Body.String(), slackParsed.Host) {
		t.Fatalf("PUT slack response leaked raw webhook URL: %s", putOK.Body.String())
	}
	var view SlackConfigView
	_ = json.Unmarshal(putOK.Body.Bytes(), &view)
	if !view.Connected || view.ChannelName != "#security-alerts" || view.WebhookURLMasked != "https://hooks.slack.com/services/••••/XY78" {
		t.Fatalf("unexpected SlackConfigView: %+v", view)
	}
	if !view.Events.DailyDigest || view.Events.TriageEscalations {
		t.Fatalf("unexpected Slack events: %+v", view.Events)
	}

	// PUT updating channel & events WITHOUT re-entering webhook_url -> preserves connection!
	putUpdate := doJSONRequest(t, mux, http.MethodPut, "http://veriforge.local/v1/me/slack", map[string]any{
		"channel_name": "#appsec-ops",
		"min_severity": "critical",
	}, cookie, nil)
	if putUpdate.Code != http.StatusOK {
		t.Fatalf("PUT slack update without webhook status = %d, body = %s", putUpdate.Code, putUpdate.Body.String())
	}
	var updatedView SlackConfigView
	_ = json.Unmarshal(putUpdate.Body.Bytes(), &updatedView)
	if !updatedView.Connected || updatedView.ChannelName != "#appsec-ops" || updatedView.MinSeverity != "critical" || updatedView.WebhookURLMasked != "https://hooks.slack.com/services/••••/XY78" {
		t.Fatalf("unexpected updated SlackConfigView: %+v", updatedView)
	}

	// POST /v1/me/slack/test -> delivers real Block Kit JSON payload.
	testOK := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/slack/test", nil, cookie, nil)
	if testOK.Code != http.StatusOK {
		t.Fatalf("POST slack/test status = %d, body = %s", testOK.Code, testOK.Body.String())
	}
	if strings.Contains(testOK.Body.String(), secretToken) {
		t.Fatalf("POST slack/test leaked raw webhook secret: %s", testOK.Body.String())
	}
	var testResp struct {
		Delivery SlackDelivery   `json:"delivery"`
		Config   SlackConfigView `json:"config"`
	}
	_ = json.Unmarshal(testOK.Body.Bytes(), &testResp)
	if testResp.Delivery.Status != "delivered" || testResp.Delivery.HTTPStatus != 200 || !strings.HasPrefix(testResp.Delivery.ID, "slk_") {
		t.Fatalf("unexpected slack test delivery: %+v", testResp.Delivery)
	}
	if len(testResp.Config.Deliveries) != 1 {
		t.Fatalf("expected 1 delivery in config, got %d", len(testResp.Config.Deliveries))
	}
	if !bytes.Contains(receivedPayload, []byte(`"blocks"`)) || !bytes.Contains(receivedPayload, []byte("#appsec-ops")) {
		t.Fatalf("expected Block Kit payload with channel name, got: %s", string(receivedPayload))
	}

	// Redirect defense test: Slack responds 302 -> canary server MUST NOT be contacted!
	returnRedirect.Store(true)
	testRedir := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/slack/test", nil, cookie, nil)
	if testRedir.Code != http.StatusOK {
		t.Fatalf("POST slack/test redirect status = %d, body = %s", testRedir.Code, testRedir.Body.String())
	}
	var redirResp struct {
		Delivery SlackDelivery `json:"delivery"`
	}
	_ = json.Unmarshal(testRedir.Body.Bytes(), &redirResp)
	if redirResp.Delivery.Status != "failed" || redirResp.Delivery.HTTPStatus != http.StatusFound {
		t.Fatalf("expected failed 302 delivery, got %+v", redirResp.Delivery)
	}
	if canaryHits.Load() != 0 {
		t.Fatalf("SSRF redirect was followed! canaryHits=%d", canaryHits.Load())
	}

	// Transport error test: closed server MUST NOT leak raw webhook URL in delivery.Message!
	slackServer.Close()
	testErr := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/slack/test", nil, cookie, nil)
	if testErr.Code != http.StatusOK {
		t.Fatalf("POST slack/test transport error status = %d", testErr.Code)
	}
	if strings.Contains(testErr.Body.String(), secretToken) || strings.Contains(testErr.Body.String(), slackParsed.Host) {
		t.Fatalf("transport error leaked webhook URL: %s", testErr.Body.String())
	}
	var errResp struct {
		Delivery SlackDelivery `json:"delivery"`
	}
	_ = json.Unmarshal(testErr.Body.Bytes(), &errResp)
	if errResp.Delivery.Status != "failed" || errResp.Delivery.HTTPStatus != 0 {
		t.Fatalf("expected failed transport delivery, got %+v", errResp.Delivery)
	}

	// DELETE /v1/me/slack -> disconnects cleanly.
	delRec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/slack", nil, cookie, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/me/slack status = %d, body = %s", delRec.Code, delRec.Body.String())
	}
	var delView SlackConfigView
	_ = json.Unmarshal(delRec.Body.Bytes(), &delView)
	if delView.Connected || delView.WebhookURLMasked != "" {
		t.Fatalf("expected disconnected slack view, got %+v", delView)
	}
	testAfterDel := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/slack/test", nil, cookie, nil)
	if testAfterDel.Code != http.StatusBadRequest {
		t.Fatalf("POST slack/test after disconnect status = %d, want 400", testAfterDel.Code)
	}
}

func TestWorkspaceFeaturesAnalyticsWindowsAndCalculations(t *testing.T) {
	dir := t.TempDir()
	mux, svc := newTestUserAccountMux(t, dir)

	fixedNow := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }
	svc.store.now = func() time.Time { return fixedNow }

	_, cookie := signupTestUser(t, mux, "analytics@example.com")

	// Seed 2 repositories.
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{"full_name": "acme/api"}, cookie, nil)
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/repositories", map[string]any{"full_name": "acme/web"}, cookie, nil)

	// Seed 2 automations: 1 enabled, 1 disabled.
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
		"name": "Active Rule", "trigger": "pr_opened", "action": "auto_review", "enabled": true,
	}, cookie, nil)
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
		"name": "Paused Rule", "trigger": "schedule_daily", "action": "notify_slack", "enabled": false,
	}, cookie, nil)

	// Seed reviews across different days:
	// - today (within 7, 30, 90): acme/api, completed, 4 findings, 2 high_critical, 3 citations_verified
	// - 10 days ago (within 30, 90): acme/web, completed, 2 findings, 0 high_critical, 2 citations_verified
	// - 50 days ago (within 90): acme/legacy, failed, 6 findings, 3 high_critical, 3 citations_verified
	// - 120 days ago (outside 90): acme/old, completed, 10 findings, 5 high_critical
	cit3, cit2 := 3, 2
	seedReviews := []map[string]any{
		{
			"job_id": "rev-today", "kind": "pr", "repository": "acme/api", "mode": "review", "status": "completed",
			"findings_count": 4, "high_critical_count": 2, "citations_verified": cit3,
			"recorded_at": fixedNow.Format(time.RFC3339),
		},
		{
			"job_id": "rev-10d", "kind": "pr", "repository": "acme/web", "mode": "review", "status": "completed",
			"findings_count": 2, "high_critical_count": 0, "citations_verified": cit2,
			"recorded_at": fixedNow.AddDate(0, 0, -10).Format(time.RFC3339),
		},
		{
			"job_id": "rev-50d", "kind": "pr", "repository": "acme/legacy", "mode": "review", "status": "failed",
			"findings_count": 6, "high_critical_count": 3, "citations_verified": cit3,
			"recorded_at": fixedNow.AddDate(0, 0, -50).Format(time.RFC3339),
		},
		{
			"job_id": "rev-120d", "kind": "pr", "repository": "acme/old", "mode": "review", "status": "completed",
			"findings_count": 10, "high_critical_count": 5,
			"recorded_at": fixedNow.AddDate(0, 0, -120).Format(time.RFC3339),
		},
	}
	for _, r := range seedReviews {
		rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", r, cookie, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("seed review %v failed: %d %s", r["job_id"], rec.Code, rec.Body.String())
		}
	}

	// Create manual triage item and resolve it.
	trCreate := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title": "Manual finding", "repository": "acme/api", "severity": "high",
	}, cookie, nil)
	var trResp struct {
		Item TriageItem `json:"item"`
	}
	_ = json.Unmarshal(trCreate.Body.Bytes(), &trResp)
	_ = doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/triage/"+trResp.Item.ID, map[string]any{
		"status": "resolved",
	}, cookie, nil)

	// Invalid days values -> 400.
	for _, badQuery := range []string{"?days=14", "?days=0", "?days=-7", "?days=abc", "?days=7&days=30"} {
		rec := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/analytics"+badQuery, nil, cookie, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("analytics %s status = %d, want 400", badQuery, rec.Code)
		}
	}

	// Window 7 days: only rev-today.
	rec7 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/analytics?days=7", nil, cookie, nil)
	if rec7.Code != http.StatusOK {
		t.Fatalf("analytics days=7 status = %d, body = %s", rec7.Code, rec7.Body.String())
	}
	var a7 AnalyticsResponse
	_ = json.Unmarshal(rec7.Body.Bytes(), &a7)
	if a7.WindowDays != 7 || len(a7.DailySeries) != 7 {
		t.Fatalf("expected 7-day window and series, got window=%d len=%d", a7.WindowDays, len(a7.DailySeries))
	}
	if a7.KPIs.TotalReviews != 1 || a7.KPIs.CompletedReviews != 1 || a7.KPIs.TotalFindings != 4 || a7.KPIs.HighCriticalFindings != 2 || a7.KPIs.CitationsVerified != 3 || a7.KPIs.VerificationRatePct != 75 {
		t.Fatalf("unexpected 7-day KPIs: %+v", a7.KPIs)
	}
	if a7.KPIs.TriageResolvedCount != 1 || a7.KPIs.ActiveAutomations != 1 || a7.KPIs.TrackedRepos != 2 {
		t.Fatalf("unexpected workspace KPIs: %+v", a7.KPIs)
	}
	if a7.SeverityBreakdown.HighCritical != 2 || a7.SeverityBreakdown.Standard != 2 {
		t.Fatalf("unexpected severity breakdown: %+v", a7.SeverityBreakdown)
	}
	if a7.TriageBreakdown.Resolved != 1 || a7.TriageBreakdown.Open != 4 {
		t.Fatalf("unexpected triage breakdown (1 resolved manual + 4 open review-synced): %+v", a7.TriageBreakdown)
	}
	if a7.DailySeries[6].Date != "2026-12-17" || a7.DailySeries[6].Reviews != 1 || a7.DailySeries[6].Findings != 4 {
		t.Fatalf("unexpected last day point: %+v", a7.DailySeries[6])
	}

	// Default window (30 days): rev-today + rev-10d = 2 reviews, 6 findings, 5 verified -> 83%.
	rec30 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/analytics", nil, cookie, nil)
	var a30 AnalyticsResponse
	_ = json.Unmarshal(rec30.Body.Bytes(), &a30)
	if a30.WindowDays != 30 || len(a30.DailySeries) != 30 || a30.KPIs.TotalReviews != 2 || a30.KPIs.TotalFindings != 6 || a30.KPIs.VerificationRatePct != 83 {
		t.Fatalf("unexpected 30-day analytics: %+v", a30.KPIs)
	}
	if len(a30.TopRepositories) != 2 || a30.TopRepositories[0].Repository != "acme/api" || a30.TopRepositories[1].Repository != "acme/web" {
		t.Fatalf("unexpected 30-day top repos: %+v", a30.TopRepositories)
	}

	// Window 90 days: rev-today + rev-10d + rev-50d = 3 reviews (2 completed), 12 findings, 5 high_critical, 8 verified -> 67%.
	rec90 := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/analytics?days=90", nil, cookie, nil)
	var a90 AnalyticsResponse
	_ = json.Unmarshal(rec90.Body.Bytes(), &a90)
	if a90.WindowDays != 90 || len(a90.DailySeries) != 90 || a90.KPIs.TotalReviews != 3 || a90.KPIs.CompletedReviews != 2 || a90.KPIs.TotalFindings != 12 || a90.KPIs.HighCriticalFindings != 5 {
		t.Fatalf("unexpected 90-day analytics: %+v", a90.KPIs)
	}
	if a90.TopRepositories[0].Repository != "acme/legacy" {
		t.Fatalf("expected acme/legacy (6 findings) first in 90-day top repos, got %+v", a90.TopRepositories)
	}
}

func TestWorkspaceFeaturesCrossTenantIsolation(t *testing.T) {
	dir := t.TempDir()
	mux, _ := newTestUserAccountMux(t, dir)

	_, cookieA := signupTestUser(t, mux, "alice.iso@example.com")
	_, cookieB := signupTestUser(t, mux, "bob.iso@example.com")

	// Alice populates every feature.
	_ = doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id": "shared-job-name", "kind": "pr", "repository": "alice/secret-repo",
		"mode": "review", "status": "completed", "findings_count": 3, "high_critical_count": 2,
	}, cookieA, nil)

	trA := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title": "Alice private triage", "repository": "alice/secret-repo", "severity": "critical",
	}, cookieA, nil)
	var trAResp struct {
		Item TriageItem `json:"item"`
	}
	_ = json.Unmarshal(trA.Body.Bytes(), &trAResp)

	autA := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
		"name": "Alice rule", "trigger": "pr_opened", "action": "auto_review",
	}, cookieA, nil)
	var autAResp struct {
		Rule AutomationRule `json:"rule"`
	}
	_ = json.Unmarshal(autA.Body.Bytes(), &autAResp)

	slackA := doJSONRequest(t, mux, http.MethodPut, "http://veriforge.local/v1/me/slack", map[string]any{
		"webhook_url":  "https://hooks.slack.com/services/T1111/B1111/AliceSecret9999",
		"channel_name": "#alice-private",
		"min_severity": "high",
	}, cookieA, nil)
	if slackA.Code != http.StatusOK {
		t.Fatalf("Alice slack connect status = %d, body = %s", slackA.Code, slackA.Body.String())
	}

	// Bob sees zero of Alice's data.
	trB := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookieB, nil)
	var trBList TriageListResponse
	_ = json.Unmarshal(trB.Body.Bytes(), &trBList)
	if len(trBList.Items) != 0 {
		t.Fatalf("Bob saw Alice's triage items: %+v", trBList.Items)
	}

	autB := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/automations", nil, cookieB, nil)
	var autBList AutomationsListResponse
	_ = json.Unmarshal(autB.Body.Bytes(), &autBList)
	if len(autBList.Rules) != 0 || len(autBList.Runs) != 0 {
		t.Fatalf("Bob saw Alice's automations: %+v", autBList)
	}

	slackB := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/slack", nil, cookieB, nil)
	var slackBView SlackConfigView
	_ = json.Unmarshal(slackB.Body.Bytes(), &slackBView)
	if slackBView.Connected || slackBView.ChannelName != "" {
		t.Fatalf("Bob saw Alice's slack config: %+v", slackBView)
	}

	anB := doJSONRequest(t, mux, http.MethodGet, "http://veriforge.local/v1/me/analytics", nil, cookieB, nil)
	var anBResp AnalyticsResponse
	_ = json.Unmarshal(anB.Body.Bytes(), &anBResp)
	if anBResp.KPIs.TotalReviews != 0 || anBResp.KPIs.ActiveAutomations != 0 || len(anBResp.TopRepositories) != 0 {
		t.Fatalf("Bob saw Alice's analytics: %+v", anBResp)
	}

	// Cross-tenant mutation attempts MUST return 404.
	if rec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/triage/"+trAResp.Item.ID, map[string]any{"status": "dismissed"}, cookieB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("Bob PATCH Alice triage status = %d, want 404", rec.Code)
	}
	if rec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/triage/"+trAResp.Item.ID, nil, cookieB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("Bob DELETE Alice triage status = %d, want 404", rec.Code)
	}
	if rec := doJSONRequest(t, mux, http.MethodPatch, "http://veriforge.local/v1/me/automations/"+autAResp.Rule.ID, map[string]any{"enabled": false}, cookieB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("Bob PATCH Alice automation status = %d, want 404", rec.Code)
	}
	if rec := doJSONRequest(t, mux, http.MethodPost, "http://veriforge.local/v1/me/automations/"+autAResp.Rule.ID+"/test", nil, cookieB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("Bob TEST Alice automation status = %d, want 404", rec.Code)
	}
	if rec := doJSONRequest(t, mux, http.MethodDelete, "http://veriforge.local/v1/me/automations/"+autAResp.Rule.ID, nil, cookieB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("Bob DELETE Alice automation status = %d, want 404", rec.Code)
	}
}

func TestWorkspaceFeaturesPersistenceRollbackAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	mux1, _ := newTestUserAccountMux(t, dir)
	user, cookie := signupTestUser(t, mux1, "persist@example.com")

	// Populate all features.
	_ = doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/me/reviews", map[string]any{
		"job_id": "job-persist-1", "kind": "pr", "repository": "acme/core",
		"mode": "review", "status": "completed", "findings_count": 2, "high_critical_count": 1,
	}, cookie, nil)

	trCreate := doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title": "Persist triage item", "repository": "acme/core", "severity": "high",
	}, cookie, nil)
	if trCreate.Code != http.StatusCreated {
		t.Fatalf("create triage failed: %d", trCreate.Code)
	}

	autCreate := doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
		"name": "Persist rule", "trigger": "high_severity_finding", "repo_pattern": "acme/*", "action": "notify_slack", "severity_min": "high",
	}, cookie, nil)
	var autResp struct {
		Rule AutomationRule `json:"rule"`
	}
	_ = json.Unmarshal(autCreate.Body.Bytes(), &autResp)
	_ = doJSONRequest(t, mux1, http.MethodPost, "http://veriforge.local/v1/me/automations/"+autResp.Rule.ID+"/test", nil, cookie, nil)

	_ = doJSONRequest(t, mux1, http.MethodPut, "http://veriforge.local/v1/me/slack", map[string]any{
		"webhook_url":  "https://hooks.slack.com/services/T999/B999/PersistTok4321",
		"channel_name": "#persist-alerts",
		"min_severity": "high",
	}, cookie, nil)

	// Verify 0600 file permissions on tenants/<user_id>/features.json.
	featuresPath := filepath.Join(dir, "tenants", user.ID, "features.json")
	info, err := os.Stat(featuresPath)
	if err != nil {
		t.Fatalf("stat features.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("features.json permissions = %o, want 0600", perm)
	}

	// Simulate restart with fresh store & mux pointing to same directory.
	mux2, svc2 := newTestUserAccountMux(t, dir)

	trAfter := doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, cookie, nil)
	var trList TriageListResponse
	_ = json.Unmarshal(trAfter.Body.Bytes(), &trList)
	if len(trList.Items) != 2 {
		t.Fatalf("after restart expected 2 triage items, got %d", len(trList.Items))
	}

	autAfter := doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/automations", nil, cookie, nil)
	var autList AutomationsListResponse
	_ = json.Unmarshal(autAfter.Body.Bytes(), &autList)
	if len(autList.Rules) != 1 || autList.Rules[0].RunCount != 1 || len(autList.Runs) != 1 {
		t.Fatalf("after restart unexpected automations: %+v", autList)
	}

	slackAfter := doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/slack", nil, cookie, nil)
	var slackView SlackConfigView
	_ = json.Unmarshal(slackAfter.Body.Bytes(), &slackView)
	if !slackView.Connected || slackView.ChannelName != "#persist-alerts" || slackView.WebhookURLMasked != "https://hooks.slack.com/services/••••/4321" {
		t.Fatalf("after restart unexpected slack view: %+v", slackView)
	}

	// Persistence rollback test: replace features.json path with a non-empty directory so atomic rename fails even as root!
	// Wait: on Linux as root, chmod 0500 is bypassed by CAP_DAC_OVERRIDE, whereas renaming a file over a non-empty directory
	// ALWAYS fails with EISDIR/ENOTEMPTY even for uid 0!
	if err := os.Remove(featuresPath); err != nil {
		t.Fatalf("remove features.json for rollback test: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(featuresPath, "blocker"), 0o700); err != nil {
		t.Fatalf("create blocker dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(featuresPath)
	})

	failTriage := doJSONRequest(t, mux2, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
		"title": "Should rollback", "repository": "acme/core",
	}, cookie, nil)
	if failTriage.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failed triage persist, got %d", failTriage.Code)
	}
	// Verify in-memory state rolled back!
	svc2.store.mu.RLock()
	triageCountAfterRollback := len(svc2.store.features[user.ID].TriageItems)
	svc2.store.mu.RUnlock()
	if triageCountAfterRollback != 1 {
		t.Fatalf("expected triage in-memory rollback to 1 persisted item, got %d", triageCountAfterRollback)
	}

	failAuto := doJSONRequest(t, mux2, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
		"name": "Should rollback", "trigger": "pr_opened", "action": "auto_review",
	}, cookie, nil)
	if failAuto.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failed automation persist, got %d", failAuto.Code)
	}
	svc2.store.mu.RLock()
	ruleCountAfterRollback := len(svc2.store.features[user.ID].AutomationRules)
	svc2.store.mu.RUnlock()
	if ruleCountAfterRollback != 1 {
		t.Fatalf("expected automation in-memory rollback to 1 rule, got %d", ruleCountAfterRollback)
	}

	failSlack := doJSONRequest(t, mux2, http.MethodDelete, "http://veriforge.local/v1/me/slack", nil, cookie, nil)
	if failSlack.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failed slack persist, got %d", failSlack.Code)
	}
	svc2.store.mu.RLock()
	stillConnected := svc2.store.features[user.ID].Slack.WebhookURL != ""
	svc2.store.mu.RUnlock()
	if !stillConnected {
		t.Fatalf("expected slack in-memory rollback to preserve connection")
	}

	// Restore writable features.json and run -race concurrent stress test.
	if err := os.RemoveAll(featuresPath); err != nil {
		t.Fatalf("remove blocker dir: %v", err)
	}
	_, cookie2 := signupTestUser(t, mux2, "race2@example.com")
	cookies := []*http.Cookie{cookie, cookie2}

	var wg sync.WaitGroup
	for uIdx, c := range cookies {
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func(userIdx, worker int, sess *http.Cookie) {
				defer wg.Done()
				_ = doJSONRequest(t, mux2, http.MethodPost, "http://veriforge.local/v1/me/triage", map[string]any{
					"title":      fmt.Sprintf("Race u%d w%d", userIdx, worker),
					"repository": "acme/race",
				}, sess, nil)
				_ = doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/triage", nil, sess, nil)
				createAuto := doJSONRequest(t, mux2, http.MethodPost, "http://veriforge.local/v1/me/automations", map[string]any{
					"name":    fmt.Sprintf("Race Rule %d", worker),
					"trigger": "pr_opened",
					"action":  "auto_review",
				}, sess, nil)
				var aResp struct {
					Rule AutomationRule `json:"rule"`
				}
				if createAuto.Code == http.StatusCreated && json.Unmarshal(createAuto.Body.Bytes(), &aResp) == nil {
					_ = doJSONRequest(t, mux2, http.MethodPost, "http://veriforge.local/v1/me/automations/"+aResp.Rule.ID+"/test", nil, sess, nil)
				}
				_ = doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/automations", nil, sess, nil)
				_ = doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/slack", nil, sess, nil)
				_ = doJSONRequest(t, mux2, http.MethodGet, "http://veriforge.local/v1/me/analytics?days=7", nil, sess, nil)
			}(uIdx, g, c)
		}
	}
	wg.Wait()
}

func TestWorkspaceFeaturesHardeningFixes(t *testing.T) {
	// 1. Symlink escape defense in tenantFeaturesPath.
	baseDir := t.TempDir()
	outsideDir := t.TempDir()
	store, err := newUserAccountStore(baseDir)
	if err != nil {
		t.Fatalf("newUserAccountStore: %v", err)
	}

	userDirEscapeID := "usr_1111222233334444"
	if err := os.Symlink(outsideDir, filepath.Join(baseDir, "tenants", userDirEscapeID)); err != nil {
		t.Fatalf("symlink tenant dir: %v", err)
	}
	if _, err := store.tenantFeaturesPath(userDirEscapeID); err == nil {
		t.Fatalf("expected symlinked tenant dir escaping base to be rejected")
	}

	userFileEscapeID := "usr_5555666677778888"
	if err := os.MkdirAll(filepath.Join(baseDir, "tenants", userFileEscapeID), 0o700); err != nil {
		t.Fatalf("mkdir tenant dir: %v", err)
	}
	outsideFile := filepath.Join(outsideDir, "outside.json")
	if err := os.WriteFile(outsideFile, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(baseDir, "tenants", userFileEscapeID, "features.json")); err != nil {
		t.Fatalf("symlink features.json: %v", err)
	}
	if _, err := store.tenantFeaturesPath(userFileEscapeID); err == nil {
		t.Fatalf("expected symlinked features.json escaping base to be rejected")
	}

	// 2. Fallback triage ID collision retry.
	used := make(map[string]struct{})
	for i := 0; i < 12; i++ {
		id := deterministicReviewTriageID("usr_0000111122223333", "job-collide", used)
		if _, dup := used[id]; dup {
			t.Fatalf("deterministicReviewTriageID returned duplicate ID %q on iteration %d", id, i)
		}
		if !strings.HasPrefix(id, "trg_") || len(id) != 16 {
			t.Fatalf("unexpected triage ID format: %q", id)
		}
		used[id] = struct{}{}
	}

	// 3. Repo glob pattern '*' must NOT match empty target.
	if matchRepoPattern("*", "") {
		t.Fatalf("expected matchRepoPattern(\"*\", \"\") to be false")
	}
	if matchRepoPattern("*", "   ") {
		t.Fatalf("expected matchRepoPattern(\"*\", \"   \") to be false")
	}
	if !matchRepoPattern("*", "acme/api") {
		t.Fatalf("expected matchRepoPattern(\"*\", \"acme/api\") to be true")
	}

	// 4. Rune-safe Slack webhook masking for multi-byte UTF-8 input.
	masked := maskSlackWebhookURL("https://hooks.slack.com/services/T1/B1/秘密トークン漢字")
	if !utf8.ValidString(masked) {
		t.Fatalf("masked webhook URL is not valid UTF-8: %q", masked)
	}
	if want := "https://hooks.slack.com/services/••••/クン漢字"; masked != want {
		t.Fatalf("maskSlackWebhookURL rune slice = %q, want %q", masked, want)
	}
}
