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

// seedFixtureDiff builds a two-hunk, two-file unidiff whose pre-fix side is
// what a seed fixture's excerpt stores.
var seedFixtureDiff = strings.Join([]string{
	"diff --git a/svc/handler.go b/svc/handler.go",
	"index 111..222 100644",
	"--- a/svc/handler.go",
	"+++ b/svc/handler.go",
	"@@ -25,4 +25,5 @@ func handler() {",
	" \tbefore()",
	"-\tignored := doWork()",
	"+\tgot, err := doWork()",
	" \tafter()",
	" }",
	"diff --git a/other/util.go b/other/util.go",
	"index 333..444 100644",
	"--- a/other/util.go",
	"+++ b/other/util.go",
	"@@ -60,3 +61,4 @@ func other() {",
	" \talpha()",
	"+\tbeta()",
	" \tgamma()",
	" }",
}, "\n")

var seedFixtureExcerpt = strings.Join([]string{
	"\tbefore()",
	"\tignored := doWork()",
	"\tafter()",
	"}",
	"\talpha()",
	"\tgamma()",
	"}",
}, "\n")

func TestSeedExcerptLinesMapsPreFixHunksAcrossFiles(t *testing.T) {
	positions, changed, ok := seedExcerptLines(seedFixtureDiff, seedFixtureExcerpt)
	if !ok {
		t.Fatal("a diff with hunks and a matching excerpt must map")
	}
	want := []excerptLine{
		{line: 25, file: "svc/handler.go"},
		{line: 26, file: "svc/handler.go"},
		{line: 27, file: "svc/handler.go"},
		{line: 28, file: "svc/handler.go"},
		{line: 60, file: "other/util.go"},
		{line: 61, file: "other/util.go"},
		{line: 62, file: "other/util.go"},
	}
	if len(positions) != len(want) {
		t.Fatalf("mapped = %v; want %v", positions, want)
	}
	for i, p := range want {
		if positions[i] != p {
			t.Fatalf("mapped[%d] = %v; want %v", i, positions[i], p)
		}
	}
	// The removed line, the old line the replacement sits before, and the
	// second file's inserted line are the three anchors.
	wantChanged := map[excerptLine]bool{
		{line: 26, file: "svc/handler.go"}: true,
		{line: 27, file: "svc/handler.go"}: true,
		{line: 61, file: "other/util.go"}:  true,
	}
	if len(changed) != len(wantChanged) {
		t.Fatalf("changed = %v; want %v", changed, wantChanged)
	}
	for _, anchor := range changed {
		if !wantChanged[anchor] {
			t.Fatalf("changed = %v; unexpected anchor %v", changed, anchor)
		}
	}
}

func TestSeedExcerptLinesKeepsPartialMapWhenExcerptTruncates(t *testing.T) {
	positions, changed, ok := seedExcerptLines(seedFixtureDiff, seedFixtureExcerpt[:20])
	if !ok {
		t.Fatal("a truncated excerpt still maps its aligned prefix")
	}
	if len(positions) != 1 || positions[0] != (excerptLine{line: 25, file: "svc/handler.go"}) {
		t.Fatalf("partial map = %v; want only the first aligned line", positions)
	}
	if len(changed) != 3 {
		t.Fatalf("changed = %v; the anchors do not depend on how much of the excerpt arrived", changed)
	}
	if _, _, ok := seedExcerptLines("", seedFixtureExcerpt); ok {
		t.Fatal("an empty diff must not map")
	}
	if _, _, ok := seedExcerptLines(seedFixtureDiff, ""); ok {
		t.Fatal("an empty excerpt must not map")
	}
	if _, _, ok := seedExcerptLines(seedFixtureDiff, "different text\n"); ok {
		t.Fatal("an excerpt that does not align with the diff must not map")
	}
}

