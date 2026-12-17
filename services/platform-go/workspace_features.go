package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	userFeaturesStorageVersion  = 1
	maxTriageItems              = 200
	maxSuppressedReviewJobIDs   = 500
	maxTriageTitleRunes         = 160
	maxTriageAssigneeRunes      = 64
	maxTriageNotesRunes         = 500
	maxAutomationRules          = 50
	maxAutomationRuns           = 100
	maxAutomationNameRunes      = 100
	maxAutomationRepoPatternLen = 120
	maxRepoPatternWildcards     = 4
	maxSlackDeliveries          = 50
	maxSlackChannelNameRunes    = 64
	maxSlackWebhookURLLen       = 256
	maxSlackResponseBodyBytes   = int64(16 << 10) // 16 KiB
	slackHTTPTimeout            = 10 * time.Second
	maxAnalyticsTopRepos        = 10
)

var (
	slackWebhookPathPattern   = regexp.MustCompile(`^/services/[A-Za-z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]+$`)
	repoPatternSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9_.*-]+$`)

	errTriageNotFound       = errors.New("triage item not found")
	errTriageLimit          = errors.New("triage item limit reached")
	errAutomationNotFound   = errors.New("automation rule not found")
	errAutomationLimit      = errors.New("automation rule limit reached")
	errSlackNotConnected    = errors.New("slack webhook is not connected")
	errSlackWebhookRequired = errors.New("webhook_url is required when connecting slack")
	errSlackWebhookInvalid  = errors.New("webhook_url must be a valid https://hooks.slack.com/services/... URL")
)

// Triage types

type TriageItem struct {
	ID             string    `json:"id"`
	Title          string    `json:"title"`
	Repository     string    `json:"repository"`
	PullRequest    *int      `json:"pull_request,omitempty"`
	PullRequestURL string    `json:"pull_request_url,omitempty"`
	JobID          string    `json:"job_id,omitempty"`
	Severity       string    `json:"severity"`
	Priority       string    `json:"priority"`
	Status         string    `json:"status"`
	Assignee       string    `json:"assignee,omitempty"`
	Notes          string    `json:"notes,omitempty"`
	Source         string    `json:"source"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type TriageSummary struct {
	Open         int `json:"open"`
	InProgress   int `json:"in_progress"`
	Resolved     int `json:"resolved"`
	Dismissed    int `json:"dismissed"`
	HighPriority int `json:"high_priority"`
}

type TriageListResponse struct {
	Items   []TriageItem  `json:"items"`
	Summary TriageSummary `json:"summary"`
}

// Automation types

type AutomationRule struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Trigger     string     `json:"trigger"`
	RepoPattern string     `json:"repo_pattern"`
	Action      string     `json:"action"`
	SeverityMin string     `json:"severity_min"`
	Enabled     bool       `json:"enabled"`
	RunCount    int        `json:"run_count"`
	LastRunAt   *time.Time `json:"last_run_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

type AutomationRun struct {
	ID           string    `json:"id"`
	RuleID       string    `json:"rule_id"`
	RuleName     string    `json:"rule_name"`
	Trigger      string    `json:"trigger"`
	Status       string    `json:"status"`
	MatchedCount int       `json:"matched_count"`
	Summary      string    `json:"summary"`
	ExecutedAt   time.Time `json:"executed_at"`
}

type AutomationsListResponse struct {
	Rules []AutomationRule `json:"rules"`
	Runs  []AutomationRun  `json:"runs"`
}

// Slack Bot types

type SlackEventsConfig struct {
	HighCriticalFindings bool `json:"high_critical_findings"`
	ReviewCompleted      bool `json:"review_completed"`
	TriageEscalations    bool `json:"triage_escalations"`
	DailyDigest          bool `json:"daily_digest"`
}

type SlackDelivery struct {
	ID         string    `json:"id"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	HTTPStatus int       `json:"http_status"`
	LatencyMs  int64     `json:"latency_ms"`
	Message    string    `json:"message"`
	SentAt     time.Time `json:"sent_at"`
}

// SlackConfigView is the public JSON view for Slack settings.
// Raw webhook URLs are intentionally excluded from this struct.
type SlackConfigView struct {
	Connected        bool              `json:"connected"`
	ChannelName      string            `json:"channel_name"`
	WebhookURLMasked string            `json:"webhook_url_masked"`
	MinSeverity      string            `json:"min_severity"`
	Events           SlackEventsConfig `json:"events"`
	UpdatedAt        *time.Time        `json:"updated_at,omitempty"`
	Deliveries       []SlackDelivery   `json:"deliveries"`
}

type slackConfigRecord struct {
	ChannelName string            `json:"channel_name"`
	WebhookURL  string            `json:"webhook_url,omitempty"`
	MinSeverity string            `json:"min_severity"`
	Events      SlackEventsConfig `json:"events"`
	UpdatedAt   *time.Time        `json:"updated_at,omitempty"`
	Deliveries  []SlackDelivery   `json:"deliveries"`
}

// Analytics types

type AnalyticsKPIs struct {
	TotalReviews         int `json:"total_reviews"`
	CompletedReviews     int `json:"completed_reviews"`
	TotalFindings        int `json:"total_findings"`
	HighCriticalFindings int `json:"high_critical_findings"`
	CitationsVerified    int `json:"citations_verified"`
	VerificationRatePct  int `json:"verification_rate_pct"`
	TriageResolvedCount  int `json:"triage_resolved_count"`
	ActiveAutomations    int `json:"active_automations"`
	TrackedRepos         int `json:"tracked_repos"`
}

type AnalyticsDailyPoint struct {
	Date         string `json:"date"`
	Reviews      int    `json:"reviews"`
	Findings     int    `json:"findings"`
	HighCritical int    `json:"high_critical"`
}

type AnalyticsRepositoryStat struct {
	Repository   string `json:"repository"`
	Reviews      int    `json:"reviews"`
	Findings     int    `json:"findings"`
	HighCritical int    `json:"high_critical"`
}

type AnalyticsSeverityBreakdown struct {
	HighCritical int `json:"high_critical"`
	Standard     int `json:"standard"`
}

type AnalyticsTriageBreakdown struct {
	Open       int `json:"open"`
	InProgress int `json:"in_progress"`
	Resolved   int `json:"resolved"`
	Dismissed  int `json:"dismissed"`
}

type AnalyticsResponse struct {
	WindowDays        int                        `json:"window_days"`
	KPIs              AnalyticsKPIs              `json:"kpis"`
	DailySeries       []AnalyticsDailyPoint      `json:"daily_series"`
	TopRepositories   []AnalyticsRepositoryStat  `json:"top_repositories"`
	SeverityBreakdown AnalyticsSeverityBreakdown `json:"severity_breakdown"`
	TriageBreakdown   AnalyticsTriageBreakdown   `json:"triage_breakdown"`
}

// Per-tenant persisted feature record stored at tenants/<user_id>/features.json.
type userFeaturesRecord struct {
	Version                int               `json:"version"`
	UserID                 string            `json:"user_id"`
	TriageItems            []TriageItem      `json:"triage_items"`
	SuppressedReviewJobIDs []string          `json:"suppressed_review_job_ids,omitempty"`
	AutomationRules        []AutomationRule  `json:"automation_rules"`
	AutomationRuns         []AutomationRun   `json:"automation_runs"`
	Slack                  slackConfigRecord `json:"slack"`
}

func defaultSlackEventsConfig() SlackEventsConfig {
	return SlackEventsConfig{
		HighCriticalFindings: true,
		ReviewCompleted:      true,
		TriageEscalations:    true,
		DailyDigest:          false,
	}
}

func defaultSlackConfigRecord() slackConfigRecord {
	return slackConfigRecord{
		ChannelName: "",
		WebhookURL:  "",
		MinSeverity: "high",
		Events:      defaultSlackEventsConfig(),
		Deliveries:  []SlackDelivery{},
	}
}

