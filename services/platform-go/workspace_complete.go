package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	userCompleteStorageVersion    = 1
	maxUserAPIKeys                = 25
	maxAPIKeyNameRunes            = 80
	apiKeySecretRandomBytes       = 24 // 48 lowercase hex characters
	maxSpendAlertMonthlyCapUSD    = 100000
	defaultSpendAlertMonthlyCap   = 50
	maxWorkspaceScopes            = 30
	maxScopeNameRunes             = 80
	maxScopeDescriptionRunes      = 240
	maxScopeInstructionsRunes     = 1000
	maxScopePathEntries           = 50
	maxScopePathRunes             = 160
	maxCustomSurfacePoints        = 150
	maxSurfaceTitleRunes          = 120
	maxSurfacePathRunes           = 240
	maxSupplyChainItems           = 200
	maxSupplyChainPkgRunes        = 160
	maxSupplyChainVersionRunes    = 64
	apiKeyLastUsedPersistInterval = time.Minute
)

var (
	errAPIKeyNotFound          = errors.New("api key not found")
	errAPIKeyLimit             = errors.New("api key limit reached")
	errInvalidAPIKey           = errors.New("invalid or revoked api key")
	errAPIKeyMissingScope      = errors.New("api key missing required scope")
	errWorkspaceScopeNotFound  = errors.New("workspace scope not found")
	errWorkspaceScopeLimit     = errors.New("workspace scope limit reached")
	errSurfacePointNotFound    = errors.New("surface point not found")
	errSurfacePointLimit       = errors.New("custom surface point limit reached")
	errSupplyChainItemNotFound = errors.New("supply chain item not found")
	errSupplyChainItemLimit    = errors.New("supply chain item limit reached")
)

// A. Personal API Keys types

type UserAccount = UserProfile

type APIKeyRecord = ApiKeySummary

type apiKeyIndexEntry struct {
	UserID string
	KeyID  string
}

type ApiKeySummary struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// apiKeyRecord is persisted in tenants/<user_id>/complete.json.
// The raw secret is never stored; only its SHA-256 hex digest is persisted.
type apiKeyRecord struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	SecretHash string     `json:"secret_hash"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

func (r apiKeyRecord) toSummary() ApiKeySummary {
	scopes := make([]string, len(r.Scopes))
	copy(scopes, r.Scopes)
	return ApiKeySummary{
		ID:         r.ID,
		Name:       r.Name,
		Prefix:     r.Prefix,
		Scopes:     scopes,
		CreatedAt:  r.CreatedAt,
		LastUsedAt: cloneTimePtr(r.LastUsedAt),
	}
}

// B. Billing, Usage & Spend Alerts types

type BillingUsage struct {
	ReviewsUsed        int `json:"reviews_used"`
	ReviewsLimit       int `json:"reviews_limit"`
	SecurityScansUsed  int `json:"security_scans_used"`
	SecurityScansLimit int `json:"security_scans_limit"`
	APIKeysCount       int `json:"api_keys_count"`
	APIKeysLimit       int `json:"api_keys_limit"`
	RepositoriesCount  int `json:"repositories_count"`
	RepositoriesLimit  int `json:"repositories_limit"`
}

type SpendAlertConfig struct {
	Enabled       bool   `json:"enabled"`
	MonthlyCapUSD int    `json:"monthly_cap_usd"`
	AlertAt80Pct  bool   `json:"alert_at_80_pct"`
	AlertEmail    string `json:"alert_email"`
}

type BillingInvoice struct {
	ID        string    `json:"id"`
	Period    string    `json:"period"`
	AmountUSD float64   `json:"amount_usd"`
	Status    string    `json:"status"`
	IssuedAt  time.Time `json:"issued_at"`
}

type BillingPayload struct {
	Plan               string           `json:"plan"`
	PlanLabel          string           `json:"plan_label"`
	MonthlyPriceUSD    int              `json:"monthly_price_usd"`
	Usage              BillingUsage     `json:"usage"`
	SpendAlert         SpendAlertConfig `json:"spend_alert"`
	Invoices           []BillingInvoice `json:"invoices"`
	Provider           string           `json:"provider"`
	CheckoutEnabled    bool             `json:"checkout_enabled"`
	CheckoutMode       string           `json:"checkout_mode"`
	PortalEnabled      bool             `json:"portal_enabled"`
	SubscriptionStatus string           `json:"subscription_status"`
	CurrentPeriodEnd   *time.Time       `json:"current_period_end,omitempty"`
}

// C. Workspace Rules, Language Presets & Scopes types

type WorkspaceScope struct {
	ID                 string    `json:"id"`
	Name               string    `json:"name"`
	Description        string    `json:"description"`
	RepoPattern        string    `json:"repo_pattern"`
	IncludePaths       []string  `json:"include_paths"`
	ExcludePaths       []string  `json:"exclude_paths"`
	LanguagePresets    []string  `json:"language_presets"`
	ReviewProfile      string    `json:"review_profile"`
	CustomInstructions string    `json:"custom_instructions"`
	Enabled            bool      `json:"enabled"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// D. Security Attack Surface, Supply Chain & Export types

