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

var (
	errHandoffInputs    = errors.New("交接资料与原草案不一致，请核对本机身份、职责和交接回执")
	errHandoffWorkspace = errors.New("工作区与原草案或原会话不一致，请在主机核对原目录是否移动或被替换")
	errThreadConflict   = errors.New("原会话已关联其他负责人，请核对会话归属，勿重复接入")
	errHandoffState     = errors.New("无法核实本机后台的会话记录，请检查状态文件及其权限，保留原会话")
	errHandoffConfig    = errors.New("无法核实本机后台配置，请检查负责人清单和 Worker 配置")
	errHandoffOwnership = errors.New("登记信息或会话归属与控制中枢不一致，请核对已有负责人和交接记录")
)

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
	if draft.Workspace != r.Workspace || !slices.Equal(draft.Identity, []uint64{uint64(st.Dev), st.Ino}) {
		return errHandoffWorkspace
	}
	if f.ID != r.AgentID || f.Name != d.DisplayName || d.PrincipalID != "agent-"+r.AgentID || d.OrganizationID != "default" ||
		f.History != "current" || f.Runtime != "codex" || f.Thread != r.ThreadID ||
		f.Summary != d.Profile.Summary || !slices.Equal(f.Capabilities, d.Profile.Capabilities) ||
		!bytes.Contains(role, []byte("\n## 职责\n\n"+f.Role+"\n\n## 协作意向\n")) {
		return errHandoffInputs
	}
	return nil
}

func handoffInputs(o agentOptions, r joinReceipt) (string, error) {
	tid, e := uuid.Parse(r.ThreadID)
	if e != nil || tid == uuid.Nil || tid.String() != r.ThreadID || r.Runtime != "codex" {
		return "", errHandoffInputs
	}
	if controlplane.ValidateAgentWorkspace(r.Workspace, false) != nil {
		return "", errHandoffWorkspace
	}
	ws, err := os.Stat(r.Workspace)
	if err != nil {
		return "", errHandoffWorkspace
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
			if path == configPath || path == filepath.Join(root, o.id+".env") {
				return "", errHandoffConfig
			}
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
	if err != nil || d.AgentID != o.id || d.Profile.InstructionsPath != r.Role || len(files[r.Role]) == 0 {
		return "", errHandoffInputs
	}
	if d.Profile.WorkspaceRoot != r.Workspace {
		return "", errHandoffWorkspace
	}
	if err = checkIntake(o, r, d, files[r.Role], files[r.HandoffFile], st); err != nil {
		return "", err
	}
	cfg, err := validateWorkerConfig(files[configPath], o.id, o.paths.socket)
	if err != nil || cfg.Transport != domain.WorkerTransportUnix || len(cfg.RuntimeBackendConfig) != 1 {
		return "", errHandoffConfig
	}
	b := cfg.RuntimeBackendConfig[0]
	if b.Options["working_dir"] != r.Workspace {
		return "", errHandoffWorkspace
	}
	if b.AdapterID != codex.AdapterID || b.BackendID != "codex" || b.Options["thread_id"] != r.ThreadID ||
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
		return "", errHandoffConfig
	}
	m, err := fleetmodel.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", errHandoffConfig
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
			return "", fmt.Errorf("%w（%s）", errHandoffConfig, entry.AgentID)
		}
		for _, backend := range other.RuntimeBackendConfig {
			if id, _ := backend.Options["thread_id"].(string); backend.AdapterID == codex.AdapterID && sameThread(id, tid) {
				return "", fmt.Errorf("%w（%s）", errThreadConflict, entry.AgentID)
			}
		}
	}
	if !found {
		return "", errHandoffInputs
	}
	if err := checkHandoffStates(root, o.id, tid); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", dig.Sum(nil)), nil
}

func sameThread(value string, want uuid.UUID) bool {
	id, err := uuid.Parse(strings.TrimSpace(value))
	return err == nil && id == want
}

func checkHandoffStates(root, target string, tid uuid.UUID) error {
	dirs, err := os.ReadDir(filepath.Join(root, "codex"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errHandoffState
	}
	for _, dir := range dirs {
		if dir.Type()&os.ModeSymlink != 0 {
			return errHandoffState
		}
		if !dir.IsDir() {
			continue
		}
		id := dir.Name()
		if id == target {
			s, err := readWorkerState(root, id)
			if err != nil {
				return err
			}
			if s == nil {
				continue
			}
			if (s.ThreadID != "" && s.ThreadID != tid.String()) || (s.JoinedThreadID != "" && s.JoinedThreadID != tid.String()) ||
				s.InitialThreadID != "" || s.InitialStartPending || (s.State != "idle" && s.State != "closed" && s.State != "restored_unconfirmed") {
				return errHandoffState
			}
		} else if err := checkPeerThreads(root, id, tid); err != nil {
			if domain.ValidateIdentifier("agent_id", id) == nil && strings.TrimSpace(id) == id {
				return fmt.Errorf("%w（%s）", err, id)
			}
			return err
		}
	}
	return nil
}

// Peer records can disprove a collision, never authorize the target. Check all
// thread references even for retired Workers outside the Fleet manifest.
func checkPeerThreads(root, id string, target uuid.UUID) error {
	peer, err := readStateSnapshot(root, id)
	if err != nil || peer == nil {
		return err
	}
	for _, ref := range []string{peer.ThreadID, peer.JoinedThreadID, peer.InitialThreadID} {
		if sameThread(ref, target) {
			return errThreadConflict
		}
	}
	if peer.AgentID == id {
		return nil
	}
	// Closed snapshots can predate agent_id. Require a verifiable, different
	// thread and no pending start. Never infer an owner from the directory.
	old, err := uuid.Parse(peer.ThreadID)
	if peer.AgentID == "" && peer.State == "closed" && !peer.InitialStartPending && peer.InitialThreadID == "" &&
		err == nil && old != uuid.Nil && (peer.JoinedThreadID == "" || sameThread(peer.JoinedThreadID, old)) {
		return nil
	}
	return errHandoffState
}

func readWorkerState(root, id string) (*codex.SessionState, error) {
	s, err := readStateSnapshot(root, id)
	if s != nil && s.AgentID != id {
		return nil, errHandoffState
	}
	return s, err
}

func readStateSnapshot(root, id string) (*codex.SessionState, error) {
	raw, e := privateInput(filepath.Join(root, "codex", id, "state.json"))
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	var s codex.SessionState
	if e != nil || json.Unmarshal(raw, &s) != nil {
		return nil, errHandoffState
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
