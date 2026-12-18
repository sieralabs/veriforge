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

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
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
	case "build-embed-index":
		return runBuildEmbedIndex(args[1:]), true
	case "sync-0gm-memory":
		return runSyncZeroGMMemory(args[1:]), true
	case "benchmark-retrieval":
		return runBenchmarkRetrieval(args[1:]), true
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
	// Export-staged candidates belong to the platform export flow:
	// promotion happens there only after the completion marker is
	// durable. Confirming one here would publish staged evidence
	// behind that flow's back.
	if entry.Origin == missedExportOrigin {
		fmt.Fprintf(os.Stderr, "confirm: entry %s is an export-staged candidate; confirm it through the missed-findings export instead\n", entry.ID)
		return 1
	}
	now := time.Now().UTC()
	confirmedBy := ""
	switch {
	case *reproduced:
		confirmedBy = "manual" + confirmBySuffix(*by)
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
		confirmedBy = "fix-commit" + confirmBySuffix(*by)
	}
	// Re-validate against the locked current state so a concurrent
	// export adoption cannot be overwritten by this stale read (or
	// vice versa): the platform routes its conditional replace through
	// the same store lock.
	flipped := false
	final, err := store.UpdateFunc(entry.ID, func(existing eval.Entry) (eval.Entry, bool, error) {
		if existing.Status == eval.StatusConfirmed {
			return existing, false, nil
		}
		if existing.Origin != entry.Origin || existing.CommitSHA != entry.CommitSHA || existing.FileContext.Path != entry.FileContext.Path || existing.FileContext.Excerpt != entry.FileContext.Excerpt || existing.FileContext.StartLine != entry.FileContext.StartLine || existing.ComparatorFinding.Line != entry.ComparatorFinding.Line || existing.ComparatorFinding.Text != entry.ComparatorFinding.Text {
			return existing, false, fmt.Errorf("entry changed during confirm; retry")
		}
		existing.Status = eval.StatusConfirmed
		existing.ConfirmedAt = &now
		existing.ConfirmedBy = confirmedBy
		flipped = true
		return existing, true, nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "confirm: %v\n", err)
		return 1
	}
	if !flipped {
		fmt.Printf("confirm: entry %s is already confirmed (by %s)\n", final.ID, final.ConfirmedBy)
		return 0
	}
	fmt.Printf("confirm: entry %s is now confirmed (by %s)\n", final.ID, final.ConfirmedBy)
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
	// Candidates share most of their first-parent history. Memoize first-parent
	// links, descendancy, patches, and translated line positions per commit so
	// each commit along any shared first-parent chain is processed at most once,
	// bounded by a work budget.
	const maxConfirmCommitsVisited = 4096
	patches := make(map[string]string)
	firstParent := make(map[string]string)
	descendantCache := map[string]bool{entrySHA: true}
	lineBefore := make(map[string]int)
	lineAfter := map[string]int{entrySHA: line}
	commitsVisited := 0

	getFirstParent := func(commit string) (string, error) {
		if p, ok := firstParent[commit]; ok {
			return p, nil
		}
		lineOut, err := gitOutput(gitDir, "rev-list", "--parents", "-n", "1", commit)
		if err != nil {
			return "", err
		}
		fields := strings.Fields(lineOut)
		p := ""
		if len(fields) >= 2 {
			p = fields[1]
		}
		firstParent[commit] = p
		return p, nil
	}

	// resolveCommit checks whether commit sits on a first-parent chain rooted at
	// entrySHA and computes the translated defect line at commit's parent,
	// caching every intermediate commit so shared prefixes are never rewalked.
	resolveCommit := func(commit string) (bool, int, error) {
		if desc, ok := descendantCache[commit]; ok {
			if !desc {
				return false, 0, nil
			}
			return true, lineBefore[commit], nil
		}
		var uncomputed []string
		cur := commit
		rootDescendant := false
		baseLine := line
		for {
			if desc, ok := descendantCache[cur]; ok {
				rootDescendant = desc
				if desc {
					baseLine = lineAfter[cur]
				}
				break
			}
			commitsVisited++
			if commitsVisited > maxConfirmCommitsVisited {
				return false, 0, fmt.Errorf("confirm history walk exceeded budget of %d commits", maxConfirmCommitsVisited)
			}
			uncomputed = append(uncomputed, cur)
			p, err := getFirstParent(cur)
			if err != nil {
				return false, 0, err
			}
			if p == "" {
				rootDescendant = false
				break
			}
			cur = p
		}
		if !rootDescendant {
			for _, c := range uncomputed {
				descendantCache[c] = false
			}
			return false, 0, nil
		}
		curLine := baseLine
		for i := len(uncomputed) - 1; i >= 0; i-- {
			c := uncomputed[i]
			descendantCache[c] = true
			lineBefore[c] = curLine
			patch, err := patchFor(gitDir, path, c, patches)
			if err != nil {
				return false, 0, err
			}
			curLine = shiftLine(patch, curLine)
			lineAfter[c] = curLine
		}
		return true, lineBefore[commit], nil
	}

	// rev-list returns newest first; walking newest first prefers the most
	// recent confirming fix when several exist.
	var confirmed string
	for _, commit := range strings.Fields(candidates) {
		descendant, lineAtParent, err := resolveCommit(commit)
		if err != nil {
			return "", err
		}
		if !descendant {
			continue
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
	worker := newReviewWorkerFromEnvWithTimeout(nil, analyzeURLFromFlag(*analyzeURL), 0, replayTimeoutFromFlag(*timeout))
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
	ID          string        `json:"id"`
	Language    string        `json:"language"`
	Pattern     string        `json:"defect_pattern"`
	Kind        string        `json:"kind"`
	Status      string        `json:"status"`
	Verdict     string        `json:"verdict"`
	ModelStatus string        `json:"model_status,omitempty"`
	Finding     *eval.Finding `json:"matched_finding,omitempty"`
	Error       string        `json:"error,omitempty"`
	DurationMs  int64         `json:"duration_ms,omitempty"`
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
		JobID:       "replay:" + entry.ID,
		Repository:  entry.Repository,
		CommitSHA:   entry.CommitSHA,
		Mode:        "review",
		Contents:    []ReviewContentItem{{Path: entry.FileContext.Path, Content: entry.FileContext.Excerpt}},
		contentKind: bugbank.ContentKindSource,
	}
	if err := validateReviewJob(job); err != nil {
		verdict.Verdict = ReplayVerdictError
		verdict.Error = "review job admission failed: " + err.Error()
		return verdict
	}
	start := time.Now()
	outcome, err := worker.analyze(ctx, job)
	verdict.DurationMs = time.Since(start).Milliseconds()
	verdict.ModelStatus = outcome.modelStatus
	if err != nil {
		verdict.Verdict = ReplayVerdictError
		verdict.Error = err.Error()
		return verdict
	}
	if matched, ok := matchFinding(outcome.findings, entry); ok {
		verdict.Verdict = ReplayVerdictCaught
		verdict.Finding = &matched
		return verdict
	}
	// An unmatched finding in an incomplete chunked review is not a miss:
	// coverage.Complete is false exactly when a chunk failed, was not
	// dispatched, or the review was cancelled, so the finding may never
	// have been checked. Report the outcome as an error and name what
	// happened instead of counting it against the model. A single-pass
	// review keeps the historical miss: its nil coverage is always
	// complete.
	if outcome.coverage != nil && !outcome.coverage.Complete {
		verdict.Verdict = ReplayVerdictError
		verdict.Error = incompleteChunkedReplayMessage(outcome.coverage)
		return verdict
	}
	verdict.Verdict = ReplayVerdictMissed
	return verdict
}

