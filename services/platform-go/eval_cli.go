package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

// runEvalCLI dispatches the bug-bank CLI subcommands. It returns the process
// exit status; main calls it instead of starting the HTTP server when the
// first argument names a subcommand.
func runEvalCLI(args []string) (int, bool) {
	if len(args) < 1 {
		return 0, false
	}
	switch args[0] {
	case "confirm":
		return runConfirm(args[1:]), true
	case "replay":
		return runReplay(args[1:]), true
	}
	return 0, false
}

func datasetStoreFromFlag(dir string) (*eval.Store, error) {
	if strings.TrimSpace(dir) == "" {
		dir = eval.DatasetDirFromEnv(os.Getenv)
	}
	return eval.NewStore(dir)
}

// runConfirm implements `confirm --id <entry>`: an explicit confirm step that
// marks a candidate entry confirmed when the failure is real. Condition (a)
// is a follow-up fix commit on the same branch touching the same file and
// lines, checked against a local git clone; condition (b) is a manual
// reproduction flag.
func runConfirm(args []string) int {
	flags := flag.NewFlagSet("confirm", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	id := flags.String("id", "", "dataset entry id (required)")
	reproduced := flags.Bool("reproduced", false, "confirm condition (b): the failure was reproduced manually")
	by := flags.String("by", "", "identity recorded in confirmed_by (defaults to git commit or manual)")
	gitDir := flags.String("git-dir", "", "local git repository for condition (a) checks (env VERIFORGE_EVAL_GIT_DIR)")
	datasetDir := flags.String("dataset", "", "dataset directory (env VERIFORGE_EVAL_DATASET_DIR)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*id) == "" {
		fmt.Fprintln(os.Stderr, "confirm: --id is required")
		return 2
	}
	store, err := datasetStoreFromFlag(*datasetDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "confirm: %v\n", err)
		return 2
	}
	entry, err := store.Get(*id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "confirm: %v\n", err)
		return 1
	}
	if entry.Status == eval.StatusConfirmed {
		fmt.Printf("confirm: entry %s is already confirmed (by %s)\n", entry.ID, entry.ConfirmedBy)
		return 0
	}
	now := time.Now().UTC()
	switch {
	case *reproduced:
		entry.Status = eval.StatusConfirmed
		entry.ConfirmedAt = &now
		entry.ConfirmedBy = "manual" + confirmBySuffix(*by)
	case entry.FileContext.Path == "":
		fmt.Fprintf(os.Stderr, "confirm: entry %s has no file location; pass --reproduced to confirm a reproduced failure\n", entry.ID)
		return 1
	default:
		dir := strings.TrimSpace(*gitDir)
		if dir == "" {
			dir = strings.TrimSpace(os.Getenv("VERIFORGE_EVAL_GIT_DIR"))
		}
		if dir == "" {
			fmt.Fprintf(os.Stderr, "confirm: no git directory; pass --git-dir (or set VERIFORGE_EVAL_GIT_DIR) or --reproduced\n")
			return 2
		}
		line := entry.ComparatorFinding.Line
		if line == 0 {
			line = 1
		}
		commit, err := confirmingCommit(dir, entry.CommitSHA, entry.FileContext.Path, line)
		if err != nil {
			fmt.Fprintf(os.Stderr, "confirm: git history check failed: %v\n", err)
			return 1
		}
		if commit == "" {
			fmt.Printf("confirm: entry %s stays candidate; no follow-up commit touches %s near line %d\n", entry.ID, entry.FileContext.Path, line)
			return 1
		}
		entry.Status = eval.StatusConfirmed
		entry.ConfirmedAt = &now
		entry.ConfirmedBy = "fix-commit" + confirmBySuffix(*by)
	}
	if err := store.Update(entry); err != nil {
		fmt.Fprintf(os.Stderr, "confirm: %v\n", err)
		return 1
	}
	fmt.Printf("confirm: entry %s is now confirmed (by %s)\n", entry.ID, entry.ConfirmedBy)
	return 0
}

