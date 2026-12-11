package review

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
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
	if files[0].Diff == "" || strings.Contains(files[0].Diff, "src/b.go") {
		t.Fatal("diff sections are not isolated")
	}
}

func TestParseDiffSupportsQuotedAndPrefixlessHeaders(t *testing.T) {
	raw := "diff --git \"a/café b.go\" \"b/café b.go\"\n@@ -1 +1 @@\n-old\n+new\n"
	files := ParseDiff(raw, "/repo")
	if len(files) != 1 || files[0].FileName != filepath.Join("/repo", "café b.go") {
		t.Fatalf("quoted path was not decoded: %#v", files)
	}

	unquoted := "diff --git a/team main.go b/team main.go\n@@ -1 +1 @@\n-old\n+new\n"
	files = ParseDiff(unquoted, "/repo")
	if len(files) != 1 || files[0].FileName != filepath.Join("/repo", "team main.go") {
		t.Fatalf("unquoted path was not retained: %#v", files)
	}

	ambiguous := "diff --git a/foo b/bar.go b/foo b/bar.go\n@@ -1 +1 @@\n-old\n+new\n"
	if files = ParseDiff(ambiguous, "/repo"); len(files) != 0 {
		t.Fatalf("ambiguous path should fail closed: %#v", files)
	}

	prefixless := "diff --git src/a.go src/a.go\n@@ -1 +1 @@\n-old\n+new\n"
	files = ParseDiff(prefixless, "/repo")
	if len(files) != 1 || files[0].FileName != filepath.Join("/repo", "src/a.go") {
		t.Fatalf("prefixless path was not parsed: %#v", files)
	}
}

