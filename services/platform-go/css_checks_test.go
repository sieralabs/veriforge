package main

import (
	"context"
	"strings"
	"testing"
)

func TestCSSChecksSyntheticPR92PatternsCatchAllAndZeroFPWhenFixed(t *testing.T) {
	// Synthetic buggy design-system fixture modeling the four CSS/a11y defect
	// classes missed in frontend reviews:
	// 1) Author display on button classes without global [hidden] guard
	// 2) :focus-visible outline:none + box-shadow clobbered by equal-specificity card
	// 3) WCAG AA contrast failure on dark surface (#71717a on #0c0c0e = 4.04:1)
	// 4) Mobile drawer .is-open display outside @media (max-width: 767px)
	// 5) Cross-file custom-property consumer polarity inversion (#fff on #f4f4f5 = 1.10:1)
	buggyContents := []ReviewContentItem{
		{
			Path: "styles/tokens.css",
			Content: strings.Join([]string{
				":root {",
				"  --bg-surface: #0c0c0e;",
				"  --text-muted: #71717a;",
				"  --cta-bg: #f4f4f5;",
				"  --legacy-primary: var(--cta-bg);",
				"}",
				"",
			}, "\n"),
		},
		{
			Path: "styles/base.css",
			Content: strings.Join([]string{
				":focus-visible {",
				"  outline: none;",
				"  box-shadow: 0 0 0 2px #e88b48;",
				"}",
				"",
			}, "\n"),
		},
		{
			Path: "styles/components.css",
			Content: strings.Join([]string{
				".action-button {",
				"  display: inline-flex;",
				"  padding: 8px 14px;",
				"}",
				".queue-card {",
				"  cursor: pointer;",
				"  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.3);",
				"}",
				".sidebar-label {",
				"  font-size: 0.75rem;",
				"  color: var(--text-muted);",
				"}",
				"",
			}, "\n"),
		},
		{
			Path: "styles/nav.css",
			Content: strings.Join([]string{
				".mobile-toggle-btn {",
				"  display: none;",
				"}",
				".mobile-drawer {",
				"  display: none;",
				"}",
				".mobile-drawer.is-open {",
				"  display: grid;",
				"}",
				"@media (max-width: 767px) {",
				"  .mobile-toggle-btn {",
				"    display: inline-flex;",
				"  }",
				"}",
				"",
			}, "\n"),
		},
	}
	contextFiles := []ReviewContentItem{
		{
			Path: "src/legacy-panel.ts",
			Content: strings.Join([]string{
				"const css = `",
				"  .legacy-mode-btn[aria-pressed='true'] {",
				"    background: var(--legacy-primary);",
				"    color: #ffffff;",
				"  }",
				"`;",
				"",
			}, "\n"),
		},
	}

	raw := runDeterministicCSSChecks(buggyContents, contextFiles)
	verified, stats, err := verifyFindingCitations(context.Background(), raw, buggyContents)
	if err != nil {
		t.Fatalf("verifyFindingCitations error: %v", err)
	}
	if stats.Dropped != 0 {
		t.Fatalf("expected 0 dropped citations for deterministic CSS findings, got %d (raw=%+v)", stats.Dropped, raw)
	}

	wantSubstrings := map[string]string{
		"styles/base.css":       "overwritten by .queue-card",
		"styles/components.css": "[hidden]",
		"styles/nav.css":        "@media (max-width:",
		"styles/tokens.css":     "--legacy-primary",
	}
	for file, substr := range wantSubstrings {
		found := false
		for _, f := range verified {
			if f.File == file && strings.Contains(f.Title, substr) && f.CitationVerified {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing expected deterministic finding in %s containing %q; got %+v", file, substr, verified)
		}
	}
	// Also ensure WCAG AA contrast failure was caught on styles/components.css.
	foundContrast := false
	for _, f := range verified {
		if f.File == "styles/components.css" && strings.Contains(f.Title, "WCAG AA text contrast failure") {
			foundContrast = true
			break
		}
	}
	if !foundContrast {
		t.Errorf("missing WCAG AA contrast finding on styles/components.css; got %+v", verified)
	}

	// Fixed version of the same synthetic fixture must produce 0 findings.
	fixedContents := []ReviewContentItem{
		{
			Path: "styles/tokens.css",
			Content: strings.Join([]string{
				":root {",
				"  --bg-surface: #0c0c0e;",
				"  --text-muted: #8a8a96;",
				"  --cta-bg: #f4f4f5;",
				"  --cta-text: #050505;",
				"  --legacy-primary: var(--cta-bg);",
				"}",
				"",
			}, "\n"),
		},
		{
			Path: "styles/base.css",
			Content: strings.Join([]string{
				"[hidden] {",
				"  display: none !important;",
				"}",
				":focus-visible {",
				"  outline: 2px solid #e88b48;",
				"  outline-offset: 2px;",
				"}",
				"",
			}, "\n"),
		},
		{
			Path: "styles/components.css",
			Content: strings.Join([]string{
				".action-button {",
				"  display: inline-flex;",
				"  padding: 8px 14px;",
				"}",
				".queue-card {",
				"  cursor: pointer;",
				"  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.3);",
				"}",
				".sidebar-label {",
				"  font-size: 0.75rem;",
				"  color: var(--text-muted);",
				"}",
				".legacy-mode-btn[aria-pressed='true'] {",
				"  background: var(--cta-bg);",
				"  color: var(--cta-text);",
				"}",
				"",
			}, "\n"),
		},
		{
			Path: "styles/nav.css",
			Content: strings.Join([]string{
				".mobile-toggle-btn {",
				"  display: none;",
				"}",
				".mobile-drawer {",
				"  display: none;",
				"}",
				"@media (max-width: 767px) {",
				"  .mobile-toggle-btn {",
				"    display: inline-flex;",
				"  }",
				"  .mobile-drawer.is-open {",
				"    display: grid;",
				"  }",
				"}",
				"",
			}, "\n"),
		},
	}

	fixedFindings := runDeterministicCSSChecks(fixedContents, contextFiles)
	if len(fixedFindings) != 0 {
		t.Fatalf("expected 0 findings on fixed stylesheet fixture, got %+v", fixedFindings)
	}
}

func TestDiffContextAndFullFilesUpgrade(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/src/app.ts b/src/app.ts",
		"--- a/src/app.ts",
		"+++ b/src/app.ts",
		"@@ -10,3 +10,3 @@",
		" const a = 1;",
		"-const primary = '#111827';",
		"+const primary = '#f4f4f5';",
		" export { a, primary };",
		"",
	}, "\n")

	fullApp := strings.Join([]string{
		"// line 1 helper",
		"function scrollToSection() { window.scrollTo(0, 0); }",
		"",
		"",
		"",
		"",
		"",
		"",
		"",
		"const a = 1;",
		"const primary = '#f4f4f5';",
		"export { a, primary };",
		"",
	}, "\n")
	ctxConsumer := ReviewContentItem{Path: "src/consumer.ts", Content: "export const color = '#fff';\n"}

	input, err := inputFromDiffWithContext(diff, "review", []ReviewContentItem{{Path: "src/app.ts", Content: fullApp}}, []ReviewContentItem{ctxConsumer})
	if err != nil {
		t.Fatalf("inputFromDiffWithContext failed: %v", err)
	}
	if !strings.Contains(input.diffContext, "-const primary = '#111827';") {
		t.Fatalf("expected removed line preserved in diffContext, got %q", input.diffContext)
	}
	if len(input.contents) != 1 || !strings.Contains(input.contents[0].Content, "function scrollToSection()") {
		t.Fatalf("expected full postimage upgrade in contents, got %+v", input.contents)
	}
	if len(input.contextFiles) != 1 || input.contextFiles[0].Path != "src/consumer.ts" {
		t.Fatalf("expected read-only context_files preserved, got %+v", input.contextFiles)
	}
}

