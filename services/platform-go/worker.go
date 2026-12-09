package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

const defaultAIAnalyzeURL = "http://ai:8090/v1/analyze"

const (
	defaultWorkerPollInterval = time.Second
	defaultWorkerHTTPTimeout  = 15 * time.Second
	maxAIResponseBytes        = 1 << 20
)

var validFindingSeverities = map[string]bool{
	"critical": true,
	"high":     true,
	"medium":   true,
	"low":      true,
	"info":     true,
}

// reviewWorker polls for queued jobs and runs each one against the AI
// analyze endpoint, one job at a time.
type reviewWorker struct {
	orchestrator *Orchestrator
	client       *http.Client
	analyzeURL   string
	pollInterval time.Duration
}

// newReviewWorker builds a worker that POSTs to analyzeURL. timeout separate
// from pollInterval so tests can use a short poll without giving up response time.
func newReviewWorker(o *Orchestrator, analyzeURL string) *reviewWorker {
	return newReviewWorkerWithTimeout(o, analyzeURL, defaultWorkerPollInterval, defaultWorkerHTTPTimeout)
}

func newReviewWorkerWithTimeout(o *Orchestrator, analyzeURL string, pollInterval, timeout time.Duration) *reviewWorker {
	if strings.TrimSpace(analyzeURL) == "" {
		analyzeURL = defaultAIAnalyzeURL
	}
	if pollInterval <= 0 {
		pollInterval = defaultWorkerPollInterval
	}
	if timeout <= 0 {
		timeout = defaultWorkerHTTPTimeout
	}
	return &reviewWorker{
		orchestrator: o,
		client:       &http.Client{Timeout: timeout},
		analyzeURL:   analyzeURL,
		pollInterval: pollInterval,
	}
}

func aiAnalyzeURLFromEnv() string {
	if url := strings.TrimSpace(os.Getenv("VERIFORGE_AI_ANALYZE_URL")); url != "" {
		return url
	}
	return defaultAIAnalyzeURL
}

func (w *reviewWorker) start() {
	go func() {
		w.run(context.Background())
	}()
}

func (w *reviewWorker) run(ctx context.Context) {
	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.processOnce(ctx)
		}
	}
}

// processOnce claims and runs at most one queued job. It returns true if a
// job was claimed, false when no queued job was available.
func (w *reviewWorker) processOnce(ctx context.Context) bool {
	claimed, ok := w.orchestrator.claimNextQueued()
	if !ok {
		return false
	}
	w.runClaimed(ctx, claimed)
	return true
}

func (w *reviewWorker) runClaimed(ctx context.Context, claimed claimedJob) {
	if ctx.Err() != nil {
		w.failClaimed(claimed, fmt.Errorf("worker context done: %w", ctx.Err()))
		return
	}
	findings, err := w.analyze(ctx, claimed.job)
	if err != nil {
		w.failClaimed(claimed, err)
		return
	}
	if err := w.orchestrator.completeClaimed(claimed, findings); err != nil {
		log.Printf("veriforge platform: could not complete job %s: %v", claimed.job.JobID, err)
	}
}

func (w *reviewWorker) failClaimed(claimed claimedJob, cause error) {
	if err := w.orchestrator.failClaimed(claimed); err != nil {
		log.Printf("veriforge platform: could not fail job %s after %v: %v", claimed.job.JobID, cause, err)
	}
}

// analyze POSTs the full job (including contents) to the AI service and
// returns the mapped findings on a completed response.
func (w *reviewWorker) analyze(ctx context.Context, job ReviewJob) ([]ReviewFinding, error) {
	body, err := json.Marshal(job)
	if err != nil {
		return nil, fmt.Errorf("encode review job for ai service: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.analyzeURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build ai analyze request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call ai analyze endpoint: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("ai analyze endpoint returned status %d", resp.StatusCode)
	}
	var analysis aiAnalysisResponse
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxAIResponseBytes))
	if err := decoder.Decode(&analysis); err != nil {
		return nil, fmt.Errorf("decode ai analyze response: %w", err)
	}
	if analysis.Status != string(StateCompleted) {
		return nil, fmt.Errorf("ai analyze endpoint returned status %q", analysis.Status)
	}
	return mapAIFindings(analysis.Findings), nil
}

// aiAnalysisResponse mirrors the AI service response. Findings keep an int
// line so a fractional line from a broken upstream still decodes; mapping
// drops anything invalid.
type aiAnalysisResponse struct {
	JobID    string         `json:"job_id"`
	Status   string         `json:"status"`
	Findings []aiFinding    `json:"findings"`
	Error    *aiAnalysisErr `json:"error,omitempty"`
}

