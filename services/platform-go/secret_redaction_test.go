package main

import (
	"context"
	"strings"
	"testing"
)

var (
	redactionFakeGitHub  = "gh" + "p_" + strings.Repeat("C", 36)
	redactionHighEntropy = "aB3dF6hJ9kL2mN5pQ8rS1tV4wX7yZ0"
)

func TestRedactionSensitiveLineCoversPlainLiteralsNotTraps(t *testing.T) {
	if !redactionSensitiveLine(`cfg = "` + redactionHighEntropy + `"`) {
		t.Fatal("plain high-entropy literal line must be redactable")
	}
	if !redactionSensitiveLine(`const x = "s3cr3tvalue";`) {
		t.Fatal("secret-shaped literal line must be redactable")
	}
	if redactionSensitiveLine(`password = os.environ["DB_PASSWORD"]`) {
		t.Fatal("env lookup trap line must not be redactable")
	}
	if redactionSensitiveLine(`api_key = "your-api-key-here"`) {
		t.Fatal("placeholder trap line must not be redactable")
	}
}

func TestVerifiedFindingEvidenceRedactedBeforePublication(t *testing.T) {
	contents := []ReviewContentItem{
		{Path: "app.go", Content: "package app\n\nvar cfg = \"" + redactionHighEntropy + "\"\n"},
	}
	findings := []ReviewFinding{
		{
			Severity: "high",
			File:     "app.go",
			Line:     3,
			Title:    "hardcoded " + redactionFakeGitHub,
			Evidence: `var cfg = "` + redactionHighEntropy + `"`,
		},
	}
	kept, stats, err := verifyFindingCitations(context.Background(), findings, contents)
	if err != nil {
		t.Fatalf("verifyFindingCitations: %v", err)
	}
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v stats = %+v; want one verified finding", kept, stats)
	}
	if strings.Contains(kept[0].Evidence, redactionHighEntropy) {
		t.Fatalf("published evidence leaked literal: %q", kept[0].Evidence)
	}
	if strings.Contains(kept[0].Title, redactionFakeGitHub) {
		t.Fatalf("published title leaked token: %q", kept[0].Title)
	}
	if !strings.Contains(kept[0].Evidence, "[REDACTED]") {
		t.Fatalf("published evidence = %q; want redaction marker", kept[0].Evidence)
	}
}

func TestMaskMultilineCredentialsMasksPlainLiteralBeforeChunkSplit(t *testing.T) {
	content := "cfg = \"" + redactionHighEntropy + "\"\n" +
		"connect(\"" + redactionFakeGitHub + "\")\n" +
		"password = os.environ[\"DB_PASSWORD\"]\n" +
		"label = \"Dashboard2026\"\n"
	masked := maskMultilineCredentials(content)
	if strings.Contains(masked, redactionHighEntropy) || strings.Contains(masked, redactionFakeGitHub) {
		t.Fatalf("chunk masking leaked plain literal: %q", masked)
	}
	if !strings.Contains(masked, `os.environ["DB_PASSWORD"]`) {
		t.Fatalf("chunk masking hid env trap: %q", masked)
	}
	if !strings.Contains(masked, "Dashboard2026") {
		t.Fatalf("chunk masking hid ordinary literal: %q", masked)
	}
	if strings.Count(masked, "\n") != strings.Count(content, "\n") {
		t.Fatalf("chunk masking changed line count: %q", masked)
	}
}

func TestLogRedactionMasksPlainLiteral(t *testing.T) {
	redacted := redactLogValue(map[string]any{
		"message": `cfg = "` + redactionHighEntropy + `"`,
		"note":    "leaked " + redactionFakeGitHub,
		"safe":    "Dashboard2026",
	})
	encoded := ""
	if m, ok := redacted.(map[string]any); ok {
		for _, v := range m {
			if s, ok := v.(string); ok {
				encoded += s + "\n"
			}
		}
	}
	if strings.Contains(encoded, redactionHighEntropy) || strings.Contains(encoded, redactionFakeGitHub) {
		t.Fatalf("log redaction leaked: %q", encoded)
	}
	if !strings.Contains(encoded, "Dashboard2026") {
		t.Fatalf("log redaction hid ordinary value: %q", encoded)
	}
}