type SurfacePoint struct {
	ID         string    `json:"id"`
	Lane       string    `json:"lane"`
	Title      string    `json:"title"`
	Repository string    `json:"repository"`
	Path       string    `json:"path"`
	Risk       string    `json:"risk"`
	Verified   bool      `json:"verified"`
	Notes      string    `json:"notes,omitempty"`
	Source     string    `json:"source"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type SurfaceKPIs struct {
	VerifiedPct          int `json:"verified_pct"`
	MappedPoints         int `json:"mapped_points"`
	HighCriticalFindings int `json:"high_critical_findings"`
	MonitoredRepos       int `json:"monitored_repos"`
}

type SurfaceLanes struct {
	EntryPoints   []SurfacePoint `json:"entry_points"`
	AuthControls  []SurfacePoint `json:"auth_controls"`
	DataSinks     []SurfacePoint `json:"data_sinks"`
	SecretsConfig []SurfacePoint `json:"secrets_config"`
}

type SurfaceResponse struct {
	KPIs  SurfaceKPIs  `json:"kpis"`
	Lanes SurfaceLanes `json:"lanes"`
}

type SupplyChainItem struct {
	ID          string    `json:"id"`
	Ecosystem   string    `json:"ecosystem"`
	PackageName string    `json:"package_name"`
	Version     string    `json:"version"`
	Repository  string    `json:"repository"`
	Status      string    `json:"status"`
	Severity    string    `json:"severity"`
	AdvisoryID  string    `json:"advisory_id,omitempty"`
	Summary     string    `json:"summary"`
	CheckedAt   time.Time `json:"checked_at"`
}

type SupplyChainSummary struct {
	TotalPackages int    `json:"total_packages"`
	FlaggedCount  int    `json:"flagged_count"`
	CleanCount    int    `json:"clean_count"`
	LastCheckedAt string `json:"last_checked_at,omitempty"`
}

type SupplyChainResponse struct {
	Items   []SupplyChainItem  `json:"items"`
	Summary SupplyChainSummary `json:"summary"`
}

type SecurityExportFinding struct {
	ID         string    `json:"id"`
	Category   string    `json:"category"`
	RuleID     string    `json:"rule_id"`
	Title      string    `json:"title"`
	Severity   string    `json:"severity"`
	Status     string    `json:"status"`
	Repository string    `json:"repository"`
	Location   string    `json:"location"`
	AdvisoryID string    `json:"advisory_id,omitempty"`
	Message    string    `json:"message"`
	Timestamp  time.Time `json:"timestamp"`
}

type SecurityJSONExportSummary struct {
	TotalFindings   int `json:"total_findings"`
	Critical        int `json:"critical"`
	High            int `json:"high"`
	Medium          int `json:"medium"`
	Low             int `json:"low"`
	FlaggedPackages int `json:"flagged_packages"`
}

type SecurityJSONExportReport struct {
	SchemaVersion string                    `json:"schema_version"`
	Tool          string                    `json:"tool"`
	WorkspaceSlug string                    `json:"workspace_slug"`
	ExportedAt    time.Time                 `json:"exported_at"`
	Summary       SecurityJSONExportSummary `json:"summary"`
	Findings      []SecurityExportFinding   `json:"findings"`
}

// Per-tenant persisted record stored at tenants/<user_id>/complete.json.
type userCompleteRecord struct {
	Version              int               `json:"version"`
	UserID               string            `json:"user_id"`
	APIKeys              []apiKeyRecord    `json:"api_keys"`
	SpendAlert           SpendAlertConfig  `json:"spend_alert"`
	SpendAlertSet        bool              `json:"spend_alert_set,omitempty"`
	LastSpendAlertMarker string            `json:"last_spend_alert_marker,omitempty"`
	DodoCustomerID       string            `json:"dodo_customer_id,omitempty"`
	DodoSubscriptionID   string            `json:"dodo_subscription_id,omitempty"`
	SubscriptionStatus   string            `json:"subscription_status,omitempty"`
	CurrentPeriodEnd     *time.Time        `json:"current_period_end,omitempty"`
	Invoices             []BillingInvoice  `json:"invoices,omitempty"`
	ProcessedWebhookIDs  []string          `json:"processed_webhook_ids,omitempty"`
	Scopes               []WorkspaceScope  `json:"scopes"`
	ScopesSeeded         bool              `json:"scopes_seeded,omitempty"`
	SurfacePoints        []SurfacePoint    `json:"surface_points"`
	SupplyChainItems     []SupplyChainItem `json:"supply_chain_items"`
}

func defaultSpendAlertConfig(email string) SpendAlertConfig {
	return SpendAlertConfig{
		Enabled:       false,
		MonthlyCapUSD: defaultSpendAlertMonthlyCap,
		AlertAt80Pct:  true,
		AlertEmail:    email,
	}
}

func newEmptyUserCompleteRecord(userID string) *userCompleteRecord {
	return &userCompleteRecord{
		Version:          userCompleteStorageVersion,
		UserID:           userID,
		APIKeys:          []apiKeyRecord{},
		SpendAlert:       defaultSpendAlertConfig(""),
		Scopes:           []WorkspaceScope{},
		SurfacePoints:    []SurfacePoint{},
		SupplyChainItems: []SupplyChainItem{},
	}
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneAPIKeyRecord(in apiKeyRecord) apiKeyRecord {
	out := in
	out.Scopes = cloneStringSlice(in.Scopes)
	out.LastUsedAt = cloneTimePtr(in.LastUsedAt)
	return out
}

func cloneWorkspaceScope(in WorkspaceScope) WorkspaceScope {
	out := in
	out.IncludePaths = cloneStringSlice(in.IncludePaths)
	out.ExcludePaths = cloneStringSlice(in.ExcludePaths)
	out.LanguagePresets = cloneStringSlice(in.LanguagePresets)
	return out
}

func cloneWorkspaceScopes(in []WorkspaceScope) []WorkspaceScope {
	out := make([]WorkspaceScope, len(in))
	for i, s := range in {
		out[i] = cloneWorkspaceScope(s)
	}
	return out
}

func cloneUserCompleteRecord(in *userCompleteRecord) *userCompleteRecord {
	if in == nil {
		return nil
	}
	out := &userCompleteRecord{
		Version:              in.Version,
		UserID:               in.UserID,
		APIKeys:              make([]apiKeyRecord, len(in.APIKeys)),
		SpendAlert:           in.SpendAlert,
		SpendAlertSet:        in.SpendAlertSet,
		LastSpendAlertMarker: in.LastSpendAlertMarker,
		DodoCustomerID:       in.DodoCustomerID,
		DodoSubscriptionID:   in.DodoSubscriptionID,
		SubscriptionStatus:   in.SubscriptionStatus,
		CurrentPeriodEnd:     cloneTimePtr(in.CurrentPeriodEnd),
		Invoices:             cloneBillingInvoices(in.Invoices),
		ProcessedWebhookIDs:  cloneStringSlice(in.ProcessedWebhookIDs),
		Scopes:               cloneWorkspaceScopes(in.Scopes),
		ScopesSeeded:         in.ScopesSeeded,
		SurfacePoints:        make([]SurfacePoint, len(in.SurfacePoints)),
		SupplyChainItems:     make([]SupplyChainItem, len(in.SupplyChainItems)),
	}
	for i, k := range in.APIKeys {
		out.APIKeys[i] = cloneAPIKeyRecord(k)
	}
	copy(out.SurfacePoints, in.SurfacePoints)
	copy(out.SupplyChainItems, in.SupplyChainItems)
	return out
}

// Persistence helpers on userAccountStore

func (s *userAccountStore) tenantCompletePath(userID string) (string, error) {
	if err := validateUserID(userID); err != nil {
		return "", err
	}
	if s.dir == "" {
		return "", nil
	}
	tenantsRoot := filepath.Join(s.dir, "tenants")
	tenantDir := filepath.Join(tenantsRoot, userID)
	target := filepath.Join(tenantDir, "complete.json")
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
		resolvedTargetPath := filepath.Join(resolvedTenantDir, "complete.json")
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

	return filepath.Join(resolvedRoot, userID, "complete.json"), nil
}

func normalizeCompleteRecordLocked(userID string, rec *userCompleteRecord) {
	rec.Version = userCompleteStorageVersion
	rec.UserID = userID
	if rec.APIKeys == nil {
		rec.APIKeys = []apiKeyRecord{}
	}
	for i := range rec.APIKeys {
		if rec.APIKeys[i].Scopes == nil {
			rec.APIKeys[i].Scopes = []string{}
		}
	}
	if rec.Scopes == nil {
		rec.Scopes = []WorkspaceScope{}
	}
	for i := range rec.Scopes {
		if rec.Scopes[i].IncludePaths == nil {
			rec.Scopes[i].IncludePaths = []string{}
		}
		if rec.Scopes[i].ExcludePaths == nil {
			rec.Scopes[i].ExcludePaths = []string{}
		}
		if rec.Scopes[i].LanguagePresets == nil {
			rec.Scopes[i].LanguagePresets = []string{}
		}
		if !validReviewProfile(rec.Scopes[i].ReviewProfile) {
			rec.Scopes[i].ReviewProfile = "balanced"
		}
	}
	if rec.SurfacePoints == nil {
		rec.SurfacePoints = []SurfacePoint{}
	}
	if rec.SupplyChainItems == nil {
		rec.SupplyChainItems = []SupplyChainItem{}
	}
	if len(rec.Invoices) > 0 {
		rec.Invoices = normalizeBillingInvoices(rec.Invoices)
	}
	if len(rec.ProcessedWebhookIDs) > maxProcessedWebhookIDs {
		rec.ProcessedWebhookIDs = rec.ProcessedWebhookIDs[len(rec.ProcessedWebhookIDs)-maxProcessedWebhookIDs:]
	}
}

func (s *userAccountStore) ensureCompleteLocked(userID string) (*userCompleteRecord, error) {
	if err := validateUserID(userID); err != nil {
		return nil, err
	}
	if s.complete == nil {
		s.complete = make(map[string]*userCompleteRecord)
	}
	if rec, ok := s.complete[userID]; ok {
		normalizeCompleteRecordLocked(userID, rec)
		return rec, nil
	}
	if s.dir != "" {
		filePath, err := s.tenantCompletePath(userID)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(filePath)
		if err == nil {
			var loaded userCompleteRecord
			if err := json.Unmarshal(stripUTF8BOM(data), &loaded); err != nil {
				return nil, fmt.Errorf("parse tenant complete data: %w", err)
			}
			normalizeCompleteRecordLocked(userID, &loaded)
			s.complete[userID] = &loaded
			return &loaded, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read tenant complete data: %w", err)
		}
	}
	rec := newEmptyUserCompleteRecord(userID)
	s.complete[userID] = rec
	return rec, nil
}

func (s *userAccountStore) persistCompleteLocked(userID string, rec *userCompleteRecord) error {
	if s.dir == "" {
		return nil
	}
	filePath, err := s.tenantCompletePath(userID)
	if err != nil {
		return err
	}
	normalizeCompleteRecordLocked(userID, rec)
	payload, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return s.persistTenantSnapshotLocked(userID, "complete.json", filePath, payload)
}

func (s *userAccountStore) rebuildAPIKeyIndexLocked() error {
	s.apiKeyIndex = make(map[string]apiKeyIndexEntry)
	for userID := range s.accountsByID {
		rec, err := s.ensureCompleteLocked(userID)
		if err != nil {
			log.Printf("veriforge platform: failed to index api keys for %s: %v", userID, err)
			continue
		}
		for _, k := range rec.APIKeys {
			if k.SecretHash != "" {
				s.apiKeyIndex[k.SecretHash] = apiKeyIndexEntry{UserID: userID, KeyID: k.ID}
			}
		}
	}
	return nil
}

func apiKeyHasScope(scopes []string, required ...string) bool {
	for _, have := range scopes {
		for _, want := range required {
			if strings.EqualFold(strings.TrimSpace(have), want) {
				return true
			}
		}
	}
	return false
}

// AuthenticateAPIKey validates a personal API key (vf_live_...) against active
// non-revoked keys using SHA-256 indexing + constant-time hash verification,
// updates LastUsedAt atomically, and returns the owning user and key metadata.
func (s *userAccountStore) AuthenticateAPIKey(rawKey string) (*UserAccount, *APIKeyRecord, error) {
	if !strings.HasPrefix(rawKey, "vf_live_") || len(rawKey) > 128 || containsWhitespaceOrControl(rawKey) {
		return nil, nil, errInvalidAPIKey
	}
	hash := sha256HexString(rawKey)

	s.mu.Lock()
	defer s.mu.Unlock()

	idxEntry, ok := s.apiKeyIndex[hash]
	if !ok {
		return nil, nil, errInvalidAPIKey
	}
	acct, ok := s.accountsByID[idxEntry.UserID]
	if !ok {
		delete(s.apiKeyIndex, hash)
		return nil, nil, errInvalidAPIKey
	}
	rec, err := s.ensureCompleteLocked(idxEntry.UserID)
	if err != nil {
		log.Printf("veriforge platform: failed to load complete record during api key auth for %s: %v", sanitizeForLog(idxEntry.UserID), err)
		return nil, nil, errInvalidAPIKey
	}

	matchedIdx := -1
	for i, k := range rec.APIKeys {
		if len(k.SecretHash) == len(hash) && subtle.ConstantTimeCompare([]byte(k.SecretHash), []byte(hash)) == 1 {
			matchedIdx = i
			break
		}
	}
	if matchedIdx < 0 {
		delete(s.apiKeyIndex, hash)
		return nil, nil, errInvalidAPIKey
	}

	now := s.now()
	prevLastUsed := rec.APIKeys[matchedIdx].LastUsedAt
	rec.APIKeys[matchedIdx].LastUsedAt = &now
	if prevLastUsed == nil || now.Sub(*prevLastUsed) >= apiKeyLastUsedPersistInterval {
		if err := s.persistCompleteLocked(idxEntry.UserID, rec); err != nil {
			log.Printf("veriforge platform: failed to persist api key last_used_at for %s: %v", idxEntry.UserID, err)
		}
	}

	userCopy := acct.UserProfile
	keyCopy := rec.APIKeys[matchedIdx].toSummary()
	return &userCopy, &keyCopy, nil
}

// Store operations: A. Personal API Keys

func (s *userAccountStore) listAPIKeys(userID string) ([]ApiKeySummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return nil, err
	}
	out := make([]ApiKeySummary, len(rec.APIKeys))
	for i, k := range rec.APIKeys {
		out[i] = k.toSummary()
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (s *userAccountStore) createAPIKey(userID, name string, scopes []string) (ApiKeySummary, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return ApiKeySummary{}, "", errUserNotFound
	}
	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return ApiKeySummary{}, "", err
	}
	planSpec := planSpecFor(acct.Plan)
	keyLimit := planSpec.APIKeysLimit
	if keyLimit <= 0 || keyLimit > maxUserAPIKeys {
		keyLimit = maxUserAPIKeys
	}
	if len(rec.APIKeys) >= keyLimit {
		return ApiKeySummary{}, "", fmt.Errorf("%w (%d allowed on %s plan)", errAPIKeyLimit, keyLimit, planSpec.Label)
	}

	used := make(map[string]struct{}, len(rec.APIKeys))
	for _, existing := range rec.APIKeys {
		used[existing.ID] = struct{}{}
	}
	keyID, err := generateUniquePrefixedID("key_", used)
	if err != nil {
		return ApiKeySummary{}, "", err
	}

	rawBytes := make([]byte, apiKeySecretRandomBytes)
	if _, err := rand.Read(rawBytes); err != nil {
		return ApiKeySummary{}, "", err
	}
	secretHex := hex.EncodeToString(rawBytes)
	rawSecret := "vf_live_" + secretHex
	prefix := "vf_live_" + secretHex[:8]

	prev := cloneUserCompleteRecord(rec)
	entry := apiKeyRecord{
		ID:         keyID,
		Name:       name,
		Prefix:     prefix,
		SecretHash: sha256HexString(rawSecret),
		Scopes:     cloneStringSlice(scopes),
		CreatedAt:  s.now(),
	}
	rec.APIKeys = append(rec.APIKeys, entry)
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return ApiKeySummary{}, "", err
	}
	if s.apiKeyIndex == nil {
		s.apiKeyIndex = make(map[string]apiKeyIndexEntry)
	}
	s.apiKeyIndex[entry.SecretHash] = apiKeyIndexEntry{UserID: userID, KeyID: entry.ID}
	return entry.toSummary(), rawSecret, nil
}

func (s *userAccountStore) deleteAPIKey(userID, keyID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return err
	}
	idx := -1
	for i, existing := range rec.APIKeys {
		if existing.ID == keyID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errAPIKeyNotFound
	}
	removedHash := rec.APIKeys[idx].SecretHash
	prev := cloneUserCompleteRecord(rec)
	rec.APIKeys = append(rec.APIKeys[:idx], rec.APIKeys[idx+1:]...)
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return err
	}
	if removedHash != "" {
		delete(s.apiKeyIndex, removedHash)
	}
	return nil
}

// Store operations: B. Billing, Usage & Spend Alerts

type billingPlanSpec struct {
	Plan               string
	Label              string
	MonthlyPriceUSD    int
	ReviewsLimit       int
	SecurityScansLimit int
	APIKeysLimit       int
	RepositoriesLimit  int
}

func planSpecFor(plan string) billingPlanSpec {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "pro":
		return billingPlanSpec{
			Plan:               "pro",
			Label:              "Pro",
			MonthlyPriceUSD:    15,
			ReviewsLimit:       200,
			SecurityScansLimit: 150,
			APIKeysLimit:       15,
			RepositoriesLimit:  50,
		}
	case "team":
		return billingPlanSpec{
			Plan:               "team",
			Label:              "Team",
			MonthlyPriceUSD:    30,
			ReviewsLimit:       1000,
			SecurityScansLimit: 1000,
			APIKeysLimit:       25,
			RepositoriesLimit:  200,
		}
	default:
		return billingPlanSpec{
			Plan:               "free",
			Label:              "Free",
			MonthlyPriceUSD:    0,
			ReviewsLimit:       50,
			SecurityScansLimit: 10,
			APIKeysLimit:       3,
			RepositoriesLimit:  5,
		}
	}
}

func buildBillingPayloadLocked(acct *userAccountRecord, dash *userTenantDashboard, comp *userCompleteRecord) BillingPayload {
	return buildBillingPayloadWithMetaLocked(acct, dash, comp, manualBillingProviderMeta())
}

func buildBillingPayloadWithMetaLocked(acct *userAccountRecord, dash *userTenantDashboard, comp *userCompleteRecord, meta billingProviderMeta) BillingPayload {
	spec := planSpecFor(acct.Plan)

	reviewsUsed := 0
	reposCount := 0
	securityScansUsed := 0
	apiKeysCount := 0

	if dash != nil {
		nowUTC := time.Now().UTC()
		for _, rev := range dash.Reviews {
			if rev.RecordedAt.UTC().Year() == nowUTC.Year() && rev.RecordedAt.UTC().Month() == nowUTC.Month() {
				reviewsUsed++
			}
		}
		reposCount = len(dash.Repositories)
		for _, rev := range dash.Reviews {
			if strings.EqualFold(strings.TrimSpace(rev.Status), "completed") {
				securityScansUsed++
			}
		}
	}
	if comp != nil {
		apiKeysCount = len(comp.APIKeys)
		securityScansUsed += len(comp.SupplyChainItems)
	}

	spendAlert := defaultSpendAlertConfig(acct.Email)
	if comp != nil && comp.SpendAlertSet {
		spendAlert = comp.SpendAlert
	}

	if meta.Provider == "" {
		meta = manualBillingProviderMeta()
	}

	invoices := []BillingInvoice{}
	subStatus := "none"
	var periodEnd *time.Time
	hasCustomerID := false
	if comp != nil {
		invoices = cloneBillingInvoices(comp.Invoices)
		subStatus = normalizeSubscriptionStatus(comp.SubscriptionStatus)
		periodEnd = cloneTimePtr(comp.CurrentPeriodEnd)
		hasCustomerID = strings.TrimSpace(comp.DodoCustomerID) != ""
	}

	return BillingPayload{
		Plan:            spec.Plan,
		PlanLabel:       spec.Label,
		MonthlyPriceUSD: spec.MonthlyPriceUSD,
		Usage: BillingUsage{
			ReviewsUsed:        reviewsUsed,
			ReviewsLimit:       spec.ReviewsLimit,
			SecurityScansUsed:  securityScansUsed,
			SecurityScansLimit: spec.SecurityScansLimit,
			APIKeysCount:       apiKeysCount,
			APIKeysLimit:       spec.APIKeysLimit,
			RepositoriesCount:  reposCount,
			RepositoriesLimit:  spec.RepositoriesLimit,
		},
		SpendAlert:         spendAlert,
		Invoices:           invoices,
		Provider:           meta.Provider,
		CheckoutEnabled:    meta.CheckoutEnabled,
		CheckoutMode:       meta.CheckoutMode,
		PortalEnabled:      meta.CheckoutEnabled && hasCustomerID,
		SubscriptionStatus: subStatus,
		CurrentPeriodEnd:   periodEnd,
	}
}

func (s *userAccountStore) getBilling(userID string) (BillingPayload, error) {
	return s.getBillingWithMeta(userID, manualBillingProviderMeta())
}

func (s *userAccountStore) getBillingWithMeta(userID string, meta billingProviderMeta) (BillingPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return BillingPayload{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return BillingPayload{}, err
	}
	comp, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return BillingPayload{}, err
	}
	return buildBillingPayloadWithMetaLocked(acct, dash, comp, meta), nil
}

type billingPatch struct {
	Plan          *string
	HasSpendAlert bool
	Enabled       *bool
	MonthlyCapUSD *int
	AlertAt80Pct  *bool
	AlertEmail    *string
}

func (s *userAccountStore) updateBilling(userID string, patch billingPatch) (BillingPayload, error) {
	return s.updateBillingWithMeta(userID, patch, manualBillingProviderMeta())
}

// updateBillingWithMeta persists spend-alert and plan updates atomically with rollback.
func (s *userAccountStore) updateBillingWithMeta(userID string, patch billingPatch, meta billingProviderMeta) (BillingPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return BillingPayload{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return BillingPayload{}, err
	}
	comp, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return BillingPayload{}, err
	}

	prevAcct := *acct
	prevComp := cloneUserCompleteRecord(comp)

	accountChanged := false
	if patch.Plan != nil && acct.Plan != *patch.Plan {
		acct.Plan = *patch.Plan
		accountChanged = true
	}

	completeChanged := false
	if patch.HasSpendAlert {
		nextAlert := defaultSpendAlertConfig(acct.Email)
		if comp.SpendAlertSet {
			nextAlert = comp.SpendAlert
		}
		if patch.Enabled != nil {
			nextAlert.Enabled = *patch.Enabled
		}
		if patch.MonthlyCapUSD != nil {
			nextAlert.MonthlyCapUSD = *patch.MonthlyCapUSD
		}
		if patch.AlertAt80Pct != nil {
			nextAlert.AlertAt80Pct = *patch.AlertAt80Pct
		}
		if patch.AlertEmail != nil {
			nextAlert.AlertEmail = *patch.AlertEmail
		}
		if nextAlert.Enabled && strings.TrimSpace(nextAlert.AlertEmail) == "" {
			nextAlert.AlertEmail = acct.Email
		}
		comp.SpendAlert = nextAlert
		comp.SpendAlertSet = true
		completeChanged = true
	}

	// Persist per-tenant complete.json before global accounts.json so a
	// per-tenant write failure never requires rolling back accounts.json.
	if completeChanged {
		if err := s.persistCompleteLocked(userID, comp); err != nil {
			*acct = prevAcct
			s.complete[userID] = prevComp
			return BillingPayload{}, err
		}
	}
	if accountChanged {
		if err := s.persistAccountsLocked(); err != nil {
			*acct = prevAcct
			s.complete[userID] = prevComp
			if completeChanged {
				if rbErr := s.persistCompleteLocked(userID, prevComp); rbErr != nil {
					log.Printf("veriforge platform: failed to roll back complete.json after billing accounts failure for %s: %v", userID, rbErr)
				}
			}
			return BillingPayload{}, err
		}
	}

	return buildBillingPayloadWithMetaLocked(acct, dash, comp, meta), nil
}

type spendAlertNotification struct {
	ToEmail         string
	PlanLabel       string
	ThresholdPct    int
	CurrentSpendUSD int
	MonthlyCapUSD   int
	ReviewsUsed     int
	ReviewsLimit    int
}

// evaluateAndMarkSpendAlert checks if a user's spend alert threshold has been
// crossed for the current billing period and atomically records the alert
// marker so notifications are sent at most once per (month, threshold).
func (s *userAccountStore) evaluateAndMarkSpendAlert(userID string) (*spendAlertNotification, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return nil, nil
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return nil, err
	}
	comp, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return nil, err
	}
	billing := buildBillingPayloadLocked(acct, dash, comp)
	alert := billing.SpendAlert
	if !alert.Enabled || alert.MonthlyCapUSD <= 0 {
		return nil, nil
	}

	toEmail := strings.TrimSpace(alert.AlertEmail)
	if toEmail == "" {
		toEmail = acct.Email
	}
	if toEmail == "" {
		return nil, nil
	}

	// Compute both dollar-cap ratio and review-quota ratio.
	spendRatio := float64(billing.MonthlyPriceUSD) / float64(alert.MonthlyCapUSD)
	usageRatio := 0.0
	if billing.Usage.ReviewsLimit > 0 {
		usageRatio = float64(billing.Usage.ReviewsUsed) / float64(billing.Usage.ReviewsLimit)
	}
	maxRatio := spendRatio
	if usageRatio > maxRatio {
		maxRatio = usageRatio
	}

	thresholdPct := 0
	if maxRatio >= 1.0 {
		thresholdPct = 100
	} else if alert.AlertAt80Pct && maxRatio >= 0.80 {
		thresholdPct = 80
	}
	if thresholdPct == 0 {
		return nil, nil
	}

	period := s.now().UTC().Format("2006-01")
	marker := fmt.Sprintf("%s:%d", period, thresholdPct)
	if comp.LastSpendAlertMarker == marker {
		return nil, nil
	}
	// Do not downgrade from 100% alert back to 80% in the same period.
	if thresholdPct == 80 && comp.LastSpendAlertMarker == period+":100" {
		return nil, nil
	}

	prev := cloneUserCompleteRecord(comp)
	comp.LastSpendAlertMarker = marker
	if err := s.persistCompleteLocked(userID, comp); err != nil {
		s.complete[userID] = prev
		return nil, err
	}

	return &spendAlertNotification{
		ToEmail:         toEmail,
		PlanLabel:       billing.PlanLabel,
		ThresholdPct:    thresholdPct,
		CurrentSpendUSD: billing.MonthlyPriceUSD,
		MonthlyCapUSD:   alert.MonthlyCapUSD,
		ReviewsUsed:     billing.Usage.ReviewsUsed,
		ReviewsLimit:    billing.Usage.ReviewsLimit,
	}, nil
}

func (svc *userAccountService) maybeNotifySpendAlert(userID string) {
	if svc == nil || svc.store == nil || svc.mailer == nil {
		return
	}
	notif, err := svc.store.evaluateAndMarkSpendAlert(userID)
	if err != nil {
		log.Printf("veriforge platform: spend alert evaluation failed for %s: %v", userID, err)
		return
	}
	if notif == nil {
		return
	}
	svc.mailer.SendSpendAlertAsync(
		notif.ToEmail,
		notif.PlanLabel,
		notif.ThresholdPct,
		notif.CurrentSpendUSD,
		notif.MonthlyCapUSD,
		notif.ReviewsUsed,
		notif.ReviewsLimit,
	)
}

// Store operations: C. Workspace Rules, Language Presets & Scopes

func deterministicDefaultScopeID(userID string) string {
	sum := sha256.Sum256([]byte(userID + "\x00default-organization-rules"))
	return "scp_" + hex.EncodeToString(sum[:6])
}

func buildDefaultWorkspaceScope(userID string, now time.Time) WorkspaceScope {
	return WorkspaceScope{
		ID:                 deterministicDefaultScopeID(userID),
		Name:               "Default Organization Rules",
		Description:        "Baseline Veriforge review configuration applied across connected repositories.",
		RepoPattern:        "*",
		IncludePaths:       []string{"**/*"},
		ExcludePaths:       []string{"dist/**", "node_modules/**", "vendor/**"},
		LanguagePresets:    []string{"typescript", "go"},
		ReviewProfile:      "balanced",
		CustomInstructions: "",
		Enabled:            true,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
}

func (s *userAccountStore) listScopes(userID string) ([]WorkspaceScope, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return nil, "", err
	}
	if !rec.ScopesSeeded && len(rec.Scopes) == 0 {
		prev := cloneUserCompleteRecord(rec)
		rec.Scopes = []WorkspaceScope{buildDefaultWorkspaceScope(userID, s.now())}
		rec.ScopesSeeded = true
		if err := s.persistCompleteLocked(userID, rec); err != nil {
			s.complete[userID] = prev
			return nil, "", err
		}
	}
	scopes := cloneWorkspaceScopes(rec.Scopes)
	return scopes, renderScopesYAML(scopes), nil
}

func (s *userAccountStore) createScope(userID string, input WorkspaceScope) (WorkspaceScope, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return WorkspaceScope{}, "", err
	}
	if len(rec.Scopes) >= maxWorkspaceScopes {
		return WorkspaceScope{}, "", errWorkspaceScopeLimit
	}
	used := make(map[string]struct{}, len(rec.Scopes))
	for _, existing := range rec.Scopes {
		used[existing.ID] = struct{}{}
	}
	scopeID, err := generateUniquePrefixedID("scp_", used)
	if err != nil {
		return WorkspaceScope{}, "", err
	}

	now := s.now()
	created := cloneWorkspaceScope(input)
	created.ID = scopeID
	created.CreatedAt = now
	created.UpdatedAt = now

	prev := cloneUserCompleteRecord(rec)
	rec.Scopes = append(rec.Scopes, created)
	rec.ScopesSeeded = true
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return WorkspaceScope{}, "", err
	}
	scopes := cloneWorkspaceScopes(rec.Scopes)
	return cloneWorkspaceScope(created), renderScopesYAML(scopes), nil
}

type scopePatch struct {
	Name               *string
	Description        *string
	RepoPattern        *string
	IncludePaths       []string
	HasIncludePaths    bool
	ExcludePaths       []string
	HasExcludePaths    bool
	LanguagePresets    []string
	HasLanguagePresets bool
	ReviewProfile      *string
	CustomInstructions *string
	Enabled            *bool
}

func (s *userAccountStore) updateScope(userID, scopeID string, patch scopePatch) (WorkspaceScope, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return WorkspaceScope{}, "", err
	}
	idx := -1
	for i, existing := range rec.Scopes {
		if existing.ID == scopeID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return WorkspaceScope{}, "", errWorkspaceScopeNotFound
	}

	prev := cloneUserCompleteRecord(rec)
	updated := cloneWorkspaceScope(rec.Scopes[idx])
	if patch.Name != nil {
		updated.Name = *patch.Name
	}
	if patch.Description != nil {
		updated.Description = *patch.Description
	}
	if patch.RepoPattern != nil {
		updated.RepoPattern = *patch.RepoPattern
	}
	if patch.HasIncludePaths {
		updated.IncludePaths = cloneStringSlice(patch.IncludePaths)
	}
	if patch.HasExcludePaths {
		updated.ExcludePaths = cloneStringSlice(patch.ExcludePaths)
	}
	if patch.HasLanguagePresets {
		updated.LanguagePresets = cloneStringSlice(patch.LanguagePresets)
	}
	if patch.ReviewProfile != nil {
		updated.ReviewProfile = *patch.ReviewProfile
	}
	if patch.CustomInstructions != nil {
		updated.CustomInstructions = *patch.CustomInstructions
	}
	if patch.Enabled != nil {
		updated.Enabled = *patch.Enabled
	}
	updated.UpdatedAt = s.now()
	rec.Scopes[idx] = updated

	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return WorkspaceScope{}, "", err
	}
	scopes := cloneWorkspaceScopes(rec.Scopes)
	return cloneWorkspaceScope(updated), renderScopesYAML(scopes), nil
}

func (s *userAccountStore) deleteScope(userID, scopeID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return "", err
	}
	idx := -1
	for i, existing := range rec.Scopes {
		if existing.ID == scopeID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", errWorkspaceScopeNotFound
	}

	prev := cloneUserCompleteRecord(rec)
	rec.Scopes = append(rec.Scopes[:idx], rec.Scopes[idx+1:]...)
	rec.ScopesSeeded = true
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return "", err
	}
	scopes := cloneWorkspaceScopes(rec.Scopes)
	return renderScopesYAML(scopes), nil
}

func yamlQuoteString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func writeYAMLStringList(b *strings.Builder, key string, items []string) {
	if len(items) == 0 {
		fmt.Fprintf(b, "    %s: []\n", key)
		return
	}
	fmt.Fprintf(b, "    %s:\n", key)
	for _, item := range items {
		fmt.Fprintf(b, "      - %s\n", yamlQuoteString(item))
	}
}

func renderScopesYAML(scopes []WorkspaceScope) string {
	var b strings.Builder
	b.WriteString("version: 1\n")
	if len(scopes) == 0 {
		b.WriteString("scopes: []\n")
		return b.String()
	}
	b.WriteString("scopes:\n")
	for _, sc := range scopes {
		fmt.Fprintf(&b, "  - id: %s\n", yamlQuoteString(sc.ID))
		fmt.Fprintf(&b, "    name: %s\n", yamlQuoteString(sc.Name))
		fmt.Fprintf(&b, "    description: %s\n", yamlQuoteString(sc.Description))
		fmt.Fprintf(&b, "    repo_pattern: %s\n", yamlQuoteString(sc.RepoPattern))
		fmt.Fprintf(&b, "    enabled: %t\n", sc.Enabled)
		fmt.Fprintf(&b, "    review_profile: %s\n", yamlQuoteString(sc.ReviewProfile))
		writeYAMLStringList(&b, "language_presets", sc.LanguagePresets)
		writeYAMLStringList(&b, "include_paths", sc.IncludePaths)
		writeYAMLStringList(&b, "exclude_paths", sc.ExcludePaths)
		fmt.Fprintf(&b, "    custom_instructions: %s\n", yamlQuoteString(sc.CustomInstructions))
	}
	return b.String()
}

// Store operations: D1. Security Attack Surface

func deterministicSurfaceID(userID, kind, key string) string {
	sum := sha256.Sum256([]byte(userID + "\x00" + kind + "\x00" + key))
	return "srf_" + hex.EncodeToString(sum[:6])
}

func classifyTriageSurfaceLane(item TriageItem) string {
	haystack := strings.ToLower(item.Title + " " + item.Notes)
	switch {
	case strings.Contains(haystack, "secret") ||
		strings.Contains(haystack, "api key") ||
		strings.Contains(haystack, "credential") ||
		strings.Contains(haystack, "env") ||
		strings.Contains(haystack, "config") ||
		strings.Contains(haystack, "token"):
		return "secrets_config"
	case strings.Contains(haystack, "auth") ||
		strings.Contains(haystack, "session") ||
		strings.Contains(haystack, "csrf") ||
		strings.Contains(haystack, "oauth") ||
		strings.Contains(haystack, "rbac") ||
		strings.Contains(haystack, "jwt") ||
		strings.Contains(haystack, "permission"):
		return "auth_controls"
	case strings.Contains(haystack, "sql") ||
		strings.Contains(haystack, "query") ||
		strings.Contains(haystack, "sink") ||
		strings.Contains(haystack, "xss") ||
		strings.Contains(haystack, "inject") ||
		strings.Contains(haystack, "database") ||
		strings.Contains(haystack, "storage") ||
		strings.Contains(haystack, "exec"):
		return "data_sinks"
	default:
		return "entry_points"
	}
}

func normalizeRiskLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "low":
		return "low"
	default:
		return "medium"
	}
}

func (s *userAccountStore) getSecuritySurface(userID string) (SurfaceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return SurfaceResponse{}, err
	}
	feat, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return SurfaceResponse{}, err
	}
	comp, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return SurfaceResponse{}, err
	}
	return buildSecuritySurfaceLocked(userID, dash, feat, comp, s.now()), nil
}

func buildSecuritySurfaceLocked(userID string, dash *userTenantDashboard, feat *userFeaturesRecord, comp *userCompleteRecord, now time.Time) SurfaceResponse {
	lanes := SurfaceLanes{
		EntryPoints:   []SurfacePoint{},
		AuthControls:  []SurfacePoint{},
		DataSinks:     []SurfacePoint{},
		SecretsConfig: []SurfacePoint{},
	}
	monitoredRepos := make(map[string]struct{})
	addMonitoredRepo := func(repo string) {
		norm := strings.ToLower(strings.TrimSpace(repo))
		if norm != "" {
			monitoredRepos[norm] = struct{}{}
		}
	}

	reposWithCompletedReview := make(map[string]struct{}, len(dash.Reviews))
	for _, rev := range dash.Reviews {
		if strings.EqualFold(strings.TrimSpace(rev.Status), "completed") {
			if norm := strings.ToLower(strings.TrimSpace(rev.Repository)); norm != "" {
				reposWithCompletedReview[norm] = struct{}{}
			}
		}
	}

	allPoints := make([]SurfacePoint, 0, len(comp.SurfacePoints)+len(dash.Repositories)*2+len(dash.Reviews)+len(feat.TriageItems))

	// Auto-derived points from connected repositories.
	for _, repo := range dash.Repositories {
		addMonitoredRepo(repo.FullName)
		_, hasCompletedReview := reposWithCompletedReview[strings.ToLower(strings.TrimSpace(repo.FullName))]
		allPoints = append(allPoints,
			SurfacePoint{
				ID:         deterministicSurfaceID(userID, "repo-ingress", repo.ID),
				Lane:       "entry_points",
				Title:      "HTTP & Webhook Ingress",
				Repository: repo.FullName,
				Path:       "api/routes",
				Risk:       "medium",
				Verified:   hasCompletedReview,
				Notes:      fmt.Sprintf("Tracked default branch %s", repo.DefaultBranch),
				Source:     "auto",
				UpdatedAt:  repo.AddedAt,
			},
			SurfacePoint{
				ID:         deterministicSurfaceID(userID, "repo-auth", repo.ID),
				Lane:       "auth_controls",
				Title:      "Session & Access Verification",
				Repository: repo.FullName,
				Path:       "auth/middleware",
				Risk:       "high",
				Verified:   hasCompletedReview,
				Notes:      "Derived from connected repository security baseline",
				Source:     "auto",
				UpdatedAt:  repo.AddedAt,
			},
		)
	}

	// Auto-derived points from review findings.
	for _, rev := range dash.Reviews {
		addMonitoredRepo(rev.Repository)
		if rev.FindingsCount <= 0 && rev.HighCriticalCount <= 0 {
			continue
		}
		risk := "medium"
		lane := "entry_points"
		if rev.HighCriticalCount >= 3 {
			risk = "critical"
			lane = "data_sinks"
		} else if rev.HighCriticalCount > 0 {
			risk = "high"
			lane = "data_sinks"
		}
		verified := rev.CitationsVerified != nil && *rev.CitationsVerified > 0
		title := fmt.Sprintf("Review Findings (%s)", rev.JobID)
		if rev.PullRequest != nil {
			title = fmt.Sprintf("PR #%d Security Findings", *rev.PullRequest)
		}
		pathLabel := fmt.Sprintf("reviews/%s", rev.JobID)
		if rev.PullRequest != nil {
			pathLabel = fmt.Sprintf("pull/%d", *rev.PullRequest)
		}
		allPoints = append(allPoints, SurfacePoint{
			ID:         deterministicSurfaceID(userID, "review", rev.JobID),
			Lane:       lane,
			Title:      title,
			Repository: rev.Repository,
			Path:       pathLabel,
			Risk:       risk,
			Verified:   verified,
			Notes:      fmt.Sprintf("%d findings (%d high/critical)", rev.FindingsCount, rev.HighCriticalCount),
			Source:     "auto",
			UpdatedAt:  rev.RecordedAt,
		})
	}

	// Auto-derived points from non-dismissed triage items.
	for _, item := range feat.TriageItems {
		addMonitoredRepo(item.Repository)
		if item.Status == "dismissed" {
			continue
		}
		pathLabel := "triage/" + item.ID
		if item.PullRequest != nil {
			pathLabel = fmt.Sprintf("pull/%d", *item.PullRequest)
		}
		allPoints = append(allPoints, SurfacePoint{
			ID:         deterministicSurfaceID(userID, "triage", item.ID),
			Lane:       classifyTriageSurfaceLane(item),
			Title:      item.Title,
			Repository: item.Repository,
			Path:       pathLabel,
			Risk:       normalizeRiskLevel(item.Severity),
			Verified:   item.Status == "resolved",
			Notes:      item.Notes,
			Source:     "auto",
			UpdatedAt:  item.UpdatedAt,
		})
	}

	// Include supply-chain repositories in monitored count.
	for _, sc := range comp.SupplyChainItems {
		addMonitoredRepo(sc.Repository)
	}

	// User-added custom surface points.
	for _, pt := range comp.SurfacePoints {
		addMonitoredRepo(pt.Repository)
		cp := pt
		cp.Source = "custom"
		allPoints = append(allPoints, cp)
	}

	// Sort deterministically: updated_at desc, id asc.
	sort.Slice(allPoints, func(i, j int) bool {
		if allPoints[i].UpdatedAt.Equal(allPoints[j].UpdatedAt) {
			return allPoints[i].ID < allPoints[j].ID
		}
		return allPoints[i].UpdatedAt.After(allPoints[j].UpdatedAt)
	})

	verifiedCount := 0
	highCriticalCount := 0
	for _, pt := range allPoints {
		if pt.Verified {
			verifiedCount++
		}
		if pt.Risk == "critical" || pt.Risk == "high" {
			highCriticalCount++
		}
		switch pt.Lane {
		case "entry_points":
			lanes.EntryPoints = append(lanes.EntryPoints, pt)
		case "auth_controls":
			lanes.AuthControls = append(lanes.AuthControls, pt)
		case "data_sinks":
			lanes.DataSinks = append(lanes.DataSinks, pt)
		case "secrets_config":
			lanes.SecretsConfig = append(lanes.SecretsConfig, pt)
		}
	}

	mapped := len(allPoints)
	verifiedPct := 0
	if mapped > 0 {
		verifiedPct = int(math.Round(float64(verifiedCount) * 100.0 / float64(mapped)))
	}

	return SurfaceResponse{
		KPIs: SurfaceKPIs{
			VerifiedPct:          verifiedPct,
			MappedPoints:         mapped,
			HighCriticalFindings: highCriticalCount,
			MonitoredRepos:       len(monitoredRepos),
		},
		Lanes: lanes,
	}
}

func (s *userAccountStore) createSurfacePoint(userID string, input SurfacePoint) (SurfacePoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return SurfacePoint{}, err
	}
	if len(rec.SurfacePoints) >= maxCustomSurfacePoints {
		return SurfacePoint{}, errSurfacePointLimit
	}
	used := make(map[string]struct{}, len(rec.SurfacePoints))
	for _, existing := range rec.SurfacePoints {
		used[existing.ID] = struct{}{}
	}
	ptID, err := generateUniquePrefixedID("srf_", used)
	if err != nil {
		return SurfacePoint{}, err
	}

	created := input
	created.ID = ptID
	created.Source = "custom"
	created.UpdatedAt = s.now()

	prev := cloneUserCompleteRecord(rec)
	rec.SurfacePoints = append(rec.SurfacePoints, created)
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return SurfacePoint{}, err
	}
	return created, nil
}

func (s *userAccountStore) deleteSurfacePoint(userID, pointID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return err
	}
	idx := -1
	for i, existing := range rec.SurfacePoints {
		if existing.ID == pointID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errSurfacePointNotFound
	}

	prev := cloneUserCompleteRecord(rec)
	rec.SurfacePoints = append(rec.SurfacePoints[:idx], rec.SurfacePoints[idx+1:]...)
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return err
	}
	return nil
}

// Store operations: D2. Supply Chain Security

type supplyChainAdvisory struct {
	Severity   string
	AdvisoryID string
	Summary    string
}

var knownSupplyChainAdvisories = map[string]supplyChainAdvisory{
	"npm:event-stream@3.3.6": {
		Severity:   "critical",
		AdvisoryID: "GHSA-mh6f-8j2x-4483",
		Summary:    "Malicious flatmap-stream dependency injected in event-stream 3.3.6",
	},
	"npm:lodash@4.17.15": {
		Severity:   "high",
		AdvisoryID: "GHSA-p6mc-m468-83gw",
		Summary:    "Prototype pollution vulnerability in lodash 4.17.15",
	},
	"npm:ua-parser-js@0.7.29": {
		Severity:   "critical",
		AdvisoryID: "GHSA-pjwm-rvh2-c87w",
		Summary:    "Compromised release with credential/cryptominer payload in ua-parser-js 0.7.29",
	},
	"npm:colors@1.4.44-liberty-2": {
		Severity:   "high",
		AdvisoryID: "GHSA-2w3g-5x7r-8p9v",
		Summary:    "Sabotaged release causing infinite loop denial of service in colors 1.4.44-liberty-2",
	},
	"pypi:urllib3@1.26.4": {
		Severity:   "high",
		AdvisoryID: "GHSA-q2q7-5pp4-w6pg",
		Summary:    "Catastrophic backtracking ReDoS in URL authority parsing in urllib3 1.26.4",
	},
	"go:golang.org/x/net@0.17.0": {
		Severity:   "high",
		AdvisoryID: "GHSA-4374-p667-p6c8",
		Summary:    "HTTP/2 Rapid Reset denial-of-service vulnerability in golang.org/x/net 0.17.0",
	},
	"cargo:openssl@0.10.54": {
		Severity:   "high",
		AdvisoryID: "GHSA-7w7j-3832-3m3c",
		Summary:    "Memory safety issue in X509Name::append_entry_by_text in openssl 0.10.54",
	},
}

func evaluateSupplyChainPackage(ecosystem, pkgName, version string) (status, severity, advisoryID, summary string) {
	normEco := strings.ToLower(strings.TrimSpace(ecosystem))
	normPkg := strings.ToLower(strings.TrimSpace(pkgName))
	normVer := strings.ToLower(strings.TrimSpace(version))
	if normEco == "go" {
		normVer = strings.TrimPrefix(normVer, "v")
	}
	key := normEco + ":" + normPkg + "@" + normVer
	if adv, ok := knownSupplyChainAdvisories[key]; ok {
		return "flagged", adv.Severity, adv.AdvisoryID, adv.Summary
	}
	return "clean", "none", "", fmt.Sprintf("No known advisories matched for %s@%s (%s)", pkgName, version, normEco)
}

func (s *userAccountStore) listSupplyChain(userID string) (SupplyChainResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return SupplyChainResponse{}, err
	}
	return buildSupplyChainResponseLocked(rec), nil
}

func buildSupplyChainResponseLocked(rec *userCompleteRecord) SupplyChainResponse {
	items := make([]SupplyChainItem, len(rec.SupplyChainItems))
	copy(items, rec.SupplyChainItems)
	sort.Slice(items, func(i, j int) bool {
		if items[i].CheckedAt.Equal(items[j].CheckedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CheckedAt.After(items[j].CheckedAt)
	})

	summary := SupplyChainSummary{
		TotalPackages: len(items),
	}
	if len(items) > 0 {
		summary.LastCheckedAt = items[0].CheckedAt.UTC().Format(time.RFC3339)
	}
	for _, it := range items {
		if it.Status == "flagged" {
			summary.FlaggedCount++
		} else {
			summary.CleanCount++
		}
	}
	return SupplyChainResponse{
		Items:   items,
		Summary: summary,
	}
}

func (s *userAccountStore) createSupplyChainItem(userID, ecosystem, pkgName, version, repository string) (SupplyChainItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return SupplyChainItem{}, err
	}
	if len(rec.SupplyChainItems) >= maxSupplyChainItems {
		return SupplyChainItem{}, errSupplyChainItemLimit
	}
	used := make(map[string]struct{}, len(rec.SupplyChainItems))
	for _, existing := range rec.SupplyChainItems {
		used[existing.ID] = struct{}{}
	}
	pkgID, err := generateUniquePrefixedID("pkg_", used)
	if err != nil {
		return SupplyChainItem{}, err
	}

	status, severity, advisoryID, summary := evaluateSupplyChainPackage(ecosystem, pkgName, version)
	created := SupplyChainItem{
		ID:          pkgID,
		Ecosystem:   ecosystem,
		PackageName: pkgName,
		Version:     version,
		Repository:  repository,
		Status:      status,
		Severity:    severity,
		AdvisoryID:  advisoryID,
		Summary:     summary,
		CheckedAt:   s.now(),
	}

	prev := cloneUserCompleteRecord(rec)
	rec.SupplyChainItems = append(rec.SupplyChainItems, created)
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return SupplyChainItem{}, err
	}
	return created, nil
}

func (s *userAccountStore) deleteSupplyChainItem(userID, itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return err
	}
	idx := -1
	for i, existing := range rec.SupplyChainItems {
		if existing.ID == itemID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errSupplyChainItemNotFound
	}

	prev := cloneUserCompleteRecord(rec)
	rec.SupplyChainItems = append(rec.SupplyChainItems[:idx], rec.SupplyChainItems[idx+1:]...)
	if err := s.persistCompleteLocked(userID, rec); err != nil {
		s.complete[userID] = prev
		return err
	}
	return nil
}

// Store operations: D3. Security Export (SARIF 2.1.0 / JSON / CSV)

func (s *userAccountStore) collectSecurityExport(userID string) (SecurityJSONExportReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return SecurityJSONExportReport{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return SecurityJSONExportReport{}, err
	}
	feat, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return SecurityJSONExportReport{}, err
	}
	comp, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return SecurityJSONExportReport{}, err
	}

	findings := make([]SecurityExportFinding, 0)
	flaggedPackages := 0

	for _, item := range feat.TriageItems {
		if item.Status == "dismissed" {
			continue
		}
		sev := normalizeRiskLevel(item.Severity)
		msg := item.Title
		if item.Notes != "" {
			msg = item.Title + " — " + item.Notes
		}
		loc := item.Repository
		if item.PullRequest != nil {
			loc = fmt.Sprintf("%s#pr-%d", item.Repository, *item.PullRequest)
		}
		findings = append(findings, SecurityExportFinding{
			ID:         item.ID,
			Category:   "triage",
			RuleID:     "VERIFORGE-TRIAGE-" + strings.ToUpper(sev),
			Title:      item.Title,
			Severity:   sev,
			Status:     item.Status,
			Repository: item.Repository,
			Location:   loc,
			Message:    msg,
			Timestamp:  item.UpdatedAt,
		})
	}

	for _, sc := range comp.SupplyChainItems {
		if sc.Status != "flagged" {
			continue
		}
		flaggedPackages++
		sev := normalizeRiskLevel(sc.Severity)
		ruleID := sc.AdvisoryID
		if ruleID == "" {
			ruleID = "VERIFORGE-SUPPLY-CHAIN"
		}
		findings = append(findings, SecurityExportFinding{
			ID:         sc.ID,
			Category:   "supply_chain",
			RuleID:     ruleID,
			Title:      fmt.Sprintf("%s@%s (%s)", sc.PackageName, sc.Version, sc.Ecosystem),
			Severity:   sev,
			Status:     sc.Status,
			Repository: sc.Repository,
			Location:   fmt.Sprintf("%s:%s@%s", sc.Ecosystem, sc.PackageName, sc.Version),
			AdvisoryID: sc.AdvisoryID,
			Message:    sc.Summary,
			Timestamp:  sc.CheckedAt,
		})
	}

	for _, pt := range comp.SurfacePoints {
		sev := normalizeRiskLevel(pt.Risk)
		status := "unverified"
		if pt.Verified {
			status = "verified"
		}
		msg := pt.Title
		if pt.Notes != "" {
			msg = pt.Title + " — " + pt.Notes
		}
		findings = append(findings, SecurityExportFinding{
			ID:         pt.ID,
			Category:   "attack_surface",
			RuleID:     "VERIFORGE-SURFACE-" + strings.ToUpper(pt.Lane),
			Title:      pt.Title,
			Severity:   sev,
			Status:     status,
			Repository: pt.Repository,
			Location:   pt.Path,
			Message:    msg,
			Timestamp:  pt.UpdatedAt,
		})
	}

	for _, rev := range dash.Reviews {
		if rev.FindingsCount <= 0 && rev.HighCriticalCount <= 0 {
			continue
		}
		sev := "medium"
		if rev.HighCriticalCount >= 3 {
			sev = "critical"
		} else if rev.HighCriticalCount > 0 {
			sev = "high"
		}
		title := fmt.Sprintf("Review %s findings", rev.JobID)
		loc := rev.Repository
		if rev.PullRequest != nil {
			title = fmt.Sprintf("PR #%d review findings", *rev.PullRequest)
			loc = fmt.Sprintf("%s#pr-%d", rev.Repository, *rev.PullRequest)
		}
		findings = append(findings, SecurityExportFinding{
			ID:         rev.JobID,
			Category:   "review",
			RuleID:     "VERIFORGE-REVIEW-" + strings.ToUpper(sev),
			Title:      title,
			Severity:   sev,
			Status:     rev.Status,
			Repository: rev.Repository,
			Location:   loc,
			Message:    fmt.Sprintf("%d total findings (%d high/critical)", rev.FindingsCount, rev.HighCriticalCount),
			Timestamp:  rev.RecordedAt,
		})
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Timestamp.Equal(findings[j].Timestamp) {
			return findings[i].ID < findings[j].ID
		}
		return findings[i].Timestamp.After(findings[j].Timestamp)
	})

	summary := SecurityJSONExportSummary{
		TotalFindings:   len(findings),
		FlaggedPackages: flaggedPackages,
	}
	for _, f := range findings {
		switch f.Severity {
		case "critical":
			summary.Critical++
		case "high":
			summary.High++
		case "medium":
			summary.Medium++
		default:
			summary.Low++
		}
	}

	return SecurityJSONExportReport{
		SchemaVersion: "1.0",
		Tool:          "Veriforge",
		WorkspaceSlug: acct.WorkspaceSlug,
		ExportedAt:    s.now(),
		Summary:       summary,
		Findings:      findings,
	}, nil
}

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Version        string      `json:"version"`
	Rules          []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID               string       `json:"id"`
	ShortDescription sarifMessage `json:"shortDescription"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifArtifactLocation struct {
	URI string `json:"uri"`
}

type sarifPhysicalLocation struct {
	ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
}

type sarifResult struct {
	RuleID     string          `json:"ruleId"`
	Level      string          `json:"level"`
	Message    sarifMessage    `json:"message"`
	Locations  []sarifLocation `json:"locations"`
	Properties map[string]any  `json:"properties,omitempty"`
}

func sarifLevelForSeverity(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical", "high":
		return "error"
	case "medium":
		return "warning"
	default:
		return "note"
	}
}

