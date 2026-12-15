package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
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
					"title": "dummy defect", "evidence": excerptLineText(item.Content, buggyLine), "validated": false,
				}}
			}
		}
		writeJSON(w, http.StatusOK, response)
	}))
	t.Cleanup(server.Close)
	return server
}

// excerptLineText returns the 1-based line of a newline-separated excerpt,
// or "" when the line does not exist. Test fakes use it to quote the cited
// line the way a real model's evidence quotes the code it points at, so the
// findings they emit pass deterministic citation verification.
func excerptLineText(content string, line int) string {
	lines := strings.Split(content, "\n")
	if line < 1 || line > len(lines) {
		return ""
	}
	return lines[line-1]
}

// contentForPath returns the excerpt content the job carried for path.
func contentForPath(job ReviewJob, path string) string {
	for _, item := range job.Contents {
		if item.Path == path {
			return item.Content
		}
	}
	return ""
}

func TestReplayRunsConfirmedEntriesAndReportsCatchRates(t *testing.T) {
	server := analyzeFake(t, "tool/main.go", 3)
	caught := cliEntry("vb-replay-caught")
	// Three lines so the fake's line-3 finding quotes a line that exists
	// and passes citation verification against the dispatched excerpt.
	caught.FileContext.Excerpt = "func a() {}\nfunc b() {}\nfunc dummy() {}"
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
	candidate.FileContext.Excerpt = "func a() {}\nfunc b() {}\nfunc dummy() {}"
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
		// line 100 when the excerpt starts at file line 90. The evidence
		// quotes the cited line so the finding passes deterministic
		// citation verification against the dispatched excerpt.
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id": job.JobID, "status": "completed", "model_status": "reviewed",
			"findings": []any{map[string]any{
				"severity": "medium", "file": "tool/main.go", "line": 11,
				"title": "dummy defect", "evidence": excerptLineText(contentForPath(job, "tool/main.go"), 11), "validated": false,
			}},
		})
	}))
	t.Cleanup(server.Close)

	absolute := cliEntry("vb-replay-abs")
	absolute.Status = eval.StatusConfirmed
	absolute.ConfirmedAt = &time.Time{}
	absolute.ConfirmedBy = "test"
	// Eleven lines so excerpt line 11 exists and the finding's evidence
	// can quote it.
	absolute.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func filler() {}\nfunc filler2() {}\nfunc filler3() {}\nfunc filler4() {}\nfunc filler5() {}\nfunc filler6() {}\nfunc filler7() {}\nfunc filler8() {}\nfunc filler9() {}\nfunc filler10() {}\nfunc dummy() {}", StartLine: 90}
	absolute.ComparatorFinding.Line = 100
	relative := cliEntry("vb-replay-rel")
	relative.Status = eval.StatusConfirmed
	relative.ConfirmedAt = &time.Time{}
	relative.ConfirmedBy = "test"
	relative.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func filler() {}\nfunc filler2() {}\nfunc filler3() {}\nfunc filler4() {}\nfunc filler5() {}\nfunc filler6() {}\nfunc filler7() {}\nfunc filler8() {}\nfunc filler9() {}\nfunc filler10() {}\nfunc dummy() {}", StartLine: 0}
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
	// Hunk translation for recorded entries contradicts the seed-lane policy
	// that only seed fixtures use the hunk map (TestReplayMapsSeedExcerptLines-
	// ThroughDiffHunks asserts the opposite verdict on the same shape of
	// fixture), and every entry in the real dataset stores no start_line, so
	// neither lane's policy could be validated on recorded data. The lanes with
	// replay evidence use the gated rule: a recorded entry keeps the excerpt
	// numbering the pipeline wrote. These two entries therefore stay missed.
	if verdicts["vb-replay-hunk"] != ReplayVerdictMissed {
		t.Fatalf("hunk-recovered entry verdict = %q; want missed (recorded entries keep excerpt numbering)", verdicts["vb-replay-hunk"])
	}
	if verdicts["vb-replay-diff"] != ReplayVerdictMissed {
		t.Fatalf("changed-line entry verdict = %q; want missed (recorded entries keep excerpt numbering)", verdicts["vb-replay-diff"])
	}
	if verdicts["vb-replay-rel"] != ReplayVerdictMissed {
		t.Fatalf("line-one entry verdict = %q; want missed (excerpt line 11 is nowhere near file line 100)", verdicts["vb-replay-rel"])
	}
}

func TestSeedExcerptLinesMapsHunksToFileLines(t *testing.T) {
	diff := "@@ -10,3 +10,4 @@\n" +
		" a\n b\n-c\n+d\n" +
		"@@ -40,2 +41,2 @@\n" +
		" e\n-f\n+g\n"
	mapped, changed, ok := seedExcerptLines(diff, "a\nb\nc\ne\nf")
	if !ok {
		t.Fatal("seedExcerptLines = not ok; want a mapping")
	}
	wantLines := []int{10, 11, 12, 40, 41}
	if len(mapped) != len(wantLines) {
		t.Fatalf("mapped %d lines; want %d", len(mapped), len(wantLines))
	}
	for i, want := range wantLines {
		if mapped[i].line != want {
			t.Fatalf("mapped[%d].line = %d; want %d", i, mapped[i].line, want)
		}
	}
	wantChanged := []int{12, 13, 41, 42}
	if len(changed) != len(wantChanged) {
		t.Fatalf("changed = %v; want %v", changed, wantChanged)
	}
	for i, want := range wantChanged {
		if changed[i].line != want {
			t.Fatalf("changed[%d].line = %d; want %d", i, changed[i].line, want)
		}
		if changed[i].file != "" {
			t.Fatalf("changed[%d].file = %q; want no file without headers", i, changed[i].file)
		}
	}
}

