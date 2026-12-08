package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthzDeniesMissingWrongTenantAndReviewerCancel(t *testing.T) {
	a, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "owner-secret", Principal: Principal{ID: "owner", TenantID: "tenant-a", Repository: "org/repo", Role: RoleOwner}},
		{Token: "reviewer-secret", Principal: Principal{ID: "reviewer", TenantID: "tenant-a", Repository: "org/repo", Role: RoleReviewer}},
		{Token: "other-secret", Principal: Principal{ID: "other", TenantID: "tenant-b", Repository: "org/repo", Role: RoleOwner}},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandlerWithAuthorizer(a)
	body := `{"job_id":"job-auth","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`
	for name, token := range map[string]string{"missing": "", "wrong-tenant": "other-secret"} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			req.Header.Set("X-Veriforge-Tenant", "tenant-a")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || (token != "" && strings.Contains(rec.Body.String(), token)) {
				t.Fatalf("status/body leaked: %d %s", rec.Code, rec.Body)
			}
		})
	}
	owner := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(body))
	owner.Header.Set("Authorization", "Bearer owner-secret")
	owner.Header.Set("X-Veriforge-Tenant", "tenant-a")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, owner)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit = %d: %s", rec.Code, rec.Body)
	}
	cross := httptest.NewRequest(http.MethodGet, "/v1/reviews/job-auth", nil)
	cross.Header.Set("Authorization", "Bearer other-secret")
	cross.Header.Set("X-Veriforge-Tenant", "tenant-b")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, cross)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant read = %d", rec.Code)
	}
	reviewer := httptest.NewRequest(http.MethodPost, "/v1/reviews/job-auth/cancel", nil)
	reviewer.Header.Set("Authorization", "Bearer reviewer-secret")
	reviewer.Header.Set("X-Veriforge-Tenant", "tenant-a")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reviewer)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("reviewer cancel = %d", rec.Code)
	}
}

func TestJobExistenceIsNotDisclosedBeforeAuthorization(t *testing.T) {
	a, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{
		{Token: "owner-secret", Principal: Principal{ID: "owner", TenantID: "tenant-a", Repository: "org/repo", Role: RoleOwner}},
		{Token: "other-secret", Principal: Principal{ID: "other", TenantID: "tenant-b", Repository: "org/repo", Role: RoleOwner}},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandlerWithAuthorizer(a)
	submit := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(`{"job_id":"hidden-job","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`))
	submit.Header.Set("Authorization", "Bearer owner-secret")
	submit.Header.Set("X-Veriforge-Tenant", "tenant-a")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, submit)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit = %d", rec.Code)
	}

	for _, methodPath := range [][2]string{{http.MethodGet, "/v1/reviews/hidden-job"}, {http.MethodGet, "/v1/reviews/missing-job"}, {http.MethodPost, "/v1/reviews/hidden-job/cancel"}, {http.MethodPost, "/v1/reviews/missing-job/cancel"}} {
		req := httptest.NewRequest(methodPath[0], methodPath[1], nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("anonymous %s %s = %d, want uniform 403", methodPath[0], methodPath[1], rec.Code)
		}
	}
	for _, id := range []string{"hidden-job", "missing-job"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/reviews/"+id, nil)
		req.Header.Set("Authorization", "Bearer other-secret")
		req.Header.Set("X-Veriforge-Tenant", "tenant-b")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant read %s = %d, want uniform 404", id, rec.Code)
		}
	}
}

func TestQuotaIsTenantOwnedAndIdempotentReplayDoesNotConsumeQuota(t *testing.T) {
	a, _ := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{{Token: "quota-secret", Principal: Principal{ID: "svc", TenantID: "tenant-a", Repository: "org/repo", Role: RoleService}}}, 1)
	h := newHandlerWithAuthorizer(a)
	request := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(`{"job_id":"`+id+`","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`))
		req.Header.Set("Authorization", "Bearer quota-secret")
		req.Header.Set("X-Veriforge-Tenant", "tenant-a")
		req.Header.Set("Idempotency-Key", "same")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := request("quota-job"); rec.Code != http.StatusAccepted {
		t.Fatalf("first submit = %d", rec.Code)
	}
	if rec := request("quota-job"); rec.Code != http.StatusOK {
		t.Fatalf("idempotent replay = %d", rec.Code)
	}
	if rec := request("second-job"); rec.Code != http.StatusConflict {
		t.Fatalf("different payload conflict = %d", rec.Code)
	}
	if len(a.AuditRecords()) == 0 {
		t.Fatal("expected audit events")
	}
}

