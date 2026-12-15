package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	webauth "openagentx/internal/auth/web"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite/migrations"
)

func userAdministrationFixture(t *testing.T) (*Repository, *domain.WebUserRecord) {
	t.Helper()
	r, _ := openTestRepository(t, nil)
	digest, err := webauth.HashPassword("correct password")
	if err != nil {
		t.Fatal(err)
	}
	p := &domain.Principal{ID: "human-owner", Kind: domain.PrincipalHuman, DisplayName: "Owner", Status: domain.IdentityActive}
	u := domain.WebUserRecord{ID: "web-owner", PrincipalID: p.ID, Username: "owner", PasswordDigest: digest,
		Roles: []domain.WebRole{domain.WebRoleOwner}, Status: domain.IdentityActive}
	events := bootstrapEvents("users", p.ID, "default", u.ID)
	// Match the real init audit contract used by InitialLocalOwner, rather than
	// the older generic fixture's empty creation payload.
	events[3].Payload = []byte(`{"username":"owner","roles":["owner"]}`)
	if _, err = r.Initialize(context.Background(), p,
		&domain.Principal{ID: "daemon", Kind: domain.PrincipalSystem, DisplayName: "Daemon", Status: domain.IdentityActive},
		&domain.Organization{ID: "default", Name: "Default", Status: domain.IdentityActive}, &u, events); err != nil {
		t.Fatal(err)
	}
	return r, &u
}

