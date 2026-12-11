package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// syntheticEntry is a tiny placeholder fixture created by the test itself.
// The bug bank never stores real dataset entries in the repository, so tests
// use one-line dummies only.
func syntheticEntry(id string) Entry {
	return Entry{
		Version:       EntryVersion,
		ID:            id,
		Purpose:       PurposeTag,
		Origin:        "test",
		Kind:          KindFalseNegative,
		Repository:    "org/repo",
		CommitSHA:     "abcdef1234567",
		Language:      "Go",
		DefectPattern: "unchecked-error",
		Status:        StatusCandidate,
		DiffHunk:      "@@ -1,1 +1,1 @@\n- dummy",
		FileContext:   FileContext{Path: "tool/main.go", Excerpt: "func dummy() { _ = os.Chdir(\"x\") }"},
		VeriforgeReport: VeriforgeReport{
			Reference: "job-1",
			Findings:  []Finding{},
		},
		ComparatorFinding: ComparatorFinding{Author: "some-bot[bot]", File: "tool/main.go", Line: 3, Text: "dummy finding"},
		CreatedAt:         time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	}
}

func TestStorePutGetUpdateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	entry := syntheticEntry("vb-abc123")
	if err := store.Put(entry); err != nil {
		t.Fatal(err)
	}
	if !store.Exists("vb-abc123") {
		t.Fatal("entry file missing after put")
	}
	loaded, err := store.Get("vb-abc123")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID != entry.ID || loaded.Language != "Go" || loaded.ComparatorFinding.Line != 3 {
		t.Fatalf("loaded entry = %#v", loaded)
	}
	if err := store.Put(entry); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate put = %v; want already-exists error", err)
	}
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	loaded.Status = StatusConfirmed
	loaded.ConfirmedAt = &now
	loaded.ConfirmedBy = "fix-commit"
	if err := store.Update(loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.Get("vb-abc123")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Status != StatusConfirmed || reloaded.ConfirmedBy != "fix-commit" {
		t.Fatalf("updated entry = %#v", reloaded)
	}
}

func TestStoreListSkipsNonEntriesAndInvalidFiles(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("dataset readme"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(syntheticEntry("vb-aaa111")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vb-bbb222.json"), []byte(`{"id": "vb-bbb222"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 1 || result.Entries[0].ID != "vb-aaa111" {
		t.Fatalf("entries = %#v", result.Entries)
	}
	if result.InvalidFiles != 1 || len(result.Errors) != 1 {
		t.Fatalf("invalid files = %d, errors = %#v", result.InvalidFiles, result.Errors)
	}
}

func TestEntryValidationRejectsBrokenEntries(t *testing.T) {
	cases := map[string]func(*Entry){
		"wrong version":     func(e *Entry) { e.Version = 2 },
		"missing purpose":   func(e *Entry) { e.Purpose = "" },
		"missing origin":    func(e *Entry) { e.Origin = "" },
		"unknown kind":      func(e *Entry) { e.Kind = "mystery" },
		"short commit":      func(e *Entry) { e.CommitSHA = "abc" },
		"unknown language":  func(e *Entry) { e.Language = "Perl" },
		"unknown pattern":   func(e *Entry) { e.DefectPattern = "weird" },
		"unknown status":    func(e *Entry) { e.Status = "done" },
		"unconfirmed stamp": func(e *Entry) { e.Status = StatusConfirmed },
		"no report ref":     func(e *Entry) { e.VeriforgeReport.Reference = "" },
		"no finding text":   func(e *Entry) { e.ComparatorFinding.Text = "" },
		"no created_at":     func(e *Entry) { e.CreatedAt = time.Time{} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			entry := syntheticEntry("vb-ccc333")
			mutate(&entry)
			if err := entry.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}
	if err := syntheticEntry("vb-ddd444").Validate(); err != nil {
		t.Fatalf("synthetic entry should validate: %v", err)
	}
}

func TestLanguageFromPath(t *testing.T) {
	cases := map[string]string{
		"a/b/main.go":    "Go",
		"x/lib.rs":       "Rust",
		"src/app.ts":     "TypeScript",
		"src/app.tsx":    "TypeScript",
		"tool/run.py":    "Python",
		"gnoworld/x.gno": "Gno",
	}
	for path, want := range cases {
		if got, ok := LanguageFromPath(path); !ok || got != want {
			t.Fatalf("LanguageFromPath(%q) = %q, %v; want %q", path, got, ok, want)
		}
	}
	if _, ok := LanguageFromPath("README.md"); ok {
		t.Fatal("markdown files are not a dataset language")
	}
}

func TestInferDefectPattern(t *testing.T) {
	cases := map[string]string{
		"Reject ../ paths that escape the output directory":         "path-traversal",
		"UTF-8 BOM corrupts the first header":                       "bom-handling",
		"ASCII-only regex drops non-ASCII letters like café":        "non-ascii-regex",
		"javascript: URLs are accepted, use an allowlist":           "scheme-bypass",
		"the file open error is unchecked, exit code stays 0":       "unchecked-error",
		"the final word of the last line is never counted":          "off-by-one",
		"cell values are inserted into HTML without escaping (XSS)": "unescaped-output",
		"run() crashes on empty input because the match is null":    "empty-input-crash",
		"unclosed quotes make the CSV parser swallow rows":          "csv-parse",
		"emphasis inside a code span closes too early":              "markdown-parse",
		"consider limiting the retry budget":                        "other",
	}
	for text, want := range cases {
		if got := InferDefectPattern(text); got != want {
			t.Fatalf("InferDefectPattern(%q) = %q; want %q", text, got, want)
		}
	}
}

func TestEntryIDIsStableAndDeterministic(t *testing.T) {
	first := EntryID("org/repo", "abcdef123", "main.go", 42, 99, "bot[bot]")
	second := EntryID("org/repo", "abcdef123", "main.go", 42, 99, "bot[bot]")
	other := EntryID("org/repo", "abcdef123", "main.go", 43, 99, "bot[bot]")
	if first != second {
		t.Fatal("same inputs must derive the same id")
	}
	if first == other {
		t.Fatal("different inputs must derive different ids")
	}
	if !strings.HasPrefix(first, "vb-") {
		t.Fatalf("id = %q; want vb- prefix", first)
	}
}

func TestStoreCountAbsentDirectoryIsZero(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "absent-dataset"))
	if err != nil {
		t.Fatal(err)
	}
	count, err := store.Count()
	if err != nil {
		t.Fatalf("count on absent directory = %v; want no error (the directory is created lazily on the first write)", err)
	}
	if count != 0 {
		t.Fatalf("count on absent directory = %d; want 0", count)
	}
}

