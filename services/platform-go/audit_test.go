package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newAuditTestHandler(t *testing.T, enableBugBank bool) (http.Handler, *Orchestrator, *reviewWorker, *httptest.Server) {
	t.Helper()
	t.Setenv("VERIFORGE_AUDIT_STORE_DIR", t.TempDir())
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", t.TempDir())
	if enableBugBank {
		t.Setenv("VERIFORGE_BUGBANK_ENABLED", "true")
	} else {
		t.Setenv("VERIFORGE_BUGBANK_ENABLED", "false")
	}

	// Mock AI analyze server returning a citation-verified finding on line 5.
	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		findings := []aiFinding{}
		for _, item := range job.Contents {
			lines := strings.Split(item.Content, "\n")
			for idx, line := range lines {
				if strings.Contains(line, "eval($_POST['cmd'])") {
					findings = append(findings, aiFinding{
						Severity:  "critical",
						File:      item.Path,
						Line:      idx + 1,
						Title:     "Arbitrary PHP code execution via eval on POST parameter",
						Evidence:  strings.TrimSpace(line),
						Validated: false,
					})
				}
			}
		}
		writeJSON(w, http.StatusOK, aiAnalysisResponse{
			JobID:       job.JobID,
			Status:      string(StateCompleted),
			Findings:    findings,
			ModelStatus: "reviewed",
			Model:       "test-model",
		})
	}))
	t.Cleanup(aiServer.Close)

	auth, err := NewAuthorizer([]configuredPrincipal{
		{
			Token: "owner-audit-token",
			Principal: Principal{
				ID:         "owner-1",
				TenantID:   "tenant-a",
				Repository: "wp/test-plugin",
				Role:       RoleOwner,
			},
		},
		{
			Token: "other-tenant-token",
			Principal: Principal{
				ID:         "owner-2",
				TenantID:   "tenant-b",
				Repository: "wp/test-plugin",
				Role:       RoleOwner,
			},
		},
	})
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	worker := newReviewWorkerFromEnvWithTimeout(o, aiServer.URL, 10*time.Millisecond, 5*time.Second)
	handler := newHandlerWithOrchestrator(o, auth)
	return handler, o, worker, aiServer
}

