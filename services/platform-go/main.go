package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxReviewBodyBytes int64 = 1 << 20

type JobState string

const (
	StateQueued    JobState = "queued"
	StateRunning   JobState = "running"
	StateCompleted JobState = "completed"
	StateFailed    JobState = "failed"
	StateCancelled JobState = "cancelled"
)

type RetryPolicy struct {
	MaxAttempts int
	Backoff     time.Duration
}

func (p RetryPolicy) normalize() RetryPolicy {
	if p.MaxAttempts < 1 {
		p.MaxAttempts = 1
	}
	if p.Backoff < 0 {
		p.Backoff = 0
	}
	return p
}
func (p RetryPolicy) CanRetry(attempts int) bool { return attempts < p.normalize().MaxAttempts }

type ReviewJob struct {
	JobID       string   `json:"job_id"`
	Repository  string   `json:"repository"`
	PullRequest *int     `json:"pull_request,omitempty"`
	CommitSHA   string   `json:"commit_sha"`
	Mode        string   `json:"mode"`
	Files       []string `json:"files,omitempty"`
}
type ReviewFinding struct {
	Severity  string `json:"severity"`
	File      string `json:"file,omitempty"`
	Line      int    `json:"line,omitempty"`
	Title     string `json:"title"`
	Evidence  string `json:"evidence,omitempty"`
	Validated bool   `json:"validated"`
}
type ReviewResult struct {
	JobID    string          `json:"job_id"`
	Status   JobState        `json:"status"`
	Findings []ReviewFinding `json:"findings"`
}
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
}

type reviewRecord struct {
	job         ReviewJob
	state       JobState
	attempts    int
	fingerprint string
	createdAt   time.Time
	updatedAt   time.Time
}
type Orchestrator struct {
	mu          sync.RWMutex
	jobs        map[string]*reviewRecord
	idempotency map[string]string
	retry       RetryPolicy
	store       *jobStore
}

func NewOrchestrator(policy RetryPolicy) *Orchestrator {
	return &Orchestrator{jobs: make(map[string]*reviewRecord), idempotency: make(map[string]string), retry: policy.normalize()}
}

// NewDurableOrchestrator opens the versioned store and recovers running jobs to queued.
func NewDurableOrchestrator(policy RetryPolicy, path string) (*Orchestrator, error) {
	store, err := newJobStore(path)
	if err != nil {
		return nil, err
	}
	state, err := store.load()
	if err != nil {
		return nil, err
	}
	o := &Orchestrator{jobs: make(map[string]*reviewRecord), idempotency: state.Idempotency, retry: policy.normalize(), store: store}
	dirty := false
	for id, saved := range state.Jobs {
		if saved.State == StateRunning {
			saved.State = StateQueued
			saved.UpdatedAt = time.Now().UTC()
			state.Jobs[id] = saved
			dirty = true
		}
		o.jobs[id] = fromPersisted(saved)
	}
	if dirty {
		if err := store.save(state); err != nil {
			return nil, err
		}
	}
	return o, nil
}