func TestMatchSeedFindingMatchesThroughTheHunkMap(t *testing.T) {
	entry := cliEntry("vb-seed-1")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = seedFixtureDiff
	entry.FileContext = eval.FileContext{Path: "svc/handler.go", Excerpt: seedFixtureExcerpt}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/handler.go", Line: 27, Text: "rls-style subject"}

	finding := func(line int) ReviewFinding {
		return ReviewFinding{Severity: "medium", File: "svc/handler.go", Line: line, Title: "discarded error", Evidence: "ignored := doWork()"}
	}
	matched, ok := matchSeedFinding([]ReviewFinding{finding(2)}, entry)
	if !ok {
		t.Fatal("finding on excerpt line 2 (file line 26, a line the fix removed) must match")
	}
	if matched.Line != 2 {
		t.Fatalf("matched.Line = %d; want 2 (the excerpt line the model saw)", matched.Line)
	}
	if _, ok := matchSeedFinding([]ReviewFinding{finding(99)}, entry); ok {
		t.Fatal("a finding past the mapped excerpt must not match")
	}
	if _, ok := matchSeedFinding([]ReviewFinding{finding(0)}, entry); !ok {
		t.Fatal("a finding without a line number still points at the excerpt's file")
	}
	otherFile := finding(2)
	otherFile.File = "elsewhere/other.go"
	if _, ok := matchSeedFinding([]ReviewFinding{otherFile}, entry); ok {
		t.Fatal("a finding on another file must not match")
	}

	// A finding whose mapped line belongs to the diff's other file does not
	// match an entry that claims the first file.
	crossFile := finding(6)
	crossFile.File = "other/util.go"
	if _, ok := matchSeedFinding([]ReviewFinding{crossFile}, entry); ok {
		t.Fatal("a finding on the second hunk's file must not match the first file's entry")
	}
}

func TestReplayCatchesSeedFindingThroughTheHunkMap(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id": job.JobID, "status": "completed", "model_status": "reviewed",
			"findings": []any{map[string]any{
				"severity": "medium", "file": "svc/handler.go", "line": 2,
				"title": "discarded error", "evidence": "e", "validated": false,
			}},
		})
	}))
	t.Cleanup(server.Close)

	entry := cliEntry("vb-replay-seed")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	confirmedAt := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	entry.ConfirmedAt = &confirmedAt
	entry.ConfirmedBy = "test"
	entry.DiffHunk = seedFixtureDiff
	entry.FileContext = eval.FileContext{Path: "svc/handler.go", Excerpt: seedFixtureExcerpt}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/handler.go", Line: 27, Text: "subject"}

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
	if len(report.Entries) != 1 || report.Entries[0].Verdict != ReplayVerdictCaught {
		t.Fatalf("seed verdict = %#v; want caught through the hunk map", report.Entries)
	}
	if report.Entries[0].Finding.Line != 2 {
		t.Fatalf("reported finding line = %d; want 2", report.Entries[0].Finding.Line)
	}
}

func TestSeedExcerptLinesKeepsBlankSeparatorPositions(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/svc/join.go b/svc/join.go",
		"index 1111111..2222222 100644",
		"--- a/svc/join.go",
		"+++ b/svc/join.go",
		"@@ -10,4 +10,5 @@ func join() {",
		" alpha",
		"-beta",
		"+betaTwo",
		" gamma",
		" delta",
	}, "\n")
	excerpt := strings.Join([]string{"alpha", "", "beta", "gamma", "delta"}, "\n")

	positions, changed, ok := seedExcerptLines(diff, excerpt)
	if !ok {
		t.Fatal("a hunk whose excerpt carries a blank separator line must still map")
	}
	wantPositions := []excerptLine{
		{line: 10, file: "svc/join.go"},
		{},
		{line: 11, file: "svc/join.go"},
		{line: 12, file: "svc/join.go"},
		{line: 13, file: "svc/join.go"},
	}
	if len(positions) != len(wantPositions) {
		t.Fatalf("mapped = %v; want %v (one entry per excerpt line keeps finding indexes aligned)", positions, wantPositions)
	}
	for i, want := range wantPositions {
		if positions[i] != want {
			t.Fatalf("mapped[%d] = %v; want %v", i, positions[i], want)
		}
	}
	if len(changed) != 2 || changed[0].line != 11 || changed[1].line != 12 {
		t.Fatalf("changed = %v; want the removed line 11 and the insertion point 12", changed)
	}
}