func confirmBySuffix(by string) string {
	if by = strings.TrimSpace(by); by != "" {
		return ":" + by
	}
	return ""
}

var diffHunkHeader = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// confirmingCommit implements confirm condition (a): it looks for a commit
// with the entry's commit as an ancestor (a follow-up fix on the same line
// of history; sibling branches that never contained the recorded revision
// do not qualify) that changes the entry's file around the entry's line,
// translated through any intervening commits. It returns the newest such
// commit, or "" when none exists.
func confirmingCommit(gitDir, entrySHA, path string, line int) (string, error) {
	if _, err := os.Stat(gitDir); err != nil {
		return "", fmt.Errorf("inspect git repository: %w", err)
	}
	// Dataset entries may store an abbreviated commit id; resolve it once
	// so ancestry comparisons see the full SHA git reports.
	resolved, err := gitOutput(gitDir, "rev-parse", entrySHA+"^{commit}")
	if err != nil {
		return "", err
	}
	entrySHA = strings.TrimSpace(resolved)
	candidates, err := gitOutput(gitDir, "rev-list", "--all", "--not", entrySHA, "--", path)
	if err != nil {
		return "", err
	}
	// Candidates share most of their history, so each commit's patch is
	// computed once and reused across candidates.
	patches := make(map[string]string)
	// rev-list returns newest first; walking newest first prefers the most
	// recent confirming fix when several exist.
	var confirmed string
	for _, commit := range strings.Fields(candidates) {
		descendant, err := isDescendant(gitDir, entrySHA, commit)
		if err != nil {
			return "", err
		}
		if !descendant {
			continue
		}
		lineAtParent, err := translatedLine(gitDir, entrySHA, commit, path, line, patches)
		if err != nil {
			return "", err
		}
		patch, err := patchFor(gitDir, path, commit, patches)
		if err != nil {
			return "", err
		}
		if patchTouchesLine(patch, lineAtParent) {
			confirmed = commit
			break
		}
	}
	return confirmed, nil
}

// patchFor returns commit's patch on path relative to its first parent,
// cached so repeated candidates do not re-run git. Merge commits diff
// against their first parent; a combined merge diff has no single
// old-side coordinate system to compare against.
func patchFor(gitDir, path, commit string, cache map[string]string) (string, error) {
	if patch, ok := cache[commit]; ok {
		return patch, nil
	}
	patch, err := gitOutput(gitDir, "show", "--first-parent", "--format=", "--unified=0", commit, "--", path)
	if err != nil {
		return "", err
	}
	cache[commit] = patch
	return patch, nil
}

// isDescendant reports whether entrySHA is a first-parent ancestor of
// commit, keeping sibling branches and merge-only relatives (whose
// coordinates the first-parent translation cannot reconstruct) from
// confirming an entry. The candidate must sit on the same first-parent
// line of history as the recorded revision: a commit related only
// through a merge's second parent would be translated along a file
// version that never contained the defect.
func isDescendant(gitDir, entrySHA, commit string) (bool, error) {
	history, err := gitOutput(gitDir, "rev-list", "--first-parent", "--reverse", entrySHA+".."+commit)
	if err != nil {
		return false, err
	}
	commits := strings.Fields(history)
	if len(commits) == 0 {
		return false, nil
	}
	// The walk stops where entrySHA's reachability begins; the oldest
	// listed commit must sit directly on the recorded revision for the
	// chain to describe one line of history.
	parent, err := gitOutput(gitDir, "rev-parse", commits[0]+"^")
	if err != nil {
		return false, nil
	}
	return strings.TrimSpace(parent) == entrySHA, nil
}

