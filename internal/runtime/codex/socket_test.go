package codex

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedSocketOwnershipAndReuse(t *testing.T) {
	runtimeDir, err := os.MkdirTemp("", "oax-uds-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(runtimeDir)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	state := filepath.Join(t.TempDir(), "agent")
	first, err := acquireSocket(state)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := acquireSocket(state); err == nil {
		other.release()
		t.Fatal("two owners for one endpoint")
	}
	other, err := acquireSocket(state + "2")
	if err != nil {
		t.Fatal(err)
	}
	defer other.release()
	if other.path == first.path {
		t.Fatal("two backends have one endpoint")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: first.path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	listener.SetUnlinkOnClose(false)
	if err = os.Chmod(first.path, 0600); err != nil {
		t.Fatal(err)
	}
	endpoint := "unix://" + first.path
	if err := VerifyManagedSocket(context.Background(), state, endpoint, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	if err := VerifyManagedSocket(context.Background(), state, endpoint, os.Getpid()+1); err == nil {
		t.Fatal("accepted different kernel peer")
	}
	first.release() // Simulate loss of the Worker lock while a live server survives.
	if _, err := acquireSocket(state); err == nil {
		t.Fatal("reclaimed a live socket")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := acquireSocket(state)
	if err != nil {
		t.Fatal(err)
	}
	if second.path != first.path {
		t.Fatal("changed endpoint on restart")
	}
	second.release()
	if err := os.WriteFile(first.path, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireSocket(state); err == nil {
		t.Fatal("replaced unrelated file")
	}
	if err := os.Remove(first.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(runtimeDir, "elsewhere"), first.path); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireSocket(state); err == nil {
		t.Fatal("accepted arbitrary socket symlink")
	}
}
