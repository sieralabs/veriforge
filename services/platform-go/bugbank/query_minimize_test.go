package bugbank

import (
	"strings"
	"testing"
)

func TestRedactSecretsForExternalQueryPlainLiteralAndTraps(t *testing.T) {
	highEntropy := "aB3dF6hJ9kL2mN5pQ8rS1tV4wX7yZ0"
	fakeGitHub := "gh" + "p_" + strings.Repeat("C", 36)
	input := strings.Join([]string{
		`+cfg = "` + highEntropy + `"`,
		`+connect("` + fakeGitHub + `")`,
		`+password = os.environ["DB_PASSWORD"]`,
		`+api_key = "your-api-key-here"`,
		`+label = "Dashboard2026"`,
	}, "\n")
	redacted := RedactSecretsForExternalQuery(input)
	if strings.Contains(redacted, highEntropy) || strings.Contains(redacted, fakeGitHub) {
		t.Fatalf("external query redaction leaked plain literal:\n%s", redacted)
	}
	for _, want := range []string{`os.environ["DB_PASSWORD"]`, "your-api-key-here", "Dashboard2026", "[REDACTED]"} {
		if !strings.Contains(redacted, want) {
			t.Errorf("external query redaction missing %q in:\n%s", want, redacted)
		}
	}

	minimized := MinimizeDiffForEmbedding([]QueryItem{
		{Path: "app.go", Content: "@@ -1,3 +1,3 @@\n" + input + "\n", Kind: ContentKindDiff},
	})
	if strings.Contains(minimized, highEntropy) || strings.Contains(minimized, fakeGitHub) {
		t.Fatalf("minimized embedding query leaked plain literal:\n%s", minimized)
	}
}
