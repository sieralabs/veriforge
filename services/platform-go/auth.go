package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	platformAuthEnv = "VERIFORGE_PLATFORM_AUTH_IDENTITIES"
	maxAuditRecords = 1024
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
	Principal  string    `json:"principal"`
	TenantID   string    `json:"tenant_id"`
	Repository string    `json:"repository,omitempty"`
	Allowed    bool      `json:"allowed"`
	At         time.Time `json:"at"`
}

type Authorizer struct {
	principals []configuredPrincipal
	mu         sync.Mutex
	audit      []AuditRecord
}

func NewAuthorizer(principals []configuredPrincipal) (*Authorizer, error) {
	if len(principals) == 0 {
		return nil, errors.New("at least one platform identity is required")
	}
	for _, identity := range principals {
		if identity.Token == "" || identity.Principal.ID == "" || identity.TenantID == "" || identity.Repository == "" || !validRole(identity.Role) {
			return nil, errors.New("platform identity is incomplete")
		}
	}
	return &Authorizer{principals: append([]configuredPrincipal(nil), principals...)}, nil
}

func AuthorizerFromEnv() (*Authorizer, error) {
	value := os.Getenv(platformAuthEnv)
	if value == "" {
		return nil, errors.New("required platform authentication configuration is missing")
	}
	var identities []configuredPrincipal
	if err := json.Unmarshal([]byte(value), &identities); err != nil {
		return nil, errors.New("platform authentication configuration is invalid")
	}
	return NewAuthorizer(identities)
}

func validRole(role Role) bool {
	return role == RoleOwner || role == RoleOperator || role == RoleReviewer || role == RoleService
}

func (a *Authorizer) Authenticate(r *http.Request) (Principal, bool) {
	provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if provided == "" || provided == r.Header.Get("Authorization") {
		a.record(AuditRecord{Event: "authentication_denied", Allowed: false, At: time.Now().UTC()})
		return Principal{}, false
	}
	for _, identity := range a.principals {
		if len(provided) == len(identity.Token) && subtle.ConstantTimeCompare([]byte(provided), []byte(identity.Token)) == 1 {
			a.record(AuditRecord{Event: "authenticated", Principal: identity.ID, TenantID: identity.TenantID, Repository: identity.Repository, Allowed: true, At: time.Now().UTC()})
			return identity.Principal, true
		}
	}
	a.record(AuditRecord{Event: "authentication_denied", Allowed: false, At: time.Now().UTC()})
	return Principal{}, false
}

func (a *Authorizer) Authorize(principal Principal, operation string, tenantID, repository string) bool {
	if principal.TenantID != tenantID || principal.Repository != repository {
		a.record(AuditRecord{Event: operation, Principal: principal.ID, TenantID: tenantID, Repository: repository, Allowed: false, At: time.Now().UTC()})
		return false
	}
	allowed := false
	switch operation {
	case "review_submit":
		allowed = principal.Role == RoleOwner || principal.Role == RoleOperator || principal.Role == RoleService
	case "review_read":
		allowed = validRole(principal.Role)
	case "review_cancel":
		allowed = principal.Role == RoleOwner || principal.Role == RoleOperator
	}
	a.record(AuditRecord{Event: operation, Principal: principal.ID, TenantID: tenantID, Repository: repository, Allowed: allowed, At: time.Now().UTC()})
	return allowed
}

func (a *Authorizer) record(record AuditRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.audit) == maxAuditRecords {
		a.audit = a.audit[1:]
	}
	a.audit = append(a.audit, record)
}

func (a *Authorizer) AuditRecords() []AuditRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]AuditRecord(nil), a.audit...)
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