func TestAuditRequiresAuthentication(t *testing.T) {
	handler, _, _, _ := newAuditTestHandler(t, false)
	body := `{"repository":"wp/test-plugin","files":[{"path":"plugin.php","content":"<?php echo 'ok';"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/audits", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated POST /v1/audits, got %d: %s", rec.Code, rec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/v1/audits/audit-0123456789abcdef01234567", nil)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated GET /v1/audits/{id}, got %d", getRec.Code)
	}
}

func TestAuditPathTraversalRejection(t *testing.T) {
	handler, _, _, _ := newAuditTestHandler(t, false)
	badPaths := []string{
		"../etc/passwd",
		"a/../../secret.php",
		"/etc/passwd",
		"dir\\file.php",
		"./plugin.php",
		"foo/%2e%2e/bar.php",
		"foo//bar.php",
		"dir/",
		"bad\x00name.php",
	}
	for _, p := range badPaths {
		payload, _ := json.Marshal(auditSubmitRequest{
			Repository: "wp/test-plugin",
			Files:      []ReviewContentItem{{Path: p, Content: "<?php echo 1;"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/audits", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer owner-audit-token")
		req.Header.Set("X-Veriforge-Tenant", "tenant-a")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("path %q: expected 400 rejection, got %d (%s)", p, rec.Code, rec.Body.String())
		}
	}
}

func TestAuditEndToEndRankingHintsRedactionAndTenantIsolation(t *testing.T) {
	handler, _, worker, _ := newAuditTestHandler(t, true)

	// Plugin with both an unauthenticated critical eval/SQLi and an admin-only high finding,
	// plus an embedded secret token to confirm secret redaction in outputs.
	secretToken := "ghp_1234567890abcdefghijklmnopqrstuvwxyzABCD"
	pluginCode := fmt.Sprintf(`<?php
/* Plugin Name: Vuln Fixture */
add_action('wp_ajax_nopriv_run_cmd', 'vuln_run_cmd');
add_action('wp_ajax_admin_dump', 'vuln_admin_dump');
function vuln_run_cmd() {
    eval($_POST['cmd']); // token=%s
}
function vuln_admin_dump() {
    check_ajax_referer('dump_nonce', 'nonce');
    if (!current_user_can('manage_options')) { wp_die('no'); }
    echo $_GET['banner'];
}
`, secretToken)

	waitFalse := false
	payload, _ := json.Marshal(auditSubmitRequest{
		Repository: "wp/test-plugin",
		Ref:        "1.0.0",
		Ecosystem:  "wordpress",
		Files:      []ReviewContentItem{{Path: "vuln-plugin.php", Content: pluginCode}},
		Wait:       &waitFalse,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/audits", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer owner-audit-token")
	req.Header.Set("X-Veriforge-Tenant", "tenant-a")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d: %s", rec.Code, rec.Body.String())
	}

	var submitted AuditResult
	if err := json.Unmarshal(rec.Body.Bytes(), &submitted); err != nil {
		t.Fatalf("decode submit response: %v", err)
	}
	if !strings.HasPrefix(submitted.JobID, "audit-") {
		t.Fatalf("expected audit- job_id prefix, got %q", submitted.JobID)
	}
	if strings.Contains(rec.Body.String(), secretToken) {
		t.Fatalf("secret token leaked in submit response!")
	}

	// Process the queued audit job through the real reviewWorker.
	if !worker.processOnce(t.Context()) {
		t.Fatal("expected worker to process queued audit job")
	}

	// Cross-tenant read must return 404 (isolation).
	crossReq := httptest.NewRequest(http.MethodGet, "/v1/audits/"+submitted.JobID, nil)
	crossReq.Header.Set("Authorization", "Bearer other-tenant-token")
	crossReq.Header.Set("X-Veriforge-Tenant", "tenant-b")
	crossRec := httptest.NewRecorder()
	handler.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-tenant audit read, got %d", crossRec.Code)
	}

	// Owner poll returns completed risk-ranked audit result.
	pollReq := httptest.NewRequest(http.MethodGet, "/v1/audits/"+submitted.JobID, nil)
	pollReq.Header.Set("Authorization", "Bearer owner-audit-token")
	pollReq.Header.Set("X-Veriforge-Tenant", "tenant-a")
	pollRec := httptest.NewRecorder()
	handler.ServeHTTP(pollRec, pollReq)
	if pollRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on poll, got %d: %s", pollRec.Code, pollRec.Body.String())
	}
	if strings.Contains(pollRec.Body.String(), secretToken) {
		t.Fatalf("secret token leaked in poll response!")
	}

	var done AuditResult
	if err := json.Unmarshal(pollRec.Body.Bytes(), &done); err != nil {
		t.Fatalf("decode poll response: %v", err)
	}
	if done.Status != StateCompleted {
		t.Fatalf("expected completed status, got %q", done.Status)
	}
	if len(done.Findings) < 2 {
		t.Fatalf("expected >= 2 findings (eval + reflected XSS), got %d: %+v", len(done.Findings), done.Findings)
	}
	// Verify risk ranking: top finding has higher risk_score and rank 1.
	if done.Findings[0].Rank != 1 || done.Findings[0].Exposure != AuditExposureUnauthenticated {
		t.Fatalf("expected rank 1 unauthenticated critical finding first, got %+v", done.Findings[0])
	}
	for i := 1; i < len(done.Findings); i++ {
		if done.Findings[i].RiskScore > done.Findings[i-1].RiskScore {
			t.Errorf("findings not sorted by risk_score descending: %+v", done.Findings)
		}
		if done.Findings[i].Rank != i+1 {
			t.Errorf("finding %d rank=%d, want %d", i, done.Findings[i].Rank, i+1)
		}
	}
	for _, f := range done.Findings {
		if len(f.PatternHintIDs) > maxAuditHintsPerFinding {
			t.Errorf("finding %s exceeded max %d hints: %d", f.FindingID, maxAuditHintsPerFinding, len(f.PatternHintIDs))
		}
		if f.EvidenceRef != fmt.Sprintf("%s:%d", f.File, f.Line) {
			t.Errorf("finding %s evidence_ref=%q, want %s:%d", f.FindingID, f.EvidenceRef, f.File, f.Line)
		}
	}
	// Live bank context reports actual embedded bug bank total (never 0).
	if !done.BankContext.BugBankAvailable || done.BankContext.BugBankTotal == 0 {
		t.Fatalf("expected live Bug Patterns Bank total > 0, got %+v", done.BankContext)
	}
}

func TestAuditTruncationHardWarningOnOverLimitBundle(t *testing.T) {
	handler, _, _, _ := newAuditTestHandler(t, false)
	files := make([]ReviewContentItem, 55)
	for i := 0; i < 55; i++ {
		files[i] = ReviewContentItem{
			Path:    fmt.Sprintf("src/file-%02d.php", i),
			Content: fmt.Sprintf("<?php\nfunction fn_%d() { return %d; }\n", i, i),
		}
	}
	// Put an unauthenticated WP AJAX entry point in the last file (index 54)
	// to prove surface-priority ordering admits it before tail truncation!
	files[54] = ReviewContentItem{
		Path:    "zzz/priority-endpoint.php",
		Content: "<?php\nadd_action('wp_ajax_nopriv_hot', 'hot_cb');\nfunction hot_cb() { echo 'hi'; }\n",
	}

	waitFalse := false
	payload, _ := json.Marshal(auditSubmitRequest{
		Repository: "wp/test-plugin",
		Files:      files,
		Wait:       &waitFalse,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/audits", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer owner-audit-token")
	req.Header.Set("X-Veriforge-Tenant", "tenant-a")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for 55-file bundle, got %d: %s", rec.Code, rec.Body.String())
	}
	var res AuditResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if res.Truncation == nil || !res.Truncation.Truncated || !res.Truncation.Partial {
		t.Fatalf("expected explicit partial truncation metadata, got %+v", res.Truncation)
	}
	if res.Truncation.FilesReceived != 55 || res.Truncation.FilesReviewed != 50 || res.Truncation.FilesDropped != 5 {
		t.Fatalf("expected 55 received / 50 reviewed / 5 dropped, got %+v", res.Truncation)
	}
	if len(res.Warnings) == 0 || !strings.Contains(strings.ToLower(res.Warnings[0]), "partial") {
		t.Fatalf("expected leading partial-review warning, got %v", res.Warnings)
	}
	// Verify priority file was NOT dropped.
	for _, dropped := range res.Truncation.DroppedFiles {
		if dropped == "zzz/priority-endpoint.php" {
			t.Fatalf("expected high-exposure entry-point file to be prioritized over plain files, but it was dropped")
		}
	}
}
