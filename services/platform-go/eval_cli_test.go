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
	// Seed imports keep the commit diff but drop start_line: the excerpt is
	// cut from the pre-image, so the first hunk recovers its file offset.
	seed := cliEntry("vb-replay-hunk")
	seed.Status = eval.StatusConfirmed
	seed.ConfirmedAt = &time.Time{}
	seed.ConfirmedBy = "test"
	seed.DiffHunk = "@@ -700,11 +700,12 @@ impl ArgMatches {\n" +
		" let res = self.is_present();\n" +
		" let fixed = res;\n" +
		" let patterns = [];\n" +
		" let builder = Builder::new();\n" +
		" let joined = patterns.join(\"|\");\n" +
		" let joined2 = joined.clone();\n" +
		" let joined3 = joined2.clone();\n" +
		" let joined4 = joined3.clone();\n" +
		" let joined5 = joined4.clone();\n" +
		" let joined6 = joined5.clone();\n" +
		"-let built = builder.build(&joined6);\n" +
		"+let built = builder.build(&joined6)?;\n"
	seed.FileContext = eval.FileContext{
		Path:    "tool/main.go",
		Excerpt: "let res = self.is_present();\nlet fixed = res;\nlet patterns = [];\nlet builder = Builder::new();\nlet joined = patterns.join(\"|\");\nlet joined2 = joined.clone();\nlet joined3 = joined2.clone();\nlet joined4 = joined3.clone();\nlet joined5 = joined4.clone();\nlet joined6 = joined5.clone();\nlet built = builder.build(&joined6);\n",
	}
	seed.ComparatorFinding.Line = 710
	// A seed entry may record the first hunk line while the defect sits on a
	// later line the diff changes; a finding there is still a hit.
	changed := cliEntry("vb-replay-diff")
	changed.Status = eval.StatusConfirmed
	changed.ConfirmedAt = &time.Time{}
	changed.ConfirmedBy = "test"
	changed.DiffHunk = "@@ -492,11 +492,12 @@\n" +
		" alpha\n beta\n gamma\n eps\n zeta\n eta\n theta\n iota\n kappa\n lambda\n" +
		"-delta\n+delta2\n"
	changed.FileContext = eval.FileContext{
		Path:    "tool/main.go",
		Excerpt: "alpha\nbeta\ngamma\neps\nzeta\neta\ntheta\niota\nkappa\nlambda\ndelta\n",
	}
	changed.ComparatorFinding.Line = 492

	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []eval.Entry{absolute, relative, seed, changed} {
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
	if verdicts["vb-replay-hunk"] != ReplayVerdictCaught {
		t.Fatalf("hunk-recovered entry verdict = %q; want caught (excerpt line 11 = file line 710)", verdicts["vb-replay-hunk"])
	}
	if verdicts["vb-replay-diff"] != ReplayVerdictCaught {
		t.Fatalf("changed-line entry verdict = %q; want caught (excerpt line 11 = file line 502, diff removes line 498)", verdicts["vb-replay-diff"])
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

func TestReplayIgnoresRemovedLinesForRecordedEntries(t *testing.T) {
	// A recorded entry stores the reviewed head, where the hunk's removed lines
	// are numbered on the base side; the comparator's comment line is the
	// defect. A finding on the removed line must not be credited from that
	// fallback, which exists for seed imports whose comparator may be the hunk
	// line. Findings near the comparator line still count.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		line := 19 // excerpt line 19 = head line 118, the comparator's line
		if strings.Contains(job.JobID, "removed") {
			line = 1 // excerpt line 1 = head line 100, the removed base line
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id": job.JobID, "status": "completed", "model_status": "reviewed",
			"findings": []any{map[string]any{
				"severity": "high", "file": "tool/main.go", "line": line,
				"title": "dummy defect", "evidence": "e", "validated": false,
			}},
		})
	}))
	t.Cleanup(server.Close)

	hunk := "@@ -100,20 +100,20 @@\n" +
		"-    handle(&readme_path)?\n" +
		"+    handle(&readme_entry)?\n" +
		strings.Repeat("    context\n", 19)
	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"vb-replay-removed", "vb-replay-comparator"} {
		entry := cliEntry(id)
		entry.Status = eval.StatusConfirmed
		entry.ConfirmedAt = &time.Time{}
		entry.ConfirmedBy = "test"
		entry.DiffHunk = hunk
		entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func dummy() {}", StartLine: 100}
		entry.ComparatorFinding.Line = 118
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
	if verdicts["vb-replay-removed"] != ReplayVerdictMissed {
		t.Fatalf("removed-line entry verdict = %q; want missed (head line 100 is 18 lines from the recorded defect at 118)", verdicts["vb-replay-removed"])
	}
	if verdicts["vb-replay-comparator"] != ReplayVerdictCaught {
		t.Fatalf("comparator entry verdict = %q; want caught (excerpt line 19 = head line 118)", verdicts["vb-replay-comparator"])
	}
}