func newEmptyUserFeaturesRecord(userID string) *userFeaturesRecord {
	return &userFeaturesRecord{
		Version:                userFeaturesStorageVersion,
		UserID:                 userID,
		TriageItems:            []TriageItem{},
		SuppressedReviewJobIDs: []string{},
		AutomationRules:        []AutomationRule{},
		AutomationRuns:         []AutomationRun{},
		Slack:                  defaultSlackConfigRecord(),
	}
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneTriageItem(in TriageItem) TriageItem {
	out := in
	out.PullRequest = cloneIntPtr(in.PullRequest)
	return out
}

func cloneAutomationRule(in AutomationRule) AutomationRule {
	out := in
	out.LastRunAt = cloneTimePtr(in.LastRunAt)
	return out
}

func cloneUserFeaturesRecord(in *userFeaturesRecord) *userFeaturesRecord {
	if in == nil {
		return nil
	}
	out := &userFeaturesRecord{
		Version:                in.Version,
		UserID:                 in.UserID,
		TriageItems:            make([]TriageItem, len(in.TriageItems)),
		SuppressedReviewJobIDs: make([]string, len(in.SuppressedReviewJobIDs)),
		AutomationRules:        make([]AutomationRule, len(in.AutomationRules)),
		AutomationRuns:         make([]AutomationRun, len(in.AutomationRuns)),
		Slack: slackConfigRecord{
			ChannelName: in.Slack.ChannelName,
			WebhookURL:  in.Slack.WebhookURL,
			MinSeverity: in.Slack.MinSeverity,
			Events:      in.Slack.Events,
			UpdatedAt:   cloneTimePtr(in.Slack.UpdatedAt),
			Deliveries:  make([]SlackDelivery, len(in.Slack.Deliveries)),
		},
	}
	for i, item := range in.TriageItems {
		out.TriageItems[i] = cloneTriageItem(item)
	}
	copy(out.SuppressedReviewJobIDs, in.SuppressedReviewJobIDs)
	for i, rule := range in.AutomationRules {
		out.AutomationRules[i] = cloneAutomationRule(rule)
	}
	copy(out.AutomationRuns, in.AutomationRuns)
	copy(out.Slack.Deliveries, in.Slack.Deliveries)
	return out
}

func (r slackConfigRecord) toView() SlackConfigView {
	deliveries := make([]SlackDelivery, len(r.Deliveries))
	copy(deliveries, r.Deliveries)
	minSev := r.MinSeverity
	if !validSeverityThreshold(minSev) {
		minSev = "high"
	}
	connected := strings.TrimSpace(r.WebhookURL) != ""
	masked := ""
	if connected {
		masked = maskSlackWebhookURL(r.WebhookURL)
	}
	return SlackConfigView{
		Connected:        connected,
		ChannelName:      r.ChannelName,
		WebhookURLMasked: masked,
		MinSeverity:      minSev,
		Events:           r.Events,
		UpdatedAt:        cloneTimePtr(r.UpdatedAt),
		Deliveries:       deliveries,
	}
}

// Persistence helpers on userAccountStore

func pathWithinBaseDir(baseDir, candidate string) bool {
	rel, err := filepath.Rel(baseDir, candidate)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func (s *userAccountStore) tenantFeaturesPath(userID string) (string, error) {
	if err := validateUserID(userID); err != nil {
		return "", err
	}
	if s.dir == "" {
		return "", nil
	}
	tenantsRoot := filepath.Join(s.dir, "tenants")
	tenantDir := filepath.Join(tenantsRoot, userID)
	target := filepath.Join(tenantDir, "features.json")
	if !pathWithinBaseDir(tenantsRoot, target) {
		return "", errInvalidUserID
	}

	resolvedRoot, err := filepath.EvalSymlinks(tenantsRoot)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("resolve tenants root: %w", err)
		}
		resolvedRoot, err = filepath.Abs(tenantsRoot)
		if err != nil {
			return "", err
		}
	}

	if _, lstatErr := os.Lstat(tenantDir); lstatErr == nil {
		resolvedTenantDir, err := filepath.EvalSymlinks(tenantDir)
		if err != nil || !pathWithinBaseDir(resolvedRoot, resolvedTenantDir) {
			return "", errInvalidUserID
		}
		resolvedTargetPath := filepath.Join(resolvedTenantDir, "features.json")
		if _, targetLstatErr := os.Lstat(resolvedTargetPath); targetLstatErr == nil {
			resolvedTarget, err := filepath.EvalSymlinks(resolvedTargetPath)
			if err != nil || !pathWithinBaseDir(resolvedRoot, resolvedTarget) {
				return "", errInvalidUserID
			}
			return resolvedTarget, nil
		} else if !errors.Is(targetLstatErr, os.ErrNotExist) {
			return "", targetLstatErr
		}
		return resolvedTargetPath, nil
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return "", lstatErr
	}

	return filepath.Join(resolvedRoot, userID, "features.json"), nil
}

func normalizeFeaturesRecordLocked(userID string, rec *userFeaturesRecord) {
	rec.Version = userFeaturesStorageVersion
	rec.UserID = userID
	if rec.TriageItems == nil {
		rec.TriageItems = []TriageItem{}
	}
	if rec.SuppressedReviewJobIDs == nil {
		rec.SuppressedReviewJobIDs = []string{}
	}
	if rec.AutomationRules == nil {
		rec.AutomationRules = []AutomationRule{}
	}
	if rec.AutomationRuns == nil {
		rec.AutomationRuns = []AutomationRun{}
	}
	if rec.Slack.Deliveries == nil {
		rec.Slack.Deliveries = []SlackDelivery{}
	}
	if !validSeverityThreshold(rec.Slack.MinSeverity) {
		rec.Slack.MinSeverity = "high"
	}
}

func (s *userAccountStore) ensureFeaturesLocked(userID string) (*userFeaturesRecord, error) {
	if err := validateUserID(userID); err != nil {
		return nil, err
	}
	if s.features == nil {
		s.features = make(map[string]*userFeaturesRecord)
	}
	if rec, ok := s.features[userID]; ok {
		normalizeFeaturesRecordLocked(userID, rec)
		return rec, nil
	}
	if s.dir != "" {
		filePath, err := s.tenantFeaturesPath(userID)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(filePath)
		if err == nil {
			var loaded userFeaturesRecord
			if err := json.Unmarshal(stripUTF8BOM(data), &loaded); err != nil {
				return nil, fmt.Errorf("parse tenant features: %w", err)
			}
			normalizeFeaturesRecordLocked(userID, &loaded)
			s.features[userID] = &loaded
			return &loaded, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read tenant features: %w", err)
		}
	}
	rec := newEmptyUserFeaturesRecord(userID)
	s.features[userID] = rec
	return rec, nil
}

func (s *userAccountStore) persistFeaturesLocked(userID string, rec *userFeaturesRecord) error {
	if s.dir == "" {
		return nil
	}
	filePath, err := s.tenantFeaturesPath(userID)
	if err != nil {
		return err
	}
	normalizeFeaturesRecordLocked(userID, rec)
	payload, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return s.persistTenantSnapshotLocked(userID, "features.json", filePath, payload)
}

func deterministicFindingTriageID(userID, jobID string, index int, f ReviewFinding) string {
	seed := fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%d\x00%s", userID, jobID, index, strings.TrimSpace(f.File), f.Line, strings.TrimSpace(f.Title))
	sum := sha256.Sum256([]byte(seed))
	return "trg_" + hex.EncodeToString(sum[:6])
}

// syncHighCriticalFindingsToTriage materializes high and critical review findings
// into the user's persisted triage queue idempotently.
func (s *userAccountStore) syncHighCriticalFindingsToTriage(userID string, rev UserReviewRecord, findings []ReviewFinding) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return 0, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return 0, err
	}
	for _, suppressedID := range rec.SuppressedReviewJobIDs {
		if suppressedID == rev.JobID {
			return 0, nil
		}
	}

	existingIDs := make(map[string]struct{}, len(rec.TriageItems))
	for _, it := range rec.TriageItems {
		existingIDs[it.ID] = struct{}{}
	}

	repo := strings.TrimSpace(rev.Repository)
	if repo == "" {
		repo = "diff-review"
	}
	ts := rev.RecordedAt.UTC()
	if ts.IsZero() {
		ts = s.now()
	}

	prev := cloneUserFeaturesRecord(rec)
	added := 0
	for i, f := range findings {
		if len(rec.TriageItems) >= maxTriageItems {
			break
		}
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev != "critical" && sev != "high" {
			continue
		}
		id := deterministicFindingTriageID(userID, rev.JobID, i, f)
		if _, exists := existingIDs[id]; exists {
			continue
		}
		title := strings.TrimSpace(f.Title)
		if title == "" {
			title = fmt.Sprintf("%s severity finding", strings.ToUpper(sev[:1])+sev[1:])
		}
		if f.File != "" {
			if f.Line > 0 {
				title = fmt.Sprintf("%s (%s:%d)", title, strings.TrimSpace(f.File), f.Line)
			} else {
				title = fmt.Sprintf("%s (%s)", title, strings.TrimSpace(f.File))
			}
		}
		title = truncateRunes(title, maxTriageTitleRunes)
		notes := truncateRunes(strings.TrimSpace(f.Evidence), maxTriageNotesRunes)

		rec.TriageItems = append(rec.TriageItems, TriageItem{
			ID:             id,
			Title:          title,
			Repository:     repo,
			PullRequest:    cloneIntPtr(rev.PullRequest),
			PullRequestURL: rev.PullRequestURL,
			JobID:          rev.JobID,
			Severity:       sev,
			Priority:       defaultPriorityForSeverity(sev),
			Status:         "open",
			Notes:          notes,
			Source:         "review",
			CreatedAt:      ts,
			UpdatedAt:      ts,
		})
		existingIDs[id] = struct{}{}
		added++
	}
	if added == 0 {
		return 0, nil
	}
	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return 0, err
	}
	return added, nil
}