func buildSARIFLog(report SecurityJSONExportReport) sarifLog {
	rulesSeen := make(map[string]struct{})
	rules := make([]sarifRule, 0)
	results := make([]sarifResult, 0, len(report.Findings))

	for _, f := range report.Findings {
		if _, exists := rulesSeen[f.RuleID]; !exists {
			rulesSeen[f.RuleID] = struct{}{}
			rules = append(rules, sarifRule{
				ID:               f.RuleID,
				ShortDescription: sarifMessage{Text: f.Title},
			})
		}
		uri := f.Location
		if uri == "" {
			uri = f.Repository
		}
		if uri == "" {
			uri = "workspace"
		}
		props := map[string]any{
			"id":         f.ID,
			"category":   f.Category,
			"severity":   f.Severity,
			"status":     f.Status,
			"repository": f.Repository,
			"timestamp":  f.Timestamp.UTC().Format(time.RFC3339),
		}
		if f.AdvisoryID != "" {
			props["advisory_id"] = f.AdvisoryID
		}
		results = append(results, sarifResult{
			RuleID:  f.RuleID,
			Level:   sarifLevelForSeverity(f.Severity),
			Message: sarifMessage{Text: f.Message},
			Locations: []sarifLocation{
				{
					PhysicalLocation: sarifPhysicalLocation{
						ArtifactLocation: sarifArtifactLocation{URI: uri},
					},
				},
			},
			Properties: props,
		})
	}

	return sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{
			{
				Tool: sarifTool{
					Driver: sarifDriver{
						Name:           "Veriforge",
						InformationURI: "https://veriforge.dev",
						Version:        "1.0.0",
						Rules:          rules,
					},
				},
				Results: results,
			},
		},
	}
}

