package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

// gitRun runs git in dir, failing the test on error.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// dummyBugRepo creates a two-commit git repository: the first commit holds a
// one-line synthetic dummy defect, the second changes that line. The
// returned sha is the buggy first commit.
func dummyBugRepo(t *testing.T, buggyLine, fixedLine string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	gitRun(t, dir, "init", "--initial-branch=trunk")
	path := filepath.Join(dir, "tool", "main.go")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(buggyLine), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "dummy buggy commit")
	buggy := strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	if err := os.WriteFile(path, []byte(fixedLine), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "dummy fix commit")
	return dir, buggy
}

func cliEntry(id string) eval.Entry {
	return eval.Entry{
		Version:       eval.EntryVersion,
		ID:            id,
		Purpose:       eval.PurposeTag,
		Origin:        "test",
		Kind:          eval.KindFalseNegative,
		Repository:    "org/repo",
		CommitSHA:     "abcdef1234567",
		Language:      "Go",
		DefectPattern: "unchecked-error",
		Status:        eval.StatusCandidate,
		DiffHunk:      "@@ -1 +1 @@\n- dummy",
		FileContext:   eval.FileContext{Path: "tool/main.go", Excerpt: "func dummy() {}"},
		VeriforgeReport: eval.VeriforgeReport{
			Reference: "job-1",
			Findings:  []eval.Finding{},
		},
		ComparatorFinding: eval.ComparatorFinding{Author: "some-bot[bot]", File: "tool/main.go", Line: 1, Text: "dummy finding"},
		CreatedAt:         time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	}
}

func confirmDataset(t *testing.T, entry eval.Entry) (*eval.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := eval.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(entry); err != nil {
		t.Fatal(err)
	}
	return store, dir
}

func TestConfirmMarksEntryConfirmedWhenFixCommitTouchesSameLines(t *testing.T) {
	gitDir, buggySHA := dummyBugRepo(t, "func dummy() { os.Chdir(name) }\n", "func dummy() { if err := os.Chdir(name); err != nil { return err } }\n")
	entry := cliEntry("vb-confirm-1")
	entry.CommitSHA = buggySHA
	entry.ComparatorFinding.Line = 1
	store, datasetDir := confirmDataset(t, entry)

	status := runConfirm([]string{"--id", "vb-confirm-1", "--git-dir", gitDir, "--dataset", datasetDir, "--by", "qa"})
	if status != 0 {
		t.Fatalf("confirm exit = %d; want 0", status)
	}
	confirmed, err := store.Get("vb-confirm-1")
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.Status != eval.StatusConfirmed || confirmed.ConfirmedAt == nil || confirmed.ConfirmedBy == "" {
		t.Fatalf("entry after confirm = %#v", confirmed)
	}
}

func TestConfirmKeepsCandidateWhenNoFixCommitTouchesTheLines(t *testing.T) {
	buggy := "func dummy() { os.Chdir(name) }\nfunc keep() {}\nfunc also() {}\nfunc more() {}\nfunc last() {}\n"
	fixed := "func dummy() { os.Chdir(name) }\nfunc keep() {}\nfunc also() {}\nfunc more() {}\nfunc lastFixed() {}\n"
	gitDir, buggySHA := dummyBugRepo(t, buggy, fixed)
	entry := cliEntry("vb-confirm-2")
	entry.CommitSHA = buggySHA
	entry.ComparatorFinding.Line = 1
	store, datasetDir := confirmDataset(t, entry)

	status := runConfirm([]string{"--id", "vb-confirm-2", "--git-dir", gitDir, "--dataset", datasetDir})
	if status != 1 {
		t.Fatalf("confirm exit = %d; want 1 when nothing confirms the entry", status)
	}
	kept, err := store.Get("vb-confirm-2")
	if err != nil {
		t.Fatal(err)
	}
	if kept.Status != eval.StatusCandidate {
		t.Fatalf("entry should stay candidate, got %q", kept.Status)
	}
}

func TestConfirmReproducedFlagConfirmsWithoutGit(t *testing.T) {
	entry := cliEntry("vb-confirm-3")
	store, datasetDir := confirmDataset(t, entry)

	status := runConfirm([]string{"--id", "vb-confirm-3", "--dataset", datasetDir, "--reproduced", "--by", "sandbox"})
	if status != 0 {
		t.Fatalf("confirm exit = %d; want 0", status)
	}
	confirmed, err := store.Get("vb-confirm-3")
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.Status != eval.StatusConfirmed || confirmed.ConfirmedBy != "manual:sandbox" {
		t.Fatalf("entry after confirm = %#v", confirmed)
	}
}

func TestConfirmMissingIdFails(t *testing.T) {
	if status := runConfirm([]string{"--id", "vb-missing", "--dataset", t.TempDir()}); status != 1 {
		t.Fatalf("confirm exit = %d; want 1 for a missing entry", status)
	}
	if status := runConfirm(nil); status != 2 {
		t.Fatalf("confirm exit = %d; want 2 without --id", status)
	}
}

func TestPatchTouchesLineAcceptsInsertionHunks(t *testing.T) {
	// A guard inserted at the defect site has a zero-length old range.
	patch := "diff --git a/t.go b/t.go\n@@ -45,0 +47,3 @@ func count() {\n+\tif inWord {\n+\t\tc.words++\n+\t}\n"
	if !patchTouchesLine(patch, 45) || !patchTouchesLine(patch, 46) {
		t.Fatal("insertion hunk must cover its insertion site lines")
	}
	if patchTouchesLine(patch, 44) || patchTouchesLine(patch, 47) {
		t.Fatal("insertion hunk must not cover lines outside the site")
	}
	replacement := "diff --git a/t.go b/t.go\n@@ -30 +31 @@ func count() {\n-\t\tchars: len(data),\n+\t\tchars: utf8.RuneCount(data),\n"
	if !patchTouchesLine(replacement, 30) || patchTouchesLine(replacement, 31) {
		t.Fatal("replacement hunk must cover exactly its old-side line")
	}
}

