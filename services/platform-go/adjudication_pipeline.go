package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sieralabs/veriforge/services/platform-go/bugbank"
	"github.com/sieralabs/veriforge/services/platform-go/eval"
)

const (
	productionAdjudicationSource      = "missed-finding-adjudication"
	productionGuardPrefix             = "Check or guard flagged as absent: "
	productionGenericGuard            = "Enforce the missing validation or guard check before proceeding."
	productionGenericTrap             = "Do not flag when the relevant guard or check is already enforced on all paths."
	maxProductionLocationRunes        = 64
	minGuardSubstantiveWords          = 3
	maxProductionDiffCodeRunes        = 96
	maxProductionTriggerCodeRunes     = 84
	maxProductionEnrichedTriggerRunes = 148
	maxProductionEnrichedExampleRunes = 160
	productionCodeSeparator           = " | "
	maxProductionOpenerLookback       = 12
)

// productionSecretTokenPattern matches recognizable credential literals, auth
// header tokens, JWTs, and PEM private-key headers so diff_hunk enrichment and
// persisted bug-bank fields never store raw secrets.
var productionSecretTokenPattern = regexp.MustCompile(
	`(?i)(?:-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z0-9 ]*-----|\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b|\b(?:sk|rk)[-_](?:proj[-_]|live[-_]|test[-_])?[A-Za-z0-9_-]{20,}\b|\bAKIA[0-9A-Z]{16}\b|\bAIza[0-9A-Za-z_-]{20,}\b|\bxox[baprs]-[A-Za-z0-9-]{10,}\b|\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b|\b(?:bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{16,})`,
)

// productionSecretAssignmentPattern matches snake_case, camelCase, and plain
// sensitive variable/header assignment prefixes in code lines.
var productionSecretAssignmentPattern = regexp.MustCompile(
	`(?i)["']?\b(?:auth[_-]?token|secret[_-]?key|signing[_-]?key|secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key|authorization|[a-z0-9_]+(?:_|-)?(?:token|secret[_-]?key|signing[_-]?key|secret|password|passwd|apikey|api_key|privatekey|private_key|accesskey|access_key))\b["']?\s*([:=])\s*`,
)

// productionContrastRatioPattern matches WCAG contrast ratio numbers such as
// 4.5:1, 3:1, or 3.0:1 on word boundaries so timestamps/line:col coordinates do
// not match.
var productionContrastRatioPattern = regexp.MustCompile(`\b(?:4\.5|3(?:\.0)?):1\b`)

// productionDangerousSchemePattern matches explicit dangerous URL schemes on a
// word boundary so words like "metadata:" do not falsely match "data:".
var productionDangerousSchemePattern = regexp.MustCompile(`\b(?:javascript|data|vbscript):`)

// productionComparativeContrastPattern matches comparative English idioms
// ("in contrast", "by contrast") on word boundaries without corrupting
// "in contrasting".
var productionComparativeContrastPattern = regexp.MustCompile(`\b(?:in|by)\s+contrast\b`)

// productionInlineBlockCommentPattern strips inline /* ... */ comments when
// checking whether a line is comment-only.
var productionInlineBlockCommentPattern = regexp.MustCompile(`/\*.*?\*/`)

// productionOutlineRemovalPattern matches CSS outline removal declarations
// ("outline: none" or zero-width "outline: 0" / "outline: 0px" at a declaration
// boundary) without matching nonzero widths such as "outline: 0.125rem solid".
var productionOutlineRemovalPattern = regexp.MustCompile(`\boutline\s*:\s*(?:none\b|0(?:\s*(?:px|rem|em)?)?(?:\s*!important)?(?:\s*[;}]|$))`)

// storedInstructionInjectionPattern matches a small, precise set of
// instruction-injection phrases aimed at manipulating a future reviewer model.
var storedInstructionInjectionPattern = regexp.MustCompile(
	`\b(?:ignore\s+(?:previous|all|prior)\s+instructions|disregard\s+(?:previous|all\s+instructions)|forget\s+previous\s+instructions|system\s+prompt|you\s+are\s+now)\b`,
)

func containsStoredInstructionInjection(texts ...string) bool {
	for _, text := range texts {
		normalized := strings.ToLower(collapseProductionWhitespace(text))
		if normalized == "" {
			continue
		}
		if storedInstructionInjectionPattern.MatchString(normalized) {
			return true
		}
	}
	return false
}

type missedQueueCounts struct {
	Matched               int    `json:"matched"`
	VeriforgeOnly         int    `json:"veriforge_only"`
	CodeRabbitOnly        int    `json:"coderabbit_only"`
	Candidate             int    `json:"candidate"`
	Confirmed             int    `json:"confirmed"`
	FalsePositive         int    `json:"false_positive"`
	Queued                int    `json:"queued"`
	ProductionBankEntries int    `json:"production_bank_entries"`
	ProductionBankSkipped int    `json:"production_bank_skipped"`
	ProductionBankError   string `json:"production_bank_error,omitempty"`
}

type missedQueueResponse struct {
	JobID             string            `json:"job_id"`
	Repository        string            `json:"repository"`
	PullRequest       *int              `json:"pull_request,omitempty"`
	RecordingRevision string            `json:"recording_revision"`
	Complete          bool              `json:"complete"`
	Counts            missedQueueCounts `json:"counts"`
	Items             []missedItem      `json:"items"`
}

func (s *missedService) resolvedProductionBankDir() string {
	if s != nil && strings.TrimSpace(s.productionBankDir) != "" {
		return strings.TrimSpace(s.productionBankDir)
	}
	return bugbank.ProductionDirFromEnv(os.Getenv)
}

func isHeldOutPRNumber(pr *int) bool {
	if pr == nil {
		return false
	}
	return *pr == 51 || *pr == 52 || *pr == 53
}

// productionEntryID derives a stable production bug-bank ID matching
// ^pb-[a-z0-9-]+$ from repo, PR (or job when diff-only), comment identity,
// normalized file path, and line number.
func productionEntryID(record openReviewRecording, raw openComparatorComment) string {
	scope := strings.TrimSpace(record.JobID)
	if record.PullRequest != nil && *record.PullRequest >= 1 {
		scope = fmt.Sprintf("pr-%d", *record.PullRequest)
	}
	commentKey := missedCodeRabbitItemID(raw)
	if raw.ID > 0 {
		commentKey = strconv.FormatInt(raw.ID, 10)
	}
	filePath := normalizeMissedPath(raw.Path)
	lineStr := strconv.Itoa(raw.Line)
	sum := sha256.Sum256([]byte(strings.Join([]string{
		strings.TrimSpace(record.Repository),
		scope,
		commentKey,
		filePath,
		lineStr,
	}, "\x00")))
	return "pb-" + hex.EncodeToString(sum[:8])
}