// Store operations: Triage

func deterministicReviewTriageID(userID, jobID string, used map[string]struct{}) string {
	for attempt := 0; attempt < 8; attempt++ {
		var seed string
		if attempt == 0 {
			seed = userID + "\x00" + jobID
		} else {
			seed = fmt.Sprintf("%s\x00%s\x00%d", userID, jobID, attempt)
		}
		sum := sha256.Sum256([]byte(seed))
		candidate := "trg_" + hex.EncodeToString(sum[:6])
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
	for fallback := 0; ; fallback++ {
		var seed string
		if fallback == 0 {
			seed = userID + "\x00fallback\x00" + jobID
		} else {
			seed = fmt.Sprintf("%s\x00fallback\x00%s\x00%d", userID, jobID, fallback)
		}
		sum := sha256.Sum256([]byte(seed))
		candidate := "trg_" + hex.EncodeToString(sum[:6])
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
}

func buildSyncedReviewTriageItem(userID string, rev UserReviewRecord, usedIDs map[string]struct{}, now time.Time) TriageItem {
	repo := strings.TrimSpace(rev.Repository)
	if repo == "" {
		repo = "diff-review"
	}
	findingWord := "findings"
	if rev.FindingsCount == 1 {
		findingWord = "finding"
	}
	var title string
	if rev.PullRequest != nil {
		title = fmt.Sprintf("PR #%d: %d %s in %s", *rev.PullRequest, rev.FindingsCount, findingWord, repo)
	} else {
		title = fmt.Sprintf("Review %s: %d %s", repo, rev.FindingsCount, findingWord)
	}
	title = truncateRunes(title, maxTriageTitleRunes)

	severity := "medium"
	priority := "p2"
	if rev.HighCriticalCount >= 3 {
		severity = "critical"
		priority = "p0"
	} else if rev.HighCriticalCount > 0 {
		severity = "high"
		priority = "p1"
	}

	ts := rev.RecordedAt.UTC()
	if ts.IsZero() {
		ts = now
	}
	id := deterministicReviewTriageID(userID, rev.JobID, usedIDs)
	return TriageItem{
		ID:             id,
		Title:          title,
		Repository:     repo,
		PullRequest:    cloneIntPtr(rev.PullRequest),
		PullRequestURL: rev.PullRequestURL,
		JobID:          rev.JobID,
		Severity:       severity,
		Priority:       priority,
		Status:         "open",
		Source:         "review",
		CreatedAt:      ts,
		UpdatedAt:      ts,
	}
}

func effectiveTriageItemsLocked(userID string, rec *userFeaturesRecord, dash *userTenantDashboard, now time.Time) []TriageItem {
	items := make([]TriageItem, 0, len(rec.TriageItems))
	existingByJob := make(map[string]struct{}, len(rec.TriageItems))
	usedIDs := make(map[string]struct{}, len(rec.TriageItems))
	for _, it := range rec.TriageItems {
		items = append(items, cloneTriageItem(it))
		usedIDs[it.ID] = struct{}{}
		if it.JobID != "" {
			existingByJob[it.JobID] = struct{}{}
		}
	}
	suppressed := make(map[string]struct{}, len(rec.SuppressedReviewJobIDs))
	for _, jobID := range rec.SuppressedReviewJobIDs {
		suppressed[jobID] = struct{}{}
	}
	if dash != nil {
		for _, rev := range dash.Reviews {
			if len(items) >= maxTriageItems {
				break
			}
			if rev.FindingsCount <= 0 || rev.JobID == "" {
				continue
			}
			if _, ok := existingByJob[rev.JobID]; ok {
				continue
			}
			if _, ok := suppressed[rev.JobID]; ok {
				continue
			}
			synced := buildSyncedReviewTriageItem(userID, rev, usedIDs, now)
			usedIDs[synced.ID] = struct{}{}
			existingByJob[rev.JobID] = struct{}{}
			items = append(items, synced)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return items[i].ID < items[j].ID
	})
	return items
}

func computeTriageSummary(items []TriageItem) TriageSummary {
	var summary TriageSummary
	for _, item := range items {
		switch item.Status {
		case "open":
			summary.Open++
		case "in_progress":
			summary.InProgress++
		case "resolved":
			summary.Resolved++
		case "dismissed":
			summary.Dismissed++
		}
		if (item.Status == "open" || item.Status == "in_progress") && (item.Priority == "p0" || item.Priority == "p1") {
			summary.HighPriority++
		}
	}
	return summary
}

func (s *userAccountStore) listTriage(userID string) (TriageListResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return TriageListResponse{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return TriageListResponse{}, err
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return TriageListResponse{}, err
	}
	items := effectiveTriageItemsLocked(userID, rec, dash, s.now())
	return TriageListResponse{
		Items:   items,
		Summary: computeTriageSummary(items),
	}, nil
}

func (s *userAccountStore) createTriageItem(userID string, item TriageItem) (TriageItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return TriageItem{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return TriageItem{}, err
	}
	if len(rec.TriageItems) >= maxTriageItems {
		return TriageItem{}, errTriageLimit
	}
	usedIDs := make(map[string]struct{}, len(rec.TriageItems))
	for _, existing := range rec.TriageItems {
		usedIDs[existing.ID] = struct{}{}
	}
	id, err := generateUniquePrefixedID("trg_", usedIDs)
	if err != nil {
		return TriageItem{}, err
	}
	now := s.now()
	item.ID = id
	item.Status = "open"
	item.Source = "manual"
	item.CreatedAt = now
	item.UpdatedAt = now

	prev := cloneUserFeaturesRecord(rec)
	rec.TriageItems = append([]TriageItem{cloneTriageItem(item)}, rec.TriageItems...)
	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return TriageItem{}, err
	}
	return cloneTriageItem(item), nil
}

type triagePatch struct {
	Status   *string
	Priority *string
	Assignee *string
	Notes    *string
}

func (s *userAccountStore) updateTriageItem(userID, itemID string, patch triagePatch) (TriageItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return TriageItem{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return TriageItem{}, err
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return TriageItem{}, err
	}

	idx := -1
	for i, existing := range rec.TriageItems {
		if existing.ID == itemID {
			idx = i
			break
		}
	}

	var matchedSynced *TriageItem
	if idx < 0 {
		effective := effectiveTriageItemsLocked(userID, rec, dash, s.now())
		for _, cand := range effective {
			if cand.ID == itemID {
				cp := cloneTriageItem(cand)
				matchedSynced = &cp
				break
			}
		}
	}

	if idx < 0 && matchedSynced == nil {
		return TriageItem{}, errTriageNotFound
	}

	hasPatch := patch.Status != nil || patch.Priority != nil || patch.Assignee != nil || patch.Notes != nil
	if !hasPatch {
		if idx >= 0 {
			return cloneTriageItem(rec.TriageItems[idx]), nil
		}
		return cloneTriageItem(*matchedSynced), nil
	}

	prev := cloneUserFeaturesRecord(rec)
	now := s.now()

	var target *TriageItem
	if idx >= 0 {
		target = &rec.TriageItems[idx]
	} else {
		if len(rec.TriageItems) >= maxTriageItems {
			return TriageItem{}, errTriageLimit
		}
		rec.TriageItems = append([]TriageItem{cloneTriageItem(*matchedSynced)}, rec.TriageItems...)
		target = &rec.TriageItems[0]
	}

	if patch.Status != nil {
		target.Status = *patch.Status
	}
	if patch.Priority != nil {
		target.Priority = *patch.Priority
	}
	if patch.Assignee != nil {
		target.Assignee = *patch.Assignee
	}
	if patch.Notes != nil {
		target.Notes = *patch.Notes
	}
	target.UpdatedAt = now
	result := cloneTriageItem(*target)

	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return TriageItem{}, err
	}
	return result, nil
}