// analyzeFake implements the /v1/analyze contract for replay tests: it
// reports a finding for the marked buggy file and nothing otherwise.
func analyzeFake(t *testing.T, buggyPath string, buggyLine int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		response := map[string]any{"job_id": job.JobID, "status": "completed", "findings": []any{}, "model_status": "reviewed"}
		for _, item := range job.Contents {
			if item.Path == buggyPath {
				response["findings"] = []any{map[string]any{
					"severity": "medium", "file": buggyPath, "line": buggyLine,
					"title": "dummy defect", "evidence": "dummy evidence", "validated": false,
				}}
			}
		}
		writeJSON(w, http.StatusOK, response)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestReplayRunsConfirmedEntriesAndReportsCatchRates(t *testing.T) {
	server := analyzeFake(t, "tool/main.go", 3)
	caught := cliEntry("vb-replay-caught")
	confirmedAt := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	caught.Status = eval.StatusConfirmed
	caught.ConfirmedAt = &confirmedAt
	caught.ConfirmedBy = "test"
	caught.VeriforgeReport.Reference = "seed"
	missed := cliEntry("vb-replay-missed")
	missed.Status = eval.StatusConfirmed
	missed.ConfirmedAt = &confirmedAt
	missed.ConfirmedBy = "test"
	missed.ID = "vb-replay-missed"
	missed.FileContext = eval.FileContext{Path: "tool/other.go", Excerpt: "func other() {}"}
	missed.ComparatorFinding.Line = 2
	missed.CommitSHA = "abcdef1234567"
	candidate := cliEntry("vb-replay-candidate")
	candidate.ID = "vb-replay-candidate"

	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []eval.Entry{caught, missed, candidate} {
		if err := store.Put(entry); err != nil {
			t.Fatal(err)
		}
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")

	status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", server.URL, "--out", reportPath})
	if status != 0 {
		t.Fatalf("replay exit = %d; want 0", status)
	}
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	var report ReplayReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Replayed != 2 || report.CandidatesSkipped != 1 {
		t.Fatalf("replayed = %d, candidates = %d; want 2/1", report.Replayed, report.CandidatesSkipped)
	}
	if report.Caught != 1 || report.Missed != 1 {
		t.Fatalf("caught = %d, missed = %d; want 1/1", report.Caught, report.Missed)
	}
	if report.Overall.Rate != 0.5 {
		t.Fatalf("overall rate = %f; want 0.5", report.Overall.Rate)
	}
	if report.ByLanguage["Go"].Caught != 1 || report.ByLanguage["Go"].Total != 2 {
		t.Fatalf("language summary = %#v", report.ByLanguage)
	}
	if report.ByPattern["unchecked-error"].Caught != 1 {
		t.Fatalf("pattern summary = %#v", report.ByPattern)
	}
	for _, verdict := range report.Entries {
		if verdict.ID == "vb-replay-caught" {
			if verdict.Verdict != ReplayVerdictCaught || verdict.Finding == nil || verdict.Finding.Title != "dummy defect" {
				t.Fatalf("caught verdict = %#v", verdict)
			}
		}
	}
}

func TestReplayIncludeCandidatesFlag(t *testing.T) {
	server := analyzeFake(t, "tool/main.go", 3)
	candidate := cliEntry("vb-replay-cand2")
	candidate.Status = eval.StatusCandidate
	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(candidate); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")

	status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", server.URL, "--out", reportPath, "--include-candidates"})
	if status != 0 {
		t.Fatalf("replay exit = %d; want 0", status)
	}
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	var report ReplayReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Replayed != 1 || report.CandidatesSkipped != 0 || report.Caught != 1 {
		t.Fatalf("report = %#v", report)
	}
}

func TestReplayErrorsWhenAnalyzeEndpointIsDown(t *testing.T) {
	entry := cliEntry("vb-replay-down")
	entry.Status = eval.StatusConfirmed
	confirmedAt := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	entry.ConfirmedAt = &confirmedAt
	entry.ConfirmedBy = "test"
	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(entry); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")
	status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", "http://127.0.0.1:1/v1/analyze", "--out", reportPath, "--timeout", "2s"})
	if status != 0 {
		t.Fatalf("replay exit = %d; want 0 (errors are reported, not fatal)", status)
	}
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	var report ReplayReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Errored != 1 || report.Entries[0].Verdict != ReplayVerdictError {
		t.Fatalf("report = %#v", report)
	}
}

func TestConfirmRejectsSiblingBranchCommits(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "--initial-branch=trunk")
	// Root commit, then the buggy commit on trunk (the entry's commit).
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "root")
	if err := os.WriteFile(filepath.Join(dir, "tool.go"), []byte("package main\n\nfunc dummy() {\n\tos.Chdir(name)\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "buggy")
	buggy := strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	// A sibling branch from the root commit touches the same file and line,
	// but never contained the recorded revision.
	gitRun(t, dir, "checkout", "-b", "sibling", "HEAD~1")
	if err := os.WriteFile(filepath.Join(dir, "tool.go"), []byte("package main\n\nfunc fixed() {\n\t_ = os.Chdir(name)\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "sibling change")
	gitRun(t, dir, "checkout", "trunk")

	entry := cliEntry("vb-confirm-sibling")
	entry.CommitSHA = buggy
	entry.FileContext = eval.FileContext{Path: "tool.go", Excerpt: "os.Chdir(name)"}
	entry.ComparatorFinding.File = "tool.go"
	entry.ComparatorFinding.Line = 4
	store, datasetDir := confirmDataset(t, entry)
	status := runConfirm([]string{"--id", "vb-confirm-sibling", "--git-dir", dir, "--dataset", datasetDir})
	if status != 1 {
		t.Fatalf("confirm exit = %d; want 1: a sibling branch must not confirm", status)
	}
	kept, err := store.Get("vb-confirm-sibling")
	if err != nil {
		t.Fatal(err)
	}
	if kept.Status != eval.StatusCandidate {
		t.Fatalf("status = %q; want candidate", kept.Status)
	}
}

func TestConfirmTracksLineThroughInterveningCommit(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "--initial-branch=trunk")
	write := func(content string) {
		if err := os.WriteFile(filepath.Join(dir, "tool.go"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "add", "-A")
		gitRun(t, dir, "commit", "-m", "step")
	}
	write("package main\n\nfunc dummy() {\n\tos.Chdir(name)\n}\n")
	buggy := strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	// An intervening commit inserts two lines at the top; the defect moves
	// from line 4 to line 6.
	write("package main\n\nimport \"os\"\n\nfunc dummy() {\n\tos.Chdir(name)\n}\n")
	// The fix touches the shifted line 6.
	write("package main\n\nimport \"os\"\n\nfunc dummy() {\n\tif err := os.Chdir(name); err != nil {\n\t\treturn err\n\t}\n}\n")

	entry := cliEntry("vb-confirm-shift")
	entry.CommitSHA = buggy
	entry.FileContext = eval.FileContext{Path: "tool.go", Excerpt: "os.Chdir(name)"}
	entry.ComparatorFinding.File = "tool.go"
	entry.ComparatorFinding.Line = 4
	store, datasetDir := confirmDataset(t, entry)
	status := runConfirm([]string{"--id", "vb-confirm-shift", "--git-dir", dir, "--dataset", datasetDir})
	if status != 0 {
		t.Fatalf("confirm exit = %d; want 0: the fix at the shifted line must confirm", status)
	}
	confirmed, err := store.Get("vb-confirm-shift")
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.Status != eval.StatusConfirmed {
		t.Fatalf("status = %q; want confirmed", confirmed.Status)
	}
}

func TestReplayTranslatesExcerptStartLine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// The pipeline numbers the excerpt from 1: excerpt line 11 is file
		// line 100 when the excerpt starts at file line 90.
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id": job.JobID, "status": "completed", "model_status": "reviewed",
			"findings": []any{map[string]any{
				"severity": "medium", "file": "tool/main.go", "line": 11,
				"title": "dummy defect", "evidence": "e", "validated": false,
			}},
		})
	}))
	t.Cleanup(server.Close)

	absolute := cliEntry("vb-replay-abs")
	absolute.Status = eval.StatusConfirmed
	absolute.ConfirmedAt = &time.Time{}
	absolute.ConfirmedBy = "test"
	absolute.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func dummy() {}", StartLine: 90}
	absolute.ComparatorFinding.Line = 100
	relative := cliEntry("vb-replay-rel")
	relative.Status = eval.StatusConfirmed
	relative.ConfirmedAt = &time.Time{}
	relative.ConfirmedBy = "test"
	relative.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func dummy() {}", StartLine: 0}
	relative.ComparatorFinding.Line = 100

	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []eval.Entry{absolute, relative} {
		if err := store.Put(entry); err != nil {
			t.Fatal(err)
		}
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")
	if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", server.URL, "--out", reportPath}); status != 0 {
		t.Fatalf("replay exit = %d", status)
	}
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	var report ReplayReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	verdicts := map[string]string{}
	for _, verdict := range report.Entries {
		verdicts[verdict.ID] = verdict.Verdict
	}
	if verdicts["vb-replay-abs"] != ReplayVerdictCaught {
		t.Fatalf("start-line entry verdict = %q; want caught (excerpt line 11 = file line 100)", verdicts["vb-replay-abs"])
	}
	if verdicts["vb-replay-rel"] != ReplayVerdictMissed {
		t.Fatalf("line-one entry verdict = %q; want missed (excerpt line 11 is nowhere near file line 100)", verdicts["vb-replay-rel"])
	}
}

