package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

// DefaultComparatorAuthors are the external reviewer bots whose PR comments
// feed the bug bank. VERIFORGE_EVAL_COMPARATOR_AUTHORS overrides the list.
var DefaultComparatorAuthors = []string{"coderabbitai[bot]", "devin-ai-integration[bot]"}

func comparatorAuthorsFromEnv(getenv func(string) string) map[string]bool {
	raw := strings.TrimSpace(getenv("VERIFORGE_EVAL_COMPARATOR_AUTHORS"))
	authors := make(map[string]bool)
	if raw == "" {
		for _, author := range DefaultComparatorAuthors {
			authors[author] = true
		}
		return authors
	}
	for _, author := range strings.Split(raw, ",") {
		if author = strings.TrimSpace(author); author != "" {
			authors[author] = true
		}
	}
	return authors
}

// evalRecorder turns comparator review comments on reviewed heads into
// bug-bank candidate entries. It never submits review jobs and never
// consumes tenant quota; its only effect is a dataset file write.
type evalRecorder struct {
	store        *eval.Store
	orchestrator *Orchestrator
	tenant       string
	authors      map[string]bool
	// maxEntries bounds the durable dataset: sustained eligible
	// comparator volume can otherwise fill the mounted filesystem.
	maxEntries int
	// recordMu serializes the existence/capacity check and entry creation
	// for concurrent comment deliveries: two comments in flight could
	// otherwise both observe a count below the cap and both create an
	// entry, exceeding it.
	recordMu sync.Mutex
	clock    func() time.Time
}

// defaultDatasetMaxEntries caps recorded entries when
// VERIFORGE_EVAL_DATASET_MAX_ENTRIES is unset or invalid.
const defaultDatasetMaxEntries = 10000

// datasetMaxEntriesFromEnv bounds the durable dataset size. Zero disables
// the cap; a negative or unparsable value falls back to the default.
func datasetMaxEntriesFromEnv(getenv func(string) string) int {
	raw := strings.TrimSpace(getenv("VERIFORGE_EVAL_DATASET_MAX_ENTRIES"))
	if raw == "" {
		return defaultDatasetMaxEntries
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return defaultDatasetMaxEntries
	}
	return n
}

func newEvalRecorderFromEnv(o *Orchestrator, tenant string) *evalRecorder {
	store, err := eval.NewStore(eval.DatasetDirFromEnv(os.Getenv))
	if err != nil {
		log.Printf("veriforge platform: eval dataset recording disabled: %s", sanitizeForLog(err.Error()))
		return nil
	}
	return &evalRecorder{store: store, orchestrator: o, tenant: strings.TrimSpace(tenant), authors: comparatorAuthorsFromEnv(os.Getenv), maxEntries: datasetMaxEntriesFromEnv(os.Getenv), clock: func() time.Time { return time.Now().UTC() }}
}

// headReport is the pipeline outcome for one reviewed head, used both to
// gate recording (no report means no false negative) and to embed the
// initial report in the entry.
type headReport struct {
	jobID       string
	admissionID uint64
	repository  string
	commitSHA   string
	status      JobState
	findings    []ReviewFinding
	modelStatus string
	contents    []ReviewContentItem
	updatedAt   time.Time
}

// isReviewedReport reports whether the record carries a real analyzer
// verdict: the job completed and the model actually reviewed the change.
// A failed or model-skipped analysis produced no verdict, so its empty
// findings are no baseline for a false-negative candidate.
func isReviewedReport(r *reviewRecord) bool {
	return r.state == StateCompleted && r.modelStatus == "reviewed"
}

func headReportForRecord(r *reviewRecord) headReport {
	return headReport{
		jobID:       r.job.JobID,
		admissionID: r.admissionID,
		repository:  r.job.Repository,
		commitSHA:   r.job.CommitSHA,
		status:      r.state,
		findings:    cloneFindings(r.findings),
		modelStatus: r.modelStatus,
		contents:    cloneReviewJob(r.job).Contents,
		updatedAt:   r.updatedAt,
	}
}

