package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func encodeGitHubContentsFile(t *testing.T, path, content string) []byte {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString([]byte(content))
	// Simulate GitHub Contents API 60-char line wrapping.
	var wrapped strings.Builder
	for i := 0; i < len(b64); i += 60 {
		end := i + 60
		if end > len(b64) {
			end = len(b64)
		}
		wrapped.WriteString(b64[i:end])
		wrapped.WriteByte('\n')
	}
	payload, err := json.Marshal(map[string]any{
		"type":     "file",
		"encoding": "base64",
		"size":     len(content),
		"path":     path,
		"content":  wrapped.String(),
	})
	if err != nil {
		t.Fatalf("marshal contents file: %v", err)
	}
	return payload
}

func TestGitHubContextFullModifiedFileFetchAndSecretMasking(t *testing.T) {
	headSHA := "0123456789abcdef0123456789abcdef01234567"
	rawFile := strings.Join([]string{
		"package auth",
		"",
		`const apiKey = "sk-live-secretvalue1234567890"`,
		`const ghToken = "ghp_1234567890abcdef1234567890"`,
		`const authHeader = "Bearer supersecrettokenvalue"`,
		"const pemKey = `-----BEGIN PRIVATE KEY-----",
		"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC",
		"-----END PRIVATE KEY-----`",
		`func Verify(token string) bool {`,
		`    return token != ""`,
		`}`,
		"",
	}, "\n")

	var sawRef, sawAuth string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/octo/repo/contents/pkg/auth.go" {
			sawRef = r.URL.Query().Get("ref")
			sawAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(encodeGitHubContentsFile(t, "pkg/auth.go", rawFile))
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()

	fetcher := newGitHubContextFetcher(api.URL, defaultGitHubContextConfig())
	diff := `diff --git a/pkg/auth.go b/pkg/auth.go
index 1111111..2222222 100644
--- a/pkg/auth.go
+++ b/pkg/auth.go
@@ -9,3 +9,3 @@
 func Verify(token string) bool {
-    return false
+    return token != ""
 }
`
	res := fetcher.FetchForDiff(context.Background(), "ghs_install_tok", "octo", "repo", headSHA, diff)
	if sawRef != headSHA {
		t.Fatalf("expected ref=%q, got %q", headSHA, sawRef)
	}
	if sawAuth != "Bearer ghs_install_tok" {
		t.Fatalf("expected Bearer auth header, got %q", sawAuth)
	}
	if len(res.FullFiles) != 1 || res.FullFiles[0].Path != "pkg/auth.go" {
		t.Fatalf("expected 1 full file pkg/auth.go, got %+v", res.FullFiles)
	}
	got := res.FullFiles[0].Content
	for _, secret := range []string{
		"sk-live-secretvalue1234567890",
		"ghp_1234567890abcdef1234567890",
		"supersecrettokenvalue",
		"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC",
	} {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked into fetched context:\n%s", secret, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in masked content:\n%s", got)
	}
	if !strings.Contains(got, `func Verify(token string) bool {`) {
		t.Fatalf("expected non-secret code preserved:\n%s", got)
	}
	if strings.Count(got, "\n") != strings.Count(rawFile, "\n") {
		t.Fatalf("line count changed after masking: got %d, want %d", strings.Count(got, "\n"), strings.Count(rawFile, "\n"))
	}
}

