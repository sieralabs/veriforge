package main

import (
	"strings"
	"testing"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

func TestCalibrateAndSortPRScenario(t *testing.T) {
	contents := []ReviewContentItem{
		{
			Path: "apps/web/a_styles.css",
			Content: strings.Join([]string{
				".modal { display: flex; }",
				".drawer { display: block; }",
				".panel { display: grid; }",
				".menu { display: inline-flex; }",
				".tooltip { display: block; }",
				".popover { display: flex; }",
				".banner { display: flex; }",
			}, "\n"),
		},
		{
			Path: "pkg/crypto/z_proof.go",
			Content: strings.Join([]string{
				"package crypto",
				"",
				"func verifyProofDigest(sig []byte, digest []byte) bool {",
				"    valid := true // default true when proof optional",
				"    if len(sig) == 0 {",
				"        return valid",
				"    }",
				"    return checkSig(sig, digest)",
				"}",
			}, "\n"),
		},
		{
			Path: "services/wallet/signing_cors.rs",
			Content: strings.Join([]string{
				"pub fn wallet_signing_router() -> Router {",
				"    let cors = CorsLayer::new().allow_origin(Any).allow_credentials(true);",
				"    Router::new().route(\"/signing/tx\", post(sign_wallet_tx)).layer(cors)",
				"}",
			}, "\n"),
		},
		{
			Path: "services/node/healthz.go",
			Content: strings.Join([]string{
				"package node",
				"",
				"func handleHealthz(w http.ResponseWriter, r *http.Request) {",
				"    s.walletMu.Lock()",
				"    defer s.walletMu.Unlock()",
				"    _ = s.rpcClient.Ping(r.Context())",
				"    w.WriteHeader(http.StatusOK)",
				"}",
			}, "\n"),
		},
		{
			Path: "services/wallet/restart_recovery_test.go",
			Content: strings.Join([]string{
				"package wallet",
				"",
				"func TestRestartRecoveryFunding(t *testing.T) {",
				"    if err := recoverWalletFunding(); err != nil {",
				"        return // swallows error and passes",
				"    }",
				"}",
			}, "\n"),
		},
	}

	raw := []ReviewFinding{
		// Deliberately put 7 CSS low findings first (alphabetically "apps/...")
		{Severity: "low", File: "apps/web/a_styles.css", Line: 1, Title: "Author display rule overrides HTML [hidden]", Evidence: ".modal { display: flex; }", Validated: true, CitationVerified: true},
		{Severity: "low", File: "apps/web/a_styles.css", Line: 2, Title: "Author display rule overrides HTML [hidden]", Evidence: ".drawer { display: block; }", Validated: true, CitationVerified: true},
		{Severity: "low", File: "apps/web/a_styles.css", Line: 3, Title: "Author display rule overrides HTML [hidden]", Evidence: ".panel { display: grid; }", Validated: true, CitationVerified: true},
		{Severity: "low", File: "apps/web/a_styles.css", Line: 4, Title: "Author display rule overrides HTML [hidden]", Evidence: ".menu { display: inline-flex; }", Validated: true, CitationVerified: true},
		{Severity: "low", File: "apps/web/a_styles.css", Line: 5, Title: "Author display rule overrides HTML [hidden]", Evidence: ".tooltip { display: block; }", Validated: true, CitationVerified: true},
		{Severity: "low", File: "apps/web/a_styles.css", Line: 6, Title: "Author display rule overrides HTML [hidden]", Evidence: ".popover { display: flex; }", Validated: true, CitationVerified: true},
		{Severity: "low", File: "apps/web/a_styles.css", Line: 7, Title: "Author display rule overrides HTML [hidden]", Evidence: ".banner { display: flex; }", Validated: true, CitationVerified: true},
		// Conservative model severities for high-risk runtime/security bugs
		{Severity: "low", File: "services/wallet/restart_recovery_test.go", Line: 5, Title: "False passing test swallows error on funding recovery", Evidence: "return // swallows error and passes", Validated: true, CitationVerified: true},
		{Severity: "medium", File: "services/node/healthz.go", Line: 4, Title: "Blocking mutex held across RPC call stalls /healthz", Evidence: "s.walletMu.Lock()", Validated: true, CitationVerified: true},
		{Severity: "medium", File: "services/wallet/signing_cors.rs", Line: 2, Title: "Permissive CORS wildcard origin enabled on signing route", Evidence: "CorsLayer::new().allow_origin(Any).allow_credentials(true);", Validated: true, CitationVerified: true},
		{Severity: "medium", File: "pkg/crypto/z_proof.go", Line: 4, Title: "Verification flag defaults to true when signature is empty", Evidence: "valid := true // default true when proof optional", Validated: true, CitationVerified: true},
	}

	got := calibrateAndSortFindings(raw, contents, nil)
	if len(got) != len(raw) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(raw))
	}

	// Top 2 must be the critical security bugs (proof digest + wallet signing CORS).
	if got[0].Severity != "critical" || got[0].File != "pkg/crypto/z_proof.go" {
		t.Fatalf("got[0] = %+v, want critical pkg/crypto/z_proof.go", got[0])
	}
	if got[1].Severity != "critical" || got[1].File != "services/wallet/signing_cors.rs" {
		t.Fatalf("got[1] = %+v, want critical services/wallet/signing_cors.rs", got[1])
	}
	// Positions 3 & 4 must be high (blocking mutex on /healthz + false-passing funding test).
	if got[2].Severity != "high" || got[2].File != "services/node/healthz.go" {
		t.Fatalf("got[2] = %+v, want high services/node/healthz.go", got[2])
	}
	if got[3].Severity != "high" || got[3].File != "services/wallet/restart_recovery_test.go" {
		t.Fatalf("got[3] = %+v, want high services/wallet/restart_recovery_test.go", got[3])
	}
	// All 7 CSS [hidden] findings must remain low and sit cleanly at indices 4..10.
	for i := 4; i < len(got); i++ {
		if got[i].Severity != "low" || got[i].File != "apps/web/a_styles.css" {
			t.Fatalf("got[%d] = %+v, want low apps/web/a_styles.css", i, got[i])
		}
	}
}

