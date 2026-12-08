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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxReviewBodyBytes int64 = 1 << 20
const defaultInMemoryMaxJobs = 1024
const defaultInMemoryTerminalRetention = 24 * time.Hour

var platformMetrics = NewMetrics()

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
	generation  uint64
	updatedAt   time.Time
}
type Orchestrator struct {
	mu              sync.RWMutex
	jobs            map[string]*reviewRecord
	idempotency     map[string]string
	owners          map[string]string
	retry           RetryPolicy
	store           *fileLifecycleStore
	nextGeneration  uint64
	memoryMaxJobs   int
	memoryRetention time.Duration
}

var errTenantQuotaExceeded = errors.New("tenant quota exceeded")
var errTenantOwnership = errors.New("job belongs to a different tenant")

func NewOrchestrator(policy RetryPolicy) *Orchestrator {
	return &Orchestrator{jobs: make(map[string]*reviewRecord), idempotency: make(map[string]string), owners: make(map[string]string), retry: policy.normalize(), store: nil}
}

func NewBoundedOrchestrator(policy RetryPolicy, maxJobs int, retention time.Duration) *Orchestrator {
	o := NewOrchestrator(policy)
	o.memoryMaxJobs = maxJobs
	o.memoryRetention = retention
	return o
}

func (o *Orchestrator) maxJobs() int {
	if o.store != nil {
		return o.store.options.MaxJobs
	}
	return o.memoryMaxJobs
}

func (o *Orchestrator) terminalRetention() time.Duration {
	if o.store != nil {
		return o.store.options.Retention
	}
	return o.memoryRetention
}

func (o *Orchestrator) now() time.Time {
	if o.store != nil {
		return o.store.now()
	}
	return time.Now().UTC()
}

func (o *Orchestrator) advanceGenerationLocked() uint64 {
	o.nextGeneration++
	return o.nextGeneration
}

type orchestratorMemory struct {
	jobs           map[string]*reviewRecord
	idempotency    map[string]string
	owners         map[string]string
	nextGeneration uint64
}

func (o *Orchestrator) captureMemoryLocked() orchestratorMemory {
	memory := orchestratorMemory{
		jobs:           make(map[string]*reviewRecord, len(o.jobs)),
		idempotency:    make(map[string]string, len(o.idempotency)),
		owners:         make(map[string]string, len(o.owners)),
		nextGeneration: o.nextGeneration,
	}
	for id, record := range o.jobs {
		copy := *record
		memory.jobs[id] = &copy
	}
	for key, id := range o.idempotency {
		memory.idempotency[key] = id
	}
	for id, tenant := range o.owners {
		memory.owners[id] = tenant
	}
	return memory
}

func (o *Orchestrator) restoreMemoryLocked(memory orchestratorMemory) {
	o.jobs = memory.jobs
	o.idempotency = memory.idempotency
	o.owners = memory.owners
	o.nextGeneration = memory.nextGeneration
}

// PersistenceOptions bounds the durable queue and controls terminal-job cleanup.
type PersistenceOptions struct {
	MaxJobs   int
	Retention time.Duration
	Now       func() time.Time
}

func NewPersistentOrchestrator(policy RetryPolicy, path string, options PersistenceOptions) (*Orchestrator, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("persistence path is required")
	}
	if options.MaxJobs < 1 {
		return nil, errors.New("max jobs must be positive")
	}
	store := &fileLifecycleStore{path: filepath.Clean(path), options: options}
	o := NewOrchestrator(policy)
	o.store = store
	if err := store.load(o); err != nil {
		return nil, err
	}
	return o, nil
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
	backup := o.captureMemoryLocked()
	if to == StateRunning {
		r.attempts++
		r.generation = o.advanceGenerationLocked()
	}
	r.state = to
	r.updatedAt = o.now()
	o.pruneLocked()
	if err := o.persistLocked(); err != nil {
		o.restoreMemoryLocked(backup)
		return err
	}
	return nil
}

func (o *Orchestrator) Submit(job ReviewJob, key string) (ReviewResult, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	return o.submitLocked(job, key, fingerprint, "", nil, nil)
}

