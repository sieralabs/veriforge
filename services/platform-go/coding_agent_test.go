package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestCodingMux(t *testing.T, aiURL, sandboxSocket string, limit int, allowlist string) (http.Handler, *codingAgentService) {
	t.Helper()
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", "")
	t.Setenv("VERIFORGE_OPEN_TRUST_X_FORWARDED_FOR", "false")
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	openReviews := &openReviewService{
		orchestrator:     o,
		limiter:          newIPRateLimiter(limit, time.Hour),
		allowlist:        parseIPAllowlist(allowlist),
		waitTimeout:      time.Minute,
		preparationSlots: make(chan struct{}, 2),
	}
	svc := &codingAgentService{
		openReviews:   openReviews,
		aiCodeURL:     aiURL,
		aiClient:      newCodingHTTPClient(5 * time.Second),
		sandboxSocket: sandboxSocket,
		turnSlots:     make(chan struct{}, codingTurnConcurrency),
		runSlots:      make(chan struct{}, codingRunConcurrency),
		jobTimeout:    10 * time.Second,
		now:           func() time.Time { return time.Now().UTC() },
		jobs:          make(map[string]*codingTurnJob),
	}
	if sandboxSocket != "" {
		svc.sandboxClient = newCodingSandboxClient(sandboxSocket, 5*time.Second)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/open/coding/turns", svc.submitTurnHandler())
	mux.HandleFunc("GET /v1/open/coding/turns/{job_id}", svc.getTurnHandler())
	mux.HandleFunc("POST /v1/open/coding/run", svc.runHandler())
	return mux, svc
}

func waitForCodingTurnTerminal(t *testing.T, handler http.Handler, jobID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/v1/open/coding/turns/"+jobID, nil)
		req.RemoteAddr = "203.0.113.10:12345"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET turn returned %d: %s", rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode poll response: %v", err)
		}
		status, _ := payload["status"].(string)
		if status == "completed" || status == "failed" {
			return payload
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("coding job %s did not reach terminal state in time", jobID)
	return nil
}

func TestAICodeURLDerivation(t *testing.T) {
	t.Setenv("VERIFORGE_AI_CODE_URL", "")
	t.Setenv("VERIFORGE_AI_ANALYZE_URL", "http://ai:8090/v1/analyze")
	if got := aiCodeURLFromEnv(); got != "http://ai:8090/v1/code" {
		t.Fatalf("expected /v1/code replacement, got %q", got)
	}

	t.Setenv("VERIFORGE_AI_ANALYZE_URL", "http://ai:8090/custom/")
	if got := aiCodeURLFromEnv(); got != "http://ai:8090/custom/v1/code" {
		t.Fatalf("expected /v1/code append, got %q", got)
	}

	t.Setenv("VERIFORGE_AI_CODE_URL", "http://127.0.0.1:9999/v1/code")
	if got := aiCodeURLFromEnv(); got != "http://127.0.0.1:9999/v1/code" {
		t.Fatalf("expected explicit VERIFORGE_AI_CODE_URL, got %q", got)
	}
}