func appendSuppressedReviewJobID(list []string, jobID string) []string {
	if jobID == "" {
		return list
	}
	for _, existing := range list {
		if existing == jobID {
			return list
		}
	}
	updated := append([]string{jobID}, list...)
	if len(updated) > maxSuppressedReviewJobIDs {
		updated = updated[:maxSuppressedReviewJobIDs]
	}
	return updated
}

func (s *userAccountStore) deleteTriageItem(userID, itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return err
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return err
	}

	idx := -1
	for i, existing := range rec.TriageItems {
		if existing.ID == itemID {
			idx = i
			break
		}
	}

	var unsyncedJobID string
	if idx < 0 {
		effective := effectiveTriageItemsLocked(userID, rec, dash, s.now())
		for _, cand := range effective {
			if cand.ID == itemID && cand.Source == "review" && cand.JobID != "" {
				unsyncedJobID = cand.JobID
				break
			}
		}
		if unsyncedJobID == "" {
			return errTriageNotFound
		}
	}

	prev := cloneUserFeaturesRecord(rec)
	if idx >= 0 {
		removed := rec.TriageItems[idx]
		rec.TriageItems = append(rec.TriageItems[:idx], rec.TriageItems[idx+1:]...)
		if rec.TriageItems == nil {
			rec.TriageItems = []TriageItem{}
		}
		if removed.Source == "review" && removed.JobID != "" {
			rec.SuppressedReviewJobIDs = appendSuppressedReviewJobID(rec.SuppressedReviewJobIDs, removed.JobID)
		}
	} else {
		rec.SuppressedReviewJobIDs = appendSuppressedReviewJobID(rec.SuppressedReviewJobIDs, unsyncedJobID)
	}

	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return err
	}
	return nil
}

// Store operations: Automations

func (s *userAccountStore) listAutomations(userID string) (AutomationsListResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return AutomationsListResponse{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return AutomationsListResponse{}, err
	}
	rules := make([]AutomationRule, len(rec.AutomationRules))
	for i, rule := range rec.AutomationRules {
		rules[i] = cloneAutomationRule(rule)
	}
	runs := make([]AutomationRun, len(rec.AutomationRuns))
	copy(runs, rec.AutomationRuns)
	return AutomationsListResponse{
		Rules: rules,
		Runs:  runs,
	}, nil
}

func (s *userAccountStore) createAutomationRule(userID string, rule AutomationRule) (AutomationRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return AutomationRule{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return AutomationRule{}, err
	}
	if len(rec.AutomationRules) >= maxAutomationRules {
		return AutomationRule{}, errAutomationLimit
	}
	usedIDs := make(map[string]struct{}, len(rec.AutomationRules))
	for _, existing := range rec.AutomationRules {
		usedIDs[existing.ID] = struct{}{}
	}
	id, err := generateUniquePrefixedID("aut_", usedIDs)
	if err != nil {
		return AutomationRule{}, err
	}
	rule.ID = id
	rule.RunCount = 0
	rule.LastRunAt = nil
	rule.CreatedAt = s.now()

	prev := cloneUserFeaturesRecord(rec)
	rec.AutomationRules = append([]AutomationRule{cloneAutomationRule(rule)}, rec.AutomationRules...)
	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return AutomationRule{}, err
	}
	return cloneAutomationRule(rule), nil
}

type automationPatch struct {
	Name        *string
	Trigger     *string
	RepoPattern *string
	Action      *string
	SeverityMin *string
	Enabled     *bool
}

func (s *userAccountStore) updateAutomationRule(userID, ruleID string, patch automationPatch) (AutomationRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return AutomationRule{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return AutomationRule{}, err
	}
	idx := -1
	for i, existing := range rec.AutomationRules {
		if existing.ID == ruleID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return AutomationRule{}, errAutomationNotFound
	}

	hasPatch := patch.Name != nil || patch.Trigger != nil || patch.RepoPattern != nil ||
		patch.Action != nil || patch.SeverityMin != nil || patch.Enabled != nil
	if !hasPatch {
		return cloneAutomationRule(rec.AutomationRules[idx]), nil
	}

	prev := cloneUserFeaturesRecord(rec)
	target := &rec.AutomationRules[idx]
	if patch.Name != nil {
		target.Name = *patch.Name
	}
	if patch.Trigger != nil {
		target.Trigger = *patch.Trigger
	}
	if patch.RepoPattern != nil {
		target.RepoPattern = *patch.RepoPattern
	}
	if patch.Action != nil {
		target.Action = *patch.Action
	}
	if patch.SeverityMin != nil {
		target.SeverityMin = *patch.SeverityMin
	}
	if patch.Enabled != nil {
		target.Enabled = *patch.Enabled
	}
	updated := cloneAutomationRule(*target)

	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return AutomationRule{}, err
	}
	return updated, nil
}

func (s *userAccountStore) deleteAutomationRule(userID, ruleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return err
	}
	idx := -1
	for i, existing := range rec.AutomationRules {
		if existing.ID == ruleID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errAutomationNotFound
	}
	prev := cloneUserFeaturesRecord(rec)
	rec.AutomationRules = append(rec.AutomationRules[:idx], rec.AutomationRules[idx+1:]...)
	if rec.AutomationRules == nil {
		rec.AutomationRules = []AutomationRule{}
	}
	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return err
	}
	return nil
}

func evaluateAutomationRule(rule AutomationRule, dash *userTenantDashboard) (status string, matchedCount int, summary string) {
	if !rule.Enabled {
		return "skipped", 0, fmt.Sprintf("Rule %q is disabled; skipped evaluation.", rule.Name)
	}
	var matchedReviews []UserReviewRecord
	var matchedRepos []UserRepositoryRecord
	if dash != nil {
		for _, rev := range dash.Reviews {
			if matchRepoPattern(rule.RepoPattern, rev.Repository) {
				matchedReviews = append(matchedReviews, rev)
			}
		}
		for _, repo := range dash.Repositories {
			if matchRepoPattern(rule.RepoPattern, repo.FullName) {
				matchedRepos = append(matchedRepos, repo)
			}
		}
	}

	switch rule.Trigger {
	case "high_severity_finding":
		for _, rev := range matchedReviews {
			if rule.SeverityMin == "high" || rule.SeverityMin == "critical" {
				if rev.HighCriticalCount > 0 {
					matchedCount++
				}
			} else if rev.FindingsCount > 0 {
				matchedCount++
			}
		}
	case "secret_detected":
		for _, rev := range matchedReviews {
			if rev.HighCriticalCount > 0 {
				matchedCount++
			}
		}
	case "pr_opened", "pr_updated":
		for _, rev := range matchedReviews {
			if rev.Kind == "pr" {
				matchedCount++
			}
		}
		if matchedCount == 0 {
			matchedCount = len(matchedRepos)
		}
	case "schedule_daily":
		matchedCount = len(matchedReviews)
		if matchedCount == 0 {
			matchedCount = len(matchedRepos)
		}
	}

	if matchedCount > 0 {
		return "matched", matchedCount, fmt.Sprintf("Matched %d target(s) for pattern %s; ready to execute %s.", matchedCount, rule.RepoPattern, rule.Action)
	}
	return "no_match", 0, fmt.Sprintf("No reviews or repositories matched pattern %s for trigger %s.", rule.RepoPattern, rule.Trigger)
}

