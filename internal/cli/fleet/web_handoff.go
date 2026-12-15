package fleet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	openapi "openagentx/internal/api"
	consoleapi "openagentx/internal/api/console"
	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/domain"
	fleetmodel "openagentx/internal/fleet"
	"openagentx/internal/localprofile"
	"openagentx/internal/persistence/sqlite"
)

// WebHandoffs serves only the daemon's own profile and locally confirmed
// history=current imports. It cannot mint an identity from browser input.
type WebHandoffs struct {
	repo     *sqlite.Repository
	paths    fleetPaths
	mu       sync.Mutex
	previews map[string]webPreview
}

type webPreview struct {
	proof      handoffProof
	registered bool
	expires    time.Time
}

type webHandoffApproval struct {
	repo    *sqlite.Repository
	owner   openapi.HandoffOwner
	preview webPreview
}

func NewWebHandoffs(repo *sqlite.Repository, database, socket string) *WebHandoffs {
	var db, sock, unset localprofile.PathFlag
	db.Set(database)
	sock.Set(socket)
	paths, err := resolveFleetPaths(unset, db, sock, unset, unset)
	if err != nil || !paths.localPeer {
		// Fail closed for this feature only. Never use a credential file in serve.
		paths = fleetPaths{}
	}
	return &WebHandoffs{repo: repo, paths: paths, previews: make(map[string]webPreview)}
}

func (w *WebHandoffs) authorize(ctx context.Context, owner openapi.HandoffOwner) error {
	if !w.paths.localPeer || owner.SessionDigest == "" || owner.CSRFDigest == "" {
		return domain.ErrUnauthorized
	}
	user, err := w.repo.InitialLocalOwner(ctx)
	if err != nil || user.ID != owner.UserID || user.PrincipalID != owner.PrincipalID {
		return domain.ErrUnauthorized
	}
	return nil
}

func (a *webHandoffApproval) matches(s openapi.CLISessionResponse) bool {
	return s.AuthKind == openapi.AuthKindLocalPeer && s.Principal.UserID == a.owner.UserID &&
		s.Principal.PrincipalID == a.owner.PrincipalID
}

func (a *webHandoffApproval) recheckActivation(ctx context.Context, o agentOptions) error {
	initial, err := a.repo.InitialLocalOwner(ctx)
	if err != nil || initial.ID != a.owner.UserID || initial.PrincipalID != a.owner.PrincipalID {
		return domain.ErrUnauthorized
	}
	if err := a.repo.CheckPreparedHandoff(ctx, o.handoff.Guard, true); err != nil {
		return err
	}
	digest, err := webInputDigest(o, o.handoff.Receipt)
	if err != nil || digest != o.handoff.WebInputs {
		return errHandoffInputs
	}
	return nil
}

// The ordinary terminal path can also accept manual joins. A Web request
// requires the exact private draft and receipt emitted by oax-join confirm.
func webPreparation(o agentOptions, r joinReceipt) (openapi.HandoffItem, error) {
	var item openapi.HandoffItem
	intake := filepath.Join(o.paths.workerDir, "joins", o.id+".intake")
	if r.ThreadID == "" || r.Runtime != "codex" || r.IdentityFile != filepath.Join(intake, "identity.yaml") ||
		r.Role != filepath.Join(o.paths.workerDir, "identities", o.id+".role.md") ||
		r.HandoffFile != filepath.Join(o.paths.workerDir, "joins", o.id+".handoff.md") {
		return item, errHandoffInputs
	}
	data, e := privateInput(filepath.Join(intake, "cli-receipt.json"))
	var original joinReceipt
	if e != nil || json.Unmarshal(data, &original) != nil || original != r {
		return item, errHandoffInputs
	}
	data, e = privateInput(filepath.Join(intake, "source.json"))
	var source struct {
		Version int
		Draft   string
	}
	if e != nil || json.Unmarshal(data, &source) != nil || source.Version != 1 {
		return item, errHandoffInputs
	}
	d, err := readDraft(o.paths, source.Draft)
	if err != nil || d.Fields.ID != o.id || d.Fields.Thread != r.ThreadID || d.Fields.History != "current" ||
		d.Fields.Runtime != "codex" || d.Workspace != r.Workspace || !domain.ValidAgentSummary(d.Fields.Name) ||
		!domain.ValidAgentSummary(d.Fields.Summary) || len(r.ThreadID) != 36 {
		return item, errHandoffInputs
	}
	return openapi.HandoffItem{AgentID: o.id, DisplayName: d.Fields.Name, Summary: d.Fields.Summary,
		Workspace: filepath.Base(r.Workspace), ThreadSuffix: r.ThreadID[len(r.ThreadID)-8:], Draft: source.Draft}, nil
}