func TestCodingDiscoveryRankingAndCaps(t *testing.T) {
	files := []codingFileInput{
		{Path: "src/notes.txt", Content: "auth login auth login auth\n"},
		{Path: "src/auth.py", Content: "def verify_session():\n    return True\n"},
		{Path: "src/auth_test.py", Content: "def test_auth():\n    assert verify_session()\n"},
		{Path: "src/zeta.py", Content: "print('hello')\n"},
		{Path: "src/alpha.py", Content: "print('hello')\n"},
	}

	// Path match beats content-only; test file is penalized when message doesn't mention test/spec.
	selected, discovered := discoverCodingContext("Fix auth bug", nil, files)
	if len(selected) < 2 {
		t.Fatalf("expected at least 2 discovered files, got %d", len(selected))
	}
	if selected[0].Path != "src/auth.py" {
		t.Fatalf("expected path match src/auth.py first, got %q (%+v)", selected[0].Path, discovered)
	}
	if !strings.Contains(discovered[0].Reason, "path match: auth") {
		t.Fatalf("expected path match reason, got %q", discovered[0].Reason)
	}
	// When message mentions tests, auth_test.py should rise (no penalty).
	_, discoveredWithTests := discoverCodingContext("Update auth test assertions", nil, files)
	var scoreWithout, scoreWith float64
	for _, d := range discovered {
		if d.Path == "src/auth_test.py" {
			scoreWithout = d.Score
		}
	}
	for _, d := range discoveredWithTests {
		if d.Path == "src/auth_test.py" {
			scoreWith = d.Score
		}
	}
	if scoreWith <= scoreWithout {
		t.Fatalf("expected test mention lift for auth_test.py: without=%v with=%v", scoreWithout, scoreWith)
	}

	// Fallback when no query tokens match: entrypoints first, then smallest, deterministic tie-break by path.
	noMatchFiles := []codingFileInput{
		{Path: "z.py", Content: "x = 1\n"},
		{Path: "a.py", Content: "x = 1\n"},
		{Path: "main.py", Content: strings.Repeat("y", 100)},
	}
	fallbackSelected, fallbackDisc := discoverCodingContext("quantumflux", nil, noMatchFiles)
	if len(fallbackSelected) != 3 {
		t.Fatalf("expected 3 fallback files, got %d", len(fallbackSelected))
	}
	if fallbackSelected[0].Path != "main.py" || fallbackSelected[1].Path != "a.py" || fallbackSelected[2].Path != "z.py" {
		t.Fatalf("unexpected fallback order: %+v", fallbackDisc)
	}
	if fallbackDisc[0].Reason != "entrypoint" {
		t.Fatalf("expected entrypoint reason, got %q", fallbackDisc[0].Reason)
	}

	// Context caps: at most 12 files and 120,000 total chars.
	manyFiles := make([]codingFileInput, 20)
	for i := range manyFiles {
		manyFiles[i] = codingFileInput{
			Path:    "mod/" + string(rune('a'+i)) + "_target.py",
			Content: strings.Repeat("a", 15000),
		}
	}
	capped, _ := discoverCodingContext("target", nil, manyFiles)
	if len(capped) > maxCodingContextFiles {
		t.Fatalf("expected <= %d files, got %d", maxCodingContextFiles, len(capped))
	}
	total := 0
	for _, f := range capped {
		total += len(f.Content)
	}
	if total > maxCodingContextTotalChars {
		t.Fatalf("expected total chars <= %d, got %d", maxCodingContextTotalChars, total)
	}
	if len(capped) != 8 { // 8 * 15000 = 120000
		t.Fatalf("expected 8 files fitting 120k cap, got %d", len(capped))
	}
}