func TestSeedExcerptLinesTreatsHunkHeaderLikeRemovedLine(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/svc/shout.go b/svc/shout.go",
		"index 3333333..4444444 100644",
		"--- a/svc/shout.go",
		"+++ b/svc/shout.go",
		"@@ -40,3 +40,3 @@ func shout() {",
		" keep",
		"--- header like line",
		"+++ replaced",
		" tail",
	}, "\n")
	excerpt := strings.Join([]string{"keep", "-- header like line", "tail"}, "\n")

	positions, changed, ok := seedExcerptLines(diff, excerpt)
	if !ok {
		t.Fatal("a removed line whose text starts with -- must still map")
	}
	wantPositions := []excerptLine{
		{line: 40, file: "svc/shout.go"},
		{line: 41, file: "svc/shout.go"},
		{line: 42, file: "svc/shout.go"},
	}
	if len(positions) != len(wantPositions) {
		t.Fatalf("mapped = %v; want %v", positions, wantPositions)
	}
	for i, want := range wantPositions {
		if positions[i] != want {
			t.Fatalf("mapped[%d] = %v; want %v (a body line that starts with --- is a removed line, not a file header)", i, positions[i], want)
		}
	}
	if len(changed) != 2 || changed[0].line != 41 || changed[1].line != 42 {
		t.Fatalf("changed = %v; want the removed line 41 and the insertion point 42", changed)
	}
}

func TestMatchSeedFindingIgnoresUnmappedExcerptLines(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/svc/split.go b/svc/split.go",
		"index 5555555..6666666 100644",
		"--- a/svc/split.go",
		"+++ b/svc/split.go",
		"@@ -25,1 +25,1 @@",
		"-oldA",
		"+newA",
		"@@ -80,1 +80,1 @@",
		"-oldB",
		"+newB",
	}, "\n")
	excerpt := strings.Join([]string{"oldA", "", "oldB"}, "\n")

	entry := cliEntry("vb-seed-unmapped")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/split.go", Excerpt: excerpt}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/split.go", Line: 25, Text: "split subject"}

	finding := func(line int) ReviewFinding {
		return ReviewFinding{Severity: "medium", File: "svc/split.go", Line: line, Title: "spliced", Evidence: "oldA"}
	}
	if _, ok := matchSeedFinding([]ReviewFinding{finding(2)}, entry); ok {
		t.Fatal("a finding on the blank separator line has no file line and must not match")
	}
	for _, line := range []int{1, 3} {
		if _, ok := matchSeedFinding([]ReviewFinding{finding(line)}, entry); !ok {
			t.Fatalf("a finding on excerpt line %d maps to a changed line and must match", line)
		}
	}
}

func TestMatchFindingDoesNotFallBackToComparatorWindowForSeedPlaceholders(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/svc/split.go b/svc/split.go",
		"index 5555555..6666666 100644",
		"--- a/svc/split.go",
		"+++ b/svc/split.go",
		"@@ -1,1 +1,1 @@",
		"-oldA",
		"+newA",
		"@@ -80,1 +80,1 @@",
		"-oldB",
		"+newB",
	}, "\n")
	excerpt := strings.Join([]string{"oldA", "", "oldB"}, "\n")

	entry := cliEntry("vb-seed-placeholder-fallback")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/split.go", Excerpt: excerpt}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/split.go", Line: 1, Text: "split subject"}

	finding := func(line int) ReviewFinding {
		return ReviewFinding{Severity: "medium", File: "svc/split.go", Line: line, Title: "spliced", Evidence: "oldA"}
	}
	// Excerpt line 2 is the blank separator: it has no file line, and the
	// comparator line (1) sits inside the replay window, so the generic
	// comparison would wrongly accept it.
	if _, ok := matchFinding([]ReviewFinding{finding(2)}, entry); ok {
		t.Fatal("a finding on the blank separator must not reach the comparator window and count as caught")
	}
	for _, line := range []int{1, 3} {
		if _, ok := matchFinding([]ReviewFinding{finding(line)}, entry); !ok {
			t.Fatalf("a finding on excerpt line %d maps to a changed line and must be caught", line)
		}
	}
}

