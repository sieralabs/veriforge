package main

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	userAccountsDirEnv          = "VERIFORGE_USERS_DIR"
	sessionCookieName           = "veriforge_session"
	sessionTTL                  = 7 * 24 * time.Hour
	sessionCookieMaxAge         = 604800 // 7 days in seconds
	pbkdf2Iterations            = 210000
	pbkdf2KeyLen                = 32
	pbkdf2SaltLen               = 16
	sessionTokenBytes           = 32
	maxUserAccountBodyBytes     = int64(64 << 10) // 64 KiB
	maxUserReviews              = 200
	maxUserRepositories         = 100
	maxUserSessions             = 20
	maxUserDisplayNameRunes     = 64
	maxUserEmailLen             = 254
	minUserPasswordRunes        = 8
	maxUserPasswordRunes        = 128
	maxUserPasswordBytes        = 512
	maxUserReviewJobIDChars     = 128
	maxUserReviewRepoChars      = 256
	maxUserReviewURLChars       = 2048
	maxUserReviewModeChars      = 64
	maxUserRepoFullNameChars    = 200
	maxUserRepoBranchChars      = 128
	authRateLimitMaxAttempts    = 20
	authRateLimitWindow         = 15 * time.Minute
	authRateLimitMaxIPs         = 10000
	userAccountsStorageVersion  = 1
	userSessionsStorageVersion  = 1
	userDashboardStorageVersion = 1
)

var (
	userIDPattern       = regexp.MustCompile(`^usr_[0-9a-f]{16}$`)
	repoFullNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	dummyPasswordSalt   = []byte{
		0x76, 0x65, 0x72, 0x69, 0x66, 0x6f, 0x72, 0x67,
		0x65, 0x2d, 0x64, 0x75, 0x6d, 0x6d, 0x79, 0x21,
	}

	errEmailAlreadyExists      = errors.New("an account with this email already exists")
	errInvalidCredentials      = errors.New("invalid email or password")
	errInvalidUserID           = errors.New("invalid user id")
	errUserNotFound            = errors.New("user not found")
	errUserReviewNotFound      = errors.New("review not found")
	errUserRepositoryNotFound  = errors.New("repository not found")
	errUserRepositoryDuplicate = errors.New("repository already connected")
	errUserRepositoryLimit     = errors.New("repository limit reached")
)

// UserProfile is the public representation of a Veriforge user account.
// Password salt, password hash, and internal provider IDs are intentionally excluded from this struct.
type UserProfile struct {
	ID            string    `json:"id"`
	Email         string    `json:"email"`
	DisplayName   string    `json:"display_name"`
	WorkspaceSlug string    `json:"workspace_slug"`
	Plan          string    `json:"plan"`
	GitHubLogin   string    `json:"github_login,omitempty"`
	AvatarURL     string    `json:"avatar_url,omitempty"`
	AuthProvider  string    `json:"auth_provider,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type userAccountRecord struct {
	UserProfile
	GitHubID        int64  `json:"github_id,omitempty"`
	PasswordSaltHex string `json:"password_salt_hex"`
	PasswordHashHex string `json:"password_hash_hex"`
}

type userSessionRecord struct {
	TokenHash string    `json:"token_hash"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type UserReviewRecord struct {
	JobID             string    `json:"job_id"`
	Kind              string    `json:"kind"`
	Repository        string    `json:"repository"`
	PullRequest       *int      `json:"pull_request,omitempty"`
	PullRequestURL    string    `json:"pull_request_url,omitempty"`
	Mode              string    `json:"mode"`
	Status            string    `json:"status"`
	FindingsCount     int       `json:"findings_count"`
	HighCriticalCount int       `json:"high_critical_count"`
	CitationsVerified *int      `json:"citations_verified,omitempty"`
	ModelStatus       string    `json:"model_status,omitempty"`
	RecordedAt        time.Time `json:"recorded_at"`
}

type UserRepositoryRecord struct {
	ID            string    `json:"id"`
	FullName      string    `json:"full_name"`
	DefaultBranch string    `json:"default_branch"`
	AutoReview    bool      `json:"auto_review"`
	AddedAt       time.Time `json:"added_at"`
}

type UserPreferences struct {
	SeverityThreshold string `json:"severity_threshold"`
	AutoReviewPRs     bool   `json:"auto_review_prs"`
	EmailDigest       bool   `json:"email_digest"`
}

type UserDashboardSummary struct {
	TotalReviews         int `json:"total_reviews"`
	CompletedReviews     int `json:"completed_reviews"`
	TotalFindings        int `json:"total_findings"`
	HighCriticalFindings int `json:"high_critical_findings"`
	RepositoriesCount    int `json:"repositories_count"`
}

type UserDashboardResponse struct {
	User         UserProfile            `json:"user"`
	Summary      UserDashboardSummary   `json:"summary"`
	Reviews      []UserReviewRecord     `json:"reviews"`
	Repositories []UserRepositoryRecord `json:"repositories"`
	Preferences  UserPreferences        `json:"preferences"`
}

type userAccountsDiskFile struct {
	Version  int                 `json:"version"`
	Accounts []userAccountRecord `json:"accounts"`
}

type userSessionsDiskFile struct {
	Version  int                 `json:"version"`
	Sessions []userSessionRecord `json:"sessions"`
}

type userTenantDashboard struct {
	Version      int                    `json:"version"`
	UserID       string                 `json:"user_id"`
	Reviews      []UserReviewRecord     `json:"reviews"`
	Repositories []UserRepositoryRecord `json:"repositories"`
	Preferences  UserPreferences        `json:"preferences"`
}

func defaultUserPreferences() UserPreferences {
	return UserPreferences{
		SeverityThreshold: "medium",
		AutoReviewPRs:     true,
		EmailDigest:       false,
	}
}

func newEmptyTenantDashboard(userID string) *userTenantDashboard {
	return &userTenantDashboard{
		Version:      userDashboardStorageVersion,
		UserID:       userID,
		Reviews:      []UserReviewRecord{},
		Repositories: []UserRepositoryRecord{},
		Preferences:  defaultUserPreferences(),
	}
}

func cloneTenantDashboard(in *userTenantDashboard) *userTenantDashboard {
	if in == nil {
		return nil
	}
	out := &userTenantDashboard{
		Version:      in.Version,
		UserID:       in.UserID,
		Reviews:      make([]UserReviewRecord, len(in.Reviews)),
		Repositories: make([]UserRepositoryRecord, len(in.Repositories)),
		Preferences:  in.Preferences,
	}
	for i, rev := range in.Reviews {
		cp := rev
		if rev.PullRequest != nil {
			v := *rev.PullRequest
			cp.PullRequest = &v
		}
		if rev.CitationsVerified != nil {
			v := *rev.CitationsVerified
			cp.CitationsVerified = &v
		}
		out.Reviews[i] = cp
	}
	copy(out.Repositories, in.Repositories)
	return out
}

// authRateLimiter enforces a bounded per-IP sliding-window limit on
// authentication endpoints while capping the map size to avoid OOM DoS.
type authRateLimiter struct {
	mu         sync.Mutex
	limit      int
	window     time.Duration
	maxEntries int
	entries    map[string][]time.Time
}

func newAuthRateLimiter(limit int, window time.Duration, maxEntries int) *authRateLimiter {
	if limit < 1 {
		limit = authRateLimitMaxAttempts
	}
	if window <= 0 {
		window = authRateLimitWindow
	}
	if maxEntries < 1 {
		maxEntries = authRateLimitMaxIPs
	}
	return &authRateLimiter{
		limit:      limit,
		window:     window,
		maxEntries: maxEntries,
		entries:    make(map[string][]time.Time),
	}
}

func (l *authRateLimiter) allow(ip string, now time.Time) (bool, time.Duration) {
	if ip == "" {
		ip = "unknown"
	}
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	if timestamps, exists := l.entries[ip]; exists {
		timestamps = pruneTimestamps(timestamps, cutoff)
		if len(timestamps) == 0 {
			delete(l.entries, ip)
		} else {
			l.entries[ip] = timestamps
		}
	}

	if _, exists := l.entries[ip]; !exists && len(l.entries) >= l.maxEntries {
		// Sweep expired IP buckets first.
		for k, ts := range l.entries {
			pruned := pruneTimestamps(ts, cutoff)
			if len(pruned) == 0 {
				delete(l.entries, k)
			} else {
				l.entries[k] = pruned
			}
		}
		// If still at capacity, evict the least-recently-active IP.
		if len(l.entries) >= l.maxEntries {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, ts := range l.entries {
				lastSeen := ts[len(ts)-1]
				if first || lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = lastSeen
					first = false
				}
			}
			if oldestKey != "" {
				delete(l.entries, oldestKey)
			}
		}
	}

	timestamps := l.entries[ip]
	if len(timestamps) >= l.limit {
		retryAfter := timestamps[0].Add(l.window).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter
	}

	l.entries[ip] = append(timestamps, now)
	return true, 0
}

