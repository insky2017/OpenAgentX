package localprofile

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// IndependentTerminal prevents an in-flight managed task, Codex session,
// background process or pipeline from supplying a local human confirmation.
// The actual authority is still the OS identity and the installation owner.
func IndependentTerminal(in *os.File) bool {
	if in == nil || !term.IsTerminal(int(in.Fd())) {
		return false
	}
	for _, key := range []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID", "OPENAGENTX_TASK_CONTEXT", "OPENAGENTX_AGENT_ID", "OPENAGENTX_ACTIVE_TASK_ID"} {
		if os.Getenv(key) != "" {
			return false
		}
	}
	groups, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || strings.Contains(string(groups), "/openagentx-worker@") || strings.Contains(string(groups), "/openagentx.service") {
		return false
	}
	pgid, err := unix.IoctlGetInt(int(in.Fd()), unix.TIOCGPGRP)
	return err == nil && pgid == unix.Getpgrp()
}