func samePullRequest(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// reportForJob returns the exact tenant-owned pipeline report for job. Open
// review comparison must not borrow another review for the same repository
// and head: different pull requests or modes can carry different input.
func (o *Orchestrator) reportForJob(tenant string, job ReviewJob) (headReport, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	storageID := scopedJobID(job.JobID, tenant)
	r, ok := o.jobs[storageID]
	if !ok {
		return headReport{}, false
	}
	if tenant != "" && o.owners[storageID] != tenant {
		return headReport{}, false
	}
	if r.job.JobID != job.JobID || r.job.Repository != job.Repository || r.job.CommitSHA != job.CommitSHA || r.job.Mode != job.Mode || !samePullRequest(r.job.PullRequest, job.PullRequest) || (job.admissionID != 0 && r.admissionID != job.admissionID) {
		return headReport{}, false
	}
	if !isReviewedReport(r) {
		return headReport{}, false
	}
	return headReportForRecord(r), true
}

// reportForHead returns the newest pipeline report owned by tenant for
// repository at commitSHA. A queued or running job is not a report yet, so
// it does not count; neither does a job whose analysis never returned a
// verdict (failed or model-skipped): an absent finding then is no evidence
// that the pipeline missed the defect, so recording waits for a reviewed
// outcome. The tenant filter keeps one deployment's bug bank from mixing
// in reports submitted under other tenants for the same repository and head.
func (o *Orchestrator) reportForHead(tenant, repository, commitSHA string) (headReport, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var best *reviewRecord
	for id, r := range o.jobs {
		if tenant != "" && o.owners[id] != tenant {
			continue
		}
		if r.job.Repository != repository || r.job.CommitSHA != commitSHA {
			continue
		}
		if !isReviewedReport(r) {
			continue
		}
		if best == nil || r.updatedAt.After(best.updatedAt) {
			best = r
		}
	}
	if best == nil {
		return headReport{}, false
	}
	return headReportForRecord(best), true
}

// reportForPullRequest returns the newest tenant-owned pipeline report for
// the latest head reviewed on a pull request. It backs issue_comment
// recording, where the payload carries no head sha of its own. Only a
// reviewed outcome counts as a report: a failed or model-skipped analysis
// is no baseline for a false negative.
func (o *Orchestrator) reportForPullRequest(tenant, repository string, prNumber int) (headReport, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var best *reviewRecord
	for id, r := range o.jobs {
		if tenant != "" && o.owners[id] != tenant {
			continue
		}
		if r.job.Repository != repository || r.job.PullRequest == nil || *r.job.PullRequest != prNumber {
			continue
		}
		if !isReviewedReport(r) {
			continue
		}
		if best == nil || r.updatedAt.After(best.updatedAt) {
			best = r
		}
	}
	if best == nil {
		return headReport{}, false
	}
	return headReportForRecord(best), true
}

// githubCommentEvent is the shared shape of pull_request_review_comment and
// issue_comment deliveries after mapping.
type githubCommentEvent struct {
	Repository string
	PRNumber   int
	HeadSHA    string
	CommentID  int64
	Author     string
	Body       string
	Path       string
	Line       int
	DiffHunk   string
	// Side is the diff side the comment anchors to: RIGHT lines exist in
	// the reviewed (new) source, LEFT lines only in the pre-image.
	Side string
	// HasLocation is false for issue comments, which carry no file, line, or
	// diff hunk.
	HasLocation bool
}

type githubReviewCommentPayload struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	PullRequest *struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Comment *struct {
		ID               int64  `json:"id"`
		Path             string `json:"path"`
		Line             *int   `json:"line"`
		OriginalLine     *int   `json:"original_line"`
		Side             string `json:"side"`
		OriginalSide     string `json:"original_side"`
		CommitID         string `json:"commit_id"`
		OriginalCommitID string `json:"original_commit_id"`
		DiffHunk         string `json:"diff_hunk"`
		OriginalDiffHunk string `json:"original_diff_hunk"`
		Body             string `json:"body"`
		User             struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"comment"`
}

type githubIssueCommentPayload struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Issue *struct {
		Number      int `json:"number"`
		PullRequest *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
	} `json:"issue"`
	Comment *struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"comment"`
}

// parseReviewCommentEvent maps a pull_request_review_comment delivery. Only
// "created" comments carry a new finding; edits and deletes are ignored.
// GitHub can re-anchor a comment to a newer commit, so the original
// commit and line are authoritative for where the finding was made.
func parseReviewCommentEvent(body []byte) (githubCommentEvent, error) {
	var payload githubReviewCommentPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return githubCommentEvent{}, errors.New("invalid GitHub review comment JSON")
	}
	if payload.Repository.FullName == "" {
		return githubCommentEvent{}, errors.New("webhook repository is required")
	}
	if payload.Action != "created" {
		return githubCommentEvent{}, errors.New("unsupported review comment action")
	}
	if payload.PullRequest == nil || payload.PullRequest.Number < 1 {
		return githubCommentEvent{}, errors.New("review comment pull request is required")
	}
	if payload.Comment == nil || payload.Comment.ID < 1 || strings.TrimSpace(payload.Comment.User.Login) == "" {
		return githubCommentEvent{}, errors.New("review comment id and author are required")
	}
	sha := payload.Comment.OriginalCommitID
	if sha == "" {
		sha = payload.Comment.CommitID
	}
	if sha == "" && payload.PullRequest != nil {
		sha = payload.PullRequest.Head.SHA
	}
	if sha == "" {
		return githubCommentEvent{}, errors.New("review comment commit is required")
	}
	line := 0
	if payload.Comment.OriginalLine != nil {
		line = *payload.Comment.OriginalLine
	} else if payload.Comment.Line != nil {
		line = *payload.Comment.Line
	}
	hunk := payload.Comment.OriginalDiffHunk
	if hunk == "" {
		hunk = payload.Comment.DiffHunk
	}
	side := payload.Comment.OriginalSide
	if side == "" {
		side = payload.Comment.Side
	}
	return githubCommentEvent{
		Repository:  payload.Repository.FullName,
		PRNumber:    payload.PullRequest.Number,
		HeadSHA:     sha,
		CommentID:   payload.Comment.ID,
		Author:      payload.Comment.User.Login,
		Body:        payload.Comment.Body,
		Path:        payload.Comment.Path,
		Line:        line,
		DiffHunk:    hunk,
		Side:        side,
		HasLocation: true,
	}, nil
}