func fromPersisted(saved persistedJob) *reviewRecord {
	return &reviewRecord{job: saved.Job, state: saved.State, attempts: saved.Attempts, fingerprint: saved.Fingerprint, createdAt: saved.CreatedAt, updatedAt: saved.UpdatedAt}
}
func (o *Orchestrator) persistLocked() error {
	if o.store == nil {
		return nil
	}
	state := jobStoreFile{SchemaVersion: jobStoreSchemaVersion, Jobs: make(map[string]persistedJob, len(o.jobs)), Idempotency: o.idempotency}
	for id, r := range o.jobs {
		state.Jobs[id] = persistedJob{Job: r.job, State: r.state, Attempts: r.attempts, Fingerprint: r.fingerprint, CreatedAt: r.createdAt, UpdatedAt: r.updatedAt}
	}
	return o.store.save(state)
}
func validTransition(from, to JobState) bool {
	switch from {
	case StateQueued:
		return to == StateRunning || to == StateCancelled
	case StateRunning:
		return to == StateCompleted || to == StateFailed || to == StateCancelled
	case StateFailed:
		return to == StateQueued
	default:
		return false
	}
}
func (o *Orchestrator) transition(jobID string, to JobState) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return errors.New("job not found")
	}
	if !validTransition(r.state, to) {
		return errors.New("invalid job state transition")
	}
	if r.state == StateFailed && to == StateQueued && !o.retry.CanRetry(r.attempts) {
		return errors.New("retry is not allowed")
	}
	if to == StateRunning {
		r.attempts++
	}
	r.state = to
	r.updatedAt = time.Now().UTC()
	if err := o.persistLocked(); err != nil {
		return err
	}
	return nil
}
func (o *Orchestrator) Submit(job ReviewJob, key string) (ReviewResult, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	if key != "" {
		if existingID, ok := o.idempotency[key]; ok {
			r := o.jobs[existingID]
			if r.fingerprint != fingerprint {
				return ReviewResult{}, false, errors.New("idempotency key was used with a different request")
			}
			return resultFor(r), true, nil
		}
	}
	if _, exists := o.jobs[job.JobID]; exists {
		return ReviewResult{}, false, errors.New("job_id already exists")
	}
	now := time.Now().UTC()
	r := &reviewRecord{job: job, state: StateQueued, fingerprint: fingerprint, createdAt: now, updatedAt: now}
	o.jobs[job.JobID] = r
	if key != "" {
		o.idempotency[key] = job.JobID
	}
	if err := o.persistLocked(); err != nil {
		delete(o.jobs, job.JobID)
		if key != "" {
			delete(o.idempotency, key)
		}
		return ReviewResult{}, false, err
	}
	return resultFor(r), false, nil
}
func (o *Orchestrator) Get(jobID string) (ReviewResult, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return ReviewResult{}, false
	}
	return resultFor(r), true
}
func (o *Orchestrator) Transition(jobID string, to JobState) error { return o.transition(jobID, to) }
func (o *Orchestrator) Cancel(jobID string) error                  { return o.transition(jobID, StateCancelled) }
func (o *Orchestrator) Retry(jobID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return errors.New("job not found")
	}
	if r.state != StateFailed || !o.retry.CanRetry(r.attempts) {
		return errors.New("retry is not allowed")
	}
	r.state = StateQueued
	r.updatedAt = time.Now().UTC()
	return o.persistLocked()
}

// ClaimNext atomically takes the oldest queued job for a worker.
func (o *Orchestrator) ClaimNext() (ReviewJob, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var selected *reviewRecord
	for _, r := range o.jobs {
		if r.state == StateQueued && (selected == nil || r.createdAt.Before(selected.createdAt)) {
			selected = r
		}
	}
	if selected == nil {
		return ReviewJob{}, false, nil
	}
	selected.state = StateRunning
	selected.attempts++
	selected.updatedAt = time.Now().UTC()
	if err := o.persistLocked(); err != nil {
		return ReviewJob{}, false, err
	}
	return selected.job, true, nil
}

// Retain removes terminal records older than maxAge and returns the count.
func (o *Orchestrator) Retain(now time.Time, maxAge time.Duration) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	cutoff := now.Add(-maxAge)
	removed := 0
	for id, r := range o.jobs {
		if (r.state == StateCompleted || r.state == StateCancelled || r.state == StateFailed) && r.updatedAt.Before(cutoff) {
			delete(o.jobs, id)
			removed++
		}
	}
	for key, id := range o.idempotency {
		if _, ok := o.jobs[id]; !ok {
			delete(o.idempotency, key)
		}
	}
	if removed > 0 {
		return removed, o.persistLocked()
	}
	return 0, nil
}