func (s *userAccountStore) testAutomationRule(userID, ruleID string) (AutomationRule, AutomationRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return AutomationRule{}, AutomationRun{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return AutomationRule{}, AutomationRun{}, err
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return AutomationRule{}, AutomationRun{}, err
	}

	idx := -1
	for i, existing := range rec.AutomationRules {
		if existing.ID == ruleID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return AutomationRule{}, AutomationRun{}, errAutomationNotFound
	}

	usedRunIDs := make(map[string]struct{}, len(rec.AutomationRuns))
	for _, existing := range rec.AutomationRuns {
		usedRunIDs[existing.ID] = struct{}{}
	}
	runID, err := generateUniquePrefixedID("run_", usedRunIDs)
	if err != nil {
		return AutomationRule{}, AutomationRun{}, err
	}

	now := s.now()
	prev := cloneUserFeaturesRecord(rec)
	target := &rec.AutomationRules[idx]

	status, matchedCount, summary := evaluateAutomationRule(*target, dash)
	run := AutomationRun{
		ID:           runID,
		RuleID:       target.ID,
		RuleName:     target.Name,
		Trigger:      target.Trigger,
		Status:       status,
		MatchedCount: matchedCount,
		Summary:      summary,
		ExecutedAt:   now,
	}

	target.RunCount++
	lastRun := now
	target.LastRunAt = &lastRun

	rec.AutomationRuns = append([]AutomationRun{run}, rec.AutomationRuns...)
	if len(rec.AutomationRuns) > maxAutomationRuns {
		rec.AutomationRuns = rec.AutomationRuns[:maxAutomationRuns]
	}
	updatedRule := cloneAutomationRule(*target)

	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return AutomationRule{}, AutomationRun{}, err
	}
	return updatedRule, run, nil
}

// Store operations: Slack Bot

func (s *userAccountStore) getSlackConfigView(userID string) (SlackConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return SlackConfigView{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return SlackConfigView{}, err
	}
	return rec.Slack.toView(), nil
}

type slackConfigUpdate struct {
	WebhookURL  *string // already validated when non-nil
	ChannelName string
	MinSeverity string
	Events      *SlackEventsConfig
}

func (s *userAccountStore) putSlackConfig(userID string, upd slackConfigUpdate) (SlackConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return SlackConfigView{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return SlackConfigView{}, err
	}

	webhookURL := rec.Slack.WebhookURL
	if upd.WebhookURL != nil {
		webhookURL = *upd.WebhookURL
	}
	if strings.TrimSpace(webhookURL) == "" {
		return SlackConfigView{}, errSlackWebhookRequired
	}

	prev := cloneUserFeaturesRecord(rec)
	now := s.now()
	rec.Slack.WebhookURL = webhookURL
	rec.Slack.ChannelName = upd.ChannelName
	rec.Slack.MinSeverity = upd.MinSeverity
	if upd.Events != nil {
		rec.Slack.Events = *upd.Events
	}
	rec.Slack.UpdatedAt = &now
	view := rec.Slack.toView()

	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return SlackConfigView{}, err
	}
	return view, nil
}

func (s *userAccountStore) getSlackDeliveryTarget(userID string) (webhookURL, channelName, minSeverity string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return "", "", "", errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return "", "", "", err
	}
	if strings.TrimSpace(rec.Slack.WebhookURL) == "" {
		return "", "", "", errSlackNotConnected
	}
	return rec.Slack.WebhookURL, rec.Slack.ChannelName, rec.Slack.MinSeverity, nil
}

func (s *userAccountStore) recordSlackDelivery(userID string, delivery SlackDelivery) (SlackDelivery, SlackConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return SlackDelivery{}, SlackConfigView{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return SlackDelivery{}, SlackConfigView{}, err
	}
	usedIDs := make(map[string]struct{}, len(rec.Slack.Deliveries))
	for _, d := range rec.Slack.Deliveries {
		usedIDs[d.ID] = struct{}{}
	}
	id, err := generateUniquePrefixedID("slk_", usedIDs)
	if err != nil {
		return SlackDelivery{}, SlackConfigView{}, err
	}
	delivery.ID = id
	if delivery.SentAt.IsZero() {
		delivery.SentAt = s.now()
	}

	prev := cloneUserFeaturesRecord(rec)
	rec.Slack.Deliveries = append([]SlackDelivery{delivery}, rec.Slack.Deliveries...)
	if len(rec.Slack.Deliveries) > maxSlackDeliveries {
		rec.Slack.Deliveries = rec.Slack.Deliveries[:maxSlackDeliveries]
	}
	view := rec.Slack.toView()

	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return SlackDelivery{}, SlackConfigView{}, err
	}
	return delivery, view, nil
}

func (s *userAccountStore) disconnectSlack(userID string) (SlackConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return SlackConfigView{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return SlackConfigView{}, err
	}
	prev := cloneUserFeaturesRecord(rec)
	now := s.now()
	rec.Slack.WebhookURL = ""
	rec.Slack.ChannelName = ""
	rec.Slack.UpdatedAt = &now
	view := rec.Slack.toView()

	if err := s.persistFeaturesLocked(userID, rec); err != nil {
		s.features[userID] = prev
		return SlackConfigView{}, err
	}
	return view, nil
}

// Store operations: Analytics

func (s *userAccountStore) getAnalytics(userID string, windowDays int) (AnalyticsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return AnalyticsResponse{}, errUserNotFound
	}
	rec, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return AnalyticsResponse{}, err
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return AnalyticsResponse{}, err
	}

	now := s.now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	startDate := today.AddDate(0, 0, -(windowDays - 1))

	series := make([]AnalyticsDailyPoint, windowDays)
	dateIndex := make(map[string]int, windowDays)
	for i := 0; i < windowDays; i++ {
		day := startDate.AddDate(0, 0, i)
		key := day.Format("2006-01-02")
		series[i] = AnalyticsDailyPoint{Date: key}
		dateIndex[key] = i
	}

	var kpis AnalyticsKPIs
	repoStats := make(map[string]*AnalyticsRepositoryStat)

	if dash != nil {
		for _, rev := range dash.Reviews {
			revTime := rev.RecordedAt.UTC()
			revDay := time.Date(revTime.Year(), revTime.Month(), revTime.Day(), 0, 0, 0, 0, time.UTC)
			if revDay.Before(startDate) || revDay.After(today) {
				continue
			}
			key := revDay.Format("2006-01-02")
			if idx, ok := dateIndex[key]; ok {
				series[idx].Reviews++
				series[idx].Findings += rev.FindingsCount
				series[idx].HighCritical += rev.HighCriticalCount
			}

			kpis.TotalReviews++
			if rev.Status == "completed" {
				kpis.CompletedReviews++
			}
			kpis.TotalFindings += rev.FindingsCount
			kpis.HighCriticalFindings += rev.HighCriticalCount
			if rev.CitationsVerified != nil {
				kpis.CitationsVerified += *rev.CitationsVerified
			}

			repoName := strings.TrimSpace(rev.Repository)
			if repoName == "" {
				repoName = "diff-review"
			}
			stat, exists := repoStats[repoName]
			if !exists {
				stat = &AnalyticsRepositoryStat{Repository: repoName}
				repoStats[repoName] = stat
			}
			stat.Reviews++
			stat.Findings += rev.FindingsCount
			stat.HighCritical += rev.HighCriticalCount
		}
	}

	if kpis.TotalFindings == 0 {
		kpis.VerificationRatePct = 100
	} else {
		pct := int(math.Round(float64(kpis.CitationsVerified) * 100 / float64(kpis.TotalFindings)))
		if pct < 0 {
			pct = 0
		} else if pct > 100 {
			pct = 100
		}
		kpis.VerificationRatePct = pct
	}

	topRepos := make([]AnalyticsRepositoryStat, 0, len(repoStats))
	for _, st := range repoStats {
		topRepos = append(topRepos, *st)
	}
	sort.Slice(topRepos, func(i, j int) bool {
		if topRepos[i].Findings != topRepos[j].Findings {
			return topRepos[i].Findings > topRepos[j].Findings
		}
		if topRepos[i].HighCritical != topRepos[j].HighCritical {
			return topRepos[i].HighCritical > topRepos[j].HighCritical
		}
		if topRepos[i].Reviews != topRepos[j].Reviews {
			return topRepos[i].Reviews > topRepos[j].Reviews
		}
		return topRepos[i].Repository < topRepos[j].Repository
	})
	if len(topRepos) > maxAnalyticsTopRepos {
		topRepos = topRepos[:maxAnalyticsTopRepos]
	}

	standardFindings := kpis.TotalFindings - kpis.HighCriticalFindings
	if standardFindings < 0 {
		standardFindings = 0
	}

	effectiveTriage := effectiveTriageItemsLocked(userID, rec, dash, now)
	triageSummary := computeTriageSummary(effectiveTriage)
	kpis.TriageResolvedCount = triageSummary.Resolved

	for _, rule := range rec.AutomationRules {
		if rule.Enabled {
			kpis.ActiveAutomations++
		}
	}
	if dash != nil {
		kpis.TrackedRepos = len(dash.Repositories)
	}

	return AnalyticsResponse{
		WindowDays:      windowDays,
		KPIs:            kpis,
		DailySeries:     series,
		TopRepositories: topRepos,
		SeverityBreakdown: AnalyticsSeverityBreakdown{
			HighCritical: kpis.HighCriticalFindings,
			Standard:     standardFindings,
		},
		TriageBreakdown: AnalyticsTriageBreakdown{
			Open:       triageSummary.Open,
			InProgress: triageSummary.InProgress,
			Resolved:   triageSummary.Resolved,
			Dismissed:  triageSummary.Dismissed,
		},
	}, nil
}

