package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sieralabs/veriforge/services/platform-go/outcomebank"
)

func TestBountyOutcomeRecordingHookAndAggregates(t *testing.T) {
	t.Setenv("VERIFORGE_OUTCOME_BANK_PATH", t.TempDir()+"/outcome-bank.json")
	t.Setenv("VERIFORGE_AUDIT_STORE_DIR", t.TempDir())
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", t.TempDir())
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "false")

	handler, jobID, completed := setupCompletedAuditForPoc(t, vulnerableWPFixture)
	if len(completed.Findings) == 0 {
		t.Fatal("expected findings on vulnerable fixture")
	}
	findingID := completed.Findings[0].FindingID

	// 1. Unauthenticated POST /v1/outcomes/bounty -> 401
	unauthReq := httptest.NewRequest(http.MethodPost, "/v1/outcomes/bounty", strings.NewReader(`{"finding_fingerprint":"`+strings.Repeat("a", 64)+`","outcome":"resolved"}`))
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}

	// 2. Reject any payload attempting to send source code (DisallowUnknownFields).
	codeReq := httptest.NewRequest(http.MethodPost, "/v1/outcomes/bounty", strings.NewReader(`{"finding_fingerprint":"`+strings.Repeat("a", 64)+`","outcome":"resolved","code":"<?php evil();"}`))
	codeReq.Header.Set("Authorization", "Bearer owner-poc-token")
	codeRec := httptest.NewRecorder()
	handler.ServeHTTP(codeRec, codeReq)
	if codeRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when source code field is supplied, got %d: %s", codeRec.Code, codeRec.Body.String())
	}

	// 3. Record resolved bounty outcome directly linked to audit job + finding_id.
	resPayload, _ := json.Marshal(outcomeSubmitRequest{
		JobID:      jobID,
		FindingID:  findingID,
		Outcome:    "resolved",
		PatternIDs: []string{"pb-sql-concat-01", "sb-wp-sqli-02"},
	})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/outcomes/bounty", bytes.NewReader(resPayload))
	req1.Header.Set("Authorization", "Bearer owner-poc-token")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("expected 201 for resolved bounty outcome, got %d: %s", rec1.Code, rec1.Body.String())
	}
	var out1 outcomeSubmitResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &out1)
	if out1.Outcome != outcomebank.OutcomeFixed || out1.BountyDisposition != "resolved" || out1.Source != outcomebank.SourceBounty || out1.Language != "PHP" {
		t.Fatalf("unexpected resolved bounty response: %+v", out1)
	}
	if len(out1.PatternIDs) != 2 {
		t.Fatalf("expected 2 pattern_ids recorded, got %v", out1.PatternIDs)
	}

	// 4. Record duplicate bounty outcome -> maps honestly to ignored (neutral).
	dupPayload, _ := json.Marshal(outcomeSubmitRequest{
		FindingFingerprint: strings.Repeat("b", 64),
		Outcome:            "duplicate",
		Category:           "security",
		Language:           "PHP",
		PatternIDs:         []string{"sb-wp-sqli-02"},
	})
	req2 := httptest.NewRequest(http.MethodPost, "/v1/outcomes/bounty", bytes.NewReader(dupPayload))
	req2.Header.Set("Authorization", "Bearer owner-poc-token")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("expected 201 for duplicate bounty outcome, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var out2 outcomeSubmitResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &out2)
	if out2.Outcome != outcomebank.OutcomeIgnored || out2.BountyDisposition != "duplicate" || out2.Source != outcomebank.SourceBounty {
		t.Fatalf("unexpected duplicate bounty response: %+v", out2)
	}

	// 5. Record rejected bounty outcome -> maps to rejected.
	rejPayload, _ := json.Marshal(outcomeSubmitRequest{
		FindingFingerprint: strings.Repeat("c", 64),
		Outcome:            "rejected",
		Category:           "security",
		Language:           "PHP",
	})
	req3 := httptest.NewRequest(http.MethodPost, "/v1/outcomes/bounty", bytes.NewReader(rejPayload))
	req3.Header.Set("Authorization", "Bearer owner-poc-token")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusCreated {
		t.Fatalf("expected 201 for rejected bounty outcome, got %d: %s", rec3.Code, rec3.Body.String())
	}
	var out3 outcomeSubmitResponse
	_ = json.Unmarshal(rec3.Body.Bytes(), &out3)
	if out3.Outcome != outcomebank.OutcomeRejected || out3.BountyDisposition != "rejected" {
		t.Fatalf("unexpected rejected bounty response: %+v", out3)
	}

	// 6. Verify public outcome-stats exposes aggregate counts only (source "bounty" == 3, no code/fingerprints).
	statsReq := httptest.NewRequest(http.MethodGet, "/v1/open/outcome-stats", nil)
	statsRec := httptest.NewRecorder()
	handler.ServeHTTP(statsRec, statsReq)
	if statsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on outcome-stats, got %d", statsRec.Code)
	}
	if strings.Contains(statsRec.Body.String(), strings.Repeat("b", 64)) || strings.Contains(statsRec.Body.String(), "fixture.php") {
		t.Fatalf("public outcome-stats leaked non-aggregate data: %s", statsRec.Body.String())
	}
	var stats outcomeStatsResponse
	_ = json.Unmarshal(statsRec.Body.Bytes(), &stats)
	if stats.BySource["bounty"] != 3 {
		t.Fatalf("expected by_source[bounty]=3, got %v", stats.BySource)
	}
	if stats.ByLanguage["PHP"] != 3 {
		t.Fatalf("expected by_language[PHP]=3, got %v", stats.ByLanguage)
	}
}