// sanitizeCSVCell neutralizes spreadsheet formula injection by prefixing
// values beginning with =, +, -, @, \t, \r, or \n (or whitespace followed by
// =, +, -, @) with a single quote.
func sanitizeCSVCell(value string) string {
	if value == "" {
		return ""
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return "'" + value
	}
	check := strings.TrimLeft(value, " \t\r\n")
	if check != "" {
		switch check[0] {
		case '=', '+', '-', '@':
			return "'" + value
		}
	}
	return value
}

func renderSecurityCSV(report SecurityJSONExportReport) ([]byte, error) {
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	header := []string{
		"id",
		"category",
		"rule_id",
		"severity",
		"status",
		"repository",
		"location",
		"advisory_id",
		"title",
		"message",
		"timestamp",
	}
	if err := cw.Write(header); err != nil {
		return nil, err
	}
	for _, f := range report.Findings {
		row := []string{
			sanitizeCSVCell(f.ID),
			sanitizeCSVCell(f.Category),
			sanitizeCSVCell(f.RuleID),
			sanitizeCSVCell(f.Severity),
			sanitizeCSVCell(f.Status),
			sanitizeCSVCell(f.Repository),
			sanitizeCSVCell(f.Location),
			sanitizeCSVCell(f.AdvisoryID),
			sanitizeCSVCell(f.Title),
			sanitizeCSVCell(f.Message),
			sanitizeCSVCell(f.Timestamp.UTC().Format(time.RFC3339)),
		}
		if err := cw.Write(row); err != nil {
			return nil, err
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Route registration and HTTP handlers on userAccountService

func (svc *userAccountService) registerCompleteWorkspaceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/me/api-keys", svc.withNoStore(svc.handleListAPIKeys))
	mux.HandleFunc("POST /v1/me/api-keys", svc.withNoStore(svc.handleCreateAPIKey))
	mux.HandleFunc("DELETE /v1/me/api-keys/{id}", svc.withNoStore(svc.handleDeleteAPIKey))

	mux.HandleFunc("GET /v1/me/billing", svc.withNoStore(svc.handleGetBilling))
	mux.HandleFunc("PATCH /v1/me/billing", svc.withNoStore(svc.handleUpdateBilling))
	mux.HandleFunc("POST /v1/me/billing/checkout", svc.withNoStore(svc.handleCreateBillingCheckout))
	mux.HandleFunc("POST /v1/me/billing/portal", svc.withNoStore(svc.handleCreateBillingPortal))
	mux.HandleFunc("POST /v1/webhooks/dodo", svc.withNoStore(svc.handleDodoWebhook))

	mux.HandleFunc("GET /v1/me/scopes", svc.withNoStore(svc.handleListScopes))
	mux.HandleFunc("POST /v1/me/scopes", svc.withNoStore(svc.handleCreateScope))
	mux.HandleFunc("PATCH /v1/me/scopes/{id}", svc.withNoStore(svc.handleUpdateScope))
	mux.HandleFunc("DELETE /v1/me/scopes/{id}", svc.withNoStore(svc.handleDeleteScope))

	mux.HandleFunc("GET /v1/me/security/surface", svc.withNoStore(svc.handleGetSecuritySurface))
	mux.HandleFunc("POST /v1/me/security/surface", svc.withNoStore(svc.handleCreateSurfacePoint))
	mux.HandleFunc("DELETE /v1/me/security/surface/{id}", svc.withNoStore(svc.handleDeleteSurfacePoint))

	mux.HandleFunc("GET /v1/me/security/supply-chain", svc.withNoStore(svc.handleGetSupplyChain))
	mux.HandleFunc("POST /v1/me/security/supply-chain", svc.withNoStore(svc.handleCreateSupplyChainItem))
	mux.HandleFunc("DELETE /v1/me/security/supply-chain/{id}", svc.withNoStore(svc.handleDeleteSupplyChainItem))

	mux.HandleFunc("GET /v1/me/security/export", svc.withNoStore(svc.handleSecurityExport))
}

// A. API Keys HTTP handlers

func (svc *userAccountService) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	keys, err := svc.store.listAPIKeys(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load api keys")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

type createAPIKeyRequest struct {
	Name   string   `json:"name"`
	Scopes []string `json:"scopes,omitempty"`
}

func (svc *userAccountService) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req createAPIKeyRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}

	name, scopes, err := validateCreateAPIKeyInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	summary, rawSecret, err := svc.store.createAPIKey(user.ID, name, scopes)
	if err != nil {
		if errors.Is(err, errAPIKeyLimit) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to create api key")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":    summary,
		"secret": rawSecret,
	})
}