func TestSeedExcerptLinesStopsAtTruncatedDiff(t *testing.T) {
	diff := "@@ -10,3 +10,4 @@\n a\n b\n-c\n+d\n"
	mapped, _, ok := seedExcerptLines(diff, "a\nb\nc\ndrifted")
	if !ok {
		t.Fatal("seedExcerptLines = not ok; want the aligned prefix")
	}
	if len(mapped) != 3 {
		t.Fatalf("mapped %d lines; want the 3 lines the excerpt and diff share", len(mapped))
	}
}

func TestSeedExcerptLinesAttributesHunksToFiles(t *testing.T) {
	diff := "diff --git a/tool/main.go b/tool/main.go\n" +
		"--- a/tool/main.go\n" +
		"+++ b/tool/main.go\n" +
		"@@ -10,2 +10,2 @@\n" +
		" keep\n" +
		"-oldMain\n" +
		"+newMain\n" +
		"diff --git a/tool/main_test.go b/tool/main_test.go\n" +
		"--- a/tool/main_test.go\n" +
		"+++ b/tool/main_test.go\n" +
		"@@ -20,2 +20,2 @@\n" +
		" keepTest\n" +
		"-oldTest\n" +
		"+newTest\n"
	mapped, changed, ok := seedExcerptLines(diff, "keep\noldMain\nkeepTest\noldTest")
	if !ok {
		t.Fatal("seedExcerptLines = not ok; want a mapping")
	}
	wantFiles := []string{"tool/main.go", "tool/main.go", "tool/main_test.go", "tool/main_test.go"}
	if len(mapped) != len(wantFiles) {
		t.Fatalf("mapped %d lines; want %d", len(mapped), len(wantFiles))
	}
	for i, want := range wantFiles {
		if mapped[i].file != want {
			t.Fatalf("mapped[%d].file = %q; want %q", i, mapped[i].file, want)
		}
	}
	if len(changed) != len(wantFiles) {
		t.Fatalf("changed = %v; want %d anchors", changed, len(wantFiles))
	}
	for i, want := range wantFiles {
		if changed[i].file != want {
			t.Fatalf("changed[%d].file = %q; want %q", i, changed[i].file, want)
		}
	}
}

func TestSeedExcerptLinesDecodesQuotedPaths(t *testing.T) {
	// Git quotes paths that are not plain ASCII and escapes them C-style, so
	// the header reads +++ "b/tool/caf\303\251.go".
	const quoted = `"b/tool/caf\303\251.go"`
	const want = "tool/café.go"
	diff := `diff --git "a/tool/caf\303\251.go" ` + quoted + "\n" +
		`--- "a/tool/caf\303\251.go"` + "\n" +
		"+++ " + quoted + "\n" +
		"@@ -10,2 +10,2 @@\n" +
		" keep\n" +
		"-old\n" +
		"+new\n"
	mapped, changed, ok := seedExcerptLines(diff, "keep\nold")
	if !ok {
		t.Fatal("seedExcerptLines = not ok; want a mapping")
	}
	if mapped[1].file != want {
		t.Fatalf("mapped[1].file = %q; want %q", mapped[1].file, want)
	}
	if changed[0].file != want {
		t.Fatalf("changed[0].file = %q; want %q", changed[0].file, want)
	}
	findings := []ReviewFinding{{File: want, Line: 2, Title: "quoted"}}
	if _, matched := matchSeedFinding(findings, want, mapped, changed); !matched {
		t.Fatal("finding on the quoted non-ASCII path did not match; want credit")
	}
}

func TestMatchSeedFindingRejectsCompanionFileHunk(t *testing.T) {
	const excerpt = "keep\noldMain\nkeepTest\noldTest"
	diff := "diff --git a/tool/main.go b/tool/main.go\n" +
		"--- a/tool/main.go\n" +
		"+++ b/tool/main.go\n" +
		"@@ -10,2 +10,2 @@\n" +
		" keep\n" +
		"-oldMain\n" +
		"+newMain\n" +
		"diff --git a/tool/main_test.go b/tool/main_test.go\n" +
		"--- a/tool/main_test.go\n" +
		"+++ b/tool/main_test.go\n" +
		"@@ -20,2 +20,2 @@\n" +
		" keepTest\n" +
		"-oldTest\n" +
		"+newTest\n"
	mapped, changed, ok := seedExcerptLines(diff, excerpt)
	if !ok {
		t.Fatal("seedExcerptLines = not ok; want a mapping")
	}

	companion := []ReviewFinding{{File: "tool/main.go", Line: 4, Title: "companion"}}
	if _, matched := matchSeedFinding(companion, "tool/main.go", mapped, changed); matched {
		t.Fatal("excerpt line 4 matched; want no credit for a companion-file hunk")
	}

	own := []ReviewFinding{{File: "tool/main.go", Line: 2, Title: "own"}}
	if _, matched := matchSeedFinding(own, "tool/main.go", mapped, changed); !matched {
		t.Fatal("excerpt line 2 did not match; want credit for the recorded file's changed line")
	}
}

