// Package secretredact masks secrets in text that leaves the platform:
// provider-bound review excerpts, external embedding queries, log lines,
// and published finding evidence.
//
// It mirrors services/ai-python/secret_redaction.py: known credential
// formats (provider API keys, GitHub/GitLab/Slack/AWS/Stripe/Google
// tokens, JWTs, PEM private keys, URL userinfo passwords, webhook URLs)
// are masked wherever they appear, and plain string literals whose
// content is secret-shaped (high Shannon entropy with mixed character
// classes, a secret-bearing substring including leetspeak spellings, or
// a moderately random literal in an authentication-flavoured context)
// are masked even when no sensitive variable name is present.
//
// Placeholder and environment-lookup traps are preserved verbatim so a
// reviewer can still see that the code is safe: os.environ["API_KEY"],
// process.env.API_TOKEN, "your-api-key-here", "changeme",
// "<insert-token>", "${API_KEY}" and similar values are not masked.
//
// Honest limits: a low-entropy passphrase with spaces assigned to an
// innocuous name, a short PIN-like literal, a hex string that is
// indistinguishable from a digest, or a secret split across concatenated
// fragments with no secret-shaped fragment cannot be recognised by shape
// alone. Sensitive-name assignments are masked regardless of shape.
package secretredact

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

// Marker replaces every masked secret.
const Marker = "[REDACTED]"

var placeholderExact = map[string]bool{
	"": true, "changeme": true, "change-me": true, "change_me": true,
	"placeholder": true, "redacted": true, "[redacted]": true, "none": true, "null": true,
	"undefined": true, "true": true, "false": true, "your-key": true, "your-token": true,
	"your-secret": true, "your-password": true, "insert-key": true,
	"insert-token": true, "replace-me": true, "replace_me": true,
	"xxx": true, "xxxx": true, "xxxxxxxx": true, "***": true,
	"...": true, "n/a": true, "na": true, "not-set": true,
	"not_set": true, "unset": true,
}

var (
	placeholderPrefix = regexp.MustCompile(`(?i)^(?:your[-_]|example[-_]|placeholder[-_]|replace[-_]|insert[-_]|enter[-_]|put[-_]your[-_]|change[-_]?me\b|todo\b|<|\$\{|{{|%[sd]|\{\d+\})`)
	placeholderWord   = regexp.MustCompile(`(?i)(?:placeholder|changeme|change[-_]me|(?:fake|dummy|sample|test)[-_](?:api[-_]?key|token|secret|password|key|credential)|your[-_](?:api[-_]?key|token|secret|password|key)|replace[-_]with|insert[-_](?:your|api|token|secret|key)|example\.com)`)
	onlyXOrStar       = regexp.MustCompile(`^[xX*._-]{3,}$`)
	envReference      = regexp.MustCompile(`^(?:os\.environ(?:\.get)?\s*(?:\[\s*["'][^"']+["']\s*\]|\(\s*["'][^"']+["']\s*(?:\)|,))|os\.getenv\s*\(\s*["'][^"']+["']\s*(?:\)|,)|process\.env(?:\.[A-Za-z_][A-Za-z0-9_]*|\[\s*["'][^"']+["']\s*\])|Deno\.env\.get\s*\(\s*["'][^"']+["']\s*(?:\)|,)|System\.getenv\s*\(\s*["'][^"']+["']\s*\)|(?:getenv|env)\s*\(\s*["'][^"']+["']\s*(?:\)|,)|ENV\s*\[\s*["'][^"']+["']\s*\]|\$_ENV\s*\[\s*["'][^"']+["']\s*\]|\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Z][A-Z0-9_]{2,})`)
	dottedReference   = regexp.MustCompile(`(?i)^(?:settings|config|configuration|self|cls|env|options|opts|props|state|store|vault|secrets|credentials)(?:\.[A-Za-z_][A-Za-z0-9_]*)+$|^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*\.(?:[A-Za-z0-9_]*?(?:secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key)[A-Za-z0-9_]*)$`)
	bareSafeValue     = regexp.MustCompile(`^(?:None|null|undefined|True|False|true|false|nil)$`)
)

