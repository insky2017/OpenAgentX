package routing

import (
	"os"
	"path/filepath"
	"testing"
)

// Configuration loads must never contact the endpoint.
func TestPrivateRouterConfig(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	key := filepath.Join(dir, "router.key")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const external = `{"endpoint":"https://models.invalid/v1/chat/completions","model":"example","api_key_file":"router.key"}`
	write(key, "placeholder\n")
	write(config, external)
	if _, err := New(config); err != nil {
		t.Fatalf("private configuration: %v", err)
	}
	for _, path := range []string{config, key} {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := New(config); err == nil {
			t.Fatal("allowed a world-readable file")
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(key, "one\ntwo")
	if _, err := New(config); err == nil {
		t.Fatal("allowed multiple key lines")
	}
	if err := os.Rename(key, key+".old"); err != nil {
		t.Fatal(err)
	}
	write(key+".old", "placeholder")
	if err := os.Symlink(key+".old", key); err != nil {
		t.Fatal(err)
	}
	if _, err := New(config); err == nil {
		t.Fatal("followed an API key link")
	}
	for _, text := range []string{
		`{"endpoint":"http://models.invalid/v1/chat/completions","model":"example","api_key_file":"router.key.old"}`,
		`{"endpoint":"https://models.invalid/v1/chat/completions","model":"example"}`,
		`{"endpoint":"http://user@127.0.0.1/v1/chat/completions","model":"example"}`,
		`{"endpoint":"http://127.0.0.1/v1/chat/completions?invalid","model":"example"}`,
		`{"endpoint":"http://127.0.0.1/v1/chat/completions","model":"example","api_key":"inline"}`,
		`{"endpoint":"http://127.0.0.1/v1/chat/completions","model":"example","model":"dup"}`,
		`{"endpoint":"http://127.0.0.1/v1/chat/completions","model":"example","timeout_seconds":0}`,
	} {
		write(config, text)
		if _, err := New(config); err == nil {
			t.Error("allowed invalid configuration")
		}
	}
	example, err := os.ReadFile("../../agents/router/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	write(config, string(example))
	if _, err := New(config); err != nil {
		t.Fatalf("shipped configuration: %v", err)
	}
}
