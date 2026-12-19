package secretredact

import (
	"strings"
	"testing"
)

// Synthetic credential-shaped fixtures, assembled from parts so no
// real-looking secret is committed.
var (
	fakeOpenAI  = "sk-" + "proj-" + strings.Repeat("A", 32)
	fakeGitHub  = "gh" + "p_" + strings.Repeat("C", 36)
	fakeAWS     = "AK" + "IA" + "1234567890ABCDEF"
	fakeStripe  = "sk" + "_live_" + strings.Repeat("H", 24)
	fakeJWT     = "eyJ" + "hbGciOiJIUzI1NiJ9" + "." + "eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0" + "." + "signaturePart1234567890"
	highEntropy = "aB3dF6hJ9kL2mN5pQ8rS1tV4wX7yZ0"
)

func TestKnownTokensMaskedAnywhere(t *testing.T) {
	for _, fake := range []string{fakeOpenAI, fakeGitHub, fakeAWS, fakeStripe, fakeJWT} {
		for _, template := range []string{
			`const x = "%s";`, `connect("%s")`, "note: %s end", `x = ["%s"]`,
		} {
			input := strings.Replace(template, "%s", fake, 1)
			redacted := Redact(input)
			if strings.Contains(redacted, fake) {
				t.Errorf("Redact(%q) leaked known token: %q", input, redacted)
			}
			if !strings.Contains(redacted, Marker) {
				t.Errorf("Redact(%q) = %q; want marker", input, redacted)
			}
		}
	}
}

func TestPlainLiteralMaskedAndOrdinaryPreserved(t *testing.T) {
	masked := []string{
		`const x = "s3cr3tvalue";`,
		`cfg = "` + highEntropy + `"`,
		`data = ["` + highEntropy + `"]`,
		`login("FakePass123")`,
		`const x = "x9K2mQ7pL4wR8";`,
		"note = " + highEntropy + " end",
		`url = "postgres://appuser:FakePass123@db.internal:5432/app"`,
	}
	for _, input := range masked {
		redacted := Redact(input)
		if redacted == input || !strings.Contains(redacted, Marker) {
			t.Errorf("Redact(%q) = %q; want masked", input, redacted)
		}
		if strings.Contains(redacted, highEntropy) || strings.Contains(redacted, "FakePass123") {
			t.Errorf("Redact(%q) leaked literal: %q", input, redacted)
		}
	}

	preserved := []string{
		`label = "Dashboard2026"`,
		`region = "us-east-1"`,
		`cls = "btn-primary-500"`,
		`sha = "0123456789abcdef0123456789abcdef01234567"`,
		`id = "550e8400-e29b-41d4-a716-446655440000"`,
		`path = "src/components/DashboardOverview.tsx"`,
		`message = "hello world from the dashboard"`,
		`kind = "secret-leak"`,
		`version = "1.2.3"`,
	}
	for _, input := range preserved {
		if redacted := Redact(input); redacted != input {
			t.Errorf("Redact(%q) = %q; want preserved", input, redacted)
		}
	}
}

func TestTrapPreservation(t *testing.T) {
	preserved := []string{
		`password = os.environ["DB_PASSWORD"]`,
		`api_key = os.getenv("API_KEY")`,
		`token = process.env.API_TOKEN`,
		`api_key = "your-api-key-here"`,
		`password = "changeme"`,
		`token = "<insert-token>"`,
		`password = settings.db_password`,
		`password = ""`,
	}
	for _, input := range preserved {
		if redacted := Redact(input); redacted != input {
			t.Errorf("Redact(%q) = %q; want trap preserved", input, redacted)
		}
		if LineHasSecret(input) {
			t.Errorf("LineHasSecret(%q) = true; want trap line not redactable", input)
		}
	}

	redacted := Redact(`api_key = os.getenv("API_KEY", "dev-secret-12345")`)
	if !strings.Contains(redacted, `os.getenv("API_KEY"`) || strings.Contains(redacted, "dev-secret-12345") {
		t.Errorf("env fallback not handled: %q", redacted)
	}
	if got := Redact("password = secret"); got != "password = "+Marker {
		t.Errorf("weak literal under sensitive name: got %q", got)
	}
}

func TestPEMBlockLinePreservation(t *testing.T) {
	input := "-----BEGIN PRIVATE KEY-----\nMIIBfakebodyline\n-----END PRIVATE KEY-----\nprint('after')\n"
	redacted := Redact(input)
	if strings.Contains(redacted, "MIIBfakebodyline") {
		t.Fatalf("PEM body leaked: %q", redacted)
	}
	if strings.Count(redacted, "\n") != strings.Count(input, "\n") {
		t.Fatalf("line count changed: %q", redacted)
	}
}

func TestReviewRegressions(t *testing.T) {
	if got := Redact(`clientSecret = "correct horse battery"`); strings.Contains(got, "correct horse") {
		t.Errorf("camelCase sensitive key leaked: %q", got)
	}
	if got := Redact(`cfg = os.Getenv("API_KEY", "correct horse battery")`); strings.Contains(got, "correct horse") {
		t.Errorf("env fallback passphrase leaked: %q", got)
	}
	if got := Redact("x = " + highEntropy); strings.Contains(got, highEntropy) {
		t.Errorf("unquoted token after equals leaked: %q", got)
	}
	unmatched := "note: don't stop\ncfg = \"" + highEntropy + "\"\n"
	if got := Redact(unmatched); strings.Contains(got, highEntropy) {
		t.Errorf("literal after unmatched quote leaked: %q", got)
	}
	crlf := "-----BEGIN PRIVATE KEY-----\r\nMIIBfakebodyline\r\n-----END PRIVATE KEY-----\r\n"
	if got := Redact(crlf); strings.Count(got, "\n") != 3 {
		t.Errorf("CRLF line breaks miscounted: %q", got)
	}
}

func TestCodeRabbitRegressions(t *testing.T) {
	cases := []struct{ in, leaked string }{
		{`password = "test-RealSecret123"`, "RealSecret123"},
		{`cfg = os.Getenv("VALUE")`, ""},
		{`cfg = os.getenv("VALUE") or "correct horse battery"`, "correct horse"},
		{`x = r"s3cr3tvalue"`, "s3cr3tvalue"},
		{`encryption_key = "correct horse battery"`, "correct horse"},
	}
	for _, tc := range cases {
		if tc.leaked != "" && strings.Contains(Redact(tc.in), tc.leaked) {
			t.Errorf("leaked %q in %q", tc.leaked, Redact(tc.in))
		}
	}
	if got := Redact(`const path = "task-processing-background-worker"`); !strings.Contains(got, "task-processing-background-worker") {
		t.Errorf("ordinary kebab path masked: %q", got)
	}
	if got := Redact(`cfg = os.environ.get("DATABASE_PASSWORD_2026")`); !strings.Contains(got, "DATABASE_PASSWORD_2026") {
		t.Errorf("env name masked: %q", got)
	}
	if got := Redact(`Authorization = process.env.API_TOKEN`); !strings.Contains(got, "process.env.API_TOKEN") {
		t.Errorf("authorization env lookup masked: %q", got)
	}
}