func TestReplayMapsSeedExcerptLinesThroughDiffHunks(t *testing.T) {
	const excerpt = "line50\nline51\nline52\nline53\nline54\nline55\nline56\nline57\n" +
		"line58\nline59\nline60\nline61\nline62\nline63"
	const diff = "@@ -50,14 +50,15 @@ func handler() {\n" +
		" line50\n line51\n line52\n line53\n line54\n line55\n line56\n" +
		"-line57\n+line57fixed\n+line57extra\n" +
		" line58\n line59\n line60\n line61\n line62\n line63\n"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Excerpt line 8 is file line 57, the line the fix commit changed;
		// excerpt line 2 is file line 51, six lines away from it.
		line := 8
		if strings.HasSuffix(job.JobID, "seed-missed") {
			line = 2
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id": job.JobID, "status": "completed", "model_status": "reviewed",
			"findings": []any{map[string]any{
				"severity": "high", "file": "tool/main.go", "line": line,
				"title": "dummy defect", "evidence": excerptLineText(contentForPath(job, "tool/main.go"), line), "validated": false,
			}},
		})
	}))
	t.Cleanup(server.Close)

	entry := func(id string, kind string) eval.Entry {
		e := cliEntry(id)
		e.Kind = kind
		e.Status = eval.StatusConfirmed
		e.ConfirmedAt = &time.Time{}
		e.ConfirmedBy = "test"
		e.DiffHunk = diff
		e.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: excerpt}
		e.ComparatorFinding.Line = 50
		return e
	}
	entries := []eval.Entry{
		entry("vb-seed-caught", eval.KindSeedFixture),
		entry("vb-seed-missed", eval.KindSeedFixture),
		entry("vb-seed-plain", eval.KindFalseNegative),
	}
	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := store.Put(e); err != nil {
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
	if verdicts["vb-seed-caught"] != ReplayVerdictCaught {
		t.Fatalf("seed verdict = %q; want caught (excerpt line 8 is file line 57, the changed line)", verdicts["vb-seed-caught"])
	}
	if verdicts["vb-seed-missed"] != ReplayVerdictMissed {
		t.Fatalf("seed verdict = %q; want missed (excerpt line 2 is six lines from the change)", verdicts["vb-seed-missed"])
	}
	if verdicts["vb-seed-plain"] != ReplayVerdictMissed {
		t.Fatalf("non-seed verdict = %q; want missed (only seed fixtures use the hunk map)", verdicts["vb-seed-plain"])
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
	// One character over the chunked per-item cap (2,000,000) so admission
	// still rejects the entry: replay counts it as errored, never a miss.
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: strings.Repeat("x", 2_000_001)}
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
				"title": "dummy defect", "evidence": excerptLineText(contentForPath(job, "tool/main.go"), line), "validated": false,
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
		// Nineteen lines so excerpt line 19 exists and the finding's
		// evidence can quote it.
		entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func dummy() {}\n" + strings.Repeat("context filler\n", 17) + "handle(&readme_entry)?", StartLine: 100}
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

func TestMatchFindingDoesNotCreditUnverifiedSuffixLines(t *testing.T) {
	// A start line of 1 is also the fallback when recovery fails (a first hunk
	// with fewer than three old-side lines), so the excerpt's raw line numbers
	// are not file coordinates. A finding past the two-line map must not be
	// credited against an anchor ten lines away.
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

func TestReplayPrefersUniqueCompletePlacement(t *testing.T) {
	entry := cliEntry("vb-replay-seed-complete-placement")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	// The excerpt appears in full in the second hunk; the first hunk shares
	// only its first three lines. The complete placement is the real position
	// and must not be dragged toward the first hunk's start by the coincidence.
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

func TestSeedExcerptLineMapPrefersUniqueLongestRun(t *testing.T) {
	// The first hunk holds a two-line prefix of the excerpt before the real
	// placement. Taking that prefix advances the cursor inside the fragment,
	// so the defect line and the second hunk never map; the longest run is
	// the real splice.
	entry := cliEntry("vb-replay-seed-longest-run")
	entry.DiffHunk = "@@ -10,6 +10,6 @@\n a\n b\n unrelated\n a\n b\n defect\n@@ -40,2 +40,2 @@\n c\n d"
	entry.FileContext = eval.FileContext{Path: "ts-tool/main.ts", Excerpt: "a\nb\ndefect\nc\nd"}
	lineMap, _ := seedExcerptLineMap(entry.DiffHunk, entry.FileContext.Excerpt)
	if len(lineMap) != 5 || lineMap[2] != 15 || lineMap[4] != 41 {
		t.Fatalf("lineMap = %v; want excerpt line 3 at 15 and line 5 at 41", lineMap)
	}
}

func TestMatchFindingRejectsCompanionFileWithCollidingOpenings(t *testing.T) {
	// Both files' hunks open with the same two lines, so the excerpt anchor is
	// ambiguous. The fallback maps and anchors carry no file identity, and a
	// finding that sits on the companion file's change must not be credited to
	// the recorded file.
	entry := cliEntry("vb-replay-seed-companion-openings")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "diff --git a/tool/main.go b/tool/main.go\n" +
		"@@ -10,3 +10,3 @@\n alpha\n beta\n old\n+new\n" +
		"diff --git a/tool/comp.go b/tool/comp.go\n" +
		"@@ -50,3 +50,3 @@\n alpha\n beta\n comp\n-old2\n+new2\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "alpha\nbeta\ncomp"}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 12, Text: "defect"}
	companion := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 2, Title: "companion-file change", Evidence: "comp"}
	if _, ok := matchFinding([]ReviewFinding{companion}, entry); ok {
		t.Fatal("a finding on the companion file's excerpt lines must not be credited")
	}
}

func TestCompleteExcerptStartKeepsLeadingBlankLines(t *testing.T) {
	// The excerpt's leading blank is a real line. Against a hunk whose old
	// side starts with a non-blank line, dropping the blank lets the hunk's
	// second line pass for the excerpt's first and shifts the placement.
	if start, ok := completeExcerptStart("@@ -1,2 +1,2 @@\n x\n a", "\na"); ok || start != 0 {
		t.Fatalf("completeExcerptStart = (%d, %v); want no placement for a blank that the hunk does not have", start, ok)
	}
	// The blank does place when the hunk's old side has it.
	if start, ok := completeExcerptStart("@@ -10,2 +10,2 @@\n \n a", "\na"); !ok || start != 10 {
		t.Fatalf("completeExcerptStart = (%d, %v); want (10, true)", start, ok)
	}
}

func TestMatchFindingHonorsStoredStartLine(t *testing.T) {
	// start_line is stored with the entry, so the excerpt's coordinates come
	// from it. The strict walk always begins at the first hunk's opening line,
	// which must not override them.
	entry := cliEntry("vb-replay-seed-stored-start")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	hunk := "@@ -10,23 +10,23 @@\n a\n b\n c\n"
	for i := 0; i < 19; i++ {
		hunk += " ctx\n"
	}
	hunk += "+new\n"
	entry.DiffHunk = hunk
	entry.FileContext = eval.FileContext{Path: "go-tool/main.go", Excerpt: "a\nb\nc", StartLine: 100}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "go-tool/main.go", Line: 100, Text: "defect at the stored start"}
	finding := ReviewFinding{Severity: "high", File: "go-tool/main.go", Line: 1, Title: "defect"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("a finding at the stored start line must be credited")
	}
}

func TestMatchFindingRejectsLinePastSeedExcerpt(t *testing.T) {
	// A seed excerpt is the whole model input. A line past its end cannot be
	// one of its lines, so translating it must not let it collide with the
	// comparator.
	entry := cliEntry("vb-replay-seed-past-excerpt")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "@@ -10,3 +10,3 @@\n a\n b\n c\n+new\n"
	entry.FileContext = eval.FileContext{Path: "go-tool/main.go", Excerpt: "a\nb\nc\nz"}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "go-tool/main.go", Line: 12, Text: "defect"}
	finding := ReviewFinding{Severity: "high", File: "go-tool/main.go", Line: 5, Title: "hallucinated line"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); ok {
		t.Fatal("a finding past the end of a seed excerpt must not be credited")
	}
}