// translatedLine maps the entry's defect line onto the parent of commit.
// The first-parent chain from entrySHA to commit is the actual sequence of
// parent-child edges the file took; the full ancestry set can contain
// parallel branch commits whose patches describe different versions of the
// file, so it must not be applied as one series. Each intermediate commit's
// hunks move the tracked line by their net line delta.
func translatedLine(gitDir, entrySHA, commit, path string, line int, cache map[string]string) (int, error) {
	history, err := gitOutput(gitDir, "rev-list", "--first-parent", "--reverse", entrySHA+".."+commit)
	if err != nil {
		return line, err
	}
	commits := strings.Fields(history)
	// The last element is commit itself; only earlier commits shift the line.
	for _, intermediate := range commits[:max(0, len(commits)-1)] {
		patch, err := patchFor(gitDir, path, intermediate, cache)
		if err != nil {
			return line, err
		}
		line = shiftLine(patch, line)
	}
	return line, nil
}

// shiftLine applies one commit's hunk line deltas to a tracked line. All
// hunk positions in one patch share the parent's coordinate system, so
// every hunk is compared against the unchanged original line and the
// offsets are accumulated separately; mutating the line mid-patch would
// compare later hunks against an already-shifted position. A zero-length
// old range is a pure insertion after its start line.
func shiftLine(patch string, line int) int {
	offset := 0
	for _, header := range diffHunkHeader.FindAllStringSubmatch(patch, -1) {
		oldStart, _ := strconv.Atoi(header[1])
		oldCount := 1
		if header[2] != "" {
			oldCount, _ = strconv.Atoi(header[2])
		}
		newCount := 1
		if header[4] != "" {
			newCount, _ = strconv.Atoi(header[4])
		}
		if oldCount == 0 {
			// Insertion after oldStart moves the line only when it sits
			// strictly below the insertion point.
			if oldStart < line {
				offset += newCount
			}
			continue
		}
		if oldStart+oldCount <= line {
			offset += newCount - oldCount
		}
	}
	return line + offset
}

// patchTouchesLine reports whether any hunk's old-side range covers line.
// The entry line is the line in the buggy (pre-fix) version, so the old side
// of the fix diff is the side that must cover it. A zero-length old range is
// a pure insertion: git places it "after line X", so the insertion site is
// the X/X+1 boundary and both lines count as touched.
func patchTouchesLine(patch string, line int) bool {
	for _, header := range diffHunkHeader.FindAllStringSubmatch(patch, -1) {
		start, _ := strconv.Atoi(header[1])
		count := 1
		if header[2] != "" {
			count, _ = strconv.Atoi(header[2])
		}
		if count == 0 {
			if line == start || line == start+1 {
				return true
			}
			continue
		}
		if line >= start && line < start+count {
			return true
		}
	}
	return false
}

