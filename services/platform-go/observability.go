package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Metrics struct {
	mu        sync.Mutex
	values    map[string]float64
	latencies []float64
}

func NewMetrics() *Metrics {
	return &Metrics{values: map[string]float64{"queue_depth": 0, "request_count": 0, "failure_count": 0, "audit_events": 0}}
}
func (m *Metrics) Inc(name string, value float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[name] += value
}
func (m *Metrics) Observe(seconds float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.latencies = append(m.latencies, float64(time.Duration(seconds*1e9))/1e9)
}
func (m *Metrics) Snapshot() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]any{}
	for k, v := range m.values {
		out[k] = v
	}
	out["latency_observations"] = append([]float64(nil), m.latencies...)
	return out
}

var safeRequestID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

func requestID(r *http.Request) string {
	id := strings.TrimSpace(r.Header.Get("X-Request-Id"))
	if safeRequestID.MatchString(id) {
		return id
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "req-unknown"
	}
	return "req-" + hex.EncodeToString(b)
}
func structuredLog(event, id string, fields map[string]any) {
	fields["event"] = event
	fields["request_id"] = id
	if raw, err := json.Marshal(fields); err == nil {
		log.Print(string(raw))
	}
}

type metricsResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *metricsResponseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *metricsResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}
func observeMiddleware(metrics *Metrics, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := requestID(r)
		r.Header.Set("X-Request-Id", id)
		w.Header().Set("X-Request-Id", id)
		started := time.Now()
		metrics.Inc("request_count", 1)
		rw := &metricsResponseWriter{ResponseWriter: w}
		next.ServeHTTP(rw, r)
		metrics.Observe(time.Since(started).Seconds())
		if rw.status >= 400 {
			metrics.Inc("failure_count", 1)
		}
		structuredLog("request_finished", id, map[string]any{"method": r.Method, "path": r.URL.Path, "status": rw.status})
	})
}