func TestMatchFindingAlignsCRLFExcerptInMultiFileDiff(t *testing.T) {
	// A seed excerpt stored with CRLF endings still has to align with the LF
	// lines of a diff hunk. The multi-file guard drops the map fallback, so
	// the strict walk is the only path left and it normalizes the endings.
	entry := cliEntry("vb-replay-seed-crlf-excerpt")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "diff --git a/tool/main.go b/tool/main.go\n" +
		"@@ -10,2 +10,2 @@\n alpha\n-beta\n+gamma\n" +
		"diff --git a/tool/comp.go b/tool/comp.go\n" +
		"@@ -50,2 +50,2 @@\n other\n-old\n+new\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "alpha\r\nbeta"}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 10, Text: "defect"}
	finding := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 1, Title: "removed line", Evidence: "beta"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("a CRLF excerpt must align with the diff's LF lines")
	}
}

func TestMatchFindingDropsTerminalNewlineInMultiFileDiff(t *testing.T) {
	// An excerpt that ends with a newline splits into one synthetic empty
	// element. The strict walk must drop only that element; the multi-file
	// guard leaves no fallback map to credit the finding otherwise.
	entry := cliEntry("vb-replay-seed-terminal-newline")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "diff --git a/tool/main.go b/tool/main.go\n" +
		"@@ -10,3 +10,3 @@\n alpha\n-beta\n+gamma\n \n" +
		"diff --git a/tool/comp.go b/tool/comp.go\n" +
		"@@ -50,2 +50,2 @@\n other\n-old\n+new\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "alpha\nbeta\n"}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 10, Text: "defect"}
	finding := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 1, Title: "removed line", Evidence: "beta"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("an excerpt with a terminal newline must still align with the hunk")
	}
}

func TestSingleFileDiffIgnoresMarkerInPatchText(t *testing.T) {
	// A context line can hold the diff header marker as source text. Counting
	// the raw substring classifies a single-file diff as multi-file, which
	// drops the complete placement's offset, so a finding on a later hunk's
	// excerpt line misses the comparator.
	single := "diff --git a/tool/main.go b/tool/main.go\n" +
		"@@ -5,2 +5,2 @@\n ctx\n diff --git note\n" +
		"@@ -200,3 +200,3 @@\n alpha\n beta\n-gamma\n+delta\n"
	if !singleFileDiff(single) {
		t.Fatal("a marker inside patch text must not classify the diff as multi-file")
	}
	entry := cliEntry("vb-replay-seed-marker-in-text")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = single
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "alpha\nbeta\ngamma"}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 202, Text: "defect"}
	finding := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 3, Title: "removed line", Evidence: "gamma"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("a finding on the placed excerpt line must be credited")
	}
	// Two real headers still mean a multi-file diff.
	two := single + "diff --git a/tool/comp.go b/tool/comp.go\n" +
		"@@ -50,2 +50,2 @@\n other\n-old\n+new\n"
	if singleFileDiff(two) {
		t.Fatal("two file headers must classify the diff as multi-file")
	}
}

func TestMatchFindingRejectsRawLineForUnplacedMultiFileSeed(t *testing.T) {
	// A multi-file diff lists several files' hunks together. A seed excerpt the
	// file-aware walk cannot place has no file coordinates, so its own line
	// numbers only ever coincide with the comparator's.
	entry := cliEntry("vb-replay-multi-file-seed-unnumbered")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "diff --git a/tool/main.go b/tool/main.go\n@@ -1,2 +1,2 @@\n a\n-b\n+c\n" +
		"diff --git a/tool/other.go b/tool/other.go\n@@ -1,2 +1,2 @@\n x\n-y\n+z\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "p\nq\nr\ns\nt"}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 3, Text: "defect"}

	raw := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 3, Title: "raw line"}
	if _, ok := matchFinding([]ReviewFinding{raw}, entry); ok {
		t.Fatal("an unplaced multi-file seed cannot translate a raw excerpt line onto the recorded file")
	}
	located := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 0, Title: "no line"}
	if _, ok := matchFinding([]ReviewFinding{located}, entry); !ok {
		t.Fatal("a finding that names no line still covers the recorded file")
	}
	entry.FileContext.StartLine = 3
	if _, ok := matchFinding([]ReviewFinding{raw}, entry); !ok {
		t.Fatal("a stored start line gives the excerpt coordinates, so the comparator line still matches")
	}
}