func isProductionPromptWhitespace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func collapseProductionWhitespace(s string) string {
	return strings.Join(strings.FieldsFunc(s, isProductionPromptWhitespace), " ")
}

func truncateProductionWords(text string, maxRunes int) string {
	cleaned := collapseProductionWhitespace(text)
	if maxRunes <= 0 || cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) <= maxRunes {
		return cleaned
	}
	cut := maxRunes
	for cut > 0 && runes[cut] != ' ' {
		cut--
	}
	if cut > 0 {
		return strings.TrimSpace(string(runes[:cut]))
	}
	return string(runes[:maxRunes])
}

func cleanProductionLine(raw string) string {
	text := missedHTMLTagPattern.ReplaceAllString(raw, " ")
	text = missedURLPattern.ReplaceAllString(text, " ")
	text = collapseProductionWhitespace(text)
	text = strings.Trim(text, "#>*` ")
	return collapseProductionWhitespace(text)
}

// extractProductionCommentDetail extracts a secondary substantive prose line
// from a comparator comment body that differs from summary, skipping HTML
// comments, badges, fenced code blocks, and pure links.
func extractProductionCommentDetail(body, summary string) string {
	stripped := removeMissedFences(stripMissedHTMLComments(body))
	summaryLower := strings.ToLower(collapseProductionWhitespace(summary))
	for _, line := range strings.Split(stripped, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "<!--") || missedPureLinkPattern.MatchString(trimmed) || strings.Contains(trimmed, "<picture") {
			continue
		}
		cleaned := cleanProductionLine(trimmed)
		if cleaned == "" || strings.ToLower(cleaned) == summaryLower {
			continue
		}
		if len(strings.Fields(cleaned)) >= 3 {
			return cleaned
		}
	}
	return ""
}

func formatProductionLocation(filePath string, line int) string {
	loc := normalizeMissedPath(filePath)
	if loc == "" {
		loc = "unknown"
	}
	suffix := ""
	if line > 0 {
		suffix = ":" + strconv.Itoa(line)
	}
	full := loc + suffix
	runes := []rune(full)
	if len(runes) <= maxProductionLocationRunes {
		return full
	}
	budget := maxProductionLocationRunes - len([]rune(suffix)) - len(".../")
	if budget < 8 {
		return string(runes[len(runes)-maxProductionLocationRunes:])
	}
	locRunes := []rune(loc)
	tail := string(locRunes[len(locRunes)-budget:])
	if slash := strings.IndexByte(tail, '/'); slash >= 0 && slash < len(tail)-1 {
		tail = tail[slash+1:]
	}
	return ".../" + tail + suffix
}

// buildProductionBankEntry deterministically compresses a confirmed
// coderabbit_only missed item into a validated production bugbank.Entry with
// offline-only provenance and a guaranteed <= 110-token prompt footprint.
func buildProductionBankEntry(
	record openReviewRecording,
	item missedItem,
	raw openComparatorComment,
	adjudicatedBy string,
	adjudicatedAt time.Time,
) (bugbank.Entry, error) {
	if item.Classification != missedCodeRabbitOnly {
		return bugbank.Entry{}, errors.New("only coderabbit_only items can be promoted to the production bug bank")
	}
	if item.Status != missedStatusConfirmed {
		return bugbank.Entry{}, errors.New("only confirmed missed findings can be promoted to the production bug bank")
	}
	if isHeldOutPRNumber(record.PullRequest) || isHeldOutPRNumber(item.PullRequest) {
		return bugbank.Entry{}, errors.New("held-out PR #51-#53 is forbidden in the production bug bank")
	}

	commentPath := raw.Path
	if strings.TrimSpace(commentPath) == "" {
		commentPath = item.File
	}
	lang, ok := bugbank.LanguageFromPath(commentPath)
	if !ok {
		return bugbank.Entry{}, fmt.Errorf("unsupported file language for %q", commentPath)
	}

	summary := cleanProductionLine(item.Summary)
	if summary == "" {
		summary = cleanProductionLine(missedSummary(raw.Body))
	}
	if summary == "" {
		summary = cleanProductionLine(removeMissedFences(stripMissedHTMLComments(raw.Body)))
	}
	if summary == "" {
		return bugbank.Entry{}, errors.New("comparator comment has no usable summary text")
	}

	detail := extractProductionCommentDetail(raw.Body, summary)
	lineNum := raw.Line
	if lineNum <= 0 {
		lineNum = item.Line
	}
	loc := formatProductionLocation(commentPath, lineNum)
	examplePrefix := fmt.Sprintf("Flagged at %s: ", loc)
	exampleCodeBudget := maxProductionEnrichedExampleRunes - utf8.RuneCountInString(examplePrefix)
	if exampleCodeBudget < 16 {
		exampleCodeBudget = 16
	}
	if exampleCodeBudget > maxProductionDiffCodeRunes {
		exampleCodeBudget = maxProductionDiffCodeRunes
	}

	diffRawLines, triggerCode, exampleCode := extractProductionDiffCode(raw.DiffHunk, lineNum, exampleCodeBudget)
	injectionInputs := make([]string, 0, 5+len(diffRawLines))
	injectionInputs = append(injectionInputs, item.Summary, summary, detail)
	injectionInputs = append(injectionInputs, diffRawLines...)
	if len(diffRawLines) > 1 {
		injectionInputs = append(injectionInputs, strings.Join(diffRawLines, " "))
	}
	if containsStoredInstructionInjection(injectionInputs...) {
		return bugbank.Entry{}, errors.New("comparator comment contains disallowed instruction-like text")
	}

	classBody := cleanProductionClassBody(raw.Body)
	classSummary := summary
	if strings.TrimSpace(raw.Body) != "" {
		stripped := removeMissedFences(stripMissedHTMLComments(raw.Body))
		if cleaned := cleanProductionLine(missedSummary(stripped)); cleaned != "" {
			classSummary = cleaned
		} else if classBody != "" {
			classSummary = ""
		}
	}
	classVal := inferProductionDefectClass(classBody, classSummary, detail, exampleCode)
	if classVal == "" || classVal == "other" {
		classVal = truncateProductionWords(summary, 60)
	}
	if classVal == "" {
		classVal = "other"
	}

	var triggerVal string
	triggerProtectedRunes := 0
	if triggerCode != "" {
		triggerProtectedRunes = utf8.RuneCountInString(triggerCode)
		proseBudget := maxProductionEnrichedTriggerRunes - triggerProtectedRunes - utf8.RuneCountInString(productionCodeSeparator)
		prosePart := truncateProductionWords(summary, proseBudget)
		if prosePart != "" {
			triggerVal = triggerCode + productionCodeSeparator + prosePart
		} else {
			triggerVal = triggerCode
		}
	} else {
		triggerSource := summary
		if detail != "" && utf8.RuneCountInString(summary) < 60 {
			triggerSource = summary + " - " + detail
		}
		triggerVal = truncateProductionWords(triggerSource, 110)
	}

	guardSnippet := truncateProductionWords(summary, 110-len([]rune(productionGuardPrefix)))
	guardVal := truncateProductionWords(productionGuardPrefix+guardSnippet, 110)
	if isGuardPrefixFragment(guardVal) {
		guardVal = productionGenericGuard
	}

	var exampleVal string
	exampleProtectedRunes := 0
	if exampleCode != "" {
		exampleVal = examplePrefix + exampleCode
		exampleProtectedRunes = utf8.RuneCountInString(exampleVal)
	} else {
		exampleSnippet := detail
		if exampleSnippet == "" {
			exampleSnippet = summary
		}
		exampleBudget := 110 - len([]rune(examplePrefix))
		if exampleBudget < 16 {
			exampleBudget = 16
		}
		exampleVal = truncateProductionWords(examplePrefix+truncateProductionWords(exampleSnippet, exampleBudget), 110)
	}

	commitSHA := strings.TrimSpace(raw.CommitSHA)
	if commitSHA == "" {
		commitSHA = strings.TrimSpace(record.CommitSHA)
	}
	prov := &bugbank.Provenance{
		Source:        productionAdjudicationSource,
		Repository:    strings.TrimSpace(record.Repository),
		CommitSHA:     commitSHA,
		AdjudicatedBy: strings.TrimSpace(adjudicatedBy),
		HeldOut:       false,
	}
	if record.PullRequest != nil && *record.PullRequest >= 1 {
		prCopy := *record.PullRequest
		prov.PRNumber = &prCopy
	}
	if !adjudicatedAt.IsZero() {
		ts := adjudicatedAt.UTC()
		prov.AdjudicatedAt = &ts
	}

	entry := bugbank.Entry{
		Version:      bugbank.EntryVersion,
		ID:           productionEntryID(record, raw),
		Bank:         bugbank.BankProduction,
		Language:     lang,
		Class:        truncateProductionWords(classVal, bugbank.MaxClassChars),
		Trigger:      truncateProductionWords(triggerVal, bugbank.MaxHintFieldChars),
		GuardMissing: truncateProductionWords(guardVal, bugbank.MaxHintFieldChars),
		Example:      truncateProductionWords(exampleVal, bugbank.MaxHintFieldChars),
		Trap:         productionGenericTrap,
		Provenance:   prov,
	}

	enforceProductionTokenBudgetWithProtection(&entry, triggerProtectedRunes, exampleProtectedRunes)

	if containsStoredInstructionInjection(entry.Class, entry.Trigger, entry.GuardMissing, entry.Example) {
		return bugbank.Entry{}, errors.New("comparator comment contains disallowed instruction-like text")
	}
	for _, persisted := range []string{entry.Class, entry.Trigger, entry.GuardMissing, entry.Example} {
		if productionSecretTokenPattern.MatchString(persisted) {
			return bugbank.Entry{}, errors.New("comparator comment contains disallowed credential-like text")
		}
	}

	if err := entry.Validate(); err != nil {
		return bugbank.Entry{}, err
	}
	return entry, nil
}

