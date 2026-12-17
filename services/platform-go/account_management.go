package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	passwordResetsStorageVersion = 1
	passwordResetTTL             = 30 * time.Minute
	passwordResetTokenBytes      = 32
	maxPasswordResetsPerUser     = 5
	maxTotalPasswordResets       = 10000
	resetEmailRateLimitAttempts  = 5
	resetEmailRateLimitWindow    = 15 * time.Minute
	resetEmailRateLimitMaxKeys   = 10000
	accountExportSchemaVersion   = 1
)

var (
	errCurrentPasswordRequired = errors.New("current_password is required")
	errInvalidCurrentPassword  = errors.New("current password is incorrect")
	errInvalidResetToken       = errors.New("invalid or expired password reset token")
)

type passwordResetRecord struct {
	TokenHash string    `json:"token_hash"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type passwordResetsDiskFile struct {
	Version int                   `json:"version"`
	Resets  []passwordResetRecord `json:"resets"`
}

type AccountExportAutomations struct {
	Rules []AutomationRule `json:"rules"`
	Runs  []AutomationRun  `json:"runs"`
}

type AccountExportSnapshot struct {
	SchemaVersion   int                      `json:"schema_version"`
	ExportedAt      time.Time                `json:"exported_at"`
	Profile         UserProfile              `json:"profile"`
	Repositories    []UserRepositoryRecord   `json:"repositories"`
	Reviews         []UserReviewRecord       `json:"reviews"`
	Preferences     UserPreferences          `json:"preferences"`
	Triage          TriageListResponse       `json:"triage"`
	Automations     AccountExportAutomations `json:"automations"`
	Slack           SlackConfigView          `json:"slack"`
	Scopes          []WorkspaceScope         `json:"scopes"`
	Billing         BillingPayload           `json:"billing"`
	SecuritySurface SurfaceResponse          `json:"security_surface"`
	SupplyChain     SupplyChainResponse      `json:"supply_chain"`
	APIKeys         []ApiKeySummary          `json:"api_keys"`
}

func (s *userAccountStore) loadPasswordResetsLocked() error {
	if s.dir == "" {
		return nil
	}
	resetsPath := filepath.Join(s.dir, "password_resets.json")
	data, err := os.ReadFile(resetsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read password_resets.json: %w", err)
	}
	var disk passwordResetsDiskFile
	if err := json.Unmarshal(stripUTF8BOM(data), &disk); err != nil {
		return fmt.Errorf("parse password_resets.json: %w", err)
	}
	now := s.now()
	for _, rec := range disk.Resets {
		if rec.TokenHash == "" || validateUserID(rec.UserID) != nil {
			continue
		}
		if !rec.ExpiresAt.After(now) {
			continue
		}
		if _, ok := s.accountsByID[rec.UserID]; !ok {
			continue
		}
		s.passwordResets[rec.TokenHash] = rec
	}
	return nil
}

func (s *userAccountStore) persistPasswordResetsLocked() error {
	if s.dir == "" {
		return nil
	}
	now := s.now()
	resets := make([]passwordResetRecord, 0, len(s.passwordResets))
	for hash, rec := range s.passwordResets {
		if !rec.ExpiresAt.After(now) {
			delete(s.passwordResets, hash)
			continue
		}
		resets = append(resets, rec)
	}
	sort.Slice(resets, func(i, j int) bool {
		if resets[i].CreatedAt.Equal(resets[j].CreatedAt) {
			return resets[i].TokenHash < resets[j].TokenHash
		}
		return resets[i].CreatedAt.Before(resets[j].CreatedAt)
	})
	payload, err := json.MarshalIndent(passwordResetsDiskFile{
		Version: passwordResetsStorageVersion,
		Resets:  resets,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic0600(filepath.Join(s.dir, "password_resets.json"), payload)
}

func (s *userAccountStore) hasPassword(userID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	acct, ok := s.accountsByID[userID]
	if !ok {
		return false
	}
	return acct.PasswordSaltHex != "" && acct.PasswordHashHex != ""
}

func (s *userAccountStore) changePassword(userID, keepSessionHash, currentPassword, newPassword string) (int, error) {
	if err := validateSignupPassword(newPassword); err != nil {
		return 0, err
	}

	s.mu.RLock()
	acct, ok := s.accountsByID[userID]
	if !ok {
		s.mu.RUnlock()
		return 0, errUserNotFound
	}
	origSalt := acct.PasswordSaltHex
	origHash := acct.PasswordHashHex
	s.mu.RUnlock()

	if origSalt != "" && origHash != "" {
		if currentPassword == "" {
			return 0, errCurrentPasswordRequired
		}
		if !verifyPasswordPBKDF2(currentPassword, origSalt, origHash) {
			return 0, errInvalidCurrentPassword
		}
	}

	newSalt, newHash, err := hashPasswordPBKDF2(newPassword)
	if err != nil {
		return 0, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok = s.accountsByID[userID]
	if !ok {
		return 0, errUserNotFound
	}
	if acct.PasswordSaltHex != origSalt || acct.PasswordHashHex != origHash {
		// Password changed concurrently between verification and commit; re-verify cleanly.
		if acct.PasswordSaltHex != "" && acct.PasswordHashHex != "" {
			if currentPassword == "" {
				return 0, errCurrentPasswordRequired
			}
			if !verifyPasswordPBKDF2(currentPassword, acct.PasswordSaltHex, acct.PasswordHashHex) {
				return 0, errInvalidCurrentPassword
			}
		}
	}

	prevAcct := *acct
	acct.PasswordSaltHex = newSalt
	acct.PasswordHashHex = newHash

	removedSessions := make(map[string]userSessionRecord)
	for hash, sess := range s.sessions {
		if sess.UserID == userID && hash != keepSessionHash {
			removedSessions[hash] = sess
			delete(s.sessions, hash)
		}
	}
	removedResets := make(map[string]passwordResetRecord)
	for hash, rec := range s.passwordResets {
		if rec.UserID == userID {
			removedResets[hash] = rec
			delete(s.passwordResets, hash)
		}
	}

	if err := s.persistAccountsLocked(); err != nil {
		*acct = prevAcct
		for hash, sess := range removedSessions {
			s.sessions[hash] = sess
		}
		for hash, rec := range removedResets {
			s.passwordResets[hash] = rec
		}
		return 0, err
	}
	if len(removedSessions) > 0 {
		if err := s.persistSessionsLocked(); err != nil {
			*acct = prevAcct
			for hash, sess := range removedSessions {
				s.sessions[hash] = sess
			}
			for hash, rec := range removedResets {
				s.passwordResets[hash] = rec
			}
			if rbErr := s.persistAccountsLocked(); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back accounts.json after password change session persist error: %v", rbErr)
			}
			return 0, err
		}
	}
	if len(removedResets) > 0 {
		if err := s.persistPasswordResetsLocked(); err != nil {
			log.Printf("veriforge platform: failed to persist revoked password resets after password change for %s: %v", userID, err)
		}
	}

	return len(removedSessions), nil
}

func (s *userAccountStore) createPasswordResetToken(email string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	userID, exists := s.emailToID[email]
	if !exists {
		return "", false, nil
	}
	if _, ok := s.accountsByID[userID]; !ok {
		return "", false, nil
	}

	rawToken, err := generateSessionToken()
	if err != nil {
		return "", false, err
	}
	tokenHash := sha256HexString(rawToken)
	now := s.now()

	// Prune expired reset tokens globally and cap active tokens per user.
	evicted := make(map[string]passwordResetRecord)
	var userTokens []passwordResetRecord
	for hash, rec := range s.passwordResets {
		if !rec.ExpiresAt.After(now) {
			evicted[hash] = rec
			delete(s.passwordResets, hash)
			continue
		}
		if rec.UserID == userID {
			userTokens = append(userTokens, rec)
		}
	}
	if len(userTokens) >= maxPasswordResetsPerUser {
		sort.Slice(userTokens, func(i, j int) bool {
			return userTokens[i].CreatedAt.Before(userTokens[j].CreatedAt)
		})
		toEvict := len(userTokens) - maxPasswordResetsPerUser + 1
		for i := 0; i < toEvict; i++ {
			h := userTokens[i].TokenHash
			evicted[h] = s.passwordResets[h]
			delete(s.passwordResets, h)
		}
	}
	if len(s.passwordResets) >= maxTotalPasswordResets {
		var oldestHash string
		var oldestCreated time.Time
		first := true
		for hash, rec := range s.passwordResets {
			if first || rec.CreatedAt.Before(oldestCreated) {
				oldestHash = hash
				oldestCreated = rec.CreatedAt
				first = false
			}
		}
		if oldestHash != "" {
			evicted[oldestHash] = s.passwordResets[oldestHash]
			delete(s.passwordResets, oldestHash)
		}
	}

	s.passwordResets[tokenHash] = passwordResetRecord{
		TokenHash: tokenHash,
		UserID:    userID,
		CreatedAt: now,
		ExpiresAt: now.Add(passwordResetTTL),
	}
	if err := s.persistPasswordResetsLocked(); err != nil {
		delete(s.passwordResets, tokenHash)
		for h, rec := range evicted {
			s.passwordResets[h] = rec
		}
		return "", false, err
	}
	return rawToken, true, nil
}

func (s *userAccountStore) confirmPasswordReset(rawToken, newPassword string) error {
	if err := validateSignupPassword(newPassword); err != nil {
		return err
	}
	if rawToken == "" || len(rawToken) > 256 || containsWhitespaceOrControl(rawToken) {
		return errInvalidResetToken
	}

	newSalt, newHash, err := hashPasswordPBKDF2(newPassword)
	if err != nil {
		return err
	}
	tokenHash := sha256HexString(rawToken)

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	rec, exists := s.passwordResets[tokenHash]
	if !exists {
		return errInvalidResetToken
	}

	// Consume token atomically (single-use).
	delete(s.passwordResets, tokenHash)
	if !rec.ExpiresAt.After(now) {
		_ = s.persistPasswordResetsLocked()
		return errInvalidResetToken
	}

	acct, ok := s.accountsByID[rec.UserID]
	if !ok {
		_ = s.persistPasswordResetsLocked()
		return errInvalidResetToken
	}

	prevAcct := *acct
	removedResets := map[string]passwordResetRecord{tokenHash: rec}
	for hash, other := range s.passwordResets {
		if other.UserID == rec.UserID {
			removedResets[hash] = other
			delete(s.passwordResets, hash)
		}
	}
	removedSessions := make(map[string]userSessionRecord)
	for hash, sess := range s.sessions {
		if sess.UserID == rec.UserID {
			removedSessions[hash] = sess
			delete(s.sessions, hash)
		}
	}

	acct.PasswordSaltHex = newSalt
	acct.PasswordHashHex = newHash

	rollback := func(restoreAccounts, restoreSessions bool) {
		*acct = prevAcct
		for hash, r := range removedResets {
			s.passwordResets[hash] = r
		}
		for hash, sess := range removedSessions {
			s.sessions[hash] = sess
		}
		if restoreAccounts {
			if rbErr := s.persistAccountsLocked(); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back accounts.json after password reset failure: %v", rbErr)
			}
		}
		if restoreSessions {
			if rbErr := s.persistSessionsLocked(); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back sessions.json after password reset failure: %v", rbErr)
			}
		}
	}

	if err := s.persistAccountsLocked(); err != nil {
		rollback(false, false)
		return err
	}
	if err := s.persistSessionsLocked(); err != nil {
		rollback(true, false)
		return err
	}
	if err := s.persistPasswordResetsLocked(); err != nil {
		rollback(true, true)
		return err
	}
	return nil
}

func (s *userAccountStore) exportAccountData(userID string) (AccountExportSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return AccountExportSnapshot{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return AccountExportSnapshot{}, err
	}
	feat, err := s.ensureFeaturesLocked(userID)
	if err != nil {
		return AccountExportSnapshot{}, err
	}
	comp, err := s.ensureCompleteLocked(userID)
	if err != nil {
		return AccountExportSnapshot{}, err
	}

	now := s.now()
	dashCopy := cloneTenantDashboard(dash)
	featCopy := cloneUserFeaturesRecord(feat)
	compCopy := cloneUserCompleteRecord(comp)

	triageItems := effectiveTriageItemsLocked(userID, featCopy, dashCopy, now)
	triageResp := TriageListResponse{
		Items:   triageItems,
		Summary: computeTriageSummary(triageItems),
	}

	scopes := compCopy.Scopes
	if len(scopes) == 0 {
		scopes = []WorkspaceScope{buildDefaultWorkspaceScope(userID, now)}
	}

	apiKeys := make([]ApiKeySummary, 0, len(compCopy.APIKeys))
	for _, k := range compCopy.APIKeys {
		apiKeys = append(apiKeys, k.toSummary())
	}

	billing := buildBillingPayloadLocked(acct, dashCopy, compCopy)
	surface := buildSecuritySurfaceLocked(userID, dashCopy, featCopy, compCopy, now)
	supplyChain := buildSupplyChainResponseLocked(compCopy)

	return AccountExportSnapshot{
		SchemaVersion: accountExportSchemaVersion,
		ExportedAt:    now,
		Profile:       acct.UserProfile,
		Repositories:  dashCopy.Repositories,
		Reviews:       dashCopy.Reviews,
		Preferences:   dashCopy.Preferences,
		Triage:        triageResp,
		Automations: AccountExportAutomations{
			Rules: featCopy.AutomationRules,
			Runs:  featCopy.AutomationRuns,
		},
		Slack:           featCopy.Slack.toView(),
		Scopes:          scopes,
		Billing:         billing,
		SecuritySurface: surface,
		SupplyChain:     supplyChain,
		APIKeys:         apiKeys,
	}, nil
}

func (s *userAccountStore) deleteAccount(userID string) error {
	if err := validateUserID(userID); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return errUserNotFound
	}

	prevAcct := *acct
	prevDash := s.dashboards[userID]
	prevFeat := s.features[userID]
	prevComp := s.complete[userID]

	removedSessions := make(map[string]userSessionRecord)
	for hash, sess := range s.sessions {
		if sess.UserID == userID {
			removedSessions[hash] = sess
			delete(s.sessions, hash)
		}
	}
	removedResets := make(map[string]passwordResetRecord)
	for hash, rec := range s.passwordResets {
		if rec.UserID == userID {
			removedResets[hash] = rec
			delete(s.passwordResets, hash)
		}
	}
	removedAPIKeys := make(map[string]apiKeyIndexEntry)
	for hash, entry := range s.apiKeyIndex {
		if entry.UserID == userID {
			removedAPIKeys[hash] = entry
			delete(s.apiKeyIndex, hash)
		}
	}

	delete(s.accountsByID, userID)
	if prevAcct.Email != "" && s.emailToID[prevAcct.Email] == userID {
		delete(s.emailToID, prevAcct.Email)
	}
	if prevAcct.GitHubID > 0 && s.githubIDToID[prevAcct.GitHubID] == userID {
		delete(s.githubIDToID, prevAcct.GitHubID)
	}
	delete(s.dashboards, userID)
	delete(s.features, userID)
	delete(s.complete, userID)

	rollback := func(restoreAccounts, restoreSessions bool) {
		restored := prevAcct
		s.accountsByID[userID] = &restored
		if restored.Email != "" {
			s.emailToID[restored.Email] = userID
		}
		if restored.GitHubID > 0 {
			s.githubIDToID[restored.GitHubID] = userID
		}
		if prevDash != nil {
			s.dashboards[userID] = prevDash
		}
		if prevFeat != nil {
			s.features[userID] = prevFeat
		}
		if prevComp != nil {
			s.complete[userID] = prevComp
		}
		for hash, sess := range removedSessions {
			s.sessions[hash] = sess
		}
		for hash, rec := range removedResets {
			s.passwordResets[hash] = rec
		}
		for hash, entry := range removedAPIKeys {
			s.apiKeyIndex[hash] = entry
		}
		if restoreAccounts {
			if rbErr := s.persistAccountsLocked(); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back accounts.json after account delete failure: %v", rbErr)
			}
		}
		if restoreSessions {
			if rbErr := s.persistSessionsLocked(); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back sessions.json after account delete failure: %v", rbErr)
			}
		}
	}

	if err := s.persistAccountsLocked(); err != nil {
		rollback(false, false)
		return err
	}
	if err := s.persistSessionsLocked(); err != nil {
		rollback(true, false)
		return err
	}
	if err := s.persistPasswordResetsLocked(); err != nil {
		rollback(true, true)
		return err
	}

	if s.wal != nil {
		if _, err := s.wal.AppendDeleteTenant(userID); err != nil {
			log.Printf("veriforge platform: failed to append tenant delete WAL record for %s: %v", userID, err)
		}
	}
	if s.dir != "" {
		tenantsRoot := filepath.Join(s.dir, "tenants")
		tenantDir := filepath.Join(tenantsRoot, userID)
		if pathWithinBaseDir(tenantsRoot, tenantDir) {
			if info, err := os.Lstat(tenantDir); err == nil {
				if info.Mode()&os.ModeSymlink == 0 {
					if rmErr := os.RemoveAll(tenantDir); rmErr != nil {
						log.Printf("veriforge platform: failed to remove tenant dir for deleted account %s: %v", userID, rmErr)
					}
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				log.Printf("veriforge platform: failed to stat tenant dir for deleted account %s: %v", userID, err)
			}
		}
	}
	if s.wal != nil {
		if _, err := s.wal.MaybeCompact(); err != nil {
			log.Printf("veriforge platform: failed to compact WAL after account delete: %v", err)
		}
	}
	return nil
}

// HTTP handlers on userAccountService

func (svc *userAccountService) registerAccountManagementRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/me/account/password", svc.withNoStore(svc.handleChangePassword))
	mux.HandleFunc("POST /v1/auth/password-reset/request", svc.withNoStore(svc.handlePasswordResetRequest))
	mux.HandleFunc("POST /v1/auth/password-reset/confirm", svc.withNoStore(svc.handlePasswordResetConfirm))
	mux.HandleFunc("GET /v1/me/account/export", svc.withNoStore(svc.handleExportAccount))
	mux.HandleFunc("DELETE /v1/me/account", svc.withNoStore(svc.handleDeleteAccount))
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password,omitempty"`
	NewPassword     string `json:"new_password"`
}