func TestMatchFindingKeepsAlignedMultiFileSeed(t *testing.T) {
	// The raw-line guard covers only excerpts the file-aware walk could not
	// place. When the walk does place the excerpt from the diff's first hunk,
	// its mapped lines still credit the comparator.
	entry := cliEntry("vb-replay-multi-file-seed-aligned")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = "diff --git a/tool/main.go b/tool/main.go\n@@ -40,3 +40,3 @@\n a\n b\n-old\n+new\n" +
		"diff --git a/tool/other.go b/tool/other.go\n@@ -1,2 +1,2 @@\n z\n-y\n+w\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "a\nb\nold"}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 42, Text: "old"}
	finding := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 3, Title: "old accepted", Evidence: "old"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("an excerpt the file-aware walk placed keeps its mapped file line")
	}
}

func TestReplayRecordsModelStatusForUnperformedReview(t *testing.T) {
	// A completed job whose model review was not performed carries
	// model_status=failed and the deterministic fallback. The report must keep
	// that apart from a measured miss, so an operator can tell a coverage gap
	// from a review the model never ran.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id": job.JobID, "status": "completed", "model_status": "failed",
			"error": map[string]any{"code": "adapter_attempt_in_flight", "message": "attempt in flight"},
			"findings": []any{map[string]any{
				"severity": "low", "file": "tool/main.go", "line": 1,
				"title": "fallback suspicion", "evidence": "context", "validated": false,
			}},
		})
	}))
	t.Cleanup(server.Close)

	datasetDir := t.TempDir()
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}
	entry := cliEntry("vb-replay-model-failed")
	entry.Status = eval.StatusConfirmed
	entry.ConfirmedAt = &time.Time{}
	entry.ConfirmedBy = "test"
	entry.DiffHunk = "@@ -100,3 +100,3 @@\n context\n-old\n+new\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "context\nold\n", StartLine: 100}
	entry.ComparatorFinding.Line = 140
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
	if len(report.Entries) != 1 {
		t.Fatalf("report entries = %d; want 1", len(report.Entries))
	}
	if got := report.Entries[0].ModelStatus; got != "failed" {
		t.Fatalf("model_status = %q; want failed recorded on the entry", got)
	}
	if got := report.Entries[0].Verdict; got != ReplayVerdictMissed {
		t.Fatalf("verdict = %q; want missed (the fallback line is far from the comparator)", got)
	}
}

func TestMatchFindingKeepsFileOnlyCoverageWhenStrictWalkCompletes(t *testing.T) {
	// A comparator that names no line is file-level coverage. A CRLF excerpt
	// normalizes against an LF diff, so the strict walk now completes; that
	// must not turn a finding elsewhere in the file into a miss.
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = fmt.Sprintf("line%d", i+1)
	}
	excerpt := strings.Join(lines, "\r\n")
	diff := "@@ -1,20 +1,20 @@\n"
	for i, line := range lines {
		if i == len(lines)-1 {
			diff += "-line20\n+changed20\n"
			continue
		}
		diff += " " + line + "\n"
	}
	entry := cliEntry("vb-replay-seed-file-only-crlf")
	entry.Kind = eval.KindSeedFixture
	entry.Status = eval.StatusConfirmed
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: excerpt}
	entry.ComparatorFinding = eval.ComparatorFinding{Author: "bot", File: "tool/main.go", Line: 0, Text: "defect"}
	finding := ReviewFinding{Severity: "medium", File: "tool/main.go", Line: 1, Title: "file-only"}
	if _, ok := matchFinding([]ReviewFinding{finding}, entry); !ok {
		t.Fatal("a zero-line comparator must accept a finding elsewhere in the file")
	}
}

func TestSeedExcerptSplitsOnPythonLineBreaks(t *testing.T) {
	// The service numbers excerpt lines with str.splitlines(), which breaks on
	// U+2028 and the other separators below as well as LF. The matcher has to
	// cut the excerpt the same way, or the second line of this excerpt is never
	// seen and a finding the map places is lost.
	diff := strings.Join([]string{
		"diff --git a/svc/sep.go b/svc/sep.go",
		"--- a/svc/sep.go",
		"+++ b/svc/sep.go",
		"@@ -1,2 +1,2 @@",
		" oldA",
		"-oldB",
		"+newB",
	}, "\n")

	for _, excerpt := range []string{"oldA\u2028oldB", "oldA\u2028oldB\u2028"} {
		entry := cliEntry("vb-seed-python-breaks")
		entry.Kind = eval.KindSeedFixture
		entry.DiffHunk = diff
		entry.FileContext = eval.FileContext{Path: "svc/sep.go", Excerpt: excerpt, StartLine: 0}
		entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/sep.go", Line: 1, Text: "separator"}

		if !seedExcerptStartsAtFirstLine(entry) {
			t.Fatalf("excerpt %q must read as first-line coordinates", excerpt)
		}
		second := ReviewFinding{Severity: "medium", File: "svc/sep.go", Line: 2, Title: "separator", Evidence: "oldB"}
		if _, ok := matchFinding([]ReviewFinding{second}, entry); !ok {
			t.Fatalf("excerpt %q must place its second line on file line 2", excerpt)
		}
	}
}

func TestSeedExcerptAlignsInlinePythonSeparator(t *testing.T) {
	// Git keeps U+2028 inline in a diff line, but the service numbers it as
	// a line break, so one old line covers two excerpt lines. Alignment must
	// expand the old line the same way or it stops there and drops the
	// mapping for every later line.
	diff := strings.Join([]string{
		"diff --git a/svc/sep.go b/svc/sep.go",
		"--- a/svc/sep.go",
		"+++ b/svc/sep.go",
		"@@ -1,2 +1,2 @@",
		" oldA\u2028oldB",
		"-oldC",
		"+newC",
	}, "\n")
	entry := cliEntry("vb-seed-inline-separator")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/sep.go", Excerpt: "oldA\u2028oldB\noldC", StartLine: 0}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/sep.go", Line: 2, Text: "oldC"}
	third := ReviewFinding{Severity: "medium", File: "svc/sep.go", Line: 3, Title: "changed", Evidence: "oldC"}
	if _, ok := matchFinding([]ReviewFinding{third}, entry); !ok {
		t.Fatal("excerpt line after an inline separator must still map to its file line")
	}
}