func TestOpenCoverageForReportsIncompleteOnFailedOrSkippedSinglePass(t *testing.T) {
	input, err := inputFromDiff(openTestDiff, "review")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		result      ReviewResult
		wantFailed  int
		wantSkipped bool
	}{
		{
			name:       "model failed",
			result:     ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted, ModelStatus: "failed"},
			wantFailed: 1,
		},
		{
			name:       "model skipped",
			result:     ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateCompleted, ModelStatus: "skipped"},
			wantFailed: 0,
		},
		{
			name:       "job failed",
			result:     ReviewResult{JobID: "open-0123456789abcdef01234567", Status: StateFailed},
			wantFailed: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cov := openCoverageFor(input, tc.result)
			if cov.Complete {
				t.Fatalf("expected Complete=false for %s, got %+v", tc.name, cov)
			}
			if cov.ChunksReviewed != 0 || cov.FilesReviewed != 0 {
				t.Fatalf("expected 0 reviewed for %s, got %+v", tc.name, cov)
			}
			if cov.ChunksFailed != tc.wantFailed {
				t.Fatalf("ChunksFailed = %d, want %d", cov.ChunksFailed, tc.wantFailed)
			}
		})
	}
}

func TestSortFindingsBySeverityOrdersCriticalBeforeLow(t *testing.T) {
	in := []ReviewFinding{
		{Severity: "low", File: "a.ts", Line: 1, Title: "low finding"},
		{Severity: "critical", File: "z.ts", Line: 50, Title: "critical finding"},
		{Severity: "high", File: "m.ts", Line: 10, Title: "high finding"},
		{Severity: "medium", File: "b.ts", Line: 2, Title: "medium finding"},
	}
	got := sortFindingsBySeverity(in)
	want := []string{"critical", "high", "medium", "low"}
	for i, w := range want {
		if got[i].Severity != w {
			t.Fatalf("index %d severity = %q, want %q (all=%+v)", i, got[i].Severity, w, got)
		}
	}
}