func (o *Orchestrator) submitLocked(job ReviewJob, key, fingerprint, tenant string, reserve func() error, release func()) (ReviewResult, bool, error) {
	if key != "" {
		if existingID, ok := o.idempotency[key]; ok {
			r := o.jobs[existingID]
			if r == nil {
				delete(o.idempotency, key)
			} else {
				if tenant != "" {
					if owner, owned := o.owners[existingID]; !owned || owner != tenant {
						return ReviewResult{}, false, errTenantOwnership
					}
				}
				if r.fingerprint != fingerprint {
					return ReviewResult{}, false, errors.New("idempotency key was used with a different request")
				}
				return resultFor(r), true, nil
			}
		}
	}
	if _, exists := o.jobs[job.JobID]; exists {
		return ReviewResult{}, false, errors.New("job_id already exists")
	}
	if maxJobs := o.maxJobs(); maxJobs > 0 && len(o.jobs) >= maxJobs {
		return ReviewResult{}, false, errors.New("queue is full")
	}
	reserved := false
	if reserve != nil {
		if err := reserve(); err != nil {
			return ReviewResult{}, false, err
		}
		reserved = true
	}
	r := &reviewRecord{job: job, state: StateQueued, fingerprint: fingerprint, updatedAt: o.now()}
	o.jobs[job.JobID] = r
	if tenant != "" {
		o.owners[job.JobID] = tenant
	}
	if key != "" {
		o.idempotency[key] = job.JobID
	}
	if err := o.persistLocked(); err != nil {
		delete(o.jobs, job.JobID)
		delete(o.owners, job.JobID)
		if key != "" {
			delete(o.idempotency, key)
		}
		if reserved && release != nil {
			release()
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
	backup := o.captureMemoryLocked()
	r.state = StateQueued
	r.generation = o.advanceGenerationLocked()
	r.updatedAt = o.now()
	if err := o.persistLocked(); err != nil {
		o.restoreMemoryLocked(backup)
		return err
	}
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
		principal, ok := authorizer.Authenticate(r)
		if !ok || !authorizer.Authorize(principal, "review_submit", r.Header.Get("X-Veriforge-Tenant"), job.Repository) {
			writeDenied(w)
			return
		}
		result, duplicate, err := o.SubmitOwnedWithReservation(job, strings.TrimSpace(r.Header.Get("Idempotency-Key")), r.Header.Get("X-Veriforge-Tenant"), func() bool {
			return authorizer.Reserve(principal, "review_submit", r.Header.Get("X-Veriforge-Tenant"), job.Repository)
		}, func() {
			authorizer.Release(r.Header.Get("X-Veriforge-Tenant"))
		})
		if errors.Is(err, errTenantQuotaExceeded) || errors.Is(err, errTenantOwnership) {
			writeDenied(w)
			return
		}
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
		principal, authenticated := authorizer.Authenticate(r)
		if !authenticated {
			writeDenied(w)
			return
		}
		job, exists := o.job(id)
		ownerTenant, _ := o.owner(id)
		if !exists || ownerTenant != r.Header.Get("X-Veriforge-Tenant") {
			writeError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		if !authorizer.Authorize(principal, "review_cancel", r.Header.Get("X-Veriforge-Tenant"), job.Repository) {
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
		principal, authenticated := authorizer.Authenticate(r)
		if !authenticated {
			writeDenied(w)
			return
		}
		result, exists := o.Get(id)
		job, jobExists := o.job(id)
		ownerTenant, _ := o.owner(id)
		if !exists || !jobExists || ownerTenant != r.Header.Get("X-Veriforge-Tenant") {
			writeError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		if !authorizer.Authorize(principal, "review_read", r.Header.Get("X-Veriforge-Tenant"), job.Repository) {
			writeDenied(w)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
func (o *Orchestrator) job(jobID string) (ReviewJob, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	r, ok := o.jobs[jobID]
	if !ok {
		return ReviewJob{}, false
	}
	return r.job, true
}
func tenantIdempotencyKey(tenant, key string) string {
	if key == "" || tenant == "" {
		return key
	}
	return strconv.Itoa(len(tenant)) + ":" + tenant + key
}

func (o *Orchestrator) SubmitOwned(job ReviewJob, key, tenant string) (ReviewResult, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	result, duplicate, err := o.submitLocked(job, tenantIdempotencyKey(tenant, key), fingerprint, tenant, nil, nil)
	return result, duplicate, err
}

func (o *Orchestrator) SubmitOwnedWithReservation(job ReviewJob, key, tenant string, reserve func() bool, release func()) (ReviewResult, bool, error) {
	fingerprint := jobFingerprint(job)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruneLocked()
	result, duplicate, err := o.submitLocked(job, tenantIdempotencyKey(tenant, key), fingerprint, tenant, func() error {
		if reserve == nil || reserve() {
			return nil
		}
		return errTenantQuotaExceeded
	}, release)
	return result, duplicate, err
}
func (o *Orchestrator) owner(jobID string) (string, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	tenant, ok := o.owners[jobID]
	return tenant, ok
}
func (o *Orchestrator) delete(jobID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.jobs, jobID)
	delete(o.owners, jobID)
}

func newHandlerWithAuthorizer(authorizer *Authorizer) http.Handler {
	mux := http.NewServeMux()
	o := NewBoundedOrchestrator(RetryPolicy{MaxAttempts: 3}, defaultInMemoryMaxJobs, defaultInMemoryTerminalRetention)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "platform-go", "status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "platform-go", "status": "ready"})
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, platformMetrics.Snapshot()) })
	mux.HandleFunc("POST /v1/reviews", reviewsHandlerWith(o, authorizer))
	mux.HandleFunc("GET /v1/reviews/{job_id}", reviewStatusHandler(o, authorizer))
	mux.HandleFunc("POST /v1/reviews/{job_id}/cancel", cancelHandler(o, authorizer))
	mux.HandleFunc("POST /v1/webhooks/github", githubWebhookHandlerWith(o, githubWebhookConfigFromEnv()))
	return observeMiddleware(platformMetrics, mux)
}
func newHandler() http.Handler {
	a, _ := NewAuthorizerWithConfig(AuthModeDogfood, []configuredPrincipal{{Token: "test-token", Principal: Principal{ID: "test-user", TenantID: "test-tenant", Repository: "org/repo", Role: RoleOwner}}}, defaultTenantQuota)
	base := newHandlerWithAuthorizer(a)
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
