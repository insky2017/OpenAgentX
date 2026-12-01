package sqlite

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	webauth "openagentx/internal/auth/web"
	"openagentx/internal/domain"
)

func slidingFixture(t *testing.T) (*Repository, *webauth.Manager, *time.Time) {
	t.Helper()
	r, _ := openTestRepository(t, nil)
	now := repositoryTestTime
	r.now = func() time.Time { return now }
	password, err := webauth.HashPassword("sliding-test-password")
	if err != nil {
		t.Fatal(err)
	}
	owner := &domain.Principal{ID: "web-sliding-owner", Kind: domain.PrincipalHuman, Status: domain.IdentityActive, DisplayName: "Owner"}
	daemon := &domain.Principal{ID: "daemon", Kind: domain.PrincipalSystem, Status: domain.IdentityActive, DisplayName: "daemon"}
	org := &domain.Organization{ID: "default", Name: "Default", Status: domain.IdentityActive}
	user := &domain.WebUserRecord{ID: "web-sliding", PrincipalID: owner.ID, Username: "owner", PasswordDigest: password, Roles: []domain.WebRole{domain.WebRoleOwner}, Status: domain.IdentityActive}
	if _, err = r.Initialize(context.Background(), owner, daemon, org, user, bootstrapEvents("sliding", owner.ID, org.ID, user.ID)); err != nil {
		t.Fatal(err)
	}
	m := webauth.NewManager(webauth.Config{Store: r, Now: func() time.Time { return now }})
	return r, m, &now
}

func TestWebSlidingTransactionThresholdReadOnlyAndRevocation(t *testing.T) {
	r, m, clock := slidingFixture(t)
	ctx := context.Background()
	s, err := m.Login("owner", "sliding-test-password")
	if err != nil {
		t.Fatal(err)
	}
	original := *s
	cookies := httptest.NewRecorder()
	webauth.SetSessionCookie(cookies, s)
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookies.Result().Cookies()[0])
	*clock = clock.Add(48 * time.Hour)
	if _, err = m.Authenticate(req); err != nil {
		t.Fatal(err)
	}
	if err = m.RefreshCSRF(ctx, s); err != nil {
		t.Fatal(err)
	}
	row, _ := r.GetWebSession(ctx, s.IDDigest)
	if !row.LastActivityAt.Equal(original.LastSeen) || !row.IdleExpiresAt.Equal(original.IdleExpiresAt) {
		t.Fatal("read or CSRF fetch renewed session")
	}
	if changed, err := m.Renew(ctx, s, s.CSRFToken); err != nil || changed {
		t.Fatalf("12-day boundary renewed: changed=%v err=%v", changed, err)
	}
	*clock = clock.Add(time.Second)
	if _, err = m.Renew(ctx, s, "wrong"); err == nil {
		t.Fatal("bad CSRF accepted")
	}
	if changed, err := m.Renew(ctx, s, s.CSRFToken); err != nil || !changed {
		t.Fatalf("below threshold failed changed=%v err=%v", changed, err)
	}
	if !s.AbsoluteExpiresAt.Equal(clock.Add(webauth.SessionLifetime)) || !s.IdleExpiresAt.Equal(s.AbsoluteExpiresAt) {
		t.Fatal("incorrect sliding expiry")
	}
	saved := s.AbsoluteExpiresAt
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			record, changed, err := r.RenewWebSession(ctx, s.IDDigest, s.CSRFDigest, *clock, webauth.SessionLifetime, webauth.RenewalThreshold)
			if err != nil || changed || !record.AbsoluteExpiresAt.Equal(saved) {
				t.Errorf("concurrent throttle changed=%v err=%v", changed, err)
			}
		}()
	}
	wg.Wait()
	if err = m.Revoke(ctx, s); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Authenticate(req); err == nil {
		t.Fatal("revocation not observed")
	}
	if _, _, err = r.RenewWebSession(ctx, s.IDDigest, s.CSRFDigest, *clock, webauth.SessionLifetime, webauth.RenewalThreshold); err == nil {
		t.Fatal("revoked session resurrected")
	}
}