func (svc *userAccountService) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	if !svc.checkAuthRateLimit(w, r) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req changePasswordRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	if err := validateSignupPassword(req.NewPassword); err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}

	currentSessionHash := sha256HexString(readSessionToken(r))
	revoked, err := svc.store.changePassword(user.ID, currentSessionHash, req.CurrentPassword, req.NewPassword)
	if err != nil {
		switch {
		case errors.Is(err, errInvalidCurrentPassword):
			writeUserError(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, errCurrentPasswordRequired):
			writeUserError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errUserNotFound):
			writeUserError(w, http.StatusUnauthorized, "authentication required")
		default:
			writeUserError(w, http.StatusInternalServerError, "failed to update password")
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"revoked_sessions": revoked,
	})
}

type passwordResetRequestBody struct {
	Email string `json:"email"`
}

const passwordResetGenericMessage = "If an account matches that email, a reset link has been sent."

func (svc *userAccountService) handlePasswordResetRequest(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	if !svc.checkAuthRateLimit(w, r) {
		return
	}
	var req passwordResetRequestBody
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	email, err := normalizeAndValidateEmail(req.Email)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, "valid email is required")
		return
	}

	// Enforce per-email throttling silently to prevent both email flooding and account enumeration.
	emailAllowed := true
	if svc.resetEmailLimiter != nil {
		emailAllowed, _ = svc.resetEmailLimiter.allow(email, svc.now())
	}
	if emailAllowed {
		rawToken, created, err := svc.store.createPasswordResetToken(email)
		if err != nil {
			log.Printf("veriforge platform: failed to issue password reset token: %v", err)
		} else if created && svc.mailer != nil {
			if sendErr := svc.mailer.SendPasswordReset(r.Context(), email, rawToken, passwordResetTTL); sendErr != nil {
				log.Printf("veriforge platform: failed to dispatch password reset email (provider=%s to=%s): %v",
					svc.mailer.Provider(), maskEmailForAudit(email), sendErr)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": passwordResetGenericMessage,
	})
}