func TestReplayDerivesSeedFixtureStartLineFromDiffHunk(t *testing.T) {
	entry := cliEntry("vb-replay-seed")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -80,6 +80,6 @@ func run() {\n a\n b\n c\n d\n e\n f"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "a\nb\nc\nd\ne\nf"}
	entry.ComparatorFinding.Line = 80

	near := []ReviewFinding{{File: "ts-tool/main.ts", Line: 3, Severity: "medium", Title: "unguarded index"}}
	if _, ok := matchFinding(near, entry); !ok {
		t.Fatal("excerpt line 3 should translate to file line 82 and match")
	}
	far := []ReviewFinding{{File: "ts-tool/main.ts", Line: 8, Severity: "medium", Title: "unrelated"}}
	if _, ok := matchFinding(far, entry); ok {
		t.Fatal("excerpt line 8 translates to file line 87, outside the five-line window")
	}

	recorded := entry
	recorded.FileContext.StartLine = 1
	if _, ok := matchFinding(near, recorded); ok {
		t.Fatal("an explicit start line of 1 must win over the diff hunk")
	}

	unparsable := entry
	unparsable.DiffHunk = ""
	if _, ok := matchFinding(near, unparsable); ok {
		t.Fatal("a seed fixture without a diff hunk keeps offset 0 and must miss")
	}

	fullDiff := entry
	fullDiff.DiffHunk = "diff --git a/ts-tool/main.ts b/ts-tool/main.ts\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/ts-tool/main.ts\n" +
		"+++ b/ts-tool/main.ts\n" +
		"@@ -80,6 +80,9 @@ func run() {\n" +
		" a\n b\n c\n d\n e\n f"
	if _, ok := matchFinding(near, fullDiff); !ok {
		t.Fatal("a full diff header before the hunk must still resolve the new-side start")
	}
}

func TestReplayKeepsLineOneSeedExcerptWhenHunkStartsMidFile(t *testing.T) {
	entry := cliEntry("vb-replay-seed-line-one")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -80,2 +80,4 @@ func run() {\n const other = 0\n+const c = 3\n"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "import x from 'y'\nconst a = 1\nconst b = 2"}
	entry.ComparatorFinding.Line = 84

	hit := []ReviewFinding{{File: "ts-tool/main.ts", Line: 84, Severity: "medium", Title: "unchecked parse"}}
	if _, ok := matchFinding(hit, entry); !ok {
		t.Fatal("a line-one excerpt must keep line-one numbering even when the diff hunk starts mid-file")
	}
	far := []ReviewFinding{{File: "ts-tool/main.ts", Line: 163, Severity: "medium", Title: "unrelated"}}
	if _, ok := matchFinding(far, entry); ok {
		t.Fatal("a line-one excerpt must not have the hunk start added to its findings")
	}
}

func TestReplayCountsRemovedStatementLinesInHunkBody(t *testing.T) {
	entry := cliEntry("vb-replay-seed-minus-minus")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -86,7 +86,8 @@\n" +
		"---counter;\n" +
		"---counter;\n" +
		"---counter;\n" +
		"---counter;\n" +
		"---counter;\n" +
		"---counter;\n" +
		" const value = parse(raw)"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "--counter;\n--counter;\n--counter;\n--counter;\n--counter;\n--counter;\nconst value = parse(raw)"}
	entry.ComparatorFinding.Line = 88

	hit := []ReviewFinding{{File: "ts-tool/main.ts", Line: 3, Severity: "medium", Title: "unchecked parse"}}
	if _, ok := matchFinding(hit, entry); !ok {
		t.Fatal("removed statements starting with -- must count as removed lines, keeping excerpt line 3 at file line 88")
	}
}

func TestReplayIgnoresTerminalNewlineInExcerpt(t *testing.T) {
	entry := cliEntry("vb-replay-seed-trailing-newline")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -80,2 +80,3 @@\n const a = 1\n const b = 2"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "const a = 1\nconst b = 2\n"}
	if got := replayStartLine(entry); got != 80 {
		t.Fatalf("a two-line excerpt with a terminal newline must resolve to 80, got %d", got)
	}
	entry.ComparatorFinding.Line = 81

	hit := []ReviewFinding{{File: "ts-tool/main.ts", Line: 2, Severity: "medium", Title: "unchecked parse"}}
	if _, ok := matchFinding(hit, entry); !ok {
		t.Fatal("excerpt line 2 must translate to file line 81")
	}
}

func TestReplayKeepsInteriorBlankExcerptLine(t *testing.T) {
	entry := cliEntry("vb-replay-seed-blank-line")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -80,3 +80,4 @@\n const a = 1\n \n const b = 2"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "const a = 1\n\nconst b = 2\n"}
	if got := replayStartLine(entry); got != 80 {
		t.Fatalf("an interior blank line must still count as an excerpt line, want 80, got %d", got)
	}
}

func TestReplayResolvesUniqueExcerptAnchor(t *testing.T) {
	entry := cliEntry("vb-replay-seed-anchor")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -80,4 +80,5 @@\n const a = 1\n const b = 2\n const c = 3\n const d = 4\n@@ -200,3 +200,4 @@\n const x = 1\n const y = 2\n const z = 3"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "const a = 1\nconst b = 2\nconst c = 3\nconst d = 4"}
	if got := replayStartLine(entry); got != 80 {
		t.Fatalf("the four-line excerpt only fits the first hunk, want start 80, got %d", got)
	}
	entry.ComparatorFinding.Line = 80

	hit := []ReviewFinding{{File: "ts-tool/main.ts", Line: 1, Severity: "medium", Title: "unchecked parse"}}
	if _, ok := matchFinding(hit, entry); !ok {
		t.Fatal("excerpt line 1 must translate to file line 80")
	}
}

func TestReplayLeavesAmbiguousExcerptAtLineOne(t *testing.T) {
	entry := cliEntry("vb-replay-seed-ambiguous")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -80,4 +80,5 @@\n const a = 1\n const b = 2\n const c = 3\n const d = 4\n@@ -200,3 +200,4 @@\n const a = 1\n const b = 2\n const z = 3"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "const a = 1\nconst b = 2"}
	if start, ok := excerptStartLine(entry.DiffHunk, entry.FileContext.Excerpt); ok {
		t.Fatalf("a two-line excerpt matching two hunks is ambiguous, want no start, got %d", start)
	}
	if got := replayStartLine(entry); got != 0 {
		t.Fatalf("an ambiguous anchor must keep line-one numbering, got %d", got)
	}
	entry.ComparatorFinding.Line = 2

	hit := []ReviewFinding{{File: "ts-tool/main.ts", Line: 2, Severity: "medium", Title: "unchecked parse"}}
	if _, ok := matchFinding(hit, entry); !ok {
		t.Fatal("with line-one numbering, excerpt line 2 is file line 2")
	}
}

func TestReplayRejectsOneLinePrefixFromLongerExcerpt(t *testing.T) {
	entry := cliEntry("vb-replay-seed-one-line-prefix")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -80,1 +80,2 @@\n-import os\n+import os as operating_system"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "import os\nimport sys\nconst a = 1\nconst b = 2"}
	if got := replayStartLine(entry); got != 0 {
		t.Fatalf("a one-line hunk cannot place a four-line excerpt, want line-one numbering, got %d", got)
	}
	entry.ComparatorFinding.Line = 4

	hit := []ReviewFinding{{File: "ts-tool/main.ts", Line: 4, Severity: "medium", Title: "unchecked parse"}}
	if _, ok := matchFinding(hit, entry); !ok {
		t.Fatal("with line-one numbering, excerpt line 4 is file line 4")
	}
}

func TestReplayLocatesSeedExcerptInLaterDiffHunk(t *testing.T) {
	entry := cliEntry("vb-replay-seed-second-hunk")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -10,2 +10,3 @@\n alpha\n beta\n@@ -200,5 +200,6 @@\n gamma\n theta\n const a = 1\n+added by the fix\n const b = 2\n delta"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "const a = 1\nconst b = 2\ndelta"}
	entry.ComparatorFinding.Line = 202

	hit := []ReviewFinding{{File: "ts-tool/main.ts", Line: 1, Severity: "high", Title: "off by one"}}
	if _, ok := matchFinding(hit, entry); !ok {
		t.Fatal("the excerpt located in the second hunk must translate excerpt line 1 to file line 202")
	}
	far := []ReviewFinding{{File: "ts-tool/main.ts", Line: 50, Severity: "high", Title: "unrelated"}}
	if _, ok := matchFinding(far, entry); ok {
		t.Fatal("a finding outside the five-line window of the resolved start must miss")
	}
}

func TestReplayMapsSplicedSeedExcerptAcrossHunks(t *testing.T) {
	entry := cliEntry("vb-replay-seed-spliced")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -10,3 +10,3 @@\n alpha\n-removedOne\n+addedOne\n beta\n" +
		"@@ -500,15 +500,15 @@\n ctx1\n ctx2\n-removedTwo\n+addedTwo\n" +
		" ctx3\n ctx4\n ctx5\n ctx6\n ctx7\n ctx8\n ctx9\n ctx10\n ctx11\n ctx12\n ctx13\n ctx14"
	entry.FileContext = eval.FileContext{
		Path: "ts-tool/main.ts",
		Excerpt: "alpha\nremovedOne\nbeta\n" +
			"ctx1\nctx2\nremovedTwo\nctx3\nctx4\nctx5\nctx6\nctx7\nctx8\nctx9\nctx10\nctx11\nctx12\nctx13\nctx14",
	}
	entry.ComparatorFinding.Line = 10

	lineMap, changed := seedExcerptLineMap(entry.DiffHunk, entry.FileContext.Excerpt)
	if got := lineMap[5]; got != 502 {
		t.Fatalf("excerpt line 6 must map to file line 502, got %d", got)
	}
	if !changed[502] {
		t.Fatal("the removed line in the second hunk must be a changed line")
	}

	nearSecondHunk := []ReviewFinding{{File: "ts-tool/main.ts", Line: 7, Severity: "medium", Title: "removed guard"}}
	if _, ok := matchFinding(nearSecondHunk, entry); !ok {
		t.Fatal("excerpt line 7 maps to file line 503, one off the second hunk's change, and must count though the offset points at line 16")
	}
	farContext := []ReviewFinding{{File: "ts-tool/main.ts", Line: 17, Severity: "medium", Title: "unrelated context"}}
	if _, ok := matchFinding(farContext, entry); ok {
		t.Fatal("a finding ten lines past the second hunk's change must miss")
	}
}

func TestReplaySeedMapStopsAtFirstUnplaceableHunk(t *testing.T) {
	entry := cliEntry("vb-replay-seed-map-stop")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -10,3 +10,3 @@\n alpha\n beta\n gamma\n" +
		"@@ -30,4 +30,4 @@\n aaa\n bbb\n-ccc\n+ddd\n" +
		"@@ -500,4 +500,4 @@\n ctx1\n-ctx2\n+ctx3\n ctx4"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "alpha\nbeta\ngamma\nctx1\nctx2\nctx3\nctx4"}
	entry.ComparatorFinding.Line = 10

	lineMap, _ := seedExcerptLineMap(entry.DiffHunk, entry.FileContext.Excerpt)
	if _, ok := lineMap[3]; ok {
		t.Fatal("once a hunk cannot place the cursor, later hunks must stay unmapped")
	}
	laterFragment := []ReviewFinding{{File: "ts-tool/main.ts", Line: 7, Severity: "medium", Title: "would fit the third hunk"}}
	if _, ok := matchFinding(laterFragment, entry); ok {
		t.Fatal("an unmapped excerpt line must not match a changed line by position alone")
	}
}

