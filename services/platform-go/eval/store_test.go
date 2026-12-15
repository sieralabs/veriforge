package eval

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

func TestExcerptLineMapStopsAtFirstDivergence(t *testing.T) {
	// The excerpt holds the pre-image side of the first hunk and then diverges,
	// so its aligned prefix is still numbered and the rest is left unmapped
	// rather than the whole map being dropped.
	entry := Entry{
		DiffHunk: "@@ -10,3 +10,3 @@\n" +
			" alpha\n" +
			"-beta\n" +
			"+gamma\n" +
			" delta\n" +
			"@@ -30,2 +30,2 @@\n" +
			"-old\n" +
			"+new\n",
		FileContext: FileContext{Excerpt: "alpha\nbeta\ndelta\nrewritten\n"},
	}
	got := entry.ExcerptLineMap()
	if len(got) != 3 || got[0] != 10 || got[1] != 11 || got[2] != 12 {
		t.Fatalf("ExcerptLineMap() = %v; want [10 11 12]", got)
	}
}

func TestExcerptLineMapWithoutMatchingPrefixIsNil(t *testing.T) {
	entry := Entry{
		DiffHunk:    "@@ -10,2 +10,2 @@\n alpha\n-beta\n+gamma\n",
		FileContext: FileContext{Excerpt: "unrelated first line\nbeta\n"},
	}
	if got := entry.ExcerptLineMap(); got != nil {
		t.Fatalf("ExcerptLineMap() = %v; want nil (nothing aligned)", got)
	}
}

func TestAnchorLinesIncludesInsertionPoint(t *testing.T) {
	// A guard added without removing anything has no removed line, so the
	// insertion point is the only pre-image coordinate the diff offers.
	entry := Entry{
		DiffHunk: "@@ -20,2 +20,4 @@\n" +
			" context\n" +
			"+if input is None:\n" +
			"+    return None\n",
	}
	got := entry.AnchorLines()
	if len(got) != 1 || got[0] != 21 {
		t.Fatalf("AnchorLines() = %v; want [21]", got)
	}
}

func TestRecoveredExcerptStartLineDoesNotOverflow(t *testing.T) {
	// A hunk header admits any decimal start, including one near MaxInt64.
	// Checking the slice bound by adding the old-side length wrapped it
	// negative, so the bounds check passed and the slice panicked.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("recoveredExcerptStartLine panicked on an overflow boundary: %v", r)
		}
	}()
	start, ok := recoveredExcerptStartLine("@@ -9223372036854775807,3 +1,3 @@\n a\n b\n c", "a\nb\nc")
	if ok && start != 9223372036854775807 {
		t.Fatalf("start = %d; want the hunk's own start or no placement", start)
	}
}

