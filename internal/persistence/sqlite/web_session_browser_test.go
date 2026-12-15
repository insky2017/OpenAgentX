package sqlite

// This opt-in harness serves the real auth, Panel API and built PWA over TLS,
// backed by an isolated SQLite database. Browser/client evidence is collected by
// scripts/validation/web_session_browser.mjs; no production endpoint is used.
import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	apiauth "openagentx/internal/api/auth"
	"openagentx/internal/api/panel"
	webauth "openagentx/internal/auth/web"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite/migrations"
)

func TestWebSessionBrowserHarness(t *testing.T) {
	dir := os.Getenv("OAX_WEB_BROWSER_DIR")
	if dir == "" {
		t.Skip("opt-in isolated HTTPS browser harness")
	}
	if !filepath.IsAbs(dir) {
		t.Fatal("absolute evidence directory required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	r, _, clock := slidingFixture(t)
	*clock = time.Now().UTC()
	// A still-valid finite legacy session exercises first-use adoption. Newly
	// issued default 336h sessions and exact threshold are covered separately.
	manager := webauth.NewManager(webauth.Config{Store: r, Now: func() time.Time { return *clock }, IdleTimeout: 11 * 24 * time.Hour, AbsoluteTimeout: 11 * 24 * time.Hour})
	commands, err := controlplane.NewCommandService(r, nil, func() time.Time { return *clock })
	if err != nil {
		t.Fatal(err)
	}
	observed, err := panel.NewHandler(r, commands, manager)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/auth/", apiauth.NewHandler(manager))
	mux.Handle("/api/", observed)
	root, err := filepath.Abs("../../../web/dist")
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/", http.FileServer(http.Dir(root)))
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	if err = os.WriteFile(filepath.Join(dir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{"url": server.URL, "pid": os.Getpid(), "database_schema": migrations.CurrentVersion, "initial_lifetime_hours": 264, "renewed_lifetime_hours": 336})
	if err = os.WriteFile(filepath.Join(dir, "server.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log("isolated HTTPS harness ready")
	deadline := time.Now().Add(15 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err = os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		}
		if _, err = os.Stat(filepath.Join(dir, "revoke")); err == nil {
			var installation string
			if err = r.db.QueryRow(`SELECT installation_id FROM installation_metadata`).Scan(&installation); err != nil {
				t.Fatal(err)
			}
			input := domain.RevokeWebSessionsInput{InstallationID: installation}
			preview, err := r.RevokeWebSessions(context.Background(), "web-sliding-owner", input)
			if err != nil {
				t.Fatal(err)
			}
			input.Apply = true
			input.ExpectedCount = &preview.EligibleCount
			if _, err = r.RevokeWebSessions(context.Background(), "web-sliding-owner", input); err != nil {
				t.Fatal(err)
			}
			os.Remove(filepath.Join(dir, "revoke"))
			os.WriteFile(filepath.Join(dir, "revoked"), []byte("ok"), 0600)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("browser harness timed out")
}