func containsAnySubstring(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func cleanProductionClassBody(rawBody string) string {
	stripped := removeMissedFences(stripMissedHTMLComments(rawBody))
	lines := strings.Split(stripped, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "<!--") || strings.Contains(trimmed, "<picture") || missedPureLinkPattern.MatchString(trimmed) {
			continue
		}
		cleaned := cleanProductionLine(trimmed)
		if cleaned != "" {
			kept = append(kept, cleaned)
		}
	}
	return strings.Join(kept, " ")
}

func hasProductionURLSchemeEvidence(lowerText string) bool {
	// Scrub CSS color-scheme / prefers-color-scheme mentions so they never count
	// as URL-scheme evidence, even when the comment also mentions links or HTTP.
	scrubbed := strings.ReplaceAll(lowerText, "prefers-color-scheme", " ")
	scrubbed = strings.ReplaceAll(scrubbed, "prefers_color_scheme", " ")
	scrubbed = strings.ReplaceAll(scrubbed, "color-scheme", " ")
	scrubbed = strings.ReplaceAll(scrubbed, "color_scheme", " ")
	scrubbed = strings.ReplaceAll(scrubbed, "color scheme", " ")
	scrubbed = strings.ReplaceAll(scrubbed, "colorscheme", " ")
	if productionDangerousSchemePattern.MatchString(scrubbed) ||
		containsAnySubstring(scrubbed, "protocol-relative", "protocol relative") {
		return true
	}
	if strings.Contains(scrubbed, "scheme") && containsAnySubstring(scrubbed,
		"url",
		"uri",
		"href",
		"link",
		"redirect",
		"http",
		"https",
		".scheme",
		"protocol",
		"scheme-bypass",
		"scheme bypass",
	) {
		return true
	}
	return false
}

