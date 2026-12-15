package fleet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/google/uuid"

	admincli "openagentx/internal/cli/admin"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	fleetmodel "openagentx/internal/fleet"
	"openagentx/internal/runtime/codex"
	"openagentx/internal/worker"
)

var errHandoffInputs = errors.New("交接身份、工作区、原线程或准备文件不一致，请核对原草案及本机配置")
var errThreadConflict = errors.New("原线程已关联其他后台或本机归属不明，请核对已有负责人及会话")

func privateInput(path string) ([]byte, error) {
	return fleetmodel.ReadSecureFile(path, fleetmodel.SecureFileOptions{MaximumBytes: 1 << 20, RequirePrivate: true})
}

func readJoin(o agentOptions) (*joinReceipt, error) {
	data, err := privateInput(joinReceiptPath(o))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var receipt joinReceipt
	if err != nil || json.Unmarshal(data, &receipt) != nil || receipt.Version != 1 || receipt.State != "local_prepared" || receipt.AgentID != o.id || receipt.Ready {
		return nil, errHandoffInputs
	}
	return &receipt, nil
}

type draftInfo struct {
	Version      int
	Workspace    string
	Identity     []uint64
	Profile      map[string]string
	ExplicitAuth bool `json:"explicit_auth"`
	Fields       struct {
		ID                                    string `json:"agent_id"`
		Thread                                string `json:"thread_id"`
		Runtime, History, Name, Summary, Role string
		Capabilities                          []string
	}
}

func readDraft(paths fleetPaths, code string) (*draftInfo, error) {
	if len(code) != 24 || filepath.Base(code) != code {
		return nil, errHandoffInputs
	}
	data, err := privateInput(filepath.Join(paths.workerDir, "onboarding", code+".json"))
	var d draftInfo
	if err != nil || fmt.Sprintf("%.12x", sha256.Sum256(data)) != code || json.Unmarshal(data, &d) != nil || d.Version != 1 ||
		domain.ValidateIdentifier("agent_id", d.Fields.ID) != nil || !maps.Equal(d.Profile, map[string]string{
		"db": paths.database, "socket": paths.socket, "file": paths.manifest, "worker_dir": paths.workerDir, "credentials": paths.credentials,
	}) || d.ExplicitAuth == paths.localPeer {
		return nil, errHandoffInputs
	}
	return &d, nil
}

// The original draft number is a digest. Recheck the profile, workspace inode,
// identity, private copies and captured thread even for already prepared inputs.
func checkIntake(o agentOptions, r joinReceipt, d *domain.AgentDefinition, role, summary []byte, st *syscall.Stat_t) error {
	intake := filepath.Join(o.paths.workerDir, "joins", o.id+".intake")
	raw, err := privateInput(filepath.Join(intake, "source.json"))
	if errors.Is(err, os.ErrNotExist) && !strings.HasPrefix(r.IdentityFile, intake+"/") {
		return nil
	}
	var source struct {
		Draft  string
		Thread struct {
			ID      string `json:"thread_id"`
			History string
		}
	}
	if err != nil || json.Unmarshal(raw, &source) != nil || source.Thread.ID != r.ThreadID || source.Thread.History != "current" {
		return errHandoffInputs
	}
	for name, want := range map[string][]byte{"ROLE.md": role, "HANDOFF.md": summary} {
		data, e := privateInput(filepath.Join(intake, name))
		if e != nil || !bytes.Equal(data, want) {
			return errHandoffInputs
		}
	}
	if source.Draft == "" && !strings.HasPrefix(r.IdentityFile, intake+"/") {
		return nil
	}
	draft, err := readDraft(o.paths, source.Draft)
	if err != nil {
		return err
	}
	f := draft.Fields
	if f.ID != r.AgentID || f.Name != d.DisplayName || d.PrincipalID != "agent-"+r.AgentID || d.OrganizationID != "default" ||
		f.History != "current" || f.Runtime != "codex" || f.Thread != r.ThreadID || draft.Workspace != r.Workspace ||
		!slices.Equal(draft.Identity, []uint64{uint64(st.Dev), st.Ino}) || f.Summary != d.Profile.Summary || !slices.Equal(f.Capabilities, d.Profile.Capabilities) ||
		!bytes.Contains(role, []byte("\n## 职责\n\n"+f.Role+"\n\n## 协作意向\n")) {
		return errHandoffInputs
	}
	return nil
}

