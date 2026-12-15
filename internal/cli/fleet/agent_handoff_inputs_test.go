package fleet

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestHandoffStateScope(t *testing.T) {
	target := uuid.MustParse("b0d8bcb1-6838-4748-adb1-b59113caf386")
	closed := `{"state":"closed","thread_id":"6aeb5a86-df9b-4530-9cf3-cdde765b7c66"`
	for _, c := range []struct {
		name, dir, data string
		want            error
	}{
		{"unrelated closed snapshot", "other", closed + "}", nil},
		{"target must have identity", "research", fmt.Sprintf(`{"state":"closed","thread_id":%q}`, target), errHandoffState},
		{"target changed thread", "research", closed + `,"agent_id":"research"}`, errHandoffState},
		{"different owner", "other", closed + `,"agent_id":"another"}`, errHandoffState},
		{"missing identity while idle", "other", `{"state":"idle","thread_id":"6aeb5a86-df9b-4530-9cf3-cdde765b7c66"}`, errHandoffState},
		{"missing thread", "other", `{"state":"closed"}`, errHandoffState},
		{"invalid thread", "other", `{"state":"closed","thread_id":"unknown"}`, errHandoffState},
		{"pending start", "other", closed + `,"initial_start_pending":true}`, errHandoffState},
		{"current thread", "other", fmt.Sprintf(`{"state":"closed","thread_id":%q}`, strings.ToUpper(target.String())), errThreadConflict},
		{"joined thread", "other", closed + fmt.Sprintf(`,"joined_thread_id":%q}`, target), errThreadConflict},
		{"starting thread", "other", closed + fmt.Sprintf(`,"agent_id":"other","initial_thread_id":%q}`, target), errThreadConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "codex", c.dir)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(c.data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := checkHandoffStates(root, "research", target); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestHandoffPeerRequiresPrivateRegularFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "codex", "other")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"state":"closed","thread_id":"6aeb5a86-df9b-4530-9cf3-cdde765b7c66"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	target := uuid.New()
	if err := checkHandoffStates(root, "research", target); !errors.Is(err, errHandoffState) {
		t.Fatalf("public state accepted: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".real", path); err != nil {
		t.Fatal(err)
	}
	if err := checkHandoffStates(root, "research", target); !errors.Is(err, errHandoffState) {
		t.Fatalf("linked state accepted: %v", err)
	}
}