func createTestViewer(t *testing.T, r *Repository, owner *domain.WebUserRecord, name string) *domain.WebUserRecord {
	t.Helper()
	u, err := r.CreateWebUser(context.Background(), owner, name, name, owner.PasswordDigest, domain.WebRoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// Capture real rows, including hashes, timestamps and audit payloads, so failure
// and no-op checks detect partial writes as well as duplicate events.
func userAdministrationState(t *testing.T, r *Repository) map[string][][]any {
	t.Helper()
	state := make(map[string][][]any)
	for _, table := range []string{"principals", "web_users", "web_sessions", "cli_tokens", "event_journal", "installation_metadata"} {
		rows, err := r.db.Query("SELECT * FROM " + table + " ORDER BY 1")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values, targets := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				targets[i] = &values[i]
			}
			if err = rows.Scan(targets...); err != nil {
				t.Fatal(err)
			}
			state[table] = append(state[table], values)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	return state
}

func TestUserAdministrationCreateDisableAndSessionIsolation(t *testing.T) {
	r, owner := userAdministrationFixture(t)
	ctx := context.Background()
	// This manager exists before account creation: the running auth path must
	// discover new users and disabled users without restarting or changing auth.
	manager := webauth.NewManager(webauth.Config{Store: r, Now: r.now})
	viewer := createTestViewer(t, r, owner, "reader")
	other := createTestViewer(t, r, owner, "other")
	if viewer.PrincipalID == owner.PrincipalID || len(viewer.Roles) != 1 || viewer.Roles[0] != domain.WebRoleViewer {
		t.Fatal("viewer identity or role is incorrect")
	}
	if _, err := manager.Login("reader", "correct password"); err != nil {
		t.Fatalf("existing manager cannot log in new viewer: %v", err)
	}
	now := r.now().UTC()
	installation, err := r.InstallationID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []*domain.WebUserRecord{owner, viewer, other} {
		for _, state := range []string{"active", "expired", "revoked"} {
			expires := now.Add(time.Hour)
			var revoked any
			if state == "expired" {
				expires = now.Add(-time.Hour)
			}
			if state == "revoked" {
				revoked = formatTime(now.Add(-time.Minute))
			}
			id := user.Username + "-" + state
			_, err = r.db.Exec(`INSERT INTO web_sessions VALUES(?,?,?,?,?,?,?,?,?)`, id, user.ID, id+"-digest", id+"-csrf",
				formatTime(now.Add(-2*time.Hour)), formatTime(now.Add(-2*time.Hour)), formatTime(expires), formatTime(expires), revoked)
			if err != nil {
				t.Fatal(err)
			}
		}
		_, err = r.db.Exec(`INSERT INTO cli_tokens VALUES(?,?,?,?,?,?,?,?,?,NULL)`, user.Username+"-token", user.Username+"-token-digest",
			user.ID, user.PrincipalID, `["console:read"]`, installation, formatTime(now), formatTime(now), formatTime(now.Add(time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
	}
	before := userAdministrationState(t, r)
	changed, err := r.DisableWebUser(ctx, owner, "reader")
	if err != nil || !changed {
		t.Fatalf("disable changed=%v err=%v", changed, err)
	}
	after := userAdministrationState(t, r)
	if !reflect.DeepEqual(before["cli_tokens"], after["cli_tokens"]) {
		t.Fatal("disable modified CLI tokens")
	}
	for _, previous := range before["web_sessions"] {
		for _, current := range after["web_sessions"] {
			if previous[0] != current[0] {
				continue
			}
			expiry, err := parseTime(previous[6].(string))
			if err != nil {
				t.Fatal(err)
			}
			if previous[1] == viewer.ID && previous[8] == nil && expiry.After(now) {
				expected := append([]any(nil), previous...)
				expected[8] = formatTime(now)
				if !reflect.DeepEqual(expected, current) {
					t.Fatal("target active session not precisely revoked")
				}
			} else if !reflect.DeepEqual(previous, current) {
				t.Fatal("unrelated, expired or already revoked session changed")
			}
		}
	}
	for _, table := range []string{"principals", "web_users"} {
		for _, previous := range before[table] {
			if previous[0] == viewer.ID || previous[0] == viewer.PrincipalID {
				continue
			}
			found := false
			for _, current := range after[table] {
				if reflect.DeepEqual(previous, current) {
					found = true
				}
			}
			if !found {
				t.Fatal("unrelated account or principal changed")
			}
		}
	}
	stored, err := r.GetWebUserByID(ctx, viewer.ID)
	if err != nil || stored.Status != domain.IdentityDisabled {
		t.Fatalf("disabled user state: %v", err)
	}
	var principalStatus string
	if err = r.db.QueryRow(`SELECT status FROM principals WHERE principal_id=?`, viewer.PrincipalID).Scan(&principalStatus); err != nil || principalStatus != "disabled" {
		t.Fatalf("disabled principal state: %v", err)
	}
	if _, err = manager.Login("reader", "correct password"); err == nil {
		t.Fatal("disabled viewer still logs in")
	}
	initial, err := r.InitialLocalOwner(ctx)
	if err != nil || initial.ID != owner.ID {
		t.Fatalf("InitialLocalOwner changed: %v", err)
	}
	if changed, err = r.DisableWebUser(ctx, owner, "reader"); err != nil || changed {
		t.Fatalf("repeat disable changed=%v err=%v", changed, err)
	}
	if !reflect.DeepEqual(after, userAdministrationState(t, r)) {
		t.Fatal("repeat disable rewrote rows or appended an event")
	}
	events, err := r.ListJournal(ctx, 4, 100)
	if err != nil || len(events) != 5 {
		t.Fatalf("administration events count=%d err=%v", len(events), err)
	}
	for i, event := range events {
		if event.ActorPrincipalID != owner.PrincipalID || strings.Contains(string(event.Payload), owner.PasswordDigest) || strings.Contains(string(event.Payload), "correct password") {
			t.Fatal("invalid audit attribution or password disclosure")
		}
		want := []string{"principal.created", "web_user.created", "principal.created", "web_user.created", "web_user.disabled"}[i]
		if event.EventType != want {
			t.Fatalf("event type=%q want=%q", event.EventType, want)
		}
	}
}

func TestUserAdministrationRejectsStaleOwnerAndProtectedTargets(t *testing.T) {
	cases := []struct{ name, sql string }{
		{"owner user disabled", `UPDATE web_users SET status='disabled' WHERE username='owner'`},
		{"owner principal disabled", `UPDATE principals SET status='disabled' WHERE principal_id=(SELECT principal_id FROM web_users WHERE username='owner')`},
		{"owner not human", `UPDATE principals SET kind='system' WHERE principal_id=(SELECT principal_id FROM web_users WHERE username='owner')`},
		{"owner downgraded", `UPDATE web_users SET roles_json='["viewer"]' WHERE username='owner'`},
		{"owner password changed", `UPDATE web_users SET password_changed_at='2026-08-30T12:01:00Z' WHERE username='owner'`},
		{"owner hash changed", `UPDATE web_users SET password_hash='invalid' WHERE username='owner'`},
		{"owner identity replaced", `UPDATE web_users SET username='original-owner' WHERE username='owner'; UPDATE web_users SET username='owner',roles_json='["owner"]' WHERE username='reader'`},
		{"target promoted owner", `UPDATE web_users SET roles_json='["owner"]' WHERE username='reader'`},
		{"target owner and viewer", `UPDATE web_users SET roles_json='["viewer","owner"]' WHERE username='reader'`},
		{"target operator", `UPDATE web_users SET roles_json='["operator"]' WHERE username='reader'`},
		{"target not human", `UPDATE principals SET kind='agent' WHERE principal_id=(SELECT principal_id FROM web_users WHERE username='reader')`},
		{"target inconsistent", `UPDATE principals SET status='disabled' WHERE principal_id=(SELECT principal_id FROM web_users WHERE username='reader')`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, owner := userAdministrationFixture(t)
			createTestViewer(t, r, owner, "reader")
			if _, err := r.db.Exec(tc.sql); err != nil {
				t.Fatal(err)
			}
			before := userAdministrationState(t, r)
			if changed, err := r.DisableWebUser(context.Background(), owner, "reader"); err == nil || changed {
				t.Fatal("unsafe disable accepted")
			}
			if strings.HasPrefix(tc.name, "owner ") {
				if _, err := r.CreateWebUser(context.Background(), owner, "new", "New", owner.PasswordDigest, domain.WebRoleViewer); err == nil {
					t.Fatal("stale owner created a user")
				}
			}
			if !reflect.DeepEqual(before, userAdministrationState(t, r)) {
				t.Fatal("denied action changed persisted state")
			}
		})
	}
	r, owner := userAdministrationFixture(t)
	createTestViewer(t, r, owner, "reader")
	before := userAdministrationState(t, r)
	if _, err := r.CreateWebUser(context.Background(), owner, "reader", "Replacement", owner.PasswordDigest, domain.WebRoleViewer); err == nil {
		t.Fatal("duplicate username accepted")
	}
	for _, username := range []string{"owner", "missing"} {
		if changed, err := r.DisableWebUser(context.Background(), owner, username); err == nil || changed {
			t.Fatalf("disabled protected or missing target %q", username)
		}
	}
	if !reflect.DeepEqual(before, userAdministrationState(t, r)) {
		t.Fatal("duplicate or protected operation wrote data")
	}
}

func TestUserAdministrationDisablesExistingViewerWithoutCreationMarker(t *testing.T) {
	r, owner := userAdministrationFixture(t)
	now := formatTime(r.now())
	if _, err := r.db.Exec(`INSERT INTO principals VALUES('legacy-human','human','Legacy','active',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`INSERT INTO web_users VALUES('legacy-user','legacy-human','legacy',?,'["viewer"]','active',?,?,?)`, owner.PasswordDigest, now, now, now); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.DisableWebUser(context.Background(), owner, "legacy"); err != nil || !changed {
		t.Fatalf("legacy viewer disable changed=%v err=%v", changed, err)
	}
}

func TestUserAdministrationCallerAndRoleRestrictions(t *testing.T) {
	r, owner := userAdministrationFixture(t)
	ctx := context.Background()
	before := userAdministrationState(t, r)
	for _, role := range []domain.WebRole{domain.WebRoleOwner, domain.WebRoleOperator, "", "unknown"} {
		if _, err := r.CreateWebUser(ctx, owner, "denied", "Denied", owner.PasswordDigest, role); err == nil {
			t.Fatalf("accepted privileged or unknown role %q", role)
		}
	}
	if !reflect.DeepEqual(before, userAdministrationState(t, r)) {
		t.Fatal("invalid role wrote account or audit state")
	}
	u, err := r.CreateWebUser(ctx, owner, "caller", "Caller", owner.PasswordDigest, domain.WebRoleCaller)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.GetWebUserByID(ctx, u.ID)
	if err != nil || !reflect.DeepEqual(stored.Roles, []domain.WebRole{domain.WebRoleCaller}) {
		t.Fatalf("caller role not persisted: %v", err)
	}
	if changed, err := r.DisableWebUser(ctx, owner, "caller"); err != nil || !changed {
		t.Fatalf("caller disable changed=%v err=%v", changed, err)
	}
	if changed, err := r.DisableWebUser(ctx, owner, "caller"); err != nil || changed {
		t.Fatalf("caller disable not idempotent: %v", err)
	}
}

func TestUserAdministrationRollsBackAllWrites(t *testing.T) {
	for _, point := range []FaultPoint{FaultAfterStateWrite, FaultBeforeCommit} {
		for _, action := range []string{"create", "disable"} {
			t.Run(string(point)+"/"+action, func(t *testing.T) {
				r, owner := userAdministrationFixture(t)
				viewer := createTestViewer(t, r, owner, "reader")
				manager := webauth.NewManager(webauth.Config{Store: r, Now: r.now})
				if _, err := manager.Login(viewer.Username, "correct password"); err != nil {
					t.Fatal(err)
				}
				before := userAdministrationState(t, r)
				fault := errors.New("user administration rollback")
				failing := newRepository(r.db, Options{Now: r.now, FaultInjector: func(p FaultPoint) error {
					if p == point {
						return fault
					}
					return nil
				}})
				var err error
				if action == "create" {
					_, err = failing.CreateWebUser(context.Background(), owner, "rollback", "Rollback", owner.PasswordDigest, domain.WebRoleViewer)
				} else {
					_, err = failing.DisableWebUser(context.Background(), owner, "reader")
				}
				if !errors.Is(err, fault) {
					t.Fatalf("failure not propagated: %v", err)
				}
				if !reflect.DeepEqual(before, userAdministrationState(t, r)) {
					t.Fatal("partial account, session or audit changes survived rollback")
				}
			})
		}
	}
}

func TestUserAdministrationConcurrentCreateAndDisable(t *testing.T) {
	r, owner := userAdministrationFixture(t)
	results := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := r.CreateWebUser(context.Background(), owner, "racing", "Racing", owner.PasswordDigest, domain.WebRoleViewer)
			results <- err == nil
		}()
	}
	a, b := <-results, <-results
	if a == b {
		t.Fatal("concurrent duplicate create must succeed exactly once")
	}
	for i := 0; i < 2; i++ {
		go func() {
			changed, err := r.DisableWebUser(context.Background(), owner, "racing")
			if err != nil {
				t.Error(err)
			}
			results <- changed
		}()
	}
	a, b = <-results, <-results
	if a == b {
		t.Fatal("concurrent disable must change state exactly once")
	}
	events, err := r.ListJournal(context.Background(), 0, 100)
	if err != nil || len(events) != 7 {
		t.Fatalf("concurrent mutation audit count=%d err=%v", len(events), err)
	}
}

func TestOpenUserAdministrationDoesNotCreateOrMigrate(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "missing.db")
	if r, err := OpenUserAdministration(ctx, missing, Options{}); err == nil {
		r.Close()
		t.Fatal("missing database opened")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing database was created")
	}
	r, path := openTestRepository(t, nil)
	for _, version := range []int{6, 7, migrations.CurrentVersion} {
		if _, err := r.db.Exec(`UPDATE schema_meta SET version=?`, version); err != nil {
			t.Fatal(err)
		}
		opened, err := OpenUserAdministration(ctx, path, Options{})
		if version == migrations.CurrentVersion {
			if err != nil {
				t.Fatal(err)
			}
			opened.Close()
		} else if err == nil {
			opened.Close()
			t.Fatal("old schema silently accepted")
		}
		actual, err := r.SchemaVersion(ctx)
		if err != nil || actual != version {
			t.Fatalf("schema changed: %v", err)
		}
	}
}
