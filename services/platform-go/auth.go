package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	platformAuthEnv     = "VERIFORGE_PLATFORM_AUTH_IDENTITIES"
	platformAuthModeEnv = "VERIFORGE_PLATFORM_AUTH_MODE"
	platformQuotaEnv    = "VERIFORGE_PLATFORM_QUOTA_PER_TENANT"
	maxAuditRecords     = 1024
	defaultTenantQuota  = 100
)

type AuthMode string

const (
	AuthModeEnforced AuthMode = "enforced"
	AuthModeDogfood  AuthMode = "dogfood"
)

type Role string

const (
	RoleOwner    Role = "owner"
	RoleOperator Role = "operator"
	RoleReviewer Role = "reviewer"
	RoleService  Role = "service"
)

type Principal struct {
	ID         string `json:"id"`
	TenantID   string `json:"tenant_id"`
	Repository string `json:"repository"`
	Role       Role   `json:"role"`
}

type configuredPrincipal struct {
	Token string `json:"token"`
	Principal
}

type AuditRecord struct {
	Event      string    `json:"event"`
	Principal  string    `json:"principal,omitempty"`
	TenantID   string    `json:"tenant_id,omitempty"`
	Repository string    `json:"repository,omitempty"`
	Allowed    bool      `json:"allowed"`
	At         time.Time `json:"at"`
}

type Authorizer struct {
	mode       AuthMode
	principals []configuredPrincipal
	quota      int
	mu         sync.Mutex
	usage      map[string]int
	audit      []AuditRecord
}

func NewAuthorizer(principals []configuredPrincipal) (*Authorizer, error) {
	return NewAuthorizerWithConfig(AuthModeEnforced, principals, defaultTenantQuota)
}
func NewAuthorizerWithConfig(mode AuthMode, principals []configuredPrincipal, quota int) (*Authorizer, error) {
	if mode != AuthModeEnforced && mode != AuthModeDogfood {
		return nil, errors.New("authentication mode is invalid")
	}
	if len(principals) == 0 {
		return nil, errors.New("at least one platform identity is required")
	}
	if quota < 1 {
		return nil, errors.New("tenant quota must be positive")
	}
	for _, identity := range principals {
		if identity.Token == "" || identity.Principal.ID == "" || identity.TenantID == "" || identity.Repository == "" || !validRole(identity.Role) {
			return nil, errors.New("platform identity is incomplete")
		}
	}
	return &Authorizer{mode: mode, principals: append([]configuredPrincipal(nil), principals...), quota: quota, usage: make(map[string]int)}, nil
}

func AuthorizerFromEnv() (*Authorizer, error) {
	mode := AuthMode(strings.TrimSpace(os.Getenv(platformAuthModeEnv)))
	if mode == "" {
		mode = AuthModeEnforced
	}
	value := os.Getenv(platformAuthEnv)
	if value == "" {
		return nil, errors.New("required platform authentication configuration is missing")
	}
	var identities []configuredPrincipal
	if err := json.Unmarshal([]byte(value), &identities); err != nil {
		return nil, errors.New("platform authentication configuration is invalid")
	}
	quota := defaultTenantQuota
	if value := strings.TrimSpace(os.Getenv(platformQuotaEnv)); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return nil, errors.New("tenant quota configuration is invalid")
		}
		quota = parsed
	}
	return NewAuthorizerWithConfig(mode, identities, quota)
}

func validRole(role Role) bool {
	return role == RoleOwner || role == RoleOperator || role == RoleReviewer || role == RoleService
}
func (a *Authorizer) Dogfood() bool { return a.mode == AuthModeDogfood }

func (a *Authorizer) Authenticate(r *http.Request) (Principal, bool) {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.SplitN(value, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		a.record(AuditRecord{Event: "authentication_denied", Allowed: false, At: time.Now().UTC()})
		return Principal{}, false
	}
	provided := strings.TrimSpace(parts[1])
	for _, identity := range a.principals {
		if len(provided) == len(identity.Token) && subtle.ConstantTimeCompare([]byte(provided), []byte(identity.Token)) == 1 {
			a.record(AuditRecord{Event: "authenticated", Principal: identity.ID, TenantID: identity.TenantID, Repository: identity.Repository, Allowed: true, At: time.Now().UTC()})
			return identity.Principal, true
		}
	}
	a.record(AuditRecord{Event: "authentication_denied", Allowed: false, At: time.Now().UTC()})
	return Principal{}, false
}

func (a *Authorizer) Authorize(principal Principal, operation, tenantID, repository string) bool {
	allowed := principal.TenantID == tenantID && principal.Repository == repository
	if allowed {
		switch operation {
		case "review_submit", "audit_submit":
			allowed = principal.Role == RoleOwner || principal.Role == RoleOperator || principal.Role == RoleService
		case "review_read", "audit_read":
			allowed = validRole(principal.Role)
		case "review_cancel":
			allowed = principal.Role == RoleOwner || principal.Role == RoleOperator
		case "missed_adjudicate":
			allowed = principal.Role == RoleOwner || principal.Role == RoleOperator
		default:
			allowed = false
		}
	}
	a.record(AuditRecord{Event: operation, Principal: principal.ID, TenantID: tenantID, Repository: repository, Allowed: allowed, At: time.Now().UTC()})
	return allowed
}

func (a *Authorizer) Reserve(principal Principal, operation, tenantID, repository string) bool {
	if !a.Authorize(principal, operation, tenantID, repository) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.usage[tenantID] >= a.quota {
		a.audit = appendBounded(a.audit, AuditRecord{Event: "tenant_quota_exceeded", Principal: principal.ID, TenantID: tenantID, Repository: repository, Allowed: false, At: time.Now().UTC()})
		return false
	}
	a.usage[tenantID]++
	return true
}

// ReserveWebhook binds native GitHub admission to the configured tenant and
// repository identity, then uses the same quota accounting as API submissions.
// GitHub has no platform bearer credential, so the HMAC-verified webhook
// boundary supplies the identity binding from configuration.
func (a *Authorizer) ReserveWebhook(tenantID, repository string) bool {
	for _, identity := range a.principals {
		if identity.TenantID == tenantID && identity.Repository == repository && (identity.Role == RoleOwner || identity.Role == RoleOperator || identity.Role == RoleService) {
			return a.Reserve(identity.Principal, "review_submit", tenantID, repository)
		}
	}
	return false
}

func (a *Authorizer) Release(tenantID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.usage[tenantID] > 0 {
		a.usage[tenantID]--
	}
}

func (a *Authorizer) AuditRecords() []AuditRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]AuditRecord(nil), a.audit...)
}
func appendBounded(records []AuditRecord, record AuditRecord) []AuditRecord {
	if len(records) == maxAuditRecords {
		records = records[1:]
	}
	return append(records, record)
}
func (a *Authorizer) record(record AuditRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.audit = appendBounded(a.audit, record)
}

func requireAuthorization(a *Authorizer, operation string, r *http.Request, tenantID, repository string) (Principal, bool) {
	principal, ok := a.Authenticate(r)
	if !ok || !a.Authorize(principal, operation, tenantID, repository) {
		return Principal{}, false
	}
	return principal, true
}
func writeDenied(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "forbidden", "the authenticated identity is not authorized for this resource")
}