// IsPlaceholderValue reports whether value is an obvious placeholder or
// template trap that must stay visible.
func IsPlaceholderValue(value string) bool {
	inner := strings.Trim(strings.TrimSpace(value), "\"'`")
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return true
	}
	if placeholderExact[strings.ToLower(inner)] {
		return true
	}
	if onlyXOrStar.MatchString(inner) {
		return true
	}
	if len(inner) >= 4 {
		repeated := true
		for i := 1; i < len(inner); i++ {
			if inner[i] != inner[0] {
				repeated = false
				break
			}
		}
		if repeated {
			return true
		}
	}
	if strings.HasPrefix(inner, "<") && strings.HasSuffix(inner, ">") {
		return true
	}
	if strings.HasPrefix(inner, "${") && strings.HasSuffix(inner, "}") {
		return true
	}
	if strings.HasPrefix(inner, "{{") && strings.HasSuffix(inner, "}}") {
		return true
	}
	if placeholderPrefix.MatchString(inner) {
		return true
	}
	if len(inner) <= 64 && placeholderWord.MatchString(inner) {
		return true
	}
	return false
}

// EnvReferenceSpan returns the end offset of an environment lookup at
// the start of text, or -1.
func EnvReferenceSpan(text string) int {
	loc := envReference.FindStringIndex(text)
	if loc == nil || loc[0] != 0 {
		return -1
	}
	return loc[1]
}

// IsSafeAssignmentValue reports whether a sensitive assignment value is
// a trap to preserve: placeholder, environment lookup, null-like value,
// template reference, or dotted attribute reference.
func IsSafeAssignmentValue(value string) bool {
	stripped := strings.TrimRight(strings.TrimSpace(value), ",;)")
	if stripped == "" || bareSafeValue.MatchString(stripped) {
		return true
	}
	if EnvReferenceSpan(stripped) == len(stripped) {
		return true
	}
	if dottedReference.MatchString(stripped) {
		return true
	}
	if len(stripped) >= 2 && strings.ContainsRune("\"'`", rune(stripped[0])) && stripped[len(stripped)-1] == stripped[0] {
		return IsPlaceholderValue(stripped[1 : len(stripped)-1])
	}
	return IsPlaceholderValue(stripped)
}

var (
	pemBlockPattern    = regexp.MustCompile(`(-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----)([\s\S]*?)(-----END [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----|\z)`)
	urlUserinfo        = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s/@:"']*:)([^\s/@"']+)(@)`)
	knownToken         = regexp.MustCompile(`(^|[^A-Za-z0-9_-])(?:sk-ant-(?:api03-)?[A-Za-z0-9_-]{20,}|sk-proj-[A-Za-z0-9_-]{20,}|sk-[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9_]{12,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{10,}|xapp-[A-Za-z0-9-]{10,}|(?:AKIA|ASIA)[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35}|ya29\.[0-9A-Za-z_-]{20,}|(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{16,}|whsec_[A-Za-z0-9_-]{16,}|SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}|npm_[A-Za-z0-9]{30,}|pypi-[A-Za-z0-9_-]{20,}|hf_[A-Za-z0-9]{20,}|vf_(?:live|test)_[A-Za-z0-9_-]{12,}|dop_v1_[a-f0-9]{64}|shpat_[a-fA-F0-9]{32}|AGE-SECRET-KEY-1[0-9A-Z]{58}|eyJ[A-Za-z0-9_-]{10,256}\.[A-Za-z0-9_-]{10,256}\.[A-Za-z0-9_-]{10,256}|https://hooks\.slack\.com/services/[A-Za-z0-9/._-]{20,}|https://(?:discord\.com|discordapp\.com)/api/webhooks/[0-9]+/[A-Za-z0-9_-]{20,})`)
	bearerValue        = regexp.MustCompile(`(?i)(bearer\s+)\S+`)
	authorizationValue = regexp.MustCompile(`(?i)(["']?\bauthorization["']?\s*[:=]\s*)(?:Digest\b[^\n;]*|(?:Bearer|Basic|Token|Negotiate|OAuth)\s+\S+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\S+)`)
	assignmentValue    = regexp.MustCompile(`(?i)(["']?\b(?:auth[_-]?token|authorization|secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key|[a-z0-9_]+(?:_token|_secret|_password|_passwd|_key)|[a-zA-Z0-9_]*?(?:[Aa]pi[Kk]ey|[Aa]ccess[Kk]ey|[Pp]rivate[Kk]ey|Token|Secret|Password|Passwd|Key))\b["']?\s*(?::=|[:=])\s*)("(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|` + "`(?:\\\\.|[^`\\\\])*`" + `|\S+)`)
)

const lineBreaks = "\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029"