func pruneTimestamps(ts []time.Time, cutoff time.Time) []time.Time {
	keep := 0
	for keep < len(ts) && !ts[keep].After(cutoff) {
		keep++
	}
	if keep == 0 {
		return ts
	}
	if keep >= len(ts) {
		return nil
	}
	out := make([]time.Time, len(ts)-keep)
	copy(out, ts[keep:])
	return out
}

type userAccountStore struct {
	mu             sync.RWMutex
	dir            string
	wal            *tenantWAL
	accountsByID   map[string]*userAccountRecord
	emailToID      map[string]string
	githubIDToID   map[int64]string
	sessions       map[string]userSessionRecord // token SHA-256 hex -> session
	passwordResets map[string]passwordResetRecord
	apiKeyIndex    map[string]apiKeyIndexEntry // key SHA-256 hex -> {UserID, KeyID}
	dashboards     map[string]*userTenantDashboard
	features       map[string]*userFeaturesRecord
	complete       map[string]*userCompleteRecord
	now            func() time.Time
}

func newUserAccountStore(dir string) (*userAccountStore, error) {
	cleaned := strings.TrimSpace(dir)
	if cleaned != "" {
		cleaned = filepath.Clean(cleaned)
	}
	store := &userAccountStore{
		dir:            cleaned,
		accountsByID:   make(map[string]*userAccountRecord),
		emailToID:      make(map[string]string),
		githubIDToID:   make(map[int64]string),
		sessions:       make(map[string]userSessionRecord),
		passwordResets: make(map[string]passwordResetRecord),
		apiKeyIndex:    make(map[string]apiKeyIndexEntry),
		dashboards:     make(map[string]*userTenantDashboard),
		features:       make(map[string]*userFeaturesRecord),
		complete:       make(map[string]*userCompleteRecord),
		now:            func() time.Time { return time.Now().UTC() },
	}
	if store.dir == "" {
		return store, nil
	}
	tenantsDir := filepath.Join(store.dir, "tenants")
	if err := os.MkdirAll(tenantsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create users directory: %w", err)
	}
	wal, err := newTenantWAL(tenantsDir)
	if err != nil {
		return nil, err
	}
	store.wal = wal
	if err := store.loadFromDisk(); err != nil {
		_ = wal.Close()
		return nil, err
	}
	return store, nil
}