// parseIssueCommentEvent maps an issue_comment delivery. Comments outside
// pull requests are out of scope for the bug bank.
func parseIssueCommentEvent(body []byte) (githubCommentEvent, error) {
	var payload githubIssueCommentPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return githubCommentEvent{}, errors.New("invalid GitHub issue comment JSON")
	}
	if payload.Repository.FullName == "" {
		return githubCommentEvent{}, errors.New("webhook repository is required")
	}
	if payload.Action != "created" {
		return githubCommentEvent{}, errors.New("unsupported issue comment action")
	}
	if payload.Issue == nil || payload.Issue.Number < 1 || payload.Issue.PullRequest == nil {
		return githubCommentEvent{}, errors.New("issue comment is not on a pull request")
	}
	if payload.Comment == nil || payload.Comment.ID < 1 || strings.TrimSpace(payload.Comment.User.Login) == "" {
		return githubCommentEvent{}, errors.New("issue comment id and author are required")
	}
	return githubCommentEvent{
		Repository: payload.Repository.FullName,
		PRNumber:   payload.Issue.Number,
		CommentID:  payload.Comment.ID,
		Author:     payload.Comment.User.Login,
		Body:       payload.Comment.Body,
	}, nil
}

// recordOutcome tells the webhook how to respond after a comment delivery.
type recordOutcome struct {
	status int
	body   map[string]string
}

// record turns one comparator comment into a candidate entry. A comment is
// only a false-negative candidate when the pipeline already produced a
// report for that head and reported no finding at the comment's location.
func (r *evalRecorder) record(event githubCommentEvent, _ string) recordOutcome {
	return r.recordForTenant(event, r.tenant, "webhook")
}

// recordForTenant records a comparator comment against reports owned by the
// supplied tenant. Webhook deliveries use the configured webhook tenant;
// open reviews use the reserved open tenant while sharing the same store,
// capacity check, dedupe identity, and durability barrier.
func (r *evalRecorder) recordForTenant(event githubCommentEvent, tenant, origin string) recordOutcome {
	return r.recordForTenantWithReport(event, tenant, origin, nil)
}