func quotaRequest(h http.Handler, token, tenant, id, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/reviews", strings.NewReader(`{"job_id":"`+id+`","repository":"org/repo","commit_sha":"abcdef1","mode":"review"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Veriforge-Tenant", tenant)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestQuotaRejectedFirstSubmitDoesNotLeaveIdempotencyOrphan(t *testing.T) {
	a, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{{Token: "quota-secret", Principal: Principal{ID: "svc", TenantID: "tenant-a", Repository: "org/repo", Role: RoleService}}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	a.usage["tenant-a"] = 1
	h := newHandlerWithAuthorizer(a)
	if rec := quotaRequest(h, "quota-secret", "tenant-a", "rejected-job", "retry-key"); rec.Code != http.StatusForbidden {
		t.Fatalf("rejected first submit = %d: %s", rec.Code, rec.Body)
	}
	if rec := quotaRequest(h, "quota-secret", "tenant-a", "rejected-job", "retry-key"); rec.Code != http.StatusForbidden {
		t.Fatalf("rejected replay = %d: %s", rec.Code, rec.Body)
	}
	a.mu.Lock()
	a.usage["tenant-a"] = 0
	a.mu.Unlock()
	if rec := quotaRequest(h, "quota-secret", "tenant-a", "rejected-job", "retry-key"); rec.Code != http.StatusAccepted {
		t.Fatalf("valid later submit with rejected key = %d: %s", rec.Code, rec.Body)
	}
}

func TestConcurrentQuotaReservationAllowsOnlyOneSubmit(t *testing.T) {
	a, err := NewAuthorizerWithConfig(AuthModeEnforced, []configuredPrincipal{{Token: "quota-secret", Principal: Principal{ID: "svc", TenantID: "tenant-a", Repository: "org/repo", Role: RoleService}}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandlerWithAuthorizer(a)
	results := make(chan int, 32)
	for i := 0; i < 32; i++ {
		go func(i int) {
			results <- quotaRequest(h, "quota-secret", "tenant-a", "concurrent-"+string(rune('a'+i)), "key-"+string(rune('a'+i))).Code
		}(i)
	}
	accepted, denied := 0, 0
	for i := 0; i < 32; i++ {
		switch <-results {
		case http.StatusAccepted:
			accepted++
		case http.StatusForbidden:
			denied++
		default:
			t.Fatalf("unexpected concurrent status")
		}
	}
	if accepted != 1 || denied != 31 {
		t.Fatalf("concurrent outcomes = %d accepted, %d denied", accepted, denied)
	}
}

func TestTenantIdempotencyKeysAreNamespaced(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{})
	first := testJob()
	if _, duplicate, err := o.SubmitOwned(first, "tenant-key", "tenant-a"); err != nil || duplicate {
		t.Fatalf("initial owned submit = duplicate %v err %v", duplicate, err)
	}
	second := testJob()
	second.JobID = "job-tenant-b"
	if result, duplicate, err := o.SubmitOwned(second, "tenant-key", "tenant-b"); err != nil || duplicate || result.JobID != second.JobID {
		t.Fatalf("other tenant submit = %#v duplicate %v err %v", result, duplicate, err)
	}
	if _, duplicate, err := o.SubmitOwned(first, "tenant-key", "tenant-a"); err != nil || !duplicate {
		t.Fatalf("same-tenant replay = duplicate %v err %v", duplicate, err)
	}
	conflicting := first
	conflicting.Mode = "qa"
	if _, duplicate, err := o.SubmitOwned(conflicting, "tenant-key", "tenant-a"); err == nil || duplicate {
		t.Fatalf("same-tenant conflicting replay = duplicate %v err %v", duplicate, err)
	}
	if _, duplicate, err := o.SubmitOwned(first, "tenant-key", "tenant-b"); err == nil || duplicate {
		t.Fatalf("cross-tenant job id collision was accepted: duplicate %v err %v", duplicate, err)
	}
}

func TestWebhookOwnedJobUsesTenantForStatusAndCancel(t *testing.T) {
	o := NewOrchestrator(RetryPolicy{})
	if _, duplicate, err := o.SubmitOwned(testJob(), "github:delivery", "tenant-a"); err != nil || duplicate {
		t.Fatalf("webhook submit = duplicate %v err %v", duplicate, err)
	}
	if owner, ok := o.owner("job-1"); !ok || owner != "tenant-a" {
		t.Fatalf("owner = %q, present %v", owner, ok)
	}
}
