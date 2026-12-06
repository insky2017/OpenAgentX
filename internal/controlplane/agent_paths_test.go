package controlplane

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceOwnershipAndMkdirBoundaries(t *testing.T) {
	root := t.TempDir()
	os.Chmod(root, 0775)
	if err := ValidateAgentWorkspace(root, false); err != nil {
		t.Fatalf("owned group-writable business workspace rejected: %v", err)
	}
	target := filepath.Join(root, "new", "workspace")
	if err := CreateAgentWorkspace(target); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAgentWorkspace(filepath.Join("/tmp", "non-owned-parent-must-reject-oax"), true); err == nil {
		t.Fatal("non-owned mkdir parent accepted")
	}
	link := filepath.Join(root, "link")
	os.Symlink(target, link)
	if err := ValidateAgentWorkspace(filepath.Join(link, "child"), true); err == nil {
		t.Fatal("symlink workspace accepted")
	}
	for _, path := range []string{"/etc", "/proc", "/home/sky/.ssh", filepath.Join(root, ".private")} {
		if ValidateAgentWorkspace(path, true) == nil {
			t.Fatalf("private/system path accepted %s", path)
		}
	}
}