func gitOutput(dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	out, err := runGit(full...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// runReplay implements `replay`: it runs the current review pipeline over
// every confirmed dataset entry (candidates are counted separately unless
// --include-candidates is set) and reports the catch rate per language and
// per defect pattern plus a per-entry verdict.
func runReplay(args []string) int {
	flags := flag.NewFlagSet("replay", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	datasetDir := flags.String("dataset", "", "dataset directory (env VERIFORGE_EVAL_DATASET_DIR)")
	includeCandidates := flags.Bool("include-candidates", false, "replay candidate entries too (they are counted separately otherwise)")
	analyzeURL := flags.String("analyze-url", "", "AI analyze endpoint (env VERIFORGE_AI_ANALYZE_URL)")
	out := flags.String("out", "", "machine-readable JSON report path (default replay-report.json)")
	timeout := flags.Duration("timeout", 0, "per-entry analyze timeout (env VERIFORGE_AI_ANALYZE_TIMEOUT)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	store, err := datasetStoreFromFlag(*datasetDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "replay: %v\n", err)
		return 2
	}
	listing, err := store.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "replay: %v\n", err)
		return 1
	}
	for _, problem := range listing.Errors {
		fmt.Fprintf(os.Stderr, "replay: skipping invalid dataset file: %s\n", problem)
	}
	replaySet, skipped := selectReplaySet(listing.Entries, *includeCandidates)
	worker := newReviewWorkerWithTimeout(nil, analyzeURLFromFlag(*analyzeURL), 0, replayTimeoutFromFlag(*timeout))
	report := ReplayReport{
		GeneratedAt:       time.Now().UTC().Format(time.RFC3339),
		DatasetDir:        store.Dir(),
		InvalidFiles:      listing.InvalidFiles,
		CandidatesSkipped: len(skipped),
		Entries:           []EntryVerdict{},
	}
	for i, entry := range replaySet {
		fmt.Printf("replay: %d/%d %s (%s %s)\n", i+1, len(replaySet), entry.ID, entry.Language, entry.DefectPattern)
		verdict := replayEntry(context.Background(), worker, entry)
		report.Entries = append(report.Entries, verdict)
		if verdict.Verdict == ReplayVerdictError {
			report.Errored++
		} else if verdict.Verdict == ReplayVerdictCaught {
			report.Caught++
		} else {
			report.Missed++
		}
	}
	report.Replayed = len(report.Entries)
	compileSummary(&report)
	outPath := *out
	if strings.TrimSpace(outPath) == "" {
		outPath = "replay-report.json"
	}
	if err := writeReplayReport(outPath, report); err != nil {
		fmt.Fprintf(os.Stderr, "replay: %v\n", err)
		return 1
	}
	printReplaySummary(os.Stdout, report, skipped)
	fmt.Printf("replay: machine-readable report written to %s\n", outPath)
	return 0
}

func analyzeURLFromFlag(url string) string {
	if strings.TrimSpace(url) != "" {
		return strings.TrimSpace(url)
	}
	return aiAnalyzeURLFromEnv()
}

func replayTimeoutFromFlag(timeout time.Duration) time.Duration {
	if timeout > 0 {
		return timeout
	}
	return workerHTTPTimeoutFromEnv()
}

// ReplayVerdicts are the per-entry outcomes of a replay run.
const (
	ReplayVerdictCaught = "caught"
	ReplayVerdictMissed = "missed"
	ReplayVerdictError  = "error"
)

// EntryVerdict is one replayed entry's outcome, including the finding that
// matched when the current pipeline caught the defect.
type EntryVerdict struct {
	ID         string        `json:"id"`
	Language   string        `json:"language"`
	Pattern    string        `json:"defect_pattern"`
	Kind       string        `json:"kind"`
	Status     string        `json:"status"`
	Verdict    string        `json:"verdict"`
	Finding    *eval.Finding `json:"matched_finding,omitempty"`
	Error      string        `json:"error,omitempty"`
	DurationMs int64         `json:"duration_ms,omitempty"`
}

// GroupSummary aggregates catch rates for one language or pattern.
type GroupSummary struct {
	Total  int     `json:"total"`
	Caught int     `json:"caught"`
	Missed int     `json:"missed"`
	Errors int     `json:"errors"`
	Rate   float64 `json:"rate"`
}

// ReplayReport is the machine-readable replay output.
type ReplayReport struct {
	GeneratedAt       string                  `json:"generated_at"`
	DatasetDir        string                  `json:"dataset_dir"`
	Replayed          int                     `json:"replayed"`
	Caught            int                     `json:"caught"`
	Missed            int                     `json:"missed"`
	Errored           int                     `json:"errored"`
	CandidatesSkipped int                     `json:"candidates_skipped"`
	InvalidFiles      int                     `json:"invalid_files"`
	Overall           GroupSummary            `json:"overall"`
	ByKind            map[string]GroupSummary `json:"by_kind"`
	ByLanguage        map[string]GroupSummary `json:"by_language"`
	ByPattern         map[string]GroupSummary `json:"by_pattern"`
	Entries           []EntryVerdict          `json:"entries"`
}

// selectReplaySet returns the entries to replay: confirmed entries plus
// candidates only when includeCandidates is set. Entries without replayable
// code are returned separately as skipped.
func selectReplaySet(entries []eval.Entry, includeCandidates bool) ([]eval.Entry, []eval.Entry) {
	set := []eval.Entry{}
	skipped := []eval.Entry{}
	for _, entry := range entries {
		if entry.Status == eval.StatusCandidate && !includeCandidates {
			skipped = append(skipped, entry)
			continue
		}
		if strings.TrimSpace(entry.FileContext.Path) == "" || strings.TrimSpace(entry.FileContext.Excerpt) == "" {
			skipped = append(skipped, entry)
			continue
		}
		set = append(set, entry)
	}
	return set, skipped
}

// replayEntry runs the real pipeline over one entry: the same worker code
// path (encode, POST /v1/analyze, decode, mapping) the review queue uses.
// A job-admission failure (for example an oversized excerpt) is an error
// verdict, not a miss: the entry never reached analysis.
func replayEntry(ctx context.Context, worker *reviewWorker, entry eval.Entry) EntryVerdict {
	verdict := EntryVerdict{ID: entry.ID, Language: entry.Language, Pattern: entry.DefectPattern, Kind: entry.Kind, Status: entry.Status}
	job := ReviewJob{
		JobID:      "replay:" + entry.ID,
		Repository: entry.Repository,
		CommitSHA:  entry.CommitSHA,
		Mode:       "review",
		Contents:   []ReviewContentItem{{Path: entry.FileContext.Path, Content: entry.FileContext.Excerpt}},
	}
	if err := validateReviewJob(job); err != nil {
		verdict.Verdict = ReplayVerdictError
		verdict.Error = "review job admission failed: " + err.Error()
		return verdict
	}
	start := time.Now()
	findings, _, err := worker.analyze(ctx, job)
	verdict.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		verdict.Verdict = ReplayVerdictError
		verdict.Error = err.Error()
		return verdict
	}
	if matched, ok := matchFinding(findings, entry); ok {
		verdict.Verdict = ReplayVerdictCaught
		verdict.Finding = &matched
		return verdict
	}
	verdict.Verdict = ReplayVerdictMissed
	return verdict
}

