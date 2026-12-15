package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

var ErrHandoffWorkspace = errors.New("original Codex workspace does not match the prepared workspace")

// HandoffObservation describes a snapshot only. Neither idle nor a successful
// read authorizes the caller to resume the thread.
type HandoffObservation struct {
	Host      string `json:"host"`
	Thread    string `json:"thread_status"`
	Writer    string `json:"writer"`
	PeerPID   int    `json:"-"`
	WriterPID int    `json:"-"`
	LockInode uint64 `json:"-"`
}

// InspectHandoff never starts a provider, resumes, subscribes or unloads a
// thread. In particular, an idle managed daemon may still hold the only writer.
func InspectHandoff(ctx context.Context, home, thread, workspace string) (HandoffObservation, error) {
	obs := HandoffObservation{Host: "unknown", Thread: "unknown", Writer: "unknown"}
	id, err := uuid.Parse(thread)
	endpoint, e := DaemonEndpoint()
	if err != nil || id == uuid.Nil || id.String() != thread || e != nil || endpoint != "unix://"+filepath.Join(home, "app-server-control", "app-server-control.sock") || !filepath.IsAbs(home) || !filepath.IsAbs(workspace) {
		return obs, errors.New("Codex home or thread identity mismatch")
	}
	pid, inode, err := writerOwner(home, thread)
	if err != nil {
		return obs, err
	}
	obs.WriterPID, obs.LockInode = pid, inode
	obs.Writer = "released"
	if pid != 0 {
		obs.Writer = "occupied"
	}
	path := strings.TrimPrefix(endpoint, "unix://")
	if _, err = os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		obs.Host = "no_daemon"
		// The old standalone CLI may have exited. Verify the exact persisted
		// session header without interpreting any conversation text.
		if pid == 0 && persistedHandoff(home, thread, workspace) {
			obs.Thread = "notLoaded"
		}
		return obs, nil
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c, err := DialRPC(probe, endpoint)
	if err != nil {
		return obs, errors.New("cannot verify managed daemon")
	}
	defer c.Close()
	if c.daemonPID <= 0 || c.Initialize(probe, "openagentx_handoff") != nil {
		return obs, errors.New("cannot initialize managed daemon observation")
	}
	obs.Host = "managed_daemon"
	obs.PeerPID = c.daemonPID
	if pid == c.daemonPID {
		obs.Writer = "same_daemon"
	}
	loaded, err := threadLoaded(probe, c, thread)
	if err != nil {
		return obs, err
	}
	var read struct {
		Thread struct {
			ID        string  `json:"id"`
			CWD       string  `json:"cwd"`
			Ephemeral *bool   `json:"ephemeral"`
			Parent    *string `json:"parentThreadId"`
			Attached  *string `json:"attachedToThreadId"`
			Status    struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if c.Call(probe, "thread/read", map[string]any{"threadId": thread, "includeTurns": false}, &read) != nil ||
		read.Thread.ID != thread || read.Thread.CWD == "" || read.Thread.Ephemeral == nil || *read.Thread.Ephemeral || read.Thread.Parent != nil || read.Thread.Attached != nil {
		return obs, errors.New("thread identity or workspace not verified")
	}
	if read.Thread.CWD != workspace {
		return obs, ErrHandoffWorkspace
	}
	status := read.Thread.Status.Type
	if (loaded && (status == "idle" || status == "active")) || (!loaded && status == "notLoaded") {
		obs.Thread = status
	}
	if now, ino, e := writerOwner(home, thread); e != nil || now != pid || ino != inode {
		obs.Writer = "unknown"
		return obs, errors.New("writer changed while checking handoff")
	}
	return obs, nil
}

func threadLoaded(ctx context.Context, c *RPCClient, thread string) (bool, error) {
	params := map[string]any{"limit": 100}
	for i := 0; i < 100; i++ {
		var page struct {
			Data []string        `json:"data"`
			Next json.RawMessage `json:"nextCursor"`
		}
		if c.Call(ctx, "thread/loaded/list", params, &page) != nil || page.Data == nil || page.Next == nil {
			return false, errors.New("cannot verify loaded thread list")
		}
		if slices.Contains(page.Data, thread) {
			return true, nil
		}
		if string(page.Next) == "null" {
			return false, nil
		}
		var cursor string
		if json.Unmarshal(page.Next, &cursor) != nil || cursor == "" || params["cursor"] == cursor {
			break
		}
		params["cursor"] = cursor
	}
	return false, errors.New("incomplete loaded thread list")
}

// Never create, take or unlink a provider lock. Require exactly one kernel
// writer on the same inode, not a PID file or a process-name guess.
func writerOwner(home, thread string) (int, uint64, error) {
	path := filepath.Join(home, "thread-writer-locks", thread+".lock")
	fail := errors.New("native writer evidence unavailable")
	// Codex 0.177.4 removes a thread's lock on clean standalone CLI exit.
	// In that case require the provider's coordination inode, no operation in
	// progress on it and a stable absence of the exact lock. A missing store,
	// unverified rollout or failed daemon read is never a release proof.
	if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
		pid, _, e := inspectWriterInode(filepath.Join(filepath.Dir(path), ".coordination.lock"))
		_, after := os.Lstat(path)
		if e != nil || pid != 0 || !errors.Is(after, os.ErrNotExist) {
			return 0, 0, fail
		}
		return 0, 0, nil
	}
	return inspectWriterInode(path)
}

func inspectWriterInode(path string) (int, uint64, error) {
	fail := errors.New("native writer evidence unavailable")
	if real, e := filepath.EvalSymlinks(path); e != nil || real != path {
		return 0, 0, fail
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0, 0, fail
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		return 0, 0, fail
	}
	data, err := os.ReadFile("/proc/locks")
	if err != nil || len(data) == 0 {
		return 0, 0, fail
	}
	want := fmt.Sprintf("%02x:%02x:%d", unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)), st.Ino)
	pid := 0
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if !slices.Contains(fields, want) {
			continue
		}
		if pid != 0 || len(fields) != 8 || fields[1] != "FLOCK" || fields[3] != "WRITE" || fields[5] != want || fields[6] != "0" || fields[7] != "EOF" {
			return 0, 0, fail
		}
		pid, err = strconv.Atoi(fields[4])
		if err != nil || pid <= 0 {
			return 0, 0, fail
		}
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(current, info) {
		return 0, 0, fail
	}
	return pid, st.Ino, nil
}

