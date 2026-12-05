package review

import (
	"reflect"
	"testing"
)

func TestParseDiff(t *testing.T) {
	raw := "diff --git a/src/a.go b/src/a.go\n@@ -1,0 +2,2 @@\n+a\n+b\ndiff --git a/src/b.go b/src/b.go\n@@ -10,3 +9,0 @@\n-x\n-y\n-z"
	files := ParseDiff(raw, "/repo")
	if len(files) != 2 {
		t.Fatalf("got %d files, want 2", len(files))
	}
	if !reflect.DeepEqual(files[0].ChangedLines, []LineRange{{Start: 2, End: 3}}) {
		t.Fatalf("unexpected additions: %#v", files[0].ChangedLines)
	}
	if !reflect.DeepEqual(files[1].ChangedLines, []LineRange{{Start: 9, End: 9, IsPureDeletion: true}}) {
		t.Fatalf("unexpected deletion: %#v", files[1].ChangedLines)
	}
	if files[0].Diff == "" || contains(files[0].Diff, "src/b.go") {
		t.Fatal("diff sections are not isolated")
	}
}

func TestBuildDiffArgsRejectsInjection(t *testing.T) {
	_, err := BuildDiffArgs(Config{Workspace: "/repo", BaseSHA: "$(touch x)", HeadSHA: "HEAD"})
	if err == nil {
		t.Fatal("expected invalid revision error")
	}
}

func TestResolveConfigPayloadWinsAndParsesMCP(t *testing.T) {
	cfg := ResolveConfig(&Payload{Model: "custom/model", ReviewLanguage: "Indonesian", MCPServers: map[string]MCPServer{"payload": {URL: "https://payload"}}}, map[string]string{"VERIFORGE_MODEL": "env/model", "VERIFORGE_MCP_SERVERS": `{"env":{"url":"https://env"}}`})
	if cfg.Model != "custom/model" || cfg.ReviewLanguage != "Indonesian" {
		t.Fatalf("payload did not win: %#v", cfg)
	}
	if _, ok := cfg.MCPServers["payload"]; !ok {
		t.Fatal("payload MCP server missing")
	}
	if _, ok := cfg.MCPServers["env"]; ok {
		t.Fatal("environment MCP server should not override payload")
	}
}

func TestDedupeFindingsKeepsValidatedHighestSeverity(t *testing.T) {
	findings := DedupeFindings([]Finding{
		{Severity: 7, File: "a.go", Line: 4, Message: "SQL Injection", Suggestion: "parameterize", Validated: false},
		{Severity: 9, File: "a.go", Line: 4, Message: " sql   injection ", Suggestion: "parameterize", Validated: true},
		{Severity: 0, File: "bad", Line: 1, Message: "invalid", Suggestion: "no"},
	})
	if len(findings) != 1 || findings[0].Severity != 9 || !findings[0].Validated {
		t.Fatalf("unexpected dedupe: %#v", findings)
	}
}

func contains(value, needle string) bool {
	for i := 0; i+len(needle) <= len(value); i++ {
		if value[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