func TestSeedExcerptAlignsBlankContextLine(t *testing.T) {
	// Expanding diff lines must preserve empty segments: a blank context
	// line is a real excerpt line, and dropping it stops alignment there.
	diff := strings.Join([]string{
		"diff --git a/svc/blank.go b/svc/blank.go",
		"--- a/svc/blank.go",
		"+++ b/svc/blank.go",
		"@@ -10,3 +10,3 @@",
		" keep",
		" ",
		"-oldMain",
		"+newMain",
	}, "\n")
	entry := cliEntry("vb-seed-blank-line")
	entry.Kind = eval.KindSeedFixture
	entry.DiffHunk = diff
	entry.FileContext = eval.FileContext{Path: "svc/blank.go", Excerpt: "keep\n\noldMain", StartLine: 0}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "svc/blank.go", Line: 12, Text: "oldMain"}
	third := ReviewFinding{Severity: "medium", File: "svc/blank.go", Line: 3, Title: "changed", Evidence: "oldMain"}
	if _, ok := matchFinding([]ReviewFinding{third}, entry); !ok {
		t.Fatal("excerpt line after a blank context line must still map to its file line")
	}
}

// replayChunkedExcerpt builds a single-file excerpt the chunked review
// splits into several chunks of one maxReviewContentChars-rune line each
// (the per-piece limit), plus up to overlapMaxLines of leading overlap,
// while staying within the 2,000,000-rune admission total (10 such lines).
// Line markerLine carries marker at its start, so only the chunk whose
// primary range covers it — and no chunk's leading overlap, which keeps the
// latest runes of the preceding line — ever forwards it.
func replayChunkedExcerpt(markerLine int, marker string) string {
	lines := make([]string, maxChunkedReviewTotalContentChars/maxReviewContentChars)
	for i := range lines {
		if i+1 == markerLine {
			lines[i] = marker
			continue
		}
		lines[i] = strings.Repeat("x", maxReviewContentChars-1)
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestReplayErrorsWhenChunkedCoverageIsIncomplete(t *testing.T) {
	// A chunked replay whose worker could not review every chunk cannot
	// measure a miss: coverage.Complete is false exactly when a chunk
	// failed, was not dispatched, or the review was cancelled, so the
	// finding may never have been checked. The verdict must be an error
	// that names what happened, not a miss counted against the model. The
	// fixture keeps the plan within the chunk cap so admission passes, and
	// the failing chunk is only beyond the chunk whose marker it carries.
	const marker = "MARKER_ONLY_IN_CHUNK_TWO"
	entry := cliEntry("vb-replay-chunk-failed")
	entry.Status = eval.StatusConfirmed
	entry.ConfirmedAt = &time.Time{}
	entry.ConfirmedBy = "test"
	entry.DiffHunk = "@@ -100,3 +100,3 @@\n context\n-old\n+new\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: replayChunkedExcerpt(2, marker), StartLine: 1}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "tool/main.go", Line: 140, Text: "far from the excerpt"}

	_, datasetDir := confirmDataset(t, entry)
	job := ReviewJob{JobID: "replay:" + entry.ID, Repository: entry.Repository, CommitSHA: entry.CommitSHA, Mode: "review", Contents: []ReviewContentItem{{Path: entry.FileContext.Path, Content: entry.FileContext.Excerpt}}}
	// The plan stays within the chunk cap, so admission passes: every chunk
	// dispatches, and the marker-carrying one fails at the AI.
	if plan := len(planJobChunks(job.Contents)); plan > maxChunkedReviewChunks {
		t.Fatalf("fixture plans %d chunks; want at most %d", plan, maxChunkedReviewChunks)
	}

	ai := httptest.NewServer(replayChunkedHandler(marker, true))
	defer ai.Close()

	reportPath := filepath.Join(t.TempDir(), "report.json")
	if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", ai.URL, "--out", reportPath}); status != 0 {
		t.Fatalf("replay exit = %d", status)
	}
	report := readReplayReport(t, reportPath)
	if report.Errored != 1 || len(report.Entries) != 1 {
		t.Fatalf("report = %#v", report)
	}
	verdict := report.Entries[0]
	if verdict.Verdict != ReplayVerdictError {
		t.Fatalf("verdict = %q; want error: an unmatched finding in an incomplete chunked review may never have been checked", verdict.Verdict)
	}
	if !strings.Contains(verdict.Error, "were not reviewed") {
		t.Fatalf("error = %q; want it to name the chunks that were not reviewed", verdict.Error)
	}
}

func TestReplayKeepsCaughtFindingInIncompleteChunkedReview(t *testing.T) {
	// A caught finding stays caught: the match decides before the coverage
	// does, so a chunk failure elsewhere must not relabel the one finding
	// the worker did report on the recorded file.
	const marker = "MARKER_ONLY_IN_CHUNK_TWO"
	entry := cliEntry("vb-replay-chunk-caught")
	entry.Status = eval.StatusConfirmed
	entry.ConfirmedAt = &time.Time{}
	entry.ConfirmedBy = "test"
	entry.DiffHunk = "@@ -100,3 +100,3 @@\n context\n-old\n+new\n"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: replayChunkedExcerpt(2, marker), StartLine: 1}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "tool/main.go", Line: 0, Text: "file-level coverage"}

	_, datasetDir := confirmDataset(t, entry)
	ai := httptest.NewServer(replayChunkedHandler(marker, true))
	defer ai.Close()

	reportPath := filepath.Join(t.TempDir(), "report.json")
	if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", ai.URL, "--out", reportPath}); status != 0 {
		t.Fatalf("replay exit = %d", status)
	}
	report := readReplayReport(t, reportPath)
	if len(report.Entries) != 1 {
		t.Fatalf("report entries = %d; want 1", len(report.Entries))
	}
	if got := report.Entries[0].Verdict; got != ReplayVerdictCaught {
		t.Fatalf("verdict = %q; want caught: the finding the worker reported on the recorded file stays caught", got)
	}
}