// Route registration and HTTP handlers on userAccountService

func (svc *userAccountService) registerWorkspaceFeatureRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/me/triage", svc.withNoStore(svc.handleGetTriage))
	mux.HandleFunc("POST /v1/me/triage", svc.withNoStore(svc.handleCreateTriage))
	mux.HandleFunc("PATCH /v1/me/triage/{id}", svc.withNoStore(svc.handleUpdateTriage))
	mux.HandleFunc("DELETE /v1/me/triage/{id}", svc.withNoStore(svc.handleDeleteTriage))

	mux.HandleFunc("GET /v1/me/automations", svc.withNoStore(svc.handleGetAutomations))
	mux.HandleFunc("POST /v1/me/automations", svc.withNoStore(svc.handleCreateAutomation))
	mux.HandleFunc("PATCH /v1/me/automations/{id}", svc.withNoStore(svc.handleUpdateAutomation))
	mux.HandleFunc("POST /v1/me/automations/{id}/test", svc.withNoStore(svc.handleTestAutomation))
	mux.HandleFunc("DELETE /v1/me/automations/{id}", svc.withNoStore(svc.handleDeleteAutomation))

	mux.HandleFunc("GET /v1/me/slack", svc.withNoStore(svc.handleGetSlack))
	mux.HandleFunc("PUT /v1/me/slack", svc.withNoStore(svc.handlePutSlack))
	mux.HandleFunc("POST /v1/me/slack/test", svc.withNoStore(svc.handleTestSlack))
	mux.HandleFunc("DELETE /v1/me/slack", svc.withNoStore(svc.handleDeleteSlack))

	mux.HandleFunc("GET /v1/me/analytics", svc.withNoStore(svc.handleGetAnalytics))
}

// Triage HTTP handlers