func TestCalibrateBugBankBaseSeverityAndElevateOn(t *testing.T) {
	entries := []bugbank.RetrievedEntry{
		{
			ID:           "pb-stale-nonce-reuse",
			Class:        "stale-nonce-reuse",
			Language:     "Go",
			Similarity:   0.72,
			BaseSeverity: "medium",
			ElevateOn:    []string{"signing", "digest", "wallet"},
			Hint: bugbank.PromptHint{
				Class:   "stale-nonce-reuse",
				Trigger: "Reusing a cached nonce across requests without incrementing",
			},
		},
	}

	// Case 1: regular file, 0 elevate_on hits -> base_severity floor (medium)
	regularContents := []ReviewContentItem{
		{Path: "pkg/ui/table.go", Content: "func renderTable() {\n\tnonce := cachedNonce\n}\n"},
	}
	gotRegular := calibrateAndSortFindings([]ReviewFinding{
		{Severity: "low", File: "pkg/ui/table.go", Line: 2, Title: "Stale nonce reuse across renders", Evidence: "nonce := cachedNonce"},
	}, regularContents, entries)
	if gotRegular[0].Severity != "medium" {
		t.Fatalf("regular severity = %q, want medium (base_severity floor)", gotRegular[0].Severity)
	}

	// Case 2: 1 elevate_on hit ("signing") -> medium + 1 = high
	oneHitContents := []ReviewContentItem{
		{Path: "pkg/rpc/signing.go", Content: "func handleSigning() {\n\tnonce := cachedNonce\n}\n"},
	}
	gotOneHit := calibrateAndSortFindings([]ReviewFinding{
		{Severity: "medium", File: "pkg/rpc/signing.go", Line: 2, Title: "Stale nonce reuse in request", Evidence: "nonce := cachedNonce"},
	}, oneHitContents, entries)
	if gotOneHit[0].Severity != "high" {
		t.Fatalf("one-hit severity = %q, want high", gotOneHit[0].Severity)
	}

	// Case 3: 2+ elevate_on hits ("signing" from path + "digest" from camelCase signTxDigest) -> medium + 2 = critical
	twoHitContents := []ReviewContentItem{
		{Path: "pkg/rpc/signing.go", Content: "func signTxDigest() {\n\tnonce := cachedNonce\n}\n"},
	}
	gotTwoHits := calibrateAndSortFindings([]ReviewFinding{
		{Severity: "medium", File: "pkg/rpc/signing.go", Line: 2, Title: "Stale nonce reuse in request", Evidence: "nonce := cachedNonce"},
	}, twoHitContents, entries)
	if gotTwoHits[0].Severity != "critical" {
		t.Fatalf("two-hit severity = %q, want critical", gotTwoHits[0].Severity)
	}
}