// Bind non-public local inputs to the in-memory preview only. The durable
// handoff digest deliberately excludes the provider environment.
func webInputDigest(o agentOptions, r joinReceipt) ([32]byte, error) {
	item, err := webPreparation(o, r)
	if err != nil {
		return [32]byte{}, err
	}
	env, err := privateInput(filepath.Join(o.paths.workerDir, o.id+".env"))
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(append([]byte(item.Draft), env...)), nil
}

func (w *WebHandoffs) List(ctx context.Context, owner openapi.HandoffOwner) ([]openapi.HandoffItem, error) {
	if err := w.authorize(ctx, owner); err != nil {
		return nil, err
	}
	items := []openapi.HandoffItem{}
	data, err := privateInput(w.paths.manifest)
	if errors.Is(err, os.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, err
	}
	manifest, err := fleetmodel.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	for _, entry := range manifest.Agents {
		if entry.Enabled {
			continue
		}
		o := agentOptions{id: entry.AgentID, paths: w.paths}
		r, e := readJoin(o)
		if e != nil || r == nil || entry.IdentityFile != r.IdentityFile {
			continue
		}
		item, e := webPreparation(o, *r)
		if e != nil {
			continue
		}
		_, _, e = w.repo.GetAgent(ctx, o.id)
		if e != nil && !errors.Is(e, domain.ErrAgentNotFound) {
			return nil, e
		}
		item.Registered = e == nil
		items = append(items, item)
	}
	return items, nil
}

func (w *WebHandoffs) open(ctx context.Context, owner openapi.HandoffOwner, id string) (agentOptions, Dependencies, *consoleclient.Client, error) {
	o := agentOptions{id: id, paths: w.paths, noOpen: true, webApproval: &webHandoffApproval{repo: w.repo, owner: owner}}
	deps := DefaultDependencies()
	deps.In, deps.Out, deps.Err, deps.IsInteractive = nil, io.Discard, io.Discard, func() bool { return false }
	if id != strings.TrimSpace(id) || domain.ValidateIdentifier("agent_id", id) != nil || w.authorize(ctx, owner) != nil {
		return o, deps, nil, domain.ErrUnauthorized
	}
	client, err := consoleclient.NewUnixClient(o.paths.socket)
	if err != nil {
		return o, deps, nil, err
	}
	deps.NewConsole = func(string) (consoleClient, error) { return client, nil }
	return o, deps, client, nil
}