func TestReplaySeedMapRejectsOneLineCoincidence(t *testing.T) {
	entry := cliEntry("vb-replay-seed-one-line-map")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -70,3 +70,4 @@\n x\n+q\n y\n z"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "x\nq\nr\ns"}
	entry.ComparatorFinding.Line = 70

	if lineMap, _ := seedExcerptLineMap(entry.DiffHunk, entry.FileContext.Excerpt); lineMap != nil {
		t.Fatalf("a single matching line cannot anchor the excerpt, got map %v", lineMap)
	}
	coincidence := []ReviewFinding{{File: "ts-tool/main.ts", Line: 1, Severity: "medium", Title: "unrelated"}}
	if _, ok := matchFinding(coincidence, entry); ok {
		t.Fatal("with line-one numbering, excerpt line 1 is file line 1, nowhere near line 70")
	}
}

func TestReplayAdmissionFailureIsAnErrorNotAMiss(t *testing.T) {
	server := analyzeFake(t, "tool/main.go", 3)
	entry := cliEntry("vb-replay-admission")
	entry.Status = eval.StatusConfirmed
	confirmedAt := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	entry.ConfirmedAt = &confirmedAt
	entry.ConfirmedBy = "test"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: strings.Repeat("x", 50_001)}
	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(entry); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")
	if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", server.URL, "--out", reportPath}); status != 0 {
		t.Fatalf("replay exit = %d", status)
	}
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	var report ReplayReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Errored != 1 || report.Missed != 0 {
		t.Fatalf("errored = %d, missed = %d; want 1/0 (an entry that never reached analysis is not a miss)", report.Errored, report.Missed)
	}
	if !strings.Contains(report.Entries[0].Error, "admission failed") {
		t.Fatalf("verdict = %#v", report.Entries[0])
	}
}