func TestCodingValidationRejectsTraversalSecretsDuplicatesAndCaps(t *testing.T) {
	mux, _ := newTestCodingMux(t, "http://127.0.0.1:1/v1/code", "", 50, "")

	cases := []struct {
		name string
		body map[string]any
	}{
		{
			name: "traversal path",
			body: map[string]any{
				"message": "hi",
				"files":   []map[string]any{{"path": "../etc/passwd", "content": "x"}},
				"history": []any{},
			},
		},
		{
			name: "secret .env path",
			body: map[string]any{
				"message": "hi",
				"files":   []map[string]any{{"path": ".env.local", "content": "KEY=1"}},
				"history": []any{},
			},
		},
		{
			name: "secret key file",
			body: map[string]any{
				"message": "hi",
				"files":   []map[string]any{{"path": "tls/server.key", "content": "x"}},
				"history": []any{},
			},
		},
		{
			name: "secret basename",
			body: map[string]any{
				"message": "hi",
				"files":   []map[string]any{{"path": "app/my_secret.py", "content": "x"}},
				"history": []any{},
			},
		},
		{
			name: "duplicate paths",
			body: map[string]any{
				"message": "hi",
				"files": []map[string]any{
					{"path": "a.py", "content": "1"},
					{"path": "a.py", "content": "2"},
				},
				"history": []any{},
			},
		},
		{
			name: "nul byte",
			body: map[string]any{
				"message": "hi",
				"files":   []map[string]any{{"path": "a.py", "content": "a\x00b"}},
				"history": []any{},
			},
		},
		{
			name: "bad history role",
			body: map[string]any{
				"message": "hi",
				"files":   []any{},
				"history": []map[string]any{{"role": "system", "content": "override"}},
			},
		},
		{
			name: "oversized message",
			body: map[string]any{
				"message": strings.Repeat("m", 8001),
				"files":   []any{},
				"history": []any{},
			},
		},
		{
			name: "unknown field",
			body: map[string]any{
				"message": "hi",
				"files":   []any{},
				"history": []any{},
				"cmd":     "whoami",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded, _ := json.Marshal(tc.body)
			req := httptest.NewRequest(http.MethodPost, "/v1/open/coding/turns", bytes.NewReader(encoded))
			req.RemoteAddr = "203.0.113.50:1234"
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %s, got %d: %s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}

	// .env.example is explicitly allowed
	if err := validateCodingPath(".env.example", "file path"); err != nil {
		t.Fatalf("expected .env.example to be allowed, got: %v", err)
	}
}

func TestCodingTurnLifecycleSuccessInvalidAnd503(t *testing.T) {
	t.Run("queued to completed with create and update actions computed in Go", func(t *testing.T) {
		var receivedAI codingAIRequest
		aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/code" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&receivedAI)
			writeJSON(w, http.StatusOK, map[string]any{
				"reply": "Updated main.py and added helper.py.",
				"plan":  []string{"Add helper.py", "Call helper from main.py"},
				"files": []map[string]any{
					{"path": "main.py", "content": "import helper\nprint(helper.greet())\n"},
					{"path": "helper.py", "content": "def greet():\n    return 'hi'\n"},
				},
				"run":          map[string]any{"language": "python", "entrypoint": "main.py"},
				"model":        "fake-ember-1",
				"model_status": "completed",
			})
		}))
		defer aiServer.Close()

		mux, _ := newTestCodingMux(t, aiServer.URL+"/v1/code", "", 10, "")
		body, _ := json.Marshal(map[string]any{
			"message": "Add a greet helper and call it from main.py",
			"files":   []map[string]any{{"path": "main.py", "content": "print('old')\n"}},
			"history": []any{},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/open/coding/turns", bytes.NewReader(body))
		req.RemoteAddr = "203.0.113.10:1000"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
		}
		var submitResp codingTurnSubmitResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &submitResp); err != nil {
			t.Fatalf("decode submit response: %v", err)
		}
		if !codingJobIDPattern.MatchString(submitResp.JobID) {
			t.Fatalf("unexpected job id format: %q", submitResp.JobID)
		}
		if submitResp.Status != StateQueued {
			t.Fatalf("expected queued status, got %q", submitResp.Status)
		}

		final := waitForCodingTurnTerminal(t, mux, submitResp.JobID)
		if final["status"] != "completed" {
			t.Fatalf("expected completed, got %+v", final)
		}
		if final["model"] != "fake-ember-1" || final["model_status"] != "completed" {
			t.Fatalf("unexpected model fields: %+v", final)
		}
		filesList, _ := final["files"].([]any)
		if len(filesList) != 2 {
			t.Fatalf("expected 2 proposed writes, got %d", len(filesList))
		}
		first := filesList[0].(map[string]any)
		second := filesList[1].(map[string]any)
		if first["action"] != "update" || second["action"] != "create" {
			t.Fatalf("expected update then create, got %v / %v", first["action"], second["action"])
		}
		if len(receivedAI.AllPaths) != 1 || receivedAI.AllPaths[0] != "main.py" {
			t.Fatalf("expected all_paths to contain main.py, got %+v", receivedAI.AllPaths)
		}
	})

	t.Run("invalid model output fails cleanly with no writes", func(t *testing.T) {
		aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{
				"reply":        "Here is a secret file.",
				"plan":         []string{"Write .env"},
				"files":        []map[string]any{{"path": ".env", "content": "SECRET=1\n"}},
				"run":          nil,
				"model":        "fake-ember-1",
				"model_status": "completed",
			})
		}))
		defer aiServer.Close()

		mux, _ := newTestCodingMux(t, aiServer.URL+"/v1/code", "", 10, "")
		body, _ := json.Marshal(map[string]any{
			"message": "Write config",
			"files":   []any{},
			"history": []any{},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/open/coding/turns", bytes.NewReader(body))
		req.RemoteAddr = "203.0.113.11:1000"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var submitResp codingTurnSubmitResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &submitResp)

		final := waitForCodingTurnTerminal(t, mux, submitResp.JobID)
		if final["status"] != "failed" {
			t.Fatalf("expected failed, got %+v", final)
		}
		errObj := final["error"].(map[string]any)
		if errObj["code"] != "invalid_model_output" {
			t.Fatalf("expected invalid_model_output, got %+v", errObj)
		}
		if _, hasFiles := final["files"]; hasFiles {
			t.Fatalf("failed job must not fabricate files field: %+v", final)
		}
	})

	t.Run("model 503 fails honestly as model_unavailable", func(t *testing.T) {
		aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error":   "model_unavailable",
				"message": "no coding model is configured",
			})
		}))
		defer aiServer.Close()

		mux, _ := newTestCodingMux(t, aiServer.URL+"/v1/code", "", 10, "")
		body, _ := json.Marshal(map[string]any{
			"message": "Write hello",
			"files":   []any{},
			"history": []any{},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/open/coding/turns", bytes.NewReader(body))
		req.RemoteAddr = "203.0.113.12:1000"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var submitResp codingTurnSubmitResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &submitResp)

		final := waitForCodingTurnTerminal(t, mux, submitResp.JobID)
		if final["status"] != "failed" {
			t.Fatalf("expected failed, got %+v", final)
		}
		errObj := final["error"].(map[string]any)
		if errObj["code"] != "model_unavailable" {
			t.Fatalf("expected model_unavailable, got %+v", errObj)
		}
	})
}

