package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedAppServerDisablesRemoteControl(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED", "0")
	a, err := NewAdapter(Config{
		Binary: binary, StateDir: root, WorkingDir: root, Models: []string{"test-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.startServerLocked(); err != nil {
		t.Fatal(err)
	}
	const key = "CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED="
	var values []string
	for _, entry := range a.process.Env {
		if strings.HasPrefix(entry, key) {
			values = append(values, strings.TrimPrefix(entry, key))
		}
	}
	if len(values) != 1 || values[0] != "1" {
		t.Fatal("expected worker app-server to start with remote control disabled")
	}
	for _, arg := range a.process.Args {
		if arg == "--remote-control" {
			t.Fatal("explicit remote control flag overrides the startup environment")
		}
	}
}