func TestWebSlidingAccountChangesExpiryAndRollback(t *testing.T) {
	for _, scenario := range []string{"disabled", "principal-disabled", "password", "expired", "rollback", "roles"} {
		t.Run(scenario, func(t *testing.T) {
			r, m, clock := slidingFixture(t)
			ctx := context.Background()
			s, err := m.Login("owner", "sliding-test-password")
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			webauth.SetSessionCookie(rec, s)
			req := httptest.NewRequest("GET", "/", nil)
			req.AddCookie(rec.Result().Cookies()[0])
			*clock = clock.Add(3 * 24 * time.Hour)
			switch scenario {
			case "disabled":
				_, err = r.db.Exec(`UPDATE web_users SET status='disabled' WHERE web_user_id='web-sliding'`)
			case "principal-disabled":
				_, err = r.db.Exec(`UPDATE principals SET status='disabled' WHERE principal_id='web-sliding-owner'`)
			case "password":
				_, err = r.db.Exec(`UPDATE web_users SET password_changed_at=? WHERE web_user_id='web-sliding'`, formatTime(*clock))
			case "expired":
				*clock = s.IdleExpiresAt
			case "rollback":
				r.faultInjector = func(FaultPoint) error { return errors.New("injected transaction failure") }
			case "roles":
				_, err = r.db.Exec(`UPDATE web_users SET roles_json='["viewer"]' WHERE web_user_id='web-sliding'`)
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "roles" {
				current, err := m.Authenticate(req)
				if err != nil || webauth.RequireRole(current, webauth.RoleOwner) == nil {
					t.Fatal("stale cached owner role")
				}
				return
			}
			if _, err = m.Renew(ctx, s, s.CSRFToken); err == nil {
				t.Fatal("invalid or failed renewal accepted")
			}
			if scenario != "rollback" {
				if _, err = m.Authenticate(req); err == nil {
					t.Fatal("invalid identity/expiry accepted")
				}
			}
			if scenario == "rollback" {
				row, err := r.GetWebSession(ctx, s.IDDigest)
				if err != nil || !row.AbsoluteExpiresAt.Equal(s.AbsoluteExpiresAt) {
					t.Fatal("failed transaction changed expiry")
				}
			}
		})
	}
}

func TestWebBulkRevocationPreviewCASAuditAndRollback(t *testing.T) {
	r, m, _ := slidingFixture(t)
	ctx := context.Background()
	s, err := m.Login("owner", "sliding-test-password")
	if err != nil {
		t.Fatal(err)
	}
	var installation string
	if err = r.db.QueryRow(`SELECT installation_id FROM installation_metadata`).Scan(&installation); err != nil {
		t.Fatal(err)
	}
	input := domain.RevokeWebSessionsInput{InstallationID: installation}
	preview, err := r.RevokeWebSessions(ctx, "web-sliding-owner", input)
	if err != nil || preview.EligibleCount != 1 || preview.Applied {
		t.Fatal("invalid preview", err)
	}
	wrong := 2
	input.Apply = true
	input.ExpectedCount = &wrong
	if _, err = r.RevokeWebSessions(ctx, "web-sliding-owner", input); err == nil {
		t.Fatal("stale count accepted")
	}
	one := 1
	input.ExpectedCount = &one
	r.faultInjector = func(FaultPoint) error { return errors.New("rollback") }
	if _, err = r.RevokeWebSessions(ctx, "web-sliding-owner", input); err == nil {
		t.Fatal("fault ignored")
	}
	r.faultInjector = nil
	row, _ := r.GetWebSession(ctx, s.IDDigest)
	if row.RevokedAt != nil {
		t.Fatal("failed bulk revocation escaped rollback")
	}
	result, err := r.RevokeWebSessions(ctx, "web-sliding-owner", input)
	if err != nil || result.RevokedCount != 1 {
		t.Fatal("bulk revoke failed", err)
	}
	var count int
	if err = r.db.QueryRow(`SELECT COUNT(*) FROM event_journal WHERE event_type='web_sessions.revoked'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("audit missing", err)
	}
}

func TestWebRenewalRacingLogoutNeverResurrects(t *testing.T) {
	r, m, clock := slidingFixture(t)
	ctx := context.Background()
	s, err := m.Login("owner", "sliding-test-password")
	if err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(72 * time.Hour)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, _, _ = r.RenewWebSession(ctx, s.IDDigest, s.CSRFDigest, *clock, webauth.SessionLifetime, webauth.RenewalThreshold)
	}()
	go func() {
		defer wg.Done()
		<-start
		if err := r.RevokeWebSession(ctx, s.IDDigest, *clock); err != nil {
			t.Error(err)
		}
	}()
	close(start)
	wg.Wait()
	record, err := r.GetWebSession(ctx, s.IDDigest)
	if err != nil || record.RevokedAt == nil {
		t.Fatal("logout race resurrected session", err)
	}
	if _, _, err = r.RenewWebSession(ctx, s.IDDigest, s.CSRFDigest, *clock, webauth.SessionLifetime, webauth.RenewalThreshold); err == nil {
		t.Fatal("post-race renewal accepted")
	}
}

func TestLegacyWebSessionAdoptionRequiresBothOldDeadlines(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "idle_expired"}[expired], func(t *testing.T) {
			r, _, clock := slidingFixture(t)
			m := webauth.NewManager(webauth.Config{Store: r, Now: func() time.Time { return *clock }, IdleTimeout: 30 * time.Minute, AbsoluteTimeout: 24 * time.Hour})
			s, err := m.Login("owner", "sliding-test-password")
			if err != nil {
				t.Fatal(err)
			}
			*clock = clock.Add(29 * time.Minute)
			if expired {
				*clock = clock.Add(time.Minute)
			}
			changed, err := m.Renew(context.Background(), s, s.CSRFToken)
			if expired {
				if err == nil {
					t.Fatal("expired legacy session revived")
				}
				return
			}
			if err != nil || !changed || !s.IdleExpiresAt.Equal(clock.Add(webauth.SessionLifetime)) {
				t.Fatal("valid legacy session not adopted", err)
			}
		})
	}
}
