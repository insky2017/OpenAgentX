package admincli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	webauth "openagentx/internal/auth/web"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
)

const testUserOwnerPassword = "owner password for tests"

func initializedUserDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "users.db")
	var out, stderr bytes.Buffer
	if code := ExecuteInit([]string{"--db", path}, Dependencies{Out: &out, Err: &stderr, ReadPassword: func(string) (string, error) {
		return testUserOwnerPassword, nil
	}}); code != 0 {
		t.Fatalf("init code=%d error=%s", code, stderr.String())
	}
	return path
}

func userTestDependencies(t *testing.T, passwords []string, out, stderr *bytes.Buffer) Dependencies {
	t.Helper()
	return Dependencies{Out: out, Err: stderr, ReadPassword: func(string) (string, error) {
		if len(passwords) == 0 {
			return "", io.EOF
		}
		value := passwords[0]
		passwords = passwords[1:]
		return value, nil
	}}
}

func TestUserCLICreateAndDisableWithOwnerPassword(t *testing.T) {
	for _, role := range []string{"viewer", "caller"} {
		t.Run(role, func(t *testing.T) {
			path := initializedUserDatabase(t)
			var out, stderr bytes.Buffer
			password := "ViewerPass12"
			deps := userTestDependencies(t, []string{testUserOwnerPassword, password, password}, &out, &stderr)
			if code := ExecuteUser([]string{"create", "--username", "reader", "--display-name", "只读访客", "--role", role, "--db", path}, deps); code != 0 {
				t.Fatalf("create code=%d stderr=%s", code, stderr.String())
			}
			r, err := sqlite.OpenUserAdministration(context.Background(), path, sqlite.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			user, err := r.GetWebUserByUsername(context.Background(), "reader")
			if err != nil || len(user.Roles) != 1 || user.Roles[0] != domain.WebRole(role) || !webauth.VerifyPassword(user.PasswordDigest, password) {
				t.Fatalf("created viewer does not match contract: %v", err)
			}
			events, err := r.ListJournal(context.Background(), 0, 100)
			if err != nil || len(events) != 6 {
				t.Fatalf("create audit count=%d err=%v", len(events), err)
			}
			for _, command := range []string{"create", "disable"} {
				args := []string{command, "--username", "reader", "--db", path}
				if command == "create" {
					args = append(args, "--role", role)
				}
				out.Reset()
				deps = userTestDependencies(t, []string{"wrong owner password"}, &out, &stderr)
				if code := ExecuteUser(args, deps); code == 0 || out.Len() != 0 {
					t.Fatalf("%s accepted wrong owner password or printed success", command)
				}
			}
			for i := 0; i < 2; i++ {
				deps = userTestDependencies(t, []string{testUserOwnerPassword}, &out, &stderr)
				if code := ExecuteUser([]string{"disable", "--username", "reader", "--db", path}, deps); code != 0 {
					t.Fatalf("disable code=%d stderr=%s", code, stderr.String())
				}
			}
			events, err = r.ListJournal(context.Background(), 0, 100)
			if err != nil || len(events) != 7 {
				t.Fatalf("idempotent disable audit count=%d err=%v", len(events), err)
			}
			user, err = r.GetWebUserByUsername(context.Background(), "reader")
			if err != nil || user.Status != domain.IdentityDisabled {
				t.Fatalf("viewer not disabled: %v", err)
			}
			for _, secret := range []string{testUserOwnerPassword, password, user.PasswordDigest, "wrong owner password"} {
				if strings.Contains(out.String()+stderr.String(), secret) {
					t.Fatal("password material leaked to CLI output")
				}
			}
		})
	}
}

func TestUserCLIRejectsRolesPlaintextArgumentsAndInvalidPasswords(t *testing.T) {
	path := initializedUserDatabase(t)
	tests := []struct {
		name      string
		args      []string
		passwords []string
	}{
		{"owner role", []string{"create", "--username", "reader", "--role", "owner"}, nil},
		{"operator role", []string{"create", "--username", "reader", "--role", "operator"}, nil},
		{"missing role", []string{"create", "--username", "reader"}, nil},
		{"password argument", []string{"create", "--username", "reader", "--role", "viewer", "--password=must-not-be-echoed"}, nil},
		{"password file", []string{"create", "--username", "reader", "--role", "viewer", "--password-file=/tmp/must-not-be-echoed"}, nil},
		{"password positional", []string{"create", "--username", "reader", "--role", "viewer", "must-not-be-echoed"}, nil},
		{"mismatch", []string{"create", "--username", "reader", "--role", "viewer"}, []string{testUserOwnerPassword, "long viewer password", "different password"}},
		{"short", []string{"create", "--username", "reader", "--role", "viewer"}, []string{testUserOwnerPassword, "12345678901", "12345678901"}},
		{"short unicode", []string{"create", "--username", "reader", "--role", "viewer"}, []string{testUserOwnerPassword, "六个汉字密码", "六个汉字密码"}},
		{"blank", []string{"create", "--username", "reader", "--role", "viewer"}, []string{testUserOwnerPassword, "            ", "            "}},
		{"closed terminal", []string{"create", "--username", "reader", "--role", "viewer"}, nil},
		{"unknown owner", []string{"create", "--username", "reader", "--role", "viewer", "--owner-username", "missing"}, nil},
		{"disable owner", []string{"disable", "--username", "owner"}, []string{testUserOwnerPassword}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			deps := userTestDependencies(t, tc.passwords, &out, &stderr)
			args := append([]string(nil), tc.args...)
			args = append(args, "--db", path)
			if code := ExecuteUser(args, deps); code == 0 || out.Len() != 0 {
				t.Fatalf("invalid operation accepted: code=%d", code)
			}
			if strings.Contains(stderr.String(), "must-not-be-echoed") {
				t.Fatal("rejected password argument echoed")
			}
		})
	}
	r, err := sqlite.OpenUserAdministration(context.Background(), path, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err = r.GetWebUserByUsername(context.Background(), "reader"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("denied creation left an account: %v", err)
	}
	events, err := r.ListJournal(context.Background(), 0, 100)
	if err != nil || len(events) != 4 {
		t.Fatalf("denied mutations changed audit count=%d err=%v", len(events), err)
	}
	if _, err = r.InitialLocalOwner(context.Background()); err != nil {
		t.Fatal("initial local owner was affected")
	}
}

// Local listing is a security boundary: safe projection and no implicit initialization.
func TestUserListSafeProjectionAndReadOnly(t *testing.T) {
	path := initializedUserDatabase(t)
	var out, stderr bytes.Buffer
	if code := ExecuteUser([]string{"create", "--username", "reader", "--display-name", "只读访客", "--role", "viewer", "--db", path}, userTestDependencies(t, []string{testUserOwnerPassword, "ViewerPass12", "ViewerPass12"}, &out, &stderr)); code != 0 {
		t.Fatal(stderr.String())
	}
	if code := ExecuteUser([]string{"disable", "--username", "reader", "--db", path}, userTestDependencies(t, []string{testUserOwnerPassword}, &out, &stderr)); code != 0 {
		t.Fatal(stderr.String())
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, jsonFlag := range []bool{false, true} {
		out.Reset()
		stderr.Reset()
		args := []string{"list", "--db", path}
		if jsonFlag {
			args = append(args, "--json")
		}
		code := ExecuteUser(args, Dependencies{Out: &out, Err: &stderr, ReadPassword: func(string) (string, error) { t.Fatal("list must not read passwords"); return "", nil }})
		if code != 0 {
			t.Fatalf("list exit=%d stderr=%s", code, stderr.String())
		}
		for _, secret := range []string{"password", "argon2id", testUserOwnerPassword, "ViewerPass12"} {
			if strings.Contains(out.String()+stderr.String(), secret) {
				t.Fatal("listing leaked credential material")
			}
		}
		if jsonFlag {
			var rows []map[string]json.RawMessage
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 2 {
				t.Fatalf("invalid safe account list: %v", err)
			}
			for _, row := range rows {
				if len(row) != 6 {
					t.Fatal("unexpected output fields")
				}
				for _, field := range []string{"username", "display_name", "roles", "status", "created_at", "updated_at"} {
					if _, ok := row[field]; !ok {
						t.Fatalf("missing field %s", field)
					}
				}
			}
			if string(rows[1]["status"]) != `"disabled"` || string(rows[1]["display_name"]) != `"只读访客"` {
				t.Fatal("disabled account metadata missing")
			}
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("list changed database")
	}
	missing := filepath.Join(t.TempDir(), "absent", "missing.db")
	if code := ExecuteUser([]string{"list", "--db", missing}, Dependencies{Out: &out, Err: &stderr}); code == 0 {
		t.Fatal("missing database accepted")
	}
	if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
		t.Fatal("listing created database directory")
	}
}
