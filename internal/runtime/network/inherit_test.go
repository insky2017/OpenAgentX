package network

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"openagentx/internal/domain"
)

func TestInheritEvidenceRequiresFreshRuntimeAndTransport(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusUnauthorized)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "HEAD" || r.Header.Get("Authorization") != "" || r.RequestURI != "/" {
			t.Error("probe sent unexpected request")
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer server.Close()
	env := []string{"OPENAI_BASE_URL=" + server.URL + "/responses?key=private", "OPENAI_API_KEY=never-send-this"}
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
	if err != nil || len(second) != 64 || first == second {
		t.Fatal("evidence was reused")
	}
	if _, err = m.InheritEvidence(context.Background(), env, policy, func(context.Context) error { return errors.New("health failure") }); err == nil {
		t.Fatal("failed Runtime produced evidence")
	}
	for _, code := range []int32{407, 502, 503} {
		status.Store(code)
		if _, err = m.InheritEvidence(context.Background(), env, policy, health); err == nil {
			t.Fatalf("endpoint failure %d produced evidence", code)
		}
	}
	server.Close()
	if _, err = m.InheritEvidence(context.Background(), env, policy, health); err == nil {
		t.Fatal("failed endpoint produced evidence")
	}
}

func TestEgressHonorsRuntimeProxyAndDirectMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer server.Close()
	badProxy := []string{"http_proxy=http://127.0.0.1:1"}
	if ProbeEgress(context.Background(), badProxy, server.URL) == nil {
		t.Fatal("unreachable inherited proxy bypassed")
	}
	direct, err := Environment(badProxy, domain.NetworkPolicy{Mode: domain.NetworkDirect}, "codex-app-server", "codex")
	if err != nil || ProbeEgress(context.Background(), direct, server.URL) != nil {
		t.Fatal("direct mode kept the proxy")
	}
}