func (s *userAccountStore) loadFromDisk() error {
	accountsPath := filepath.Join(s.dir, "accounts.json")
	if data, err := os.ReadFile(accountsPath); err == nil {
		var disk userAccountsDiskFile
		if err := json.Unmarshal(stripUTF8BOM(data), &disk); err != nil {
			return fmt.Errorf("parse accounts.json: %w", err)
		}
		for _, acct := range disk.Accounts {
			if err := validateUserID(acct.ID); err != nil {
				continue
			}
			cp := acct
			normEmail := strings.ToLower(strings.TrimSpace(cp.Email))
			cp.Email = normEmail
			s.accountsByID[cp.ID] = &cp
			if normEmail != "" {
				s.emailToID[normEmail] = cp.ID
			}
			if cp.GitHubID > 0 {
				s.githubIDToID[cp.GitHubID] = cp.ID
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read accounts.json: %w", err)
	}

	sessionsPath := filepath.Join(s.dir, "sessions.json")
	if data, err := os.ReadFile(sessionsPath); err == nil {
		var disk userSessionsDiskFile
		if err := json.Unmarshal(stripUTF8BOM(data), &disk); err != nil {
			return fmt.Errorf("parse sessions.json: %w", err)
		}
		now := s.now()
		for _, sess := range disk.Sessions {
			if sess.TokenHash == "" || validateUserID(sess.UserID) != nil {
				continue
			}
			if !sess.ExpiresAt.After(now) {
				continue
			}
			if _, ok := s.accountsByID[sess.UserID]; !ok {
				continue
			}
			s.sessions[sess.TokenHash] = sess
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read sessions.json: %w", err)
	}

	if err := s.loadPasswordResetsLocked(); err != nil {
		return err
	}
	if s.wal != nil {
		if _, err := s.wal.Replay(func(tenantID string) bool {
			_, ok := s.accountsByID[tenantID]
			return ok
		}); err != nil {
			return fmt.Errorf("replay tenant WAL: %w", err)
		}
	}
	if err := s.rebuildAPIKeyIndexLocked(); err != nil {
		return err
	}
	return nil
}

func (s *userAccountStore) persistTenantSnapshotLocked(userID, fileName, filePath string, payload []byte) error {
	if s.dir == "" {
		return nil
	}
	if info, err := os.Lstat(filePath); err == nil && (info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("cannot overwrite non-regular tenant file %s", fileName)
	}
	var prevSnapshot []byte
	var hadPrevSnapshot bool
	if s.wal != nil {
		if existing, readErr := os.ReadFile(filePath); readErr == nil {
			prevSnapshot = existing
			hadPrevSnapshot = true
		}
		if _, err := s.wal.Append(userID, fileName, payload); err != nil {
			return err
		}
	}
	if err := writeFileAtomic0600(filePath, payload); err != nil {
		if s.wal != nil && hadPrevSnapshot {
			_, _ = s.wal.Append(userID, fileName, prevSnapshot)
		}
		return err
	}
	if s.wal != nil {
		if _, err := s.wal.MaybeCompact(); err != nil {
			log.Printf("veriforge platform: tenant WAL compaction error: %v", err)
		}
	}
	return nil
}

func validateUserID(userID string) error {
	if !userIDPattern.MatchString(userID) {
		return errInvalidUserID
	}
	return nil
}

func (s *userAccountStore) tenantDashboardPath(userID string) (string, error) {
	if err := validateUserID(userID); err != nil {
		return "", err
	}
	if s.dir == "" {
		return "", nil
	}
	tenantsRoot := filepath.Join(s.dir, "tenants")
	target := filepath.Join(tenantsRoot, userID, "dashboard.json")
	rel, err := filepath.Rel(tenantsRoot, target)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", errInvalidUserID
	}
	return target, nil
}

func (s *userAccountStore) persistAccountsLocked() error {
	if s.dir == "" {
		return nil
	}
	accounts := make([]userAccountRecord, 0, len(s.accountsByID))
	for _, acct := range s.accountsByID {
		accounts = append(accounts, *acct)
	}
	sort.Slice(accounts, func(i, j int) bool {
		return accounts[i].ID < accounts[j].ID
	})
	payload, err := json.MarshalIndent(userAccountsDiskFile{
		Version:  userAccountsStorageVersion,
		Accounts: accounts,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic0600(filepath.Join(s.dir, "accounts.json"), payload)
}

func (s *userAccountStore) persistSessionsLocked() error {
	if s.dir == "" {
		return nil
	}
	now := s.now()
	sessions := make([]userSessionRecord, 0, len(s.sessions))
	for hash, sess := range s.sessions {
		if !sess.ExpiresAt.After(now) {
			delete(s.sessions, hash)
			continue
		}
		sessions = append(sessions, sess)
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].CreatedAt.Equal(sessions[j].CreatedAt) {
			return sessions[i].TokenHash < sessions[j].TokenHash
		}
		return sessions[i].CreatedAt.Before(sessions[j].CreatedAt)
	})
	payload, err := json.MarshalIndent(userSessionsDiskFile{
		Version:  userSessionsStorageVersion,
		Sessions: sessions,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic0600(filepath.Join(s.dir, "sessions.json"), payload)
}

func (s *userAccountStore) persistDashboardLocked(userID string, dash *userTenantDashboard) error {
	if s.dir == "" {
		return nil
	}
	path, err := s.tenantDashboardPath(userID)
	if err != nil {
		return err
	}
	if dash.Reviews == nil {
		dash.Reviews = []UserReviewRecord{}
	}
	if dash.Repositories == nil {
		dash.Repositories = []UserRepositoryRecord{}
	}
	dash.Version = userDashboardStorageVersion
	dash.UserID = userID
	payload, err := json.MarshalIndent(dash, "", "  ")
	if err != nil {
		return err
	}
	return s.persistTenantSnapshotLocked(userID, "dashboard.json", path, payload)
}

func (s *userAccountStore) ensureDashboardLocked(userID string) (*userTenantDashboard, error) {
	if err := validateUserID(userID); err != nil {
		return nil, err
	}
	if dash, ok := s.dashboards[userID]; ok {
		if dash.Reviews == nil {
			dash.Reviews = []UserReviewRecord{}
		}
		if dash.Repositories == nil {
			dash.Repositories = []UserRepositoryRecord{}
		}
		return dash, nil
	}
	if s.dir != "" {
		path, err := s.tenantDashboardPath(userID)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			var loaded userTenantDashboard
			if err := json.Unmarshal(stripUTF8BOM(data), &loaded); err != nil {
				return nil, fmt.Errorf("parse tenant dashboard: %w", err)
			}
			loaded.Version = userDashboardStorageVersion
			loaded.UserID = userID
			if loaded.Reviews == nil {
				loaded.Reviews = []UserReviewRecord{}
			}
			if loaded.Repositories == nil {
				loaded.Repositories = []UserRepositoryRecord{}
			}
			if !validSeverityThreshold(loaded.Preferences.SeverityThreshold) {
				loaded.Preferences.SeverityThreshold = defaultUserPreferences().SeverityThreshold
			}
			s.dashboards[userID] = &loaded
			return &loaded, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read tenant dashboard: %w", err)
		}
	}
	dash := newEmptyTenantDashboard(userID)
	s.dashboards[userID] = dash
	return dash, nil
}

func (s *userAccountStore) createSessionLocked(userID string, now time.Time) (string, error) {
	rawToken, err := generateSessionToken()
	if err != nil {
		return "", err
	}
	tokenHash := sha256HexString(rawToken)

	// Prune expired sessions and collect active sessions for this user.
	var userSessions []userSessionRecord
	for hash, sess := range s.sessions {
		if !sess.ExpiresAt.After(now) {
			delete(s.sessions, hash)
			continue
		}
		if sess.UserID == userID {
			userSessions = append(userSessions, sess)
		}
	}
	// Enforce maxUserSessions per user by evicting oldest sessions.
	if len(userSessions) >= maxUserSessions {
		sort.Slice(userSessions, func(i, j int) bool {
			if userSessions[i].CreatedAt.Equal(userSessions[j].CreatedAt) {
				return userSessions[i].TokenHash < userSessions[j].TokenHash
			}
			return userSessions[i].CreatedAt.Before(userSessions[j].CreatedAt)
		})
		toEvict := len(userSessions) - maxUserSessions + 1
		for i := 0; i < toEvict; i++ {
			delete(s.sessions, userSessions[i].TokenHash)
		}
	}

	s.sessions[tokenHash] = userSessionRecord{
		TokenHash: tokenHash,
		UserID:    userID,
		CreatedAt: now,
		ExpiresAt: now.Add(sessionTTL),
	}
	if err := s.persistSessionsLocked(); err != nil {
		delete(s.sessions, tokenHash)
		return "", err
	}
	return rawToken, nil
}

func (s *userAccountStore) signup(email, password, displayName, plan string) (UserProfile, string, error) {
	saltHex, hashHex, err := hashPasswordPBKDF2(password)
	if err != nil {
		return UserProfile{}, "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.emailToID[email]; exists {
		return UserProfile{}, "", errEmailAlreadyExists
	}

	var userID string
	for i := 0; i < 8; i++ {
		candidate, err := generateUserID()
		if err != nil {
			return UserProfile{}, "", err
		}
		if _, exists := s.accountsByID[candidate]; !exists {
			userID = candidate
			break
		}
	}
	if userID == "" {
		return UserProfile{}, "", errors.New("failed to allocate unique user id")
	}

	slug, err := generateWorkspaceSlug(displayName, email)
	if err != nil {
		return UserProfile{}, "", err
	}

	now := s.now()
	record := &userAccountRecord{
		UserProfile: UserProfile{
			ID:            userID,
			Email:         email,
			DisplayName:   displayName,
			WorkspaceSlug: slug,
			Plan:          plan,
			AuthProvider:  "password",
			CreatedAt:     now,
		},
		PasswordSaltHex: saltHex,
		PasswordHashHex: hashHex,
	}

	dash := newEmptyTenantDashboard(userID)

	s.accountsByID[userID] = record
	s.emailToID[email] = userID
	s.dashboards[userID] = dash

	rollbackSignup := func(accountsPersisted, dashboardPersisted bool) {
		delete(s.accountsByID, userID)
		delete(s.emailToID, email)
		delete(s.dashboards, userID)
		if dashboardPersisted && s.dir != "" {
			if s.wal != nil {
				_, _ = s.wal.AppendDeleteTenant(userID)
			}
			if dashPath, pathErr := s.tenantDashboardPath(userID); pathErr == nil {
				if rmErr := os.Remove(dashPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					log.Printf("veriforge platform: failed to remove tenant dashboard during signup rollback for %s: %v", userID, rmErr)
				}
				if rmDirErr := os.Remove(filepath.Dir(dashPath)); rmDirErr != nil && !errors.Is(rmDirErr, os.ErrNotExist) {
					log.Printf("veriforge platform: failed to remove tenant dir during signup rollback for %s: %v", userID, rmDirErr)
				}
			}
		}
		if accountsPersisted {
			if rbErr := s.persistAccountsLocked(); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back accounts.json after signup failure for %s: %v", userID, rbErr)
			}
		}
	}

	if err := s.persistDashboardLocked(userID, dash); err != nil {
		rollbackSignup(false, false)
		return UserProfile{}, "", err
	}
	if err := s.persistAccountsLocked(); err != nil {
		rollbackSignup(false, true)
		return UserProfile{}, "", err
	}
	rawToken, err := s.createSessionLocked(userID, now)
	if err != nil {
		rollbackSignup(true, true)
		return UserProfile{}, "", err
	}
	return record.UserProfile, rawToken, nil
}

func (s *userAccountStore) login(email, password string) (UserProfile, string, error) {
	s.mu.RLock()
	userID, exists := s.emailToID[email]
	var saltHex, hashHex string
	if exists {
		if acct, ok := s.accountsByID[userID]; ok {
			saltHex = acct.PasswordSaltHex
			hashHex = acct.PasswordHashHex
		} else {
			exists = false
		}
	}
	s.mu.RUnlock()

	if !exists || saltHex == "" || hashHex == "" {
		// Perform a dummy PBKDF2 hash to equalize timing, mitigate email enumeration,
		// and cleanly reject GitHub-only accounts that have no password set.
		runDummyPBKDF2(password)
		return UserProfile{}, "", errInvalidCredentials
	}
	if !verifyPasswordPBKDF2(password, saltHex, hashHex) {
		return UserProfile{}, "", errInvalidCredentials
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return UserProfile{}, "", errInvalidCredentials
	}
	rawToken, err := s.createSessionLocked(userID, s.now())
	if err != nil {
		return UserProfile{}, "", err
	}
	return acct.UserProfile, rawToken, nil
}

func (s *userAccountStore) loginOrCreateGitHubUser(githubID int64, githubLogin, displayName, verifiedEmail, avatarURL, plan string) (UserProfile, string, error) {
	if githubID <= 0 {
		return UserProfile{}, "", errors.New("invalid github user id")
	}
	cleanLogin, ok := sanitizeGitHubLogin(githubLogin)
	if !ok {
		return UserProfile{}, "", errors.New("invalid github login")
	}
	normEmail, err := normalizeAndValidateEmail(verifiedEmail)
	if err != nil {
		return UserProfile{}, "", err
	}
	cleanPlan := sanitizeOAuthPlan(plan)
	cleanAvatar := sanitizeGitHubAvatarURL(avatarURL)
	cleanDisplay := sanitizeGitHubDisplayName(displayName, cleanLogin, normEmail)

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()

	// 1. Match existing account by immutable GitHub numeric ID first.
	if userID, exists := s.githubIDToID[githubID]; exists {
		if acct, ok := s.accountsByID[userID]; ok {
			prevAcct := *acct
			changed := false
			if acct.GitHubLogin != cleanLogin {
				acct.GitHubLogin = cleanLogin
				changed = true
			}
			if acct.AvatarURL != cleanAvatar {
				acct.AvatarURL = cleanAvatar
				changed = true
			}
			if changed {
				if err := s.persistAccountsLocked(); err != nil {
					*acct = prevAcct
					return UserProfile{}, "", err
				}
			}
			rawToken, err := s.createSessionLocked(userID, now)
			if err != nil {
				if changed {
					*acct = prevAcct
					if rbErr := s.persistAccountsLocked(); rbErr != nil {
						log.Printf("veriforge platform: failed to roll back accounts.json after github login session failure for %s: %v", userID, rbErr)
					}
				}
				return UserProfile{}, "", err
			}
			return acct.UserProfile, rawToken, nil
		}
		delete(s.githubIDToID, githubID)
	}

	// 2. Match existing account by verified normalized email and link GitHub identity.
	if userID, exists := s.emailToID[normEmail]; exists {
		if acct, ok := s.accountsByID[userID]; ok {
			if acct.GitHubID != 0 && acct.GitHubID != githubID {
				return UserProfile{}, "", errGitHubAccountConflict
			}
			prevAcct := *acct
			acct.GitHubID = githubID
			acct.GitHubLogin = cleanLogin
			acct.AvatarURL = cleanAvatar
			if acct.AuthProvider == "" {
				if acct.PasswordHashHex != "" {
					acct.AuthProvider = "password"
				} else {
					acct.AuthProvider = "github"
				}
			}
			s.githubIDToID[githubID] = userID
			if err := s.persistAccountsLocked(); err != nil {
				*acct = prevAcct
				delete(s.githubIDToID, githubID)
				return UserProfile{}, "", err
			}
			rawToken, err := s.createSessionLocked(userID, now)
			if err != nil {
				*acct = prevAcct
				delete(s.githubIDToID, githubID)
				if rbErr := s.persistAccountsLocked(); rbErr != nil {
					log.Printf("veriforge platform: failed to roll back accounts.json after github link session failure for %s: %v", userID, rbErr)
				}
				return UserProfile{}, "", err
			}
			return acct.UserProfile, rawToken, nil
		}
		delete(s.emailToID, normEmail)
	}

	// 3. Create a brand-new isolated user account and tenant dashboard.
	var userID string
	for i := 0; i < 8; i++ {
		candidate, err := generateUserID()
		if err != nil {
			return UserProfile{}, "", err
		}
		if _, exists := s.accountsByID[candidate]; !exists {
			userID = candidate
			break
		}
	}
	if userID == "" {
		return UserProfile{}, "", errors.New("failed to allocate unique user id")
	}

	slug, err := generateWorkspaceSlug(cleanDisplay, normEmail)
	if err != nil {
		return UserProfile{}, "", err
	}

	record := &userAccountRecord{
		UserProfile: UserProfile{
			ID:            userID,
			Email:         normEmail,
			DisplayName:   cleanDisplay,
			WorkspaceSlug: slug,
			Plan:          cleanPlan,
			GitHubLogin:   cleanLogin,
			AvatarURL:     cleanAvatar,
			AuthProvider:  "github",
			CreatedAt:     now,
		},
		GitHubID:        githubID,
		PasswordSaltHex: "",
		PasswordHashHex: "",
	}
	dash := newEmptyTenantDashboard(userID)

	s.accountsByID[userID] = record
	s.emailToID[normEmail] = userID
	s.githubIDToID[githubID] = userID
	s.dashboards[userID] = dash

	rollbackCreate := func(accountsPersisted, dashboardPersisted bool) {
		delete(s.accountsByID, userID)
		delete(s.emailToID, normEmail)
		delete(s.githubIDToID, githubID)
		delete(s.dashboards, userID)
		if dashboardPersisted && s.dir != "" {
			if dashPath, pathErr := s.tenantDashboardPath(userID); pathErr == nil {
				if rmErr := os.Remove(dashPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					log.Printf("veriforge platform: failed to remove tenant dashboard during github signup rollback for %s: %v", userID, rmErr)
				}
				if rmDirErr := os.Remove(filepath.Dir(dashPath)); rmDirErr != nil && !errors.Is(rmDirErr, os.ErrNotExist) {
					log.Printf("veriforge platform: failed to remove tenant dir during github signup rollback for %s: %v", userID, rmDirErr)
				}
			}
		}
		if accountsPersisted {
			if rbErr := s.persistAccountsLocked(); rbErr != nil {
				log.Printf("veriforge platform: failed to roll back accounts.json after github signup failure for %s: %v", userID, rbErr)
			}
		}
	}

	if err := s.persistDashboardLocked(userID, dash); err != nil {
		rollbackCreate(false, false)
		return UserProfile{}, "", err
	}
	if err := s.persistAccountsLocked(); err != nil {
		rollbackCreate(false, true)
		return UserProfile{}, "", err
	}
	rawToken, err := s.createSessionLocked(userID, now)
	if err != nil {
		rollbackCreate(true, true)
		return UserProfile{}, "", err
	}
	return record.UserProfile, rawToken, nil
}

func (s *userAccountStore) logout(rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	tokenHash := sha256HexString(rawToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.sessions[tokenHash]
	if !ok {
		return nil
	}
	delete(s.sessions, tokenHash)
	if err := s.persistSessionsLocked(); err != nil {
		s.sessions[tokenHash] = prev
		return err
	}
	return nil
}

func (s *userAccountStore) authenticateSession(rawToken string) (UserProfile, bool) {
	if strings.TrimSpace(rawToken) == "" {
		return UserProfile{}, false
	}
	tokenHash := sha256HexString(rawToken)
	now := s.now()

	s.mu.RLock()
	sess, ok := s.sessions[tokenHash]
	if !ok {
		s.mu.RUnlock()
		return UserProfile{}, false
	}
	if !sess.ExpiresAt.After(now) {
		s.mu.RUnlock()
		// Clean up expired session opportunistically.
		s.mu.Lock()
		if cur, exists := s.sessions[tokenHash]; exists && !cur.ExpiresAt.After(now) {
			delete(s.sessions, tokenHash)
			if err := s.persistSessionsLocked(); err != nil {
				log.Printf("veriforge platform: failed to persist expired session cleanup: %v", err)
			}
		}
		s.mu.Unlock()
		return UserProfile{}, false
	}
	acct, exists := s.accountsByID[sess.UserID]
	if !exists {
		s.mu.RUnlock()
		return UserProfile{}, false
	}
	profile := acct.UserProfile
	s.mu.RUnlock()
	return profile, true
}

func (s *userAccountStore) getDashboard(userID string) (UserDashboardResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return UserDashboardResponse{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return UserDashboardResponse{}, err
	}
	cloned := cloneTenantDashboard(dash)
	summary := computeDashboardSummary(cloned.Reviews, cloned.Repositories)
	return UserDashboardResponse{
		User:         acct.UserProfile,
		Summary:      summary,
		Reviews:      cloned.Reviews,
		Repositories: cloned.Repositories,
		Preferences:  cloned.Preferences,
	}, nil
}

func (s *userAccountStore) upsertReview(userID string, review UserReviewRecord) (UserReviewRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return UserReviewRecord{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return UserReviewRecord{}, err
	}
	if review.RecordedAt.IsZero() {
		review.RecordedAt = s.now()
	}

	prev := cloneTenantDashboard(dash)
	updated := make([]UserReviewRecord, 0, len(dash.Reviews)+1)
	updated = append(updated, review)
	for _, existing := range dash.Reviews {
		if existing.JobID == review.JobID {
			continue
		}
		updated = append(updated, existing)
		if len(updated) >= maxUserReviews {
			break
		}
	}
	dash.Reviews = updated

	if err := s.persistDashboardLocked(userID, dash); err != nil {
		s.dashboards[userID] = prev
		return UserReviewRecord{}, err
	}
	return review, nil
}

func (s *userAccountStore) deleteReview(userID, jobID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return err
	}
	idx := -1
	for i, rev := range dash.Reviews {
		if rev.JobID == jobID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errUserReviewNotFound
	}
	prev := cloneTenantDashboard(dash)
	dash.Reviews = append(dash.Reviews[:idx], dash.Reviews[idx+1:]...)
	if dash.Reviews == nil {
		dash.Reviews = []UserReviewRecord{}
	}
	if err := s.persistDashboardLocked(userID, dash); err != nil {
		s.dashboards[userID] = prev
		return err
	}
	return nil
}

func (s *userAccountStore) addRepository(userID, fullName, defaultBranch string, autoReview bool) (UserRepositoryRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return UserRepositoryRecord{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return UserRepositoryRecord{}, err
	}
	for _, existing := range dash.Repositories {
		if strings.EqualFold(existing.FullName, fullName) {
			return UserRepositoryRecord{}, errUserRepositoryDuplicate
		}
	}
	if len(dash.Repositories) >= maxUserRepositories {
		return UserRepositoryRecord{}, errUserRepositoryLimit
	}
	repoID, err := generateRepoID()
	if err != nil {
		return UserRepositoryRecord{}, err
	}
	record := UserRepositoryRecord{
		ID:            repoID,
		FullName:      fullName,
		DefaultBranch: defaultBranch,
		AutoReview:    autoReview,
		AddedAt:       s.now(),
	}
	prev := cloneTenantDashboard(dash)
	dash.Repositories = append([]UserRepositoryRecord{record}, dash.Repositories...)
	if err := s.persistDashboardLocked(userID, dash); err != nil {
		s.dashboards[userID] = prev
		return UserRepositoryRecord{}, err
	}
	return record, nil
}

func (s *userAccountStore) deleteRepository(userID, repoID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.accountsByID[userID]; !ok {
		return errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return err
	}
	idx := -1
	for i, repo := range dash.Repositories {
		if repo.ID == repoID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errUserRepositoryNotFound
	}
	prev := cloneTenantDashboard(dash)
	dash.Repositories = append(dash.Repositories[:idx], dash.Repositories[idx+1:]...)
	if dash.Repositories == nil {
		dash.Repositories = []UserRepositoryRecord{}
	}
	if err := s.persistDashboardLocked(userID, dash); err != nil {
		s.dashboards[userID] = prev
		return err
	}
	return nil
}

type preferencesPatch struct {
	DisplayName       *string
	Plan              *string
	SeverityThreshold *string
	AutoReviewPRs     *bool
	EmailDigest       *bool
}

func (s *userAccountStore) updatePreferences(userID string, patch preferencesPatch) (UserProfile, UserPreferences, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acct, ok := s.accountsByID[userID]
	if !ok {
		return UserProfile{}, UserPreferences{}, errUserNotFound
	}
	dash, err := s.ensureDashboardLocked(userID)
	if err != nil {
		return UserProfile{}, UserPreferences{}, err
	}

	prevAcct := *acct
	prevDash := cloneTenantDashboard(dash)

	accountChanged := false
	if patch.DisplayName != nil {
		acct.DisplayName = *patch.DisplayName
		accountChanged = true
	}
	if patch.Plan != nil {
		acct.Plan = *patch.Plan
		accountChanged = true
	}

	dashChanged := false
	if patch.SeverityThreshold != nil {
		dash.Preferences.SeverityThreshold = *patch.SeverityThreshold
		dashChanged = true
	}
	if patch.AutoReviewPRs != nil {
		dash.Preferences.AutoReviewPRs = *patch.AutoReviewPRs
		dashChanged = true
	}
	if patch.EmailDigest != nil {
		dash.Preferences.EmailDigest = *patch.EmailDigest
		dashChanged = true
	}

	if accountChanged {
		if err := s.persistAccountsLocked(); err != nil {
			*acct = prevAcct
			s.dashboards[userID] = prevDash
			return UserProfile{}, UserPreferences{}, err
		}
	}
	if dashChanged {
		if err := s.persistDashboardLocked(userID, dash); err != nil {
			*acct = prevAcct
			s.dashboards[userID] = prevDash
			if accountChanged {
				if rbErr := s.persistAccountsLocked(); rbErr != nil {
					log.Printf("veriforge platform: failed to roll back accounts.json after preferences failure for %s: %v", userID, rbErr)
				}
			}
			return UserProfile{}, UserPreferences{}, err
		}
	}
	return acct.UserProfile, dash.Preferences, nil
}

func computeDashboardSummary(reviews []UserReviewRecord, repositories []UserRepositoryRecord) UserDashboardSummary {
	summary := UserDashboardSummary{
		TotalReviews:      len(reviews),
		RepositoriesCount: len(repositories),
	}
	for _, r := range reviews {
		if r.Status == "completed" {
			summary.CompletedReviews++
		}
		summary.TotalFindings += r.FindingsCount
		summary.HighCriticalFindings += r.HighCriticalCount
	}
	return summary
}

type userAccountService struct {
	store                 *userAccountStore
	limiter               *authRateLimiter
	resetEmailLimiter     *authRateLimiter
	githubReposLimiter    *authRateLimiter
	githubOAuth           *githubOAuthService
	mailer                *transactionalMailer
	dodo                  *dodoPaymentsService
	now                   func() time.Time
	initErr               error
	slackHTTPClient       *http.Client
	slackAllowedHosts     []string
	githubReposAPIBaseURL string
	githubReposHTTPClient *http.Client
	githubAppInstallURL   string
	githubReposToken      string
}

func newUserAccountService(store *userAccountStore) *userAccountService {
	var dataDir string
	if store != nil {
		dataDir = store.dir
	}
	return &userAccountService{
		store:              store,
		limiter:            newAuthRateLimiter(authRateLimitMaxAttempts, authRateLimitWindow, authRateLimitMaxIPs),
		resetEmailLimiter:  newAuthRateLimiter(resetEmailRateLimitAttempts, resetEmailRateLimitWindow, resetEmailRateLimitMaxKeys),
		githubReposLimiter: newAuthRateLimiter(githubReposRateLimitMax, githubReposRateLimitWindow, authRateLimitMaxIPs),
		githubOAuth:        newGitHubOAuthService(githubOAuthConfigFromEnv()),
		mailer:             newTransactionalMailer(mailerConfigFromEnv(dataDir)),
		dodo:               newDodoPaymentsService(dodoPaymentsConfigFromEnv()),
		now:                func() time.Time { return time.Now().UTC() },
	}
}

func newUnavailableUserAccountService(err error) *userAccountService {
	if err == nil {
		err = errors.New("user account storage unavailable")
	}
	return &userAccountService{
		githubOAuth: newGitHubOAuthService(githubOAuthConfigFromEnv()),
		mailer:      newTransactionalMailer(mailerConfigFromEnv("")),
		dodo:        newDodoPaymentsService(dodoPaymentsConfigFromEnv()),
		initErr:     err,
		now:         func() time.Time { return time.Now().UTC() },
	}
}

func newUserAccountServiceFromEnv() (*userAccountService, error) {
	dir := strings.TrimSpace(os.Getenv(userAccountsDirEnv))
	store, err := newUserAccountStore(dir)
	if err != nil {
		return nil, fmt.Errorf("initialize user accounts store at %q: %w", dir, err)
	}
	return newUserAccountService(store), nil
}

func (svc *userAccountService) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/auth/providers", svc.withNoStore(svc.handleAuthProviders))
	mux.HandleFunc("GET /v1/auth/github/start", svc.withNoStore(svc.handleGitHubOAuthStart))
	mux.HandleFunc("GET /v1/auth/github/callback", svc.withNoStore(svc.handleGitHubOAuthCallback))
	mux.HandleFunc("POST /v1/auth/signup", svc.withNoStore(svc.handleSignup))
	mux.HandleFunc("POST /v1/auth/login", svc.withNoStore(svc.handleLogin))
	mux.HandleFunc("POST /v1/auth/logout", svc.withNoStore(svc.handleLogout))
	mux.HandleFunc("GET /v1/auth/me", svc.withNoStore(svc.handleAuthMe))
	mux.HandleFunc("GET /v1/me/dashboard", svc.withNoStore(svc.handleGetDashboard))
	mux.HandleFunc("POST /v1/me/reviews", svc.withNoStore(svc.handleUpsertReview))
	mux.HandleFunc("DELETE /v1/me/reviews/{job_id}", svc.withNoStore(svc.handleDeleteReview))
	mux.HandleFunc("POST /v1/me/repositories", svc.withNoStore(svc.handleAddRepository))
	mux.HandleFunc("DELETE /v1/me/repositories/{repo_id}", svc.withNoStore(svc.handleDeleteRepository))
	mux.HandleFunc("PATCH /v1/me/preferences", svc.withNoStore(svc.handleUpdatePreferences))
	svc.registerWorkspaceFeatureRoutes(mux)
	svc.registerCompleteWorkspaceRoutes(mux)
	svc.registerGitHubRepoRoutes(mux)
	svc.registerAccountManagementRoutes(mux)
}

func (svc *userAccountService) withNoStore(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if svc.initErr != nil || svc.store == nil {
			writeUserError(w, http.StatusServiceUnavailable, "user account storage unavailable")
			return
		}
		next(w, r)
	}
}

