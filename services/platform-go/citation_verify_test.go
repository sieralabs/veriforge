package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// citationTestContents is a small two-file fixture whose lines are quoted by
// the tests below.
func citationTestContents() []ReviewContentItem {
	return []ReviewContentItem{
		{Path: "main.go", Content: "package main\n\nfunc main() {\n\tif err != nil {\n\t\treturn err\n\t}\n\tpassword = \"hunter2secret\"\n}\n"},
		{Path: "util.go", Content: "package util\n\nfunc helper() int {\n\treturn 42\n}\n"},
	}
}

func TestVerifyFindingCitationsAcceptsExactCitation(t *testing.T) {
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 4, Title: "unchecked error", Evidence: "if err != nil {"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, citationTestContents())
	if len(kept) != 1 || stats.Verified != 1 || stats.Dropped != 0 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding kept", kept, stats)
	}
	if !kept[0].CitationVerified || !kept[0].Validated {
		t.Fatalf("finding = %#v; want CitationVerified and Validated set", kept[0])
	}
	if kept[0].Line != 4 {
		t.Fatalf("line = %d; want the claimed line 4 kept", kept[0].Line)
	}
}

func TestVerifyFindingCitationsDropsFabricatedEvidence(t *testing.T) {
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 4, Title: "fabricated", Evidence: "this line appears nowhere in the source"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, citationTestContents())
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding dropped", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsEvidenceFromAnotherFile(t *testing.T) {
	// The evidence quotes main.go line 7, but the finding claims util.go:
	// the citation does not exist in the claimed file.
	findings := []ReviewFinding{{Severity: "high", File: "util.go", Line: 3, Title: "wrong file", Evidence: "password = \"hunter2secret\""}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, citationTestContents())
	if len(kept) != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding dropped", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsEmptyAndWeakEvidence(t *testing.T) {
	contents := citationTestContents()
	cases := []struct {
		name     string
		evidence string
	}{
		{"empty", ""},
		{"whitespace only", "   \n  "},
		{"bare closing brace", "}"},
		{"bare keyword", "return"},
		{"short fragment", "err !="},
	}
	for _, testCase := range cases {
		findings := []ReviewFinding{{Severity: "low", File: "main.go", Line: 4, Title: "weak", Evidence: testCase.evidence}}
		kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
		if len(kept) != 0 || stats.Dropped != 1 {
			t.Fatalf("%s: kept = %#v, stats = %+v; want dropped", testCase.name, kept, stats)
		}
	}
	// A full-line quotation stays strong even below the rune minimum,
	// unless the line is too short to identify anything (a brace line).
	findings := []ReviewFinding{{Severity: "low", File: "main.go", Line: 5, Title: "full line", Evidence: "return err"}}
	if kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents); len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("full-line quote kept = %#v, stats = %+v; want kept", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsPaddedEvidence(t *testing.T) {
	// The evidence embeds the real line inside a much longer fabricated
	// quote: the contains-source direction is bounded by
	// citationEvidenceSlack, so this padding must not verify.
	line := `password = "hunter2secret"`
	padded := line + " " + strings.Repeat("invented filler context ", 4)
	if utf8.RuneCountInString(strings.Join(strings.Fields(padded), " "))-utf8.RuneCountInString(line) <= citationEvidenceSlack {
		t.Fatalf("padded evidence exceeds the slack by construction; fix the fixture")
	}
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 7, Title: "padded", Evidence: padded}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, citationTestContents())
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the padded finding dropped", kept, stats)
	}
	// Padded redacted evidence pads with wildcard markers instead of
	// invented text; the same bound rejects it.
	redactedPadded := `password = "[REDACTED]` + strings.Repeat(" [REDACTED]", 8)
	findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 7, Title: "padded redacted", Evidence: redactedPadded}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, citationTestContents())
	if len(kept) != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the padded redacted finding dropped", kept, stats)
	}
}

func TestVerifyFindingCitationsKeepsShortTrailingContext(t *testing.T) {
	// A quote of the line plus a short trailing comment (or trailing
	// punctuation) stays within citationEvidenceSlack and still verifies.
	contents := citationTestContents()
	cases := []struct {
		name     string
		evidence string
	}{
		{"trailing comment", `password = "hunter2secret" // flagged here`},
		{"trailing punctuation", `password = "hunter2secret".`},
	}
	for _, testCase := range cases {
		findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 7, Title: "slack", Evidence: testCase.evidence}}
		kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
		if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 7 {
			t.Fatalf("%s: kept = %#v, stats = %+v; want kept at line 7", testCase.name, kept, stats)
		}
	}
}

func TestVerifyFindingCitationsKeepsFragmentQuote(t *testing.T) {
	// A short fragment quoted from a long line verifies through the
	// unbounded source-contains-evidence direction: only the fragment's
	// own text must appear in the source.
	longLine := "for i := 0; i < len(items); i++ { process(items[i]) }"
	contents := []ReviewContentItem{{Path: "loop.go", Content: "package loop\n\nfunc run(items []int) {\n\t" + longLine + "\n}\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "loop.go", Line: 4, Title: "fragment", Evidence: "process(items[i])"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 4 {
		t.Fatalf("kept = %#v, stats = %+v; want the fragment quote kept at line 4", kept, stats)
	}
}

func TestVerifyFindingCitationsCorrectsDriftWithinWindow(t *testing.T) {
	// The evidence quotes line 5 but the model claimed line 4: the unique
	// match one line away corrects the line.
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 4, Title: "drift", Evidence: "return err"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, citationTestContents())
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding kept", kept, stats)
	}
	if kept[0].Line != 5 {
		t.Fatalf("line = %d; want corrected to 5", kept[0].Line)
	}
	if !kept[0].CitationVerified || !kept[0].Validated {
		t.Fatalf("finding = %#v; want CitationVerified and Validated set", kept[0])
	}
}

func TestVerifyFindingCitationsCorrectsUniqueFarMatch(t *testing.T) {
	// The evidence quotes line 20, more than the drift window away, but it
	// matches exactly one line in the whole file: the line is corrected.
	lines := make([]string, 30)
	for i := range lines {
		lines[i] = "filler line to keep the distance large"
	}
	lines[19] = "the one unique statement worth citing"
	contents := []ReviewContentItem{{Path: "long.go", Content: strings.Join(lines, "\n") + "\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "long.go", Line: 1, Title: "far", Evidence: "the one unique statement worth citing"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding kept", kept, stats)
	}
	if kept[0].Line != 20 {
		t.Fatalf("line = %d; want corrected to 20", kept[0].Line)
	}
}