func (r *evalRecorder) recordForTenantWithReport(event githubCommentEvent, tenant, origin string, pinned *headReport) recordOutcome {
	if !r.authors[event.Author] {
		return ignored("comment author is not a configured comparator")
	}
	// LEFT-side comments anchor pre-image lines, which the reviewed
	// (new-side) source cannot map; recording them would store the wrong
	// location, so they are skipped.
	if event.Side == "LEFT" {
		return ignored("comment is on the left side of the diff")
	}
	var report headReport
	var headSHA string
	var idHeadSHA string
	if event.HasLocation {
		if pinned != nil {
			if pinned.repository != event.Repository || pinned.commitSHA != event.HeadSHA {
				return ignored("pinned pipeline report does not match this comment")
			}
			report = *pinned
		} else {
			reported, ok := r.orchestrator.reportForHead(tenant, event.Repository, event.HeadSHA)
			if !ok {
				return ignored("no pipeline report for this head")
			}
			report = reported
		}
		headSHA = event.HeadSHA
		// The id derives from the comment's own identity, so a GitHub
		// redelivery maps to the same entry.
		idHeadSHA = event.HeadSHA
		covered := findingCovers(report.findings, event.Path, event.Line)
		if pinned != nil {
			covered = findingCoversExact(report.findings, event.Path, event.Line)
		}
		if covered {
			return ignored("pipeline reported a finding at this location")
		}
	} else {
		reported, ok := r.orchestrator.reportForPullRequest(tenant, event.Repository, event.PRNumber)
		if !ok {
			return ignored("no pipeline report for this pull request")
		}
		report = reported
		headSHA = reported.commitSHA
		// Without a location there is no stable head in the payload; the id
		// uses the immutable comment identity so a redelivery after a newer
		// head cannot write a duplicate candidate.
		idHeadSHA = ""
		// Without file and line the overlap cannot be checked; a report that
		// states a defect makes duplication plausible, so the comment is
		// skipped. Low-severity suspicions are excluded: the review prompt
		// requires one for any excerpt with logic, so counting them would drop
		// every location-less comparator comment.
		if statedDefectCount(report.findings) > 0 {
			return ignored("pipeline reported findings on this head")
		}
	}
	language, ok := r.languageFor(event, report)
	if !ok {
		return ignored("comment does not map to a supported language")
	}
	entry, err := r.buildEntry(event, report, headSHA, idHeadSHA, language, origin)
	if err != nil {
		log.Printf("veriforge platform: could not build eval entry for comment %d: %s", event.CommentID, sanitizeForLog(err.Error()))
		return ignored("comment could not be recorded")
	}
	// The existence check, the capacity check, and the entry creation run
	// under one lock so two concurrent deliveries cannot both pass the
	// cap and both create an entry; the second one observes capacity.
	r.recordMu.Lock()
	defer r.recordMu.Unlock()
	recordedID := entry.ID
	exists := r.store.Exists(entry.ID)
	if origin == "open-review" {
		if legacyID := legacyOpenReviewEntryID(event, report, idHeadSHA); !exists && r.store.Exists(legacyID) {
			recordedID = legacyID
			exists = true
		} else if !exists {
			scannedID, scannedExists, scanErr := r.existingOpenReviewEntryID(entry)
			if scanErr != nil {
				log.Printf("veriforge platform: could not scan dataset entries for comment %d: %s", event.CommentID, sanitizeForLog(scanErr.Error()))
				return recordOutcome{status: http.StatusServiceUnavailable, body: map[string]string{"status": "error", "reason": "eval dataset store is unavailable"}}
			}
			if scannedExists {
				recordedID = scannedID
				exists = true
			}
		}
	}
	if exists {
		// File existence alone does not prove the first write's directory
		// sync completed; acknowledge the redelivery only after the
		// durability barrier. GitHub does not retry failed deliveries
		// automatically, so a lost sync would otherwise stay lost silently.
		if err := r.store.Confirm(); err != nil {
			log.Printf("veriforge platform: could not confirm dataset entry %s: %s", recordedID, sanitizeForLog(err.Error()))
			return recordOutcome{status: http.StatusServiceUnavailable, body: map[string]string{"status": "error", "reason": "eval dataset store is unavailable"}}
		}
		return recordOutcome{status: http.StatusOK, body: map[string]string{"status": "ignored", "reason": "entry already recorded", "id": recordedID}}
	}
	// Each new comment becomes a durable file; without a cap, sustained
	// eligible comparator volume could fill the mounted filesystem.
	if r.maxEntries > 0 {
		count, err := r.store.Count()
		if err != nil {
			log.Printf("veriforge platform: could not count dataset entries for comment %d: %s", event.CommentID, sanitizeForLog(err.Error()))
			return recordOutcome{status: http.StatusServiceUnavailable, body: map[string]string{"status": "error", "reason": "eval dataset store is unavailable"}}
		}
		if count >= r.maxEntries {
			log.Printf("veriforge platform: eval dataset at capacity (%d entries); comment %d not recorded", count, event.CommentID)
			return recordOutcome{status: http.StatusServiceUnavailable, body: map[string]string{"status": "error", "reason": "eval dataset is at capacity"}}
		}
	}
	if err := r.store.Put(entry); err != nil {
		if strings.Contains(err.Error(), "already exists") {
			return recordOutcome{status: http.StatusOK, body: map[string]string{"status": "ignored", "reason": "entry already recorded", "id": entry.ID}}
		}
		// GitHub marks a 5xx delivery as failed and offers manual
		// redelivery; it does not retry automatically.
		log.Printf("veriforge platform: could not record eval entry for comment %d: %s", event.CommentID, sanitizeForLog(err.Error()))
		return recordOutcome{status: http.StatusServiceUnavailable, body: map[string]string{"status": "error", "reason": "eval dataset store is unavailable"}}
	}
	log.Printf("veriforge platform: recorded eval entry %s (%s %s)", entry.ID, language, entry.DefectPattern)
	return recordOutcome{status: http.StatusAccepted, body: map[string]string{"status": "recorded", "id": entry.ID}}
}

