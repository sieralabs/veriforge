package main

import "github.com/sieralabs/veriforge/services/platform-go/internal/secretredact"

// redactSecretsInText masks sensitive-name assignments, bearer values,
// known token formats, PEM private keys, URL passwords, and
// secret-shaped plain string literals. Placeholder and
// environment-lookup traps are preserved. It is the Go mirror of
// services/ai-python/secret_redaction.py and guards every text path
// that leaves the platform: logs, published finding evidence, and
// GitHub comments.
func redactSecretsInText(text string) string {
	return secretredact.Redact(text)
}

// maskKnownAndLiteralSecrets masks known formats and secret-shaped
// literals only, leaving sensitive-name assignments to the existing
// multiline credential masking and the Python redactor.
func maskKnownAndLiteralSecrets(text string) string {
	return secretredact.MaskKnownAndLiteralSecrets(text)
}

// envReferenceSpan returns the end offset of an environment lookup at
// the start of text, or -1.
func envReferenceSpan(text string) int {
	return secretredact.EnvReferenceSpan(text)
}

// containsSensitiveKeyword gates the multiline assignment scan: large
// contents with no credential vocabulary cannot contain a sensitive
// assignment, and the prefix regex is expensive over them.
func containsSensitiveKeyword(text string) bool {
	return secretredact.ContainsSensitiveKeyword(text)
}

// redactKnownSecretsInText masks only known credential formats; file
// paths keep their names while a token embedded in a path is masked.
func redactKnownSecretsInText(text string) string {
	return secretredact.RedactKnownSecrets(text)
}