func (w *WebHandoffs) Preview(ctx context.Context, owner openapi.HandoffOwner, id string) (openapi.HandoffPreview, error) {
	var out openapi.HandoffPreview
	o, deps, client, err := w.open(ctx, owner, id)
	if err != nil {
		return out, err
	}
	defer client.CloseIdleConnections()
	w.mu.Lock()
	w.discardPreviews(owner, id, deps.Now())
	w.mu.Unlock()
	r, err := pendingJoin(o)
	if err != nil || r == nil {
		return out, domain.ErrNotFound
	}
	out.HandoffItem, err = webPreparation(o, *r)
	if err != nil {
		return out, domain.ErrNotFound
	}
	_, session, err := authenticateFleetClient(ctx, o.paths, domain.WebRoleOwner, domain.CLIScopeFleetLifecycle, deps)
	if err != nil || !o.webApproval.matches(session) {
		return out, domain.ErrUnauthorized
	}
	_, _, err = w.repo.GetAgent(ctx, id)
	if err != nil && !errors.Is(err, domain.ErrAgentNotFound) {
		return out, err
	}
	out.Registered = err == nil
	proof, err := handoffCheck(ctx, o, *r, session, out.Registered, deps)
	out.Thread, out.Writer, out.Target = proof.Report.Thread, proof.Report.Writer, proof.Report.Target
	if err != nil {
		if errors.Is(err, domain.ErrUnauthorized) {
			return out, err
		}
		out.Reason = webHandoffReason(proof.Report, err)
		return out, nil
	}
	if out.Registered {
		if ok, e := verifyRegisteredResume(ctx, o, deps); e != nil || !ok {
			return out, errHandoffInputs
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := deps.Now().UTC()
	expiry := now.Add(5 * time.Minute)
	w.discardPreviews(owner, id, now)
	if len(w.previews) >= 128 {
		return out, errors.New("too many pending handoffs")
	}
	out.Revision = uuid.NewString()
	w.previews[out.Revision] = webPreview{proof: proof, registered: out.Registered, expires: expiry}
	out.ExpiresAt = &expiry
	out.CanHandoff = true
	return out, nil
}

func webHandoffReason(report handoffReport, err error) string {
	// Only fixed messages cross the Web boundary. Wrapped errors can contain
	// private local directory names, Worker identities or service diagnostics.
	for _, reason := range []error{errHandoffInputs, errHandoffWorkspace, errThreadConflict, errHandoffState, errHandoffConfig, errHandoffOwnership} {
		if errors.Is(err, reason) {
			return reason.Error() + "。"
		}
	}
	switch {
	case report.Thread == "active":
		return "原会话正在工作或等待输入，等本轮结束再检查。"
	case report.Writer == "occupied" || report.Writer == "same_daemon" && report.Target == "dedicated":
		return "原会话仍由其他客户端独占。请在原窗口结束本轮并退出该会话，保留共享后台。"
	default:
		return "未能核实本机配置、服务模板或原会话，请在主机运行交接预检。"
	}
}

// Caller holds w.mu. A new check supersedes the previous one for this
// session and Agent, even if the new check finds a busy thread.
func (w *WebHandoffs) discardPreviews(owner openapi.HandoffOwner, id string, now time.Time) {
	for k, p := range w.previews {
		if !now.Before(p.expires) || p.proof.Guard.AgentID == id && p.proof.Guard.WebSessionDigest == owner.SessionDigest {
			delete(w.previews, k)
		}
	}
}

func (w *WebHandoffs) take(owner openapi.HandoffOwner, id, revision string, now time.Time) (webPreview, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p, ok := w.previews[revision]
	g := p.proof.Guard
	if !ok || g.AgentID != id || g.OwnerID != owner.UserID || g.WebSessionDigest != owner.SessionDigest ||
		g.WebCSRFDigest != owner.CSRFDigest || !now.Before(p.expires) {
		return webPreview{}, errHandoffInputs
	}
	delete(w.previews, revision)
	return p, nil
}

func (w *WebHandoffs) Confirm(ctx context.Context, owner openapi.HandoffOwner, id, revision string) (openapi.HandoffResult, error) {
	result := openapi.HandoffResult{AgentID: id}
	o, deps, client, err := w.open(ctx, owner, id)
	if err != nil {
		return result, err
	}
	defer client.CloseIdleConnections()
	p, err := w.take(owner, id, revision, deps.Now())
	if err != nil {
		return result, err
	}
	o.webApproval.preview = p
	release, err := authorizeHandoff(ctx, &o, p.proof.Receipt, deps)
	if err != nil {
		return result, err
	}
	defer release()
	result.Registered = true
	_, session, err := authenticateFleetClient(ctx, o.paths, domain.WebRoleOwner, domain.CLIScopeFleetLifecycle, deps)
	if err != nil || !o.webApproval.matches(session) || session.InstallationID != p.proof.Guard.InstallationID {
		return result, domain.ErrUnauthorized
	}
	api, err := newAgentAPI(o.paths, session, deps)
	if err != nil {
		return result, err
	}
	defer api.http.CloseIdleConnections()
	if err = startAgent(ctx, client, api, o, deps); err != nil {
		result.Reason = "已登记，尚未核实后台接管。请检查原会话和后台状态，保留原草案，重新预检后可继续。"
		return result, nil
	}
	final, err := client.Attach(ctx, id, consoleapi.ModeNormal)
	if err != nil || final.AgentID != id || final.Generation <= 0 || effectivelyOffline(final, deps.Now()) ||
		final.Readiness == nil || !final.Readiness.Ready || !workerOwnsThread(ctx, o, *o.handoff) {
		result.Reason = "已登记，未能确认原会话当前就绪。请检查负责人状态。"
		return result, nil
	}
	result.Ready, result.CanStartNow, result.Generation = true, final.Readiness.CanStartNow, final.Generation
	return result, nil
}