func TestMatchFindingDoesNotSlideFindingsPastTheLineMap(t *testing.T) {
	// When the excerpt maps to the diff hunks, coordinates are trusted exactly
	// as far as the map goes. A finding past its end sits in lines the map
	// never validated, so it must not be slid onto the first-hunk offset: with
	// the hunk at line 100, excerpt line 5 would land on 104 and match the
	// comparator at 100, though excerpt line 5 is past the three mapped lines
	// and its own coordinate (5) is nowhere near the defect.
	entry := cliEntry("vb-replay-past-map")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -100,3 +100,3 @@\n" +
		" alpha\n" +
		"-beta\n" +
		"+BETA\n" +
		" gamma\n"
	entry.FileContext = eval.FileContext{
		Path:    "tool/main.go",
		Excerpt: "alpha\nbeta\ngamma\n",
	}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 100, Text: "defect"}

	mapped, ok := matchFinding([]ReviewFinding{
		{Severity: "high", File: "tool/main.go", Line: 1, Title: "mapped"},
	}, entry)
	if !ok || mapped.Title != "mapped" {
		t.Fatalf("matchFinding(mapped) = (%v, %v); want the mapped finding caught", mapped, ok)
	}
	if matched, matchedOK := matchFinding([]ReviewFinding{
		{Severity: "medium", File: "tool/main.go", Line: 5, Title: "past the map"},
	}, entry); matchedOK {
		t.Fatalf("matchFinding(past the map) = (%v, %v); want no match", matched, matchedOK)
	}

	// An unmapped finding keeps a raw excerpt line that can collide with the
	// comparator by accident: in a 100-line excerpt whose map covers only the
	// first three lines, excerpt line 100 names different file content than
	// comparator line 100 and must not be credited.
	collision := cliEntry("vb-replay-raw-collision")
	collision.Kind = eval.KindSeedFixture
	collision.Status = eval.StatusConfirmed
	collision.DiffHunk = entry.DiffHunk
	filler := make([]string, 0, 100)
	filler = append(filler, "alpha", "beta", "gamma")
	for i := 4; i <= 100; i++ {
		filler = append(filler, fmt.Sprintf("filler-%d", i))
	}
	collision.FileContext = eval.FileContext{
		Path:    "tool/main.go",
		Excerpt: strings.Join(filler, "\n") + "\n",
	}
	collision.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 100, Text: "defect"}
	if matched, matchedOK := matchFinding([]ReviewFinding{
		{Severity: "medium", File: "tool/main.go", Line: 100, Title: "raw collision"},
	}, collision); matchedOK {
		t.Fatalf("matchFinding(raw collision) = (%v, %v); want no match", matched, matchedOK)
	}

	// A comparator of zero means the defect is not line-anchored, so any
	// finding in the file still matches even when its line is unmapped.
	fileOnly := collision
	fileOnly.ComparatorFinding.Line = 0
	if matched, matchedOK := matchFinding([]ReviewFinding{
		{Severity: "medium", File: "tool/main.go", Line: 100, Title: "file-only"},
	}, fileOnly); !matchedOK {
		t.Fatalf("matchFinding(file-only) = (%v, %v); want the unmapped finding caught", matched, matchedOK)
	}
}

func TestMatchFindingDoesNotCreditUnverifiedSuffixLines(t *testing.T) {
	// A start line of 1 is also the fallback when recovery fails (a first hunk
	// with fewer than three old-side lines), so the excerpt's raw line numbers
	// are not file coordinates. A finding past the two-line map must not be
	// credited against an anchor five lines away.
	entry := cliEntry("vb-replay-unverified-suffix")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -10,2 +10,2 @@\n alpha\n-beta\n+BETA\n"
	entry.FileContext = eval.FileContext{
		Path:    "tool/main.go",
		Excerpt: "alpha\nbeta\nline3\nline4\nline5\nline6\nline7\nline8\nline9\nline10\n",
	}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 11, Text: "defect"}
	if matched, matchedOK := matchFinding([]ReviewFinding{
		{Severity: "medium", File: "tool/main.go", Line: 10, Title: "raw suffix"},
	}, entry); matchedOK {
		t.Fatalf("matchFinding(unverified suffix) = (%v, %v); want no match", matched, matchedOK)
	}
}

func TestMatchFindingKeepsAbsoluteExcerptLinesPastTheMap(t *testing.T) {
	// The excerpt starts at file line 1, so its lines already are file
	// coordinates; the opening hunk maps only the first three lines. A
	// finding farther down the intact excerpt must still be compared against
	// its comparator line instead of being skipped for sitting past the map.
	entry := cliEntry("vb-replay-absolute-past-map")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -1,3 +1,4 @@\n alpha\n beta\n gamma\n+delta\n"
	entry.FileContext = eval.FileContext{
		Path:    "tool/main.go",
		Excerpt: "alpha\nbeta\ngamma\nline4\nline5\nline6\nline7\nline8\nline9\nline10\n",
	}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 10, Text: "defect"}
	if matched, matchedOK := matchFinding([]ReviewFinding{
		{Severity: "medium", File: "tool/main.go", Line: 10, Title: "defect"},
	}, entry); !matchedOK {
		t.Fatalf("matchFinding(absolute excerpt) = (%v, %v); want the line-10 finding caught", matched, matchedOK)
	}
}

func TestMatchFindingKeepsFullFileLinesWithShortOpeningHunk(t *testing.T) {
	// A full-file excerpt whose opening hunk covers only two old-side lines
	// still proves it starts at file line 1: the hunk has no earlier position
	// to sit at. The map then covers just those two lines, and raw excerpt
	// lines past it remain file coordinates, so a line-10 finding must be
	// credited instead of skipped as unmapped.
	entry := cliEntry("vb-replay-short-opening-hunk")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -1,2 +1,2 @@\n alpha\n-beta\n+BETA\n"
	entry.FileContext = eval.FileContext{
		Path:    "tool/main.go",
		Excerpt: "alpha\nbeta\nline3\nline4\nline5\nline6\nline7\nline8\nline9\nline10\n",
	}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 10, Text: "defect"}
	if matched, matchedOK := matchFinding([]ReviewFinding{
		{Severity: "medium", File: "tool/main.go", Line: 10, Title: "defect"},
	}, entry); !matchedOK {
		t.Fatalf("matchFinding(short opening hunk) = (%v, %v); want the line-10 finding caught", matched, matchedOK)
	}
}