// incompleteChunkedReplayMessage names why an unmatched finding in an
// incomplete chunked review is an error, not a miss.
func incompleteChunkedReplayMessage(coverage *openReviewCoverage) string {
	notReviewed := coverage.ChunksTotal - coverage.ChunksReviewed
	if notReviewed <= 0 {
		return "chunked review coverage is incomplete; the finding could not be checked"
	}
	return fmt.Sprintf("chunked review coverage is incomplete: %d of %d chunks were not reviewed, so the finding could not be checked", notReviewed, coverage.ChunksTotal)
}

// replayLineWindow is how far a pipeline finding may sit from the recorded
// defect line and still count as catching the same defect.
const replayLineWindow = 5

// hunkHeaderRE matches the hunk header that opens each section of a diff.
var hunkHeaderRE = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// excerptLine is one line of a seed fixture's excerpt in file coordinates:
// the file line it was taken from.
type excerptLine struct {
	line int
	// file is the path the line belongs to when the diff carries file
	// headers. Header-less fixtures leave it empty and keep the previous
	// single-file behaviour.
	file string
}

// oldLine is one pre-fix line of a diff hunk: its text, file line and the
// file it came from.
type oldLine struct {
	text string
	line int
	file string
}

// splitExcerptLines splits an excerpt the way the diff walk counts it: one
// terminal newline ends the last line instead of opening an empty one, and a
// carriage return left by CRLF endings is dropped so an excerpt stored with
// Windows endings still aligns with the LF lines of a hunk.
// pythonLineBreak matches every separator Python's str.splitlines treats as a
// line boundary. The service numbers an excerpt with splitlines(), so the
// matcher has to cut it the same way or a finding after U+2028, U+0085 or a
// form feed is looked up on the wrong excerpt line. The diff side is protocol
// text and keeps splitting on LF alone.
var pythonLineBreak = regexp.MustCompile("\r\n|[\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029]")

var lineBreakSeparators = []string{"\r\n", "\n", "\r", "\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029"}

// splitExcerptLines cuts excerpt text into the lines the service numbered it
// by: str.splitlines() separators, and no trailing empty line for a final
// separator.
func splitExcerptLines(excerpt string) []string {
	for _, sep := range lineBreakSeparators {
		if strings.HasSuffix(excerpt, sep) {
			excerpt = strings.TrimSuffix(excerpt, sep)
			break
		}
	}
	if excerpt == "" {
		return nil
	}
	return pythonLineBreak.Split(excerpt, -1)
}

