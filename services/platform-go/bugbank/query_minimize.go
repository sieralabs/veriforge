package bugbank

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// MaxMinimizedQueryRunes bounds the privacy-minimized diff excerpt sent to
	// external embedding/recall endpoints (~1,500 tokens max).
	MaxMinimizedQueryRunes = 6000
	maxLinesPerItemQuery   = 80
)

var (
	minimizePEMPattern       = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----.*?-----END [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----`)
	minimizePEMOpenPattern   = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----.*$`)
	minimizeAssignSecretRE   = regexp.MustCompile(`(?i)(["']?\b(?:auth[_-]?token|authorization|secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key|[a-z0-9_]+(?:_token|_secret|_password|_passwd|_key))\b["']?\s*(?::=|[:=])\s*)(?:"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|["'][^\n]*|\S+)`)
	minimizeBearerRE         = regexp.MustCompile(`(?i)\b(bearer\s+)\S+`)
	minimizeKnownTokenPrefix = regexp.MustCompile(`\b(?:ghp|gho|ghs|ghu|ghr)_[A-Za-z0-9_]{12,}\b|\bgithub_pat_[A-Za-z0-9_]{12,}\b|\bsk(?:_(?:live|test)[_-]|-)[A-Za-z0-9_-]{12,}\b|\bAKIA[0-9A-Z]{16}\b|\bxox[baprs]-[A-Za-z0-9-]{10,}\b|\bvf_live_[A-Za-z0-9_-]{12,}\b`)
	minimizeSignatureLineRE  = regexp.MustCompile(`^\s*(?:pub\s+)?(?:async\s+)?(?:func|fn|def|class|interface|type|export\s+(?:default\s+)?(?:async\s+)?(?:function|class|interface|type))\b`)
)

// RedactSecretsForExternalQuery strips private keys, credential assignments,
// bearer headers, and known token prefixes before any query text leaves the
// droplet.
func RedactSecretsForExternalQuery(text string) string {
	if text == "" {
		return ""
	}
	s := minimizePEMPattern.ReplaceAllString(text, "[REDACTED_KEY]")
	s = minimizePEMOpenPattern.ReplaceAllString(s, "[REDACTED_KEY]")
	// Redact bearer credentials before generic key/value assignments so
	// unquoted "Authorization: Bearer <token>" masks the full credential.
	s = minimizeBearerRE.ReplaceAllString(s, "${1}[REDACTED]")
	s = minimizeAssignSecretRE.ReplaceAllString(s, "${1}[REDACTED]")
	s = minimizeKnownTokenPrefix.ReplaceAllString(s, "[REDACTED_TOKEN]")
	return s
}