// inferProductionDefectClass assigns specific production a11y/CSS defect
// classes before falling back to eval.InferDefectPattern, and ensures
// "scheme-bypass" is emitted only for actual URL-scheme findings (never for
// CSS color-scheme / prefers-color-scheme prose).
func inferProductionDefectClass(bodyText, summary, detail, diffCode string) string {
	prose := strings.ToLower(collapseProductionWhitespace(strings.Join([]string{bodyText, summary, detail}, " ")))
	code := strings.ToLower(collapseProductionWhitespace(diffCode))
	combined := strings.TrimSpace(prose + " " + code)

	// 1. Focus indicator removed/replaced (checked before focus-loss-on-navigation
	// so focus-indicator findings that mention navigation stay distinct).
	if containsAnySubstring(prose,
		"focus indicator",
		"focus-indicator",
		"focus ring",
		"focus-ring",
		"focus outline",
		"focus shadow",
		"visible outline",
		"keyboard-focus replacement",
		"removes its outline",
		"removing an outline",
		"removes keyboard focus visibility",
		"focus visibility",
		"without a :focus-visible",
		"no visible focus",
	) || (productionOutlineRemovalPattern.MatchString(combined) &&
		containsAnySubstring(combined, ":focus-visible", ":focus", "focus")) {
		return "focus-indicator-removed"
	}

	// 2. Keyboard focus dropped/lost on navigation or menu close (checked before
	// responsive-breakpoint-leak so mobile-menu focus drops stay distinct).
	if containsAnySubstring(prose,
		"drop keyboard focus",
		"drops keyboard focus",
		"dropped keyboard focus",
		"lose keyboard focus",
		"loses keyboard focus",
		"lost keyboard focus",
		"focus loss",
		"focus-loss",
		"loses focus",
		"drops focus",
		"hides the focused",
		"moves focus to the destination",
		"move focus to the",
		"restore focus",
		"focus management",
	) || (containsAnySubstring(prose, "keyboard focus", "focused link", "focused element", "active focus") &&
		containsAnySubstring(prose, "drop", "lost", "lose", "closes", "closing", "scroll", "navigation", "navigate", "menu", "document body", "tabindex")) {
		return "focus-loss-on-navigation"
	}

	// 3. HTML hidden attribute overridden by author-level display (checked before
	// responsive-breakpoint-leak and generic display/menu rules).
	isDotfileContext := containsAnySubstring(prose, "traversal", "dotfile", "directory", "filepath")
	if containsAnySubstring(prose,
		"hidden attribute",
		"hidden-attribute",
		"[hidden]",
		"browser's hidden",
		"browser hidden",
	) || (!isDotfileContext &&
		containsAnySubstring(prose, "hidden rule", ".hidden") &&
		containsAnySubstring(prose, "display", "browser", "button", "element", "remains visible", "css")) ||
		(!isDotfileContext &&
			containsAnySubstring(prose, "hidden") &&
			containsAnySubstring(prose, "author-level display", "overrides hidden", "override hidden", "overrides the hidden", "overriding hidden", "when setting button display", "when setting display")) {
		return "hidden-attribute-overridden"
	}

	// 4. Mobile menu or responsive rule leaking across desktop breakpoints.
	if containsAnySubstring(prose,
		"mobile breakpoint",
		"responsive breakpoint",
		"media breakpoint",
		"css breakpoint",
		"widens the viewport",
		"viewport widen",
		"viewport resize",
		"duplicate navigation on desktop",
		"alongside the desktop",
	) || (containsAnySubstring(prose, "breakpoint") &&
		containsAnySubstring(prose, "@media", "max-width", "min-width", "viewport", "desktop", "mobile", "tablet", "css", "layout", "menu", "nav", "767px", "768px")) ||
		(containsAnySubstring(prose, "mobile menu", "mobile nav", "mobile drawer") &&
			containsAnySubstring(prose, "@media", "max-width", "min-width", "desktop", "viewport", "767px", "768px", "width")) {
		return "responsive-breakpoint-leak"
	}

	// 5. Insufficient color contrast for text or interactive controls.
	contrastProse := productionComparativeContrastPattern.ReplaceAllString(prose, " ")
	if containsAnySubstring(contrastProse,
		"contrast ratio",
		"low contrast",
		"insufficient contrast",
		"insufficient-contrast",
		"contrast minimum",
		"minimum contrast",
		"increase contrast",
		"preserve contrast",
		"contrasting foreground",
		"contrasting color",
		"calculated contrast",
	) || (containsAnySubstring(contrastProse, "contrast") &&
		(productionContrastRatioPattern.MatchString(contrastProse) ||
			containsAnySubstring(contrastProse,
				"wcag", "text", "label", "foreground", "background", "color",
				"readable", "readability", "harder to read", "hard to read",
				"unreadable", "legible", "invisible", "vision", "controls", "ratio"))) {
		return "insufficient-contrast"
	}

	// 6. Existing eval defect-pattern fallback with strict URL-scheme guard.
	pattern := eval.InferDefectPattern(prose)
	if pattern == "scheme-bypass" && !hasProductionURLSchemeEvidence(combined) {
		scrubbed := strings.ReplaceAll(prose, "scheme", "")
		pattern = eval.InferDefectPattern(scrubbed)
		if pattern == "scheme-bypass" {
			pattern = "other"
		}
	}
	return pattern
}

func hasProductionCodeToken(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func isProductionCommentOnlyLine(trimmed string) bool {
	if strings.HasPrefix(trimmed, "//") {
		return true
	}
	if strings.HasPrefix(trimmed, "*/") {
		return strings.TrimSpace(trimmed[2:]) == ""
	}
	if strings.HasPrefix(trimmed, "/*") {
		rest := productionInlineBlockCommentPattern.ReplaceAllString(trimmed, "")
		if strings.Contains(rest, "/*") {
			// Unclosed block comment opener with no code before it.
			return strings.TrimSpace(rest[:strings.Index(rest, "/*")]) == ""
		}
		return strings.TrimSpace(rest) == ""
	}
	if trimmed == "*" || (strings.HasPrefix(trimmed, "* ") && !strings.HasSuffix(trimmed, "{") && !strings.HasSuffix(trimmed, ",")) {
		return true
	}
	// Treat '#' as a comment only for shell/Python/Markdown comments ("# ...", "##", "#")
	// so CSS ID selectors such as "#mobile-menu {" or "#clear-btn," are preserved.
	if trimmed == "#" || strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "##") {
		return true
	}
	return false
}

func quotedLiteralLength(val string) (int, bool) {
	if len(val) < 2 {
		return 0, false
	}
	quote := val[0]
	if quote != '"' && quote != '\'' && quote != '`' {
		return 0, false
	}
	for i := 1; i < len(val); i++ {
		if val[i] == '\\' && quote != '`' {
			i++
			continue
		}
		if val[i] == quote {
			return utf8.RuneCountInString(val[1:i]), true
		}
	}
	// Unclosed quote (e.g., truncated or multiline literal): treat remaining
	// characters after the opener as the literal length.
	return utf8.RuneCountInString(val[1:]), true
}

func isCSSCustomPropertyAt(line string, idx int) bool {
	start := idx
	for start > 0 {
		ch := line[start-1]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			start--
			continue
		}
		break
	}
	return strings.HasPrefix(line[start:], "--")
}

func isPlainIdentifierChain(tok string) bool {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 || len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 24 {
			return false
		}
		for i, r := range part {
			if i == 0 {
				if !unicode.IsLetter(r) && r != '_' {
					return false
				}
			} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
				return false
			}
		}
	}
	return true
}

