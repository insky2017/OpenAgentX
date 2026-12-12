package codex

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// ManagedSocketPath is stable across app-server restarts. A state directory
// identifies one backend, even when two installations use the same Agent ID.
func ManagedSocketPath(stateDir string) (string, error) {
	if !filepath.IsAbs(stateDir) {
		return "", errors.New("Codex state directory must be absolute")
	}
	key := sha256.Sum256([]byte(filepath.Clean(stateDir)))
	name := fmt.Sprintf("%x.sock", key[:16])
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base != "" && !filepath.IsAbs(base) {
		return "", errors.New("XDG_RUNTIME_DIR must be absolute")
	}
	if base == "" {
		base = filepath.Join("/run/user", strconv.Itoa(os.Geteuid()))
		if _, err := os.Stat(base); errors.Is(err, os.ErrNotExist) {
			base = ""
		}
	}
	dir := filepath.Join(base, "oax-codex")
	// Leave room for the independent recovery socket suffix too.
	if base == "" || len(filepath.Join(dir, name))+4 >= len(unix.RawSockaddrUnix{}.Path) {
		dir = filepath.Join("/tmp", fmt.Sprintf("oax-codex-%d", os.Geteuid()))
	} else if err := checkSocketDirectory(base); err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

func checkSocketDirectory(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0700 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("Codex socket directory must be private and owned by this user: %s", path)
	}
	return nil
}

type socketLease struct {
	path        string
	lock        *os.File
	node        os.FileInfo
	backing     string
	backingNode os.FileInfo
}

func acquireSocket(stateDir string) (*socketLease, error) {
	path, err := ManagedSocketPath(stateDir)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err = checkSocketDirectory(dir); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path+".lock", unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), path+".lock")
	lease := &socketLease{path: path, lock: lock}
	fi, err := lock.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		lock.Close()
		return nil, errors.New("Codex listener lock ownership or mode mismatch")
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("Codex listener already owned: %w", err)
	}
	n, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return lease, nil
	}
	if err == nil {
		backing, socket, checkErr := socketBacking(path, n)
		if checkErr == nil {
			conn, dialErr := net.DialTimeout("unix", path, 300*time.Millisecond)
			if dialErr == nil {
				conn.Close()
			} else if errors.Is(dialErr, unix.ECONNREFUSED) || (socket == nil && errors.Is(dialErr, os.ErrNotExist)) {
				if sameRemove(path, n) && (backing == path || socket == nil || sameRemove(backing, socket)) {
					return lease, nil
				}
			}
		}
	}
	lock.Close()
	return nil, errors.New("Codex socket is occupied or could not be identified as stale")
}

// Codex 0.173 publishes the requested pathname as a symlink to its
// deterministic private socket. Older releases bind the pathname directly.
func socketBacking(path string, node os.FileInfo) (string, os.FileInfo, error) {
	if node.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", nil, errors.New("Codex listener owner mismatch")
	}
	backing := path
	if node.Mode()&os.ModeSymlink != 0 {
		private := filepath.Join("/tmp", fmt.Sprintf("codex-daemon-%d", os.Geteuid()))
		actual, err := os.Readlink(path)
		if err != nil || actual != filepath.Join(private, fmt.Sprintf("%x", sha256.Sum256([]byte(path)))) {
			return "", nil, errors.New("unexpected Codex listener symlink")
		}
		if err = checkSocketDirectory(private); err != nil {
			return "", nil, err
		}
		backing = actual
		node, err = os.Lstat(backing)
		if errors.Is(err, os.ErrNotExist) {
			return backing, nil, nil
		}
		if err != nil {
			return "", nil, err
		}
	}
	if node.Mode()&os.ModeSocket == 0 || node.Mode().Perm() != 0600 || node.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", nil, errors.New("Codex socket must be owned by this user with mode 0600")
	}
	return backing, node, nil
}

func sameRemove(path string, expected os.FileInfo) bool {
	if expected == nil {
		return false
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return err == nil && os.SameFile(expected, current) && os.Remove(path) == nil
}

func (s *socketLease) release() {
	if s == nil {
		return
	}
	if sameRemove(s.path, s.node) && s.backing != "" && s.backing != s.path {
		sameRemove(s.backing, s.backingNode)
	}
	_ = s.lock.Close()
}

// DaemonEndpoint is the stable socket published by the user's Codex daemon.
// A missing daemon must never cause a Worker to start a second server.
func DaemonEndpoint() (string, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		base, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(base, ".codex")
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("CODEX_HOME must be absolute")
	}
	return "unix://" + filepath.Join(home, "app-server-control", "app-server-control.sock"), nil
}

func isDaemonEndpoint(endpoint string) bool {
	want, err := DaemonEndpoint()
	return err == nil && endpoint == want
}

func verifySocketPath(path string) error {
	if err := checkSocketDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	_, node, err := socketBacking(path, fi)
	if err != nil {
		return err
	}
	if node == nil {
		return errors.New("Codex socket target absent")
	}
	return nil
}

// VerifyManagedSocket checks kernel peer credentials before exposing the
// official server to a foreground client.
func VerifyManagedSocket(ctx context.Context, stateDir, endpoint string, pid int) error {
	if pid <= 0 {
		return errors.New("missing Codex listener PID")
	}
	path := strings.TrimPrefix(endpoint, "unix://")
	shared := isDaemonEndpoint(endpoint)
	if !shared {
		if expected, err := ManagedSocketPath(stateDir); err != nil || endpoint != "unix://"+expected {
			return errors.New("Codex endpoint differs from the registered local listener")
		}
	}
	conn, actual, err := dialVerifiedSocket(ctx, path, shared)
	if err != nil {
		return err
	}
	defer conn.Close()
	if actual != pid {
		return errors.New("Codex socket peer differs from the recorded app-server process")
	}
	return nil
}

// Use the connected peer, not a cached PID file. The daemon can be upgraded
// independently of the Worker and must never enter its child process tracker.
func dialVerifiedSocket(ctx context.Context, path string, shared bool) (net.Conn, int, error) {
	if err := verifySocketPath(path); err != nil {
		return nil, 0, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, 0, err
	}
	pid, err := socketPeerPID(conn)
	if err == nil && shared {
		cmd, readErr := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		args := strings.Split(string(cmd), "\x00")
		if readErr != nil || len(args) < 3 || args[1] != "app-server" || !slices.Contains(args, "--managed-daemon") {
			err = errors.New("expected the Codex managed daemon")
		}
	}
	if err != nil {
		conn.Close()
		return nil, 0, err
	}
	return conn, pid, nil
}

func socketPeerPID(conn net.Conn) (int, error) {
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var sysErr error
	if err = raw.Control(func(fd uintptr) {
		cred, sysErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if sysErr != nil || cred == nil || cred.Uid != uint32(os.Geteuid()) || cred.Pid <= 0 {
		return 0, errors.New("invalid Codex socket peer")
	}
	return int(cred.Pid), nil
}