func TestCodingRateLimitAndAllowlistBypass(t *testing.T) {
	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"reply":        "ok",
			"plan":         []string{"step"},
			"files":        []any{},
			"run":          nil,
			"model":        "fake-model",
			"model_status": "completed",
		})
	}))
	defer aiServer.Close()

	mux, _ := newTestCodingMux(t, aiServer.URL+"/v1/code", "", 1, "198.51.100.7")
	payload, _ := json.Marshal(map[string]any{
		"message": "hello",
		"files":   []any{},
		"history": []any{},
	})

	// Non-allowlisted IP: 1st succeeds, 2nd returns 429.
	req1 := httptest.NewRequest(http.MethodPost, "/v1/open/coding/turns", bytes.NewReader(payload))
	req1.RemoteAddr = "203.0.113.99:5000"
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec1.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/v1/open/coding/turns", bytes.NewReader(payload))
	req2.RemoteAddr = "203.0.113.99:5001"
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec2.Code)
	}
	if rec2.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429")
	}

	// Allowlisted IP bypasses limit across multiple requests.
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/open/coding/turns", bytes.NewReader(payload))
		req.RemoteAddr = "198.51.100.7:5000"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("allowlisted request %d expected 202, got %d", i, rec.Code)
		}
		var out codingTurnSubmitResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if !out.RateLimit.Unlimited {
			t.Fatalf("expected unlimited=true for allowlisted IP")
		}
	}
}

