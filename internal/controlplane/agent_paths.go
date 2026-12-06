package controlplane

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"openagentx/internal/domain"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

// ValidateAgentWorkspace rejects system/private trees and symlink traversal.
// Missing leaf components are permitted only for the create --mkdir preflight.
func ValidateAgentWorkspace(path string, allowMissing bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return fmt.Errorf("workspace must be a clean absolute directory")
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch parts[0] {
	case "bin", "boot", "dev", "etc", "lib", "lib64", "proc", "root", "run", "sbin", "sys", "usr", "var":
		return fmt.Errorf("system workspace is forbidden")
	}
	if len(parts) < 2 || (parts[0] == "home" && len(parts) < 3) {
		return fmt.Errorf("workspace must be a dedicated directory")
	}
	for _, p := range parts {
		if strings.HasPrefix(p, ".") {
			return fmt.Errorf("private workspace paths are forbidden")
		}
	}
	current := "/"
	var nearest os.FileInfo
	for _, p := range parts {
		current = filepath.Join(current, p)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) && allowMissing {
			if nearest == nil {
				return fmt.Errorf("missing workspace parent")
			}
			st, ok := nearest.Sys().(*syscall.Stat_t)
			if !ok || int(st.Uid) != os.Geteuid() {
				return fmt.Errorf("nearest existing workspace parent must be owned by current user")
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect workspace: %w", err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("workspace may not traverse symlinks or non-directories")
		}
		nearest = info
		if current == path {
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok || int(st.Uid) != os.Geteuid() {
				return fmt.Errorf("workspace must be owned by the current user")
			}
		}
	}
	return nil
}

// FreezeAgentInput returns the authoritative bounded ROLE for an authenticated
// Runtime initialization. It is never part of a public directory projection.
func FreezeAgentInput(profile *domain.AgentProfileRecord) (*domain.AgentExecutionInput, error) {
	return freezeAGYAgentInput(profile)
}

// ReadAgentRole opens each component without following links. Only owned,
// non-writable Markdown role inputs are accepted, never private credential trees.
func ReadAgentRole(path string) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ToLower(filepath.Ext(path)) != ".md" {
		return nil, fmt.Errorf("role must be an absolute Markdown file")
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch parts[0] {
	case "etc", "proc", "sys", "dev", "root", "run", "var":
		return nil, fmt.Errorf("system role paths are forbidden")
	}
	for i, p := range parts {
		if strings.HasPrefix(p, ".") && p != ".local" && !managedRoleComponent(parts, i) {
			return nil, fmt.Errorf("private role paths are forbidden")
		}
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for i, p := range parts {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		if i < len(parts)-1 {
			flags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		}
		next, e := unix.Openat(fd, p, flags, 0)
		unix.Close(fd)
		if e != nil {
			return nil, e
		}
		fd = next
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Size() > 64<<10 || info.Mode().Perm()&0022 != 0 || !ok || int(stat.Uid) != os.Geteuid() {
		return nil, fmt.Errorf("role must be an owned regular file of at most 64 KiB, not writable by others")
	}
	data, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 64<<10 || !utf8.Valid(data) || strings.TrimSpace(string(data)) == "" {
		return nil, fmt.Errorf("role must contain bounded non-empty UTF-8")
	}
	return data, nil
}

// Only the exact generated role slot may cross the default hidden profile root.
// This does not grant reads of credentials, config, database or arbitrary notes.
func managedRoleComponent(parts []string, i int) bool {
	return parts[i] == ".openagentx" && i == len(parts)-4 && parts[i+1] == "workers" && parts[i+2] == "identities" && strings.HasSuffix(parts[i+3], ".role.md") && domain.ValidateIdentifier("agent_id", strings.TrimSuffix(parts[i+3], ".role.md")) == nil
}

func CreateAgentWorkspace(path string) error {
	if err := ValidateAgentWorkspace(path, true); err != nil {
		return err
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { unix.Close(fd) }()
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, e := unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(e, unix.ENOENT) {
			var stat unix.Stat_t
			if e = unix.Fstat(fd, &stat); e != nil {
				return e
			}
			if int(stat.Uid) != os.Geteuid() {
				return fmt.Errorf("workspace parent ownership changed")
			}
			if e = unix.Mkdirat(fd, part, 0700); e != nil && !errors.Is(e, unix.EEXIST) {
				return e
			}
			next, e = unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		if e != nil {
			return e
		}
		unix.Close(fd)
		fd = next
	}
	return ValidateAgentWorkspace(path, false)
}