func TestExcerptStartLineRecoversHunkStartForSeedEntries(t *testing.T) {
	entry := Entry{
		DiffHunk: "@@ -700,7 +700,8 @@ impl ArgMatches {\n" +
			"         let res = if self.is_present(\"fixed-strings\") {\n" +
			"             builder.build_literals(patterns)\n" +
			"-            builder.build(&patterns.join(\"|\"))\n" +
			"@@ -720,6 +721,6 @@ fn other() {\n" +
			"         unrelated();",
		FileContext: FileContext{
			Path:    "crates/args.rs",
			Excerpt: "        let res = if self.is_present(\"fixed-strings\") {\n            builder.build_literals(patterns)\n            builder.build(&patterns.join(\"|\"))\n        };\n",
		},
	}
	if got := entry.ExcerptStartLine(); got != 700 {
		t.Fatalf("ExcerptStartLine() = %d; want the first hunk start 700", got)
	}
}

func TestExcerptStartLineKeepsUncorroboratedExcerptAtLineOne(t *testing.T) {
	entry := Entry{
		DiffHunk: "@@ -39,8 +42,8 @@ def read_records(input_path):\n" +
			"     records = []\n" +
			"-    with open(input_path, encoding=\"utf-8\") as f:\n" +
			"         pass\n",
		FileContext: FileContext{
			Path:    "tools/csv2json.py",
			Excerpt: "\"\"\"Convert a CSV file to JSON.\n\nThe first row is the header row.\n\"\"\"\n",
		},
	}
	if got := entry.ExcerptStartLine(); got != 1 {
		t.Fatalf("ExcerptStartLine() = %d; want 1 (the excerpt does not start at the hunk)", got)
	}
	recorded := entry
	recorded.FileContext.StartLine = 90
	if got := recorded.ExcerptStartLine(); got != 90 {
		t.Fatalf("ExcerptStartLine() = %d; want the recorded 90", got)
	}
}

func TestChangedLinesFromDiffHunk(t *testing.T) {
	entry := Entry{
		DiffHunk: "@@ -47,6 +47,7 @@ export const arrayInstrumentations = {\n" +
			"     fn: (item: unknown, index: number, array: unknown[]) => unknown,\n" +
			"-    return apply(this, 'every', fn, thisArg, undefined, arguments)\n" +
			"+    return apply(this, 'every', fn, thisArg)\n" +
			"@@ -89,3 +90,4 @@ export function other() {\n" +
			"-    return dropped()\n",
	}
	got := entry.ChangedLines()
	if len(got) != 2 || got[0] != 48 || got[1] != 89 {
		t.Fatalf("ChangedLines() = %v; want [48 89]", got)
	}
}

func TestChangedLinesWithoutDiffIsEmpty(t *testing.T) {
	if got := (Entry{}).ChangedLines(); len(got) != 0 {
		t.Fatalf("ChangedLines() = %v; want empty", got)
	}
}

func TestExcerptStartLineKeepsFullFileExcerptAtLineOne(t *testing.T) {
	// A full-file excerpt can repeat its opening lines where the first hunk
	// sits further down the file, so the prefix match alone does not say where
	// the excerpt starts and the excerpt keeps its numbering from line 1.
	oldSide := []string{
		"    handle(&readme_path)?",
		"    let entries = walk(&readme_path)",
		"    Ok(entries)",
	}
	lines := append([]string{}, oldSide...)
	for i := 0; i < 96; i++ {
		lines = append(lines, "    let total = count(entries)")
	}
	lines = append(lines, oldSide...)
	lines = append(lines, "    let total = count(entries)", "    Ok(total)")
	entry := Entry{
		DiffHunk: "@@ -100,4 +100,5 @@\n" +
			" " + oldSide[0] + "\n" + " " + oldSide[1] + "\n" + " " + oldSide[2] + "\n" +
			"+    let total = count(entries)\n" +
			"     Ok(total)\n",
		FileContext: FileContext{Excerpt: strings.Join(lines, "\n") + "\n"},
	}
	if got := entry.ExcerptStartLine(); got != 1 {
		t.Fatalf("ExcerptStartLine() = %d; want 1 (the hunk repeats the excerpt's opening lines)", got)
	}
}