// seedExcerptLines maps a seed fixture's excerpt back to file lines. Seed
// entries store the pre-fix side of every hunk in one excerpt and leave
// StartLine unset, so their line numbers are excerpt positions, never file
// lines. Walking the hunks recovers both the mapping and the lines the fix
// changed; alignment stops at the first line that does not match the excerpt,
// which keeps a truncated diff from producing a wrong mapping.
//
// A fix commit can touch more than one file and its hunks are concatenated
// into the same excerpt. When the diff carries file headers, every mapped
// line and changed anchor keeps the file it came from, so a finding is not
// credited for the recorded file because a companion file changed nearby.
func seedExcerptLines(diffHunk, excerpt string) ([]excerptLine, []excerptLine, bool) {
	if diffHunk == "" || excerpt == "" {
		return nil, nil, false
	}
	excerptLines := splitExcerptLines(excerpt)
	var old []oldLine
	var changed []excerptLine
	inHunk := false
	fileLine := 0
	file := ""
	for _, raw := range strings.Split(diffHunk, "\n") {
		if m := hunkHeaderRE.FindStringSubmatch(raw); m != nil {
			fileLine, _ = strconv.Atoi(m[1])
			inHunk = true
			continue
		}
		if !inHunk {
			// File headers sit between hunks; content lines inside a hunk
			// start with a space, + or -, so a header is only read here.
			if header, ok := diffFileHeader(raw); ok {
				file = header
			}
			continue
		}
		switch {
		case strings.HasPrefix(raw, `\`):
			// "\ No newline at end of file" marker, not a content line.
		case strings.HasPrefix(raw, "-"):
			old = append(old, oldLine{text: raw[1:], line: fileLine, file: file})
			changed = append(changed, excerptLine{line: fileLine, file: file})
			fileLine++
		case strings.HasPrefix(raw, "+"):
			// An added line has no pre-fix line; the hunk changed the code at
			// the insertion point, so that position is an anchor.
			changed = append(changed, excerptLine{line: fileLine, file: file})
		case strings.HasPrefix(raw, " "):
			old = append(old, oldLine{text: raw[1:], line: fileLine, file: file})
			fileLine++
		default:
			// Any other line (diff --git, index, ---, +++) ends the hunk.
			inHunk = false
		}
	}
	// A diff line can carry a separator Git keeps inline (U+2028 and
	// friends) that the service counts as a line break, so one old line can
	// cover several excerpt lines; expand it the same way before aligning,
	// or alignment stops at that line and drops every later mapping.
	expanded := make([]oldLine, 0, len(old))
	for _, entry := range old {
		// Split the physical line directly so empty segments (a blank
		// context line, or a separator right before the LF) survive.
		for _, segment := range pythonLineBreak.Split(strings.TrimSuffix(entry.text, "\r"), -1) {
			expanded = append(expanded, oldLine{text: segment, line: entry.line, file: entry.file})
		}
	}
	mapped := make([]excerptLine, 0, len(expanded))
	for i, entry := range expanded {
		if i >= len(excerptLines) || excerptLines[i] != entry.text {
			break
		}
		mapped = append(mapped, excerptLine{line: entry.line, file: entry.file})
	}
	if len(mapped) == 0 || len(changed) == 0 {
		return nil, nil, false
	}
	return mapped, changed, true
}

// diffFileHeader reads the file path from a unified-diff header line. It
// reports false for every other line and for /dev/null, which keeps the path
// declared by the preceding "diff --git" line.
func diffFileHeader(raw string) (string, bool) {
	switch {
	case strings.HasPrefix(raw, "+++ "):
		path := cleanDiffPath(strings.TrimPrefix(raw, "+++ "))
		return path, path != ""
	case strings.HasPrefix(raw, "diff --git "):
		rest := strings.TrimPrefix(raw, "diff --git ")
		// A quoted header separates the two paths with `" "`, and a quoted
		// path can itself contain spaces, so split on the last separator.
		if i := strings.LastIndex(rest, `" "`); i >= 0 {
			path := cleanDiffPath(rest[i+2:])
			return path, path != ""
		}
		if i := strings.LastIndex(rest, " b/"); i >= 0 {
			path := cleanDiffPath(rest[i+1:])
			return path, path != ""
		}
	}
	return "", false
}

// cleanDiffPath drops the a/ or b/ prefix and any trailing timestamp from a
// diff header path, decoding the C-style quoting Git applies to paths with
// non-ASCII or special characters (+++ "b/tool/caf\303\251.go").
func cleanDiffPath(path string) string {
	path = strings.TrimSpace(path)
	if i := strings.IndexByte(path, '\t'); i >= 0 {
		path = path[:i]
	}
	if decoded, ok := unquoteDiffPath(path); ok {
		path = decoded
	}
	if path == "/dev/null" {
		return ""
	}
	path = strings.TrimPrefix(path, "a/")
	path = strings.TrimPrefix(path, "b/")
	return path
}

// unquoteDiffPath decodes the quoted form Git uses for paths that are not
// plain ASCII. The escapes are Go's (\303 octal, \" and \\), so Unquote reads
// them directly.
func unquoteDiffPath(path string) (string, bool) {
	if len(path) < 2 || path[0] != '"' || path[len(path)-1] != '"' {
		return "", false
	}
	decoded, err := strconv.Unquote(path)
	if err != nil {
		return "", false
	}
	return decoded, true
}

// matchSeedFinding checks a seed fixture's findings against the lines its fix
// commit changed. A finding counts when the excerpt line it names maps to a
// file line within replayLineWindow of a changed line, which is the same
// tolerance the recorded-line match uses. A mapped line is only compared with
// anchors from its own file, so a multi-file fix commit cannot credit a
// finding on the recorded file for a change in a companion file.
func matchSeedFinding(findings []ReviewFinding, path string, mapped []excerptLine, changed []excerptLine) (eval.Finding, bool) {
	for _, f := range findings {
		if !sameReviewFile(f.File, path) {
			continue
		}
		matched := f.Line == 0
		if f.Line > 0 && f.Line <= len(mapped) {
			target := mapped[f.Line-1]
			if seedLineMatchesPath(target.file, path) {
				for _, anchor := range changed {
					if target.file != "" && anchor.file != "" && target.file != anchor.file {
						continue
					}
					if target.line >= anchor.line-replayLineWindow && target.line <= anchor.line+replayLineWindow {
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

// seedLineMatchesPath reports whether a mapped excerpt line belongs to the
// entry's recorded file. Header-less fixtures carry no file identity and keep
// the previous single-file behaviour.
func seedLineMatchesPath(file, path string) bool {
	if file == "" || path == "" {
		return true
	}
	return sameReviewFile(file, path)
}

// diffHunk is one unified-diff hunk in old-side coordinates.
type diffHunk struct {
	start int
	lines []string
	// changed holds the absolute old-side lines this hunk changes: every
	// removed line, and the old-side line each run of added lines lands
	// after. Clamped to the hunk's old-side range once the hunk is parsed.
	changed map[int]bool
}

// diffHunks parses every hunk of a diff, keeping the old-side lines (context
// and removed) so a hunk body can be indexed by file line. The excerpt is the
// buggy revision, which is the side the diff removes from. File headers are
// only skipped outside hunk bodies: inside one, a removed statement such as
// "--counter;" renders as "---counter;" and counts as a removed line.
func diffHunks(diff string) []diffHunk {
	var hunks []diffHunk
	var cur *diffHunk
	finish := func() {
		if cur == nil {
			return
		}
		last := cur.start + len(cur.lines) - 1
		for line := range cur.changed {
			if line < cur.start || line > last {
				delete(cur.changed, line)
			}
		}
	}
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "diff --git") {
			finish()
			cur = nil
			continue
		}
		if strings.HasPrefix(line, "@@") {
			finish()
			cur = nil
			if start, ok := hunkOldStart(line); ok {
				hunks = append(hunks, diffHunk{start: start, changed: map[int]bool{}})
				cur = &hunks[len(hunks)-1]
			}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "-"):
			cur.changed[cur.start+len(cur.lines)] = true
			cur.lines = append(cur.lines, line[1:])
		case strings.HasPrefix(line, "+"):
			// Additions land between the old lines around them; both sides
			// are anchors because the excerpt shows the context, not the
			// added text.
			if n := len(cur.lines); n > 0 {
				cur.changed[cur.start+n-1] = true
			}
			cur.changed[cur.start+len(cur.lines)] = true
		case strings.HasPrefix(line, "\\"):
		case strings.HasPrefix(line, " "):
			cur.lines = append(cur.lines, line[1:])
		}
	}
	finish()
	return hunks
}

// hunkOldStart parses the old-side start line out of a hunk header
// ("@@ -old,count +new,count @@ section").
func hunkOldStart(header string) (int, bool) {
	for _, field := range strings.Fields(header) {
		if !strings.HasPrefix(field, "-") {
			continue
		}
		start, _, _ := strings.Cut(field[1:], ",")
		n, err := strconv.Atoi(start)
		if err != nil || n <= 0 {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// excerptStartLine locates the excerpt in the diff's old-side content and
// returns the file line its first line sits on. Leading blank excerpt lines
// are counted back from the anchor line so the offset matches the excerpt the
// pipeline numbered. A placement is only usable when it is unique: an excerpt
// that occurs twice cannot say which occurrence a finding meant.
func excerptStartLine(diff, excerpt string) (int, bool) {
	return completeExcerptStart(diff, excerpt)
}

// trimJoin joins hunk or excerpt lines with newlines after trimming each one,
// so a complete placement compares text rather than indentation differences
// between the diff and the excerpt.
func trimJoin(lines []string) string {
	trimmed := make([]string, len(lines))
	for i, line := range lines {
		trimmed[i] = strings.TrimSpace(line)
	}
	return strings.Join(trimmed, "\n")
}

// completeExcerptStart returns the file line on which the whole excerpt sits
// inside one hunk, when exactly one such placement exists. A partial run, an
// excerpt that occurs twice, or an unplaceable excerpt has no complete
// placement. The scan stops at the second placement, so a long repetitive hunk
// stays linear.
func completeExcerptStart(diff, excerpt string) (int, bool) {
	hunks := diffHunks(diff)
	lines := strings.Split(excerpt, "\n")
	if n := len(lines); n > 1 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	// Leading blank excerpt lines are real excerpt lines: a blank must match a
	// blank old-side line at that position. Dropping them before the search
	// lets a non-blank old line stand in for a blank one and shifts the
	// placement, so only the synthetic line after a terminal newline goes.
	needle := trimJoin(lines)
	if len(hunks) == 0 || strings.TrimSpace(needle) == "" {
		return 0, false
	}
	placements := 0
	found := 0
	for _, h := range hunks {
		text := trimJoin(h.lines)
		for from := 0; from+len(needle) <= len(text); {
			idx := strings.Index(text[from:], needle)
			if idx < 0 {
				break
			}
			pos := from + idx
			if (pos == 0 || text[pos-1] == '\n') &&
				(pos+len(needle) == len(text) || text[pos+len(needle)] == '\n') {
				placements++
				found = h.start + strings.Count(text[:pos], "\n")
				if placements > 1 {
					// Two placements settle the ambiguity, and stopping
					// here keeps a long repetitive hunk linear.
					return 0, false
				}
			}
			from = pos + 1
		}
	}
	if placements != 1 || found <= 0 {
		return 0, false
	}
	return found, true
}

// seedExcerptNumbered reports whether a seed fixture's excerpt carries file
// coordinates of its own: an explicit start_line, a unique complete placement
// inside one hunk, or a map that proves the excerpt begins at the file's first
// line. A numbered excerpt is matched through the comparator window, and a
// partial hunk-map run must not shift it; an unnumbered one has no placement
// but the hunk map.
func seedExcerptNumbered(entry eval.Entry, placedWhole bool) bool {
	if entry.FileContext.StartLine >= 1 || placedWhole {
		return true
	}
	return seedExcerptStartsAtFirstLine(entry)
}

// seedExcerptStartsAtFirstLine reports whether the hunk map places every
// excerpt line contiguously from the file's first line. A zero start_line is
// then the same coordinate as one, because the dataset reads both as
// first-line numbering. A spliced excerpt, or a map that misses any line, has
// no such start.
func seedExcerptStartsAtFirstLine(entry eval.Entry) bool {
	excerpt := entry.FileContext.Excerpt
	if excerpt == "" {
		return false
	}
	mapped, _, ok := seedExcerptLines(entry.DiffHunk, excerpt)
	if !ok || len(mapped) != excerptLineCount(excerpt) {
		return false
	}
	for i, m := range mapped {
		if m.line != i+1 || !seedLineMatchesPath(m.file, entry.FileContext.Path) {
			return false
		}
	}
	return true
}

// seedLineMapRun is the shortest run of excerpt lines a hunk must hold
// contiguously before the map trusts it as that hunk's fragment; a one-line
// coincidence cannot place a longer excerpt.
const seedLineMapRun = 2

// seedExcerptLineMap maps each 0-based excerpt line of a seed fixture to the
// absolute file line it came from. Imported fixtures splice a few context
// lines from every hunk into one excerpt, so no single offset places the
// later hunks. Each hunk is aligned in order: the longest run of the
// remaining excerpt lines that appears contiguously in the hunk's old side is
// mapped, the cursor moves past it, and a hunk that cannot place a run of
// seedLineMapRun lines leaves the rest of the excerpt unmapped rather than
// guessing. The second return value holds the absolute old-side lines the
// diff changes, so a finding anywhere the fix touched can count.
func seedExcerptLineMap(diff, excerpt string) (map[int]int, map[int]bool) {
	hunks := diffHunks(diff)
	if len(hunks) == 0 {
		return nil, nil
	}
	lines := strings.Split(excerpt, "\n")
	if n := len(lines); n > 1 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	changed := map[int]bool{}
	for _, h := range hunks {
		for line := range h.changed {
			changed[line] = true
		}
	}
	lineMap := map[int]int{}
	cursor := 0
	for _, h := range hunks {
		if cursor >= len(lines) {
			break
		}
		// A hunk can hold the fragment more than once. Taking the first
		// qualifying run places a short prefix and can leave the cursor inside
		// the fragment, so the rest of the splice is dropped; the longest run
		// is the real placement. Two runs of the same length are ambiguous,
		// and the hunk is then left unplaced rather than guessed.
		at, run, ties := -1, 0, 0
		for i := 0; i < len(h.lines); i++ {
			n := 0
			for cursor+n < len(lines) && i+n < len(h.lines) &&
				strings.TrimSpace(lines[cursor+n]) == strings.TrimSpace(h.lines[i+n]) {
				n++
			}
			if n < seedLineMapRun {
				continue
			}
			switch {
			case n > run:
				at, run, ties = i, n, 1
			case n == run:
				ties++
			}
		}
		if at < 0 || ties > 1 {
			// The excerpt cannot be placed in this hunk, so every later
			// hunk would be placed against an unknown cursor: stop rather
			// than guess.
			break
		}
		for k := 0; k < run; k++ {
			lineMap[cursor+k] = h.start + at + k
		}
		cursor += run
	}
	if len(lineMap) == 0 {
		return nil, nil
	}
	return lineMap, changed
}

// replayExcerptRun is how many excerpt lines a hunk must hold before its
// match may set the offset; a one-line coincidence cannot place a longer
// excerpt. Shorter excerpts are matched in full.
const replayExcerptRun = 3

// hunkExcerptStart returns the file line the excerpt starts at when every
// excerpt line the hunk can hold matches, so a hunk sharing only a prefix
// with the excerpt is not accepted on its first lines alone. A hunk too
// short to reach replayExcerptRun cannot establish the offset.
func hunkExcerptStart(h diffHunk, needle []string, first int) (int, bool) {
	need := replayExcerptRun
	if len(needle) < need {
		need = len(needle)
	}
	for i := 0; i < len(h.lines); i++ {
		avail := len(needle)
		if rest := len(h.lines) - i; rest < avail {
			avail = rest
		}
		if avail < need || !hunkMatches(h.lines[i:], needle, avail) {
			continue
		}
		start := h.start + i - first
		if start <= 0 {
			return 0, false
		}
		return start, true
	}
	return 0, false
}

// hunkMatches reports whether the first run lines of hunk match the excerpt.
func hunkMatches(hunk, excerpt []string, run int) bool {
	for j := 0; j < run; j++ {
		if strings.TrimSpace(hunk[j]) != strings.TrimSpace(excerpt[j]) {
			return false
		}
	}
	return true
}

// nearChangedLine reports whether an absolute file line sits within the
// replay window of the recorded defect line or of a line the diff changes
// (a removed line, or the old-side line an insertion lands after). The
// recorded line stays authoritative: the changed lines only widen where a
// seed finding may sit, never shrink it.
func nearChangedLine(mapped int, changed map[int]bool, recorded int) bool {
	if recorded > 0 && mapped >= recorded-replayLineWindow && mapped <= recorded+replayLineWindow {
		return true
	}
	for c := range changed {
		if mapped >= c-replayLineWindow && mapped <= c+replayLineWindow {
			return true
		}
	}
	return false
}

// replayStartLine returns the 1-based file line the excerpt starts at.
// Recorded entries store it in FileContext, and a stored zero keeps the
// contract's line-one numbering. Imported seed fixtures omit it, so the
// excerpt itself is located in the diff's old-side content; a fixture whose
// excerpt is not in the diff keeps the line-one default.
func replayStartLine(entry eval.Entry) int {
	if entry.FileContext.StartLine > 0 {
		return entry.FileContext.StartLine
	}
	if entry.Kind != eval.KindSeedFixture {
		return 0
	}
	start, ok := excerptStartLine(entry.DiffHunk, entry.FileContext.Excerpt)
	if !ok {
		return 0
	}
	return start
}

// matchFinding looks for a finding on the entry's file at (or near) the
// recorded defect line. The pipeline numbers the excerpt from its own first
// line, so an excerpt that starts mid-file (FileContext.StartLine > 1) is
// translated back to absolute file coordinates before comparing. When the
// entry has no line, any finding on the file counts.
//
// Seed fixtures are the exception: their excerpt is the pre-fix side of every
// hunk of a fix commit, concatenated, and their recorded line is the first
// hunk's start, so the excerpt numbering is not file numbering. For those the
// hunk map decides whether a finding points at code the fix changed.
//
// Three alignments translate excerpt numbering to file numbering, and a
// finding that any of them places on changed code counts. seedExcerptLines
// walks the diff hunks with the excerpt and keeps file identity, so a
// multi-file fix commit cannot credit a finding on the recorded file for a
// change in a companion file. seedExcerptLineMap matches runs inside each hunk
// and tolerates an excerpt spliced from several hunks, but it drops file
// identity, so it only stands in for a one-file diff. Entry.ExcerptLineMap and
// Entry.ExcerptStartLine cover the single-hunk diff whose excerpt does not
// align with either walk, and recover a start line for entries that predate the
// recorded offset. Seed imports may record the first hunk line instead of the
// defect line, and the confirm step already treats the diff's own lines as the
// defect location, so a seed import counts a finding near a line its diff
// removes. A recorded webhook entry stores the reviewed head, so only the
// comparator's line identifies the defect there; its excerpt only earns the
// same latitude when it is provably the diff's own pre-image.
func matchFinding(findings []ReviewFinding, entry eval.Entry) (eval.Finding, bool) {
	line := entry.ComparatorFinding.Line
	path := entry.FileContext.Path
	multiFile := !singleFileDiff(entry.DiffHunk)
	// A comparator that names no line is file-level coverage: any finding in
	// the recorded file proves it. The seed alignments below can only compare
	// their own coordinates, so they must not turn that coverage into a miss.
	if line == 0 {
		for _, f := range findings {
			if sameReviewFile(f.File, path) {
				return eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence}, true
			}
		}
		return eval.Finding{}, false
	}
	// A unique complete placement puts every excerpt line in one hunk, which
	// is a known file coordinate for the whole excerpt: a partial hunk-map run
	// must not shift it. A diff spanning several files lists their hunks
	// together, so no position recovered from it is known to belong to the
	// recorded file.
	_, placedWhole := excerptStartLine(entry.DiffHunk, entry.FileContext.Excerpt)
	if multiFile {
		placedWhole = false
	}
	if entry.Kind == eval.KindSeedFixture {
		// A verified alignment is authoritative: when the strict walk places
		// the whole excerpt from an unambiguous anchor, its verdict decides,
		// so a looser map cannot credit a finding the alignment puts
		// elsewhere. An ambiguous anchor cannot place the excerpt at all, and
		// then the recorded line keeps its line-one numbering. A stored
		// positive start_line already gives the excerpt its coordinates, so
		// the walk, which always begins at the first hunk's opening line, must
		// not override them.
		if entry.FileContext.StartLine <= 0 && !ambiguousExcerptStart(entry.DiffHunk, entry.FileContext.Excerpt) {
			if mapped, changed, ok := seedExcerptLines(entry.DiffHunk, entry.FileContext.Excerpt); ok &&
				len(mapped) == excerptLineCount(entry.FileContext.Excerpt) {
				return matchSeedFinding(findings, path, mapped, changed)
			}
		}
		// A numbered excerpt — an explicit start_line, a map that proves the
		// excerpt begins at the file's first line, or a unique complete
		// placement inside one hunk — carries coordinates of its own, and a
		// partial hunk-map run must not shift them.
		if !seedExcerptNumbered(entry, placedWhole) && entry.FileContext.StartLine <= 0 && singleFileDiff(entry.DiffHunk) {
			if lineMap, changed := seedExcerptLineMap(entry.DiffHunk, entry.FileContext.Excerpt); lineMap != nil {
				if found, ok := matchSeedLineMap(findings, path, lineMap, changed, line); ok {
					return found, true
				}
			}
		}
	}
	// The hunk map and anchors are built from every hunk in the diff without
	// keeping the file each line came from, so a companion file's change could
	// otherwise credit a finding for the recorded file. A multi-file diff may
	// only use coordinates stored with the entry. A unique complete placement
	// already fixes every excerpt line, so a prefix map must not credit a
	// finding the placement puts elsewhere.
	var hunkMap []int
	if !multiFile {
		hunkMap = entry.ExcerptLineMap()
	}
	// Only a seed fixture is numbered by its diff. A recorded entry stores the
	// reviewed head, so its excerpt keeps line-one numbering unless start_line
	// was stored with it; recovering an offset from the diff there would let a
	// look-alike excerpt credit a finding the comparator never placed.
	offset := 0
	startLine, startVerified := 1, false
	if entry.Kind == eval.KindSeedFixture {
		startLine, startVerified = entry.ExcerptStartLineVerified()
		offset = startLine - 1
	} else if entry.FileContext.StartLine > 0 {
		offset = entry.FileContext.StartLine - 1
	}
	if multiFile && entry.FileContext.StartLine <= 0 {
		offset, startVerified = 0, false
	}
	if !multiFile {
		if replayOffset := replayStartLine(entry) - 1; replayOffset > offset {
			offset = replayOffset
		}
	}
	if offset < 0 {
		offset = 0
	}
	excerptLines := excerptLineCount(entry.FileContext.Excerpt)
	targets := []int{line}
	// The diff's own lines anchor a seed import, and a recorded entry only
	// when its excerpt is provably the diff's pre-image (the offset was
	// recovered from the diff, not stored with the entry). Otherwise the
	// excerpt may be the reviewed head, and only the comparator's line counts.
	if line != 0 && !multiFile && (entry.Kind == eval.KindSeedFixture || (entry.FileContext.StartLine == 0 && offset > 0)) {
		targets = append(targets, entry.AnchorLines()...)
	}
	for _, f := range findings {
		if !sameReviewFile(f.File, path) {
			continue
		}
		finding := eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence}
		if line == 0 || f.Line <= 0 {
			return finding, true
		}
		// A diff spanning several files lists their hunks together, so a seed
		// excerpt the file-aware walk could not place has no file coordinates
		// of its own: its line numbers and the comparator's would only ever
		// coincide, never agree.
		if entry.Kind == eval.KindSeedFixture && multiFile && entry.FileContext.StartLine <= 0 {
			continue
		}
		// A seed excerpt is the whole input the model was given, so once its
		// excerpt coordinates are offset onto the file, a line past its end
		// cannot name one of its lines; translating it would only invite a
		// collision with the comparator. With line-one numbering (offset 0)
		// findings stay in file coordinates and the comparator match decides.
		if entry.Kind == eval.KindSeedFixture && offset > 0 && excerptLines > 0 && f.Line > excerptLines {
			continue
		}
		// Only a seed fixture is numbered by its diff. A recorded entry's
		// excerpt is the reviewed head, so a finding inside it stays in
		// excerpt coordinates (line-one numbering unless start_line was
		// stored), and a map of fewer than seedLineMapRun verified lines is a
		// coincidence rather than an alignment.
		if entry.Kind == eval.KindSeedFixture && len(hunkMap) >= seedLineMapRun && f.Line <= len(hunkMap) &&
			nearLine(hunkMap[f.Line-1], targets) {
			return finding, true
		}
		absolute := f.Line
		// Past the aligned prefix the excerpt suffix has no trustworthy file
		// coordinate, and the raw excerpt line could collide with the
		// comparator by accident, so the finding stays unmatched. The suffix
		// is file coordinates only when the start was recovered from the first
		// hunk and it is the file's first line, or the whole excerpt sits in
		// one hunk, which places every line of it.
		if entry.Kind == eval.KindSeedFixture && len(hunkMap) >= seedLineMapRun &&
			absolute > len(hunkMap) && line != 0 && !(startVerified && offset == 0) &&
			!(placedWhole && f.Line <= excerptLines) {
			continue
		}
		// A line past the end of the excerpt cannot be an excerpt line, so
		// the recovered offset is the only reading that places it; a stored
		// start line and a seed fixture are translated the same way, while a
		// recorded excerpt otherwise keeps its line-one numbering.
		if entry.Kind == eval.KindSeedFixture || entry.FileContext.StartLine > 0 || f.Line > excerptLines {
			absolute += offset
		}
		if nearLine(absolute, targets) {
			return finding, true
		}
	}
	return eval.Finding{}, false
}

// nearLine reports whether line falls within replayLineWindow of any target.
func nearLine(line int, targets []int) bool {
	for _, target := range targets {
		if target != 0 && line >= target-replayLineWindow && line <= target+replayLineWindow {
			return true
		}
	}
	return false
}

// matchSeedLineMap checks a seed fixture's findings through the run-based
// excerpt map, in the same way matchSeedFinding does for the strict walk.
func matchSeedLineMap(findings []ReviewFinding, path string, lineMap map[int]int, changed map[int]bool, line int) (eval.Finding, bool) {
	for _, f := range findings {
		if !sameReviewFile(f.File, path) || f.Line <= 0 {
			continue
		}
		mapped, ok := lineMap[f.Line-1]
		if !ok || !nearChangedLine(mapped, changed, line) {
			continue
		}
		return eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence}, true
	}
	return eval.Finding{}, false
}

// singleFileDiff reports whether the diff changes at most one file, the only
// shape in which a map that drops file identity can be trusted. Only a line
// that opens with the header prefix is a file header: the same text inside a
// context, added or removed line is source, and counting it would classify a
// single-file diff as multi-file and disable the coordinates it can offer.
func singleFileDiff(diff string) bool {
	headers := 0
	for _, line := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(strings.TrimSuffix(line, "\r"), "diff --git ") {
			continue
		}
		headers++
		if headers > 1 {
			return false
		}
	}
	return true
}

// ambiguousExcerptStart reports whether the excerpt's opening line begins more
// than one hunk's old side. The strict walk would pick the first hunk and
// silently misplace the rest, while the recorded line already identifies the
// defect, so an ambiguous anchor defers to it.
func ambiguousExcerptStart(diff, excerpt string) bool {
	hunks := diffHunks(diff)
	if len(hunks) < 2 {
		return false
	}
	first := ""
	for _, line := range strings.Split(excerpt, "\n") {
		if strings.TrimSpace(line) != "" {
			first = strings.TrimSpace(line)
			break
		}
	}
	if first == "" {
		return false
	}
	matches := 0
	for _, h := range hunks {
		if len(h.lines) > 0 && strings.TrimSpace(h.lines[0]) == first {
			matches++
		}
	}
	return matches > 1
}

// excerptLineCount returns how many lines the excerpt the pipeline numbered
// holds, ignoring the trailing newline of a text block.
func excerptLineCount(excerpt string) int {
	return len(splitExcerptLines(excerpt))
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

const defaultGitCommandTimeout = 30 * time.Second

// runGit executes git with the given arguments and returns stdout under a
// bounded deadline. Git is a CLI-only dependency (confirm), never used by the
// HTTP server.
func runGit(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultGitCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("git %s: timed out after %s", args[0], defaultGitCommandTimeout)
		}
		reason := strings.TrimSpace(stderr.String())
		if reason != "" {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, reason)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}