func TestExcerptFromContentPastEndKeepsLastLines(t *testing.T) {
	content := "line1\nline2\nline3\nline4\nline5\n"
	excerpt, start := excerptFromContent(content, 100)
	lines := strings.Split(excerpt, "\n")
	if len(lines) != 6 || lines[0] != "line1" || lines[4] != "line5" {
		t.Fatalf("excerpt = %q; want all five content lines", excerpt)
	}
	if start != 1 {
		t.Fatalf("start = %d; want 1", start)
	}
	// A line within the content keeps the centred window.
	centred, centredStart := excerptFromContent(content, 3)
	if !strings.Contains(centred, "line3") || centredStart != 1 {
		t.Fatalf("centred excerpt = %q start = %d", centred, centredStart)
	}
}

func TestConfirmTracksLineWithMultipleInsertionHunksInOneCommit(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "--initial-branch=trunk")
	write := func(content, message string) string {
		if err := os.WriteFile(filepath.Join(dir, "tool.go"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "add", "-A")
		gitRun(t, dir, "commit", "-m", message)
		return strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	}
	// Twelve lines with the defect on line 10.
	base := ""
	for i := 1; i <= 12; i++ {
		if i == 10 {
			base += "\tos.Chdir(name)\n"
			continue
		}
		base += fmt.Sprintf("\tline%d\n", i)
	}
	buggy := write(base, "buggy")
	// One commit inserts three lines after original line 1 and three more
	// after original line 11: two hunks, both above and below the defect.
	// Only the insertion above shifts the defect, to line 13.
	var shifted []string
	shifted = append(shifted, "\ttop1\n\ttop2\n\ttop3\n")
	for i := 1; i <= 11; i++ {
		if i == 10 {
			shifted = append(shifted, "\tos.Chdir(name)\n")
			continue
		}
		shifted = append(shifted, fmt.Sprintf("\tline%d\n", i))
	}
	shifted = append(shifted, "\tmid1\n\tmid2\n\tmid3\n")
	shifted = append(shifted, "\tline12\n")
	write(strings.Join(shifted, ""), "insertion hunks")
	// The fix touches the defect at its shifted position, line 13.
	fixed := make([]string, len(shifted))
	copy(fixed, shifted)
	fixed[10] = "\tif err := os.Chdir(name); err != nil {\n\t\treturn err\n\t}\n"
	write(strings.Join(fixed, ""), "fix the defect")

	entry := cliEntry("vb-confirm-multi-hunk")
	entry.CommitSHA = buggy
	entry.FileContext = eval.FileContext{Path: "tool.go", Excerpt: "os.Chdir(name)"}
	entry.ComparatorFinding.File = "tool.go"
	entry.ComparatorFinding.Line = 10
	store, datasetDir := confirmDataset(t, entry)
	status := runConfirm([]string{"--id", "vb-confirm-multi-hunk", "--git-dir", dir, "--dataset", datasetDir})
	if status != 0 {
		t.Fatalf("confirm exit = %d; want 0: the fix at the shifted line 13 must confirm", status)
	}
	confirmed, err := store.Get("vb-confirm-multi-hunk")
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.Status != eval.StatusConfirmed {
		t.Fatalf("status = %q; want confirmed", confirmed.Status)
	}
}