// replayLineWindow is how far a pipeline finding may sit from the recorded
// defect line and still count as catching the same defect.
const replayLineWindow = 5

// matchFinding looks for a finding on the entry's file at (or near) the
// recorded defect line. The pipeline numbers the excerpt from its own first
// line, so an excerpt that starts mid-file (FileContext.StartLine > 1) is
// translated back to absolute file coordinates before comparing. When the
// entry has no line, any finding on the file counts.
func matchFinding(findings []ReviewFinding, entry eval.Entry) (eval.Finding, bool) {
	if entry.Kind == eval.KindSeedFixture {
		// An explicit StartLine locates the excerpt in the file, so its
		// coordinates decide and the hunk map must not override them for a
		// numbered excerpt. A zero StartLine means the same thing as one when
		// the map places the excerpt at the file's first line, because the
		// dataset contract reads both as first-line coordinates. Unnumbered
		// excerpts (spliced or cut straight from the diff) have no
		// coordinates, so the hunk map is their only placement and a line it
		// rejects stays a miss.
		if entry.FileContext.StartLine >= 1 || seedExcerptStartsAtFirstLine(entry) {
			return matchComparatorWindow(findings, entry)
		}
		return matchSeedFinding(findings, entry)
	}
	return matchComparatorWindow(findings, entry)
}

// matchComparatorWindow matches a finding by translating its excerpt line to
// file coordinates and comparing it with the comparator line, with
// replayLineWindow lines of slack either way. An entry without a line matches
// any finding on the file.
func matchComparatorWindow(findings []ReviewFinding, entry eval.Entry) (eval.Finding, bool) {
	line := entry.ComparatorFinding.Line
	offset := entry.FileContext.StartLine - 1
	if offset < 0 {
		offset = 0
	}
	for _, f := range findings {
		if !sameReviewFile(f.File, entry.FileContext.Path) {
			continue
		}
		absolute := f.Line
		if absolute > 0 && offset > 0 {
			absolute += offset
		}
		if line == 0 || absolute == 0 || (absolute >= line-replayLineWindow && absolute <= line+replayLineWindow) {
			return eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence}, true
		}
	}
	return eval.Finding{}, false
}

