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
//
// A seed fixture whose excerpt spans several hunks gets a second chance
// through the per-line map: a single offset cannot place the later hunks,
// so a finding there is compared against the lines the diff itself changes
// after the map translates it to absolute coordinates.
func matchFinding(findings []ReviewFinding, entry eval.Entry) (eval.Finding, bool) {
	line := entry.ComparatorFinding.Line
	start := replayStartLine(entry)
	var lineMap map[int]int
	var changed map[int]bool
	spans := 0
	// The map is only for imported fixtures, which have no start line. An
	// explicit start line already places the excerpt in file coordinates,
	// and applying the hunk map on top would translate it twice.
	if entry.Kind == eval.KindSeedFixture && entry.FileContext.StartLine <= 0 {
		// A unique complete placement is the excerpt's real position and
		// outranks any partial run: a three-line coincidence in an earlier
		// hunk must not drag the excerpt's head away from it. The diff's
		// changes still widen where a seed finding may sit.
		if complete, ok := completeExcerptStart(entry.DiffHunk, entry.FileContext.Excerpt); ok {
			start = complete
			changed = changedLines(entry.DiffHunk)
		} else {
			lineMap, changed, spans = seedExcerptLineMapSpans(entry.DiffHunk, entry.FileContext.Excerpt)
		}
	}
	offset := start - 1
	if offset < 0 {
		offset = 0
	}
	matched := eval.Finding{}
	for _, f := range findings {
		if !sameReviewFile(f.File, entry.FileContext.Path) {
			continue
		}
		matched = eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence}
		if line == 0 {
			return matched, true
		}
		// A spliced excerpt has one offset only for its first fragment, so a
		// line the map places is compared at its mapped coordinate and never
		// at the linear estimate: the linear estimate can sit near the defect
		// while the mapped line is in another hunk entirely. A map covering
		// two or more hunks is always trusted, even when the excerpt has no
		// linear start line: the linear estimate would place it at line one.
		if (start > 0 || spans > 1) && lineMap != nil && f.Line > 0 {
			if mapped, ok := lineMap[f.Line-1]; ok {
				if nearChangedLine(mapped, changed, line) {
					return matched, true
				}
				continue
			}
		}
		absolute := f.Line
		if absolute > 0 && offset > 0 {
			absolute += offset
		}
		// Without a placement the finding's line still counts from the
		// excerpt's first line, so the diff's absolute changed lines cannot
		// widen it: the same number means a different file line in each
		// possible placement. Only a known placement makes an anchor
		// comparable, and the recorded line always stays authoritative.
		anchors := changed
		if start <= 0 {
			anchors = nil
		}
		if absolute == 0 || nearChangedLine(absolute, anchors, line) {
			return matched, true
		}
	}
	return eval.Finding{}, false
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

// excerptStartLine locates the excerpt in the diff's new-side content and
// returns the file line its first line sits on. Leading blank excerpt lines
// are counted back from the anchor line so the offset matches the excerpt the
// pipeline numbered.
func excerptStartLine(diff, excerpt string) (int, bool) {
	hunks := diffHunks(diff)
	lines := strings.Split(excerpt, "\n")
	if n := len(lines); n > 1 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	first := 0
	for first < len(lines) && strings.TrimSpace(lines[first]) == "" {
		first++
	}
	if len(hunks) == 0 || first == len(lines) {
		return 0, false
	}
	needle := lines[first:]
	var starts []int
	for _, h := range hunks {
		if start, ok := hunkExcerptStart(h, needle, first, len(lines)); ok {
			starts = append(starts, start)
		}
	}
	if len(starts) == 0 || starts[0] <= 0 {
		return 0, false
	}
	for _, s := range starts[1:] {
		if s != starts[0] {
			return 0, false
		}
	}
	return starts[0], true
}

// seedLineMapRun is the shortest run of excerpt lines a hunk must hold
// contiguously before the map trusts it as that hunk's fragment; a two-line
// coincidence cannot place a longer excerpt. An excerpt too short to reach
// the run is mapped in full.
const seedLineMapRun = 3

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
	lineMap, changed, _ := seedExcerptLineMapSpans(diff, excerpt)
	return lineMap, changed
}