func TestConfirmTracksLineAcrossParallelBranchesAndMerge(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "--initial-branch=trunk")
	write := func(content, message string) string {
		if err := os.WriteFile(filepath.Join(dir, "tool.go"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "add", "-A")
		gitRun(t, dir, "commit", "-m", message)
		return strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	}
	// Twenty lines with the defect on line 10.
	base := ""
	for i := 1; i <= 20; i++ {
		if i == 10 {
			base += "\tos.Chdir(name)\n"
			continue
		}
		base += fmt.Sprintf("\tline%d\n", i)
	}
	buggy := write(base, "buggy")
	// Two parallel branches make the same insertion after line 3.
	gitRun(t, dir, "checkout", "-b", "branch-a", buggy)
	a := "\tline1\n\tline2\n\tline3\n\tinserted\n" + strings.TrimPrefix(base, "\tline1\n\tline2\n\tline3\n")
	write(a, "insert on branch a")
	gitRun(t, dir, "checkout", "-b", "branch-b", buggy)
	write(a, "insert on branch b")
	// Merging the identical insertions keeps a single inserted line, so
	// the defect sits at line 11, not 12.
	gitRun(t, dir, "checkout", "branch-a")
	gitRun(t, dir, "merge", "--no-edit", "branch-b")
	// The fix changes the merged defect at line 11.
	lines := strings.Split(a, "\n")
	lines[10] = "\tif err := os.Chdir(name); err != nil {\n\t\treturn err\n\t}"
	write(strings.Join(lines, "\n"), "fix the merged defect")

	entry := cliEntry("vb-confirm-merge")
	entry.CommitSHA = buggy
	entry.FileContext = eval.FileContext{Path: "tool.go", Excerpt: "os.Chdir(name)"}
	entry.ComparatorFinding.File = "tool.go"
	entry.ComparatorFinding.Line = 10
	store, datasetDir := confirmDataset(t, entry)
	status := runConfirm([]string{"--id", "vb-confirm-merge", "--git-dir", dir, "--dataset", datasetDir})
	if status != 0 {
		t.Fatalf("confirm exit = %d; want 0: the fix at the merged defect line 11 must confirm", status)
	}
	confirmed, err := store.Get("vb-confirm-merge")
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.Status != eval.StatusConfirmed {
		t.Fatalf("status = %q; want confirmed", confirmed.Status)
	}
}

func TestConfirmSkipsCommitRelatedOnlyThroughMergeSideBranch(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "--initial-branch=trunk")
	write := func(content, message string) string {
		if err := os.WriteFile(filepath.Join(dir, "tool.go"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "add", "-A")
		gitRun(t, dir, "commit", "-m", message)
		return strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	}
	plain := ""
	for i := 1; i <= 10; i++ {
		plain += fmt.Sprintf("\tline%d\n", i)
	}
	write(plain, "root")
	// The defect enters on a side branch.
	gitRun(t, dir, "checkout", "-b", "feature")
	buggy := write(strings.Replace(plain, "\tline5\n", "\tos.Chdir(name)\n", 1), "buggy")
	// The trunk line never contains the defect; it inserts two lines on top.
	gitRun(t, dir, "checkout", "trunk")
	write("\tnew1\n\tnew2\n"+plain, "insertion on trunk")
	// Merging the side branch into trunk makes the recorded revision
	// reachable only through a merge's second parent.
	gitRun(t, dir, "merge", "--no-edit", "feature")
	// A commit on trunk touches the merged defect location.
	lines := strings.Split("\tnew1\n\tnew2\n"+strings.Replace(plain, "\tline5\n", "\tos.Chdir(name)\n", 1), "\n")
	lines[6] = "\tif err := os.Chdir(name); err != nil {\n\t\treturn err\n\t}"
	write(strings.Join(lines, "\n"), "touch merged location")

	entry := cliEntry("vb-confirm-merge-side")
	entry.CommitSHA = buggy
	entry.FileContext = eval.FileContext{Path: "tool.go", Excerpt: "os.Chdir(name)"}
	entry.ComparatorFinding.File = "tool.go"
	entry.ComparatorFinding.Line = 5
	_, datasetDir := confirmDataset(t, entry)
	status := runConfirm([]string{"--id", "vb-confirm-merge-side", "--git-dir", dir, "--dataset", datasetDir})
	if status != 1 {
		t.Fatalf("confirm exit = %d; want 1: a commit whose only relation is the merge's second parent must not confirm", status)
	}
}

func TestConfirmAcceptsAbbreviatedEntryCommitSha(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "--initial-branch=trunk")
	write := func(content, message string) string {
		if err := os.WriteFile(filepath.Join(dir, "tool.go"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "add", "-A")
		gitRun(t, dir, "commit", "-m", message)
		return strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	}
	write("package main\n\nfunc dummy() {\n\tos.Chdir(name)\n}\n", "buggy")
	buggy := strings.TrimSpace(gitRun(t, dir, "rev-parse", "HEAD"))
	write("package main\n\nfunc dummy() {\n\tif err := os.Chdir(name); err != nil {\n\t\treturn err\n\t}\n}\n", "fix")

	entry := cliEntry("vb-confirm-short-sha")
	entry.CommitSHA = buggy[:7]
	entry.FileContext = eval.FileContext{Path: "tool.go", Excerpt: "os.Chdir(name)"}
	entry.ComparatorFinding.File = "tool.go"
	entry.ComparatorFinding.Line = 4
	_, datasetDir := confirmDataset(t, entry)
	status := runConfirm([]string{"--id", "vb-confirm-short-sha", "--git-dir", dir, "--dataset", datasetDir})
	if status != 0 {
		t.Fatalf("confirm exit = %d; want 0: an abbreviated entry commit sha must resolve and confirm", status)
	}
}