type passwordResetConfirmRequest struct {
	Token       string `json:"token"`
	NewPassword string `json:"new_password"`
}

func (svc *userAccountService) handlePasswordResetConfirm(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	if !svc.checkAuthRateLimit(w, r) {
		return
	}
	var req passwordResetConfirmRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	if err := validateSignupPassword(req.NewPassword); err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := svc.store.confirmPasswordReset(strings.TrimSpace(req.Token), req.NewPassword); err != nil {
		if errors.Is(err, errInvalidResetToken) {
			writeUserError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to reset password")
		return
	}
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (svc *userAccountService) handleExportAccount(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	snapshot, err := svc.store.exportAccountData(user.ID)
	if err != nil {
		if errors.Is(err, errUserNotFound) {
			writeUserError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to export account data")
		return
	}
	encoded, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to encode account export")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="veriforge-account-export.json"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}

type deleteAccountRequest struct {
	ConfirmEmail string `json:"confirm_email"`
}

func (svc *userAccountService) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req deleteAccountRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(req.ConfirmEmail), strings.TrimSpace(user.Email)) {
		writeUserError(w, http.StatusBadRequest, "confirm_email must match your account email")
		return
	}
	if err := svc.store.deleteAccount(user.ID); err != nil {
		if errors.Is(err, errUserNotFound) {
			writeUserError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete account")
		return
	}
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