type aiAnalysisErr struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type aiFinding struct {
	Severity  string `json:"severity"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Title     string `json:"title"`
	Evidence  string `json:"evidence"`
	Validated bool   `json:"validated"`
}

// mapAIFindings maps AI findings to ReviewFinding. Findings from the AI are
// always Validated=false; gateway validation does not exist yet and is out of
// scope. Any finding that fails validation is dropped rather than failing
// the whole job.
func mapAIFindings(in []aiFinding) []ReviewFinding {
	out := make([]ReviewFinding, 0, len(in))
	for _, f := range in {
		if mapped, ok := mapAIFinding(f); ok {
			out = append(out, mapped)
		}
	}
	return out
}

func mapAIFinding(f aiFinding) (ReviewFinding, bool) {
	severity := strings.TrimSpace(f.Severity)
	if !validFindingSeverities[severity] {
		return ReviewFinding{}, false
	}
	if strings.TrimSpace(f.File) == "" || strings.TrimSpace(f.Title) == "" {
		return ReviewFinding{}, false
	}
	if f.Line < 1 {
		return ReviewFinding{}, false
	}
	return ReviewFinding{
		Severity:  severity,
		File:      f.File,
		Line:      f.Line,
		Title:     f.Title,
		Evidence:  f.Evidence,
		Validated: false,
	}, true
}

func cloneFindings(in []ReviewFinding) []ReviewFinding {
	if in == nil {
		return nil
	}
	out := make([]ReviewFinding, len(in))
	copy(out, in)
	return out
}

func cloneReviewJob(job ReviewJob) ReviewJob {
	out := job
	if job.PullRequest != nil {
		pr := *job.PullRequest
		out.PullRequest = &pr
	}
	if job.Files != nil {
		out.Files = append([]string(nil), job.Files...)
	}
	if job.Contents != nil {
		out.Contents = append([]ReviewContentItem(nil), job.Contents...)
	}
	return out
}

// claimedJob identifies one claimed (running) job by its storage key and
// generation token, so completion works for tenant-owned records too.
type claimedJob struct {
	storageID  string
	job        ReviewJob
	generation uint64
}

// claimNextQueued moves the oldest queued job to running, increments its
// attempts, and persists the transition. Cancelled and other non-queued jobs
// are never claimed.
func (o *Orchestrator) claimNextQueued() (claimedJob, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	var storageID string
	var oldest *reviewRecord
	for id, r := range o.jobs {
		if r.state != StateQueued {
			continue
		}
		if oldest == nil || r.updatedAt.Before(oldest.updatedAt) || (r.updatedAt.Equal(oldest.updatedAt) && r.generation < oldest.generation) {
			storageID, oldest = id, r
		}
	}
	if oldest == nil {
		return claimedJob{}, false
	}
	previous := o.captureState()
	oldest.state = StateRunning
	oldest.attempts++
	oldest.generation++
	oldest.updatedAt = o.now()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			oldest.durabilityPending = true
		} else {
			o.restoreState(previous)
			return claimedJob{}, false
		}
	}
	return claimedJob{storageID: storageID, job: cloneReviewJob(oldest.job), generation: oldest.generation}, true
}

// completeClaimed stores the findings and marks the job completed. It is a
// no-op (keeping the record cancelled) if the job was cancelled while running.
func (o *Orchestrator) completeClaimed(claimed claimedJob, findings []ReviewFinding) error {
	return o.finishClaimed(claimed, StateCompleted, findings)
}

// failClaimed marks the claimed job failed, or re-queues it for another
// attempt while RetryPolicy still allows one.
func (o *Orchestrator) failClaimed(claimed claimedJob) error {
	return o.finishClaimed(claimed, StateFailed, nil)
}

func (o *Orchestrator) finishClaimed(claimed claimedJob, finalState JobState, findings []ReviewFinding) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	previous := o.captureState()
	o.pruneLocked()
	r, ok := o.jobs[claimed.storageID]
	if !ok {
		return errors.New("job not found")
	}
	if r.state != StateRunning || r.generation != claimed.generation {
		return errors.New("stale generation token")
	}
	if finalState == StateCompleted {
		r.findings = cloneFindings(findings)
		r.state = StateCompleted
	} else if o.retry.CanRetry(r.attempts) {
		// Retry within the worker: failed -> queued transition semantics
		// without exposing an intermediate failed state.
		r.state = StateQueued
		r.generation++
	} else {
		r.state = StateFailed
	}
	r.updatedAt = o.now()
	o.pruneLocked()
	if err := o.persistLocked(); err != nil {
		if isUncertainPersistence(err) {
			r.durabilityPending = true
		} else {
			o.restoreState(previous)
		}
		return err
	}
	return nil
}