func ignored(reason string) recordOutcome {
	return recordOutcome{status: http.StatusOK, body: map[string]string{"status": "ignored", "reason": reason}}
}

// existingOpenReviewEntryID finds a previously recorded open-review entry
// for the same reviewed job and comparator comment even when that entry was
// written under the pre-rerun ID format containing a zero or earlier
// admission ID. Entry files are never migrated or rewritten: a curated
// candidate keeps its existing ID and state, while the scan only prevents a
// duplicate write. The comparator text is part of the fallback identity
// because historical entries do not store the GitHub comment ID separately.
func (r *evalRecorder) existingOpenReviewEntryID(candidate eval.Entry) (string, bool, error) {
	listing, err := r.store.List()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	for _, existing := range listing.Entries {
		if sameOpenReviewCommentEntry(existing, candidate) {
			return existing.ID, true, nil
		}
	}
	return "", false, nil
}

func openReviewEntryJobID(entry eval.Entry) string {
	if entry.VeriforgeReport.JobID != "" {
		return entry.VeriforgeReport.JobID
	}
	return entry.VeriforgeReport.Reference
}

func sameOpenReviewCommentEntry(existing, candidate eval.Entry) bool {
	if existing.Origin != "open-review" || candidate.Origin != "open-review" {
		return false
	}
	if existing.ID == candidate.ID {
		return true
	}
	return existing.Repository == candidate.Repository &&
		existing.CommitSHA == candidate.CommitSHA &&
		openReviewEntryJobID(existing) == openReviewEntryJobID(candidate) &&
		existing.ComparatorFinding == candidate.ComparatorFinding &&
		existing.DiffHunk == candidate.DiffHunk
}

// languageFor resolves the entry language. Review comments carry a path; for
// issue comments the language is inferred from the reviewed contents, which
// requires a contents-bearing report.
func (r *evalRecorder) languageFor(event githubCommentEvent, report headReport) (string, bool) {
	if event.Path != "" {
		return eval.LanguageFromPath(event.Path)
	}
	counts := make(map[string]int)
	for _, item := range report.contents {
		if language, ok := eval.LanguageFromPath(item.Path); ok {
			counts[language]++
		}
	}
	// Webhook-created jobs carry no contents, so a PR-level comment on a
	// webhook-reviewed head has no report paths to infer from. The comment
	// body itself is the last language signal; the affected file is usually
	// named there.
	for _, path := range sourcePathInText.FindAllString(event.Body, -1) {
		if language, ok := eval.LanguageFromPath(path); ok {
			counts[language]++
		}
	}
	best, bestCount := "", 0
	for language, count := range counts {
		if count > bestCount || (count == bestCount && language < best) {
			best, bestCount = language, count
		}
	}
	if best == "" {
		return "", false
	}
	return best, true
}