func (svc *userAccountService) handleGetTriage(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	resp, err := svc.store.listTriage(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load triage queue")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type createTriageRequest struct {
	Title          string `json:"title"`
	Repository     string `json:"repository"`
	PullRequest    *int   `json:"pull_request,omitempty"`
	PullRequestURL string `json:"pull_request_url,omitempty"`
	Severity       string `json:"severity,omitempty"`
	Priority       string `json:"priority,omitempty"`
	Assignee       string `json:"assignee,omitempty"`
	Notes          string `json:"notes,omitempty"`
}

func (svc *userAccountService) handleCreateTriage(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req createTriageRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}

	item, err := validateCreateTriageInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := svc.store.createTriageItem(user.ID, item)
	if err != nil {
		if errors.Is(err, errTriageLimit) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to create triage item")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"item": created})
}

type updateTriageRequest struct {
	Status   *string `json:"status,omitempty"`
	Priority *string `json:"priority,omitempty"`
	Assignee *string `json:"assignee,omitempty"`
	Notes    *string `json:"notes,omitempty"`
}

func (svc *userAccountService) handleUpdateTriage(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	itemID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(itemID) {
		writeUserError(w, http.StatusBadRequest, "invalid triage id")
		return
	}
	var req updateTriageRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}

	patch, err := validateUpdateTriageInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := svc.store.updateTriageItem(user.ID, itemID, patch)
	if err != nil {
		switch {
		case errors.Is(err, errTriageNotFound):
			writeUserError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errTriageLimit):
			writeUserError(w, http.StatusBadRequest, err.Error())
		default:
			writeUserError(w, http.StatusInternalServerError, "failed to update triage item")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": updated})
}

func (svc *userAccountService) handleDeleteTriage(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	itemID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(itemID) {
		writeUserError(w, http.StatusBadRequest, "invalid triage id")
		return
	}
	if err := svc.store.deleteTriageItem(user.ID, itemID); err != nil {
		if errors.Is(err, errTriageNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete triage item")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// Automations HTTP handlers

func (svc *userAccountService) handleGetAutomations(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	resp, err := svc.store.listAutomations(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load automations")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type createAutomationRequest struct {
	Name        string `json:"name"`
	Trigger     string `json:"trigger"`
	RepoPattern string `json:"repo_pattern,omitempty"`
	Action      string `json:"action"`
	SeverityMin string `json:"severity_min,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`
}

func (svc *userAccountService) handleCreateAutomation(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req createAutomationRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	rule, err := validateCreateAutomationInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := svc.store.createAutomationRule(user.ID, rule)
	if err != nil {
		if errors.Is(err, errAutomationLimit) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to create automation rule")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"rule": created})
}

type updateAutomationRequest struct {
	Name        *string `json:"name,omitempty"`
	Trigger     *string `json:"trigger,omitempty"`
	RepoPattern *string `json:"repo_pattern,omitempty"`
	Action      *string `json:"action,omitempty"`
	SeverityMin *string `json:"severity_min,omitempty"`
	Enabled     *bool   `json:"enabled,omitempty"`
}

func (svc *userAccountService) handleUpdateAutomation(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	ruleID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(ruleID) {
		writeUserError(w, http.StatusBadRequest, "invalid automation id")
		return
	}
	var req updateAutomationRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	patch, err := validateUpdateAutomationInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := svc.store.updateAutomationRule(user.ID, ruleID, patch)
	if err != nil {
		if errors.Is(err, errAutomationNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to update automation rule")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rule": updated})
}

func (svc *userAccountService) handleTestAutomation(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	ruleID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(ruleID) {
		writeUserError(w, http.StatusBadRequest, "invalid automation id")
		return
	}
	rule, run, err := svc.store.testAutomationRule(user.ID, ruleID)
	if err != nil {
		if errors.Is(err, errAutomationNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to test automation rule")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rule": rule,
		"run":  run,
	})
}

func (svc *userAccountService) handleDeleteAutomation(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	ruleID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(ruleID) {
		writeUserError(w, http.StatusBadRequest, "invalid automation id")
		return
	}
	if err := svc.store.deleteAutomationRule(user.ID, ruleID); err != nil {
		if errors.Is(err, errAutomationNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete automation rule")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// Slack Bot HTTP handlers

func (svc *userAccountService) handleGetSlack(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	view, err := svc.store.getSlackConfigView(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load slack configuration")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type putSlackRequest struct {
	WebhookURL  *string            `json:"webhook_url,omitempty"`
	ChannelName string             `json:"channel_name"`
	MinSeverity string             `json:"min_severity"`
	Events      *SlackEventsConfig `json:"events,omitempty"`
}

func (svc *userAccountService) handlePutSlack(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req putSlackRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}

	channelName := strings.TrimSpace(req.ChannelName)
	if channelName == "" || utf8.RuneCountInString(channelName) > maxSlackChannelNameRunes || containsControlChars(channelName) {
		writeUserError(w, http.StatusBadRequest, "channel_name must be between 1 and 64 characters")
		return
	}
	minSeverity := strings.ToLower(strings.TrimSpace(req.MinSeverity))
	if !validSeverityThreshold(minSeverity) {
		writeUserError(w, http.StatusBadRequest, "min_severity must be one of low, medium, high, or critical")
		return
	}

	var validatedWebhook *string
	if req.WebhookURL != nil && strings.TrimSpace(*req.WebhookURL) != "" {
		cleanURL, err := validateSlackWebhookURL(*req.WebhookURL, svc.slackAllowedHosts)
		if err != nil {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		validatedWebhook = &cleanURL
	}

	view, err := svc.store.putSlackConfig(user.ID, slackConfigUpdate{
		WebhookURL:  validatedWebhook,
		ChannelName: channelName,
		MinSeverity: minSeverity,
		Events:      req.Events,
	})
	if err != nil {
		if errors.Is(err, errSlackWebhookRequired) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to save slack configuration")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (svc *userAccountService) buildSlackHTTPClient() *http.Client {
	client := &http.Client{
		Timeout: slackHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if svc.slackHTTPClient != nil {
		if svc.slackHTTPClient.Transport != nil {
			client.Transport = svc.slackHTTPClient.Transport
		}
		if svc.slackHTTPClient.Timeout > 0 && svc.slackHTTPClient.Timeout < slackHTTPTimeout {
			client.Timeout = svc.slackHTTPClient.Timeout
		}
	}
	return client
}

func (svc *userAccountService) handleTestSlack(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}

	rawWebhook, channelName, minSeverity, err := svc.store.getSlackDeliveryTarget(user.ID)
	if err != nil {
		if errors.Is(err, errSlackNotConnected) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to load slack configuration")
		return
	}

	// Defense-in-depth: re-validate persisted webhook URL before outbound request.
	webhookURL, err := validateSlackWebhookURL(rawWebhook, svc.slackAllowedHosts)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}

	displayChannel := channelName
	if displayChannel == "" {
		displayChannel = "#general"
	}
	blockKitPayload := map[string]any{
		"text": fmt.Sprintf("Veriforge test alert for %s (%s)", user.WorkspaceSlug, displayChannel),
		"blocks": []map[string]any{
			{
				"type": "header",
				"text": map[string]string{
					"type": "plain_text",
					"text": "Veriforge Slack Bot Connected",
				},
			},
			{
				"type": "section",
				"text": map[string]string{
					"type": "mrkdwn",
					"text": fmt.Sprintf("Test notification for workspace *%s* (`%s`). Minimum severity threshold: `%s`.", user.WorkspaceSlug, displayChannel, minSeverity),
				},
			},
		},
	}
	bodyBytes, err := json.Marshal(blockKitPayload)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to build slack payload")
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, webhookURL, bytes.NewReader(bodyBytes))
	if err != nil {
		writeUserError(w, http.StatusBadRequest, errSlackWebhookInvalid.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Veriforge-SlackBot/1.0")

	client := svc.buildSlackHTTPClient()
	started := time.Now()
	resp, reqErr := client.Do(req)
	latencyMs := time.Since(started).Milliseconds()

	delivery := SlackDelivery{
		Event:     "test_alert",
		LatencyMs: latencyMs,
		SentAt:    svc.now(),
	}

	if reqErr != nil {
		delivery.Status = "failed"
		delivery.HTTPStatus = 0
		delivery.Message = sanitizeSlackTransportError(reqErr)
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxSlackResponseBodyBytes))
		_ = resp.Body.Close()
		delivery.HTTPStatus = resp.StatusCode
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			delivery.Status = "delivered"
			delivery.Message = fmt.Sprintf("Test alert delivered to %s", displayChannel)
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			delivery.Status = "failed"
			delivery.Message = "Slack webhook redirect blocked by security policy"
		default:
			delivery.Status = "failed"
			delivery.Message = fmt.Sprintf("Slack webhook returned HTTP %d", resp.StatusCode)
		}
	}

	savedDelivery, view, err := svc.store.recordSlackDelivery(user.ID, delivery)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to record slack delivery")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"delivery": savedDelivery,
		"config":   view,
	})
}

func (svc *userAccountService) handleDeleteSlack(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	view, err := svc.store.disconnectSlack(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to disconnect slack")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// Analytics HTTP handler

func (svc *userAccountService) handleGetAnalytics(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	windowDays := 30
	if daysVals := r.URL.Query()["days"]; len(daysVals) > 1 {
		writeUserError(w, http.StatusBadRequest, "days must be 7, 30, or 90")
		return
	} else if len(daysVals) == 1 {
		if rawDays := strings.TrimSpace(daysVals[0]); rawDays != "" {
			parsed, err := strconv.Atoi(rawDays)
			if err != nil || (parsed != 7 && parsed != 30 && parsed != 90) {
				writeUserError(w, http.StatusBadRequest, "days must be 7, 30, or 90")
				return
			}
			windowDays = parsed
		}
	}
	resp, err := svc.store.getAnalytics(user.ID, windowDays)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to compute analytics")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// Validation, matching, masking & ID helpers

func generateUniquePrefixedID(prefix string, used map[string]struct{}) (string, error) {
	for i := 0; i < 8; i++ {
		var raw [6]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		candidate := prefix + hex.EncodeToString(raw[:])
		if _, exists := used[candidate]; !exists {
			return candidate, nil
		}
	}
	return "", errors.New("failed to allocate unique id")
}

func validFeatureResourceID(id string) bool {
	return id != "" && len(id) <= 64 && !containsWhitespaceOrControl(id) && !strings.ContainsAny(id, "/\\")
}

func normalizeAndCheckNotes(raw string) (string, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.TrimSpace(normalized)
	if utf8.RuneCountInString(normalized) > maxTriageNotesRunes {
		return "", errors.New("notes must be at most 500 characters")
	}
	for _, r := range normalized {
		if r == '\n' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return "", errors.New("notes contains invalid control characters")
		}
	}
	return normalized, nil
}

func validTriagePriority(p string) bool {
	return p == "p0" || p == "p1" || p == "p2"
}

func validTriageStatus(status string) bool {
	return status == "open" || status == "in_progress" || status == "resolved" || status == "dismissed"
}

func defaultPriorityForSeverity(severity string) string {
	switch severity {
	case "critical":
		return "p0"
	case "high":
		return "p1"
	default:
		return "p2"
	}
}

func validateCreateTriageInput(req createTriageRequest) (TriageItem, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" || utf8.RuneCountInString(title) > maxTriageTitleRunes || containsControlChars(title) {
		return TriageItem{}, errors.New("title must be between 1 and 160 characters")
	}
	repo := strings.TrimSpace(req.Repository)
	if repo == "" || len(repo) > maxUserReviewRepoChars || containsControlChars(repo) {
		return TriageItem{}, errors.New("repository is required and must be valid")
	}
	if req.PullRequest != nil && *req.PullRequest < 1 {
		return TriageItem{}, errors.New("pull_request must be positive")
	}
	prURL := strings.TrimSpace(req.PullRequestURL)
	if prURL != "" {
		if len(prURL) > maxUserReviewURLChars || containsWhitespaceOrControl(prURL) {
			return TriageItem{}, errors.New("pull_request_url is invalid")
		}
		parsed, err := url.Parse(prURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
			return TriageItem{}, errors.New("pull_request_url must be an http or https URL")
		}
	}
	severity := strings.ToLower(strings.TrimSpace(req.Severity))
	if severity == "" {
		severity = "medium"
	}
	if !validSeverityThreshold(severity) {
		return TriageItem{}, errors.New("severity must be one of critical, high, medium, or low")
	}
	priority := strings.ToLower(strings.TrimSpace(req.Priority))
	if priority == "" {
		priority = defaultPriorityForSeverity(severity)
	}
	if !validTriagePriority(priority) {
		return TriageItem{}, errors.New("priority must be one of p0, p1, or p2")
	}
	assignee := strings.TrimSpace(req.Assignee)
	if utf8.RuneCountInString(assignee) > maxTriageAssigneeRunes || containsControlChars(assignee) {
		return TriageItem{}, errors.New("assignee must be at most 64 characters")
	}
	notes, err := normalizeAndCheckNotes(req.Notes)
	if err != nil {
		return TriageItem{}, err
	}
	return TriageItem{
		Title:          title,
		Repository:     repo,
		PullRequest:    cloneIntPtr(req.PullRequest),
		PullRequestURL: prURL,
		Severity:       severity,
		Priority:       priority,
		Assignee:       assignee,
		Notes:          notes,
	}, nil
}

func validateUpdateTriageInput(req updateTriageRequest) (triagePatch, error) {
	var patch triagePatch
	if req.Status != nil {
		status := strings.ToLower(strings.TrimSpace(*req.Status))
		if !validTriageStatus(status) {
			return triagePatch{}, errors.New("status must be one of open, in_progress, resolved, or dismissed")
		}
		patch.Status = &status
	}
	if req.Priority != nil {
		priority := strings.ToLower(strings.TrimSpace(*req.Priority))
		if !validTriagePriority(priority) {
			return triagePatch{}, errors.New("priority must be one of p0, p1, or p2")
		}
		patch.Priority = &priority
	}
	if req.Assignee != nil {
		assignee := strings.TrimSpace(*req.Assignee)
		if utf8.RuneCountInString(assignee) > maxTriageAssigneeRunes || containsControlChars(assignee) {
			return triagePatch{}, errors.New("assignee must be at most 64 characters")
		}
		patch.Assignee = &assignee
	}
	if req.Notes != nil {
		notes, err := normalizeAndCheckNotes(*req.Notes)
		if err != nil {
			return triagePatch{}, err
		}
		patch.Notes = &notes
	}
	return patch, nil
}

func validAutomationTrigger(trigger string) bool {
	switch trigger {
	case "pr_opened", "pr_updated", "high_severity_finding", "secret_detected", "schedule_daily":
		return true
	default:
		return false
	}
}

func validAutomationAction(action string) bool {
	switch action {
	case "auto_review", "block_merge_advisory", "notify_slack", "create_triage", "label_pr":
		return true
	default:
		return false
	}
}

func validateRepoPattern(raw string, allowDefault bool) (string, error) {
	pattern := strings.TrimSpace(raw)
	if pattern == "" {
		if allowDefault {
			return "*", nil
		}
		return "", errors.New("repo_pattern must be *, owner/*, or owner/repo")
	}
	if len(pattern) > maxAutomationRepoPatternLen || containsWhitespaceOrControl(pattern) {
		return "", errors.New("repo_pattern must be at most 120 characters without whitespace")
	}
	if pattern == "*" {
		return "*", nil
	}
	if strings.Count(pattern, "/") != 1 {
		return "", errors.New("repo_pattern must be *, owner/*, or owner/repo")
	}
	ownerPat, repoPat, _ := strings.Cut(pattern, "/")
	if ownerPat == "" || repoPat == "" || ownerPat == "." || ownerPat == ".." || repoPat == "." || repoPat == ".." {
		return "", errors.New("repo_pattern must be *, owner/*, or owner/repo")
	}
	if !repoPatternSegmentPattern.MatchString(ownerPat) || !repoPatternSegmentPattern.MatchString(repoPat) {
		return "", errors.New("repo_pattern contains unsupported characters")
	}
	if strings.Count(ownerPat, "*") > maxRepoPatternWildcards || strings.Count(repoPat, "*") > maxRepoPatternWildcards {
		return "", errors.New("repo_pattern contains too many wildcards")
	}
	return pattern, nil
}

func matchRepoPattern(pattern, target string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	tgt := strings.ToLower(strings.TrimSpace(target))
	if tgt == "" {
		return false
	}
	if pat == "*" {
		return true
	}
	pOwner, pRepo, hasPatSlash := strings.Cut(pat, "/")
	tOwner, tRepo, hasTgtSlash := strings.Cut(tgt, "/")
	if !hasPatSlash || !hasTgtSlash {
		return false
	}
	ownerOK, err1 := path.Match(pOwner, tOwner)
	repoOK, err2 := path.Match(pRepo, tRepo)
	return err1 == nil && err2 == nil && ownerOK && repoOK
}

func validateCreateAutomationInput(req createAutomationRequest) (AutomationRule, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxAutomationNameRunes || containsControlChars(name) {
		return AutomationRule{}, errors.New("name must be between 1 and 100 characters")
	}
	trigger := strings.ToLower(strings.TrimSpace(req.Trigger))
	if !validAutomationTrigger(trigger) {
		return AutomationRule{}, errors.New("trigger is invalid")
	}
	repoPattern, err := validateRepoPattern(req.RepoPattern, true)
	if err != nil {
		return AutomationRule{}, err
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if !validAutomationAction(action) {
		return AutomationRule{}, errors.New("action is invalid")
	}
	severityMin := strings.ToLower(strings.TrimSpace(req.SeverityMin))
	if severityMin == "" {
		severityMin = "medium"
	}
	if !validSeverityThreshold(severityMin) {
		return AutomationRule{}, errors.New("severity_min must be one of low, medium, high, or critical")
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	return AutomationRule{
		Name:        name,
		Trigger:     trigger,
		RepoPattern: repoPattern,
		Action:      action,
		SeverityMin: severityMin,
		Enabled:     enabled,
	}, nil
}

func validateUpdateAutomationInput(req updateAutomationRequest) (automationPatch, error) {
	var patch automationPatch
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || utf8.RuneCountInString(name) > maxAutomationNameRunes || containsControlChars(name) {
			return automationPatch{}, errors.New("name must be between 1 and 100 characters")
		}
		patch.Name = &name
	}
	if req.Trigger != nil {
		trigger := strings.ToLower(strings.TrimSpace(*req.Trigger))
		if !validAutomationTrigger(trigger) {
			return automationPatch{}, errors.New("trigger is invalid")
		}
		patch.Trigger = &trigger
	}
	if req.RepoPattern != nil {
		pattern, err := validateRepoPattern(*req.RepoPattern, false)
		if err != nil {
			return automationPatch{}, err
		}
		patch.RepoPattern = &pattern
	}
	if req.Action != nil {
		action := strings.ToLower(strings.TrimSpace(*req.Action))
		if !validAutomationAction(action) {
			return automationPatch{}, errors.New("action is invalid")
		}
		patch.Action = &action
	}
	if req.SeverityMin != nil {
		sev := strings.ToLower(strings.TrimSpace(*req.SeverityMin))
		if !validSeverityThreshold(sev) {
			return automationPatch{}, errors.New("severity_min must be one of low, medium, high, or critical")
		}
		patch.SeverityMin = &sev
	}
	if req.Enabled != nil {
		v := *req.Enabled
		patch.Enabled = &v
	}
	return patch, nil
}

// validateSlackWebhookURL enforces strict SSRF defenses on Slack Incoming Webhook URLs.
// In production (allowedHosts empty), ONLY https://hooks.slack.com/services/<seg1>/<seg2>/<seg3>
// without port, userinfo, query, fragment, or encoded path segments is permitted.
func validateSlackWebhookURL(raw string, allowedHosts []string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxSlackWebhookURLLen || containsWhitespaceOrControl(trimmed) || strings.ContainsAny(trimmed, "?#") {
		return "", errSlackWebhookInvalid
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", errSlackWebhookInvalid
	}
	if parsed.User != nil || parsed.Opaque != "" || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawPath != "" {
		return "", errSlackWebhookInvalid
	}

	scheme := strings.ToLower(parsed.Scheme)
	hostLower := strings.ToLower(parsed.Host)
	if hostLower == "" {
		return "", errSlackWebhookInvalid
	}

	hostAllowed := false
	if hostLower == "hooks.slack.com" && scheme == "https" {
		hostAllowed = true
	} else if len(allowedHosts) > 0 && (scheme == "https" || scheme == "http") {
		for _, allowed := range allowedHosts {
			if strings.EqualFold(strings.TrimSpace(allowed), hostLower) {
				hostAllowed = true
				break
			}
		}
	}
	if !hostAllowed {
		return "", errSlackWebhookInvalid
	}
	if !slackWebhookPathPattern.MatchString(parsed.Path) {
		return "", errSlackWebhookInvalid
	}
	return scheme + "://" + hostLower + parsed.Path, nil
}

func maskSlackWebhookURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "https://hooks.slack.com/services/••••/••••"
	}
	segments := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	lastSeg := ""
	if len(segments) > 0 {
		lastSeg = segments[len(segments)-1]
	}
	suffix := "••••"
	runes := []rune(lastSeg)
	if len(runes) >= 4 {
		suffix = string(runes[len(runes)-4:])
	} else if len(runes) > 0 {
		suffix = string(runes)
	}
	return "https://hooks.slack.com/services/••••/" + suffix
}

// sanitizeSlackTransportError ensures transport errors NEVER leak the raw webhook URL.
func sanitizeSlackTransportError(err error) string {
	if err == nil {
		return ""
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return "Slack webhook request timed out"
		}
	}
	if errors.Is(err, http.ErrUseLastResponse) {
		return "Slack webhook redirect blocked by security policy"
	}
	return "Slack webhook delivery failed"
}