// MinimizeDiffForEmbedding builds a compact, secret-scanned query string from
// review items, keeping only file paths, diff hunk headers, changed lines
// (+/-), and nearby function/type signatures so full customer source files are
// never sent to external embedding endpoints.
func MinimizeDiffForEmbedding(items []QueryItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	writtenRunes := 0

	appendLine := func(line string) bool {
		if line == "" {
			return true
		}
		need := utf8.RuneCountInString(line) + 1
		if writtenRunes+need > MaxMinimizedQueryRunes {
			rem := MaxMinimizedQueryRunes - writtenRunes
			if rem > 16 {
				runes := []rune(line)
				if len(runes) > rem-1 {
					runes = runes[:rem-1]
				}
				b.WriteString(string(runes))
				b.WriteByte('\n')
				writtenRunes = MaxMinimizedQueryRunes
			}
			return false
		}
		b.WriteString(line)
		b.WriteByte('\n')
		writtenRunes += need
		return true
	}

	for _, item := range items {
		if writtenRunes >= MaxMinimizedQueryRunes {
			break
		}
		cleanPath := stripChunkAlias(item.Path)
		lang, _ := LanguageFromPath(cleanPath)
		header := "file: " + cleanPath
		if lang != "" {
			header += " (" + lang + ")"
		}

		safeContent := RedactSecretsForExternalQuery(item.Content)
		lines := strings.Split(strings.ReplaceAll(safeContent, "\r\n", "\n"), "\n")
		isDiff := item.Kind == ContentKindDiff || (item.Kind == ContentKindAuto && looksLikeUnifiedDiff(lines))

		var extracted []string
		if isDiff {
			for _, raw := range lines {
				if len(extracted) >= maxLinesPerItemQuery {
					break
				}
				if strings.HasPrefix(raw, "+++") || strings.HasPrefix(raw, "---") ||
					strings.HasPrefix(raw, "diff --git ") || strings.HasPrefix(raw, "index ") {
					continue
				}
				if strings.HasPrefix(raw, "@@") || strings.HasPrefix(raw, "+") || strings.HasPrefix(raw, "-") {
					trimmed := strings.TrimRight(raw, " \t")
					if strings.TrimSpace(strings.TrimLeft(trimmed, "+-")) == "" {
						continue
					}
					extracted = append(extracted, trimmed)
				}
			}
		} else {
			// Source mode: emit ONLY declaration/signature headers (stripping
			// inline function/block bodies) so customer implementation code is
			// never sent to external endpoints.
			for _, raw := range lines {
				if len(extracted) >= maxLinesPerItemQuery {
					break
				}
				if strings.TrimSpace(raw) == "" {
					continue
				}
				if minimizeSignatureLineRE.MatchString(raw) {
					if sig := extractSignatureOnly(raw); sig != "" {
						extracted = append(extracted, sig)
					}
				}
			}
		}

		if len(extracted) == 0 {
			continue
		}
		if !appendLine(header) {
			break
		}
		for _, line := range extracted {
			if !appendLine(line) {
				break
			}
		}
	}

	return strings.TrimSpace(b.String())
}

func extractSignatureOnly(raw string) string {
	trimmed := strings.TrimRight(raw, " \t")
	if trimmed == "" {
		return ""
	}
	// Reject expression initializers (e.g. `type X = ...` or `const x = call()`):
	// keep only pure declaration headers without inline bodies or expressions.
	if strings.Contains(trimmed, "=") && !strings.Contains(trimmed, "(") {
		return ""
	}
	if idx := strings.IndexByte(trimmed, '{'); idx >= 0 {
		trimmed = strings.TrimRight(trimmed[:idx], " \t")
	}
	if idx := strings.Index(trimmed, "=>"); idx >= 0 {
		trimmed = strings.TrimRight(trimmed[:idx], " \t")
	}
	// Strip any trailing assignment initializer after a parameter list.
	if eqIdx := strings.IndexByte(trimmed, '='); eqIdx >= 0 {
		if closeParen := strings.LastIndexByte(trimmed, ')'); closeParen < 0 || eqIdx > closeParen {
			trimmed = strings.TrimRight(trimmed[:eqIdx], " \t")
		}
	}
	low := strings.ToLower(strings.TrimSpace(trimmed))
	if strings.HasPrefix(low, "def ") || strings.HasPrefix(low, "async def ") || strings.HasPrefix(low, "class ") {
		if idx := strings.IndexByte(trimmed, ':'); idx >= 0 {
			if strings.TrimSpace(trimmed[idx+1:]) != "" {
				trimmed = strings.TrimRight(trimmed[:idx+1], " \t")
			}
		}
	}
	if strings.TrimSpace(trimmed) == "" {
		return ""
	}
	return trimmed
}

func stripChunkAlias(path string) string {
	cleaned := strings.TrimSpace(path)
	if loc := chunkSegmentSuffixPattern.FindStringIndex(cleaned); loc != nil {
		return cleaned[:loc[0]]
	}
	return cleaned
}

func looksLikeUnifiedDiff(lines []string) bool {
	hasHunk := false
	hasChange := false
	for i, line := range lines {
		if i > 80 {
			break
		}
		if strings.HasPrefix(line, "@@ ") || strings.HasPrefix(line, "diff --git ") {
			hasHunk = true
		}
		if (strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++")) ||
			(strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---")) {
			hasChange = true
		}
		if hasHunk && hasChange {
			return true
		}
	}
	return false
}