func (o *Orchestrator) Attempts(jobID string) (int, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return 0, false
	}
	return r.attempts, true
}
func resultFor(r *reviewRecord) ReviewResult {
	return ReviewResult{JobID: r.job.JobID, Status: r.state, Findings: []ReviewFinding{}}
}
func jobFingerprint(job ReviewJob) string {
	b, _ := json.Marshal(job)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, ErrorResponse{Error: ErrorDetail{Code: code, Message: message}})
}
func validateReviewJob(job ReviewJob) error {
	if job.JobID == "" || job.Repository == "" || job.CommitSHA == "" || job.Mode == "" {
		return errors.New("missing required review job field")
	}
	if utf8.RuneCountInString(job.CommitSHA) < 7 {
		return errors.New("commit_sha must be at least 7 characters")
	}
	if job.Mode != "review" && job.Mode != "security" && job.Mode != "qa" {
		return errors.New("mode must be one of review, security, or qa")
	}
	if job.PullRequest != nil && *job.PullRequest < 1 {
		return errors.New("pull_request must be at least 1")
	}
	return nil
}
func decodeReviewJob(w http.ResponseWriter, r *http.Request) (ReviewJob, error) {
	var job ReviewJob
	if r.ContentLength > maxReviewBodyBytes {
		return job, &http.MaxBytesError{Limit: maxReviewBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxReviewBodyBytes))
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&job); err != nil {
		return job, err
	}
	if err := validateReviewJob(job); err != nil {
		return job, err
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		return job, err
	}
	return job, nil
}
func rejectTrailingJSON(buffered io.Reader, body io.Reader) error {
	for _, source := range []io.Reader{buffered, body} {
		var one [1]byte
		for {
			n, err := source.Read(one[:])
			if n == 1 && !isJSONWhitespace(one[0]) {
				return errors.New("request body must contain exactly one JSON value")
			}
			if err != nil {
				if err == io.EOF {
					break
				}
				return err
			}
		}
	}
	return nil
}
func isJSONWhitespace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\n' || value == '\r'
}

func reviewsHandlerWith(o *Orchestrator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		job, err := decodeReviewJob(w, r)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				r.Body = http.NoBody
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "review job body exceeds the maximum size")
				return
			}
			r.Body = http.NoBody
			writeError(w, http.StatusBadRequest, "invalid_review_job", "review job request is invalid")
			return
		}
		result, duplicate, err := o.Submit(job, strings.TrimSpace(r.Header.Get("Idempotency-Key")))
		if err != nil {
			writeError(w, http.StatusConflict, "idempotency_conflict", err.Error())
			return
		}
		if duplicate {
			writeJSON(w, http.StatusOK, result)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	}
}
func cancelHandler(o *Orchestrator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "invalid_job_id", "job id is required")
			return
		}
		if err := o.Cancel(id); err != nil {
			if err.Error() == "job not found" {
				writeError(w, http.StatusNotFound, "job_not_found", err.Error())
			} else {
				writeError(w, http.StatusConflict, "invalid_transition", err.Error())
			}
			return
		}
		result, _ := o.Get(id)
		writeJSON(w, http.StatusOK, result)
	}
}
func reviewStatusHandler(o *Orchestrator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "invalid_job_id", "job id is required")
			return
		}
		result, ok := o.Get(id)
		if !ok {
			writeError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
func newHandler() http.Handler {
	mux := http.NewServeMux()
	var o *Orchestrator
	if path := os.Getenv("VERIFORGE_JOB_STORE"); path != "" {
		var err error
		o, err = NewDurableOrchestrator(RetryPolicy{MaxAttempts: 3}, path)
		if err != nil {
			log.Fatalf("open durable job store: %v", err)
		}
	} else {
		o = NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "platform-go", "status": "ok"})
	})
	mux.HandleFunc("POST /v1/reviews", reviewsHandlerWith(o))
	mux.HandleFunc("GET /v1/reviews/{job_id}", reviewStatusHandler(o))
	mux.HandleFunc("POST /v1/reviews/{job_id}/cancel", cancelHandler(o))
	return mux
}
func main() {
	port := 8080
	if configuredPort := os.Getenv("VERIFORGE_PLATFORM_PORT"); configuredPort != "" {
		parsedPort, err := strconv.Atoi(configuredPort)
		if err != nil || parsedPort < 1 || parsedPort > 65535 {
			log.Fatalf("VERIFORGE_PLATFORM_PORT must be an integer between 1 and 65535")
		}
		port = parsedPort
	}
	server := &http.Server{Addr: ":" + strconv.Itoa(port), Handler: newHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second}
	log.Printf("veriforge platform listening on %s", server.Addr)
	log.Fatal(server.ListenAndServe())
}
