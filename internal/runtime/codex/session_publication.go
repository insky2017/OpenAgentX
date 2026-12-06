package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
	"openagentx/internal/domain"
)

// GuardNativePublication shares the terminal.lock inode with the existing
// single-view flock. The inherited OFD read lock prevents session publication
// until the official foreground client has closed its view.
func GuardNativePublication(f *os.File, directView bool) error {
	kind := int16(unix.F_WRLCK)
	if directView {
		kind = unix.F_RDLCK
	}
	return unix.FcntlFlock(f.Fd(), unix.F_OFD_SETLK, &unix.Flock_t{Type: kind, Whence: 0, Start: 0, Len: 1})
}

func CheckHandoffView(stateDir string) error {
	f, err := os.OpenFile(filepath.Join(stateDir, "terminal.lock"), os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("无效的原生终端锁")
	}
	if err = GuardNativePublication(f, false); errors.Is(err, unix.EACCES) || errors.Is(err, unix.EAGAIN) {
		return errors.New("请先退出原生直连终端，随后重新提交会话交接")
	}
	return err
}

// ApplyPublishedSession consumes a daemon snapshot taken after its settlement
// transaction, or during fresh Worker registration. A candidate Run alone can
// never switch the native frontend to a different thread.
func (a *Adapter) ApplyPublishedSession(ctx context.Context, s domain.AgentSession) error {
	if s.Version < 1 || s.ThreadID == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.Version < a.publishedVersion || s.Version == a.publishedVersion && a.joinedID != s.ThreadID {
		return domain.ErrStaleVersion
	}
	a.publishedVersion = s.Version
	a.state.InitialThreadID = ""
	a.state.InitialStartPending = false
	if a.joinedID == s.ThreadID {
		return nil
	}
	a.joinedID = s.ThreadID
	if w := &a.observation; w.stop != nil {
		w.stop()
		w.stop = nil
		w.client = nil
		w.status = ""
		w.foreground = ""
	}
	if a.unresolved || a.closed || a.client == nil {
		return a.writeStateLocked()
	}
	if err := a.observeJoinedLocked(ctx, nil); err != nil {
		return err
	}
	return a.writeStateLocked()
}
