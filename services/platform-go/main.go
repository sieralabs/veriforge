package main

import (
	"encoding/json"
	"log"
	"net/http"
	"time"
)

type ReviewJob struct {
	JobID       string   `json:"job_id"`
	Repository  string   `json:"repository"`
	PullRequest int      `json:"pull_request,omitempty"`
	CommitSHA   string   `json:"commit_sha"`
	Mode        string   `json:"mode"`
	Files       []string `json:"files,omitempty"`
}

type ReviewResult struct {
	JobID    string        `json:"job_id"`
	Status   string        `json:"status"`
	Findings []interface{} `json:"findings"`
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "platform-go", "status": "ok"})
	})
	mux.HandleFunc("POST /v1/reviews", func(w http.ResponseWriter, r *http.Request) {
		var job ReviewJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil || job.JobID == "" || job.Repository == "" || job.CommitSHA == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid review job"})
			return
		}
		writeJSON(w, http.StatusAccepted, ReviewResult{JobID: job.JobID, Status: "queued", Findings: []interface{}{}})
	})

	server := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("veriforge platform listening on %s", server.Addr)
	log.Fatal(server.ListenAndServe())
}