func (svc *userAccountService) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	keyID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(keyID) {
		writeUserError(w, http.StatusBadRequest, "invalid api key id")
		return
	}
	if err := svc.store.deleteAPIKey(user.ID, keyID); err != nil {
		if errors.Is(err, errAPIKeyNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete api key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// B. Billing HTTP handlers

func (svc *userAccountService) handleGetBilling(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	payload, err := svc.store.getBillingWithMeta(user.ID, svc.billingProviderMeta())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load billing summary")
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

type updateBillingRequest struct {
	Plan       *string `json:"plan,omitempty"`
	SpendAlert *struct {
		Enabled       *bool   `json:"enabled,omitempty"`
		MonthlyCapUSD *int    `json:"monthly_cap_usd,omitempty"`
		AlertAt80Pct  *bool   `json:"alert_at_80_pct,omitempty"`
		AlertEmail    *string `json:"alert_email,omitempty"`
	} `json:"spend_alert,omitempty"`
}

func (svc *userAccountService) handleUpdateBilling(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req updateBillingRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}

	patch, err := validateUpdateBillingInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	if svc.dodoCheckoutEnabled() && patch.Plan != nil && *patch.Plan != "free" {
		writeUserError(w, http.StatusPaymentRequired, "paid plan upgrades require checkout")
		return
	}
	payload, err := svc.store.updateBillingWithMeta(user.ID, patch, svc.billingProviderMeta())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to update billing settings")
		return
	}
	svc.maybeNotifySpendAlert(user.ID)
	writeJSON(w, http.StatusOK, payload)
}

// C. Workspace Scopes HTTP handlers

func (svc *userAccountService) handleListScopes(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	scopes, yamlPreview, err := svc.store.listScopes(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load workspace scopes")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"scopes":       scopes,
		"yaml_preview": yamlPreview,
	})
}