func TestVerifyFindingCitationsHandlesExtremeClaimedLine(t *testing.T) {
	// A broken upstream line number near math.MaxInt must not send the
	// drift search outside the source: the window is clamped to the file,
	// so with fabricated evidence the finding is dropped quickly.
	contents := citationTestContents()
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: math.MaxInt, Title: "overflow", Evidence: "entirely fabricated evidence"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding dropped", kept, stats)
	}
	// With evidence that matches exactly one real line, the empty window
	// falls through to the whole-file rule and the line is corrected to
	// that line — the same treatment any far-off claimed line gets.
	findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: math.MaxInt, Title: "overflow unique", Evidence: `password = "hunter2secret"`}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 7 {
		t.Fatalf("kept = %#v, stats = %+v; want the line corrected to the unique match at 7", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsAmbiguousRepeatedLine(t *testing.T) {
	// The evidence quotes a line that repeats several times near the
	// (wrong) claimed line: no principled correction exists, so the
	// citation is ambiguous and the finding is dropped.
	lines := []string{"alpha", "beta", "same line", "same line", "same line", "same line"}
	contents := []ReviewContentItem{{Path: "rep.go", Content: strings.Join(lines, "\n") + "\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "rep.go", Line: 1, Title: "ambiguous", Evidence: "same line"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the ambiguous finding dropped", kept, stats)
	}
	// The same evidence claimed at one of the matching lines verifies
	// without drift.
	findings[0].Line = 4
	if kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents); len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the on-line finding kept", kept, stats)
	}
}

func TestVerifyFindingCitationsMultiLineEvidence(t *testing.T) {
	contents := citationTestContents()
	// Lines 4 and 5 quoted together match consecutively from line 4.
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 4, Title: "multi", Evidence: "if err != nil {\n\t\treturn err"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 4 {
		t.Fatalf("kept = %#v, stats = %+v; want the multi-line citation kept at line 4", kept, stats)
	}
	// A multi-line quote whose second line does not follow the first is
	// dropped: no consecutive pair matches.
	findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 4, Title: "multi broken", Evidence: "if err != nil {\n\tpassword = \"hunter2secret\""}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the non-consecutive quote dropped", kept, stats)
	}
}

func TestVerifyFindingCitationsPreservesInteriorBlankLine(t *testing.T) {
	// A multi-line quote that contains a blank line must match the blank
	// source line at the same position: the blank line is part of the
	// quote and keeps the lines after it aligned.
	contents := []ReviewContentItem{{Path: "gap.go", Content: "alpha\nbeta\n\ngamma\ndelta\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "gap.go", Line: 2, Title: "gap", Evidence: "beta\n\ngamma"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 2 {
		t.Fatalf("kept = %#v, stats = %+v; want the quote with the interior blank line kept at line 2", kept, stats)
	}
	// The same quote against a source without the blank line does not
	// verify: its lines would have to skip a source line.
	noGap := []ReviewContentItem{{Path: "gap.go", Content: "alpha\nbeta\ngamma\ndelta\n"}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, noGap)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the quote dropped against the source without the blank line", kept, stats)
	}
}

func TestVerifyFindingCitationsToleratesWhitespaceAndIndentation(t *testing.T) {
	contents := citationTestContents()
	// The source line carries tabs; the quote uses spaces and extra
	// internal spacing. Normalization makes both compare equal.
	findings := []ReviewFinding{{Severity: "low", File: "main.go", Line: 5, Title: "spacing", Evidence: "  return   err  "}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the whitespace-differing quote kept", kept, stats)
	}
}

func TestVerifyFindingCitationsStripsLineNumberPrefixAndMarkdown(t *testing.T) {
	contents := citationTestContents()
	cases := []struct {
		name     string
		evidence string
	}{
		{"line-number prefix", "5: return err"},
		{"per-line prefixes on a multi-line quote", "4: if err != nil {\n5: return err"},
		{"inline backticks", "`return err`"},
		{"fenced block", "```\nreturn err\n```"},
		{"fenced block with language tag", "```go\nreturn err\n```"},
		{"fenced block with language tag and blank line", "```go\n\nreturn err\n```"},
	}
	for _, testCase := range cases {
		findings := []ReviewFinding{{Severity: "low", File: "main.go", Line: 5, Title: "prefixed", Evidence: testCase.evidence}}
		kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
		if len(kept) != 1 || stats.Verified != 1 {
			t.Fatalf("%s: kept = %#v, stats = %+v; want kept", testCase.name, kept, stats)
		}
	}
}