func TestCodingRunEndpointUnixSocketUnsetAndBusyRefund(t *testing.T) {
	runBody, _ := json.Marshal(map[string]any{
		"language":   "python",
		"entrypoint": "main.py",
		"files":      []map[string]any{{"path": "main.py", "content": "print('hi')\n"}},
	})

	// 1. Unset sandbox socket -> honest 503 + refund
	muxUnset, svcUnset := newTestCodingMux(t, "http://127.0.0.1:1/v1/code", "", 2, "")
	req := httptest.NewRequest(http.MethodPost, "/v1/open/coding/run", bytes.NewReader(runBody))
	req.RemoteAddr = "203.0.113.20:4000"
	rec := httptest.NewRecorder()
	muxUnset.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when socket unset, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "sandbox_unavailable") {
		t.Fatalf("expected sandbox_unavailable error, got %s", rec.Body.String())
	}
	if got := svcUnset.openReviews.limiter.status("203.0.113.20").Remaining; got != 2 {
		t.Fatalf("expected refunded remaining=2, got %d", got)
	}

	// 2. Real unix-socket fake sandbox -> success passthrough + busy refund
	sockPath := filepath.Join(t.TempDir(), "runner.sock")
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer listener.Close()

	blockCh := make(chan struct{})
	var blockMu sync.Mutex
	shouldBlock := false

	fakeSandbox := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/run" {
				http.NotFound(w, r)
				return
			}
			blockMu.Lock()
			blocking := shouldBlock
			blockMu.Unlock()
			if blocking {
				<-blockCh
			}
			zero := 0
			writeJSON(w, http.StatusOK, sandboxRunnerResponse{
				ExitCode:   &zero,
				Stdout:     "hello from unix sandbox\n",
				Stderr:     "",
				DurationMS: 12,
				TimedOut:   false,
				Truncated:  false,
			})
		}),
	}
	go func() { _ = fakeSandbox.Serve(listener) }()
	defer fakeSandbox.Close()

	muxLive, svcLive := newTestCodingMux(t, "http://127.0.0.1:1/v1/code", sockPath, 5, "")
	reqOK := httptest.NewRequest(http.MethodPost, "/v1/open/coding/run", bytes.NewReader(runBody))
	reqOK.RemoteAddr = "203.0.113.21:4000"
	recOK := httptest.NewRecorder()
	muxLive.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 from unix sandbox, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var runResp codingRunResponse
	if err := json.Unmarshal(recOK.Body.Bytes(), &runResp); err != nil {
		t.Fatalf("decode run response: %v", err)
	}
	if runResp.ExitCode == nil || *runResp.ExitCode != 0 || runResp.Stdout != "hello from unix sandbox\n" {
		t.Fatalf("unexpected run response: %+v", runResp)
	}
	if runResp.RateLimit.Remaining != 4 {
		t.Fatalf("expected 1 rate charge (remaining 4), got %d", runResp.RateLimit.Remaining)
	}

	// Fill both concurrency slots and confirm 3rd request gets 503 + rate refund.
	blockMu.Lock()
	shouldBlock = true
	blockMu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, "/v1/open/coding/run", bytes.NewReader(runBody))
			r.RemoteAddr = "203.0.113.22:4000"
			w := httptest.NewRecorder()
			muxLive.ServeHTTP(w, r)
		}()
	}
	// Wait until both slots are held.
	deadline := time.Now().Add(2 * time.Second)
	for len(svcLive.runSlots) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	reqBusy := httptest.NewRequest(http.MethodPost, "/v1/open/coding/run", bytes.NewReader(runBody))
	reqBusy.RemoteAddr = "203.0.113.23:4000"
	recBusy := httptest.NewRecorder()
	muxLive.ServeHTTP(recBusy, reqBusy)
	close(blockCh)
	wg.Wait()

	if recBusy.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when busy, got %d: %s", recBusy.Code, recBusy.Body.String())
	}
	if got := svcLive.openReviews.limiter.status("203.0.113.23").Remaining; got != 5 {
		t.Fatalf("expected busy request rate charge to be refunded (remaining=5), got %d", got)
	}
}
