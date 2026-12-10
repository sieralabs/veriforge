package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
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

// evalWebhookConfigFromEnv builds the webhook config with the comparator
// comment recorder attached. Recording is enabled whenever the dataset
// directory resolves, which is always; a store that cannot be written
// surfaces as a retryable 503 per delivery.
func evalWebhookConfigFromEnv(o *Orchestrator) GitHubWebhookConfig {
	config := githubWebhookConfigFromEnv()
	config.Recorder = newEvalRecorderFromEnv(o)
	return config
}

// evalRecorder turns comparator review comments on reviewed heads into
// bug-bank candidate entries. It never submits review jobs and never
// consumes tenant quota; its only effect is a dataset file write.
type evalRecorder struct {
	store        *eval.Store
	orchestrator *Orchestrator
	authors      map[string]bool
	clock        func() time.Time
}

func newEvalRecorderFromEnv(o *Orchestrator) *evalRecorder {
	store, err := eval.NewStore(eval.DatasetDirFromEnv(os.Getenv))
	if err != nil {
		log.Printf("veriforge platform: eval dataset recording disabled: %s", sanitizeForLog(err.Error()))
		return nil
	}
	return &evalRecorder{store: store, orchestrator: o, authors: comparatorAuthorsFromEnv(os.Getenv), clock: func() time.Time { return time.Now().UTC() }}
}

// headReport is the pipeline outcome for one reviewed head, used both to
// gate recording (no report means no false negative) and to embed the
// initial report in the entry.
type headReport struct {
	jobID       string
	commitSHA   string
	status      JobState
	findings    []ReviewFinding
	modelStatus string
	contents    []ReviewContentItem
	updatedAt   time.Time
}

// reportForHead returns the newest pipeline report for repository at
// commitSHA. A queued or running job is not a report yet, so it does not
// count: recording waits for the completed outcome.
func (o *Orchestrator) reportForHead(repository, commitSHA string) (headReport, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var best *reviewRecord
	for _, r := range o.jobs {
		if r.job.Repository != repository || r.job.CommitSHA != commitSHA {
			continue
		}
		if r.state != StateCompleted && r.state != StateFailed {
			continue
		}
		if best == nil || r.updatedAt.After(best.updatedAt) {
			best = r
		}
	}
	if best == nil {
		return headReport{}, false
	}
	return headReport{
		jobID:       best.job.JobID,
		commitSHA:   best.job.CommitSHA,
		status:      best.state,
		findings:    cloneFindings(best.findings),
		modelStatus: best.modelStatus,
		contents:    cloneReviewJob(best.job).Contents,
		updatedAt:   best.updatedAt,
	}, true
}