func TestMatchFindingKeepsOffsetTranslationForLocatedSeedExcerpt(t *testing.T) {
	// The hunk text does not align with the excerpt, so the hunk walk fails
	// and only FileContext.StartLine can place a finding. The documented
	// contract translates excerpt line 12 of a start_line=90 excerpt to file
	// line 101, which is the comparator line.
	diff := strings.Join([]string{
		"diff --git a/svc/located.go b/svc/located.go",
		"index 7777777..8888888 100644",
		"--- a/svc/located.go",
		"+++ b/svc/located.go",
		"@@ -25,2 +25,2 @@",
		"-alpha := 1",
		"+alpha := 2",
		" beta := 3",
	}, "\n")
	excerpt := strings.Join([]string{
		"oldA",
		"oldB",
		"oldC",
		"oldD",
		"oldE",
		"oldF",
		"oldG",
		"oldH",
		"oldI",
		"oldJ",
		"oldK",
		"oldL",
	}, "\n")

	entry := cliEntry("vb-seed-located")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/located.go", Excerpt: excerpt, StartLine: 90}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/located.go", Line: 101, Text: "located subject"}

	finding := ReviewFinding{Severity: "medium", File: "svc/located.go", Line: 12, Title: "located", Evidence: "oldL"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("a located seed excerpt must translate excerpt line 12 to file line 101 and be caught")
	}

	entry.FileContext.StartLine = 0
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); ok {
		t.Fatal("without StartLine the same finding is unplaced and must not count as caught")
	}
}

func TestMatchFindingPrefersStartLineOverTheHunkMap(t *testing.T) {
	// The hunk aligns with the excerpt, so the map would accept excerpt line
	// 1 through the changed region. The excerpt also carries StartLine 90, and
	// explicit coordinates must decide: line 1 is file line 90, not 101.
	diff := strings.Join([]string{
		"diff --git a/svc/located.go b/svc/located.go",
		"index 9999999..aaaaaaa 100644",
		"--- a/svc/located.go",
		"+++ b/svc/located.go",
		"@@ -1,2 +1,2 @@",
		"-oldA",
		"-oldB",
		"+newA",
		"+newB",
	}, "\n")
	excerpt := strings.Join([]string{
		"oldA", "oldB", "oldC", "oldD", "oldE", "oldF",
		"oldG", "oldH", "oldI", "oldJ", "oldK", "oldL",
	}, "\n")

	entry := cliEntry("vb-seed-located-precedence")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/located.go", Excerpt: excerpt, StartLine: 90}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/located.go", Line: 101, Text: "located subject"}

	finding := func(line int) ReviewFinding {
		return ReviewFinding{Severity: "medium", File: "svc/located.go", Line: line, Title: "located", Evidence: "oldA"}
	}
	if _, ok := matchFinding([]ReviewFinding{finding(1)}, entry); ok {
		t.Fatal("explicit coordinates must win over the hunk map: excerpt line 1 is file line 90, not the comparator line")
	}
	if _, ok := matchFinding([]ReviewFinding{finding(12)}, entry); !ok {
		t.Fatal("excerpt line 12 is file line 101 and must be caught through the explicit coordinates")
	}
}