func handoffInputs(o agentOptions, r joinReceipt) (string, error) {
	tid, e := uuid.Parse(r.ThreadID)
	if e != nil || tid == uuid.Nil || tid.String() != r.ThreadID || r.Runtime != "codex" || controlplane.ValidateAgentWorkspace(r.Workspace, false) != nil {
		return "", errHandoffInputs
	}
	ws, err := os.Stat(r.Workspace)
	if err != nil {
		return "", errHandoffInputs
	}
	st := ws.Sys().(*syscall.Stat_t)
	root := o.paths.workerDir
	configPath := filepath.Join(root, o.id+".yaml")
	dig := sha256.New()
	fmt.Fprintf(dig, "%d:%d\n", st.Dev, st.Ino)
	files := map[string][]byte{}
	for _, path := range []string{joinReceiptPath(o), r.IdentityFile, r.Role, r.HandoffFile, configPath, filepath.Join(root, o.id+".env")} {
		if path == "" && r.HandoffFile == "" {
			continue
		}
		data, e := privateInput(path)
		if e != nil {
			return "", errHandoffInputs
		}
		files[path] = data
		// Never include provider credentials in the durable handoff digest.
		if path != filepath.Join(root, o.id+".env") {
			fmt.Fprintf(dig, "%x\n", sha256.Sum256(data))
		}
	}
	var current joinReceipt
	if json.Unmarshal(files[joinReceiptPath(o)], &current) != nil || current != r {
		return "", errHandoffInputs
	}
	d, err := admincli.LoadAgentDefinition(r.IdentityFile)
	if err != nil || d.AgentID != o.id || d.Profile.WorkspaceRoot != r.Workspace || d.Profile.InstructionsPath != r.Role || len(files[r.Role]) == 0 {
		return "", errHandoffInputs
	}
	if err = checkIntake(o, r, d, files[r.Role], files[r.HandoffFile], st); err != nil {
		return "", err
	}
	cfg, err := validateWorkerConfig(files[configPath], o.id, o.paths.socket)
	if err != nil || cfg.Transport != domain.WorkerTransportUnix || len(cfg.RuntimeBackendConfig) != 1 {
		return "", errHandoffInputs
	}
	b := cfg.RuntimeBackendConfig[0]
	if b.AdapterID != codex.AdapterID || b.BackendID != "codex" || b.Options["thread_id"] != r.ThreadID || b.Options["working_dir"] != r.Workspace ||
		b.Options["state_dir"] != filepath.Join(root, "codex", o.id) {
		return "", errHandoffInputs
	}
	for key, v := range map[string]string{"endpoint": r.Endpoint, "handoff_file": r.HandoffFile} {
		if val, ok := b.Options[key]; ok && val != v || !ok && v != "" {
			return "", errHandoffInputs
		}
	}
	raw, err := privateInput(o.paths.manifest)
	if err != nil {
		return "", errHandoffInputs
	}
	m, err := fleetmodel.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", errHandoffInputs
	}
	found := false
	for _, entry := range m.Agents {
		if entry.AgentID == o.id {
			if entry.Enabled || entry.IdentityFile != r.IdentityFile || entry.WorkerConfig != configPath {
				return "", errHandoffInputs
			}
			found = true
			continue
		}
		path := entry.WorkerConfig
		if path == "" {
			path = filepath.Join(root, entry.AgentID+".yaml")
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(o.paths.manifest), path)
		}
		other, e := worker.LoadProcessConfig(path)
		if e != nil || other.AgentID != entry.AgentID {
			return "", errThreadConflict
		}
		for _, backend := range other.RuntimeBackendConfig {
			if backend.AdapterID == codex.AdapterID && backend.Options["thread_id"] == r.ThreadID {
				return "", errThreadConflict
			}
		}
	}
	if !found {
		return "", errHandoffInputs
	}
	dirs, err := os.ReadDir(filepath.Join(root, "codex"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", errThreadConflict
	}
	for _, dir := range dirs {
		if dir.Type()&os.ModeSymlink != 0 {
			return "", errThreadConflict
		}
		if !dir.IsDir() {
			continue
		}
		s, e := readWorkerState(root, dir.Name())
		if e != nil {
			return "", errThreadConflict
		}
		if s == nil {
			continue
		}
		if dir.Name() == o.id {
			if (s.ThreadID != "" && s.ThreadID != r.ThreadID) || (s.JoinedThreadID != "" && s.JoinedThreadID != r.ThreadID) || s.InitialThreadID != "" || s.InitialStartPending ||
				(s.State != "idle" && s.State != "closed" && s.State != "restored_unconfirmed") {
				return "", errThreadConflict
			}
		} else if s.ThreadID == r.ThreadID || s.JoinedThreadID == r.ThreadID || s.InitialThreadID == r.ThreadID {
			return "", errThreadConflict
		}
	}
	return fmt.Sprintf("%x", dig.Sum(nil)), nil
}

