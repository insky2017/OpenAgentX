package fleet

import (
	"encoding/json"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Only metadata enters this private journal. Reason is a fixed stage/category,
// never a runtime error that could contain question text, secrets or tool output.
type askAuditRecord struct {
	RequestID             string    `json:"request_id"`
	InstallationID        string    `json:"installation_id"`
	AuthKind              string    `json:"auth_kind"`
	ActorUID              int       `json:"actor_uid"`
	PrincipalID           string    `json:"principal_id"`
	UserID                string    `json:"user_id"`
	Target                string    `json:"target"`
	Source                string    `json:"source"`
	SourceKind            string    `json:"source_kind,omitempty"`
	OrganizationID        string    `json:"organization_id,omitempty"`
	ProfileVersion        int64     `json:"profile_version,omitempty"`
	RoleSHA256            string    `json:"role_sha256,omitempty"`
	WorkerSHA256          string    `json:"worker_sha256,omitempty"`
	NetworkMode           string    `json:"network_mode,omitempty"`
	NetworkPolicyVersion  int64     `json:"network_policy_version,omitempty"`
	NetworkBindingVersion int64     `json:"network_binding_version,omitempty"`
	Backend               string    `json:"backend,omitempty"`
	Model                 string    `json:"model,omitempty"`
	Effort                string    `json:"effort,omitempty"`
	ModelVersion          int64     `json:"model_version,omitempty"`
	State                 string    `json:"state"`
	Reason                string    `json:"reason,omitempty"`
	StartedAt             time.Time `json:"started_at"`
	FinishedAt            time.Time `json:"finished_at,omitempty"`
	DurationMS            int64     `json:"duration_ms,omitempty"`
}
type askAudit struct {
	file     *os.File
	finished bool
}

func newAskAudit(database string, record askAuditRecord) (*askAudit, error) {
	path := database + ".ask-audit"
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), path)
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("ask audit directory must be owned by current user with mode 0700")
	}
	fileFD, err := unix.Openat(fd, record.RequestID+".jsonl", unix.O_WRONLY|unix.O_APPEND|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	a := &askAudit{file: os.NewFile(uintptr(fileFD), record.RequestID)}
	if err = a.Append(record); err == nil {
		err = dir.Sync()
	}
	if err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}
func (a *askAudit) Append(record askAuditRecord) error {
	if a.finished {
		return nil
	}
	if err := json.NewEncoder(a.file).Encode(record); err != nil {
		return err
	}
	return a.file.Sync()
}
func (a *askAudit) Close() error { return a.file.Close() }