func TestReplaySinglePassMissStaysAMiss(t *testing.T) {
	// A single-pass review keeps the historical miss: its nil coverage is
	// always complete, so an unmatched finding is measured against the
	// model exactly as before.
	entry := cliEntry("vb-replay-single-pass")
	entry.Status = eval.StatusConfirmed
	entry.ConfirmedAt = &time.Time{}
	entry.ConfirmedBy = "test"
	entry.DiffHunk = "@@ -1 +1 @@\n- dummy"
	entry.FileContext = eval.FileContext{Path: "tool/main.go", Excerpt: "func dummy() {}"}
	entry.ComparatorFinding = eval.ComparatorFinding{File: "tool/main.go", Line: 9, Text: "far from the excerpt"}
	_, datasetDir := confirmDataset(t, entry)

	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"job_id": "replay:" + entry.ID, "status": "completed", "model_status": "reviewed", "findings": []any{map[string]any{"severity": "low", "file": "unrelated/other.go", "line": 7, "title": "no match"}}})
	}))
	defer ai.Close()

	reportPath := filepath.Join(t.TempDir(), "report.json")
	if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", ai.URL, "--out", reportPath}); status != 0 {
		t.Fatalf("replay exit = %d", status)
	}
	report := readReplayReport(t, reportPath)
	if len(report.Entries) != 1 {
		t.Fatalf("report entries = %d; want 1", len(report.Entries))
	}
	if got := report.Entries[0].Verdict; got != ReplayVerdictMissed {
		t.Fatalf("verdict = %q; want missed (the single-pass coverage is complete)", got)
	}
}

// readReplayReport reads the machine-readable report runReplay wrote.
func readReplayReport(t *testing.T, path string) ReplayReport {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var report ReplayReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func newReplayCapturingAIServer(t *testing.T) (*httptest.Server, *[]ReviewJob, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var captured []ReviewJob
	var rawBodies []string
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var job ReviewJob
		if err := json.Unmarshal(rawBytes, &job); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		captured = append(captured, job)
		rawBodies = append(rawBodies, string(rawBytes))
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"job_id":       job.JobID,
			"status":       "completed",
			"model_status": "reviewed",
			"findings":     []any{},
		})
	}))
	t.Cleanup(ai.Close)
	return ai, &captured, &rawBodies, &mu
}

func writeReplayTestProductionEntry(t *testing.T, dir, filename string, entry bugbank.Entry) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filename), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReplayBugBankDisabledIgnoresPopulatedProductionDir(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	writeReplayTestProductionEntry(t, prodDir, "pb-test-replay-go-traversal.json", bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-test-replay-go-traversal",
		Bank:         bugbank.BankProduction,
		Language:     "Go",
		Class:        "path-traversal",
		Trigger:      "Joining request file path with filepath.Join(baseDir, reqPath) before os.ReadFile",
		GuardMissing: "filepath.Clean and filepath.Rel prefix check preventing .. traversal escapes",
		Example:      "target := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target)",
		Trap:         "Do not flag when filepath.Rel verifies confinement inside baseDir",
	})

	entry := cliEntry("vb-replay-flag-off")
	entry.Status = eval.StatusConfirmed
	entry.ConfirmedAt = &time.Time{}
	entry.ConfirmedBy = "test"
	entry.DefectPattern = "path-traversal"
	entry.FileContext = eval.FileContext{
		Path: "pkg/files.go",
		Excerpt: `target := filepath.Join(baseDir, r.URL.Query().Get("file"))
data, err := os.ReadFile(target)
if err != nil { return err }`,
	}
	_, datasetDir := confirmDataset(t, entry)
	ai, captured, rawBodies, mu := newReplayCapturingAIServer(t)

	for _, flagVal := range []string{"", "false"} {
		t.Setenv("VERIFORGE_BUGBANK_ENABLED", flagVal)
		t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)

		mu.Lock()
		*captured = nil
		*rawBodies = nil
		mu.Unlock()

		reportPath := filepath.Join(t.TempDir(), "report.json")
		if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", ai.URL, "--out", reportPath}); status != 0 {
			t.Fatalf("replay exit (flag=%q) = %d", flagVal, status)
		}
		mu.Lock()
		if len(*captured) != 1 {
			mu.Unlock()
			t.Fatalf("captured %d AI requests (flag=%q), want 1", len(*captured), flagVal)
		}
		job := (*captured)[0]
		raw := (*rawBodies)[0]
		mu.Unlock()
		if len(job.BugBankHints) != 0 || strings.Contains(raw, "bug_bank_hints") {
			t.Fatalf("flag=%q must not inject bug_bank_hints into replay request: %s", flagVal, raw)
		}
	}
}

