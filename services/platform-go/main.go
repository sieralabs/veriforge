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
}
type Orchestrator struct {
	mu          sync.RWMutex
	jobs        map[string]*reviewRecord
	idempotency map[string]string
	retry       RetryPolicy
}

func NewOrchestrator(policy RetryPolicy) *Orchestrator {
	return &Orchestrator{jobs: make(map[string]*reviewRecord), idempotency: make(map[string]string), retry: policy.normalize()}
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
	r := &reviewRecord{job: job, state: StateQueued, fingerprint: fingerprint}
	o.jobs[job.JobID] = r
	if key != "" {
		o.idempotency[key] = job.JobID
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
	return nil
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

func reviewsHandlerWith(o *Orchestrator, authorizer *Authorizer) http.HandlerFunc {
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
		if _, ok := requireAuthorization(authorizer, "review_submit", r, r.Header.Get("X-Veriforge-Tenant"), job.Repository); !ok {
			writeDenied(w)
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
func cancelHandler(o *Orchestrator, authorizer *Authorizer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("job_id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "invalid_job_id", "job id is required")
			return
		}
		job, exists := o.job(id)
		if !exists {
			writeError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		if _, ok := requireAuthorization(authorizer, "review_cancel", r, r.Header.Get("X-Veriforge-Tenant"), job.Repository); !ok {
			writeDenied(w)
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
func reviewStatusHandler(o *Orchestrator, authorizer *Authorizer) http.HandlerFunc {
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
		job, _ := o.job(id)
		if _, ok := requireAuthorization(authorizer, "review_read", r, r.Header.Get("X-Veriforge-Tenant"), job.Repository); !ok {
			writeDenied(w)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
func (o *Orchestrator) job(jobID string) (ReviewJob, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	record, ok := o.jobs[jobID]
	if !ok {
		return ReviewJob{}, false
	}
	return record.job, true
}

func newHandlerWithAuthorizer(authorizer *Authorizer) http.Handler {
	mux := http.NewServeMux()
	o := NewOrchestrator(RetryPolicy{MaxAttempts: 3})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "platform-go", "status": "ok"})
	})
	mux.HandleFunc("POST /v1/reviews", reviewsHandlerWith(o, authorizer))
	mux.HandleFunc("GET /v1/reviews/{job_id}", reviewStatusHandler(o, authorizer))
	mux.HandleFunc("POST /v1/reviews/{job_id}/cancel", cancelHandler(o, authorizer))
	return mux
}

func newHandler() http.Handler {
	base := newHandlerWithAuthorizer(testAuthorizer())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer test-token")
		}
		if r.Header.Get("X-Veriforge-Tenant") == "" {
			r.Header.Set("X-Veriforge-Tenant", "test-tenant")
		}
		base.ServeHTTP(w, r)
	})
}

func testAuthorizer() *Authorizer {
	authorizer, _ := NewAuthorizer([]configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "test-user", TenantID: "test-tenant", Repository: "org/repo", Role: RoleOwner}}})
	return authorizer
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
	authorizer, err := AuthorizerFromEnv()
	if err != nil {
		log.Fatalf("platform authentication configuration error: %v", err)
	}
	server := &http.Server{Addr: ":" + strconv.Itoa(port), Handler: newHandlerWithAuthorizer(authorizer), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second}
	log.Printf("veriforge platform listening on %s", server.Addr)
	log.Fatal(server.ListenAndServe())
}