func readWorkerState(root, id string) (*codex.SessionState, error) {
	raw, e := privateInput(filepath.Join(root, "codex", id, "state.json"))
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	var s codex.SessionState
	if e != nil || json.Unmarshal(raw, &s) != nil || s.AgentID != id {
		return nil, errThreadConflict
	}
	return &s, nil
}

// Resolve the actual unit and its canonical EnvironmentFile. The CLI's own
// OPENAGENTX_CODEX_SHARED_DAEMON value is not a statement about the service.
func handoffTarget(ctx context.Context, o agentOptions, r joinReceipt, deps Dependencies) (home string, shared bool, err error) {
	raw, err := privateInput(filepath.Join(o.paths.workerDir, o.id+".env"))
	if err != nil {
		return "", false, err
	}
	invalid := errors.New("无法核验后台的 CODEX_HOME、实际服务或共享模式，请核对该用户单元和专属环境文件")
	endpoint, err := codex.DaemonEndpoint()
	if err != nil || r.Endpoint != "" && r.Endpoint != endpoint {
		return "", false, invalid
	}
	unit := workerUnit(o.id)
	state, err := deps.RunSystemctl(ctx, "--user", "show", unit, "--property=LoadState", "--value")
	if err != nil {
		return "", false, invalid
	}
	value := ""
	switch strings.TrimSpace(state) {
	case "loaded":
		p := preparedAgent{entry: fleetmodel.Agent{AgentID: o.id, Enabled: true}, workerPath: filepath.Join(o.paths.workerDir, o.id+".yaml")}
		if verifyUserUnits(ctx, []preparedAgent{p}, deps) != nil {
			return "", false, invalid
		}
		env, e := deps.RunSystemctl(ctx, "--user", "show", unit, "--property=Environment", "--value")
		if e != nil {
			return "", false, invalid
		}
		for _, field := range strings.Fields(env) {
			if v, ok := strings.CutPrefix(field, "OPENAGENTX_CODEX_SHARED_DAEMON="); ok {
				value = v
			}
		}
	case "not-found": // ensureAgentUnit creates a dedicated, non-shared unit.
		if o.webApproval != nil {
			return "", false, errors.New("主机尚未安装后台服务模板，请先在本机检查用户服务")
		}
	default:
		return "", false, invalid
	}
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		if k != "CODEX_HOME" && k != "OPENAGENTX_CODEX_SHARED_DAEMON" {
			continue
		}
		if strings.HasPrefix(v, "\"") {
			v, err = strconv.Unquote(v)
			if err != nil {
				return "", false, invalid
			}
		}
		if k == "CODEX_HOME" {
			home = v
		} else {
			value = v
		}
	}
	if !filepath.IsAbs(home) || "unix://"+filepath.Join(home, "app-server-control", "app-server-control.sock") != endpoint || value != "" && value != "0" && value != "1" {
		return "", false, invalid
	}
	return home, value == "1" || r.Endpoint == endpoint, nil
}