type createScopeRequest struct {
	Name               string   `json:"name"`
	Description        string   `json:"description,omitempty"`
	RepoPattern        string   `json:"repo_pattern,omitempty"`
	IncludePaths       []string `json:"include_paths,omitempty"`
	ExcludePaths       []string `json:"exclude_paths,omitempty"`
	LanguagePresets    []string `json:"language_presets,omitempty"`
	ReviewProfile      string   `json:"review_profile,omitempty"`
	CustomInstructions string   `json:"custom_instructions,omitempty"`
	Enabled            *bool    `json:"enabled,omitempty"`
}

func (svc *userAccountService) handleCreateScope(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req createScopeRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	scope, err := validateCreateScopeInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, yamlPreview, err := svc.store.createScope(user.ID, scope)
	if err != nil {
		if errors.Is(err, errWorkspaceScopeLimit) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to create workspace scope")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"scope":        created,
		"yaml_preview": yamlPreview,
	})
}

type updateScopeRequest struct {
	Name               *string   `json:"name,omitempty"`
	Description        *string   `json:"description,omitempty"`
	RepoPattern        *string   `json:"repo_pattern,omitempty"`
	IncludePaths       *[]string `json:"include_paths,omitempty"`
	ExcludePaths       *[]string `json:"exclude_paths,omitempty"`
	LanguagePresets    *[]string `json:"language_presets,omitempty"`
	ReviewProfile      *string   `json:"review_profile,omitempty"`
	CustomInstructions *string   `json:"custom_instructions,omitempty"`
	Enabled            *bool     `json:"enabled,omitempty"`
}

