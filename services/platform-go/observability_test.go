package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetricsLatencyObservationsAreBoundedToNewestValues(t *testing.T) {
	metrics := NewMetrics()
	for value := 0; value < maxLatencyObservations+3; value++ {
		metrics.Observe(float64(value))
	}

	snapshot := metrics.Snapshot()
	observations := snapshot["latency_observations"].([]float64)
	if len(observations) != maxLatencyObservations {
		t.Fatalf("got %d observations, want %d", len(observations), maxLatencyObservations)
	}
	if observations[0] != 3 || observations[len(observations)-1] != maxLatencyObservations+2 {
		t.Fatalf("got oldest/newest %v/%v, want 3/%d", observations[0], observations[len(observations)-1], maxLatencyObservations+2)
	}
}

func TestMetricsOmitsUnimplementedStateCounters(t *testing.T) {
	snapshot := NewMetrics().Snapshot()
	if _, ok := snapshot["queue_depth"]; ok {
		t.Fatal("unimplemented queue_depth metric was published")
	}
	if _, ok := snapshot["audit_events"]; ok {
		t.Fatal("unimplemented audit_events metric was published")
	}
	if snapshot["request_count"] != float64(0) || snapshot["failure_count"] != float64(0) {
		t.Fatalf("working counters missing from snapshot: %#v", snapshot)
	}
}

func TestStructuredLogRedactsFieldsByConstruction(t *testing.T) {
	var output bytes.Buffer
	originalWriter := log.Writer()
	originalFlags := log.Flags()
	defer log.SetOutput(originalWriter)
	defer log.SetFlags(originalFlags)
	log.SetOutput(&output)
	log.SetFlags(0)

	fields := map[string]any{
		"token":  "secret-value",
		"nested": map[string]any{"password": "nested-secret", "message": "Bearer abc123"},
		"items":  []any{map[string]any{"api_key": "key-value"}},
	}
	structuredLog("test_event", "request-7", fields)

	line := output.String()
	for _, secret := range []string{"secret-value", "nested-secret", "Bearer abc123", "key-value"} {
		if strings.Contains(line, secret) {
			t.Fatalf("log leaked sensitive value %q: %s", secret, line)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &payload); err != nil {
		t.Fatalf("invalid structured log: %v", err)
	}
	if payload["request_id"] != "request-7" || payload["event"] != "test_event" {
		t.Fatalf("missing correlation fields: %#v", payload)
	}
	if fields["token"] != "secret-value" {
		t.Fatalf("structuredLog mutated caller fields: %#v", fields)
	}
}

func TestHealthAndReadyPreserveCorrelationID(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-Id", "health-check-1")
	recorder := httptest.NewRecorder()
	newHandler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK || recorder.Header().Get("X-Request-Id") != "health-check-1" {
		t.Fatalf("health response code/id = %d/%q", recorder.Code, recorder.Header().Get("X-Request-Id"))
	}

	req = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	req.Header.Set("X-Request-Id", "ready-check-1")
	recorder = httptest.NewRecorder()
	newHandler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK || recorder.Header().Get("X-Request-Id") != "ready-check-1" {
		t.Fatalf("ready response code/id = %d/%q", recorder.Code, recorder.Header().Get("X-Request-Id"))
	}
}