func TestReplayBugBankEnabledInjectsOnlyProductionHintsAndExcludesMeasurementAndDatasetEntries(t *testing.T) {
	prodDir := filepath.Join(t.TempDir(), "production")
	prProd := 109
	prodEntry := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-test-replay-go-traversal",
		Bank:         bugbank.BankProduction,
		Language:     "Go",
		Class:        "path-traversal",
		Trigger:      "Joining request file path with filepath.Join(baseDir, reqPath) before os.ReadFile",
		GuardMissing: "filepath.Clean and filepath.Rel prefix check preventing .. traversal escapes",
		Example:      "target := filepath.Join(baseDir, r.URL.Query().Get(\"file\")); os.ReadFile(target)",
		Trap:         "Do not flag when filepath.Rel verifies confinement inside baseDir",
		Provenance: &bugbank.Provenance{
			Source:     "test-only-replay",
			Repository: "private/secret-replay-repo",
			PRNumber:   &prProd,
			Note:       "provenance-must-never-leak",
		},
	}
	writeReplayTestProductionEntry(t, prodDir, "pb-test-replay-go-traversal.json", prodEntry)

	pr52 := 52
	measProdEntry := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           "pb-test-replay-meas-pr52",
		Bank:         bugbank.BankProduction,
		Language:     "Go",
		Class:        "measurement-pr52-sentinel",
		Trigger:      "measurementSentinelPR52Func calling unsafeMeasurementOp(secretArg)",
		GuardMissing: "measurementSentinelGuard check before unsafeMeasurementOp",
		Example:      "measurementSentinelPR52Func(secretArg); unsafeMeasurementOp(secretArg)",
		Trap:         "Do not flag safe callers",
		Provenance: &bugbank.Provenance{
			Source:   "measurement-held-out",
			PRNumber: &pr52,
			HeldOut:  true,
		},
	}
	writeReplayTestProductionEntry(t, prodDir, "pb-test-replay-meas-pr52.json", measProdEntry)

	datasetDir := filepath.Join(t.TempDir(), "eval-dataset")
	store, err := eval.NewStore(datasetDir)
	if err != nil {
		t.Fatal(err)
	}

	evalProdMatch := cliEntry("vb-replay-prod-match")
	evalProdMatch.Status = eval.StatusConfirmed
	evalProdMatch.ConfirmedAt = &time.Time{}
	evalProdMatch.ConfirmedBy = "test"
	evalProdMatch.DefectPattern = "path-traversal"
	evalProdMatch.FileContext = eval.FileContext{
		Path: "pkg/files.go",
		Excerpt: `target := filepath.Join(baseDir, r.URL.Query().Get("file"))
data, err := os.ReadFile(target)
if err != nil { return err }`,
	}

	evalMeas := cliEntry("vb-replay-meas-pr52")
	evalMeas.Status = eval.StatusConfirmed
	evalMeas.ConfirmedAt = &time.Time{}
	evalMeas.ConfirmedBy = "test"
	evalMeas.PRNumber = &pr52
	evalMeas.DefectPattern = "other"
	evalMeas.FileContext = eval.FileContext{
		Path:    "pkg/meas.go",
		Excerpt: "func run(secretArg string) {\n\tmeasurementSentinelPR52Func(secretArg)\n\tunsafeMeasurementOp(secretArg)\n}",
	}

	evalOnly := cliEntry("vb-replay-eval-only")
	evalOnly.Status = eval.StatusConfirmed
	evalOnly.ConfirmedAt = &time.Time{}
	evalOnly.ConfirmedBy = "test"
	evalOnly.DefectPattern = "unchecked-error"
	evalOnly.FileContext = eval.FileContext{
		Path:    "pkg/evalonly.go",
		Excerpt: "func evalOnlyDistinctFunc(token string) {\n\tevalOnlyUnsafeSink(token)\n}",
	}

	for _, e := range []eval.Entry{evalProdMatch, evalMeas, evalOnly} {
		if err := store.Put(e); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("VERIFORGE_BUGBANK_ENABLED", "true")
	t.Setenv("VERIFORGE_BUGBANK_PRODUCTION_DIR", prodDir)

	ai, captured, rawBodies, mu := newReplayCapturingAIServer(t)
	reportPath := filepath.Join(t.TempDir(), "report.json")
	if status := runReplay([]string{"--dataset", datasetDir, "--analyze-url", ai.URL, "--out", reportPath}); status != 0 {
		t.Fatalf("replay exit = %d", status)
	}

	report := readReplayReport(t, reportPath)
	if report.InvalidFiles != 0 || report.Replayed != 3 || report.Errored != 0 {
		t.Fatalf("unexpected replay report counts: %+v", report)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*captured) != 3 {
		t.Fatalf("captured %d AI requests, want 3", len(*captured))
	}

	byJob := make(map[string]ReviewJob, len(*captured))
	rawByJob := make(map[string]string, len(*captured))
	for i, job := range *captured {
		byJob[job.JobID] = job
		rawByJob[job.JobID] = (*rawBodies)[i]
	}

	prodJob, ok := byJob["replay:"+evalProdMatch.ID]
	if !ok {
		t.Fatalf("missing AI call for %s", evalProdMatch.ID)
	}
	if len(prodJob.BugBankHints) != 1 || prodJob.BugBankHints[0].Class != prodEntry.Class {
		t.Fatalf("expected 1 production hint (%q), got %+v", prodEntry.Class, prodJob.BugBankHints)
	}
	prodRaw := rawByJob["replay:"+evalProdMatch.ID]
	for _, forbidden := range []string{"secret-replay-repo", "provenance-must-never-leak", prodEntry.ID, measProdEntry.Class} {
		if strings.Contains(prodRaw, forbidden) {
			t.Fatalf("forbidden string %q leaked into replay AI body: %s", forbidden, prodRaw)
		}
	}

	measJob, ok := byJob["replay:"+evalMeas.ID]
	if !ok {
		t.Fatalf("missing AI call for %s", evalMeas.ID)
	}
	if len(measJob.BugBankHints) != 0 || strings.Contains(rawByJob["replay:"+evalMeas.ID], "bug_bank_hints") || strings.Contains(rawByJob["replay:"+evalMeas.ID], measProdEntry.Class) {
		t.Fatalf("measurement/held-out entry leaked into replay AI request: %s", rawByJob["replay:"+evalMeas.ID])
	}

	evalOnlyJob, ok := byJob["replay:"+evalOnly.ID]
	if !ok {
		t.Fatalf("missing AI call for %s", evalOnly.ID)
	}
	if len(evalOnlyJob.BugBankHints) != 0 || strings.Contains(rawByJob["replay:"+evalOnly.ID], "bug_bank_hints") {
		t.Fatalf("eval dataset entry must never be loaded into bank: %s", rawByJob["replay:"+evalOnly.ID])
	}
}
