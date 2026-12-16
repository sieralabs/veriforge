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
	productionAdjudicationSource = "missed-finding-adjudication"
	productionGuardPrefix        = "Check or guard flagged as absent: "
	productionGenericGuard       = "Enforce the missing validation or guard check before proceeding."
	productionGenericTrap        = "Do not flag when the relevant guard or check is already enforced on all paths."
	maxProductionLocationRunes   = 64
	minGuardSubstantiveWords     = 3
)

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
	if containsStoredInstructionInjection(item.Summary, summary, detail) {
		return bugbank.Entry{}, errors.New("comparator comment contains disallowed instruction-like text")
	}

	classVal := eval.InferDefectPattern(raw.Body + " " + summary)
	if classVal == "" || classVal == "other" {
		classVal = truncateProductionWords(summary, 60)
	}
	if classVal == "" {
		classVal = "other"
	}

	triggerSource := summary
	if detail != "" && utf8.RuneCountInString(summary) < 60 {
		triggerSource = summary + " - " + detail
	}
	triggerVal := truncateProductionWords(triggerSource, 110)

	guardSnippet := truncateProductionWords(summary, 110-len([]rune(productionGuardPrefix)))
	guardVal := truncateProductionWords(productionGuardPrefix+guardSnippet, 110)
	if isGuardPrefixFragment(guardVal) {
		guardVal = productionGenericGuard
	}

	lineNum := raw.Line
	if lineNum <= 0 {
		lineNum = item.Line
	}
	loc := formatProductionLocation(commentPath, lineNum)
	examplePrefix := fmt.Sprintf("Flagged at %s: ", loc)
	exampleSnippet := detail
	if exampleSnippet == "" {
		exampleSnippet = summary
	}
	exampleBudget := 110 - len([]rune(examplePrefix))
	if exampleBudget < 16 {
		exampleBudget = 16
	}
	exampleVal := truncateProductionWords(examplePrefix+truncateProductionWords(exampleSnippet, exampleBudget), 110)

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

	enforceProductionTokenBudget(&entry)

	if err := entry.Validate(); err != nil {
		return bugbank.Entry{}, err
	}
	return entry, nil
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
	fields := []*string{&entry.Example, &entry.GuardMissing, &entry.Trigger, &entry.Class}
	for bugbank.EstimateTokens(entry.ToPromptHint().FormatCompressed()) > bugbank.MaxEntryPromptTokens {
		bestIdx := -1
		bestNext := ""
		bestWords := 1
		bestRunes := 0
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
		if shouldFallbackGuardToGeneric(entry.GuardMissing) {
			entry.GuardMissing = productionGenericGuard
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
