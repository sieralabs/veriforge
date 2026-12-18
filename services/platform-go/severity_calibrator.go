package main

import (
	"path"
	"strings"
	"unicode"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
)

// Deterministic post-citation severity calibrator and canonical output sorter.
//
// Runs strictly in-process (<1 ms, zero LLM calls, zero extra prompt tokens)
// right after citation verification and deterministic static checks, before
// findings are persisted or rendered to API/CLI/Dashboard/GitHub PR comments.
//
// Calibration combines two deterministic layers:
//  1. BugBank metadata calibration: retrieved production BugBank entries that
//     declare optional `base_severity` and `elevate_on` domain keywords.
//  2. Built-in high-risk domain context rules (auth/crypto/proof fail-open,
//     permissive CORS on sensitive routes, blocking locks on health/async hot
//     paths, false-passing tests covering restart/recovery/funding/auth, while
//     keeping regular CSS/styling findings conservative).
//
// After calibration, findings are always ordered deterministically from
// highest to lowest severity (critical -> high -> medium -> low -> info),
// with (file, line, title) as stable tie-breakers.

const (
	severityContextLinesBefore = 12
	severityContextLinesAfter  = 12
	severityEnclosingScanLines = 40
)

func severityFromLevel(level int) string {
	switch {
	case level <= 0:
		return "critical"
	case level == 1:
		return "high"
	case level == 2:
		return "medium"
	case level == 3:
		return "low"
	default:
		return "info"
	}
}

func bumpSeverity(current string, steps int) string {
	rank := severityRank(current)
	if rank > 4 {
		rank = 3 // unknown defaults to low before bumping
	}
	if steps <= 0 {
		return severityFromLevel(rank)
	}
	next := rank - steps
	if next < 0 {
		next = 0
	}
	return severityFromLevel(next)
}

func maxSeverity(a, b string) string {
	if b == "" {
		return normalizeCanonicalSeverity(a)
	}
	if a == "" {
		return normalizeCanonicalSeverity(b)
	}
	ra, rb := severityRank(a), severityRank(b)
	if rb < ra {
		return normalizeCanonicalSeverity(b)
	}
	return normalizeCanonicalSeverity(a)
}