// legacyOpenReviewEntryID reproduces the pre-rerun entry identity that
// included the admission ID, so recordings replayed after the upgrade do
// not duplicate candidates recorded under the old identity.
func legacyOpenReviewEntryID(event githubCommentEvent, report headReport, idHeadSHA string) string {
	legacyHeadSHA := idHeadSHA + "\x00" + report.jobID + "\x00" + strconv.FormatUint(report.admissionID, 10)
	return eval.EntryID(event.Repository, legacyHeadSHA, event.Path, event.Line, event.CommentID, event.Author)
}

func (r *evalRecorder) buildEntry(event githubCommentEvent, report headReport, headSHA, idHeadSHA, language, source string) (eval.Entry, error) {
	if len(headSHA) < 7 {
		return eval.Entry{}, errors.New("head sha is required")
	}
	if source == "open-review" {
		// The deterministic job ID already identifies the reviewed PR head
		// and mode. Admission IDs are deliberately excluded so a public
		// resubmission of the same job cannot spend another bug-bank slot
		// on the same comparator comment.
		idHeadSHA += "\x00" + report.jobID
	}
	id := eval.EntryID(event.Repository, idHeadSHA, event.Path, event.Line, event.CommentID, event.Author)
	findings := make([]eval.Finding, 0, len(report.findings))
	for _, f := range report.findings {
		findings = append(findings, eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence})
	}
	excerpt, startLine := excerptAround(report.contents, event)
	entry := eval.Entry{
		Version:       eval.EntryVersion,
		ID:            id,
		Purpose:       eval.PurposeTag,
		Origin:        source,
		Kind:          eval.KindFalseNegative,
		Repository:    event.Repository,
		CommitSHA:     headSHA,
		Language:      language,
		DefectPattern: eval.InferDefectPattern(event.Body),
		Status:        eval.StatusCandidate,
		DiffHunk:      event.DiffHunk,
		FileContext:   eval.FileContext{Path: event.Path, Excerpt: excerpt, StartLine: startLine},
		VeriforgeReport: eval.VeriforgeReport{
			Reference:   report.jobID,
			JobID:       report.jobID,
			Status:      string(report.status),
			ModelStatus: report.modelStatus,
			Findings:    findings,
		},
		ComparatorFinding: eval.ComparatorFinding{
			Author: event.Author,
			File:   event.Path,
			Line:   event.Line,
			Text:   event.Body,
		},
		CreatedAt: r.clock().UTC(),
	}
	if event.PRNumber > 0 {
		prNumber := event.PRNumber
		entry.PRNumber = &prNumber
	}
	if !event.HasLocation {
		entry.Note = "location unknown: recorded from a PR-level comment; confirm before replay counting"
	}
	return entry, nil
}

// excerptAround returns the replayable buggy code around the comment
// location with the 1-based file line it starts at. The reviewed job
// contents are the preferred source; webhook-created jobs carry no
// contents, so the diff hunk's new side (the commented lines) reconstructs
// the excerpt instead.
func excerptAround(contents []ReviewContentItem, event githubCommentEvent) (string, int) {
	if event.Path == "" {
		return "", 0
	}
	for _, item := range contents {
		if item.Path != event.Path {
			continue
		}
		return excerptFromContent(item.Content, event.Line)
	}
	if event.DiffHunk != "" {
		return excerptFromDiffHunk(event.DiffHunk)
	}
	return "", 0
}

// excerptFromContent returns up to 21 lines of content centred on line
// (1-based) plus the file line the excerpt starts at. A non-positive line
// keeps the first lines. A line past the end of the content keeps the last
// lines, never slicing out of range.
func excerptFromContent(content string, line int) (string, int) {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 {
		return "", 0
	}
	const window = 10
	start := 0
	if line > 0 {
		if start = line - 1 - window; start < 0 {
			start = 0
		}
		// A line past the content keeps the last window instead of
		// slicing out of range.
		last := len(lines) - (2*window + 1)
		if last < 0 {
			last = 0
		}
		if start > last {
			start = last
		}
	}
	end := start + 2*window + 1
	if end > len(lines) {
		end = len(lines)
	}
	return strings.Join(lines[start:end], "\n"), start + 1
}