func TestCalibratePrecisionGuardsNoFalseElevations(t *testing.T) {
	// 1. "design" and "assign" must NOT match the "sig" context token.
	contents := []ReviewContentItem{
		{
			Path: "pkg/ui/design_assign.go",
			Content: strings.Join([]string{
				"func assignDesignOption() bool {",
				"\treturn true // default true for design preview",
				"}",
				"// Unrelated sibling security function within 12 lines must not elevate preview flag",
				"func verifySignature(sig []byte) bool { return len(sig) > 0 }",
			}, "\n"),
		},
		{
			Path:    "pkg/admin/cors_safe.go",
			Content: "func adminHandler() { w.Header().Set(\"Access-Control-Allow-Credentials\", \"false\") }\n",
		},
		{
			Path:    "pkg/cache/snapshot.go",
			Content: "func snapshotPathname() { _ = \"snapshot pathname\" }\n",
		},
	}
	gotDesign := calibrateAndSortFindings([]ReviewFinding{
		{Severity: "medium", File: "pkg/ui/design_assign.go", Line: 2, Title: "Preview flag defaults to true", Evidence: "return true // default true for design preview"},
	}, contents, nil)
	if gotDesign[0].Severity != "medium" {
		t.Fatalf("design/sibling severity = %q, want medium (must not false-elevate from sibling function or sig substring)", gotDesign[0].Severity)
	}

	// 2. Access-Control-Allow-Credentials: false must NOT trigger permissive CORS elevation.
	gotSafeCORS := calibrateAndSortFindings([]ReviewFinding{
		{Severity: "low", File: "pkg/admin/cors_safe.go", Line: 1, Title: "Access-Control-Allow-Credentials set explicitly to false", Evidence: "Access-Control-Allow-Credentials"},
	}, contents, nil)
	if gotSafeCORS[0].Severity != "low" {
		t.Fatalf("safe CORS severity = %q, want low", gotSafeCORS[0].Severity)
	}

	// 3. Multi-word elevate_on "hot path" must NOT match "snapshot pathname".
	entries := []bugbank.RetrievedEntry{
		{
			ID:           "pb-cache-miss",
			Class:        "cache-miss",
			Language:     "Go",
			BaseSeverity: "low",
			ElevateOn:    []string{"hot path"},
		},
	}
	gotHotPath := calibrateAndSortFindings([]ReviewFinding{
		{Severity: "low", File: "pkg/cache/snapshot.go", Line: 1, Title: "Cache miss on snapshot pathname", Evidence: "snapshot pathname"},
	}, contents, entries)
	if gotHotPath[0].Severity != "low" {
		t.Fatalf("snapshot pathname severity = %q, want low", gotHotPath[0].Severity)
	}

	// 4. "major" alias sorts above "info" / "low".
	sortedAliases := sortFindingsBySeverity([]ReviewFinding{
		{Severity: "info", File: "a.go", Line: 1, Title: "Info note"},
		{Severity: "major", File: "z.go", Line: 2, Title: "Major bug"},
	})
	if sortedAliases[0].Title != "Major bug" {
		t.Fatalf("expected major to sort ahead of info, got: %+v", sortedAliases)
	}
}

func TestBugBankEntryCalibrationValidationAndZeroPromptTokens(t *testing.T) {
	base := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-default-true-flag-test",
		Bank:         bugbank.BankProduction,
		Language:     "Go",
		Class:        "default-true-flag",
		Trigger:      "Boolean verification flag defaults to true when input is empty",
		GuardMissing: "Initialize verification flags to false and explicitly validate",
		Example:      "valid := true; if len(sig) == 0 { return valid }",
		Trap:         "Flag controls a non-security display preference",
		BaseSeverity: "medium",
		ElevateOn:    []string{"proof", "digest", "verify", "auth", "sig"},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("expected valid calibrated entry, got error: %v", err)
	}

	// Ensure calibration metadata NEVER leaks into the LLM prompt hint.
	hint := base.ToPromptHint().FormatCompressed()
	if strings.Contains(hint, "base_severity") || strings.Contains(hint, "elevate_on") {
		t.Fatalf("calibration fields leaked into prompt hint: %s", hint)
	}

	badSev := base
	badSev.BaseSeverity = "urgent"
	if err := badSev.Validate(); err == nil {
		t.Fatal("expected error for invalid base_severity")
	}

	emptyKw := base
	emptyKw.ElevateOn = []string{"auth", "   "}
	if err := emptyKw.Validate(); err == nil {
		t.Fatal("expected error for empty elevate_on keyword")
	}
}