func writeUserError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.IndexByte(proto, ','); idx >= 0 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   sessionCookieMaxAge,
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func readSessionToken(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

func (svc *userAccountService) enforceCSRF(w http.ResponseWriter, r *http.Request, allowEmptyContentType bool) bool {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		writeUserError(w, http.StatusForbidden, "cross-site request blocked")
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || strings.TrimSpace(r.Host) == "" {
			writeUserError(w, http.StatusForbidden, "cross-origin request blocked")
			return false
		}
		if !originMatchesRequestHost(parsed, r.Host) {
			writeUserError(w, http.StatusForbidden, "cross-origin request blocked")
			return false
		}
	}

	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		if allowEmptyContentType {
			return true
		}
		writeUserError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		writeUserError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	return true
}

func originMatchesRequestHost(originURL *url.URL, reqHost string) bool {
	if strings.EqualFold(originURL.Host, reqHost) {
		return true
	}
	originHost, originPort := splitHostPortDefault(originURL.Host, originURL.Scheme)
	targetHost, targetPort := splitHostPortDefault(reqHost, originURL.Scheme)
	return originHost != "" && strings.EqualFold(originHost, targetHost) && originPort == targetPort
}

func splitHostPortDefault(hostport, scheme string) (string, string) {
	defaultPort := ""
	switch strings.ToLower(scheme) {
	case "http":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		// No explicit port (or bracketed IPv6 without port).
		trimmed := strings.TrimPrefix(strings.TrimSuffix(hostport, "]"), "[")
		return trimmed, defaultPort
	}
	if port == "" {
		port = defaultPort
	}
	return host, port
}