func normalizeCanonicalSeverity(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "critical":
		return "critical"
	case "high", "major":
		return "high"
	case "medium", "minor":
		return "medium"
	case "low", "trivial":
		return "low"
	case "info", "nitpick":
		return "info"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// calibrateAndSortFindings runs deterministic post-citation severity calibration
// over findings using the reviewed contents and any retrieved BugBank entries,
// then sorts the result from critical to info using sortFindingsBySeverity. It
// returns a new slice (or empty non-nil slice) without mutating caller-owned
// backing arrays.
func calibrateAndSortFindings(
	findings []ReviewFinding,
	contents []ReviewContentItem,
	retrievedEntries []bugbank.RetrievedEntry,
) []ReviewFinding {
	if len(findings) == 0 {
		if findings == nil {
			return nil
		}
		return []ReviewFinding{}
	}

	// Lazily index split source lines per path so repeated findings in the same
	// file share one split pass.
	linesByPath := make(map[string][]string, len(contents))
	for _, item := range contents {
		if item.Path == "" || item.Content == "" {
			continue
		}
		if _, exists := linesByPath[item.Path]; !exists {
			linesByPath[item.Path] = pythonSplitLines(item.Content)
		}
	}

	out := make([]ReviewFinding, len(findings))
	copy(out, findings)

	for i := range out {
		out[i].Severity = calibrateOneFindingSeverity(out[i], linesByPath, retrievedEntries)
	}

	return sortFindingsBySeverity(out)
}

func calibrateOneFindingSeverity(
	finding ReviewFinding,
	linesByPath map[string][]string,
	retrievedEntries []bugbank.RetrievedEntry,
) string {
	current := normalizeCanonicalSeverity(finding.Severity)
	if current == "" {
		current = "info"
	}

	rawFindingText := strings.TrimSpace(finding.Title + " " + finding.Evidence)
	findingText := strings.ToLower(rawFindingText)
	findingTokens := extractIdentifierTokens(rawFindingText)

	// Regular CSS / UI styling findings (including [hidden] display overrides)
	// stay conservative and must never be elevated above regular UI severity.
	if isRegularStylingFinding(finding.File, findingText, findingTokens) {
		return current
	}

	rawContextText := buildFindingContextText(finding, linesByPath)
	contextText := strings.ToLower(rawContextText)
	contextTokens := extractIdentifierTokens(rawContextText)
	rawDirectText := buildFindingDirectScopeText(finding, linesByPath)
	directTokens := mergeTokenSets(extractIdentifierTokens(rawDirectText), findingTokens)
	combinedTokens := mergeTokenSets(contextTokens, findingTokens)
	combinedText := contextText + " " + findingText

	calibrated := current

	// Layer 1: BugBank-driven calibration (base_severity + elevate_on).
	if len(retrievedEntries) > 0 {
		calibrated = applyBugBankCalibration(calibrated, findingText, findingTokens, combinedText, combinedTokens, retrievedEntries)
	}

	// Layer 2: Built-in deterministic domain context rules.
	calibrated = applyBuiltinSeverityRules(calibrated, finding.File, findingText, findingTokens, directTokens, combinedText, combinedTokens)

	return calibrated
}

// buildFindingDirectScopeText returns only the cited file path, the nearest
// enclosing function/route declaration, and the exact cited line (excluding
// unrelated sibling functions +/-12 lines away) so fail-open default-true
// rules require a direct link to the security decision.
func buildFindingDirectScopeText(finding ReviewFinding, linesByPath map[string][]string) string {
	var b strings.Builder
	b.WriteString(finding.File)
	lines := lookupContextLines(finding.File, linesByPath)
	if len(lines) == 0 {
		return b.String()
	}
	idx := finding.Line - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(lines) {
		idx = len(lines) - 1
	}
	scanStart := idx - severityEnclosingScanLines
	if scanStart < 0 {
		scanStart = 0
	}
	for row := idx; row >= scanStart; row-- {
		trimmed := strings.TrimSpace(lines[row])
		if isEnclosingSymbolLine(trimmed) {
			b.WriteByte(' ')
			b.WriteString(trimmed)
			break
		}
	}
	if cited := strings.TrimSpace(lines[idx]); cited != "" {
		b.WriteByte(' ')
		b.WriteString(cited)
	}
	return b.String()
}

func lookupContextLines(filePath string, linesByPath map[string][]string) []string {
	if lines := linesByPath[filePath]; len(lines) > 0 {
		return lines
	}
	if filePath == "" {
		return nil
	}
	base := path.Base(filePath)
	var matched []string
	matches := 0
	for p, l := range linesByPath {
		if path.Base(p) == base {
			matches++
			if matches > 1 {
				return nil
			}
			matched = l
		}
	}
	if matches == 1 {
		return matched
	}
	return nil
}

// buildFindingContextText gathers the file path, nearest enclosing symbol/route
// declaration, and +/-12 lines around finding.Line.
func buildFindingContextText(finding ReviewFinding, linesByPath map[string][]string) string {
	var b strings.Builder
	b.WriteString(finding.File)

	lines := lookupContextLines(finding.File, linesByPath)
	if len(lines) == 0 {
		return b.String()
	}

	idx := finding.Line - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(lines) {
		idx = len(lines) - 1
	}

	// Scan upward up to severityEnclosingScanLines for the nearest enclosing
	// function/method/test/route declaration so symbol names are always visible.
	scanStart := idx - severityEnclosingScanLines
	if scanStart < 0 {
		scanStart = 0
	}
	for row := idx; row >= scanStart; row-- {
		trimmed := strings.TrimSpace(lines[row])
		if isEnclosingSymbolLine(trimmed) {
			b.WriteByte(' ')
			b.WriteString(trimmed)
			break
		}
	}

	winStart := idx - severityContextLinesBefore
	if winStart < 0 {
		winStart = 0
	}
	winEnd := idx + severityContextLinesAfter
	if winEnd >= len(lines) {
		winEnd = len(lines) - 1
	}
	for row := winStart; row <= winEnd; row++ {
		trimmed := strings.TrimSpace(lines[row])
		if trimmed == "" {
			continue
		}
		b.WriteByte(' ')
		b.WriteString(trimmed)
	}
	return b.String()
}

func isEnclosingSymbolLine(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	for _, prefix := range []string{
		"func ",
		"pub fn ",
		"pub async fn ",
		"async fn ",
		"fn ",
		"def ",
		"async def ",
		"function ",
		"async function ",
		"export function ",
		"export async function ",
		"class ",
		"describe(",
		"it(",
		"test(",
		"router.",
		"mux.handle",
		"http.handle",
		"app.get(",
		"app.post(",
		"app.put(",
		"app.delete(",
		"app.use(",
		"#[tokio::",
		"#[test]",
	} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

// isRegularStylingFinding returns true for stylesheet or pure CSS/UI layout
// defects (such as [hidden] display overrides) that do not involve script/XSS
// injection or credential leakage.
func isRegularStylingFinding(filePath, findingText string, findingTokens map[string]struct{}) bool {
	if hasAnyToken(findingTokens, "xss", "injection", "script", "exfiltrate", "exfiltration", "exfiltrates", "exfiltrating", "credential", "secret", "token") {
		return false
	}
	lowPath := strings.ToLower(strings.TrimSpace(filePath))
	for _, ext := range []string{".css", ".scss", ".sass", ".less"} {
		if strings.HasSuffix(lowPath, ext) {
			return true
		}
	}
	if strings.Contains(findingText, "[hidden]") && hasAnyToken(findingTokens, "css", "display", "selector", "stylesheet", "style") {
		return true
	}
	return false
}

// applyBugBankCalibration matches a finding against retrieved BugBank entries
// that define base_severity and/or elevate_on, bumping severity by +1 (1 hit)
// or +2 (2+ distinct elevate_on hits).
func applyBugBankCalibration(
	current string,
	findingText string,
	findingTokens map[string]struct{},
	combinedText string,
	combinedTokens map[string]struct{},
	entries []bugbank.RetrievedEntry,
) string {
	best := current
	for _, entry := range entries {
		if entry.BaseSeverity == "" && len(entry.ElevateOn) == 0 {
			continue
		}
		if !findingMatchesBugBankEntry(findingText, findingTokens, entry) {
			continue
		}
		candidate := maxSeverity(current, entry.BaseSeverity)
		hits := countKeywordHits(entry.ElevateOn, combinedText, combinedTokens)
		if hits >= 2 {
			candidate = bumpSeverity(candidate, 2)
		} else if hits == 1 {
			candidate = bumpSeverity(candidate, 1)
		}
		best = maxSeverity(best, candidate)
	}
	return best
}

var bugBankMatchStopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "by": true, "for": true, "from": true, "in": true, "is": true,
	"it": true, "not": true, "of": true, "on": true, "or": true, "the": true,
	"to": true, "when": true, "with": true, "without": true, "after": true,
	"before": true, "error": true, "check": true, "value": true, "state": true,
}

func findingMatchesBugBankEntry(findingText string, findingTokens map[string]struct{}, entry bugbank.RetrievedEntry) bool {
	classTokens := extractIdentifierTokens(entry.Class)
	meaningful := 0
	matched := 0
	for tok := range classTokens {
		if len(tok) < 3 || bugBankMatchStopWords[tok] {
			continue
		}
		meaningful++
		if _, ok := findingTokens[tok]; ok {
			matched++
		}
	}
	if meaningful == 0 {
		return false
	}
	// Require at least 2 meaningful class token matches, or 100% match for a
	// short 1-token class name (e.g. "cors" or "deadlock").
	if matched >= 2 || (meaningful == 1 && matched == 1) {
		return true
	}
	// Also allow 1 strong class match plus 2+ trigger token matches.
	if matched >= 1 && entry.Hint.Trigger != "" {
		trigTokens := extractIdentifierTokens(entry.Hint.Trigger)
		trigMatches := 0
		for tok := range trigTokens {
			if len(tok) < 4 || bugBankMatchStopWords[tok] {
				continue
			}
			if _, ok := findingTokens[tok]; ok {
				trigMatches++
				if trigMatches >= 2 {
					return true
				}
			}
		}
	}
	return false
}

func applyBuiltinSeverityRules(
	current string,
	filePath string,
	findingText string,
	findingTokens map[string]struct{},
	directTokens map[string]struct{},
	combinedText string,
	combinedTokens map[string]struct{},
) string {
	best := current

	// Rule 1: default_true_flag / fail-open / verification bypass touching
	// proof, digest, verify, auth, signature, or access-control boundaries.
	// Uses directTokens (finding + enclosing function + cited line + file path)
	// so an unrelated sibling verify function 10 lines away cannot false-elevate
	// a benign UI/preview default flag.
	if matchesDefaultTrueOrFailOpen(findingText, findingTokens) &&
		hasAnyToken(directTokens,
			"proof", "digest", "verify", "verifier", "verification", "verified",
			"auth", "authn", "authz", "authorize", "authorization", "authenticate",
			"sig", "signature", "signing", "signer", "hmac", "jwt", "token",
			"session", "acl", "rbac", "permission", "permissions", "csrf",
			"oauth", "webhook", "attestation", "merkle", "nonce", "policy",
		) {
		best = maxSeverity(best, "critical")
	}

	// Rule 2: permissive CORS / wildcard origin on sensitive routes or files
	// (signing, wallet, admin, key, secret, auth, payment).
	if matchesPermissiveCORS(findingText, findingTokens) &&
		hasAnyToken(combinedTokens,
			"signing", "signer", "wallet", "admin", "key", "keys", "kms", "vault",
			"secret", "secrets", "auth", "token", "session", "billing", "payment",
			"payments", "checkout", "transfer", "withdraw", "payout", "credential",
			"credentials",
		) {
		if hasAnyToken(combinedTokens, "signing", "signer", "wallet", "kms", "vault", "key", "keys", "secret") ||
			hasEnabledCORSCredentials(combinedText) {
			best = maxSeverity(best, "critical")
		} else {
			best = maxSeverity(best, "high")
		}
	}

	// Rule 3: blocking mutex / lock contention / deadlock impacting /healthz,
	// /ready, async runtimes, or hot-path handlers/wallets.
	if matchesBlockingMutex(findingText, findingTokens) &&
		hasAnyToken(combinedTokens,
			"healthz", "readyz", "livez", "ready", "health", "async", "await",
			"tokio", "runtime", "eventloop", "hotpath", "handler", "middleware",
			"worker", "wallet", "signer", "signing", "rpc", "mempool", "http",
			"serve", "server",
		) {
		best = maxSeverity(best, "high")
	}

	// Rule 4: false-passing / vacuous test in critical suites covering restart,
	// recovery, funding, auth, billing, or tenant isolation.
	if isTestFileOrContext(filePath, combinedTokens) &&
		matchesFalsePassingTest(findingText, findingTokens) &&
		hasAnyToken(combinedTokens,
			"restart", "recovery", "recover", "funding", "fund", "auth",
			"security", "billing", "payment", "wallet", "signing", "isolation",
			"tenant", "wal", "replay", "migration", "rollback", "settlement",
			"escrow",
		) {
		if hasAnyToken(combinedTokens, "auth", "security", "funding", "fund", "wallet", "signing", "payment", "isolation", "tenant") {
			best = maxSeverity(best, "high")
		} else {
			best = maxSeverity(best, "medium")
		}
	}

	return best
}

func matchesDefaultTrueOrFailOpen(text string, tokens map[string]struct{}) bool {
	if hasAnyPhrase(text,
		"default true",
		"defaults true",
		"defaults to true",
		"default_true",
		"fail open",
		"fail-open",
		"always returns true",
		"returns true by default",
		"always true",
		"bypasses verification",
		"bypass verification",
		"skips verification",
		"skip verification",
		"skips signature",
		"skip signature",
		"missing signature",
		"skips auth",
		"bypasses auth",
		"bypass auth",
		"accepts unverified",
		"accepts invalid",
		"omits verification",
		"unverified proof",
		"unverified digest",
		"treated as valid",
		"treated as verified",
		"allow by default",
	) {
		return true
	}
	return hasAnyToken(tokens, "failopen") ||
		(hasAnyToken(tokens, "bypass", "bypasses", "unverified") &&
			hasAnyToken(tokens, "proof", "digest", "verify", "signature", "sig", "auth"))
}

func hasEnabledCORSCredentials(text string) bool {
	return hasAnyPhrase(text,
		"allow-credentials: true",
		"allow-credentials\", \"true",
		"allow-credentials', 'true",
		"allow_credentials(true)",
		"allow_credentials: true",
		"allowcredentials: true",
		"credentials: true",
		"credentials are enabled",
		"with credentials",
	)
}

func matchesPermissiveCORS(text string, tokens map[string]struct{}) bool {
	if hasAnyPhrase(text,
		"permissive cors",
		"permissive origin",
		"access-control-allow-origin: *",
		"access-control-allow-origin\", \"*",
		"access-control-allow-origin', '*",
		"allow_origin(any)",
		"allow_any_origin",
		"wildcard origin",
		"cors wildcard",
		"any origin",
		"arbitrary origin",
		"unrestricted cors",
		"missing origin validation",
		"without origin validation",
		"reflects request origin",
		"echoes request origin",
	) {
		return true
	}
	return hasAnyToken(tokens, "cors") &&
		hasAnyToken(tokens, "wildcard", "permissive", "any", "unrestricted", "reflect", "reflects", "echo", "echoes")
}

func matchesBlockingMutex(text string, tokens map[string]struct{}) bool {
	if hasAnyPhrase(text,
		"blocking mutex",
		"blocking lock",
		"blocking call under",
		"blocking io under",
		"lock held across",
		"holds lock across",
		"mutex held across",
		"holds mutex",
		"holding mutex",
		"under mutex",
		"deadlock",
		"std::sync::mutex",
		"lock contention",
		"starves",
		"starvation",
	) {
		return true
	}
	return hasAnyToken(tokens, "mutex", "rwlock", "deadlock") &&
		hasAnyToken(tokens, "blocking", "blocks", "block", "stall", "stalls", "stalled", "await", "async", "io", "network", "sleep", "timeout", "contention", "held", "hold", "holds", "send")
}

func matchesFalsePassingTest(text string, tokens map[string]struct{}) bool {
	if hasAnyPhrase(text,
		"false passing",
		"false-passing",
		"false positive pass",
		"always passes",
		"always pass",
		"never fails",
		"vacuous",
		"no assertion",
		"missing assertion",
		"skips assertion",
		"skip assertion",
		"unasserted",
		"passes on error",
		"pass on error",
		"ignores error",
		"swallows error",
		"silently passes",
		"tautological",
		"dead assertion",
		"test passes without",
		"test succeeds without",
	) {
		return true
	}
	return hasAnyToken(tokens, "vacuous", "unasserted") ||
		(hasAnyToken(tokens, "test", "assertion", "assertions") &&
			hasAnyToken(tokens, "bypassed", "skipped", "unreachable", "tautology", "noop"))
}

func isTestFileOrContext(filePath string, tokens map[string]struct{}) bool {
	low := strings.ToLower(strings.TrimSpace(filePath))
	if strings.HasSuffix(low, "_test.go") ||
		strings.HasSuffix(low, "_test.rs") ||
		strings.HasSuffix(low, "_test.py") ||
		strings.HasSuffix(low, ".test.ts") ||
		strings.HasSuffix(low, ".test.tsx") ||
		strings.HasSuffix(low, ".spec.ts") ||
		strings.HasSuffix(low, ".spec.tsx") ||
		strings.Contains(low, "/tests/") ||
		strings.Contains(low, "/test/") ||
		strings.HasPrefix(path.Base(low), "test_") {
		return true
	}
	return hasAnyToken(tokens, "testing", "pytest", "vitest", "assert")
}

func countKeywordHits(keywords []string, combinedText string, combinedTokens map[string]struct{}) int {
	seen := make(map[string]struct{}, len(keywords))
	hits := 0
	for _, raw := range keywords {
		kw := strings.ToLower(strings.TrimSpace(raw))
		if kw == "" {
			continue
		}
		if _, dup := seen[kw]; dup {
			continue
		}
		seen[kw] = struct{}{}
		if keywordMatchesContext(kw, combinedText, combinedTokens) {
			hits++
		}
	}
	return hits
}

func keywordMatchesContext(kw, combinedText string, combinedTokens map[string]struct{}) bool {
	// Strip leading route slash (e.g. "/healthz" -> "healthz") for token lookup.
	trimmed := strings.TrimPrefix(kw, "/")
	if trimmed == "" {
		return false
	}
	if _, ok := combinedTokens[trimmed]; ok {
		return true
	}
	// Multi-token keywords (e.g., "hot path", "allow-credentials", "proof_digest")
	// match only when every constituent whole token is present in the context
	// (preventing substring collisions like "hot path" inside "snapshot pathname").
	subTokens := extractIdentifierTokens(trimmed)
	if len(subTokens) > 1 {
		for tok := range subTokens {
			if _, ok := combinedTokens[tok]; !ok {
				return false
			}
		}
		return true
	}
	return false
}

func hasAnyToken(tokens map[string]struct{}, candidates ...string) bool {
	for _, c := range candidates {
		if _, ok := tokens[c]; ok {
			return true
		}
	}
	return false
}

func hasAnyPhrase(text string, phrases ...string) bool {
	for _, p := range phrases {
		if strings.Contains(text, p) {
			return true
		}
	}
	return false
}

func mergeTokenSets(a, b map[string]struct{}) map[string]struct{} {
	merged := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		merged[k] = struct{}{}
	}
	for k := range b {
		merged[k] = struct{}{}
	}
	return merged
}