func preservedBreaks(text string) string {
	var b strings.Builder
	runes := []rune(text)
	for i, r := range runes {
		if r == '\r' && i+1 < len(runes) && runes[i+1] == '\n' {
			b.WriteString("\r\n")
			continue
		}
		if i > 0 && r == '\n' && runes[i-1] == '\r' {
			continue
		}
		if strings.ContainsRune(lineBreaks, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// RedactKnownSecrets masks PEM blocks, URL passwords, and known token
// formats wherever they appear. Line breaks inside a PEM body are kept
// so line numbering never shifts.
var knownTokenPrefixes = []string{
	"sk-", "sk_", "rk_", "ghp_", "gho_", "ghs_", "ghu_", "ghr_",
	"github_pat_", "glpat-", "xox", "xapp-", "AKIA", "ASIA", "AIza",
	"ya29.", "whsec_", "SG.", "npm_", "pypi-", "hf_", "vf_",
	"dop_v1_", "shpat_", "AGE-SECRET-KEY-", "eyJ",
	"hooks.slack.com", "discord.com/api/webhooks",
	"discordapp.com/api/webhooks",
}

func RedactKnownSecrets(text string) string {
	result := text
	if strings.Contains(result, "PRIVATE KEY") {
		result = pemBlockPattern.ReplaceAllStringFunc(result, func(match string) string {
			parts := pemBlockPattern.FindStringSubmatch(match)
			return parts[1] + Marker + preservedBreaks(parts[2]) + parts[3]
		})
	}
	if strings.Contains(result, "://") {
		result = urlUserinfo.ReplaceAllStringFunc(result, func(match string) string {
			parts := urlUserinfo.FindStringSubmatch(match)
			if IsPlaceholderValue(parts[2]) {
				return match
			}
			return parts[1] + Marker + parts[3]
		})
	}
	hasKnownPrefix := false
	for _, prefix := range knownTokenPrefixes {
		if strings.Contains(result, prefix) {
			hasKnownPrefix = true
			break
		}
	}
	if !hasKnownPrefix {
		return result
	}
	return knownToken.ReplaceAllStringFunc(result, func(match string) string {
		parts := knownToken.FindStringSubmatch(match)
		if len(parts) != 2 {
			return match
		}
		token := match[len(parts[1]):]
		if IsPlaceholderValue(token) {
			return match
		}
		return parts[1] + Marker
	})
}

// ShannonEntropy returns the per-character Shannon entropy of value.
func ShannonEntropy(value string) float64 {
	if value == "" {
		return 0
	}
	counts := map[rune]int{}
	length := 0
	for _, r := range value {
		counts[r]++
		length++
	}
	entropy := 0.0
	for _, n := range counts {
		p := float64(n) / float64(length)
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func characterClasses(value string) int {
	var lower, upper, digit, symbol bool
	for _, r := range value {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digit = true
		default:
			symbol = true
		}
	}
	classes := 0
	for _, present := range []bool{lower, upper, digit, symbol} {
		if present {
			classes++
		}
	}
	return classes
}

var (
	hexDigest       = regexp.MustCompile(`^(?:0x)?[0-9a-fA-F]{16,128}$`)
	uuidPattern     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	semverOrDate    = regexp.MustCompile(`^v?\d+(?:\.\d+){1,3}(?:[-+][0-9A-Za-z.-]+)?$|^\d{4}-\d{2}-\d{2}(?:[T ].*)?$`)
	ipOrHost        = regexp.MustCompile(`(?i)^(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?$|^[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::\d+)?(?:/.*)?$`)
	kebabOrSnake    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[-_][a-z0-9]+)+$`)
	camelWord       = regexp.MustCompile(`^[a-z]+(?:[A-Z][a-z]+)+[0-9]*$|^[A-Z][a-z]+(?:[A-Z][a-z]+)*[0-9]*$`)
	wordDigitSuffix = regexp.MustCompile(`^[A-Za-z]+[0-9]{1,4}$`)
	pathLike        = regexp.MustCompile(`^(?:[A-Za-z]:)?[./~]?[\w.-]+(?:/[\w.-]+)+/?$|^\.?[\w-]+\.[A-Za-z0-9]{1,8}$`)
	emailLike       = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	cssColor        = regexp.MustCompile(`^#[0-9a-fA-F]{3,8}$`)
	envNameContext  = regexp.MustCompile(`(?i)(?:environ(?:\.get)?|getenv|LookupEnv|process\.env|Deno\.env(?:\.get)?|ENV|\$_ENV|env)\s*(?:\(|\[)\s*$`)
	authContext     = regexp.MustCompile(`(?i)(?:auth|login|logon|connect|credential|session|cookie|bearer|signing|encrypt|decrypt|vault|passwd|password|secret|token|api[_-]?key|private[_-]?key|access[_-]?key|header)`)
	genericAssign   = regexp.MustCompile(`(?i)\b(?:const|let|var|val|x|y|z|k|v|s|cfg|config|value|data|item|thing|key|auth|cred|settings|options|opts)\b[^=\n]{0,24}(?:[:=]|:=|=>)\s*$`)
	secretSubstring = regexp.MustCompile(`(?:secret|password|passwd|credential|apikey|privatekey|accesstoken|authtoken|token)`)
	identifierOnly  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	envNameOnly     = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	headerNameOnly  = regexp.MustCompile(`^[A-Za-z]+(?:-[A-Za-z]+)+$`)
	envNameShape    = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)
)

func isWordLike(value string) bool {
	return kebabOrSnake.MatchString(value) || camelWord.MatchString(value) || wordDigitSuffix.MatchString(value)
}

func tail(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return text[len(text)-n:]
}

// IsSecretShapedLiteral reports whether a plain string literal looks
// like a secret value given the text before and after it on its line.
// Placeholder, env-name, path, URL, digest, UUID, version, and ordinary
// identifier literals are preserved.
func IsSecretShapedLiteral(inner, contextBefore, contextAfter string) bool {
	value := strings.TrimSpace(inner)
	if len(value) < 8 || len(value) > 4096 || IsPlaceholderValue(value) {
		return false
	}
	if strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return false
	}
	if strings.HasPrefix(strings.TrimSpace(contextAfter), ":") && identifierOnly.MatchString(value) {
		return false
	}
	if envNameShape.MatchString(value) {
		return false
	}
	if envNameContext.MatchString(contextBefore) && envNameOnly.MatchString(value) {
		return false
	}
	if strings.Contains(strings.ToLower(contextBefore), "header") && headerNameOnly.MatchString(value) {
		return false
	}
	if strings.Contains(value, "://") {
		return false
	}
	if uuidPattern.MatchString(value) || semverOrDate.MatchString(value) ||
		ipOrHost.MatchString(value) || emailLike.MatchString(value) ||
		cssColor.MatchString(value) || pathLike.MatchString(value) {
		return false
	}

	entropy := ShannonEntropy(value)
	classes := characterClasses(value)
	hasDigit := strings.IndexFunc(value, unicode.IsDigit) >= 0
	isAuth := authContext.MatchString(tail(contextBefore, 120))
	isGeneric := genericAssign.MatchString(tail(contextBefore, 80))

	if hexDigest.MatchString(value) {
		return isAuth && len(value) >= 24
	}

	normalized := strings.NewReplacer(
		"0", "o", "1", "i", "3", "e", "4", "a", "5", "s", "7", "t",
		"@", "a", "$", "s", "-", "", "_", "",
	).Replace(strings.ToLower(value))
	if secretSubstring.MatchString(normalized) && !isWordLike(value) {
		if hasDigit || len(value) >= 14 {
			return true
		}
	}

	// Authentication context outranks word-like shape.
	if isAuth && len(value) >= 10 && entropy >= 3.0 && classes >= 3 {
		return true
	}
	if isWordLike(value) {
		return false
	}
	if len(value) >= 20 && entropy >= 4.0 && classes >= 3 {
		return true
	}
	if len(value) >= 16 && entropy >= 3.7 && classes >= 3 && hasDigit {
		return true
	}
	if isAuth && len(value) >= 16 && entropy >= 3.4 && classes >= 2 {
		return true
	}
	if isGeneric && len(value) >= 12 && entropy >= 3.5 && classes >= 3 {
		return true
	}
	if isGeneric && len(value) >= 10 && entropy >= 3.6 && classes >= 2 {
		return true
	}
	return false
}

// RedactSecretLiterals masks secret-shaped quoted literals and unquoted
// high-entropy tokens. Quotes and line breaks are preserved.
func RedactSecretLiterals(text string) string {
	result := redactQuotedLiterals(text)
	return redactUnquotedTokens(result)
}

func redactQuotedLiterals(text string) string {
	if !strings.ContainsAny(text, "\"'`") {
		return text
	}
	var b strings.Builder
	copied := 0
	for i := 0; i < len(text); {
		quote := text[i]
		if quote != '"' && quote != '\'' && quote != '`' {
			i++
			continue
		}
		// An apostrophe inside a word (don't) never opens a literal.
		// A string prefix (r"...", rb'...', f"...") does open one.
		if i > 0 && (isAlnumByte(text[i-1]) || text[i-1] == '_') && !isStringPrefix(text, i) {
			i++
			continue
		}
		quoteLen := 1
		if quote != '`' && i+2 < len(text) && text[i+1] == quote && text[i+2] == quote {
			quoteLen = 3
		}
		innerStart := i + quoteLen
		end := findClosingQuote(text, innerStart, quote, quoteLen)
		if end < 0 {
			// Unmatched quote: resume on the next line so a later
			// secret-shaped literal is still masked without rescanning
			// the same suffix for every escaped delimiter.
			next := strings.IndexByte(text[i:], '\n')
			if next < 0 {
				break
			}
			i += next + 1
			continue
		}
		inner := text[innerStart:end]
		if len(inner) <= 4096 {
			windowStart := i - 160
			if windowStart < 0 {
				windowStart = 0
			}
			window := text[windowStart:i]
			contextBefore := window[strings.LastIndexByte(window, '\n')+1:]
			contextAfter := text[end+quoteLen:]
			if len(contextAfter) > 24 {
				contextAfter = contextAfter[:24]
			}
			if IsSecretShapedLiteral(unescapeLiteral(inner), contextBefore, contextAfter) {
				b.Grow(len(text))
				b.WriteString(text[copied:innerStart])
				b.WriteString(Marker)
				b.WriteString(preservedBreaks(inner))
				copied = end
			}
		}
		i = end + quoteLen
	}
	if copied == 0 {
		return text
	}
	b.WriteString(text[copied:])
	return b.String()
}

func isStringPrefix(text string, quoteIndex int) bool {
	start := quoteIndex
	for start > 0 && quoteIndex-start < 2 && strings.ContainsRune("rRbBfFuU", rune(text[start-1])) {
		start--
	}
	if start == quoteIndex {
		return false
	}
	return start == 0 || !(isAlnumByte(text[start-1]) || text[start-1] == '_')
}

// findClosingQuote returns the index of the closing quote run, or -1.
// Single/double-quoted literals must close on the same line; triple
// quotes and backticks may span lines.
func findClosingQuote(text string, from int, quote byte, quoteLen int) int {
	for i := from; i < len(text); i++ {
		if text[i] == '\\' {
			i++
			continue
		}
		if text[i] == '\n' && quoteLen == 1 && quote != '`' {
			return -1
		}
		if text[i] != quote {
			continue
		}
		if quoteLen == 3 {
			if i+2 < len(text) && text[i+1] == quote && text[i+2] == quote {
				return i
			}
			continue
		}
		return i
	}
	return -1
}

func unescapeLiteral(inner string) string {
	if !strings.Contains(inner, "\\") {
		return inner
	}
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
		}
		b.WriteByte(inner[i])
	}
	return b.String()
}

func isAlnumByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isTokenByte(c byte) bool {
	return isAlnumByte(c) || c == '_' || c == '+' || c == '/' || c == '=' || c == '-'
}

func redactUnquotedTokens(text string) string {
	var b strings.Builder
	copied := 0
	for i := 0; i < len(text); {
		if !isAlnumByte(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && isTokenByte(text[i]) {
			i++
		}
		token := text[start:i]
		if len(token) < 24 || len(token) > 512 {
			continue
		}
		if start > 0 && text[start-1] == '_' {
			continue
		}
		windowStart := start - 160
		if windowStart < 0 {
			windowStart = 0
		}
		window := text[windowStart:start]
		contextBefore := window[strings.LastIndexByte(window, '\n')+1:]
		if IsPlaceholderValue(token) || ShannonEntropy(token) < 4.0 ||
			!IsSecretShapedLiteral(token, contextBefore, "") {
			continue
		}
		b.Grow(len(text))
		b.WriteString(text[copied:start])
		b.WriteString(Marker)
		copied = i
	}
	if copied == 0 {
		return text
	}
	b.WriteString(text[copied:])
	return b.String()
}

var envFallbackPattern = regexp.MustCompile(`(?i)((?:os\.environ(?:\.get)?|os\.getenv|process\.env(?:\.[A-Za-z_][A-Za-z0-9_]*|\[\s*["'][^"']+["']\s*\])|Deno\.env\.get|System\.getenv|(?:getenv|env))\s*(?:\(\s*["'][^"']+["']\s*\)\s*(?:\|\||\?\?|\bor\b)|(?:\(\s*["'][^"']+["']\s*)?(?:\[\s*["'][^"']+["']\s*\]\s*)?(?:,|\|\||\?\?|\bor\b))\s*)("""(?:\\.|[^\\])*?"""|'''(?:\\.|[^\\])*?'''|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|` + "`(?:\\\\.|[^`\\\\])*`" + `)`)

// redactEnvFallbacks masks a literal fallback after an environment
// lookup whatever its shape, unless it is itself a placeholder. The
// lookup stays visible so the trap remains recognisable.

var sensitiveKeywordVariants = []string{
	"secret", "Secret", "SECRET",
	"token", "Token", "TOKEN",
	"password", "Password", "PASSWORD",
	"passwd", "Passwd", "PASSWD",
	"credential", "Credential", "CREDENTIAL",
	"auth", "Auth", "AUTH",
	"apikey", "apiKey", "ApiKey", "APIKey", "api_key", "api-key", "API_KEY",
	"privatekey", "privateKey", "PrivateKey", "private_key", "private-key",
	"accesskey", "accessKey", "AccessKey", "access_key", "access-key",
	"bearer", "Bearer", "BEARER",
	"key", "Key", "KEY",
}

// ContainsSensitiveKeyword reports whether text mentions a sensitive
// assignment keyword in a common casing. It is a cheap precheck so
// large contents without any credential vocabulary skip the
// assignment regex scans entirely.
func ContainsSensitiveKeyword(text string) bool {
	for _, keyword := range sensitiveKeywordVariants {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

func redactEnvFallbacks(text string) string {
	// Cheap precheck: the fallback pattern is expensive over large
	// contents and every form contains "env".
	if !strings.Contains(text, "env") && !strings.Contains(text, "Env") && !strings.Contains(text, "ENV") {
		return text
	}
	return envFallbackPattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := envFallbackPattern.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		quoted := parts[2]
		quoteLen := 1
		if len(quoted) >= 6 && (strings.HasPrefix(quoted, "\"\"\"") || strings.HasPrefix(quoted, "'''")) {
			quoteLen = 3
		}
		inner := quoted[quoteLen : len(quoted)-quoteLen]
		if IsPlaceholderValue(inner) {
			return match
		}
		return parts[1] + quoted[:quoteLen] + Marker + preservedBreaks(inner) + quoted[:quoteLen]
	})
}

// MaskKnownAndLiteralSecrets masks known formats and secret-shaped
// literals, leaving sensitive-name assignments to the caller. The
// chunking layer uses it before splitting so a secret cannot straddle
// a chunk boundary unrecognised.
func MaskKnownAndLiteralSecrets(text string) string {
	return RedactSecretLiterals(redactEnvFallbacks(RedactKnownSecrets(text)))
}

// Redact masks sensitive-name assignments, bearer values, known
// formats, and secret-shaped literals. Placeholder and env traps are
// preserved.
func Redact(text string) string {
	if !ContainsSensitiveKeyword(text) {
		return MaskKnownAndLiteralSecrets(text)
	}
	result := authorizationValue.ReplaceAllStringFunc(text, func(match string) string {
		parts := authorizationValue.FindStringSubmatch(match)
		if len(parts) != 2 {
			return match
		}
		value := strings.TrimSpace(match[len(parts[1]):])
		if IsSafeAssignmentValue(value) {
			return match
		}
		return parts[1] + Marker
	})
	result = bearerValue.ReplaceAllString(result, "${1}"+Marker)
	result = assignmentValue.ReplaceAllStringFunc(result, func(match string) string {
		parts := assignmentValue.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		if end := EnvReferenceSpan(parts[2]); end > 0 {
			// Preserve the lookup; a fallback literal after it is
			// scanned by the literal pass below.
			return parts[1] + parts[2][:end] + parts[2][end:]
		}
		if IsSafeAssignmentValue(parts[2]) {
			return match
		}
		return parts[1] + Marker
	})
	return MaskKnownAndLiteralSecrets(result)
}

// LineHasSecret reports whether Redact would mask part of line, i.e.
// the redaction pipeline would not show the line verbatim to a model.
func LineHasSecret(line string) bool {
	return Redact(line) != line
}