func TestAdvisoryDedupeCheckMatchCleanAndFailClosed(t *testing.T) {
	var osvStatus int = http.StatusOK
	var osvVulns []osvVulnRecord
	var capturedReq osvQueryPayload
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if osvStatus != http.StatusOK {
			http.Error(w, "upstream down", osvStatus)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&capturedReq)
		writeJSON(w, http.StatusOK, osvQueryResponse{Vulns: osvVulns})
	}))
	t.Cleanup(osvSrv.Close)

	t.Setenv("VERIFORGE_OSV_QUERY_URL", osvSrv.URL)
	t.Setenv("VERIFORGE_AUDIT_STORE_DIR", t.TempDir())
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", t.TempDir())
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "false")

	auth, err := NewAuthorizer([]configuredPrincipal{{
		Token: "dedupe-token",
		Principal: Principal{
			ID:         "owner-1",
			TenantID:   "tenant-a",
			Repository: "wp/test",
			Role:       RoleOwner,
		},
	}})
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}
	handler := newHandlerWithOrchestrator(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), auth)

	// 1. Unauthenticated -> 401
	unauthReq := httptest.NewRequest(http.MethodPost, "/v1/audits/dedupe", strings.NewReader(`{"ecosystem":"WordPress","package":"sample-plugin","finding_title":"SQL injection"}`))
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}

	// 2. High-confidence likely duplicate match (CWE-89 + version + keywords).
	osvVulns = []osvVulnRecord{{
		ID:      "GHSA-1111-2222-3333",
		Aliases: []string{"CVE-2026-99999"},
		Summary: "Unauthenticated SQL injection in wp_ajax_nopriv export handler",
		DatabaseSpecific: map[string]any{
			"cwe_ids": []any{"CWE-89"},
		},
	}}
	body, _ := json.Marshal(advisoryDedupeRequest{
		Ecosystem:    "WordPress",
		Package:      "sample-plugin",
		Version:      "1.2.3",
		FindingTitle: "Unauthenticated SQL injection in wp_ajax_nopriv export handler",
		CWE:          "CWE-89",
		Keywords:     []string{"sql", "injection", "export"},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/audits/dedupe", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer dedupe-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on dedupe match, got %d: %s", rec.Code, rec.Body.String())
	}
	if capturedReq.Package.Ecosystem != "Packagist" || capturedReq.Package.Name != "wpackagist-plugin/sample-plugin" {
		t.Fatalf("expected WordPress slug mapped to Packagist wpackagist-plugin/, got %+v", capturedReq)
	}
	var res advisoryDedupeResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if !res.ReadOnly || !res.LikelyDuplicate || res.Confidence != "high" || len(res.Matches) != 1 {
		t.Fatalf("expected high-confidence likely_duplicate match, got %+v", res)
	}
	if res.Matches[0].Aliases[0] != "CVE-2026-99999" {
		t.Fatalf("expected CVE alias preserved, got %+v", res.Matches[0])
	}

	// 3. No matching advisories -> likely_duplicate=false, confidence=none.
	osvVulns = nil
	req2 := httptest.NewRequest(http.MethodPost, "/v1/audits/dedupe", bytes.NewReader(body))
	req2.Header.Set("Authorization", "Bearer dedupe-token")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on empty OSV result, got %d", rec2.Code)
	}
	var res2 advisoryDedupeResult
	_ = json.Unmarshal(rec2.Body.Bytes(), &res2)
	if res2.LikelyDuplicate || res2.Confidence != "none" || len(res2.Matches) != 0 {
		t.Fatalf("expected clean no-duplicate result, got %+v", res2)
	}

	// 4. OSV upstream error -> fail-closed 503 (never falsely claims novel).
	osvStatus = http.StatusBadGateway
	req3 := httptest.NewRequest(http.MethodPost, "/v1/audits/dedupe", bytes.NewReader(body))
	req3.Header.Set("Authorization", "Bearer dedupe-token")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when OSV unavailable, got %d: %s", rec3.Code, rec3.Body.String())
	}
}