func (svc *userAccountService) handleUpdateScope(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	scopeID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(scopeID) {
		writeUserError(w, http.StatusBadRequest, "invalid scope id")
		return
	}
	var req updateScopeRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	patch, err := validateUpdateScopeInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, yamlPreview, err := svc.store.updateScope(user.ID, scopeID, patch)
	if err != nil {
		if errors.Is(err, errWorkspaceScopeNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to update workspace scope")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"scope":        updated,
		"yaml_preview": yamlPreview,
	})
}

func (svc *userAccountService) handleDeleteScope(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	scopeID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(scopeID) {
		writeUserError(w, http.StatusBadRequest, "invalid scope id")
		return
	}
	yamlPreview, err := svc.store.deleteScope(user.ID, scopeID)
	if err != nil {
		if errors.Is(err, errWorkspaceScopeNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete workspace scope")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":      true,
		"yaml_preview": yamlPreview,
	})
}

// D. Security Surface, Supply Chain & Export HTTP handlers

func (svc *userAccountService) handleGetSecuritySurface(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	resp, err := svc.store.getSecuritySurface(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to compute security attack surface")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type createSurfacePointRequest struct {
	Lane       string `json:"lane"`
	Title      string `json:"title"`
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Risk       string `json:"risk,omitempty"`
	Verified   *bool  `json:"verified,omitempty"`
	Notes      string `json:"notes,omitempty"`
}

func (svc *userAccountService) handleCreateSurfacePoint(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req createSurfacePointRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	pt, err := validateCreateSurfacePointInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := svc.store.createSurfacePoint(user.ID, pt)
	if err != nil {
		if errors.Is(err, errSurfacePointLimit) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to create surface point")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"point": created})
}

func (svc *userAccountService) handleDeleteSurfacePoint(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	pointID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(pointID) {
		writeUserError(w, http.StatusBadRequest, "invalid surface point id")
		return
	}
	if err := svc.store.deleteSurfacePoint(user.ID, pointID); err != nil {
		if errors.Is(err, errSurfacePointNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete surface point")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (svc *userAccountService) handleGetSupplyChain(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	resp, err := svc.store.listSupplyChain(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load supply chain inventory")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type createSupplyChainRequest struct {
	Ecosystem   string `json:"ecosystem"`
	PackageName string `json:"package_name"`
	Version     string `json:"version"`
	Repository  string `json:"repository"`
}

func (svc *userAccountService) handleCreateSupplyChainItem(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req createSupplyChainRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	eco, pkg, ver, repo, err := validateCreateSupplyChainInput(req)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := svc.store.createSupplyChainItem(user.ID, eco, pkg, ver, repo)
	if err != nil {
		if errors.Is(err, errSupplyChainItemLimit) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to record supply chain package")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"item": created})
}

func (svc *userAccountService) handleDeleteSupplyChainItem(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	itemID := strings.TrimSpace(r.PathValue("id"))
	if !validFeatureResourceID(itemID) {
		writeUserError(w, http.StatusBadRequest, "invalid supply chain item id")
		return
	}
	if err := svc.store.deleteSupplyChainItem(user.ID, itemID); err != nil {
		if errors.Is(err, errSupplyChainItemNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete supply chain item")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (svc *userAccountService) handleSecurityExport(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	formatVals := r.URL.Query()["format"]
	if len(formatVals) != 1 {
		writeUserError(w, http.StatusBadRequest, "format must be sarif, json, or csv")
		return
	}
	format := strings.ToLower(strings.TrimSpace(formatVals[0]))
	if format != "sarif" && format != "json" && format != "csv" {
		writeUserError(w, http.StatusBadRequest, "format must be sarif, json, or csv")
		return
	}

	report, err := svc.store.collectSecurityExport(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to build security export")
		return
	}

	switch format {
	case "sarif":
		payload, err := json.MarshalIndent(buildSARIFLog(report), "", "  ")
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, "failed to encode sarif export")
			return
		}
		w.Header().Set("Content-Type", "application/sarif+json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="veriforge-security.sarif"`)
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(payload); err != nil {
			log.Printf("veriforge platform: failed to write sarif security export for %s: %v", user.ID, err)
		}
	case "json":
		payload, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, "failed to encode json export")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="veriforge-security.json"`)
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(payload); err != nil {
			log.Printf("veriforge platform: failed to write json security export for %s: %v", user.ID, err)
		}
	case "csv":
		csvBytes, err := renderSecurityCSV(report)
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, "failed to encode csv export")
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="veriforge-security.csv"`)
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(csvBytes); err != nil {
			log.Printf("veriforge platform: failed to write csv security export for %s: %v", user.ID, err)
		}
	}
}

// Validation helpers

func validAPIKeyScope(scope string) bool {
	return scope == "review" || scope == "security" || scope == "read"
}

func validateCreateAPIKeyInput(req createAPIKeyRequest) (string, []string, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxAPIKeyNameRunes || containsControlChars(name) {
		return "", nil, errors.New("name must be between 1 and 80 characters")
	}
	if len(req.Scopes) == 0 {
		return name, []string{"review", "read"}, nil
	}
	if len(req.Scopes) > 10 {
		return "", nil, errors.New("too many api key scopes")
	}
	seen := make(map[string]struct{}, len(req.Scopes))
	scopes := make([]string, 0, len(req.Scopes))
	for _, raw := range req.Scopes {
		sc := strings.ToLower(strings.TrimSpace(raw))
		if !validAPIKeyScope(sc) {
			return "", nil, errors.New("scopes must contain only review, security, or read")
		}
		if _, dup := seen[sc]; dup {
			continue
		}
		seen[sc] = struct{}{}
		scopes = append(scopes, sc)
	}
	return name, scopes, nil
}

func validateUpdateBillingInput(req updateBillingRequest) (billingPatch, error) {
	var patch billingPatch
	if req.Plan != nil {
		plan := strings.ToLower(strings.TrimSpace(*req.Plan))
		if !validUserPlan(plan) {
			return billingPatch{}, errors.New("plan must be one of free, pro, or team")
		}
		patch.Plan = &plan
	}
	if req.SpendAlert != nil {
		patch.HasSpendAlert = true
		if req.SpendAlert.Enabled != nil {
			v := *req.SpendAlert.Enabled
			patch.Enabled = &v
		}
		if req.SpendAlert.MonthlyCapUSD != nil {
			capUSD := *req.SpendAlert.MonthlyCapUSD
			if capUSD < 0 || capUSD > maxSpendAlertMonthlyCapUSD {
				return billingPatch{}, errors.New("monthly_cap_usd must be between 0 and 100000")
			}
			patch.MonthlyCapUSD = &capUSD
		}
		if req.SpendAlert.AlertAt80Pct != nil {
			v := *req.SpendAlert.AlertAt80Pct
			patch.AlertAt80Pct = &v
		}
		if req.SpendAlert.AlertEmail != nil {
			trimmed := strings.TrimSpace(*req.SpendAlert.AlertEmail)
			if trimmed == "" {
				empty := ""
				patch.AlertEmail = &empty
			} else {
				norm, err := normalizeAndValidateEmail(trimmed)
				if err != nil {
					return billingPatch{}, errors.New("alert_email must be a valid email address")
				}
				patch.AlertEmail = &norm
			}
		}
	}
	return patch, nil
}

func validLanguagePreset(preset string) bool {
	switch preset {
	case "typescript", "go", "python", "rust", "sql", "docker":
		return true
	default:
		return false
	}
}

func validReviewProfile(profile string) bool {
	return profile == "balanced" || profile == "strict" || profile == "fast"
}

func validateScopePathList(field string, raw []string) ([]string, error) {
	if len(raw) > maxScopePathEntries {
		return nil, fmt.Errorf("%s supports at most %d patterns", field, maxScopePathEntries)
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		p := strings.TrimSpace(entry)
		if p == "" || utf8.RuneCountInString(p) > maxScopePathRunes || containsControlChars(p) {
			return nil, fmt.Errorf("%s entries must be 1 to 160 valid characters", field)
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out, nil
}

func validateLanguagePresets(raw []string) ([]string, error) {
	if len(raw) > 12 {
		return nil, errors.New("too many language_presets")
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		preset := strings.ToLower(strings.TrimSpace(entry))
		if !validLanguagePreset(preset) {
			return nil, errors.New("language_presets must contain only typescript, go, python, rust, sql, or docker")
		}
		if _, dup := seen[preset]; dup {
			continue
		}
		seen[preset] = struct{}{}
		out = append(out, preset)
	}
	return out, nil
}

func normalizeAndCheckInstructions(raw string) (string, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.TrimSpace(normalized)
	if utf8.RuneCountInString(normalized) > maxScopeInstructionsRunes {
		return "", errors.New("custom_instructions must be at most 1000 characters")
	}
	for _, r := range normalized {
		if r == '\n' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return "", errors.New("custom_instructions contains invalid control characters")
		}
	}
	return normalized, nil
}

func validateCreateScopeInput(req createScopeRequest) (WorkspaceScope, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxScopeNameRunes || containsControlChars(name) {
		return WorkspaceScope{}, errors.New("name must be between 1 and 80 characters")
	}
	desc := strings.TrimSpace(req.Description)
	if utf8.RuneCountInString(desc) > maxScopeDescriptionRunes || containsControlChars(desc) {
		return WorkspaceScope{}, errors.New("description must be at most 240 characters")
	}
	repoPattern, err := validateRepoPattern(req.RepoPattern, true)
	if err != nil {
		return WorkspaceScope{}, err
	}
	var includePaths []string
	if req.IncludePaths == nil {
		includePaths = []string{"**/*"}
	} else {
		includePaths, err = validateScopePathList("include_paths", req.IncludePaths)
		if err != nil {
			return WorkspaceScope{}, err
		}
	}
	excludePaths, err := validateScopePathList("exclude_paths", req.ExcludePaths)
	if err != nil {
		return WorkspaceScope{}, err
	}
	presets, err := validateLanguagePresets(req.LanguagePresets)
	if err != nil {
		return WorkspaceScope{}, err
	}
	profile := strings.ToLower(strings.TrimSpace(req.ReviewProfile))
	if profile == "" {
		profile = "balanced"
	}
	if !validReviewProfile(profile) {
		return WorkspaceScope{}, errors.New("review_profile must be balanced, strict, or fast")
	}
	instructions, err := normalizeAndCheckInstructions(req.CustomInstructions)
	if err != nil {
		return WorkspaceScope{}, err
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	return WorkspaceScope{
		Name:               name,
		Description:        desc,
		RepoPattern:        repoPattern,
		IncludePaths:       includePaths,
		ExcludePaths:       excludePaths,
		LanguagePresets:    presets,
		ReviewProfile:      profile,
		CustomInstructions: instructions,
		Enabled:            enabled,
	}, nil
}

func validateUpdateScopeInput(req updateScopeRequest) (scopePatch, error) {
	var patch scopePatch
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || utf8.RuneCountInString(name) > maxScopeNameRunes || containsControlChars(name) {
			return scopePatch{}, errors.New("name must be between 1 and 80 characters")
		}
		patch.Name = &name
	}
	if req.Description != nil {
		desc := strings.TrimSpace(*req.Description)
		if utf8.RuneCountInString(desc) > maxScopeDescriptionRunes || containsControlChars(desc) {
			return scopePatch{}, errors.New("description must be at most 240 characters")
		}
		patch.Description = &desc
	}
	if req.RepoPattern != nil {
		repoPattern, err := validateRepoPattern(*req.RepoPattern, false)
		if err != nil {
			return scopePatch{}, err
		}
		patch.RepoPattern = &repoPattern
	}
	if req.IncludePaths != nil {
		paths, err := validateScopePathList("include_paths", *req.IncludePaths)
		if err != nil {
			return scopePatch{}, err
		}
		patch.IncludePaths = paths
		patch.HasIncludePaths = true
	}
	if req.ExcludePaths != nil {
		paths, err := validateScopePathList("exclude_paths", *req.ExcludePaths)
		if err != nil {
			return scopePatch{}, err
		}
		patch.ExcludePaths = paths
		patch.HasExcludePaths = true
	}
	if req.LanguagePresets != nil {
		presets, err := validateLanguagePresets(*req.LanguagePresets)
		if err != nil {
			return scopePatch{}, err
		}
		patch.LanguagePresets = presets
		patch.HasLanguagePresets = true
	}
	if req.ReviewProfile != nil {
		profile := strings.ToLower(strings.TrimSpace(*req.ReviewProfile))
		if !validReviewProfile(profile) {
			return scopePatch{}, errors.New("review_profile must be balanced, strict, or fast")
		}
		patch.ReviewProfile = &profile
	}
	if req.CustomInstructions != nil {
		instructions, err := normalizeAndCheckInstructions(*req.CustomInstructions)
		if err != nil {
			return scopePatch{}, err
		}
		patch.CustomInstructions = &instructions
	}
	if req.Enabled != nil {
		v := *req.Enabled
		patch.Enabled = &v
	}
	return patch, nil
}

func validSurfaceLane(lane string) bool {
	switch lane {
	case "entry_points", "auth_controls", "data_sinks", "secrets_config":
		return true
	default:
		return false
	}
}

func validateCreateSurfacePointInput(req createSurfacePointRequest) (SurfacePoint, error) {
	lane := strings.ToLower(strings.TrimSpace(req.Lane))
	if !validSurfaceLane(lane) {
		return SurfacePoint{}, errors.New("lane must be entry_points, auth_controls, data_sinks, or secrets_config")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || utf8.RuneCountInString(title) > maxSurfaceTitleRunes || containsControlChars(title) {
		return SurfacePoint{}, errors.New("title must be between 1 and 120 characters")
	}
	repo := strings.TrimSpace(req.Repository)
	if repo == "" || len(repo) > maxUserReviewRepoChars || containsControlChars(repo) {
		return SurfacePoint{}, errors.New("repository is required and must be valid")
	}
	pathVal := strings.TrimSpace(req.Path)
	if pathVal == "" || utf8.RuneCountInString(pathVal) > maxSurfacePathRunes || containsControlChars(pathVal) {
		return SurfacePoint{}, errors.New("path must be between 1 and 240 characters")
	}
	risk := strings.ToLower(strings.TrimSpace(req.Risk))
	if risk == "" {
		risk = "medium"
	}
	if !validSeverityThreshold(risk) {
		return SurfacePoint{}, errors.New("risk must be critical, high, medium, or low")
	}
	verified := false
	if req.Verified != nil {
		verified = *req.Verified
	}
	notes, err := normalizeAndCheckNotes(req.Notes)
	if err != nil {
		return SurfacePoint{}, err
	}
	return SurfacePoint{
		Lane:       lane,
		Title:      title,
		Repository: repo,
		Path:       pathVal,
		Risk:       risk,
		Verified:   verified,
		Notes:      notes,
		Source:     "custom",
	}, nil
}

func validSupplyChainEcosystem(eco string) bool {
	return eco == "npm" || eco == "go" || eco == "pypi" || eco == "cargo"
}

func validateCreateSupplyChainInput(req createSupplyChainRequest) (ecosystem, pkgName, version, repository string, err error) {
	ecosystem = strings.ToLower(strings.TrimSpace(req.Ecosystem))
	if !validSupplyChainEcosystem(ecosystem) {
		return "", "", "", "", errors.New("ecosystem must be npm, go, pypi, or cargo")
	}
	pkgName = strings.TrimSpace(req.PackageName)
	if pkgName == "" || utf8.RuneCountInString(pkgName) > maxSupplyChainPkgRunes || containsWhitespaceOrControl(pkgName) {
		return "", "", "", "", errors.New("package_name must be between 1 and 160 non-whitespace characters")
	}
	version = strings.TrimSpace(req.Version)
	if version == "" || utf8.RuneCountInString(version) > maxSupplyChainVersionRunes || containsWhitespaceOrControl(version) {
		return "", "", "", "", errors.New("version must be between 1 and 64 non-whitespace characters")
	}
	repository = strings.TrimSpace(req.Repository)
	if repository == "" || len(repository) > maxUserReviewRepoChars || containsControlChars(repository) {
		return "", "", "", "", errors.New("repository is required and must be valid")
	}
	return ecosystem, pkgName, version, repository, nil
}

// monthlyReviewQuota reports current UTC-month recorded reviews vs plan limit.
// Team limit is the pooled floor: 500/seat x 2-seat minimum = 1,000.
func (s *userAccountStore) monthlyReviewQuota(userID string) (used, limit int, plan string, err error) {
	dash, err := s.getDashboard(userID)
	if err != nil {
		return 0, 0, "", err
	}
	spec := planSpecFor(dash.User.Plan)
	nowUTC := time.Now().UTC()
	for _, rev := range dash.Reviews {
		if rev.RecordedAt.UTC().Year() == nowUTC.Year() && rev.RecordedAt.UTC().Month() == nowUTC.Month() {
			used++
		}
	}
	return used, spec.ReviewsLimit, spec.Plan, nil
}