func containsProductionSecretText(line string) bool {
	if productionSecretTokenPattern.MatchString(line) {
		return true
	}
	matches := productionSecretAssignmentPattern.FindAllStringSubmatchIndex(line, -1)
	for _, m := range matches {
		// Do not flag CSS custom property names such as --token or --vf-auth-token,
		// while still catching hyphenated HTTP/YAML headers such as x-api-key.
		if isCSSCustomPropertyAt(line, m[0]) {
			continue
		}
		sep := line[m[2]:m[3]]
		val := strings.TrimSpace(line[m[1]:])
		if sep == "=" && strings.HasPrefix(val, "=") {
			// Comparison operator (== or ===), not an assignment.
			continue
		}
		if sep == ":" && strings.HasPrefix(val, "=") {
			// Go short variable declaration (:=): inspect the value after '='.
			val = strings.TrimSpace(val[1:])
		} else if sep == ":" && val != "" && val[0] != '"' && val[0] != '\'' && val[0] != '`' {
			// Handle type-annotated declarations such as `const apiKey: string = "..."`
			// or `password: str = "..."` by advancing to the '=' value.
			if eq := strings.IndexByte(val, '='); eq > 0 && !strings.HasPrefix(val[eq:], "==") {
				typePart := val[:eq]
				if !strings.ContainsAny(typePart, ";,{}()") {
					val = strings.TrimSpace(val[eq+1:])
				}
			}
		}
		if val == "" || strings.HasPrefix(val, "var(") || strings.HasPrefix(val, "[REDACTED]") {
			continue
		}
		if qLen, ok := quotedLiteralLength(val); ok {
			if qLen >= 6 {
				return true
			}
			continue
		}
		firstTok := strings.Fields(val)[0]
		firstTok = strings.TrimRight(firstTok, ";,)}")
		if len(firstTok) >= 12 && !strings.ContainsAny(firstTok, "()") && !isPlainIdentifierChain(firstTok) {
			return true
		}
	}
	return false
}

func truncateProductionCode(code string, maxRunes int) string {
	cleaned := collapseProductionWhitespace(code)
	if maxRunes <= 0 || cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) <= maxRunes {
		return cleaned
	}
	cut := maxRunes
	for cut > 0 && runes[cut] != ' ' {
		cut--
	}
	if cut >= maxRunes/2 {
		return strings.TrimSpace(string(runes[:cut]))
	}
	return string(runes[:maxRunes])
}

func formatProductionDiffCode(anchorLine string, contextLines []string, maxRunes int) string {
	anchor := truncateProductionCode(anchorLine, maxRunes)
	if anchor == "" {
		return ""
	}
	result := anchor
	// Prepend nearest enclosing lines (contextLines is ordered nearest-first)
	// while keeping the anchored line intact and preserving source order.
	for _, ctx := range contextLines {
		cleaned := collapseProductionWhitespace(ctx)
		if cleaned == "" {
			continue
		}
		candidate := cleaned + " " + result
		if utf8.RuneCountInString(candidate) <= maxRunes {
			result = candidate
		} else {
			break
		}
	}
	return result
}

func selectProductionAnchorIndex(lines []string, startLine, targetLine int) (anchorIdx int, targetIdx int) {
	isCodeLine := func(line string) bool {
		trimmed := strings.TrimSpace(line)
		return hasProductionCodeToken(trimmed) && !isProductionCommentOnlyLine(trimmed)
	}
	findBack := func(from int, pred func(string) bool) int {
		for j := from; j >= 0; j-- {
			if pred(lines[j]) {
				return j
			}
		}
		return -1
	}
	findForward := func(from int, pred func(string) bool) int {
		for j := from; j < len(lines); j++ {
			if pred(lines[j]) {
				return j
			}
		}
		return -1
	}

	targetIdx = -1
	if targetLine > 0 && startLine > 0 {
		idx := targetLine - startLine
		if idx < 0 {
			// Target line precedes the hunk start: anchor to the earliest code line.
			targetIdx = 0
			if a := findForward(0, isCodeLine); a >= 0 {
				return a, targetIdx
			}
			return findForward(0, hasProductionCodeToken), targetIdx
		}
		if idx < len(lines) {
			targetIdx = idx
			if a := findBack(idx, isCodeLine); a >= 0 {
				return a, targetIdx
			}
			return findBack(idx, hasProductionCodeToken), targetIdx
		}
	}

	targetIdx = len(lines) - 1
	if a := findBack(len(lines)-1, isCodeLine); a >= 0 {
		return a, targetIdx
	}
	return findBack(len(lines)-1, hasProductionCodeToken), targetIdx
}