// completeExcerptStart returns the file line where the whole excerpt sits
// contiguously in one hunk, but only when exactly one such placement exists.
// A repeated excerpt is ambiguous and stays with the per-line map, and an
// excerpt with no complete placement is spliced by definition.
func completeExcerptStart(diff, excerpt string) (int, bool) {
	hunks := diffHunks(diff)
	lines := strings.Split(excerpt, "\n")
	if n := len(lines); n > 1 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	first := 0
	for first < len(lines) && strings.TrimSpace(lines[first]) == "" {
		first++
	}
	needle := trimJoin(lines[first:])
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
				found = h.start + strings.Count(text[:pos], "\n") - first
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

// changedLines collects the old-side lines the diff removes or lands after,
// in file coordinates.
func changedLines(diff string) map[int]bool {
	changed := map[int]bool{}
	for _, h := range diffHunks(diff) {
		for line := range h.changed {
			changed[line] = true
		}
	}
	return changed
}

// trimJoin trims the diff's indentation prefix from each line and joins the
// result, so a complete placement is searched as one string.
func trimJoin(lines []string) string {
	trimmed := make([]string, len(lines))
	for i, line := range lines {
		trimmed[i] = strings.TrimSpace(line)
	}
	return strings.Join(trimmed, "\n")
}

// seedExcerptLineMapSpans is seedExcerptLineMap plus the number of hunks that
// contributed a mapped run, which tells a spliced excerpt (two or more hunks)
// from one that merely repeated itself inside a single hunk.
func seedExcerptLineMapSpans(diff, excerpt string) (map[int]int, map[int]bool, int) {
	hunks := diffHunks(diff)
	if len(hunks) == 0 {
		return nil, nil, 0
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
	spans := 0
	run := seedLineMapRun
	if len(lines) < run {
		run = len(lines)
	}
	for _, h := range hunks {
		if cursor >= len(lines) {
			break
		}
		at, matched := -1, 0
		for i := 0; i < len(h.lines); i++ {
			// Once the hunk's remaining lines cannot hold a longer run,
			// no later position can improve the match.
			if len(h.lines)-i <= matched {
				break
			}
			n := 0
			for cursor+n < len(lines) && i+n < len(h.lines) &&
				strings.TrimSpace(lines[cursor+n]) == strings.TrimSpace(h.lines[i+n]) {
				n++
			}
			// The longest eligible run is the best evidence: an excerpt's
			// head can appear twice in one hunk, and taking the shorter,
			// earlier occurrence places every later line at the wrong
			// coordinate. Ties keep the earliest position.
			if n >= run && n > matched {
				at, matched = i, n
				if matched == len(lines)-cursor {
					// The whole remaining excerpt fits here, so no later
					// run can be longer.
					break
				}
			}
		}
		if at < 0 {
			// The excerpt cannot be placed in this hunk, so every later
			// hunk would be placed against an unknown cursor: stop rather
			// than guess.
			break
		}
		for k := 0; k < matched; k++ {
			lineMap[cursor+k] = h.start + at + k
		}
		cursor += matched
		spans++
	}
	if len(lineMap) == 0 {
		return nil, nil, 0
	}
	return lineMap, changed, spans
}

// replayExcerptRun is how many excerpt lines a hunk must hold before its
// match may set the offset; a one-line coincidence cannot place a longer
// excerpt. Shorter excerpts are matched in full.
const replayExcerptRun = 3

// hunkExcerptStart returns the file line the excerpt starts at when every
// excerpt line the hunk can hold matches, so a hunk sharing only a prefix
// with the excerpt is not accepted on its first lines alone. The run required
// comes from the whole excerpt, not from the remaining needle: a finding on
// the last line of a long excerpt must not turn a one-line coincidence into
// the excerpt's position. An excerpt too short to reach replayExcerptRun is
// matched in full.
func hunkExcerptStart(h diffHunk, needle []string, first, total int) (int, bool) {
	need := replayExcerptRun
	if total < need {
		need = total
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