func (svc *userAccountService) checkAuthRateLimit(w http.ResponseWriter, r *http.Request) bool {
	ip := clientIP(r, trustForwardedHeaders())
	allowed, retryAfter := svc.limiter.allow(ip, svc.now())
	if !allowed {
		secs := int(retryAfter.Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeUserError(w, http.StatusTooManyRequests, "too many authentication attempts, please try again later")
		return false
	}
	return true
}

func decodeUserJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxUserAccountBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeUserError(w, http.StatusRequestEntityTooLarge, "request body exceeds maximum allowed size")
			return false
		}
		writeUserError(w, http.StatusBadRequest, "invalid JSON request body")
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeUserError(w, http.StatusBadRequest, "request body must contain a single JSON object")
		return false
	}
	return true
}

func (svc *userAccountService) requireSession(w http.ResponseWriter, r *http.Request) (UserProfile, bool) {
	token := readSessionToken(r)
	if token == "" {
		writeUserError(w, http.StatusUnauthorized, "authentication required")
		return UserProfile{}, false
	}
	user, ok := svc.store.authenticateSession(token)
	if !ok {
		writeUserError(w, http.StatusUnauthorized, "authentication required")
		return UserProfile{}, false
	}
	return user, true
}

type signupRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name,omitempty"`
	Plan        string `json:"plan,omitempty"`
}