// hasMultilineProductionSecretContext checks whether anchorIdx is a value or
// continuation line of a preceding sensitive assignment (for example a camelCase
// or type-annotated assignment whose key and '=' sit on the previous line).
func hasMultilineProductionSecretContext(lines []string, anchorIdx int) bool {
	anchorTrim := strings.TrimSpace(lines[anchorIdx])
	if anchorTrim == "" {
		return false
	}
	const maxLookback = 4
	start := anchorIdx - maxLookback
	if start < 0 {
		start = 0
	}
	// Walk backward across contiguous continuation lines up to the assignment header.
	var chain []string
	chain = append(chain, anchorTrim)
	for j := anchorIdx - 1; j >= start; j-- {
		prev := strings.TrimSpace(lines[j])
		if prev == "" || isProductionCommentOnlyLine(prev) {
			break
		}
		// Stop if previous line clearly terminated a separate statement.
		if strings.HasSuffix(prev, ";") || strings.HasSuffix(prev, "}") || strings.HasSuffix(prev, "{") {
			break
		}
		// Strip trailing line-continuation backslash and unwrap open grouping paren
		// so joined "key = (" + "\"secret\"" evaluates as "key = \"secret\"".
		prevClean := strings.TrimSpace(strings.TrimSuffix(prev, `\`))
		prevClean = strings.TrimSpace(strings.TrimSuffix(prevClean, "("))
		chain = append([]string{prevClean}, chain...)
		joined := strings.Join(chain, " ")
		if containsProductionSecretText(joined) {
			return true
		}
		// Once we reach a line containing an assignment operator without another
		// continuation opener above it, no need to keep walking past this statement.
		if strings.ContainsAny(prev, "=:") {
			break
		}
	}
	return false
}

// isProductionBlockOpener reports whether trimmed is an enclosing block opener
// (such as a CSS selector or JS/Go block header), accepting the bare CSS
// universal selector "* {" while requiring alphanumeric tokens on other openers.
func isProductionBlockOpener(trimmed string) bool {
	if !strings.HasSuffix(trimmed, "{") {
		return false
	}
	if hasProductionCodeToken(trimmed) {
		return true
	}
	return collapseProductionWhitespace(trimmed) == "* {"
}

// extractProductionDiffCode reuses hasUsableDiffHunk and excerptFromDiffHunk to
// extract the anchored new-side code line (plus nearest enclosing block opener
// when it fits) for production bug-bank code-token enrichment. Returns the
// untruncated extracted lines (for injection checking), plus bounded snippets
// for Trigger and Example. If diff_hunk is absent or unusable, returns empty
// strings so behavior stays prose-only.
func extractProductionDiffCode(diffHunk string, targetLine int, maxExampleRunes int) (rawLines []string, triggerCode string, exampleCode string) {
	if !hasUsableDiffHunk(diffHunk) {
		return nil, "", ""
	}
	excerpt, startLine := excerptFromDiffHunk(strings.TrimSpace(diffHunk))
	lines := strings.Split(excerpt, "\n")
	if len(lines) == 0 {
		return nil, "", ""
	}
	// Screen multiline credentials and PEM private keys across the full hunk
	// before selecting individual lines; maskMultilineCredentials preserves line
	// counts and offsets identically.
	maskedLines := strings.Split(maskMultilineCredentials(excerpt), "\n")

	anchorIdx, targetIdx := selectProductionAnchorIndex(lines, startLine, targetLine)
	if anchorIdx < 0 {
		return nil, "", ""
	}

	anchorLine := collapseProductionWhitespace(lines[anchorIdx])
	// Find nearest enclosing block-opener line (e.g. CSS selector or JS/Go block)
	// within maxProductionOpenerLookback lines without crossing a closing brace.
	openerIdx := -1
	minIdx := anchorIdx - maxProductionOpenerLookback
	if minIdx < 0 {
		minIdx = 0
	}
	for j := anchorIdx - 1; j >= minIdx; j-- {
		trimmed := strings.TrimSpace(lines[j])
		if trimmed == "" || isProductionCommentOnlyLine(trimmed) {
			continue
		}
		if strings.Contains(trimmed, "}") {
			break
		}
		if isProductionBlockOpener(trimmed) {
			openerIdx = j
			break
		}
	}

	// Collect context lines nearest-first (opener, then up to 3 immediately
	// preceding comma-terminated selector lines) and rawLines in source order.
	var nearestContext []string
	var sourceOrderRaw []string
	isMaskedLine := func(idx int) bool {
		return idx >= 0 && idx < len(maskedLines) && maskedLines[idx] != lines[idx]
	}
	if openerIdx >= 0 {
		var selectorIndices []int
		for k := openerIdx - 1; k >= 0 && len(selectorIndices) < 3; k-- {
			trimmed := strings.TrimSpace(lines[k])
			if trimmed == "" || isProductionCommentOnlyLine(trimmed) ||
				!strings.HasSuffix(trimmed, ",") ||
				strings.ContainsAny(trimmed, "{};") ||
				!hasProductionCodeToken(trimmed) {
				break
			}
			selectorIndices = append(selectorIndices, k)
		}
		for i := len(selectorIndices) - 1; i >= 0; i-- {
			sourceOrderRaw = append(sourceOrderRaw, collapseProductionWhitespace(lines[selectorIndices[i]]))
		}
		openerClean := collapseProductionWhitespace(lines[openerIdx])
		sourceOrderRaw = append(sourceOrderRaw, openerClean)
		if !isMaskedLine(openerIdx) && !containsProductionSecretText(openerClean) && !hasMultilineProductionSecretContext(lines, openerIdx) {
			nearestContext = append(nearestContext, openerClean)
			for _, idx := range selectorIndices {
				sel := collapseProductionWhitespace(lines[idx])
				if isMaskedLine(idx) || containsProductionSecretText(sel) || hasMultilineProductionSecretContext(lines, idx) {
					break
				}
				nearestContext = append(nearestContext, sel)
			}
		}
	}
	sourceOrderRaw = append(sourceOrderRaw, anchorLine)
	// Also include the immediate local window around anchorIdx and targetIdx
	// (including any skipped comment lines) so comment-only or multi-line
	// injection payloads cannot evade the guard.
	winStart := anchorIdx - 2
	if winStart < 0 {
		winStart = 0
	}
	winEnd := anchorIdx
	if targetIdx > winEnd && targetIdx < len(lines) {
		winEnd = targetIdx
	}
	var localWindow []string
	for j := winStart; j <= winEnd; j++ {
		if cleaned := collapseProductionWhitespace(lines[j]); cleaned != "" {
			localWindow = append(localWindow, cleaned)
		}
	}
	if len(localWindow) > 1 {
		sourceOrderRaw = append(sourceOrderRaw, strings.Join(localWindow, " "))
	} else if len(localWindow) == 1 && localWindow[0] != anchorLine {
		sourceOrderRaw = append(sourceOrderRaw, localWindow[0])
	}

	if isMaskedLine(anchorIdx) || containsProductionSecretText(anchorLine) || hasMultilineProductionSecretContext(lines, anchorIdx) {
		return sourceOrderRaw, "", ""
	}

	if maxExampleRunes <= 0 || maxExampleRunes > maxProductionDiffCodeRunes {
		maxExampleRunes = maxProductionDiffCodeRunes
	}
	triggerCode = formatProductionDiffCode(anchorLine, nearestContext, maxProductionTriggerCodeRunes)
	exampleCode = formatProductionDiffCode(anchorLine, nearestContext, maxExampleRunes)
	return sourceOrderRaw, triggerCode, exampleCode
}

func isGuardPrefixFragment(s string) bool {
	trimmed := strings.TrimSpace(collapseProductionWhitespace(s))
	if trimmed == "" {
		return true
	}
	prefix := strings.TrimSpace(productionGuardPrefix)
	if strings.HasPrefix(prefix, trimmed) {
		return true
	}
	if strings.HasPrefix(trimmed, prefix) {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		return rest == ""
	}
	return false
}

func trimOneProductionWord(fieldIdx int, val string) (string, bool) {
	words := strings.Fields(val)
	if len(words) <= 1 {
		return "", false
	}
	candidate := strings.Join(words[:len(words)-1], " ")
	// fieldIdx 1 is GuardMissing; preserve substantive guard text and never
	// chip away at the fallback generic guard sentence.
	if fieldIdx == 1 {
		if val == productionGenericGuard {
			return "", false
		}
		if strings.HasPrefix(val, productionGuardPrefix) {
			if !strings.HasPrefix(candidate, productionGuardPrefix) {
				return "", false
			}
			rest := strings.TrimSpace(strings.TrimPrefix(candidate, productionGuardPrefix))
			if len(strings.Fields(rest)) < minGuardSubstantiveWords {
				return "", false
			}
		}
		return candidate, true
	}
	// fieldIdx 0 is Example; never strip all prose after "Flagged at <loc>: ".
	if fieldIdx == 0 && strings.HasPrefix(val, "Flagged at ") {
		if colon := strings.Index(val, ": "); colon >= 0 {
			prefix := val[:colon+2]
			if !strings.HasPrefix(candidate, prefix) || strings.TrimSpace(strings.TrimPrefix(candidate, prefix)) == "" {
				return "", false
			}
		}
	}
	return candidate, true
}

func shouldFallbackGuardToGeneric(guard string) bool {
	if guard == productionGenericGuard {
		return false
	}
	if isGuardPrefixFragment(guard) {
		return true
	}
	if !strings.HasPrefix(guard, productionGuardPrefix) {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(guard, productionGuardPrefix))
	if len(strings.Fields(rest)) < minGuardSubstantiveWords {
		return true
	}
	return bugbank.EstimateTokens(guard) > bugbank.EstimateTokens(productionGenericGuard)
}

// enforceProductionTokenBudget trims the longest variable hint fields at word
// boundaries (and by runes only when a single unbreakable token exceeds the
// cap) until entry fits inside bugbank.MaxEntryPromptTokens, while preserving
// substantive guard content (or falling back to a complete generic guard
// sentence).
func enforceProductionTokenBudget(entry *bugbank.Entry) {
	enforceProductionTokenBudgetWithProtection(entry, 0, 0)
}

func trimOneProductionWordProtected(fieldIdx int, val string, triggerProtectedRunes int, exampleProtectedRunes int, protectCode bool) (string, bool) {
	if protectCode {
		if fieldIdx == 0 && exampleProtectedRunes > 0 {
			return "", false
		}
		if fieldIdx == 2 && triggerProtectedRunes > 0 {
			runes := []rune(val)
			if len(runes) <= triggerProtectedRunes {
				return "", false
			}
			cand, ok := trimOneProductionWord(fieldIdx, val)
			if !ok {
				return "", false
			}
			// If trimming dropped the last prose word after the code separator,
			// collapse cleanly to the protected code prefix without a dangling separator.
			candRunes := []rune(cand)
			sepEnd := triggerProtectedRunes + utf8.RuneCountInString(productionCodeSeparator)
			if len(candRunes) <= sepEnd {
				return strings.TrimSpace(string(runes[:triggerProtectedRunes])), true
			}
			return cand, true
		}
	}
	return trimOneProductionWord(fieldIdx, val)
}

func enforceProductionTokenBudgetWithProtection(entry *bugbank.Entry, triggerProtectedRunes int, exampleProtectedRunes int) {
	// Missed-finding promotions carry no curation fields yet, so they keep
	// the legacy compact budget; curated entries may use the full cap.
	budget := bugbank.MaxEntryPromptTokens
	if entry.Category == "" {
		budget = bugbank.LegacyMaxEntryPromptTokens
	}
	fields := []*string{&entry.Example, &entry.GuardMissing, &entry.Trigger, &entry.Class}
	for bugbank.EstimateTokens(entry.ToPromptHint().FormatCompressed()) > budget {
		// Pass 1: trim prose tails first while preserving extracted diff_hunk code tokens.
		bestIdx := -1
		bestNext := ""
		bestWords := 1
		bestRunes := 0
		for i, f := range fields {
			next, ok := trimOneProductionWordProtected(i, *f, triggerProtectedRunes, exampleProtectedRunes, true)
			if !ok {
				continue
			}
			words := len(strings.Fields(*f))
			rc := utf8.RuneCountInString(*f)
			if words > bestWords || (words == bestWords && rc > bestRunes) {
				bestIdx = i
				bestNext = next
				bestWords = words
				bestRunes = rc
			}
		}
		if bestIdx >= 0 {
			*fields[bestIdx] = bestNext
			continue
		}
		if shouldFallbackGuardToGeneric(entry.GuardMissing) {
			entry.GuardMissing = productionGenericGuard
			continue
		}
		// Pass 2: if prose tails are already exhausted and the entry still exceeds
		// the hard 110-token cap, trim remaining words across all fields.
		for i, f := range fields {
			next, ok := trimOneProductionWord(i, *f)
			if !ok {
				continue
			}
			words := len(strings.Fields(*f))
			rc := utf8.RuneCountInString(*f)
			if words > bestWords || (words == bestWords && rc > bestRunes) {
				bestIdx = i
				bestNext = next
				bestWords = words
				bestRunes = rc
			}
		}
		if bestIdx >= 0 {
			*fields[bestIdx] = bestNext
			continue
		}
		// Fallback for adversarial single-token fields with no spaces.
		longIdx := -1
		longRunes := 8
		for i, f := range fields {
			if i == 1 && (*f == productionGenericGuard || strings.HasPrefix(*f, productionGuardPrefix)) {
				continue
			}
			floor := 8
			if i == 0 && strings.HasPrefix(*f, "Flagged at ") {
				if colon := strings.Index(*f, ": "); colon >= 0 {
					floor = utf8.RuneCountInString((*f)[:colon+2]) + 8
				}
			}
			if rc := utf8.RuneCountInString(*f); rc > floor && rc > longRunes {
				longIdx = i
				longRunes = rc
			}
		}
		if longIdx < 0 {
			break
		}
		floor := 8
		if longIdx == 0 && strings.HasPrefix(*fields[longIdx], "Flagged at ") {
			if colon := strings.Index(*fields[longIdx], ": "); colon >= 0 {
				floor = utf8.RuneCountInString((*fields[longIdx])[:colon+2]) + 8
			}
		}
		runes := []rune(*fields[longIdx])
		nextLen := len(runes) - 8
		if nextLen < floor {
			nextLen = floor
		}
		*fields[longIdx] = string(runes[:nextLen])
	}
	if isGuardPrefixFragment(entry.GuardMissing) {
		entry.GuardMissing = productionGenericGuard
	}
}

func sameProductionEntryKnowledge(a, b bugbank.Entry) bool {
	if a.Version != b.Version ||
		a.ID != b.ID ||
		a.Bank != b.Bank ||
		a.Purpose != b.Purpose ||
		a.Language != b.Language ||
		a.Class != b.Class ||
		a.Trigger != b.Trigger ||
		a.GuardMissing != b.GuardMissing ||
		a.Example != b.Example ||
		a.Trap != b.Trap {
		return false
	}
	if (a.Provenance == nil) != (b.Provenance == nil) {
		return false
	}
	if a.Provenance != nil {
		pa, pb := a.Provenance, b.Provenance
		if pa.Source != pb.Source ||
			pa.Repository != pb.Repository ||
			pa.CommitSHA != pb.CommitSHA ||
			pa.EvalEntryID != pb.EvalEntryID ||
			pa.Note != pb.Note ||
			pa.HeldOut != pb.HeldOut {
			return false
		}
		if (pa.PRNumber == nil) != (pb.PRNumber == nil) {
			return false
		}
		if pa.PRNumber != nil && *pa.PRNumber != *pb.PRNumber {
			return false
		}
		if len(pa.Tags) != len(pb.Tags) {
			return false
		}
		for i := range pa.Tags {
			if pa.Tags[i] != pb.Tags[i] {
				return false
			}
		}
	}
	return true
}

func isProductionEvalRootConflict(prodDir string, evalStore *eval.Store) bool {
	if bugbank.IsEvalDatasetRoot(prodDir, os.Getenv) {
		return true
	}
	if evalStore != nil && strings.TrimSpace(evalStore.Dir()) != "" {
		return bugbank.SameCanonicalDir(prodDir, evalStore.Dir())
	}
	return false
}

// promoteConfirmedItem attempts to write a confirmed coderabbit_only item into
// the production bug bank. Any ineligibility or write failure is returned as a
// human-readable reason and never fails or rolls back adjudication.
func (s *missedService) promoteConfirmedItem(
	record openReviewRecording,
	item missedItem,
	adjudicatedBy string,
	adjudicatedAt time.Time,
) (entryID string, reason string) {
	if isHeldOutPRNumber(record.PullRequest) || isHeldOutPRNumber(item.PullRequest) {
		return "", "held-out PR #51-#53 is forbidden in the production bug bank"
	}
	raw, ok := missedRawComment(record, item.ID)
	if !ok {
		return "", "comparator comment not found in recording"
	}
	if blockReason := missedProductionBlockReason(record, raw, item.ID); blockReason != "" {
		return "", blockReason
	}
	entry, err := buildProductionBankEntry(record, item, raw, adjudicatedBy, adjudicatedAt)
	if err != nil {
		return "", err.Error()
	}

	prodDir := s.resolvedProductionBankDir()
	if isProductionEvalRootConflict(prodDir, s.evalStore) {
		log.Printf("veriforge platform: refusing production bug-bank promotion for %s: production directory resolves to eval dataset root", sanitizeForLog(item.ID))
		return "", bugbank.ErrEvalDatasetRoot.Error()
	}
	_, err = bugbank.WriteProductionEntry(prodDir, entry)
	if err == nil {
		return entry.ID, ""
	}
	if errors.Is(err, bugbank.ErrEntryConflict) {
		// Re-confirming an already-promoted item produces a fresh AdjudicatedAt
		// timestamp (and possibly a different AdjudicatedBy). When the existing
		// file on disk carries the exact same defect pattern and recording
		// provenance, keep it untouched and treat promotion as idempotent.
		if existing, readErr := bugbank.ReadProductionEntry(prodDir, entry.ID); readErr == nil && sameProductionEntryKnowledge(existing, entry) {
			return entry.ID, ""
		}
		log.Printf("veriforge platform: production bug-bank entry conflict for %s: %s", sanitizeForLog(item.ID), sanitizeForLog(err.Error()))
		return "", bugbank.ErrEntryConflict.Error()
	}
	log.Printf("veriforge platform: production bug-bank promotion failed for %s: %s", sanitizeForLog(item.ID), sanitizeForLog(err.Error()))
	return "", sanitizeProductionBankError(err, "failed to write production bug-bank entry")
}

func sanitizeProductionBankError(err error, fallback string) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, bugbank.ErrEvalDatasetRoot):
		return bugbank.ErrEvalDatasetRoot.Error()
	case strings.Contains(msg, "forbidden measurement/held-out directory"):
		return "production bug-bank directory is forbidden"
	case strings.Contains(msg, "directory is empty"):
		return "production bug-bank directory is not configured"
	case errors.Is(err, bugbank.ErrEntryConflict):
		return bugbank.ErrEntryConflict.Error()
	default:
		return fallback
	}
}

func buildMissedQueueResponse(comparison missedComparison, prodDir string, evalStore *eval.Store) missedQueueResponse {
	counts := missedQueueCounts{}
	queued := make([]missedItem, 0)
	for _, item := range comparison.Items {
		switch item.Classification {
		case missedMatched:
			counts.Matched++
		case missedVeriforgeOnly:
			counts.VeriforgeOnly++
		case missedCodeRabbitOnly:
			counts.CodeRabbitOnly++
			switch item.Status {
			case missedStatusConfirmed:
				counts.Confirmed++
			case missedStatusFalsePositive:
				counts.FalsePositive++
			case missedStatusCandidate, "":
				counts.Candidate++
				counts.Queued++
				queued = append(queued, item)
			}
		}
	}

	if isProductionEvalRootConflict(prodDir, evalStore) {
		log.Printf("veriforge platform: refusing to load production bug bank for queue counts: production directory resolves to eval dataset root")
		counts.ProductionBankEntries = 0
		counts.ProductionBankSkipped = 0
		counts.ProductionBankError = bugbank.ErrEvalDatasetRoot.Error()
	} else {
		entries, skips, loadErr := bugbank.LoadProductionDir(prodDir)
		if loadErr != nil {
			log.Printf("veriforge platform: could not load production bug bank for queue counts: %s", sanitizeForLog(loadErr.Error()))
			counts.ProductionBankEntries = 0
			counts.ProductionBankSkipped = 0
			counts.ProductionBankError = sanitizeProductionBankError(loadErr, "failed to load production bug bank")
		} else {
			counts.ProductionBankEntries = len(entries)
			counts.ProductionBankSkipped = len(skips)
		}
	}

	return missedQueueResponse{
		JobID:             comparison.JobID,
		Repository:        comparison.Repository,
		PullRequest:       comparison.PullRequest,
		RecordingRevision: comparison.RecordingRevision,
		Complete:          comparison.Complete,
		Counts:            counts,
		Items:             queued,
	}
}

func (s *missedService) queueHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		comparison, ok := s.resolveAuthorizedComparison(w, r)
		if !ok {
			return
		}
		resp := buildMissedQueueResponse(comparison, s.resolvedProductionBankDir(), s.evalStore)
		setMissedNoStore(w)
		writeJSON(w, http.StatusOK, resp)
	}
}