// reportForPullRequest returns the newest pipeline report for the latest
// head reviewed on a pull request. It backs issue_comment recording, where
// the payload carries no head sha of its own.
func (o *Orchestrator) reportForPullRequest(repository string, prNumber int) (headReport, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var best *reviewRecord
	for _, r := range o.jobs {
		if r.job.Repository != repository || r.job.PullRequest == nil || *r.job.PullRequest != prNumber {
			continue
		}
		if r.state != StateCompleted && r.state != StateFailed {
			continue
		}
		if best == nil || r.updatedAt.After(best.updatedAt) {
			best = r
		}
	}
	if best == nil {
		return headReport{}, false
	}
	return headReport{
		jobID:       best.job.JobID,
		commitSHA:   best.job.CommitSHA,
		status:      best.state,
		findings:    cloneFindings(best.findings),
		modelStatus: best.modelStatus,
		contents:    cloneReviewJob(best.job).Contents,
		updatedAt:   best.updatedAt,
	}, true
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
		ID       int64  `json:"id"`
		Path     string `json:"path"`
		Line     *int   `json:"line"`
		DiffHunk string `json:"diff_hunk"`
		Body     string `json:"body"`
		User     struct {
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
	if payload.PullRequest == nil || payload.PullRequest.Number < 1 || payload.PullRequest.Head.SHA == "" {
		return githubCommentEvent{}, errors.New("review comment pull request and head sha are required")
	}
	if payload.Comment == nil || payload.Comment.ID < 1 || strings.TrimSpace(payload.Comment.User.Login) == "" {
		return githubCommentEvent{}, errors.New("review comment id and author are required")
	}
	event := githubCommentEvent{
		Repository:  payload.Repository.FullName,
		PRNumber:    payload.PullRequest.Number,
		HeadSHA:     payload.PullRequest.Head.SHA,
		CommentID:   payload.Comment.ID,
		Author:      payload.Comment.User.Login,
		Body:        payload.Comment.Body,
		Path:        payload.Comment.Path,
		DiffHunk:    payload.Comment.DiffHunk,
		HasLocation: true,
	}
	if payload.Comment.Line != nil {
		event.Line = *payload.Comment.Line
	}
	return event, nil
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
func (r *evalRecorder) record(event githubCommentEvent, source string) recordOutcome {
	if !r.authors[event.Author] {
		return ignored("comment author is not a configured comparator")
	}
	var report headReport
	var headSHA string
	if event.HasLocation {
		reported, ok := r.orchestrator.reportForHead(event.Repository, event.HeadSHA)
		if !ok {
			return ignored("no pipeline report for this head")
		}
		report = reported
		headSHA = event.HeadSHA
		if findingCovers(report.findings, event.Path, event.Line) {
			return ignored("pipeline reported a finding at this location")
		}
	} else {
		reported, ok := r.orchestrator.reportForPullRequest(event.Repository, event.PRNumber)
		if !ok {
			return ignored("no pipeline report for this pull request")
		}
		report = reported
		headSHA = reported.commitSHA
		// Without file and line the overlap cannot be checked; a report with
		// findings makes duplication plausible, so the comment is skipped.
		if len(report.findings) > 0 {
			return ignored("pipeline reported findings on this head")
		}
	}
	language, ok := r.languageFor(event, report)
	if !ok {
		return ignored("comment does not map to a supported language")
	}
	entry, err := r.buildEntry(event, report, headSHA, language)
	if err != nil {
		log.Printf("veriforge platform: could not build eval entry for comment %d: %s", event.CommentID, sanitizeForLog(err.Error()))
		return ignored("comment could not be recorded")
	}
	if r.store.Exists(entry.ID) {
		return recordOutcome{status: http.StatusOK, body: map[string]string{"status": "ignored", "reason": "entry already recorded", "id": entry.ID}}
	}
	if err := r.store.Put(entry); err != nil {
		if strings.Contains(err.Error(), "already exists") {
			return recordOutcome{status: http.StatusOK, body: map[string]string{"status": "ignored", "reason": "entry already recorded", "id": entry.ID}}
		}
		// A store failure is retryable: GitHub redelivers on 5xx.
		log.Printf("veriforge platform: could not record eval entry for comment %d: %s", event.CommentID, sanitizeForLog(err.Error()))
		return recordOutcome{status: http.StatusServiceUnavailable, body: map[string]string{"status": "error", "reason": "eval dataset store is unavailable"}}
	}
	log.Printf("veriforge platform: recorded eval entry %s (%s %s)", entry.ID, language, entry.DefectPattern)
	return recordOutcome{status: http.StatusAccepted, body: map[string]string{"status": "recorded", "id": entry.ID}}
}

func ignored(reason string) recordOutcome {
	return recordOutcome{status: http.StatusOK, body: map[string]string{"status": "ignored", "reason": reason}}
}

// languageFor resolves the entry language. Review comments carry a path; for
// issue comments the language is inferred from the reviewed contents.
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

func (r *evalRecorder) buildEntry(event githubCommentEvent, report headReport, headSHA, language string) (eval.Entry, error) {
	if len(headSHA) < 7 {
		return eval.Entry{}, errors.New("head sha is required")
	}
	id := eval.EntryID(event.Repository, headSHA, event.Path, event.Line, event.CommentID, event.Author)
	findings := make([]eval.Finding, 0, len(report.findings))
	for _, f := range report.findings {
		findings = append(findings, eval.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Evidence: f.Evidence})
	}
	entry := eval.Entry{
		Version:       eval.EntryVersion,
		ID:            id,
		Purpose:       eval.PurposeTag,
		Origin:        "webhook",
		Kind:          eval.KindFalseNegative,
		Repository:    event.Repository,
		CommitSHA:     headSHA,
		Language:      language,
		DefectPattern: eval.InferDefectPattern(event.Body),
		Status:        eval.StatusCandidate,
		DiffHunk:      event.DiffHunk,
		FileContext:   eval.FileContext{Path: event.Path, Excerpt: excerptAround(report.contents, event.Path, event.Line)},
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

// excerptAround returns the source lines around a comment location from the
// reviewed contents, so the entry carries the code the pipeline actually
// saw. Contents may have been pruned by retention; the diff hunk keeps the
// entry usable then.
func excerptAround(contents []ReviewContentItem, path string, line int) string {
	if path == "" {
		return ""
	}
	for _, item := range contents {
		if item.Path != path {
			continue
		}
		return excerptFromContent(item.Content, line)
	}
	return ""
}

// excerptFromContent returns up to 21 lines of content centred on line
// (1-based); a non-positive line keeps the first 21 lines.
func excerptFromContent(content string, line int) string {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 {
		return ""
	}
	const window = 10
	start := 0
	if line > 0 {
		if start = line - 1 - window; start < 0 {
			start = 0
		}
	}
	end := start + 2*window + 1
	if end > len(lines) {
		end = len(lines)
	}
	return strings.Join(lines[start:end], "\n")
}

// findingCovers reports whether a pipeline finding already points at the
// comment's file and line, meaning the comparator comment is not a miss.
// A finding without a line is treated as covering the file.
func findingCovers(findings []ReviewFinding, path string, line int) bool {
	if path == "" {
		return false
	}
	for _, f := range findings {
		if !sameReviewFile(f.File, path) {
			continue
		}
		if line == 0 || f.Line == 0 || f.Line == line {
			return true
		}
	}
	return false
}

// sameReviewFile matches a finding file against a comment path, accepting
// the relative-path variations the model may produce.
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