// excerptLine ties one excerpt position to the file line it came from. Seed
// fixtures can splice several files into one excerpt, so the file travels
// with the line.
type excerptLine struct {
	line int
	file string
}

// seedExcerptLines maps a seed fixture's excerpt back to file lines. Seed
// entries store the pre-fix side of every hunk in one excerpt and leave
// FileContext.StartLine unset, so the excerpt's own numbering is not file
// numbering: line 9 of the blob may be line 27 of the file. It walks the
// diff hunks reading the old side (context and removed lines) to place each
// excerpt line back on its file line, and reports the regions the fix changed:
// removed lines and the insertion point of each added line.
//
// The excerpt may stop early (truncated) or splice several files together.
// When the walk runs out of matching lines, the positions mapped so far are
// still returned: they agree with the excerpt, so a partial map still places
// findings correctly. The mapping fails only when nothing aligned or the diff
// changes nothing.
func seedExcerptLines(diffHunk, excerpt string) ([]excerptLine, []excerptLine, bool) {
	if strings.TrimSpace(diffHunk) == "" || excerpt == "" {
		return nil, nil, false
	}
	excerptLines := strings.Split(strings.TrimSuffix(excerpt, "\n"), "\n")
	positions := make([]excerptLine, 0, len(excerptLines))
	changed := make([]excerptLine, 0, len(excerptLines))
	aligned := true
	next := 0
	file := ""
	line := 0

	diffLines := strings.Split(diffHunk, "\n")
	for i := 0; i < len(diffLines); i++ {
		raw := diffLines[i]
		if f, ok := diffHeaderPath(raw); ok {
			file = f
			continue
		}
		if !strings.HasPrefix(raw, "@@ ") {
			continue
		}
		m := diffHunkHeader.FindStringSubmatch(raw)
		if m == nil {
			continue
		}
		start, err := strconv.Atoi(m[1])
		if err != nil || start < 1 {
			start = 1
		}
		line = start
		for i+1 < len(diffLines) {
			nextRaw := diffLines[i+1]
			if strings.HasPrefix(nextRaw, "@@ ") || strings.HasPrefix(nextRaw, "diff --git ") {
				break
			}
			i++
			if strings.HasPrefix(nextRaw, `\`) {
				continue
			}
			switch {
			case strings.HasPrefix(nextRaw, "+"):
				// An added line has no pre-fix line of its own; the code it
				// replaced starts at the current position, which is where the
				// excerpt shows the old side.
				changed = append(changed, excerptLine{line: line, file: file})
				continue
			case strings.HasPrefix(nextRaw, "-"):
				changed = append(changed, excerptLine{line: line, file: file})
			case !strings.HasPrefix(nextRaw, " "):
				continue
			}
			content := nextRaw[1:]
			if aligned {
				// Joined hunks can leave a blank line in the excerpt; skip it
				// when the hunk's own line is not blank, keeping one
				// placeholder per excerpt line so indexes stay aligned.
				for next < len(excerptLines) && strings.TrimSpace(excerptLines[next]) == "" && strings.TrimSpace(content) != "" {
					positions = append(positions, excerptLine{})
					next++
				}
				if next >= len(excerptLines) || strings.TrimSpace(excerptLines[next]) != strings.TrimSpace(content) {
					aligned = false
				} else {
					positions = append(positions, excerptLine{line: line, file: file})
					next++
				}
			}
			line++
		}
	}
	if len(positions) == 0 || len(changed) == 0 {
		return nil, nil, false
	}
	return positions, changed, true
}

// seedExcerptStartsAtFirstLine reports whether a zero StartLine is the
// dataset contract's "numbered from the file's first line", which it defines
// as the same thing as StartLine 1. Only a contiguous excerpt that the hunk
// map places at file line 1 qualifies; a spliced excerpt with blank
// separators is not located, so zero keeps meaning "not provided" for it.
func seedExcerptStartsAtFirstLine(entry eval.Entry) bool {
	excerpt := entry.FileContext.Excerpt
	if excerpt == "" {
		return false
	}
	mapped, _, ok := seedExcerptLines(entry.DiffHunk, excerpt)
	if ok && len(mapped) > 0 {
		if mapped[0].line != 1 {
			return false
		}
		for _, line := range mapped {
			if line.line == 0 {
				return false
			}
		}
		return true
	}
	// The hunk could not place the excerpt, so shape and the first hunk's
	// start are the only evidence left that it is numbered from line 1. A
	// spliced excerpt keeps zero meaning "not provided" either way.
	if strings.Contains(excerpt, "\n\n") {
		return false
	}
	return firstHunkOldStart(entry.DiffHunk) == 1
}

// firstHunkOldStart returns the old-file start line of the first hunk header,
// or 0 when the diff has none.
func firstHunkOldStart(diffHunk string) int {
	for _, raw := range strings.Split(diffHunk, "\n") {
		if !strings.HasPrefix(raw, "@@ ") {
			continue
		}
		m := diffHunkHeader.FindStringSubmatch(raw)
		if m == nil {
			return 0
		}
		start, err := strconv.Atoi(m[1])
		if err != nil {
			return 0
		}
		return start
	}
	return 0
}

// diffHeaderPath reads the file a unidiff header line names: the b/ side of a
// "diff --git" line, or the path after "+++ "/"--- ". It reports false for
// /dev/null and for lines that are not file headers.
func diffHeaderPath(raw string) (string, bool) {
	switch {
	case strings.HasPrefix(raw, "diff --git "):
		rest := strings.TrimPrefix(raw, "diff --git ")
		if i := strings.LastIndex(rest, " b/"); i >= 0 {
			return trimDiffSide(rest[i+3:], "b/")
		}
	case strings.HasPrefix(raw, "+++ "):
		return trimDiffSide(strings.TrimPrefix(raw, "+++ "), "b/")
	case strings.HasPrefix(raw, "--- "):
		return trimDiffSide(strings.TrimPrefix(raw, "--- "), "a/")
	}
	return "", false
}

func trimDiffSide(path, prefix string) (string, bool) {
	path = strings.TrimSpace(path)
	if unquoted, err := strconv.Unquote(path); err == nil {
		path = unquoted
	}
	if path == "" || path == "/dev/null" {
		return "", false
	}
	path = strings.TrimPrefix(path, prefix)
	return path, path != ""
}

// matchSeedFinding matches a finding through the excerpt line map. A seed
// fixture is a fix commit: its comparator line is only the first hunk's start,
// so the defect can sit anywhere the commit touched. A finding counts when the
// excerpt line it names maps back into one of those changed regions, in the
// file the hunk came from.
func matchSeedFinding(findings []ReviewFinding, entry eval.Entry) (eval.Finding, bool) {
	mapped, changed, ok := seedExcerptLines(entry.DiffHunk, entry.FileContext.Excerpt)
	if !ok {
		return eval.Finding{}, false
	}
	for _, f := range findings {
		if !sameReviewFile(f.File, entry.FileContext.Path) {
			continue
		}
		matched := f.Line == 0
		if f.Line > 0 && f.Line <= len(mapped) {
			target := mapped[f.Line-1]
			if target.line == 0 {
				continue
			}
			if target.file == "" || sameReviewFile(target.file, entry.FileContext.Path) {
				for _, anchor := range changed {
					if target.file != "" && anchor.file != "" && !sameReviewFile(target.file, anchor.file) {
						continue
					}
					if anchor.line >= target.line-replayLineWindow && anchor.line <= target.line+replayLineWindow {
						matched = true
						break
					}
				}
			}
		}
		if matched {
			return eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence}, true
		}
	}
	return eval.Finding{}, false
}

func compileSummary(report *ReplayReport) {
	report.Overall = groupFor(report.Entries)
	report.ByKind = map[string]GroupSummary{}
	report.ByLanguage = map[string]GroupSummary{}
	report.ByPattern = map[string]GroupSummary{}
	for _, verdict := range report.Entries {
		accumulate(report.ByKind, verdict.Kind, verdict)
		accumulate(report.ByLanguage, verdict.Language, verdict)
		accumulate(report.ByPattern, verdict.Pattern, verdict)
	}
	finalize(report.ByKind)
	finalize(report.ByLanguage)
	finalize(report.ByPattern)
}

func accumulate(groups map[string]GroupSummary, key string, verdict EntryVerdict) {
	group := groups[key]
	switch verdict.Verdict {
	case ReplayVerdictCaught:
		group.Caught++
	case ReplayVerdictError:
		group.Errors++
	case ReplayVerdictMissed:
		group.Missed++
	}
	group.Total++
	groups[key] = group
}

func finalize(groups map[string]GroupSummary) {
	for key, group := range groups {
		if group.Total > 0 {
			group.Rate = float64(group.Caught) / float64(group.Total)
		}
		groups[key] = group
	}
}

func groupFor(verdicts []EntryVerdict) GroupSummary {
	group := GroupSummary{Total: len(verdicts)}
	for _, verdict := range verdicts {
		switch verdict.Verdict {
		case ReplayVerdictCaught:
			group.Caught++
		case ReplayVerdictError:
			group.Errors++
		case ReplayVerdictMissed:
			group.Missed++
		}
	}
	if group.Total > 0 {
		group.Rate = float64(group.Caught) / float64(group.Total)
	}
	return group
}

func writeReplayReport(path string, report ReplayReport) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("encode replay report: %w", err)
	}
	// A reused report path can carry a looser mode from an earlier run;
	// restrict it before new finding evidence is written, since the 0600
	// in the write below only applies to files this call creates.
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("protect replay report: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write replay report: %w", err)
	}
	return nil
}

func printReplaySummary(out *os.File, report ReplayReport, skipped []eval.Entry) {
	fmt.Fprintln(out, "")
	fmt.Fprintf(out, "Replay summary (%d replayed, %d candidates skipped, %d invalid files)\n", report.Replayed, report.CandidatesSkipped, report.InvalidFiles)
	fmt.Fprintf(out, "overall: %d/%d caught (%.1f%%), %d missed, %d errored\n",
		report.Overall.Caught, report.Overall.Total, report.Overall.Rate*100, report.Overall.Missed, report.Overall.Errors)
	printGroupTable(out, "language", report.ByLanguage)
	printGroupTable(out, "defect pattern", report.ByPattern)
	printGroupTable(out, "kind", report.ByKind)
	if len(skipped) > 0 {
		fmt.Fprintf(out, "\nskipped entries (%d):\n", len(skipped))
		for _, entry := range skipped {
			fmt.Fprintf(out, "  %s (%s, %s, %s)\n", entry.ID, entry.Status, entry.Language, entry.DefectPattern)
		}
	}
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "per-entry verdicts:")
	for _, verdict := range report.Entries {
		line := fmt.Sprintf("  %-24s %-11s %-16s %-8s %s", verdict.ID, verdict.Language, verdict.Pattern, verdict.Kind, verdict.Verdict)
		if verdict.Finding != nil {
			line += fmt.Sprintf(" -> %s", verdict.Finding.Title)
		}
		if verdict.Error != "" {
			line += fmt.Sprintf(" (%s)", verdict.Error)
		}
		fmt.Fprintln(out, line)
	}
}

func printGroupTable(out *os.File, label string, groups map[string]GroupSummary) {
	fmt.Fprintf(out, "\nby %s:\n", label)
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := groups[key]
		fmt.Fprintf(out, "  %-22s %3d/%-3d caught (%5.1f%%)  missed %d  errored %d\n", key, group.Caught, group.Total, group.Rate*100, group.Missed, group.Errors)
	}
}

// runGit executes git with the given arguments and returns stdout. Git is a
// CLI-only dependency (confirm), never used by the HTTP server.
func runGit(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		reason := strings.TrimSpace(stderr.String())
		if reason != "" {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, reason)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}
