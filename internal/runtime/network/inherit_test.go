package network

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"openagentx/internal/domain"
)

func TestInheritEvidenceUsesLiveTransportAndRejectsChangedOrFailedEnvironment(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "HEAD" || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" {
			t.Error("probe sent unexpected request")
		}
		w.WriteHeader(401)
	}))
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	if err := os.Mkdir(codexHome, 0700); err != nil {
		t.Fatal(err)
	}
	authPath, configPath := filepath.Join(codexHome, "auth.json"), filepath.Join(codexHome, "config.toml")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(authPath, `{"auth_mode":"chatgpt","tokens":{"account_id":"stable-account","access_token":"old-token","refresh_token":"old-refresh"},"last_refresh":"old"}`)
	write(configPath, "model = \"old-model\"\n[tui]\ntheme = \"old\"\n")
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "OPENAI_BASE_URL=" + server.URL, "OPENAI_API_KEY=never-send-this"}
	m, err := NewMaterializer(filepath.Join(t.TempDir(), "materialized"))
	if err != nil {
		t.Fatal(err)
	}
	policy := domain.NetworkPolicy{Mode: domain.NetworkInherit}
	health := func(context.Context) error { return nil }
	first, err := m.InheritEvidence(context.Background(), env, policy, health)
	if err != nil || len(first) != 64 {
		t.Fatalf("live probe failed: %v", err)
	}
	second, err := m.InheritEvidence(context.Background(), env, policy, health)
	if err != nil || first != second {
		t.Fatal("stable environment evidence changed")
	}
	write(authPath, `{"auth_mode":"chatgpt","tokens":{"account_id":"stable-account","access_token":"new-token","refresh_token":"new-refresh"},"last_refresh":"new"}`)
	write(configPath, "model = \"new-model\"\n[tui]\ntheme = \"new\"\n")
	refreshed, err := m.InheritEvidence(context.Background(), env, policy, health)
	if err != nil || refreshed != first {
		t.Fatal("routine OAuth refresh or UI-only edit invalidated network evidence")
	}
	write(configPath, "[model_providers.custom]\nbase_url = \"https://changed.invalid\"\n")
	providerChanged, err := m.InheritEvidence(context.Background(), env, policy, health)
	if err != nil || providerChanged == first {
		t.Fatal("provider network configuration change was ignored")
	}
	write(configPath, "[tui]\ntheme = \"new\"\n")
	changed, err := m.InheritEvidence(context.Background(), append(env, "NO_PROXY=example.invalid"), policy, health)
	if err != nil || changed == first {
		t.Fatal("changed environment retained evidence")
	}
	if _, err = m.InheritEvidence(context.Background(), env, policy, func(context.Context) error { return errors.New("health failure") }); err == nil {
		t.Fatal("failed Runtime produced evidence")
	}
	other, err := NewMaterializer(filepath.Join(t.TempDir(), "other-key"))
	if err != nil {
		t.Fatal(err)
	}
	different, err := other.InheritEvidence(context.Background(), env, policy, health)
	if err != nil || different == first {
		t.Fatal("another Worker key reused evidence")
	}
	server.Close()
	if _, err = m.InheritEvidence(context.Background(), env, policy, health); err == nil {
		t.Fatal("failed endpoint produced evidence")
	}
}
