package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startMockSandboxUnixServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "runner.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sockPath
}

func setupCompletedAuditForPoc(t *testing.T, pluginCode string) (http.Handler, string, AuditResult) {
	t.Helper()
	t.Setenv("VERIFORGE_AUDIT_STORE_DIR", t.TempDir())
	t.Setenv("VERIFORGE_EVAL_DATASET_DIR", t.TempDir())
	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "false")

	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		_ = json.NewDecoder(r.Body).Decode(&job)
		writeJSON(w, http.StatusOK, aiAnalysisResponse{
			JobID:       job.JobID,
			Status:      string(StateCompleted),
			Findings:    []aiFinding{},
			ModelStatus: "reviewed",
			Model:       "test-model",
		})
	}))
	t.Cleanup(aiServer.Close)

	auth, err := NewAuthorizer([]configuredPrincipal{
		{
			Token: "owner-poc-token",
			Principal: Principal{
				ID:         "owner-1",
				TenantID:   "tenant-a",
				Repository: "wp/fixture-plugin",
				Role:       RoleOwner,
			},
		},
		{
			Token: "other-poc-token",
			Principal: Principal{
				ID:         "owner-2",
				TenantID:   "tenant-b",
				Repository: "wp/fixture-plugin",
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

	waitFalse := false
	payload, _ := json.Marshal(auditSubmitRequest{
		Repository: "wp/fixture-plugin",
		Ref:        "1.0.0",
		Ecosystem:  "wordpress",
		Files:      []ReviewContentItem{{Path: "fixture.php", Content: pluginCode}},
		Wait:       &waitFalse,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/audits", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer owner-poc-token")
	req.Header.Set("X-Veriforge-Tenant", "tenant-a")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("audit submit failed: %d %s", rec.Code, rec.Body.String())
	}
	var submitted AuditResult
	_ = json.Unmarshal(rec.Body.Bytes(), &submitted)

	if !worker.processOnce(t.Context()) {
		t.Fatal("expected worker to process audit job")
	}

	pollReq := httptest.NewRequest(http.MethodGet, "/v1/audits/"+submitted.JobID, nil)
	pollReq.Header.Set("Authorization", "Bearer owner-poc-token")
	pollReq.Header.Set("X-Veriforge-Tenant", "tenant-a")
	pollRec := httptest.NewRecorder()
	handler.ServeHTTP(pollRec, pollReq)
	var completed AuditResult
	_ = json.Unmarshal(pollRec.Body.Bytes(), &completed)
	return handler, submitted.JobID, completed
}

const vulnerableWPFixture = `<?php
/* Plugin Name: Deliberately Vulnerable Fixture */
add_action('wp_ajax_nopriv_wipe_item', 'vuln_wipe_item');
function vuln_wipe_item() {
    global $wpdb;
    $wpdb->query("DELETE FROM {$wpdb->prefix}items WHERE id = " . $_POST['id']);
}
`

func TestPocProverFailClosedWhenE2BUnavailable(t *testing.T) {
	t.Setenv("VERIFORGE_CODING_SANDBOX_SOCKET", "")
	handler, jobID, completed := setupCompletedAuditForPoc(t, vulnerableWPFixture)
	if len(completed.Findings) == 0 {
		t.Fatal("expected deterministic finding on vulnerable fixture")
	}

	body, _ := json.Marshal(pocProveRequest{FindingID: completed.Findings[0].FindingID})
	req := httptest.NewRequest(http.MethodPost, "/v1/audits/"+jobID+"/prove", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer owner-poc-token")
	req.Header.Set("X-Veriforge-Tenant", "tenant-a")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when E2B sandbox unavailable, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp pocUnavailableResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode 503 response: %v", err)
	}
	if resp.Verdict != PocVerdictUnproven || resp.Error.Code != "sandbox_unavailable" {
		t.Fatalf("expected fail-closed unproven verdict on 503, got %+v", resp)
	}
}

func TestPocProverAuthAndTenantIsolation(t *testing.T) {
	t.Setenv("VERIFORGE_CODING_SANDBOX_SOCKET", "")
	handler, jobID, completed := setupCompletedAuditForPoc(t, vulnerableWPFixture)

	body, _ := json.Marshal(pocProveRequest{FindingID: completed.Findings[0].FindingID})

	// Unauthenticated -> 401
	unauthReq := httptest.NewRequest(http.MethodPost, "/v1/audits/"+jobID+"/prove", bytes.NewReader(body))
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}

	// Cross-tenant -> 404
	crossReq := httptest.NewRequest(http.MethodPost, "/v1/audits/"+jobID+"/prove", bytes.NewReader(body))
	crossReq.Header.Set("Authorization", "Bearer other-poc-token")
	crossReq.Header.Set("X-Veriforge-Tenant", "tenant-b")
	crossRec := httptest.NewRecorder()
	handler.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-tenant, got %d", crossRec.Code)
	}
}

func TestPocProverProvenUnprovenInconclusiveAndRedaction(t *testing.T) {
	secretToken := "ghp_1234567890abcdefghijklmnopqrstuvwxyzABCD"
	var mode string
	sockPath := startMockSandboxUnixServer(t, func(w http.ResponseWriter, r *http.Request) {
		var runReq codingRunRequest
		if err := json.NewDecoder(r.Body).Decode(&runReq); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		// Extract the server-generated per-run canary from the uploaded PoC script
		// (supporting both contiguous "VF_POC_CANARY_..." and split c_a/c_b JSON fields).
		var canary string
		for _, f := range runReq.Files {
			if f.Path == runReq.Entrypoint {
				if idx := strings.Index(f.Content, "VF_POC_CANARY_"); idx != -1 && idx+30 <= len(f.Content) {
					canary = f.Content[idx : idx+30]
				} else if caIdx := strings.Index(f.Content, `\"c_a\":\"`); caIdx != -1 {
					rest := f.Content[caIdx+len(`\"c_a\":\"`):]
					if endA := strings.Index(rest, `\"`); endA != -1 {
						cA := rest[:endA]
						if cbIdx := strings.Index(rest, `\"c_b\":\"`); cbIdx != -1 {
							restB := rest[cbIdx+len(`\"c_b\":\"`):]
							if endB := strings.Index(restB, `\"`); endB != -1 {
								canary = cA + restB[:endB]
							}
						}
					}
				}
			}
		}
		zero := 0
		ten := 10
		switch mode {
		case "proven":
			writeJSON(w, http.StatusOK, sandboxBrokerRunResponse{
				ExitCode:   &zero,
				Stdout:     "token=" + secretToken + "\nVERIFORGE_POC_VERDICT:PROVEN:" + canary + "\n",
				Stderr:     "",
				DurationMs: 42,
			})
		case "forged":
			writeJSON(w, http.StatusOK, sandboxBrokerRunResponse{
				ExitCode:   &zero,
				Stdout:     "VERIFORGE_POC_VERDICT:PROVEN:VF_POC_CANARY_0000000000000000\n",
				Stderr:     "",
				DurationMs: 12,
			})
		case "unproven":
			writeJSON(w, http.StatusOK, sandboxBrokerRunResponse{
				ExitCode:   &ten,
				Stdout:     "VERIFORGE_POC_VERDICT:UNPROVEN:blocked_by_auth_or_nonce_guard\n",
				Stderr:     "",
				DurationMs: 18,
			})
		case "timeout":
			writeJSON(w, http.StatusOK, sandboxBrokerRunResponse{
				ExitCode:   nil,
				Stdout:     "",
				Stderr:     "timed out",
				TimedOut:   true,
				DurationMs: 10000,
			})
		case "broker503":
			writeJSON(w, http.StatusServiceUnavailable, sandboxBrokerErrResponse{
				Error:   "sandbox_unavailable",
				Message: "E2B API key missing",
			})
		}
	})

	t.Setenv("VERIFORGE_CODING_SANDBOX_SOCKET", sockPath)
	handler, jobID, completed := setupCompletedAuditForPoc(t, vulnerableWPFixture)
	findingID := completed.Findings[0].FindingID

	callProve := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(pocProveRequest{FindingID: findingID})
		req := httptest.NewRequest(http.MethodPost, "/v1/audits/"+jobID+"/prove", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer owner-poc-token")
		req.Header.Set("X-Veriforge-Tenant", "tenant-a")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Verified proven with secret redaction and SHA-256 hashes.
	mode = "proven"
	rec := callProve()
	if rec.Code != http.StatusOK {
		t.Fatalf("proven: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretToken) {
		t.Fatal("secret token leaked in PoC evidence output!")
	}
	var res pocProveResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Verdict != PocVerdictProven || !res.Evidence.MarkerMatched || res.Sandbox.InternetAccess {
		t.Fatalf("expected proven with marker_matched=true and internet_access=false, got %+v", res)
	}
	if len(res.Evidence.EvidenceHash) != 64 || len(res.PoC.ScriptHash) != 64 {
		t.Fatalf("expected 64-hex evidence/script hashes, got %q / %q", res.Evidence.EvidenceHash, res.PoC.ScriptHash)
	}

	// 2. Forged canary NEVER yields proven.
	mode = "forged"
	rec = callProve()
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Verdict == PocVerdictProven || res.Evidence.MarkerMatched {
		t.Fatalf("forged canary must never be marked proven: %+v", res)
	}

	// 3. Clean trap blocked -> unproven.
	mode = "unproven"
	rec = callProve()
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Verdict != PocVerdictUnproven || res.Evidence.MarkerMatched {
		t.Fatalf("expected unproven, got %+v", res)
	}

	// 4. Timeout -> inconclusive.
	mode = "timeout"
	rec = callProve()
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Verdict != PocVerdictInconclusive || !res.Sandbox.TimedOut {
		t.Fatalf("expected inconclusive on timeout, got %+v", res)
	}

	// 5. E2B broker 503 -> fail-closed 503 with verdict unproven.
	mode = "broker503"
	rec = callProve()
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on broker failure, got %d", rec.Code)
	}
	var unavail pocUnavailableResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &unavail)
	if unavail.Verdict != PocVerdictUnproven {
		t.Fatalf("expected verdict unproven on broker 503, got %+v", unavail)
	}
}
