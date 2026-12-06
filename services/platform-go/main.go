package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"
	"unicode/utf8"
)

const maxReviewBodyBytes int64 = 1 << 20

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
	Status   string          `json:"status"`
	Findings []ReviewFinding `json:"findings"`
}

type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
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

func reviewsHandler(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusAccepted, ReviewResult{JobID: job.JobID, Status: "queued", Findings: []ReviewFinding{}})
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "platform-go", "status": "ok"})
	})
	mux.HandleFunc("POST /v1/reviews", reviewsHandler)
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