func TestMatchSeedFindingDecodesQuotedDiffPaths(t *testing.T) {
	// git quotes paths that hold non-ASCII bytes (core.quotePath defaults to
	// true), so the header carries octal escapes inside quotes.
	diff := strings.Join([]string{
		`diff --git "a/caf\303\251.go" "b/caf\303\251.go"`,
		`--- "a/caf\303\251.go"`,
		`+++ "b/caf\303\251.go"`,
		"@@ -1,1 +1,1 @@",
		"-old",
		"+new",
	}, "\n")

	entry := cliEntry("vb-seed-quoted-path")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "café.go", Excerpt: "old"}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "café.go", Line: 1, Text: "quoted subject"}

	finding := ReviewFinding{Severity: "medium", File: "café.go", Line: 1, Title: "quoted", Evidence: "old"}
	if _, ok := matchSeedFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("a quoted non-ASCII path must decode to café.go and match the finding")
	}
}

func TestTrimDiffSideDecodesQuotedPaths(t *testing.T) {
	if got, ok := trimDiffSide(`"a/caf\303\251.go"`, "a/"); !ok || got != "café.go" {
		t.Fatalf("quoted path decoded to %q (ok=%v), want café.go", got, ok)
	}
	if got, ok := trimDiffSide("a/svc/main.go", "a/"); !ok || got != "svc/main.go" {
		t.Fatalf("unquoted path decoded to %q (ok=%v), want svc/main.go", got, ok)
	}
	for _, path := range []string{"/dev/null", `"/dev/null"`, ""} {
		if got, ok := trimDiffSide(path, "a/"); ok {
			t.Fatalf("%q resolved to %q, want no path", path, got)
		}
	}
}

func TestMatchFindingTreatsFirstLineCoordinatesAlike(t *testing.T) {
	// The dataset contract defines StartLine 0 and 1 the same way: numbered
	// from the file's first line. A contiguous excerpt that the hunk map
	// places at file line 1 must therefore match through the comparator
	// window whether it carries 0 or 1.
	diff := strings.Join([]string{
		"diff --git a/svc/first.go b/svc/first.go",
		"index bbbbbbb..ccccccc 100644",
		"--- a/svc/first.go",
		"+++ b/svc/first.go",
		"@@ -1,2 +1,2 @@",
		"-oldA",
		"-oldB",
		"+newA",
		"+newB",
	}, "\n")
	excerpt := "oldA\noldB"
	finding := ReviewFinding{Severity: "medium", File: "svc/first.go", Line: 5, Title: "first", Evidence: "oldB"}

	for _, startLine := range []int{0, 1} {
		entry := cliEntry("vb-seed-first-line")
		entry.Kind = eval.KindSeedFixture
		entry.DiffHunk = diff
		entry.FileContext = eval.FileContext{Path: "svc/first.go", Excerpt: excerpt, StartLine: startLine}
		entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/first.go", Line: 1, Text: "first subject"}
		if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
			t.Fatalf("StartLine %d must match through the comparator window like the other first-line form", startLine)
		}
	}
}

func TestMatchFindingTreatsUnplaceableExcerptAsUnnumbered(t *testing.T) {
	// The hunk text does not align with the excerpt, so nothing places it. A
	// first hunk that starts at line 1 is not evidence that the excerpt's own
	// numbering is file numbering: a stale excerpt would then be compared
	// against the comparator window and match a line it never covered. Only a
	// map that places the excerpt, or an explicit StartLine, may do that.
	diff := strings.Join([]string{
		"diff --git a/svc/first.go b/svc/first.go",
		"--- a/svc/first.go",
		"+++ b/svc/first.go",
		"@@ -1,2 +1,2 @@",
		"-alpha := 1",
		"+alpha := 2",
		" beta := 3",
		"@@ -50,2 +50,2 @@",
		"-gamma := 5",
		"+gamma := 6",
		" delta := 7",
	}, "\n")

	entry := cliEntry("vb-seed-first-line-unplaced")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/first.go", Excerpt: "oldA\noldB", StartLine: 0}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/first.go", Line: 1, Text: "first subject"}

	if seedExcerptStartsAtFirstLine(entry) {
		t.Fatal("an excerpt nothing places must not read as first-line coordinates")
	}
	near := ReviewFinding{Severity: "medium", File: "svc/first.go", Line: 2, Title: "first", Evidence: "oldA"}
	if _, ok := matchFinding([]ReviewFinding{near}, entry); ok {
		t.Fatal("an unplaceable excerpt must not match through the comparator window")
	}
	// StartLine 1 is the explicit form of the same coordinates and still places
	// the excerpt, so the comparator window applies there.
	located := entry
	located.FileContext.StartLine = 1
	if _, ok := matchFinding([]ReviewFinding{near}, located); !ok {
		t.Fatal("an explicit StartLine 1 must still place the excerpt")
	}
}

