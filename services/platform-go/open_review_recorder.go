package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	openRecordingVersion         = 1
	defaultOpenRecordingDir      = "/var/lib/veriforge/eval-dataset/open-reviews"
	maxOpenRecordingBytes        = 4 << 20
	maxComparatorCommentChars    = 5000
	maxOpenComparatorPages       = 2
	maxOpenComparatorRetries     = 1
	comparatorFetchSuccess       = "success"
	comparatorFetchFailed        = "failed"
	comparatorFetchRateLimited   = "rate_limited"
	comparatorFetchNotApplicable = "not_applicable"
	comparatorFetchPending       = "pending"
	codeRabbitAuthor             = "coderabbitai[bot]"
)

var openRecordingJobPattern = regexp.MustCompile(`^open-[0-9a-f]{24}$`)

type openComparatorFetch struct {
	Status    string     `json:"status"`
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
	Error     string     `json:"error,omitempty"`
	Truncated bool       `json:"truncated"`
}

type openComparatorComment struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author"`
	Path      string    `json:"path,omitempty"`
	Line      int       `json:"line,omitempty"`
	Side      string    `json:"side,omitempty"`
	Body      string    `json:"body"`
	DiffHunk  string    `json:"diff_hunk,omitempty"`
	HTMLURL   string    `json:"html_url,omitempty"`
	CommitSHA string    `json:"commit_sha,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type openReviewRecording struct {
	Version            int                     `json:"version"`
	JobID              string                  `json:"job_id"`
	Status             JobState                `json:"status"`
	Repository         string                  `json:"repository"`
	PullRequest        *int                    `json:"pull_request,omitempty"`
	PullRequestURL     string                  `json:"pull_request_url,omitempty"`
	CommitSHA          string                  `json:"commit_sha"`
	Mode               string                  `json:"mode"`
	ModelStatus        string                  `json:"model_status,omitempty"`
	Model              string                  `json:"model,omitempty"`
	Findings           []ReviewFinding         `json:"findings"`
	FilesReviewed      int                     `json:"files_reviewed"`
	Truncated          bool                    `json:"truncated"`
	Warnings           []string                `json:"warnings,omitempty"`
	ComparatorFetch    openComparatorFetch     `json:"comparator_fetch"`
	ComparatorComments []openComparatorComment `json:"comparator_comments,omitempty"`
	SubmittedAt        time.Time               `json:"submitted_at"`
	UpdatedAt          time.Time               `json:"updated_at"`
	CompletedAt        *time.Time              `json:"completed_at,omitempty"`
}

type openReviewRecorder struct {
	dir                  string
	github               *githubOpenClient
	evalRecorder         *evalRecorder
	clock                func() time.Time
	comparatorRetryDelay time.Duration
	writeMu              sync.Mutex
	terminalMu           sync.Mutex
}

func openRecordingDirFromEnv() string {
	if dir := strings.TrimSpace(os.Getenv("VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR")); dir != "" {
		return dir
	}
	return defaultOpenRecordingDir
}

func newOpenReviewRecorderFromEnv(github *githubOpenClient) *openReviewRecorder {
	recorder, err := newOpenReviewRecorder(openRecordingDirFromEnv(), github)
	if err != nil {
		log.Printf("veriforge platform: open review recording disabled: %s", sanitizeForLog(err.Error()))
		return nil
	}
	return recorder
}

func newOpenReviewRecorder(dir string, github *githubOpenClient) (*openReviewRecorder, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("recording directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create open review recording directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("protect open review recording directory: %w", err)
	}
	return &openReviewRecorder{dir: dir, github: github, clock: func() time.Time { return time.Now().UTC() }, comparatorRetryDelay: 2 * time.Minute}, nil
}

func (r *openReviewRecorder) path(jobID string) (string, error) {
	if !openRecordingJobPattern.MatchString(jobID) {
		return "", errors.New("invalid open recording job id")
	}
	return filepath.Join(r.dir, jobID+".json"), nil
}

func clampRecordingText(value string, maxChars int) (string, bool) {
	if utf8.RuneCountInString(value) <= maxChars {
		return value, false
	}
	runes := []rune(value)
	return string(runes[:maxChars]), true
}

func (r *openReviewRecorder) readLocked(jobID string) (openReviewRecording, bool, error) {
	path, err := r.path(jobID)
	if err != nil {
		return openReviewRecording{}, false, err
	}
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return openReviewRecording{}, false, nil
	}
	if err != nil {
		return openReviewRecording{}, false, err
	}
	if len(body) > maxOpenRecordingBytes {
		return openReviewRecording{}, false, errors.New("open review recording exceeds maximum size")
	}
	var record openReviewRecording
	if err := json.Unmarshal(body, &record); err != nil {
		return openReviewRecording{}, false, err
	}
	if record.JobID != jobID || record.Version != openRecordingVersion {
		return openReviewRecording{}, false, errors.New("open review recording identity is invalid")
	}
	return record, true, nil
}

func writeOpenRecordingAtomic(path string, record openReviewRecording) error {
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if len(body) > maxOpenRecordingBytes {
		return errors.New("open review recording exceeds maximum size")
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".open-review-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(body); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func (r *openReviewRecorder) update(jobID string, mutate func(*openReviewRecording)) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	record, exists, err := r.readLocked(jobID)
	if err != nil {
		return err
	}
	if !exists {
		record = openReviewRecording{Version: openRecordingVersion, JobID: jobID, Findings: []ReviewFinding{}, ComparatorComments: []openComparatorComment{}, ComparatorFetch: openComparatorFetch{Status: comparatorFetchPending}, SubmittedAt: r.clock().UTC()}
	}
	mutate(&record)
	record.UpdatedAt = r.clock().UTC()
	path, err := r.path(jobID)
	if err != nil {
		return err
	}
	return writeOpenRecordingAtomic(path, record)
}

func recordingTerminal(status JobState) bool {
	return status == StateCompleted || status == StateFailed || status == StateCancelled
}

func (r *openReviewRecorder) recordSubmission(input openReviewInput, job ReviewJob, result ReviewResult) {
	if r == nil {
		return
	}
	err := r.update(result.JobID, func(record *openReviewRecording) {
		alreadyTerminal := recordingTerminal(record.Status)
		record.Repository = input.repository
		record.PullRequest = input.pullRequest
		record.PullRequestURL = input.pullRequestURL
		record.CommitSHA = input.commitSHA
		record.Mode = input.mode
		record.FilesReviewed = len(input.contents)
		record.Truncated = input.truncated
		record.Warnings = append([]string(nil), input.warnings...)
		if alreadyTerminal && !recordingTerminal(result.Status) {
			return
		}
		record.Status = result.Status
		record.ModelStatus = result.ModelStatus
		record.Model = result.Model
		record.Findings = cloneFindings(result.Findings)
		if recordingTerminal(result.Status) {
			completed := r.clock().UTC()
			record.CompletedAt = &completed
		}
	})
	if err != nil {
		log.Printf("veriforge platform: could not record open review submission %s: %s", sanitizeJobIDForLog(result.JobID), sanitizeForLog(err.Error()))
		return
	}
	if recordingTerminal(result.Status) {
		go r.recordTerminal(job, result)
	}
}

func mergeRecordingJob(record *openReviewRecording, job ReviewJob, result ReviewResult, now time.Time) {
	record.Status = result.Status
	record.Repository = job.Repository
	record.PullRequest = job.PullRequest
	if job.PullRequest != nil && strings.Count(job.Repository, "/") == 1 {
		record.PullRequestURL = fmt.Sprintf("https://github.com/%s/pull/%d", job.Repository, *job.PullRequest)
	}
	record.CommitSHA = job.CommitSHA
	record.Mode = job.Mode
	record.ModelStatus = result.ModelStatus
	record.Model = result.Model
	record.Findings = cloneFindings(result.Findings)
	if len(job.Contents) > 0 {
		record.FilesReviewed = len(job.Contents)
	}
	completed := now.UTC()
	record.CompletedAt = &completed
	if record.ComparatorFetch.Status == "" {
		record.ComparatorFetch.Status = comparatorFetchPending
	}
}

func (r *openReviewRecorder) recordTerminal(job ReviewJob, result ReviewResult) {
	r.recordTerminalAttempt(job, result, 0)
}

func (r *openReviewRecorder) recordTerminalAttempt(job ReviewJob, result ReviewResult, attempt int) {
	if r == nil || !strings.HasPrefix(job.JobID, openReviewJobPrefix) || !recordingTerminal(result.Status) {
		return
	}
	r.terminalMu.Lock()
	defer r.terminalMu.Unlock()
	now := r.clock().UTC()
	if err := r.update(job.JobID, func(record *openReviewRecording) { mergeRecordingJob(record, job, result, now) }); err != nil {
		log.Printf("veriforge platform: could not record terminal open review %s: %s", sanitizeJobIDForLog(job.JobID), sanitizeForLog(err.Error()))
		return
	}
	if job.PullRequest == nil || strings.Count(job.Repository, "/") != 1 {
		_ = r.update(job.JobID, func(record *openReviewRecording) {
			record.ComparatorFetch.Status = comparatorFetchNotApplicable
			record.ComparatorFetch.Error = ""
		})
		return
	}
	parts := strings.SplitN(job.Repository, "/", 2)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	comments, truncated, err := r.github.codeRabbitReviewComments(ctx, openPullRequest{Owner: parts[0], Repo: parts[1], Number: *job.PullRequest})
	cancel()
	fetchedAt := r.clock().UTC()
	status := comparatorFetchSuccess
	message := ""
	if err != nil {
		status = comparatorFetchFailed
		message = err.Error()
		var openErr *openAPIError
		if errors.As(err, &openErr) && openErr.code == "github_rate_limited" {
			status = comparatorFetchRateLimited
			message = "GitHub public rate limit was reached while fetching comparator comments"
		}
	}
	if updateErr := r.update(job.JobID, func(record *openReviewRecording) {
		record.ComparatorFetch = openComparatorFetch{Status: status, FetchedAt: &fetchedAt, Error: message, Truncated: truncated}
		if err == nil {
			record.ComparatorComments = comments
		}
	}); updateErr != nil {
		log.Printf("veriforge platform: could not store comparator comments for %s: %s", sanitizeJobIDForLog(job.JobID), sanitizeForLog(updateErr.Error()))
		return
	}
	if err == nil {
		r.recordComparatorCandidates(job, comments)
		if len(comments) == 0 && attempt < maxOpenComparatorRetries && r.comparatorRetryDelay > 0 {
			retryJob := cloneReviewJob(job)
			retryResult := result
			retryResult.Findings = cloneFindings(result.Findings)
			go func() {
				timer := time.NewTimer(r.comparatorRetryDelay)
				<-timer.C
				r.recordTerminalAttempt(retryJob, retryResult, attempt+1)
			}()
		}
	}
}

func (r *openReviewRecorder) recordComparatorCandidates(job ReviewJob, comments []openComparatorComment) {
	if r == nil || r.evalRecorder == nil || job.PullRequest == nil {
		return
	}
	report, ok := r.evalRecorder.orchestrator.reportForJob(openReviewTenant, job)
	if !ok {
		return
	}
	reviewedPaths := make(map[string]bool, len(job.Contents))
	for _, item := range job.Contents {
		reviewedPaths[item.Path] = true
	}
	for _, comment := range comments {
		// Review comments from superseded heads are kept in the raw recording
		// for comparison, but only findings anchored to the exact reviewed
		// head can become false-negative candidates for that head.
		if comment.CommitSHA != job.CommitSHA || !reviewedPaths[comment.Path] {
			continue
		}
		outcome := r.evalRecorder.recordForTenantWithReport(githubCommentEvent{
			Repository:  job.Repository,
			PRNumber:    *job.PullRequest,
			HeadSHA:     comment.CommitSHA,
			CommentID:   comment.ID,
			Author:      comment.Author,
			Body:        comment.Body,
			Path:        comment.Path,
			Line:        comment.Line,
			DiffHunk:    comment.DiffHunk,
			Side:        comment.Side,
			HasLocation: comment.Path != "",
		}, openReviewTenant, "open-review", &report)
		if outcome.status >= 500 {
			log.Printf("veriforge platform: comparator comment %d could not enter the bug bank: %s", comment.ID, sanitizeForLog(outcome.body["reason"]))
		}
	}
}

type githubReviewComment struct {
	ID               int64     `json:"id"`
	Body             string    `json:"body"`
	Path             string    `json:"path"`
	Line             *int      `json:"line"`
	OriginalLine     *int      `json:"original_line"`
	DiffHunk         string    `json:"diff_hunk"`
	OriginalDiffHunk string    `json:"original_diff_hunk"`
	Side             string    `json:"side"`
	OriginalSide     string    `json:"original_side"`
	HTMLURL          string    `json:"html_url"`
	CommitID         string    `json:"commit_id"`
	OriginalCommitID string    `json:"original_commit_id"`
	CreatedAt        time.Time `json:"created_at"`
	User             struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (c *githubOpenClient) codeRabbitReviewComments(ctx context.Context, pr openPullRequest) ([]openComparatorComment, bool, error) {
	comments := []openComparatorComment{}
	truncated := false
	for page := 1; page <= maxOpenComparatorPages; page++ {
		requestURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls/%d/comments?per_page=100&page=%d", pr.Owner, pr.Repo, pr.Number, page)
		body, err := c.get(ctx, requestURL, maxOpenRecordingBytes)
		if err != nil {
			return nil, truncated, err
		}
		var pageComments []githubReviewComment
		if err := json.Unmarshal(body, &pageComments); err != nil {
			return nil, truncated, fmt.Errorf("decode comparator comments: %w", err)
		}
		for _, comment := range pageComments {
			if comment.User.Login != codeRabbitAuthor {
				continue
			}
			text, bodyTruncated := clampRecordingText(comment.Body, maxComparatorCommentChars)
			rawHunk := comment.OriginalDiffHunk
			if rawHunk == "" {
				rawHunk = comment.DiffHunk
			}
			hunk, hunkTruncated := clampRecordingText(rawHunk, maxComparatorCommentChars)
			truncated = truncated || bodyTruncated || hunkTruncated
			line := 0
			if comment.OriginalLine != nil {
				line = *comment.OriginalLine
			} else if comment.Line != nil {
				line = *comment.Line
			}
			sha := comment.OriginalCommitID
			if sha == "" {
				sha = comment.CommitID
			}
			side := comment.OriginalSide
			if side == "" {
				side = comment.Side
			}
			comments = append(comments, openComparatorComment{ID: comment.ID, Author: comment.User.Login, Path: comment.Path, Line: line, Side: side, Body: text, DiffHunk: hunk, HTMLURL: comment.HTMLURL, CommitSHA: sha, CreatedAt: comment.CreatedAt})
		}
		if len(pageComments) < 100 {
			return comments, truncated, nil
		}
	}
	return comments, true, nil
}