func persistedHandoff(home, thread, workspace string) bool {
	paths, err := filepath.Glob(filepath.Join(home, "sessions", "????", "??", "??", "rollout-*-"+thread+".jsonl"))
	if err != nil || len(paths) != 1 {
		return false
	}
	path := paths[0]
	if real, e := filepath.EvalSymlinks(path); e != nil || real != path {
		return false
	}
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return false
	}
	line, err := bufio.NewReaderSize(file, 1<<20).ReadSlice('\n')
	var header struct {
		Type    string
		Payload struct{ ID, CWD string }
	}
	return err == nil && json.Unmarshal(line, &header) == nil && header.Type == "session_meta" && header.Payload.ID == thread && header.Payload.CWD == workspace
}

// VerifyHandoffWriter runs after the Worker actually joined. Check the live
// provider and writer again; an idle state.json alone never proves ownership.
func VerifyHandoffWriter(ctx context.Context, stateDir string, s SessionState, previous HandoffObservation) error {
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := VerifyManagedSocket(probe, stateDir, s.Endpoint, s.PID); err != nil {
		return err
	}
	endpoint, err := DaemonEndpoint()
	if err != nil {
		return err
	}
	home := filepath.Dir(filepath.Dir(strings.TrimPrefix(endpoint, "unix://")))
	c, err := DialRPC(probe, s.Endpoint)
	if err != nil {
		return err
	}
	defer c.Close()
	if c.Initialize(probe, "openagentx_handoff_verify") != nil {
		return errors.New("cannot verify active provider")
	}
	status, err := joinedStatus(probe, c, s.ThreadID)
	if err != nil || status != "idle" {
		return errors.New("provider did not confirm idle thread")
	}
	pid, ino, e := writerOwner(home, s.ThreadID)
	if e != nil || pid != s.PID || previous.WriterPID != 0 && (previous.WriterPID != pid || previous.LockInode != ino) {
		return errors.New("writer changed during handoff")
	}
	return nil
}