func TestGitHubCommentSortsCriticalAndHighFirstBeforeCapping(t *testing.T) {
	findings := make([]ReviewFinding, 0, githubAppMaxCommentFindings+2)
	for i := 0; i < githubAppMaxCommentFindings; i++ {
		findings = append(findings, ReviewFinding{
			Severity: "low",
			File:     "a_styles.css",
			Line:     i + 1,
			Title:    "CSS [hidden] override",
		})
	}
	findings = append(findings,
		ReviewFinding{Severity: "high", File: "z_healthz.go", Line: 10, Title: "Blocking mutex on /healthz"},
		ReviewFinding{Severity: "critical", File: "z_proof.go", Line: 4, Title: "Proof digest verification defaults true"},
	)

	calibrated := calibrateAndSortFindings(findings, nil, nil)
	body := formatGitHubAppComment(
		"<!-- veriforge-review -->",
		githubAppReviewRequest{FullName: "veriforgeai/veriforge", PullRequest: 10, HeadSHA: "abcdef123456"},
		"job-pr10",
		ReviewResult{Status: StateCompleted, ModelStatus: "reviewed", Findings: calibrated},
		openReviewInput{},
		"https://veriforge.sieralabs.com",
	)

	critIdx := strings.Index(body, "1. **[CRITICAL]** `z_proof.go:4`")
	majorIdx := strings.Index(body, "2. **[MAJOR]** `z_healthz.go:10`")
	if critIdx == -1 || majorIdx == -1 || critIdx >= majorIdx {
		t.Fatalf("expected CRITICAL at #1 and MAJOR at #2 in GitHub comment, got:\n%s", body)
	}
}

func TestCalibrateAndSortPreservesBatchOrdering(t *testing.T) {
	contents := []ReviewContentItem{
		{Path: "pkg/crypto/proof.go", Content: strings.Repeat("func verifyProofDigest() bool { return true }\n", 200)},
		{Path: "apps/web/app.css", Content: strings.Repeat(".btn { display: flex; }\n", 200)},
	}
	findings := make([]ReviewFinding, 0, 25)
	for i := 0; i < 20; i++ {
		findings = append(findings, ReviewFinding{
			Severity: "low", File: "apps/web/app.css", Line: i + 1, Title: "Author display rule overrides HTML [hidden]", Evidence: ".btn { display: flex; }",
		})
	}
	for i := 0; i < 5; i++ {
		findings = append(findings, ReviewFinding{
			Severity: "medium", File: "pkg/crypto/proof.go", Line: i + 1, Title: "Verification flag defaults to true", Evidence: "return true",
		})
	}

	got := calibrateAndSortFindings(findings, contents, nil)
	if len(got) != 25 || got[0].Severity != "critical" || got[24].Severity != "low" {
		t.Fatalf("unexpected calibration result: first=%+v last=%+v", got[0], got[24])
	}
}

func BenchmarkCalibrateAndSortFindings(b *testing.B) {
	contents := []ReviewContentItem{
		{Path: "pkg/crypto/proof.go", Content: strings.Repeat("func verifyProofDigest() bool { return true }\n", 200)},
		{Path: "apps/web/app.css", Content: strings.Repeat(".btn { display: flex; }\n", 200)},
	}
	entries := []bugbank.RetrievedEntry{
		{
			ID:           "pb-default-true",
			Class:        "verification-flag-defaults-true",
			Language:     "Go",
			BaseSeverity: "medium",
			ElevateOn:    []string{"proof", "digest", "verify", "signing"},
		},
	}
	findings := make([]ReviewFinding, 0, 25)
	for i := 0; i < 20; i++ {
		findings = append(findings, ReviewFinding{
			Severity: "low", File: "apps/web/app.css", Line: i + 1, Title: "Author display rule overrides HTML [hidden]", Evidence: ".btn { display: flex; }",
		})
	}
	for i := 0; i < 5; i++ {
		findings = append(findings, ReviewFinding{
			Severity: "medium", File: "pkg/crypto/proof.go", Line: i + 1, Title: "Verification flag defaults to true", Evidence: "return true",
		})
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = calibrateAndSortFindings(findings, contents, entries)
	}
}