func (svc *userAccountService) handleSignup(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	if !svc.checkAuthRateLimit(w, r) {
		return
	}
	var req signupRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	email, err := normalizeAndValidateEmail(req.Email)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSignupPassword(req.Password); err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	plan := strings.ToLower(strings.TrimSpace(req.Plan))
	if plan == "" {
		plan = "free"
	}
	if !validUserPlan(plan) {
		writeUserError(w, http.StatusBadRequest, "plan must be one of free, pro, or team")
		return
	}
	// Paid tiers are activated exclusively via verified Dodo checkout webhooks;
	// keep signup non-blocking for /signup?plan=pro onboarding by starting on free.
	if svc.dodoCheckoutEnabled() && plan != "free" {
		plan = "free"
	}

	displayName := sanitizeDisplayName(req.DisplayName)
	if displayName == "" {
		displayName = deriveDisplayNameFromEmail(email)
	} else if utf8.RuneCountInString(displayName) > maxUserDisplayNameRunes {
		writeUserError(w, http.StatusBadRequest, "display_name must be at most 64 characters")
		return
	}

	user, rawToken, err := svc.store.signup(email, req.Password, displayName, plan)
	if err != nil {
		if errors.Is(err, errEmailAlreadyExists) {
			writeUserError(w, http.StatusConflict, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to create user account")
		return
	}

	setSessionCookie(w, r, rawToken)
	writeJSON(w, http.StatusCreated, map[string]any{"user": user})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (svc *userAccountService) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	if !svc.checkAuthRateLimit(w, r) {
		return
	}
	var req loginRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || req.Password == "" || len(req.Password) > maxUserPasswordBytes {
		runDummyPBKDF2("invalid")
		writeUserError(w, http.StatusUnauthorized, errInvalidCredentials.Error())
		return
	}

	user, rawToken, err := svc.store.login(email, req.Password)
	if err != nil {
		if errors.Is(err, errInvalidCredentials) {
			writeUserError(w, http.StatusUnauthorized, errInvalidCredentials.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to sign in")
		return
	}

	setSessionCookie(w, r, rawToken)
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (svc *userAccountService) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	token := readSessionToken(r)
	if token != "" {
		if err := svc.store.logout(token); err != nil {
			log.Printf("veriforge platform: failed to revoke session on logout: %v", err)
			writeUserError(w, http.StatusInternalServerError, "failed to revoke session")
			return
		}
	}
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (svc *userAccountService) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	token := readSessionToken(r)
	if token != "" {
		if user, ok := svc.store.authenticateSession(token); ok {
			writeJSON(w, http.StatusOK, map[string]any{
				"authenticated": true,
				"user":          user,
				"has_password":  svc.store.hasPassword(user.ID),
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
		"user":          nil,
	})
}

func (svc *userAccountService) handleGetDashboard(w http.ResponseWriter, r *http.Request) {
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	dashboard, err := svc.store.getDashboard(user.ID)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to load dashboard")
		return
	}
	writeJSON(w, http.StatusOK, dashboard)
}

type upsertReviewRequest struct {
	JobID             string     `json:"job_id"`
	Kind              string     `json:"kind"`
	Repository        string     `json:"repository"`
	PullRequest       *int       `json:"pull_request,omitempty"`
	PullRequestURL    string     `json:"pull_request_url,omitempty"`
	Mode              string     `json:"mode"`
	Status            string     `json:"status"`
	FindingsCount     int        `json:"findings_count"`
	HighCriticalCount int        `json:"high_critical_count"`
	CitationsVerified *int       `json:"citations_verified,omitempty"`
	ModelStatus       string     `json:"model_status,omitempty"`
	RecordedAt        *time.Time `json:"recorded_at,omitempty"`
}

func (svc *userAccountService) handleUpsertReview(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req upsertReviewRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	record, err := validateUserReviewInput(req, svc.now())
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := svc.store.upsertReview(user.ID, record)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to save review")
		return
	}
	svc.maybeNotifySpendAlert(user.ID)
	writeJSON(w, http.StatusOK, map[string]any{"review": saved})
}

func (svc *userAccountService) handleDeleteReview(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	jobID := strings.TrimSpace(r.PathValue("job_id"))
	if jobID == "" || len(jobID) > maxUserReviewJobIDChars || containsControlChars(jobID) {
		writeUserError(w, http.StatusBadRequest, "invalid job_id")
		return
	}
	if err := svc.store.deleteReview(user.ID, jobID); err != nil {
		if errors.Is(err, errUserReviewNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete review")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

type addRepositoryRequest struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch,omitempty"`
	AutoReview    *bool  `json:"auto_review,omitempty"`
}

func (svc *userAccountService) handleAddRepository(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req addRepositoryRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}
	fullName, err := validateRepositoryFullName(req.FullName)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err.Error())
		return
	}
	branch := strings.TrimSpace(req.DefaultBranch)
	if branch == "" {
		branch = "main"
	}
	if len(branch) > maxUserRepoBranchChars || containsWhitespaceOrControl(branch) {
		writeUserError(w, http.StatusBadRequest, "invalid default_branch")
		return
	}
	autoReview := true
	if req.AutoReview != nil {
		autoReview = *req.AutoReview
	}

	repo, err := svc.store.addRepository(user.ID, fullName, branch, autoReview)
	if err != nil {
		switch {
		case errors.Is(err, errUserRepositoryDuplicate):
			writeUserError(w, http.StatusConflict, err.Error())
		case errors.Is(err, errUserRepositoryLimit):
			writeUserError(w, http.StatusBadRequest, err.Error())
		default:
			writeUserError(w, http.StatusInternalServerError, "failed to add repository")
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"repository": repo})
}

func (svc *userAccountService) handleDeleteRepository(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, true) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	repoID := strings.TrimSpace(r.PathValue("repo_id"))
	if repoID == "" || len(repoID) > 64 || containsControlChars(repoID) {
		writeUserError(w, http.StatusBadRequest, "invalid repo_id")
		return
	}
	if err := svc.store.deleteRepository(user.ID, repoID); err != nil {
		if errors.Is(err, errUserRepositoryNotFound) {
			writeUserError(w, http.StatusNotFound, err.Error())
			return
		}
		writeUserError(w, http.StatusInternalServerError, "failed to delete repository")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

type updatePreferencesRequest struct {
	DisplayName *string `json:"display_name,omitempty"`
	Plan        *string `json:"plan,omitempty"`
	Preferences *struct {
		SeverityThreshold *string `json:"severity_threshold,omitempty"`
		AutoReviewPRs     *bool   `json:"auto_review_prs,omitempty"`
		EmailDigest       *bool   `json:"email_digest,omitempty"`
	} `json:"preferences,omitempty"`
}

func (svc *userAccountService) handleUpdatePreferences(w http.ResponseWriter, r *http.Request) {
	if !svc.enforceCSRF(w, r, false) {
		return
	}
	user, ok := svc.requireSession(w, r)
	if !ok {
		return
	}
	var req updatePreferencesRequest
	if !decodeUserJSONBody(w, r, &req) {
		return
	}

	var patch preferencesPatch
	if req.DisplayName != nil {
		cleaned := sanitizeDisplayName(*req.DisplayName)
		if cleaned == "" || utf8.RuneCountInString(cleaned) > maxUserDisplayNameRunes {
			writeUserError(w, http.StatusBadRequest, "display_name must be between 1 and 64 characters")
			return
		}
		patch.DisplayName = &cleaned
	}
	if req.Plan != nil {
		plan := strings.ToLower(strings.TrimSpace(*req.Plan))
		if !validUserPlan(plan) {
			writeUserError(w, http.StatusBadRequest, "plan must be one of free, pro, or team")
			return
		}
		if svc.dodoCheckoutEnabled() && plan != "free" {
			writeUserError(w, http.StatusPaymentRequired, "paid plan upgrades require checkout")
			return
		}
		patch.Plan = &plan
	}
	if req.Preferences != nil {
		if req.Preferences.SeverityThreshold != nil {
			threshold := strings.ToLower(strings.TrimSpace(*req.Preferences.SeverityThreshold))
			if !validSeverityThreshold(threshold) {
				writeUserError(w, http.StatusBadRequest, "severity_threshold must be one of low, medium, high, or critical")
				return
			}
			patch.SeverityThreshold = &threshold
		}
		if req.Preferences.AutoReviewPRs != nil {
			v := *req.Preferences.AutoReviewPRs
			patch.AutoReviewPRs = &v
		}
		if req.Preferences.EmailDigest != nil {
			v := *req.Preferences.EmailDigest
			patch.EmailDigest = &v
		}
	}

	updatedUser, updatedPrefs, err := svc.store.updatePreferences(user.ID, patch)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, "failed to update preferences")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":        updatedUser,
		"preferences": updatedPrefs,
	})
}

// Crypto & ID helpers

func hashPasswordPBKDF2(password string) (string, string, error) {
	salt := make([]byte, pbkdf2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", "", err
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return "", "", err
	}
	return hex.EncodeToString(salt), hex.EncodeToString(derived), nil
}

func verifyPasswordPBKDF2(password, saltHex, expectedHashHex string) bool {
	salt, err := hex.DecodeString(saltHex)
	if err != nil || len(salt) != pbkdf2SaltLen {
		runDummyPBKDF2(password)
		return false
	}
	expectedHash, err := hex.DecodeString(expectedHashHex)
	if err != nil || len(expectedHash) != pbkdf2KeyLen {
		runDummyPBKDF2(password)
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, expectedHash) == 1
}

func runDummyPBKDF2(password string) {
	if len(password) > maxUserPasswordBytes {
		password = password[:maxUserPasswordBytes]
	}
	_, _ = pbkdf2.Key(sha256.New, password, dummyPasswordSalt, pbkdf2Iterations, pbkdf2KeyLen)
}

func generateSessionToken() (string, error) {
	raw := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func sha256HexString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func generateUserID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "usr_" + hex.EncodeToString(raw[:]), nil
}

func generateRepoID() (string, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "repo_" + hex.EncodeToString(raw[:]), nil
}

func generateWorkspaceSlug(displayName, email string) (string, error) {
	base := slugifyASCII(displayName)
	if base == "" {
		local, _, _ := strings.Cut(email, "@")
		base = slugifyASCII(local)
	}
	if base == "" {
		base = "workspace"
	}
	var suffix [2]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	return base + "-" + hex.EncodeToString(suffix[:]), nil
}

func slugifyASCII(input string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(input)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// Validation helpers

func normalizeAndValidateEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" || len(email) > maxUserEmailLen {
		return "", errors.New("email is invalid")
	}
	if containsWhitespaceOrControl(email) {
		return "", errors.New("email is invalid")
	}
	local, domain, ok := strings.Cut(email, "@")
	if !ok || strings.Contains(domain, "@") {
		return "", errors.New("email is invalid")
	}
	if len(local) == 0 || len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return "", errors.New("email is invalid")
	}
	if len(domain) < 3 || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return "", errors.New("email is invalid")
	}
	labels := strings.Split(domain, ".")
	for i, label := range labels {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errors.New("email is invalid")
		}
		for _, r := range label {
			isLetter := r >= 'a' && r <= 'z'
			isDigit := r >= '0' && r <= '9'
			if i == len(labels)-1 {
				if !isLetter {
					return "", errors.New("email is invalid")
				}
			} else if !isLetter && !isDigit && r != '-' {
				return "", errors.New("email is invalid")
			}
		}
	}
	if len(labels[len(labels)-1]) < 2 {
		return "", errors.New("email is invalid")
	}
	return email, nil
}