// extractIdentifierTokens splits text into lowercase whole-word and camelCase
// sub-tokens (e.g. "verifyProofDigest" -> "verify", "proof", "digest",
// "verifyproofdigest"; "wallet_signing.rs" -> "wallet", "signing", "rs").
// Using identifier-boundary tokens prevents substring false positives such as
// matching "sig" inside "design" or "assign".
func extractIdentifierTokens(s string) map[string]struct{} {
	tokens := make(map[string]struct{})
	if s == "" {
		return tokens
	}
	runes := []rune(s)
	n := len(runes)
	for i := 0; i < n; {
		if !isIdentRune(runes[i]) {
			i++
			continue
		}
		start := i
		for i < n && isIdentRune(runes[i]) {
			i++
		}
		word := runes[start:i]
		lowerFull := strings.ToLower(string(word))
		if lowerFull != "" {
			tokens[lowerFull] = struct{}{}
		}
		// Split camelCase / PascalCase boundaries inside each identifier.
		partStart := 0
		for j := 1; j < len(word); j++ {
			prev := word[j-1]
			curr := word[j]
			nextIsLower := j+1 < len(word) && unicode.IsLower(word[j+1])
			boundary := (unicode.IsLower(prev) && unicode.IsUpper(curr)) ||
				(unicode.IsUpper(prev) && unicode.IsUpper(curr) && nextIsLower) ||
				(unicode.IsDigit(prev) != unicode.IsDigit(curr))
			if boundary {
				if part := strings.ToLower(string(word[partStart:j])); part != "" {
					tokens[part] = struct{}{}
				}
				partStart = j
			}
		}
		if partStart > 0 {
			if part := strings.ToLower(string(word[partStart:])); part != "" {
				tokens[part] = struct{}{}
			}
		}
	}
	return tokens
}

func isIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