func TestFindInitJournalFiltersForeignSyncsToStoreChain(t *testing.T) {
	root := t.TempDir()
	storeDir := filepath.Join(root, "store", "dataset")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(root, "sibling-branch")
	// A foreign store's journal in a shared ancestor still waiting on
	// a sync for its own sibling branch, plus the shared ancestor
	// this store also needs.
	journal := strings.Join([]string{root, sibling, storeDir}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(root, ".veriforge-other.pending"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	_, data, anyJournal, journalErr := store.findInitJournal()
	if journalErr != nil {
		t.Fatalf("findInitJournal: %v", journalErr)
	}
	if !anyJournal {
		t.Fatal("no journal recovered")
	}
	lines := initJournalLines(data)
	seen := make(map[string]bool, len(lines))
	for _, dir := range lines {
		seen[dir] = true
	}
	if !seen[root] || !seen[storeDir] {
		t.Fatalf("recovered lines %v missing chain dirs %q or %q", lines, root, storeDir)
	}
	if seen[sibling] {
		t.Fatalf("recovered lines %v include foreign sibling %q off this store's chain", lines, sibling)
	}
}

func TestEnsureInitializedPreservesSpacedParentPath(t *testing.T) {
	// The dataset's parent name ends with a space. Recovery must
	// sync that exact directory, not the unspaced sibling (here a
	// regular file, so syncing it would fail).
	root := t.TempDir()
	spacedParent := filepath.Join(root, "parent ")
	storeDir := filepath.Join(spacedParent, "dataset")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "parent"), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.initJournalPath(storeDir), []byte(spacedParent+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalSync := syncDirPath
	t.Cleanup(func() { syncDirPath = originalSync })
	var targets []string
	syncDirPath = func(dir string) error {
		targets = append(targets, dir)
		return originalSync(dir)
	}
	if err := store.ensureInitialized(nil, storeDir); err != nil {
		t.Fatalf("ensureInitialized with spaced parent: %v", err)
	}
	syncedSpaced, syncedSibling := false, false
	for _, target := range targets {
		if target == spacedParent {
			syncedSpaced = true
		}
		if target == filepath.Join(root, "parent") {
			syncedSibling = true
		}
	}
	if !syncedSpaced || syncedSibling {
		t.Fatalf("sync targets %q, want spaced parent %q synced and unspaced sibling untouched", targets, spacedParent)
	}
	if _, err := os.Stat(store.initJournalPath(storeDir)); !os.IsNotExist(err) {
		t.Fatalf("journal not cleared after recovery, stat err = %v", err)
	}
}

func TestStorePathCanonicalizesSymlinkAlias(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	storeDir := filepath.Join(real, "dataset")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(filepath.Join(alias, "dataset"))
	if err != nil {
		t.Fatal(err)
	}
	expectedDir, err := filepath.EvalSymlinks(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if store.Dir() != expectedDir {
		t.Fatalf("store dir = %q, want canonical %q", store.Dir(), expectedDir)
	}
	if !pathOnStoreChain(real, filepath.Join(alias, "dataset")) {
		t.Fatalf("real parent %q not recognized on alias store chain", real)
	}
	if pathOnStoreChain(filepath.Join(root, "elsewhere"), filepath.Join(alias, "dataset")) {
		t.Fatalf("unrelated dir recognized on alias store chain")
	}
}

func TestInitJournalJSONRoundTripPreservesSpecialNames(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".veriforge-store-init-test.pending")
	dirs := []string{filepath.Join(root, "one\ntwo"), filepath.Join(root, "spaced "), filepath.Join(root, "bad\xffname")}
	if err := writeInitJournal(path, dirs); err != nil {
		t.Fatal(err)
	}
	data, err := readInitJournalFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := initJournalLines(data)
	if len(got) != 3 || got[0] != dirs[0] || got[1] != dirs[1] || got[2] != dirs[2] {
		t.Fatalf("round trip = %q, want %q", got, dirs)
	}
	// Legacy newline journals still parse, trailing space intact.
	legacy := initJournalLines([]byte("/a/b \n/c\n"))
	if len(legacy) != 2 || legacy[0] != "/a/b " || legacy[1] != "/c" {
		t.Fatalf("legacy parse = %q", legacy)
	}
	// Earlier plain-JSON journals still parse as themselves.
	plain := initJournalLines([]byte(`["/plain"]` + "\n"))
	if len(plain) != 1 || plain[0] != "/plain" {
		t.Fatalf("plain JSON parse = %q", plain)
	}
	// A plan larger than the reader bound is refused at write time.
	if err := writeInitJournal(path, []string{strings.Repeat("a", maxInitJournalBytes)}); err == nil {
		t.Fatal("oversized journal plan accepted by writer")
	}
}

func TestFindInitJournalForeignDoesNotSuppressOwnReadError(t *testing.T) {
	root := t.TempDir()
	storeDir := filepath.Join(root, "store", "dataset")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	// The own leaf journal is unreadable (oversized).
	if err := os.WriteFile(store.initJournalPath(storeDir), []byte(strings.Repeat("a", maxInitJournalBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	// An intact foreign journal in an ancestor carries an on-chain
	// path, but only part of this store's plan: it must not
	// suppress the own-journal read error.
	if err := os.WriteFile(filepath.Join(root, ".veriforge-other.pending"), []byte(root+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.findInitJournal(); err == nil {
		t.Fatal("foreign journal suppressed the unreadable own journal error")
	}
}

func TestFindInitJournalIgnoresUnreadableForeignJournal(t *testing.T) {
	root := t.TempDir()
	storeDir := filepath.Join(root, "store", "dataset")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	// An unreadable foreign journal in a shared ancestor must not
	// block an otherwise initialized store.
	foreign := filepath.Join(root, ".veriforge-other.pending")
	if err := syscall.Mkfifo(foreign, 0o600); err != nil {
		t.Skipf("cannot create fifo: %v", err)
	}
	if _, _, _, err := store.findInitJournal(); err != nil {
		t.Fatalf("unreadable foreign journal became fatal: %v", err)
	}
}

func TestDeleteCandidateRemovesOnlyStagedCandidates(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	staged := syntheticEntry("vb-staged000000000")
	staged.Origin = "missed-finding"
	if err := store.Put(staged); err != nil {
		t.Fatal(err)
	}
	removed, err := store.DeleteCandidate(staged.ID, "missed-finding")
	if err != nil || !removed {
		t.Fatalf("DeleteCandidate staged = %v, %v", removed, err)
	}
	if _, err := store.Get(staged.ID); err == nil {
		t.Fatal("staged candidate still present after delete")
	}
	confirmed := syntheticEntry("vb-confirmed000000")
	now := time.Now().UTC()
	confirmed.Status = StatusConfirmed
	confirmed.ConfirmedAt = &now
	confirmed.ConfirmedBy = "test"
	if err := store.Put(confirmed); err != nil {
		t.Fatal(err)
	}
	removed, err = store.DeleteCandidate(confirmed.ID, "missed-finding")
	if err != nil || removed {
		t.Fatalf("DeleteCandidate confirmed = %v, %v, want untouched", removed, err)
	}
	if _, err := store.Get(confirmed.ID); err != nil {
		t.Fatalf("confirmed entry removed: %v", err)
	}
}

func TestReadInitJournalFileRejectsFIFO(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".veriforge-store-init-fifo.pending")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("cannot create fifo: %v", err)
	}
	if _, err := readInitJournalFile(path); err == nil {
		t.Fatal("fifo journal accepted, want rejection without blocking")
	}
}
