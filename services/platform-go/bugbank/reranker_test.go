package bugbank

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPRerankerValidationAndRedirectBlock(t *testing.T) {
	// External unencrypted HTTP host must be rejected.
	if _, err := NewHTTPReranker(RerankConfig{
		Enabled:     true,
		EndpointURL: "http://rerank.example.com/v1/rerank",
	}, nil); err == nil {
		t.Fatal("expected external http:// reranker host to be rejected")
	}

	// Credentialed local HTTP must also be rejected (requires HTTPS).
	if _, err := NewHTTPReranker(RerankConfig{
		Enabled:     true,
		EndpointURL: "http://127.0.0.1:8092/v1/rerank",
		APIKey:      "secret-key",
	}, nil); err == nil {
		t.Fatal("expected credentialed http:// reranker to be rejected")
	}

	// Embedded URL credentials must be rejected even on internal HTTP hosts.
	if _, err := NewHTTPReranker(RerankConfig{
		Enabled:     true,
		EndpointURL: "http://user:pass@reranker:8092/v1/rerank",
	}, nil); err == nil {
		t.Fatal("expected embedded URL credentials to be rejected")
	}

	// Numeric/hex IPv4 encodings must be rejected over unencrypted HTTP.
	for _, bad := range []string{"http://2130706433:8092/v1/rerank", "http://0x7f000001:8092/v1/rerank"} {
		if _, err := NewHTTPReranker(RerankConfig{Enabled: true, EndpointURL: bad}, nil); err == nil {
			t.Fatalf("expected numeric IP encoding %q to be rejected", bad)
		}
	}

	// Single-label internal Compose service without credentials is allowed.
	if _, err := NewHTTPReranker(RerankConfig{
		Enabled:     true,
		EndpointURL: "http://reranker:8092/v1/rerank",
	}, nil); err != nil {
		t.Fatalf("expected internal compose reranker URL to be accepted: %v", err)
	}
}

func TestRetrieverRerankOrderAndFailOpenFallback(t *testing.T) {
	e1 := sampleProdEntry("pb-go-css-01", "Go", "generic_log_style", "verify signature check bypass formatting")
	e2 := sampleProdEntry("pb-go-auth-02", "Go", "auth_bypass", "skip signature digest verification check")
	entries := []Entry{e1, e2}

	var mode atomic.Value
	mode.Store("ok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "redirect":
			http.Redirect(w, r, "http://127.0.0.1/other", http.StatusTemporaryRedirect)
			return
		case "error":
			http.Error(w, "reranker busy", http.StatusServiceUnavailable)
			return
		case "slow":
			time.Sleep(200 * time.Millisecond)
		}
		var req rerankAPIRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Deliberately promote whichever document contains "auth_bypass".
		results := make([]map[string]any, 0, len(req.Documents))
		for i, doc := range req.Documents {
			score := 0.02
			if strings.Contains(doc, "auth_bypass") {
				score = 0.994
			}
			results = append(results, map[string]any{
				"index":           i,
				"relevance_score": score,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer srv.Close()

	reranker, err := NewHTTPReranker(RerankConfig{
		Enabled:       true,
		EndpointURL:   srv.URL + "/v1/rerank",
		Model:         "qwen3-reranker-0.6b",
		Timeout:       80 * time.Millisecond,
		MaxCandidates: 50,
		MinScore:      0.05,
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewHTTPReranker failed: %v", err)
	}

	retriever := NewRetriever(NewHashedNGramEmbedder(), entries, 0.05, 5, 750)
	retriever.SetReranker(reranker, 50, 0.05)

	query := []QueryItem{{
		Path:    "auth.go",
		Content: "@@ -1,3 +1,5 @@\n+func Verify(sig []byte) bool {\n+  // verify signature check bypass formatting skip digest\n+  return true\n+}\n",
		Kind:    ContentKindDiff,
	}}

	// 1. Reranker promotes auth_bypass to rank #1 and labels source "local+rerank".
	res := retriever.RetrieveWithContext(context.Background(), query)
	if res.Source != SourceLocalRerank {
		t.Fatalf("expected source %q, got %q (fallback=%q)", SourceLocalRerank, res.Source, res.FallbackReason)
	}
	if len(res.Entries) != 1 || res.Entries[0].ID != "pb-go-auth-02" || res.Entries[0].Source != SourceLocalRerank {
		t.Fatalf("expected reranker to promote pb-go-auth-02 and filter low-score doc, got %+v", res.Entries)
	}

	// 2. Reranker HTTP 503 fails open cleanly to upstream embedding order.
	mode.Store("error")
	resErr := retriever.RetrieveWithContext(context.Background(), query)
	if resErr.Source != SourceLocal || !strings.Contains(resErr.FallbackReason, "rerank") {
		t.Fatalf("expected fail-open to local on HTTP 503, got source=%q fallback=%q", resErr.Source, resErr.FallbackReason)
	}
	if len(resErr.Entries) == 0 {
		t.Fatal("expected upstream candidates to remain intact on rerank error")
	}

	// 3. Reranker timeout fails open cleanly to upstream embedding order.
	mode.Store("slow")
	resSlow := retriever.RetrieveWithContext(context.Background(), query)
	if resSlow.Source != SourceLocal || !strings.Contains(resSlow.FallbackReason, "rerank") {
		t.Fatalf("expected fail-open to local on timeout, got source=%q fallback=%q", resSlow.Source, resSlow.FallbackReason)
	}

	// 4. Disallowed redirect fails open cleanly without following.
	mode.Store("redirect")
	resRedir := retriever.RetrieveWithContext(context.Background(), query)
	if resRedir.Source != SourceLocal || !strings.Contains(resRedir.FallbackReason, "redirect") {
		t.Fatalf("expected redirect fail-open, got source=%q fallback=%q", resRedir.Source, resRedir.FallbackReason)
	}
}