func TestGitHubContextRelatedImportsAndGoSiblingsWithinBudget(t *testing.T) {
	headSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("go same-package siblings skip tests and symlinks", func(t *testing.T) {
		files := map[string]string{
			"pkg/service.go": "package pkg\nfunc Handle() { helper() }\n",
			"pkg/helper.go":  "package pkg\nfunc helper() {}\n",
			"pkg/types.go":   "package pkg\ntype User struct{ ID string }\n",
		}
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("ref") != headSHA {
				http.Error(w, "wrong ref", http.StatusBadRequest)
				return
			}
			switch r.URL.Path {
			case "/repos/octo/repo/contents/pkg":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"name": "service.go", "path": "pkg/service.go", "type": "file", "size": len(files["pkg/service.go"])},
					{"name": "helper.go", "path": "pkg/helper.go", "type": "file", "size": len(files["pkg/helper.go"])},
					{"name": "types.go", "path": "pkg/types.go", "type": "file", "size": len(files["pkg/types.go"])},
					{"name": "service_test.go", "path": "pkg/service_test.go", "type": "file", "size": 100},
					{"name": "link.go", "path": "pkg/link.go", "type": "symlink", "size": 50},
				})
				return
			}
			const prefix = "/repos/octo/repo/contents/"
			if strings.HasPrefix(r.URL.Path, prefix) {
				p := strings.TrimPrefix(r.URL.Path, prefix)
				if content, ok := files[p]; ok {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(encodeGitHubContentsFile(t, p, content))
					return
				}
			}
			http.NotFound(w, r)
		}))
		defer api.Close()

		fetcher := newGitHubContextFetcher(api.URL, defaultGitHubContextConfig())
		res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, []string{"pkg/service.go"})
		if len(res.FullFiles) != 1 || res.FullFiles[0].Path != "pkg/service.go" {
			t.Fatalf("unexpected full files: %+v", res.FullFiles)
		}
		if len(res.ContextFiles) != 2 || res.ContextFiles[0].Path != "pkg/helper.go" || res.ContextFiles[1].Path != "pkg/types.go" {
			t.Fatalf("unexpected Go sibling context files: %+v", res.ContextFiles)
		}
	})

	t.Run("ts python and rust relative imports resolve within budget", func(t *testing.T) {
		files := map[string]string{
			"web/src/app.ts": strings.Join([]string{
				`import { fmt } from "./utils";`,
				`import { verify } from "../shared/auth.js";`,
				`import React from "react";`,
				`import { bad } from "../../../../etc/passwd";`,
				`export const x = fmt(verify());`,
			}, "\n"),
			"web/src/utils.ts":    "export const fmt = (v: boolean) => String(v);\n",
			"web/shared/auth.ts":  "export const verify = () => true;\n",
			"py/api/handler.py":   "from . import validator\nfrom ..core.policy import check\n",
			"py/api/validator.py": "def ok(): return True\n",
			"py/core/policy.py":   "def check(): return True\n",
			"rs/src/lib.rs":       "pub mod engine;\n",
			"rs/src/engine.rs":    "pub fn run() {}\n",
		}
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			const prefix = "/repos/octo/repo/contents/"
			if strings.HasPrefix(r.URL.Path, prefix) {
				p := strings.TrimPrefix(r.URL.Path, prefix)
				if content, ok := files[p]; ok {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(encodeGitHubContentsFile(t, p, content))
					return
				}
			}
			http.NotFound(w, r)
		}))
		defer api.Close()

		fetcher := newGitHubContextFetcher(api.URL, defaultGitHubContextConfig())
		res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, []string{
			"web/src/app.ts",
			"py/api/handler.py",
			"rs/src/lib.rs",
		})
		if len(res.FullFiles) != 3 {
			t.Fatalf("expected 3 full files, got %d", len(res.FullFiles))
		}
		gotCtx := make(map[string]bool)
		for _, item := range res.ContextFiles {
			gotCtx[item.Path] = true
		}
		for _, want := range []string{
			"web/src/utils.ts",
			"web/shared/auth.ts",
			"py/api/validator.py",
			"py/core/policy.py",
			"rs/src/engine.rs",
		} {
			if !gotCtx[want] {
				t.Fatalf("expected related file %q in context files, got %+v", want, gotCtx)
			}
		}
	})

	t.Run("enforces max_files max_total_bytes and deduplication", func(t *testing.T) {
		files := map[string]string{
			"src/a.ts": `import { b } from "./b";` + "\n" + strings.Repeat("a", 120),
			"src/b.ts": `import { c } from "./c";` + "\n" + strings.Repeat("b", 120),
			"src/c.ts": strings.Repeat("c", 120),
		}
		var hits atomic.Int32
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			const prefix = "/repos/octo/repo/contents/"
			p := strings.TrimPrefix(r.URL.Path, prefix)
			if content, ok := files[p]; ok {
				_, _ = w.Write(encodeGitHubContentsFile(t, p, content))
				return
			}
			http.NotFound(w, r)
		}))
		defer api.Close()

		cfg := defaultGitHubContextConfig()
		cfg.MaxFiles = 2
		cfg.MaxTotalBytes = 320
		fetcher := newGitHubContextFetcher(api.URL, cfg)
		// Pass src/a.ts twice to confirm deduplication.
		res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, []string{"src/a.ts", "src/a.ts"})
		total := len(res.FullFiles) + len(res.ContextFiles)
		if total != 2 {
			t.Fatalf("expected exactly 2 files under MaxFiles=2, got full=%d ctx=%d", len(res.FullFiles), len(res.ContextFiles))
		}
		bytesUsed := 0
		for _, item := range res.CombinedContextFiles() {
			bytesUsed += len(item.Content)
		}
		if bytesUsed > cfg.MaxTotalBytes {
			t.Fatalf("exceeded MaxTotalBytes: %d > %d", bytesUsed, cfg.MaxTotalBytes)
		}
		if hits.Load() != 2 {
			t.Fatalf("expected 2 API calls (deduplicated), got %d", hits.Load())
		}
	})
}