func TestReplayReportTightensExistingFileMode(t *testing.T) {
	server := analyzeFake(t, "tool/main.go", 3)
	entry := cliEntry("vb-replay-mode")
	entry.Status = eval.StatusConfirmed
	confirmedAt := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	entry.ConfirmedAt = &confirmedAt
	entry.ConfirmedBy = "test"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func dummy() {}"}
	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(entry); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(reportPath, []byte("stale report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// WriteFile applies the umask, so set the loose starting mode
	// explicitly: the test must verify that replay tightens it.
	if err := os.Chmod(reportPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", server.URL, "--out", reportPath}); status != 0 {
		t.Fatalf("replay exit = %d", status)
	}
	info, err := os.Stat(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("report mode = %o; want 600 (a reused report path must not keep a looser mode)", info.Mode().Perm())
	}
}

func TestReplayMappedLineOutranksLinearOffset(t *testing.T) {
	entry := cliEntry("vb-replay-seed-mapped-first")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -10,3 +10,3 @@\n alpha\n beta\n gamma\n" +
		"@@ -500,4 +500,4 @@\n ctx1\n ctx2\n ctx3\n ctx4"
	entry.FileContext = eval.FileContext{
		Path:    "ts-tool/main.ts",
		Excerpt: "alpha\nbeta\ngamma\nctx1\nctx2\nctx3\nctx4",
	}
	entry.ComparatorFinding.Line = 10

	lineMap, _ := seedExcerptLineMap(entry.DiffHunk, entry.FileContext.Excerpt)
	if got := lineMap[5]; got != 502 {
		t.Fatalf("excerpt line 6 must map to file line 502, got %d", got)
	}
	// The linear offset (excerpt starts at 10) puts this finding on line 14,
	// inside the window around line 10; its mapped line is 502, far away.
	spliced := []ReviewFinding{{File: "ts-tool/main.ts", Line: 6, Severity: "medium", Title: "unrelated context"}}
	if _, ok := matchFinding(spliced, entry); ok {
		t.Fatal("a mapped line must be compared at its mapped coordinate, never at the linear estimate")
	}
	onChange := []ReviewFinding{{File: "ts-tool/main.ts", Line: 6, Severity: "medium", Title: "same line, near the real change"}, {File: "ts-tool/main.ts", Line: 2, Severity: "medium", Title: "first hunk change"}}
	if _, ok := matchFinding(onChange, entry); !ok {
		t.Fatal("the second finding sits on the first hunk's change and must count")
	}
}

func TestReplaySeedMapRequiresAThreeLineRun(t *testing.T) {
	entry := cliEntry("vb-replay-seed-short-run")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -40,4 +40,4 @@\n x\n y\n q\n r"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "x\ny\nz\nw\nv"}
	entry.ComparatorFinding.Line = 40

	if lineMap, _ := seedExcerptLineMap(entry.DiffHunk, entry.FileContext.Excerpt); lineMap != nil {
		t.Fatalf("a two-line coincidence must not place a longer excerpt, got map %v", lineMap)
	}
}

func TestReplayTrustsSplicedMapWithoutLinearStart(t *testing.T) {
	entry := cliEntry("vb-replay-seed-spliced-no-start")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	// The first hunk holds the excerpt's head but diverges on its fourth
	// line, so no single offset can place the excerpt; the continuation in
	// the second hunk is reachable through the per-line map alone.
	entry.DiffHunk = "@@ -10,4 +10,4 @@\n x\n y\n z\n q\n" +
		"@@ -500,8 +500,8 @@\n w\n a\n b\n-ccc\n+ddd\n e\n f\n g\n h"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "x\ny\nz\nw\na\nb\nccc\ne\nf\ng\nh"}
	entry.ComparatorFinding.Line = 503
	if got := replayStartLine(entry); got != 0 {
		t.Fatalf("a spliced excerpt with a divergent first fragment has no linear start, got %d", got)
	}
	lineMap, changed, spans := seedExcerptLineMapSpans(entry.DiffHunk, entry.FileContext.Excerpt)
	if spans != 2 {
		t.Fatalf("map spans = %d; want 2 hunks", spans)
	}
	if got := lineMap[6]; got != 503 || !changed[503] {
		t.Fatalf("excerpt line 7 = %d changed=%v; want file line 503 marked changed", got, changed[503])
	}

	onRemovedLine := []ReviewFinding{{File: "ts-tool/main.ts", Line: 7, Severity: "high", Title: "dropped validation"}}
	if _, ok := matchFinding(onRemovedLine, entry); !ok {
		t.Fatal("a map spanning two hunks must be trusted even when the excerpt has no linear start")
	}
	unmapped := []ReviewFinding{{File: "ts-tool/main.ts", Line: 19, Severity: "medium", Title: "past the excerpt"}}
	if _, ok := matchFinding(unmapped, entry); ok {
		t.Fatal("a finding past the excerpt's last mapped line must miss")
	}
}

func TestReplayExcerptStartIgnoresTerminalNewline(t *testing.T) {
	// The pipeline's excerpt ends with a newline; the empty element it leaves
	// after Split must not count towards the run a hunk has to hold.
	diff := "@@ -80,3 +80,4 @@\n import os\n+import sys\n def main():\n     pass"
	start, ok := excerptStartLine(diff, "import os\ndef main():\n")
	if !ok || start != 80 {
		t.Fatalf("start = %d (ok=%v); want 80 with the terminal newline ignored", start, ok)
	}
}

func TestReplayPrefersUniqueCompletePlacement(t *testing.T) {
	entry := cliEntry("vb-replay-seed-complete-placement")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	// The excerpt appears in full in the second hunk; the first hunk shares
	// only its first three lines. The complete placement is the real
	// position and must not be dragged to Line 80 by the coincidence.
	entry.DiffHunk = "@@ -80,14 +80,14 @@\n a\n b\n c\n q\n r\n s\n t\n u\n v\n w\n x\n y\n z\n-old\n+new\n" +
		"@@ -500,6 +500,6 @@\n-a\n+b\n b\n c\n d\n e\n f"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "a\nb\nc\nd\ne\nf"}
	entry.ComparatorFinding.Line = 500
	if start, ok := completeExcerptStart(entry.DiffHunk, entry.FileContext.Excerpt); !ok || start != 500 {
		t.Fatalf("complete placement = %d (ok=%v); want 500", start, ok)
	}
	findings := []ReviewFinding{{File: "ts-tool/main.ts", Line: 1, Severity: "high", Title: "dropped check"}}
	if _, ok := matchFinding(findings, entry); !ok {
		t.Fatal("the unique complete placement must place excerpt line 1 at file line 500")
	}
}

func TestReplayCompletePlacementKeepsChangedLines(t *testing.T) {
	entry := cliEntry("vb-replay-seed-complete-changed")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	// The whole excerpt sits at 80 and the defect line at 89 is outside the
	// replay window of the recorded line, so only the changed-line set can
	// place the finding.
	entry.DiffHunk = "@@ -80,20 +80,20 @@\n a\n b\n c\n d\n e\n f\n g\n h\n i\n-j\n+J\n k\n l\n m\n n\n o\n p\n q\n r\n s\n t"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\nm\nn\no\np\nq\nr\ns\nt"}
	entry.ComparatorFinding.Line = 80
	findings := []ReviewFinding{{File: "ts-tool/main.ts", Line: 10, Severity: "high", Title: "dropped guard"}}
	if _, ok := matchFinding(findings, entry); !ok {
		t.Fatal("a complete placement must still count a finding on a changed line outside the window")
	}
}

func TestReplayCompletePlacementRecomputesOffset(t *testing.T) {
	entry := cliEntry("vb-replay-seed-complete-offset")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	// Two hunks open with a three-line coincidence, so no linear start is
	// agreed; the complete placement in the third hunk must set the offset
	// to its own line, not leave it at line one.
	entry.DiffHunk = "@@ -80,3 +80,3 @@\n a\n b\n c\n" +
		"@@ -200,3 +200,3 @@\n a\n b\n c\n" +
		"@@ -500,6 +500,6 @@\n a\n b\n c\n d\n e\n f"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "a\nb\nc\nd\ne\nf"}
	entry.ComparatorFinding.Line = 500
	if got := replayStartLine(entry); got != 0 {
		t.Fatalf("replayStartLine = %d; want 0 for ambiguous partial starts", got)
	}
	findings := []ReviewFinding{{File: "ts-tool/main.ts", Line: 1, Severity: "high", Title: "dropped check"}}
	if _, ok := matchFinding(findings, entry); !ok {
		t.Fatal("the complete placement must set the offset to line 500")
	}
}

