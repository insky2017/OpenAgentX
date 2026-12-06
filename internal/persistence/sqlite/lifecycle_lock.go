package sqlite

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// A separate inode avoids closing a descriptor for the database itself, which
// would release SQLite's POSIX locks held by other connections in this process.
func lockDatabaseLifecycle(path string, exclusive bool) (*os.File, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		path = resolved
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	fd, err := syscall.Open(path+".lifecycle.lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("open database lifecycle lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path+".lifecycle.lock")
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("invalid database lifecycle lock")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0022 != 0 {
		file.Close()
		return nil, fmt.Errorf("database lifecycle lock must belong to the effective user and not be writable by others")
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if err := syscall.Flock(fd, mode|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("数据库正在使用或已有维护，拒绝维护/打开: %w", err)
	}
	return file, nil
}