func TestGitHubContextSkipsBinaryLockfileVendorTraversalSymlinkOversized(t *testing.T) {
	headSHA := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var requested []string

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/repos/octo/repo/contents/"
		p := strings.TrimPrefix(r.URL.Path, prefix)
		requested = append(requested, p)
		w.Header().Set("Content-Type", "application/json")
		switch p {
		case "src/symlink.ts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":     "symlink",
				"encoding": "base64",
				"size":     10,
				"path":     p,
				"content":  base64.StdEncoding.EncodeToString([]byte("target.ts")),
			})
		case "src/oversized.ts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":     "file",
				"encoding": "base64",
				"size":     200,
				"path":     p,
				"content":  base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 200))),
			})
		case "src/nul_binary.ts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":     "file",
				"encoding": "base64",
				"size":     8,
				"path":     p,
				"content":  base64.StdEncoding.EncodeToString([]byte("abc\x00defg")),
			})
		case "src/valid.ts":
			_, _ = w.Write(encodeGitHubContentsFile(t, p, "export const ok = 1;\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	cfg := defaultGitHubContextConfig()
	cfg.MaxFileBytes = 100
	fetcher := newGitHubContextFetcher(api.URL, cfg)

	candidates := []string{
		"assets/logo.png",
		"package-lock.json",
		"go.sum",
		"Cargo.lock",
		"vendor/dep/file.go",
		"node_modules/pkg/index.js",
		".env.production",
		"certs/server.pem",
		"../etc/passwd",
		"src/../../secret.ts",
		"/etc/passwd",
		"src/bad\npath.ts",
		`src\win.ts`,
		"src/symlink.ts",
		"src/oversized.ts",
		"src/nul_binary.ts",
		"src/valid.ts",
	}
	res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, candidates)
	if len(res.FullFiles) != 1 || res.FullFiles[0].Path != "src/valid.ts" {
		t.Fatalf("expected only src/valid.ts fetched, got %+v", res.FullFiles)
	}
	for _, p := range requested {
		if strings.Contains(p, "png") || strings.Contains(p, "lock") || strings.Contains(p, "vendor") ||
			strings.Contains(p, "node_modules") || strings.Contains(p, ".env") || strings.Contains(p, "passwd") {
			t.Fatalf("filtered path %q should never have been requested", p)
		}
	}
}

func TestGitHubContextRedirectBlockedNeverLeaksToken(t *testing.T) {
	headSHA := "cccccccccccccccccccccccccccccccccccccccc"
	var evilHits atomic.Int32
	evilServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer evilServer.Close()

	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilServer.URL+"/steal", http.StatusFound)
	}))
	defer ghAPI.Close()

	fetcher := newGitHubContextFetcher(ghAPI.URL, defaultGitHubContextConfig())
	res := fetcher.FetchForModifiedPaths(context.Background(), "ghs_super_secret_token", "octo", "repo", headSHA, []string{"src/a.ts", "src/b.ts"})
	if evilHits.Load() != 0 {
		t.Fatalf("redirect target received %d requests; token could leak", evilHits.Load())
	}
	if len(res.FullFiles) != 0 || len(res.ContextFiles) != 0 {
		t.Fatalf("expected empty fail-open context on redirect, got %+v", res)
	}
}