// excerptFromDiffHunk reconstructs the commented (new-side) source from a
// GitHub diff hunk: context lines and added lines, in order, skipping
// removed lines. The hunk header's new-side start gives the file line the
// excerpt starts at.
func excerptFromDiffHunk(hunk string) (string, int) {
	var out []string
	startLine := 0
	for i, raw := range strings.Split(strings.TrimSuffix(hunk, "\n"), "\n") {
		if i == 0 {
			if matches := diffHunkStart.FindStringSubmatch(raw); matches != nil {
				startLine, _ = strconv.Atoi(matches[1])
			}
			continue
		}
		switch {
		case strings.HasPrefix(raw, "+"):
			out = append(out, strings.TrimPrefix(raw, "+"))
		case strings.HasPrefix(raw, " "):
			out = append(out, strings.TrimPrefix(raw, " "))
		case strings.HasPrefix(raw, "-"):
			// removed lines are not part of the commented revision
		case strings.HasPrefix(raw, "\\"):
			// "\ No newline at end of file" is hunk metadata, not source
		default:
			out = append(out, raw)
		}
	}
	if len(out) == 0 {
		return "", 0
	}
	if startLine < 1 {
		startLine = 1
	}
	return strings.Join(out, "\n"), startLine
}

// diffHunkStart matches the new-side start of a GitHub diff hunk header.
var diffHunkStart = regexp.MustCompile(`@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// sourcePathInText finds source file paths mentioned in comment text, for
// example services/tool/main.go or src/lib.rs.
var sourcePathInText = regexp.MustCompile(`[\w./-]+\.(?:go|rs|ts|tsx|py|gno)\b`)

func findingCoversExact(findings []ReviewFinding, path string, line int) bool {
	if path == "" {
		return false
	}
	for _, f := range findings {
		if isSpeculative(f) || f.File != path {
			continue
		}
		if line == 0 || f.Line == 0 || f.Line == line {
			return true
		}
	}
	return false
}

// findingCovers reports whether a pipeline finding already points at the
// comment's file and line, meaning the comparator comment is not a miss.
// A finding without a line is treated as covering the file.
func findingCovers(findings []ReviewFinding, path string, line int) bool {
	if path == "" {
		return false
	}
	for _, f := range findings {
		if isSpeculative(f) {
			continue
		}
		if !sameReviewFile(f.File, path) {
			continue
		}
		if line == 0 || f.Line == 0 || f.Line == line {
			return true
		}
	}
	return false
}

// isSpeculative reports whether a finding is a low-confidence suspicion rather
// than a stated defect. The review prompt requires a low-severity finding for
// any excerpt that contains logic, and the adapter accepts informational
// findings that assert nothing; both are routine and cannot prove the
// pipeline covered a comparator's defect, so treating them as coverage would
// silently drop the comparator feedback the dataset is built from.
func isSpeculative(f ReviewFinding) bool {
	return strings.EqualFold(f.Severity, "low") || strings.EqualFold(f.Severity, "info")
}

// statedDefectCount counts the findings the pipeline stated as defects,
// leaving out low-severity suspicions.
func statedDefectCount(findings []ReviewFinding) int {
	count := 0
	for _, f := range findings {
		if !isSpeculative(f) {
			count++
		}
	}
	return count
}

// sameReviewFile matches a finding file against a comment path, accepting
// the relative-path variations the model may produce. Basename-equal paths
// in different directories are a deliberate leniency trade-off: rejecting
// them would drop valid matches when the model reports a bare file name.
func sameReviewFile(findingFile, commentPath string) bool {
	findingFile = strings.TrimSpace(findingFile)
	commentPath = strings.TrimSpace(commentPath)
	if findingFile == "" || commentPath == "" {
		return false
	}
	if findingFile == commentPath {
		return true
	}
	return strings.HasSuffix("/"+findingFile, "/"+commentPath) || strings.HasSuffix("/"+commentPath, "/"+findingFile)
}

// evalWebhookConfigFromEnv builds the webhook config with the comparator
// comment recorder attached. Recording is enabled whenever the dataset
// directory resolves, which is always; a store that cannot be written
// surfaces as a retryable 503 per delivery.
func evalWebhookConfigFromEnv(o *Orchestrator) GitHubWebhookConfig {
	config := githubWebhookConfigFromEnv()
	config.Recorder = newEvalRecorderFromEnv(o, config.TenantID)
	return config
}