func TestVerifyFindingCitationsRedactedWildcardWithoutLeaking(t *testing.T) {
	// The model sees the redacted line, so its evidence carries the
	// [REDACTED] marker where the source still holds the secret. The
	// wildcard match verifies the citation, and the stored evidence stays
	// the model's redacted text: no secret value is copied anywhere.
	contents := []ReviewContentItem{{Path: "secrets.go", Content: "config := load()\npassword = \"hunter2secret\"\nuse(password)\n"}}
	findings := []ReviewFinding{{Severity: "high", File: "secrets.go", Line: 2, Title: "hardcoded secret", Evidence: "password = \"[REDACTED]\""}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the redacted quote kept", kept, stats)
	}
	if kept[0].Evidence != "password = \"[REDACTED]\"" {
		t.Fatalf("evidence = %q; want the redacted text preserved (no secret leak)", kept[0].Evidence)
	}
	// A line that was masked on the worker side (multiline credential)
	// verifies through the masked variant too.
	masked := []ReviewContentItem{{Path: "secret.go", Content: "api_key = \"\"\"\nSECRET_BODY_ONE\n\"\"\"\n"}}
	findings = []ReviewFinding{{Severity: "high", File: "secret.go", Line: 2, Title: "multiline secret", Evidence: "[REDACTED]"}}
	if kept, stats, _ := verifyFindingCitations(context.Background(), findings, masked); len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the masked-line quote kept", kept, stats)
	}
	// Evidence that is nothing but a redaction marker identifies no code
	// against unmasked source and must not verify.
	plain := []ReviewContentItem{{Path: "plain.go", Content: "one\nrose\n"}}

	findings = []ReviewFinding{{Severity: "low", File: "plain.go", Line: 1, Title: "marker only", Evidence: "[REDACTED]"}}
	if kept, stats, _ := verifyFindingCitations(context.Background(), findings, plain); len(kept) != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the marker-only quote dropped", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsWhitespaceOnlyRedactedEvidence(t *testing.T) {
	// "[REDACTED] [REDACTED]" carries no literal text between its markers:
	// the spaces between them are not identifying evidence, and the marker
	// runes themselves are wildcards that must not count toward the
	// evidence strength, so this fabricated quote verifies against nothing.
	contents := citationTestContents()
	findings := []ReviewFinding{{Severity: "high", File: "main.go", Line: 4, Title: "marker padding", Evidence: "[REDACTED] [REDACTED]"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the marker-padded finding dropped", kept, stats)
	}
	// An honest redacted quote keeps real literal context around the
	// marker and still verifies.
	findings = []ReviewFinding{{Severity: "high", File: "main.go", Line: 7, Title: "redacted", Evidence: `password = "[REDACTED]"`}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 7 {
		t.Fatalf("kept = %#v, stats = %+v; want the honest redacted quote kept at line 7", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsUnknownFileAndCountsStats(t *testing.T) {
	contents := citationTestContents()
	findings := []ReviewFinding{
		{Severity: "high", File: "main.go", Line: 4, Title: "good", Evidence: "if err != nil {"},
		{Severity: "high", File: "missing.go", Line: 1, Title: "unknown file", Evidence: "package main"},
		{Severity: "high", File: "main.go", Line: 4, Title: "fabricated", Evidence: "entirely fabricated evidence"},
		{Severity: "high", File: "main.go", Line: 4, Title: "empty", Evidence: "  "},
	}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || kept[0].Title != "good" {
		t.Fatalf("kept = %#v; want only the verifiable finding", kept)
	}
	if stats.Verified != 1 || stats.Dropped != 3 {
		t.Fatalf("stats = %+v; want 1 verified, 3 dropped", stats)
	}
}

func TestVerifyFindingCitationsDoesNotLetShortLinesStealExactCitations(t *testing.T) {
	// The quote names the exact line but is claimed one line away at a
	// closing brace. The brace line contains nothing the quote needs, so
	// the reverse containment direction must reject it and the unique
	// exact match in the drift window corrects the line.
	contents := []ReviewContentItem{{Path: "demo.go", Content: "func run(result int) {\n\tif ready { use(result) }\n}\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "demo.go", Line: 3, Title: "brace claim", Evidence: "if ready { use(result) }"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding kept", kept, stats)
	}
	if kept[0].Line != 2 {
		t.Fatalf("line = %d; want drift-corrected to the exact line 2", kept[0].Line)
	}
	// A drift window that also contains incidental brace lines resolves to
	// the exact match instead of becoming ambiguous and dropping.
	crowded := []ReviewContentItem{{Path: "crowd.go", Content: "alpha\n}\nif ready { use(result) }\n}\n}\nomega\n"}}
	findings = []ReviewFinding{{Severity: "low", File: "crowd.go", Line: 2, Title: "crowded", Evidence: "if ready { use(result) }"}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, crowded)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the exact match to win over the brace lines", kept, stats)
	}
	if kept[0].Line != 3 {
		t.Fatalf("line = %d; want the exact line 3, not an ambiguous drop", kept[0].Line)
	}
}

func TestVerifyFindingCitationsKeepsAnchoredRedactedFullLine(t *testing.T) {
	// The model sees the redacted line, so its quote replaces the whole
	// value with the marker but keeps the literal assignment around it.
	// The anchored wildcard match covers the entire source line, so the
	// quote counts as a full-line quotation even though its literal runs
	// alone fall short of minEvidenceRunes.
	contents := []ReviewContentItem{{Path: "token.go", Content: "func load() {\n\ttoken = \"demo-value\"\n\tuse(token)\n}\n"}}
	findings := []ReviewFinding{{Severity: "high", File: "token.go", Line: 2, Title: "hardcoded token", Evidence: "token = [REDACTED]"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the redacted full-line quote kept", kept, stats)
	}
	if kept[0].Line != 2 {
		t.Fatalf("line = %d; want kept at line 2", kept[0].Line)
	}
	if kept[0].Evidence != "token = [REDACTED]" {
		t.Fatalf("evidence = %q; want the redacted text preserved (no secret leak)", kept[0].Evidence)
	}
}

func TestVerifyFindingCitationsKeepsUntaggedFenceWithTaglikeFirstLine(t *testing.T) {
	// An untagged fenced quote whose first body line happens to look like
	// a language tag (a bare "continue") must not lose that line to fence
	// parsing: the info string is recognized only on the opening delimiter
	// line.
	contents := []ReviewContentItem{{Path: "loop.go", Content: "func loop() {\n\tfor {\n\t\tcontinue\n\t}\n}\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "loop.go", Line: 3, Title: "loop", Evidence: "```\ncontinue\n}\n```"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the untagged fence kept", kept, stats)
	}
	if kept[0].Line != 3 {
		t.Fatalf("line = %d; want kept at line 3", kept[0].Line)
	}
}

func TestVerifyFindingCitationsKeepsNumericPrefixCodeLine(t *testing.T) {
	// A real code line can begin with the same shape as a prompt
	// line-number prefix; stripping the prefix would gut an exact quote,
	// so the prefix-preserved variant is tried first and the de-numbered
	// variant stays the fallback for quotes that copied the prompt.
	contents := []ReviewContentItem{{Path: "codes.go", Content: "var codes = map[int]any{\n\t404: nil,\n}\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "codes.go", Line: 2, Title: "codes", Evidence: "404: nil,"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the numeric-prefix quote kept", kept, stats)
	}
	if kept[0].Line != 2 {
		t.Fatalf("line = %d; want kept at line 2", kept[0].Line)
	}
}

func TestVerifyFindingCitationsEmptyInput(t *testing.T) {
	kept, stats, _ := verifyFindingCitations(context.Background(), nil, citationTestContents())
	if kept != nil || stats.Verified != 0 || stats.Dropped != 0 {
		t.Fatalf("kept = %#v, stats = %+v; want nothing to verify", kept, stats)
	}
	kept, stats, _ = verifyFindingCitations(context.Background(), []ReviewFinding{{Severity: "low", File: "a.go", Line: 1, Title: "t", Evidence: "package main"}}, nil)
	if len(kept) != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want dropped without contents", kept, stats)
	}
}

func TestPythonSplitLinesMatchesPromptNumbering(t *testing.T) {
	cases := []struct {
		content string
		want    []string
	}{
		{"", nil},
		{"a\n", []string{"a", ""}},
		{"a\nb", []string{"a", "b"}},
		{"a\r\nb", []string{"a", "b"}},
		{"a\rb", []string{"a", "b"}},
		{"a\fb", []string{"a", "b"}},
		{"a\u2028b", []string{"a", "b"}},
	}
	for _, testCase := range cases {
		got := pythonSplitLines(testCase.content)
		if len(got) != len(testCase.want) {
			t.Fatalf("pythonSplitLines(%q) = %#v; want %#v", testCase.content, got, testCase.want)
		}
		for i := range got {
			if got[i] != testCase.want[i] {
				t.Fatalf("pythonSplitLines(%q)[%d] = %q; want %q", testCase.content, i, got[i], testCase.want[i])
			}
		}
	}
}

// --- CodeRabbit follow-up: fence runs, wildcard redactability, suffix anchoring ---

func TestVerifyFindingCitationsStripsLongerBacktickFenceRuns(t *testing.T) {
	// A fence of four (or more) backticks must lose its whole opening run,
	// and it counts as a wrapper only when the closing run is at least as
	// long (CommonMark closing-fence rule). Stripping exactly three ticks
	// left orphaned backticks behind as bogus evidence lines, which broke
	// multi-line quotes in a four-backtick fence.
	contents := citationTestContents()
	cases := []struct {
		name     string
		evidence string
		wantLine int
	}{
		{"four-backtick fence multi-line quote", "````\nif err != nil {\n\t\treturn err\n````", 4},
		{"four-backtick fence single-line quote", "````go\nreturn err\n````", 5},
		{"closing run longer than opening", "````\nreturn err\n``````", 5},
	}
	for _, testCase := range cases {
		findings := []ReviewFinding{{Severity: "low", File: "main.go", Line: testCase.wantLine, Title: "fence", Evidence: testCase.evidence}}
		kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
		if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != testCase.wantLine {
			t.Fatalf("%s: kept = %#v, stats = %+v; want kept at line %d", testCase.name, kept, stats, testCase.wantLine)
		}
	}
}

func TestVerifyFindingCitationsRedactedWildcardNeedsRedactableSource(t *testing.T) {
	// A [REDACTED] marker stands only for text the redaction pipeline
	// actually masked. status=healthy reaches the model unmasked, so a
	// marker over its value is padding and the finding must drop.
	contents := []ReviewContentItem{{Path: "config.go", Content: "ready = true\nstatus=healthy\nuse(status)\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "config.go", Line: 2, Title: "status", Evidence: "status=[REDACTED]"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the unmasked-marker quote dropped", kept, stats)
	}
	// A secret-bearing assignment is masked before the model sees it, so
	// the marker stands for text the model could not quote and the quote
	// still verifies.
	contents = []ReviewContentItem{{Path: "token.go", Content: "token = \"demo-value\"\nuse(token)\n"}}
	findings = []ReviewFinding{{Severity: "high", File: "token.go", Line: 1, Title: "hardcoded token", Evidence: "token = [REDACTED]"}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the redacted token assignment kept at line 1", kept, stats)
	}
	if kept[0].Evidence != "token = [REDACTED]" {
		t.Fatalf("evidence = %q; want the redacted text preserved (no secret leak)", kept[0].Evidence)
	}
}

func TestVerifyFindingCitationsMatchesFinalLiteralAsLineSuffix(t *testing.T) {
	// token="a;b"; is presented to the model as token=[REDACTED]; — the
	// masked value contains the semicolon. The final literal must anchor
	// to the end of the source line, so the semicolon inside the value
	// cannot be mistaken for the line-ending one and drop the quote.
	contents := []ReviewContentItem{{Path: "tok.go", Content: "token=\"a;b\";\nuse(token)\n"}}
	findings := []ReviewFinding{{Severity: "high", File: "tok.go", Line: 1, Title: "token", Evidence: "token=[REDACTED];"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the redacted quote with the semicolon kept at line 1", kept, stats)
	}
	// The same quote against a line whose final literal is not the line
	// suffix must not count as covering the line: its literals are too
	// short to carry the citation alone, so the finding drops instead of
	// falsely anchoring on the semicolon inside the value.
	contents = []ReviewContentItem{{Path: "tok.go", Content: "token=\"a;b\"; fin\n"}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the non-suffix final literal not to anchor", kept, stats)
	}
}

func TestVerifyFindingCitationsChecksBothFormsAtClaimedLineBeforeDrift(t *testing.T) {
	// Line 1 is break and line 2 is a comment carrying the prompt prefix.
	// Evidence "1: break" quotes line 1 with its prompt number: the
	// de-numbered form must verify at the claimed line 1 instead of the
	// preserved form drift-correcting to the comment on line 2.
	contents := []ReviewContentItem{{Path: "loop.go", Content: "break\n// 1: break\ncontinue\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "loop.go", Line: 1, Title: "loop", Evidence: "1: break"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the de-numbered quote kept at the claimed line 1", kept, stats)
	}
	// With a longer quote the preserved form is strong enough to match the
	// comment line on its own, so only the claimed-line-first ordering
	// keeps this at line 1 (the old variant-by-variant order drifted to 2).
	contents = []ReviewContentItem{{Path: "loop.go", Content: "break;\n// 1: break;\ncontinue\n"}}
	findings = []ReviewFinding{{Severity: "low", File: "loop.go", Line: 1, Title: "loop", Evidence: "1: break;"}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the de-numbered quote kept at the claimed line 1, not drift-corrected to the comment", kept, stats)
	}
}

func TestVerifyFindingCitationsPrefersUniqueExactQuoteOverReverseContainment(t *testing.T) {
	// The finding claims line 1 but quotes line 2 verbatim. Line 1 merely
	// appears inside the longer quote (reverse containment), so the
	// unique exact match outranks it and the finding lands on line 2.
	contents := []ReviewContentItem{{Path: "flow.go", Content: "return err\nif ready { return err }\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "flow.go", Line: 1, Title: "misplaced", Evidence: "if ready { return err }"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding kept", kept, stats)
	}
	if kept[0].Line != 2 {
		t.Fatalf("line = %d; want the unique exact quote on line 2, not the claimed line 1", kept[0].Line)
	}
}

func TestVerifyFindingCitationsKeepsReverseContainmentWithoutExactMatch(t *testing.T) {
	// A genuine reverse-containment quote — the claimed line plus a short
	// trailing comment — with no exact-quality match anywhere else still
	// verifies at the claimed line: reverse containment is the fallback,
	// not a competitor of an exact match that does not exist.
	contents := []ReviewContentItem{{Path: "flow.go", Content: "return err\nif ready { return err }\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "flow.go", Line: 1, Title: "early exit", Evidence: "return err // early exit"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the trailing-context quote kept at the claimed line 1", kept, stats)
	}
}

// --- Wiring: single-pass open review reports drops honestly ---

func TestOpenReviewSinglePassCitationVerificationEndToEnd(t *testing.T) {
	diff := "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -0,0 +1,3 @@\n" +
		"+package main\n+const secret = \"x\"\n+func main() {}\n"

	var mu sync.Mutex
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Errorf("decode ai request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		// One finding whose evidence quotes the dispatched content, and
		// one fabricated finding that cites code that does not exist.
		findings := []map[string]any{
			{"severity": "high", "file": "main.go", "line": 2, "title": "hardcoded secret", "evidence": "const secret = \"x\""},
			{"severity": "low", "file": "main.go", "line": 1, "title": "fabricated", "evidence": "entirely fabricated evidence"},
		}
		response, _ := json.Marshal(map[string]any{"job_id": job.JobID, "status": "completed", "model_status": "reviewed", "findings": findings})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newChunkTestHandler(t, o)
	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go worker.run(ctx)

	response := postOpenReview(t, handler, diff, true)
	if response.Status != StateCompleted {
		t.Fatalf("status = %s; want completed (warnings=%#v)", response.Status, response.Warnings)
	}
	// Only the finding whose citation verified is stored; Validated now
	// means citation-validated.
	if len(response.Findings) != 1 || response.Findings[0].Title != "hardcoded secret" {
		t.Fatalf("findings = %#v; want only the verifiable finding", response.Findings)
	}
	if !response.Findings[0].CitationVerified || !response.Findings[0].Validated {
		t.Fatalf("finding = %#v; want citation-verified and validated", response.Findings[0])
	}
	// The single-pass coverage shape gains the citation counts (without
	// growing stored coverage: the counts ride in the job metadata).
	if response.Coverage == nil || response.Coverage.CitationsVerified == nil || *response.Coverage.CitationsVerified != 1 || response.Coverage.CitationsDropped == nil || *response.Coverage.CitationsDropped != 1 {
		t.Fatalf("coverage = %#v; want citations verified 1, dropped 1", response.Coverage)
	}
	// The drop is reported honestly, exactly once.
	dropWarning := citationDropWarning(1)
	count := 0
	for _, warning := range response.Warnings {
		if warning == dropWarning {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("warnings = %#v; want the citation-drop warning exactly once", response.Warnings)
	}

	polled := getOpenReviewStatus(t, handler, response.JobID)
	if polled.Coverage == nil || polled.Coverage.CitationsVerified == nil || *polled.Coverage.CitationsVerified != 1 || polled.Coverage.CitationsDropped == nil || *polled.Coverage.CitationsDropped != 1 {
		t.Fatalf("polled coverage = %#v; want the same citation counts", polled.Coverage)
	}
}

// --- Wiring: chunked aggregation preserves verification ---

func TestChunkedCitationVerificationSurvivesAggregation(t *testing.T) {
	// Ninety unique 9900-rune lines split into multi-line segments across
	// several chunks (891k runes, so the plan needs several chunks even at
	// the raised 400k-rune chunk budget). Each segment's fake model reports
	// one finding whose evidence quotes the segment's sixth line but
	// claims line 1 (drift the verifier corrects before aggregation), and
	// one fabricated finding. The sixth line sits past the maximum leading
	// overlap the chunker carries for this geometry (overlap is capped at
	// limit/5 runes, at most four 9900-rune lines), so the corrected line
	// stays inside the reporting segment's primary range and survives
	// aggregation's chunk attribution. The expectations below are derived
	// from the plan, so the test survives chunker packing changes.
	lines := make([]string, 90)
	for i := range lines {
		lines[i] = "LINE-" + fmt.Sprintf("%03d", i+1) + " " + strings.Repeat("x", 9891)
	}
	contents := []ReviewContentItem{{Path: "big.go", Content: strings.Join(lines, "\n") + "\n"}}
	plan := planJobChunks(contents)
	if len(plan) < 2 {
		t.Fatalf("fixture plans %d chunks; the test needs several", len(plan))
	}
	items := 0
	quovable := 0
	for _, chunk := range plan {
		items += len(chunk.Contents)
		for _, item := range chunk.Contents {
			if excerptLineText(item.Content, 6) != "" {
				quovable++
			}
		}
	}
	if quovable == 0 {
		t.Fatal("no segment has a sixth line; the fixture premise broke")
	}

	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sub ReviewJob
		data, _ := readLimitedBody(r)
		if err := json.Unmarshal(data, &sub); err != nil {
			t.Errorf("decode ai request: %v", err)
		}
		findings := []map[string]any{}
		for _, item := range sub.Contents {
			// The quote is the segment's sixth line trimmed to the
			// short-quote rune bound: evidence beyond maxEvidenceRunes
			// is unverifiable under the citation contract, so the
			// model quotes an exact fragment instead. The trimmed
			// prefix still identifies the line uniquely — each line
			// begins with its own LINE-NNN tag — and the fragment
			// direction of the matcher verifies it the same way the
			// full line used to.
			quote := []rune(excerptLineText(item.Content, 6))
			if len(quote) > maxEvidenceRunes {
				quote = quote[:maxEvidenceRunes]
			}
			findings = append(findings,
				map[string]any{"severity": "low", "file": item.Path, "line": 1, "title": "drifted", "evidence": string(quote)},
				map[string]any{"severity": "low", "file": item.Path, "line": 1, "title": "fabricated", "evidence": "entirely fabricated evidence"})
		}
		response, _ := json.Marshal(map[string]any{"job_id": sub.JobID, "status": "completed", "model_status": "reviewed", "findings": findings})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	worker := newWorkerTestWorker(NewOrchestrator(RetryPolicy{MaxAttempts: 1}), ai.URL+"/v1/analyze")
	job := testJob()
	job.Contents = contents
	outcome, err := worker.analyze(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	// Every segment with a quotable sixth line has its drifted citation
	// corrected to that line and survives aggregation with
	// CitationVerified set; its fabricated citation is dropped. A shorter
	// trailing segment has no sixth line, so both of its findings are
	// dropped.
	if len(outcome.findings) != quovable {
		t.Fatalf("findings = %#v; want one corrected finding per quovable segment (%d)", outcome.findings, quovable)
	}
	expected := map[int]bool{}
	for _, chunk := range plan {
		for _, span := range chunk.Spans {
			if span.ContentStartLine+5 <= len(lines) {
				expected[span.ContentStartLine+5] = true
			}
		}
	}
	seen := map[int]bool{}
	for _, finding := range outcome.findings {
		if !finding.CitationVerified || !finding.Validated {
			t.Fatalf("finding = %#v; want citation-verified and validated after aggregation", finding)
		}
		if finding.File != "big.go" {
			t.Fatalf("finding file = %q; want the original path", finding.File)
		}
		if !expected[finding.Line] {
			t.Fatalf("finding line = %d; want one of the corrected lines %v", finding.Line, expected)
		}
		seen[finding.Line] = true
	}
	if len(seen) != quovable {
		t.Fatalf("distinct corrected lines = %v; want %v", seen, expected)
	}
	if outcome.citations.Verified != quovable || outcome.citations.Dropped != 2*items-quovable {
		t.Fatalf("citations = %+v; want %d verified, %d dropped", outcome.citations, quovable, 2*items-quovable)
	}
}

// --- Wiring: citation counts survive lifecycle eviction via the recording ---

func TestOpenReviewCitationCountsSurviveLifecycleEvictionViaRecording(t *testing.T) {
	// A completed open job with one dropped citation. The terminal
	// recording persists the counts from the job metadata; once the
	// lifecycle job expires (fresh orchestrator, recordings on disk), the
	// recording-backed status still reports citations_dropped=1 in the
	// coverage and the drop warning exactly once.
	diff := "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -0,0 +1,3 @@\n" +
		"+package main\n+const secret = \"x\"\n+func main() {}\n"

	var mu sync.Mutex
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Errorf("decode ai request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		findings := []map[string]any{
			{"severity": "high", "file": "main.go", "line": 2, "title": "hardcoded secret", "evidence": "const secret = \"x\""},
			{"severity": "low", "file": "main.go", "line": 1, "title": "fabricated", "evidence": "entirely fabricated evidence"},
		}
		response, _ := json.Marshal(map[string]any{"job_id": job.JobID, "status": "completed", "model_status": "reviewed", "findings": findings})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	recordings := recordingsTempDir(t)
	t.Setenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR", recordings)
	orchestrator := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	service := newOpenReviewService(orchestrator)
	worker := newWorkerTestWorker(orchestrator, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go worker.run(ctx)

	response := postOpenReview(t, service.submitHandler(), diff, true)
	if response.Status != StateCompleted {
		t.Fatalf("status = %s; want completed (warnings=%#v)", response.Status, response.Warnings)
	}
	if response.Coverage == nil || response.Coverage.CitationsVerified == nil || *response.Coverage.CitationsVerified != 1 || response.Coverage.CitationsDropped == nil || *response.Coverage.CitationsDropped != 1 {
		t.Fatalf("live coverage = %#v; want citations verified 1, dropped 1 (fixture premise)", response.Coverage)
	}

	// The terminal write is asynchronous; wait for the counts to land in
	// the recording, still without growing single-pass stored coverage.
	var record openReviewRecording
	deadline := time.Now().Add(10 * time.Second)
	for {
		record = readTestRecording(t, recordings, response.JobID)
		if record.CitationsRun && record.CitationsVerified == 1 && record.CitationsDropped == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recording never persisted the citation counts: run=%v verified=%d dropped=%d warnings=%#v", record.CitationsRun, record.CitationsVerified, record.CitationsDropped, record.Warnings)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if record.Coverage != nil || record.Chunked {
		t.Fatalf("single-pass recording grew stored coverage: coverage=%#v chunked=%v", record.Coverage, record.Chunked)
	}

	// The lifecycle job expired; only the recording remains. The
	// recording-backed status reports the counts and the drop warning.
	evicted := newOpenReviewService(NewOrchestrator(RetryPolicy{MaxAttempts: 1}))
	polled := statusOpenResponse(t, evicted, response.JobID)
	if polled.Status != StateCompleted {
		t.Fatalf("polled status = %s; want completed from the recording", polled.Status)
	}
	if polled.Coverage == nil || polled.Coverage.CitationsVerified == nil || *polled.Coverage.CitationsVerified != 1 || polled.Coverage.CitationsDropped == nil || *polled.Coverage.CitationsDropped != 1 {
		t.Fatalf("polled coverage = %#v; want the persisted citation counts after eviction", polled.Coverage)
	}
	warning := citationDropWarning(1)
	if count := warningCount(polled.Warnings, warning); count != 1 {
		t.Fatalf("polled warnings = %#v; want the citation-drop warning exactly once, got %d", polled.Warnings, count)
	}
}

// --- Wiring: zero counts survive serialization; authenticated clients see drops ---

func TestOpenReviewZeroCitationCountsSurviveNoFindingsCompletion(t *testing.T) {
	// A completed review that ran verification with no findings at all
	// still ran it: both counts are zero, and the response must serialize
	// them so the dashboard can tell checked-empty from not-run. Before
	// the counts became pointers, omitempty dropped both zeros and the
	// citation summary disappeared.
	diff := "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -0,0 +1,3 @@\n" +
		"+package main\n+const ok = \"fine\"\n+func main() {}\n"

	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Errorf("decode ai request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		response, _ := json.Marshal(map[string]any{"job_id": job.JobID, "status": "completed", "model_status": "reviewed", "findings": []map[string]any{}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newChunkTestHandler(t, o)
	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go worker.run(ctx)

	response := postOpenReview(t, handler, diff, true)
	if response.Status != StateCompleted {
		t.Fatalf("status = %s; want completed (warnings=%#v)", response.Status, response.Warnings)
	}
	if len(response.Findings) != 0 {
		t.Fatalf("findings = %#v; want none", response.Findings)
	}
	if response.Coverage == nil || response.Coverage.CitationsVerified == nil || *response.Coverage.CitationsVerified != 0 ||
		response.Coverage.CitationsDropped == nil || *response.Coverage.CitationsDropped != 0 {
		t.Fatalf("coverage = %#v; want zero citation counts present after the checked-empty review", response.Coverage)
	}
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"citations_verified":0`) || !strings.Contains(string(data), `"citations_dropped":0`) {
		t.Fatalf("serialized response lost the zero counts: %s", data)
	}

	// A queued job has not run verification: both count fields stay
	// absent from the serialized response. The diff differs so the
	// admission does not dedupe onto the completed job above.
	queuedDiff := "diff --git a/util.go b/util.go\n--- a/util.go\n+++ b/util.go\n@@ -0,0 +1,3 @@\n" +
		"+package util\n+const fine = \"ok\"\n+func helper() {}\n"
	queued := postOpenReview(t, handler, queuedDiff, false)
	if queued.Status != StateQueued {
		t.Fatalf("status = %s; want queued", queued.Status)
	}
	data, err = json.Marshal(queued)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "citations_verified") || strings.Contains(string(data), "citations_dropped") {
		t.Fatalf("queued response claimed citation counts: %s", data)
	}

	// The worker is still draining the queued job when the test body ends,
	// and the recorder persists terminal outcomes from the orchestrator's
	// finish listener after a review finishes — two writes for these
	// PR-less jobs: the terminal outcome, then the comparator-fetch
	// finalization. Both target the recording directory, which is this
	// test's TempDir, so returning before they land lets the TempDir
	// cleanup race the recorder's atomic rewrite (the CI "directory not
	// empty" flake). Wait for both writes of both jobs, the same
	// deterministic recording wait the eviction test uses.
	recordings := os.Getenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR")
	for _, jobID := range []string{response.JobID, queued.JobID} {
		deadline := time.Now().Add(10 * time.Second)
		for {
			record := readTestRecording(t, recordings, jobID)
			if record.Status == StateCompleted && comparatorCollectionFinished(record.ComparatorFetch) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("recording for %s never reached its final write: status=%s comparator_fetch=%s", jobID, record.Status, record.ComparatorFetch.Status)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestReviewStatusReportsCitationCountsToAuthenticatedClients(t *testing.T) {
	// The authenticated GET /v1/reviews/{job_id} response must carry the
	// citation counts (and the drop warning when anything was dropped),
	// so an all-dropped review cannot look like an empty one. A queued
	// job never claims counts.
	authorizer, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "cite-secret", Principal: Principal{ID: "svc", TenantID: "tenant-a", Repository: "org/repo", Role: RoleService}},
	}, 4)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	withDrops := true
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Errorf("decode ai request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		fabricated := withDrops
		mu.Unlock()
		findings := []map[string]any{
			{"severity": "high", "file": "main.go", "line": 2, "title": "hardcoded secret", "evidence": "const secret = \"x\""},
		}
		if fabricated {
			findings = append(findings, map[string]any{"severity": "low", "file": "main.go", "line": 1, "title": "fabricated", "evidence": "entirely fabricated evidence"})
		} else {
			findings = findings[:0]
		}
		response, _ := json.Marshal(map[string]any{"job_id": job.JobID, "status": "completed", "model_status": "reviewed", "findings": findings})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer ai.Close()

	o := NewOrchestrator(RetryPolicy{MaxAttempts: 1})
	handler := newHandlerWithOrchestrator(o, authorizer)
	worker := newWorkerTestWorker(o, ai.URL+"/v1/analyze")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go worker.run(ctx)

	submit := func(jobID string) {
		t.Helper()
		body := `{"job_id":"` + jobID + `","repository":"org/repo","commit_sha":"abcdef1","mode":"review","contents":[{"path":"main.go","content":"package main\nconst secret = \"x\"\nfunc main() {}\n"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer cite-secret")
		req.Header.Set("X-Veriforge-Tenant", "tenant-a")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("submit %s = %d: %s", jobID, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "citations_verified") {
			t.Fatalf("queued submit response claimed citation counts: %s", rec.Body)
		}
	}
	status := func(jobID string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/reviews/"+jobID, nil)
		req.Header.Set("Authorization", "Bearer cite-secret")
		req.Header.Set("X-Veriforge-Tenant", "tenant-a")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %s = %d: %s", jobID, rec.Code, rec.Body)
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	waitCompleted := func(jobID string) map[string]any {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			payload := status(jobID)
			if payload["status"] == string(StateCompleted) {
				return payload
			}
			if time.Now().After(deadline) {
				t.Fatalf("job %s never completed: %#v", jobID, payload)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	// A review with one verified and one dropped citation reports both
	// counts and the drop warning on the authenticated response.
	submit("job-cite-drop")
	payload := waitCompleted("job-cite-drop")
	if payload["citations_verified"] != float64(1) || payload["citations_dropped"] != float64(1) {
		t.Fatalf("payload counts = %#v; want verified 1, dropped 1", payload)
	}
	warnings, _ := payload["warnings"].([]any)
	if warningCount(stringWarnings(warnings), citationDropWarning(1)) != 1 {
		t.Fatalf("payload warnings = %#v; want the citation-drop warning exactly once", payload["warnings"])
	}

	// A completed review with no findings reports zero counts and no
	// warning.
	mu.Lock()
	withDrops = false
	mu.Unlock()
	submit("job-cite-zero")
	payload = waitCompleted("job-cite-zero")
	if payload["citations_verified"] != float64(0) || payload["citations_dropped"] != float64(0) {
		t.Fatalf("payload counts = %#v; want verified 0, dropped 0 present after the checked-empty review", payload)
	}
	if _, present := payload["warnings"]; present {
		t.Fatalf("payload warnings = %#v; want none for a zero-drop review", payload["warnings"])
	}
}

// stringWarnings narrows a decoded warnings array to plain strings.
func stringWarnings(warnings []any) []string {
	out := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		if text, ok := warning.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// quoteLimitedContents builds one content item of distinct, quotable code
// lines so a multi-line quote of the first n lines is an exact match at the
// claimed line 1 when it is within the short-quote bounds.
func quoteLimitedContents(n int) []ReviewContentItem {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d carries enough text to be real evidence", i+1)
	}
	return []ReviewContentItem{{Path: "big.go", Content: strings.Join(lines, "\n") + "\n"}}
}

// quoteLimitedLines quotes the first n lines of quoteLimitedContents.
func quoteLimitedLines(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d carries enough text to be real evidence", i+1)
	}
	return strings.Join(lines, "\n")
}

func TestVerifyFindingCitationsDropsEvidenceBeyondQuoteLineLimit(t *testing.T) {
	// 21 exact consecutive lines would match at the claimed line 1 if the
	// cap did not stop it; the prompt contracts for a short quote, so
	// evidence beyond maxEvidenceLines is unverifiable and dropped before
	// any source line is scanned.
	contents := quoteLimitedContents(maxEvidenceLines + 10)
	findings := []ReviewFinding{{Severity: "high", File: "big.go", Line: 1, Title: "oversized", Evidence: quoteLimitedLines(maxEvidenceLines + 1)}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the oversized quote dropped and counted", kept, stats)
	}
}

func TestVerifyFindingCitationsKeepsQuoteAtTheLineLimit(t *testing.T) {
	// The bound is inclusive: a quote of exactly maxEvidenceLines lines is
	// a short quote and still verifies at the claimed line.
	contents := quoteLimitedContents(maxEvidenceLines + 10)
	findings := []ReviewFinding{{Severity: "high", File: "big.go", Line: 1, Title: "at the limit", Evidence: quoteLimitedLines(maxEvidenceLines)}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || stats.Dropped != 0 || kept[0].Line != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the %d-line quote kept at line 1", kept, stats, maxEvidenceLines)
	}
}

func TestVerifyFindingCitationsDropsEvidenceBeyondQuoteRuneLimit(t *testing.T) {
	// A verbatim quote of one source line of maxEvidenceRunes+1 runes
	// would verify as an exact full-line citation; the rune budget drops
	// it before the match. A quote of exactly maxEvidenceRunes stays
	// within the short-quote contract and verifies.
	long := strings.Repeat("x", maxEvidenceRunes)
	contents := []ReviewContentItem{{Path: "long.go", Content: long + "\n" + long + "y\n"}}
	findings := []ReviewFinding{
		{Severity: "low", File: "long.go", Line: 1, Title: "at the limit", Evidence: long},
		{Severity: "low", File: "long.go", Line: 2, Title: "oversized", Evidence: long + "y"},
	}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the rune-limit quote kept and the oversized one dropped", kept, stats)
	}
}

func TestVerifyFindingCitationsStopsOnCanceledContext(t *testing.T) {
	// A pre-cancelled context must stop verification before the first
	// finding: the context error takes the path a canceled analyze call
	// takes, and no partial findings or counts come back from the aborted
	// pass, so a cancelled job can never complete with half-verified
	// findings.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	findings := []ReviewFinding{
		{Severity: "high", File: "main.go", Line: 4, Title: "first", Evidence: "if err != nil {"},
		{Severity: "low", File: "util.go", Line: 4, Title: "second", Evidence: "return 42"},
	}
	kept, stats, err := verifyFindingCitations(ctx, findings, citationTestContents())
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want the context error from the aborted pass", err)
	}
	if len(kept) != 0 || stats != (citationStats{}) {
		t.Fatalf("kept = %#v, stats = %+v; want nothing from an aborted pass", kept, stats)
	}
	// The same findings verify with a live context: cancellation changes
	// only whether the pass runs, not the verification rules.
	kept, stats, err = verifyFindingCitations(context.Background(), findings, citationTestContents())
	if err != nil {
		t.Fatalf("err = %v; want no error with a live context", err)
	}
	if len(kept) != 2 || stats.Verified != 2 || stats.Dropped != 0 {
		t.Fatalf("kept = %#v, stats = %+v; want both findings verified", kept, stats)
	}
}

func TestCitationDriftScanStopsOnCanceledContext(t *testing.T) {
	// The drift scan checks the context on every candidate line, so a
	// cancelled job stops comparing instead of walking a whole file of
	// identical lines.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	source := citationSource{}
	for i := 0; i < 30; i++ {
		source.lines = append(source.lines, "identical line with enough text")
	}
	matches := citationMatchesBetween(ctx, source, []string{"identical line with enough text"}, 1, len(source.lines))
	if len(matches) != 0 {
		t.Fatalf("matches = %v; want the canceled scan to stop before the first candidate", matches)
	}
	live := citationMatchesBetween(context.Background(), source, []string{"identical line with enough text"}, 1, len(source.lines))
	if len(live) != len(source.lines) {
		t.Fatalf("live matches = %d; want one per identical line", len(live))
	}
}

func TestVerifyFindingCitationsVerifiesWrappedCredentialAssignmentQuote(t *testing.T) {
	// The assignment's value starts on the line after its key: the AI
	// service's redactor matches the separator's trailing whitespace across
	// the line break, so the model sees the value's own line masked as
	// "[REDACTED]; // hardcoded credential" even though that source line
	// carries no secret-bearing context of its own. The assignment opener
	// on the previous line makes the value's line redactable, so an honest
	// quote of what the model saw still verifies.
	contents := []ReviewContentItem{{Path: "creds.js", Content: "const password =\n    \"example-value\"; // hardcoded credential\nuse(password)\n"}}
	findings := []ReviewFinding{{Severity: "high", File: "creds.js", Line: 2, Title: "hardcoded credential", Evidence: "[REDACTED]; // hardcoded credential"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 2 {
		t.Fatalf("kept = %#v, stats = %+v; want the wrapped-assignment quote kept at line 2", kept, stats)
	}
	if kept[0].Evidence != "[REDACTED]; // hardcoded credential" {
		t.Fatalf("evidence = %q; want the redacted text preserved (no secret leak)", kept[0].Evidence)
	}
	// The redactor's whitespace run spans blank lines too, so the value
	// masked after a blank-line gap verifies the same way.
	contents = []ReviewContentItem{{Path: "creds.js", Content: "const password =\n\n    \"example-value\"; // marked\nuse(password)\n"}}
	findings = []ReviewFinding{{Severity: "high", File: "creds.js", Line: 3, Title: "hardcoded credential", Evidence: "[REDACTED]; // marked"}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 3 {
		t.Fatalf("kept = %#v, stats = %+v; want the gap-wrapped quote kept at line 3", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsFabricatedMarkerOnWrappedPlainValue(t *testing.T) {
	// A wrapped value whose key is not secret-bearing is never masked, so
	// a [REDACTED] marker over its line is padding the model invented: the
	// opener signal only fires for the redactor's sensitive key list.
	contents := []ReviewContentItem{{Path: "copy.js", Content: "const title =\n    \"hello world\"; // wrapped\nuse(title)\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "copy.js", Line: 2, Title: "wrapped", Evidence: "[REDACTED]; // wrapped"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the fabricated wrapped-marker quote dropped", kept, stats)
	}
}

func TestVerifyFindingCitationsPrefersVerbatimEntryOverDeNumberedFragment(t *testing.T) {
	// Two adjacent entries share a value. The model quotes line 3 verbatim
	// (403: "Access denied",) but claims line 2: stripping the leading
	// numeric key leaves "Access denied", — a fragment that line 2 also
	// contains, so the de-numbered variant must not pin the finding to the
	// claimed entry ahead of the unique verbatim quote on the adjacent
	// line.
	contents := []ReviewContentItem{{Path: "codes.go", Content: "var codes = map[int]string{\n\t401: \"Access denied\",\n\t403: \"Access denied\",\n}\n"}}
	findings := []ReviewFinding{{Severity: "low", File: "codes.go", Line: 2, Title: "codes", Evidence: "403: \"Access denied\","}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the finding kept", kept, stats)
	}
	if kept[0].Line != 3 {
		t.Fatalf("line = %d; want corrected to the verbatim entry on line 3, not the claimed line 2", kept[0].Line)
	}
	// A genuine prompt-numbered quote still verifies at its claimed line.
	findings = []ReviewFinding{{Severity: "low", File: "codes.go", Line: 3, Title: "codes", Evidence: "3: 403: \"Access denied\","}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 3 {
		t.Fatalf("kept = %#v, stats = %+v; want the prompt-numbered quote kept at line 3", kept, stats)
	}
}

func TestVerifyFindingCitationsDropsPunctuationOnlyRedactedQuote(t *testing.T) {
	// "[REDACTED];" covers a redactable line ending in a semicolon, but
	// its only literal segment is the semicolon: no identifying content,
	// so the quote fits every similar credential assignment and must not
	// verify as a citation of this one.
	contents := []ReviewContentItem{{Path: "auth.go", Content: "func run() {\n\tpassword = \"example-value\";\n\tuse(password)\n}\n"}}
	findings := []ReviewFinding{{Severity: "high", File: "auth.go", Line: 2, Title: "hardcoded password", Evidence: "[REDACTED];"}}
	kept, stats, _ := verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 0 || stats.Verified != 0 || stats.Dropped != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the punctuation-only redacted quote dropped", kept, stats)
	}
	// A redacted quote that keeps identifying literal content around the
	// marker still verifies, even when its literals alone fall short of
	// the strength minimum (the anchored wildcard covers the whole line).
	contents = []ReviewContentItem{{Path: "tok.go", Content: "token=\"demo-value\";\nuse(token)\n"}}
	findings = []ReviewFinding{{Severity: "high", File: "tok.go", Line: 1, Title: "hardcoded token", Evidence: "token=[REDACTED];"}}
	kept, stats, _ = verifyFindingCitations(context.Background(), findings, contents)
	if len(kept) != 1 || stats.Verified != 1 || kept[0].Line != 1 {
		t.Fatalf("kept = %#v, stats = %+v; want the identifying redacted quote kept at line 1", kept, stats)
	}
}