func TestGitHubContextFailOpenOnHTTPErrorsRateLimitAndTimeout(t *testing.T) {
	headSHA := "dddddddddddddddddddddddddddddddddddddddd"

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n == 1 {
					_, _ = w.Write(encodeGitHubContentsFile(t, "src/first.ts", "export const a = 1;\n"))
					return
				}
				if status == http.StatusForbidden {
					w.Header().Set("X-RateLimit-Remaining", "0")
				}
				http.Error(w, "denied", status)
			}))
			defer api.Close()

			fetcher := newGitHubContextFetcher(api.URL, defaultGitHubContextConfig())
			res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, []string{
				"src/first.ts", "src/second.ts", "src/third.ts",
			})
			if len(res.FullFiles) != 1 || res.FullFiles[0].Path != "src/first.ts" {
				t.Fatalf("expected partial context with first.ts, got %+v", res.FullFiles)
			}
			if calls.Load() != 2 {
				t.Fatalf("expected abort after %d without requesting third file, got %d calls", status, calls.Load())
			}
		})
	}

	t.Run("500 skips one file and continues", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "broken.ts") {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(encodeGitHubContentsFile(t, "src/ok.ts", "export const ok = true;\n"))
		}))
		defer api.Close()

		fetcher := newGitHubContextFetcher(api.URL, defaultGitHubContextConfig())
		res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, []string{"src/broken.ts", "src/ok.ts"})
		if len(res.FullFiles) != 1 || res.FullFiles[0].Path != "src/ok.ts" {
			t.Fatalf("expected src/ok.ts despite 500 on broken.ts, got %+v", res.FullFiles)
		}
	})

	t.Run("timeout returns partial context cleanly", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "fast.ts") {
				_, _ = w.Write(encodeGitHubContentsFile(t, "src/fast.ts", "export const fast = true;\n"))
				return
			}
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
		}))
		defer api.Close()

		cfg := defaultGitHubContextConfig()
		cfg.Timeout = 120 * time.Millisecond
		fetcher := newGitHubContextFetcher(api.URL, cfg)

		start := time.Now()
		res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, []string{"src/fast.ts", "src/slow.ts"})
		elapsed := time.Since(start)
		if elapsed > time.Second {
			t.Fatalf("context fetch did not respect bounded timeout: elapsed=%s", elapsed)
		}
		if len(res.FullFiles) != 1 || res.FullFiles[0].Path != "src/fast.ts" {
			t.Fatalf("expected partial context with fast.ts on timeout, got %+v", res.FullFiles)
		}
	})

	t.Run("invalid head SHA makes zero requests", func(t *testing.T) {
		var calls atomic.Int32
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.NotFound(w, r)
		}))
		defer api.Close()

		fetcher := newGitHubContextFetcher(api.URL, defaultGitHubContextConfig())
		res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", "not-a-40-char-sha", []string{"src/a.ts"})
		if calls.Load() != 0 || len(res.FullFiles) != 0 {
			t.Fatalf("expected zero calls on invalid SHA, got calls=%d files=%d", calls.Load(), len(res.FullFiles))
		}
	})
}

func TestGitHubContextDisabledByEnvFlag(t *testing.T) {
	headSHA := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	for _, flagVal := range []string{"false", "0", "FALSE", "no", "off"} {
		t.Run("disabled="+flagVal, func(t *testing.T) {
			t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED", flagVal)
			cfg := githubContextConfigFromEnv()
			if cfg.Enabled {
				t.Fatalf("expected Enabled=false for %q", flagVal)
			}

			var calls atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				http.NotFound(w, r)
			}))
			defer api.Close()

			fetcher := newGitHubContextFetcher(api.URL, cfg)
			res := fetcher.FetchForModifiedPaths(context.Background(), "tok", "octo", "repo", headSHA, []string{"src/a.ts"})
			if calls.Load() != 0 || len(res.FullFiles) != 0 || len(res.ContextFiles) != 0 {
				t.Fatalf("expected zero calls when disabled, got calls=%d res=%+v", calls.Load(), res)
			}
		})
	}

	t.Run("defaults and env overrides", func(t *testing.T) {
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED", "")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILES", "")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILE_BYTES", "")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_TOTAL_BYTES", "")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_TIMEOUT", "")
		cfg := githubContextConfigFromEnv()
		if !cfg.Enabled || cfg.MaxFiles != 12 || cfg.MaxFileBytes != 65536 || cfg.MaxTotalBytes != 393280 || cfg.Timeout != 8*time.Second {
			t.Fatalf("unexpected default config: %+v", cfg)
		}

		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILES", "999")
		t.Setenv("VERIFORGE_GITHUB_WEBHOOK_CONTEXT_TIMEOUT", "5s")
		cfg = githubContextConfigFromEnv()
		if cfg.MaxFiles != maxGitHubContextMaxFiles || cfg.Timeout != 5*time.Second {
			t.Fatalf("unexpected clamped config: %+v", cfg)
		}
	})
}