func TestReplayAmbiguousPlacementIgnoresChangedLineAnchors(t *testing.T) {
	entry := cliEntry("vb-replay-seed-ambiguous-anchors")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	// The whole excerpt sits unchanged at line 10 and again at line 200 with
	// the same line changed, so nothing says which placement is real. A
	// finding numbered from the excerpt cannot borrow the absolute line 10
	// from the changed-line set: the number means something different in each
	// placement.
	block := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl"
	entry.DiffHunk = "@@ -10,12 +10,12 @@\n-a\n+A\n b\n c\n d\n e\n f\n g\n h\n i\n j\n k\n l\n" +
		"@@ -200,12 +200,12 @@\n-a\n+A\n b\n c\n d\n e\n f\n g\n h\n i\n j\n k\n l"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: block}
	entry.ComparatorFinding.Line = 200
	if _, ok := completeExcerptStart(entry.DiffHunk, entry.FileContext.Excerpt); ok {
		t.Fatal("fixture must leave the excerpt ambiguous between two complete placements")
	}
	if got := replayStartLine(entry); got != 0 {
		t.Fatalf("replayStartLine = %d; want 0 for two complete placements", got)
	}
	if _, _, spans := seedExcerptLineMapSpans(entry.DiffHunk, entry.FileContext.Excerpt); spans != 1 {
		t.Fatalf("map spans = %d; want 1 so the linear fallback decides", spans)
	}
	findings := []ReviewFinding{{File: "ts-tool/main.ts", Line: 10, Severity: "high", Title: "dropped guard"}}
	if _, ok := matchFinding(findings, entry); ok {
		t.Fatal("an unplaced finding must not match a changed line borrowed from an absolute anchor")
	}
	recorded := []ReviewFinding{{File: "ts-tool/main.ts", Line: 200, Severity: "high", Title: "dropped guard"}}
	if _, ok := matchFinding(recorded, entry); !ok {
		t.Fatal("the recorded line stays authoritative when the placement is unknown")
	}
}

func TestReplaySplicedMapScalesOnRepeatedLines(t *testing.T) {
	// A long run of identical lines made the longest-run scan quadratic
	// once the break-on-first-match was removed: 20,000 lines took about
	// 2.6s. The scan must stop as soon as no later run can be longer.
	const n = 20000
	lines := make([]string, n)
	for i := range lines {
		lines[i] = "x"
	}
	hunk := fmt.Sprintf("@@ -1,%d +1,%d @@\n ", n, n) + strings.Join(lines, "\n ")
	started := time.Now()
	lineMap, _, _ := seedExcerptLineMapSpans(hunk, strings.Join(lines, "\n"))
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("mapping %d identical lines took %s; the scan must stop when no longer run is possible", n, elapsed)
	}
	if lineMap[0] != 1 || lineMap[n-1] != n {
		t.Fatalf("map ends = %d..%d; want 1..%d", lineMap[0], lineMap[n-1], n)
	}
	// The complete-placement scan must stop once the excerpt is ambiguous:
	// two overlapping placements settle it, and scanning the rest of a long
	// repeated hunk would be quadratic.
	longHunk := fmt.Sprintf("@@ -1,%d +1,%d @@\n ", 2*n, 2*n) + strings.Join(append(append([]string{}, lines...), lines...), "\n ")
	started = time.Now()
	if _, ok := completeExcerptStart(longHunk, strings.Join(lines, "\n")); ok {
		t.Fatal("a repeated excerpt has no unique complete placement")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("complete-placement scan over %d repeated lines took %s; it must stop at the second placement", 2*n, elapsed)
	}
}

func TestReplaySplicedMapPrefersLongestRun(t *testing.T) {
	entry := cliEntry("vb-replay-seed-longest-run")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	// The excerpt's head appears twice in the first hunk: once as a bare
	// three-line coincidence and once as the real six-line fragment. The
	// mapper must take the longer run or every later line lands one hunk
	// too early.
	entry.DiffHunk = "@@ -1,11 +1,12 @@\n a\n b\n c\n q\n a\n b\n c\n-d\n+e\n e\n f\n tail\n" +
		"@@ -500,11 +500,11 @@\n d\n e\n f\n g\n h\n i\n j\n k\n l\n m\n-n\n+o"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "a\nb\nc\nd\ne\nf\ng\nh\ni"}
	entry.ComparatorFinding.Line = 8
	lineMap, _, spans := seedExcerptLineMapSpans(entry.DiffHunk, entry.FileContext.Excerpt)
	if spans != 2 {
		t.Fatalf("map spans = %d; want 2 hunks", spans)
	}
	if got := lineMap[3]; got != 8 {
		t.Fatalf("excerpt line 4 = %d; want 8 from the longest run, not 500 from the first three-line coincidence", got)
	}
	if got := lineMap[8]; got != 505 {
		t.Fatalf("excerpt line 9 = %d; want 505", got)
	}
	findings := []ReviewFinding{{File: "ts-tool/main.ts", Line: 4, Severity: "high", Title: "dropped close"}}
	if _, ok := matchFinding(findings, entry); !ok {
		t.Fatal("the longest run must place the finding at the removed line")
	}
}

func TestReplayExcerptStartRejectsOneLineHunkInLongExcerpt(t *testing.T) {
	// A full-file seed can open with a common line; one such line in a hunk
	// is not enough to place the whole excerpt at that hunk.
	diff := "@@ -80 +80 @@\n-import os"
	if start, ok := excerptStartLine(diff, "import os\nimport sys\ndef main():\n    pass"); ok {
		t.Fatalf("a one-line hunk placed a four-line excerpt at %d; want rejection", start)
	}
}

func TestReplayHunkStartRejectsOneLineShortExcerpt(t *testing.T) {
	// need = min(replayExcerptRun, total) must still be two for a two-line
	// excerpt: a hunk holding one of its lines cannot place it.
	hunk := diffHunk{start: 80, lines: []string{"import os"}}
	if start, ok := hunkExcerptStart(hunk, []string{"import os", "import sys"}, 0, 2); ok {
		t.Fatalf("a one-line hunk placed a two-line excerpt at %d; want rejection", start)
	}
}

func TestReplayHunkStartIgnoresShortSuffixCoincidence(t *testing.T) {
	hunk := diffHunk{start: 80, lines: []string{"import os"}}
	if start, ok := hunkExcerptStart(hunk, []string{"import os"}, 3, 4); ok {
		t.Fatalf("a one-line coincidence cannot place a four-line excerpt, got start %d", start)
	}
	if _, ok := hunkExcerptStart(hunk, []string{"import os"}, 0, 1); !ok {
		t.Fatal("a one-line excerpt must still be placed by its only line")
	}
}
