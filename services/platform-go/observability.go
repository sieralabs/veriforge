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
	mu           sync.Mutex
	values       map[string]float64
	latencies    [maxLatencyObservations]float64
	latencyCount int
	latencyNext  int
}

const maxLatencyObservations = 256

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
	m.latencies[m.latencyNext] = float64(time.Duration(seconds*1e9)) / 1e9
	m.latencyNext = (m.latencyNext + 1) % maxLatencyObservations
	if m.latencyCount < maxLatencyObservations {
		m.latencyCount++
	}
}
func (m *Metrics) Snapshot() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]any{}
	for k, v := range m.values {
		out[k] = v
	}
	observations := make([]float64, m.latencyCount)
	start := (m.latencyNext - m.latencyCount + maxLatencyObservations) % maxLatencyObservations
	for i := range observations {
		observations[i] = m.latencies[(start+i)%maxLatencyObservations]
	}
	out["latency_observations"] = observations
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

var secretField = regexp.MustCompile(`(?i)(authorization|token|secret|password|passwd|credential|api[_-]?key|private[_-]?key)`)
var bearerValue = regexp.MustCompile(`(?i)(bearer\s+)[^\s]+`)
var authorizationValue = regexp.MustCompile(`(?i)(authorization\s*:\s*)[^\s]+(?:\s+[^\s]+)?`)

func redactLogValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			if secretField.MatchString(key) {
				out[key] = "[REDACTED]"
			} else {
				out[key] = redactLogValue(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = redactLogValue(item)
		}
		return out
	case string:
		value = bearerValue.ReplaceAllString(value, `${1}[REDACTED]`)
		return authorizationValue.ReplaceAllString(value, `${1}[REDACTED]`)
	default:
		return value
	}
}

func structuredLog(event, id string, fields map[string]any) {
	payload := map[string]any{"event": event, "request_id": id}
	for key, value := range fields {
		if secretField.MatchString(key) {
			payload[key] = "[REDACTED]"
		} else {
			payload[key] = redactLogValue(value)
		}
	}
	if raw, err := json.Marshal(payload); err == nil {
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