func validateSignupPassword(password string) error {
	count := utf8.RuneCountInString(password)
	if count < minUserPasswordRunes || count > maxUserPasswordRunes || len(password) > maxUserPasswordBytes {
		return errors.New("password must be between 8 and 128 characters")
	}
	return nil
}

func validUserPlan(plan string) bool {
	return plan == "free" || plan == "pro" || plan == "team"
}

func validSeverityThreshold(level string) bool {
	return level == "low" || level == "medium" || level == "high" || level == "critical"
}

func sanitizeDisplayName(raw string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func deriveDisplayNameFromEmail(email string) string {
	local, _, _ := strings.Cut(email, "@")
	replacer := strings.NewReplacer(".", " ", "_", " ", "-", " ", "+", " ")
	cleaned := sanitizeDisplayName(replacer.Replace(local))
	if cleaned == "" {
		return "Veriforge User"
	}
	runes := []rune(cleaned)
	if len(runes) > maxUserDisplayNameRunes {
		cleaned = strings.TrimSpace(string(runes[:maxUserDisplayNameRunes]))
	}
	if cleaned == "" {
		return "Veriforge User"
	}
	return cleaned
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func containsWhitespaceOrControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func validateRepositoryFullName(raw string) (string, error) {
	fullName := strings.TrimSpace(raw)
	if fullName == "" || len(fullName) > maxUserRepoFullNameChars || !repoFullNamePattern.MatchString(fullName) {
		return "", errors.New("full_name must be in owner/repo format")
	}
	owner, repo, _ := strings.Cut(fullName, "/")
	if owner == "." || owner == ".." || repo == "." || repo == ".." {
		return "", errors.New("full_name must be in owner/repo format")
	}
	return fullName, nil
}

func validateUserReviewInput(req upsertReviewRequest, now time.Time) (UserReviewRecord, error) {
	jobID := strings.TrimSpace(req.JobID)
	if jobID == "" || len(jobID) > maxUserReviewJobIDChars || containsControlChars(jobID) || strings.ContainsAny(jobID, "/\\") {
		return UserReviewRecord{}, errors.New("job_id is invalid")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind != "pr" && kind != "diff" {
		return UserReviewRecord{}, errors.New("kind must be pr or diff")
	}
	status := strings.ToLower(strings.TrimSpace(req.Status))
	switch status {
	case "queued", "running", "completed", "failed", "cancelled":
	default:
		return UserReviewRecord{}, errors.New("status must be queued, running, completed, failed, or cancelled")
	}
	repo := strings.TrimSpace(req.Repository)
	if len(repo) > maxUserReviewRepoChars || containsControlChars(repo) {
		return UserReviewRecord{}, errors.New("repository is invalid")
	}
	if req.PullRequest != nil && *req.PullRequest < 1 {
		return UserReviewRecord{}, errors.New("pull_request must be positive")
	}
	prURL := strings.TrimSpace(req.PullRequestURL)
	if prURL != "" {
		if len(prURL) > maxUserReviewURLChars || containsControlChars(prURL) {
			return UserReviewRecord{}, errors.New("pull_request_url is invalid")
		}
		parsed, err := url.Parse(prURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return UserReviewRecord{}, errors.New("pull_request_url must be an http or https URL")
		}
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "review"
	}
	if len(mode) > maxUserReviewModeChars || containsControlChars(mode) {
		return UserReviewRecord{}, errors.New("mode is invalid")
	}
	if req.FindingsCount < 0 || req.HighCriticalCount < 0 {
		return UserReviewRecord{}, errors.New("finding counts must be non-negative")
	}
	if req.CitationsVerified != nil && *req.CitationsVerified < 0 {
		return UserReviewRecord{}, errors.New("citations_verified must be non-negative")
	}
	modelStatus := strings.TrimSpace(req.ModelStatus)
	if len(modelStatus) > 64 || containsControlChars(modelStatus) {
		return UserReviewRecord{}, errors.New("model_status is invalid")
	}
	recordedAt := now
	if req.RecordedAt != nil && !req.RecordedAt.IsZero() {
		recordedAt = req.RecordedAt.UTC()
	}

	var prCopy *int
	if req.PullRequest != nil {
		v := *req.PullRequest
		prCopy = &v
	}
	var citCopy *int
	if req.CitationsVerified != nil {
		v := *req.CitationsVerified
		citCopy = &v
	}

	return UserReviewRecord{
		JobID:             jobID,
		Kind:              kind,
		Repository:        repo,
		PullRequest:       prCopy,
		PullRequestURL:    prURL,
		Mode:              mode,
		Status:            status,
		FindingsCount:     req.FindingsCount,
		HighCriticalCount: req.HighCriticalCount,
		CitationsVerified: citCopy,
		ModelStatus:       modelStatus,
		RecordedAt:        recordedAt,
	}, nil
}

// Atomic file helper with strict 0700 parent dir and 0600 file permissions.

func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	if err := syncDirectory(dir); err != nil {
		return err
	}
	return nil
}

func stripUTF8BOM(data []byte) []byte {
	return bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
}