func TestSeedExcerptStartsAtFirstLineRejectsSplicedMap(t *testing.T) {
	// Both excerpt lines map, but to file lines 1 and 80: the excerpt was cut
	// from two places, so its own numbering is not the file's. Treating zero
	// as first-line coordinates would compare the comparator line with line 80
	// and lose the finding the hunk map places correctly.
	diff := strings.Join([]string{
		"diff --git a/svc/first.go b/svc/first.go",
		"--- a/svc/first.go",
		"+++ b/svc/first.go",
		"@@ -1,1 +1,1 @@",
		"-oldA",
		"+newA",
		"@@ -80,1 +80,1 @@",
		"-oldB",
		"+newB",
	}, "\n")

	entry := cliEntry("vb-seed-spliced-map")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/first.go", Excerpt: "oldA\noldB", StartLine: 0}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/first.go", Line: 1, Text: "spliced"}

	if seedExcerptStartsAtFirstLine(entry) {
		t.Fatal("a map that jumps from line 1 to line 80 must not read as first-line coordinates")
	}
	// The map still places the second excerpt line at file line 80, so a
	// finding there keeps matching through the hunk map.
	placed := ReviewFinding{Severity: "medium", File: "svc/first.go", Line: 2, Title: "spliced", Evidence: "oldB"}
	if _, ok := matchFinding([]ReviewFinding{placed}, entry); !ok {
		t.Fatal("a finding the hunk map places inside a changed region must still match")
	}
	// Line 3 is inside the comparator window around the first hunk start but
	// outside the excerpt, so only the rejected first-line reading reaches it.
	wrong := ReviewFinding{Severity: "medium", File: "svc/first.go", Line: 3, Title: "spliced", Evidence: "oldA"}
	if _, ok := matchFinding([]ReviewFinding{wrong}, entry); ok {
		t.Fatal("a spliced excerpt must not lend its coordinates to a line it does not cover")
	}
}

func TestSeedExcerptStartsAtFirstLineRejectsWhitespaceSpliceSeparator(t *testing.T) {
	// The excerpt splices two hunks with a whitespace-only separator line, so
	// nothing aligns against the hunk text. Its first hunk happens to start at
	// line 1, which is not evidence of first-line numbering.
	diff := strings.Join([]string{
		"diff --git a/svc/first.go b/svc/first.go",
		"--- a/svc/first.go",
		"+++ b/svc/first.go",
		"@@ -1,2 +1,2 @@",
		" header",
		"-oldB",
		"+newB",
		"@@ -80,1 +80,1 @@",
		"-oldC",
		"+newC",
	}, "\n")

	entry := cliEntry("vb-seed-whitespace-splice")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/first.go", Excerpt: "oldB\n \noldC", StartLine: 0}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/first.go", Line: 2, Text: "spliced"}

	if seedExcerptStartsAtFirstLine(entry) {
		t.Fatal("a whitespace-only splice separator leaves the excerpt unnumbered")
	}
	wrong := ReviewFinding{Severity: "medium", File: "svc/first.go", Line: 2, Title: "spliced", Evidence: "oldB"}
	if _, ok := matchFinding([]ReviewFinding{wrong}, entry); ok {
		t.Fatal("an unplaceable spliced excerpt must not match through the comparator window")
	}
}
