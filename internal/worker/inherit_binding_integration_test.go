package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/domain"
	"openagentx/internal/runtime/codex"
	runtimenetwork "openagentx/internal/runtime/network"
)

func TestInheritNetworkRejectsReplacedCodexBeforeTestAndApply(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OPENAGENTX_CODEX_SHARED_DAEMON", "0")
	t.Setenv("CODEX_HOME", root)
	binary := filepath.Join(root, "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	identity, err := runtimenetwork.InspectRuntimeIdentity(ctx, codex.AdapterID, "1", binary, "")
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := codex.NewAdapter(codex.Config{Binary: binary, WorkingDir: root, StateDir: filepath.Join(root, "state"),
		Models: []string{"model"}, RuntimeIdentity: identity, Network: domain.NetworkPolicy{Mode: domain.NetworkDirect}})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	pool, err := NewBackendPool([]RuntimeBackend{{ID: "codex", Adapter: adapter}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []domain.NetworkWorkKind{domain.NetworkWorkTest, domain.NetworkWorkApply} {
		work := domain.NetworkWork{ID: "identity-test", Kind: kind, BackendID: "codex", Mode: domain.NetworkInherit,
			PolicyVersion: 1, BindingRevision: 1, ManifestDigest: strings.Repeat("a", 64), RuntimeIdentity: identity}
		ack := pool.ProcessNetworkWork(ctx, &api.NetworkWorkEnvelope{Work: work})
		if ack.State != "failed" || ack.Policy != nil || ack.DiagnosticCode != domain.NetworkDiagnosticIdentity {
			t.Fatalf("%s reported %s/%s", kind, ack.State, ack.DiagnosticCode)
		}
		if kind == domain.NetworkWorkTest {
			if err := domain.ValidateNetworkProbeResults(ack.State, ack.ProbeResults); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := adapter.InheritNetworkEnvironment(); err == nil {
			t.Fatal("rejected policy changed the active adapter")
		}
	}
}

func TestInheritBindingRealCodexRechecksOriginalMode(t *testing.T) {
	if os.Getenv("OAX_INHERIT_REAL_CODEX") != "1" {
		t.Skip("set OAX_INHERIT_REAL_CODEX=1 for real app-server health without model turns")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err = os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAGENTX_CODEX_SHARED_DAEMON", "0")
	t.Setenv("CODEX_HOME", home)
	runtimeDir, err := os.MkdirTemp("", "oax-net-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runtimeDir) })
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer endpoint.Close()
	identity, err := runtimenetwork.InspectRuntimeIdentity(context.Background(), codex.AdapterID, "1", binary, "")
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := codex.NewAdapter(codex.Config{Binary: binary, WorkingDir: root, StateDir: filepath.Join(root, "state"), Models: []string{"gpt-6-astra"}, Environment: []string{"CODEX_HOME=" + home, "OPENAI_BASE_URL=" + endpoint.URL}, RuntimeIdentity: identity, Network: domain.NetworkPolicy{Mode: domain.NetworkDirect}})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	pool, err := NewBackendPool([]RuntimeBackend{{ID: "codex", Adapter: adapter, Network: domain.NetworkPolicy{Mode: domain.NetworkDirect}}})
	if err != nil {
		t.Fatal(err)
	}
	materializer, err := runtimenetwork.NewMaterializer(filepath.Join(root, "network"))
	if err != nil {
		t.Fatal(err)
	}
	pool.SetNetworkMaterializer(materializer)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	work := domain.NetworkWork{ID: "real-apply", Kind: domain.NetworkWorkApply, BackendID: "codex", Mode: domain.NetworkInherit, PolicyVersion: 1, BindingRevision: 1, ManifestDigest: strings.Repeat("a", 64), RuntimeIdentity: identity}
	ack := pool.ProcessNetworkWork(ctx, &api.NetworkWorkEnvelope{Work: work})
	if ack.State != "succeeded" || ack.Policy == nil || ack.Policy.InheritEvidence == "" {
		t.Fatalf("explicit inherit apply did not health-check actual target: state=%s diagnostic=%s", ack.State, ack.DiagnosticCode)
	}
	binding := domain.NetworkBinding{AgentID: "agent", BackendID: "codex", Mode: domain.NetworkInherit, PolicyVersion: 1, Version: 1, DesiredStatus: "applied", ManifestDigest: work.ManifestDigest, RuntimeIdentity: identity, InheritPolicy: ack.Policy}
	original := *ack.Policy
	redacted := original
	redacted.InheritEvidence = ""
	binding.RecoveryStage, binding.InheritPolicy = domain.InheritApply, &redacted
	proof, diagnostic := pool.recheckNetwork(ctx, binding)
	if diagnostic != "" || proof == nil || proof.InheritEvidence == "" || proof.InheritEvidence == original.InheritEvidence {
		t.Fatalf("fresh inherit check failed: %s", diagnostic)
	}
	_, observed, err := pool.Observe(ctx)
	if err != nil || observed["codex"] != "healthy" || pool.HasAvailableBackend() {
		t.Fatalf("raw health and admission mixed: %v, %v", observed, err)
	}
	pool.confirmNetwork("codex")
	if !pool.HasAvailableBackend() {
		t.Fatal("confirmation did not open gate")
	}

	binding.Mode, redacted.Mode = domain.NetworkDirect, domain.NetworkDirect
	direct, diagnostic := pool.recheckNetwork(ctx, binding)
	if diagnostic != "" || direct == nil || direct.Mode != domain.NetworkDirect || direct.InheritEvidence != "" {
		t.Fatalf("direct recheck failed: %s", diagnostic)
	}
	if _, err := adapter.InheritNetworkEnvironment(); err == nil {
		t.Fatal("direct policy did not reach the running adapter")
	}
	endpoint.Close()
	if policy, reason := pool.recheckNetwork(ctx, binding); policy != nil || reason != domain.NetworkRecheckEndpointDiagnostic || pool.HasAvailableBackend() {
		t.Fatalf("failed endpoint admitted: %s", reason)
	}
}