func TestBuildDiffArgsRejectsInjection(t *testing.T) {
	args, err := BuildDiffArgs(Config{Workspace: "/repo", BaseSHA: "base", HeadSHA: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(args, []string{"-C", "/repo", "diff", "--no-color", "--no-textconv", "--no-ext-diff", "--submodule=short", "--src-prefix=a/", "--dst-prefix=b/", "--diff-filter=AMRT", "-U0", "-O/dev/null", "base...HEAD"}) {
		t.Fatalf("unexpected args: %#v", args)
	}
	_, err = BuildDiffArgs(Config{Workspace: "/repo", BaseSHA: "$(touch x)", HeadSHA: "HEAD"})
	if err == nil {
		t.Fatal("expected invalid revision error")
	}
	_, err = BuildDiffArgs(Config{Workspace: "/repo", BaseSHA: "base"})
	if err == nil {
		t.Fatal("expected partial revision range error")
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

func TestDedupeFindingsUsesStableRepresentativePriority(t *testing.T) {
	higherSeverity := Finding{Severity: 10, File: "a.go", Line: 4, Message: "issue", Suggestion: "high", Validated: false}
	lowerSeverity := Finding{Severity: 9, File: "a.go", Line: 4, Message: " issue ", Suggestion: "low", Validated: true}
	for _, input := range [][]Finding{{higherSeverity, lowerSeverity}, {lowerSeverity, higherSeverity}} {
		got := DedupeFindings(input)
		if len(got) != 1 || got[0] != higherSeverity {
			t.Fatalf("unexpected representative for %#v: %#v", input, got)
		}
	}
}

func TestDedupeFindingsSortsDifferentMessages(t *testing.T) {
	got := DedupeFindings([]Finding{
		{Severity: 5, File: "a.go", Line: 4, Message: "z message", Suggestion: "fix"},
		{Severity: 5, File: "a.go", Line: 4, Message: "a message", Suggestion: "fix"},
	})
	if len(got) != 2 || normalize(got[0].Message) != "a message" || normalize(got[1].Message) != "z message" {
		t.Fatalf("unexpected message order: %#v", got)
	}
}

func TestDedupeFindingsUsesOriginalMessageAsFinalTieBreaker(t *testing.T) {
	first := Finding{Severity: 5, File: "a.go", Line: 4, Message: "issue", Suggestion: "fix", Validated: true}
	second := Finding{Severity: 5, File: "a.go", Line: 4, Message: " ISSUE ", Suggestion: "fix", Validated: true}
	for _, input := range [][]Finding{{first, second}, {second, first}} {
		got := DedupeFindings(input)
		if len(got) != 1 || got[0] != second {
			t.Fatalf("unexpected message tie-break for %#v: %#v", input, got)
		}
	}
}

func TestGetChangedFilesUsesRepositoryRootForNestedWorkspace(t *testing.T) {
	repo := t.TempDir()
	mustWrite := func(name, content string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustRunGit(t, repo, "init")
	mustRunGit(t, repo, "config", "user.email", "test@example.com")
	mustRunGit(t, repo, "config", "user.name", "Test")
	mustWrite("outside café b.go", "before\n")
	if err := os.Mkdir(filepath.Join(repo, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(filepath.Join("nested", "inside.go"), "before\n")
	mustRunGit(t, repo, "add", ".")
	mustRunGit(t, repo, "commit", "-m", "initial")
	mustWrite("outside café b.go", "after\n")
	mustWrite(filepath.Join("nested", "inside.go"), "after\n")
	mustRunGit(t, repo, "add", ".")

	files, _, err := GetChangedFiles(Config{Workspace: filepath.Join(repo, "nested")})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{files[0].FileName, files[1].FileName}
	want := []string{filepath.Join(repo, "nested", "inside.go"), filepath.Join(repo, "outside café b.go")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("nested workspace paths: got %#v, want %#v", got, want)
	}
}

func TestGetChangedFilesPreservesRepositoryRootWhitespace(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo ")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repo, "init")
	mustRunGit(t, repo, "config", "user.email", "test@example.com")
	mustRunGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "changed.go"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repo, "add", "changed.go")

	files, _, err := GetChangedFiles(Config{Workspace: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].FileName != filepath.Join(repo, "changed.go") {
		t.Fatalf("repository root whitespace was not preserved: %#v", files)
	}
}

func TestGetChangedFilesMergesFileTypeChangeSections(t *testing.T) {
	repo := t.TempDir()
	mustRunGit(t, repo, "init")
	mustRunGit(t, repo, "config", "user.email", "test@example.com")
	mustRunGit(t, repo, "config", "user.name", "Test")
	mustRunGit(t, repo, "config", "core.quotePath", "false")
	item := filepath.Join(repo, "src", "a b", "c.go")
	if err := os.MkdirAll(filepath.Dir(item), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(item, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "z.go"), []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repo, "add", ".")
	mustRunGit(t, repo, "commit", "-m", "initial")
	if err := os.Remove(item); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", item); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "z.go"), []byte("after\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repo, "add", "-A")

	files, _, err := GetChangedFiles(Config{Workspace: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].FileName != item || files[1].FileName != filepath.Join(repo, "z.go") {
		t.Fatalf("file-type change was not merged: %#v", files)
	}
	if strings.Count(files[0].Diff, "diff --git ") != 2 {
		t.Fatalf("expected both file-type diff sections, got %q", files[0].Diff)
	}
}

func TestGetChangedFilesUsesAuthoritativeNamesForAmbiguousHeaders(t *testing.T) {
	repo := t.TempDir()
	mustWrite := func(name, content string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustRunGit(t, repo, "init")
	mustRunGit(t, repo, "config", "user.email", "test@example.com")
	mustRunGit(t, repo, "config", "user.name", "Test")
	mustRunGit(t, repo, "config", "core.quotePath", "false")
	mustWrite(filepath.Join("foo b", "bar.go"), "before\n")
	mustRunGit(t, repo, "add", ".")
	mustRunGit(t, repo, "commit", "-m", "initial")
	mustWrite(filepath.Join("foo b", "bar.go"), "after\n")
	mustRunGit(t, repo, "add", ".")

	files, _, err := GetChangedFiles(Config{Workspace: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].FileName != filepath.Join(repo, "foo b", "bar.go") {
		t.Fatalf("authoritative path was not retained: %#v", files)
	}
}

func TestGetChangedFilesUsesEmptyTreeForUnbornHead(t *testing.T) {
	repo := t.TempDir()
	mustRunGit(t, repo, "init", "--object-format=sha256")
	mustRunGit(t, repo, "config", "user.email", "test@example.com")
	mustRunGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "d.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repo, "add", "d.txt")

	files, _, err := GetChangedFiles(Config{Workspace: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].FileName != filepath.Join(repo, "d.txt") {
		t.Fatalf("unborn staged addition was not reported: %#v", files)
	}
}

func TestGetChangedFilesSkipsUnmergedEntriesButKeepsStageZero(t *testing.T) {
	repo := t.TempDir()
	mustRunGit(t, repo, "init")
	mustRunGit(t, repo, "config", "user.email", "test@example.com")
	mustRunGit(t, repo, "config", "user.name", "Test")
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("conflict.txt", "base\n")
	write("d.txt", "base\n")
	mustRunGit(t, repo, "add", ".")
	mustRunGit(t, repo, "commit", "-m", "initial")
	mustRunGit(t, repo, "checkout", "-b", "mainline")
	mustRunGit(t, repo, "checkout", "-b", "feature")
	write("conflict.txt", "feature\n")
	mustRunGit(t, repo, "commit", "-am", "feature change")
	mustRunGit(t, repo, "checkout", "mainline")
	write("conflict.txt", "mainline\n")
	mustRunGit(t, repo, "commit", "-am", "mainline change")
	merge := exec.Command("git", "-C", repo, "merge", "feature")
	if err := merge.Run(); err == nil {
		t.Fatal("expected merge conflict")
	}
	intentPath := "intent café.txt"
	write(intentPath, "intent\n")
	mustRunGit(t, repo, "add", "-N", intentPath)
	write("d.txt", "staged\n")
	mustRunGit(t, repo, "add", "d.txt")
	write("empty.txt", "")
	mustRunGit(t, repo, "add", "empty.txt")

	indexPath, err := snapshotIndex(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(indexPath)
	command := exec.Command("git", "-C", repo, "ls-files", "--unmerged")
	command.Env = append(os.Environ(), "GIT_INDEX_FILE="+indexPath)
	if output, err := command.Output(); err != nil || !strings.Contains(string(output), "conflict.txt") {
		t.Fatalf("temporary index did not retain unmerged entry: %q, %v", output, err)
	}

	files, _, err := GetChangedFiles(Config{Workspace: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].FileName != filepath.Join(repo, "d.txt") || files[1].FileName != filepath.Join(repo, "empty.txt") {
		t.Fatalf("unexpected files with unmerged index: %#v", files)
	}
}

func mustRunGit(t *testing.T, repo string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", repo}, args...)...)
	// The fixture repository must not inherit the developer's global git
	// configuration: a commit.gpgsign setting turns every fixture commit into
	// a signing-key error, and the identity has to be supplied here so the
	// fixtures do not depend on a machine-level user.name/user.email.
	command.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=veriforge test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=veriforge test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}
