package fleet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	admincli "openagentx/internal/cli/admin"
	"openagentx/internal/domain"
	fleetmodel "openagentx/internal/fleet"
	"openagentx/internal/persistence/sqlite"
	"openagentx/internal/runtime/codexask"
	workerconfig "openagentx/internal/worker"
)

func resolveAskTarget(ctx context.Context, repo *sqlite.Repository, client consoleClient, o askOptions, record *askAuditRecord) (codexask.Options, error) {
	var opt codexask.Options
	options, err := client.ListAgentOptions(ctx)
	if err != nil {
		return opt, err
	}
	optionMap, err := validateAgentOptions(options)
	if err != nil {
		return opt, err
	}
	option, ok := optionMap[o.target]
	if !ok {
		return opt, errors.New("target is not in authenticated Agent list")
	}
	agent, profile, err := repo.GetAgent(ctx, o.target)
	if err != nil {
		return opt, err
	}
	if agent.Status != domain.AgentIdentityActive || agent.ID != option.AgentID || agent.OrganizationID != option.OrganizationID || agent.DisplayName != option.DisplayName {
		return opt, errors.New("target identity is inactive or differs from authenticated registration")
	}
	if err = agent.Validate(); err != nil {
		return opt, err
	}
	if err = profile.Validate(); err != nil {
		return opt, err
	}
	record.OrganizationID, record.ProfileVersion = agent.OrganizationID, profile.Version
	if !filepath.IsAbs(profile.WorkspaceRoot) || !filepath.IsAbs(profile.InstructionsPath) || strings.ContainsAny(profile.WorkspaceRoot+profile.InstructionsPath, "\x00\r\n") {
		return opt, errors.New("registered workspace and ROLE must have safe absolute paths")
	}
	info, err := os.Stat(profile.WorkspaceRoot)
	if err != nil || !info.IsDir() {
		return opt, errors.New("registered workspace is not an existing directory")
	}
	manifestBytes, err := fleetmodel.ReadSecureFile(o.paths.manifest, fleetmodel.SecureFileOptions{MaximumBytes: 1 << 20, RequirePrivate: true})
	if err != nil {
		return opt, err
	}
	manifest, err := fleetmodel.Decode(bytes.NewReader(manifestBytes))
	if err != nil {
		return opt, errors.New("invalid Fleet manifest")
	}
	var entry *fleetmodel.Agent
	for i := range manifest.Agents {
		if manifest.Agents[i].AgentID == o.target {
			entry = &manifest.Agents[i]
			break
		}
	}
	if entry == nil {
		return opt, errors.New("target has no registered local Fleet configuration")
	}
	// Enabled controls automatic Fleet startup, not whether an active identity
	// can be queried. Offline/stopped Workers remain valid targets.
	workerPath := filepath.Join(o.paths.workerDir, o.target+".yaml")
	if !filepath.IsAbs(entry.WorkerConfig) || filepath.Clean(entry.WorkerConfig) != workerPath {
		return opt, errors.New("Worker config must match canonical registered path")
	}
	workerBytes, err := fleetmodel.ReadSecureFile(workerPath, fleetmodel.SecureFileOptions{MaximumBytes: 1 << 20, RequirePrivate: true})
	if err != nil {
		return opt, err
	}
	config, err := validateWorkerConfig(workerBytes, o.target, o.paths.socket)
	if err != nil {
		return opt, errors.New("Worker configuration does not match target and local control plane")
	}
	if entry.IdentityFile != "" {
		identityPath := entry.IdentityFile
		if !filepath.IsAbs(identityPath) {
			identityPath = filepath.Join(filepath.Dir(o.paths.manifest), identityPath)
		}
		raw, e := fleetmodel.ReadSecureFile(identityPath, fleetmodel.SecureFileOptions{MaximumBytes: 1 << 20, RequirePrivate: true})
		if e != nil {
			return opt, e
		}
		var definition admincli.AgentDefinition
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if e = dec.Decode(&definition); e != nil {
			return opt, errors.New("invalid local identity file")
		}
		if dec.Decode(new(any)) != io.EOF {
			return opt, errors.New("invalid trailing identity data")
		}
		resolve := func(p string) string {
			if !filepath.IsAbs(p) {
				p = filepath.Join(filepath.Dir(identityPath), p)
			}
			return filepath.Clean(p)
		}
		localCaps := append([]string(nil), definition.Profile.Capabilities...)
		registeredCaps := append([]string(nil), profile.Capabilities...)
		slices.Sort(localCaps)
		slices.Sort(registeredCaps)
		if definition.Version != 1 || definition.AgentID != agent.ID || definition.PrincipalID != agent.PrincipalID || definition.OrganizationID != agent.OrganizationID || definition.DisplayName != agent.DisplayName || resolve(definition.Profile.InstructionsPath) != filepath.Clean(profile.InstructionsPath) || resolve(definition.Profile.WorkspaceRoot) != filepath.Clean(profile.WorkspaceRoot) || !slices.Equal(localCaps, registeredCaps) {
			return opt, errors.New("local identity/ROLE/workspace does not match registered Agent")
		}
	}
	role, err := fleetmodel.ReadSecureFile(profile.InstructionsPath, fleetmodel.SecureFileOptions{MaximumBytes: 1 << 20})
	if err != nil {
		return opt, err
	}
	if strings.TrimSpace(string(role)) == "" || !utf8.Valid(role) || bytes.ContainsRune(role, 0) {
		return opt, errors.New("registered ROLE must be non-empty UTF-8 text without NUL")
	}
	var backend *workerconfig.RuntimeBackendConfig
	for i := range config.RuntimeBackendConfig {
		candidate := &config.RuntimeBackendConfig[i]
		if candidate.AdapterID == "codex-app-server" {
			if backend != nil {
				return opt, errors.New("target has ambiguous Codex backends")
			}
			backend = candidate
		}
	}
	if backend == nil {
		return opt, errors.New("ask supports only the verified Codex backend")
	}
	workdir, _ := backend.Options["working_dir"].(string)
	if !filepath.IsAbs(workdir) || filepath.Clean(workdir) != filepath.Clean(profile.WorkspaceRoot) {
		return opt, errors.New("Worker working_dir does not match registered workspace")
	}
	binary, _ := backend.Options["binary"].(string)
	if binary == "" {
		binary = "codex"
	}
	modelClient, ok := client.(askModelClient)
	if !ok {
		return opt, errors.New("daemon client does not support model settings")
	}
	settings, err := modelClient.GetAgentModelSettings(ctx, o.target, backend.BackendID)
	if err != nil {
		return opt, err
	}
	if settings.AgentID != o.target || settings.BackendID != backend.BackendID || domain.ValidateIdentifier("model", settings.Model) != nil || (settings.Effort != "" && domain.ValidateIdentifier("effort", settings.Effort) != nil) || settings.Version < 0 {
		return opt, errors.New("invalid target model settings")
	}
	policy := backend.Network
	bindings, err := repo.ListNetworkBindings(ctx, o.target)
	if err != nil {
		return opt, err
	}
	for _, b := range bindings {
		if b.BackendID == backend.BackendID {
			if b.Mode == domain.NetworkNamedProfile {
				return opt, errors.New("ask does not yet support named network profiles")
			}
			if b.Mode != domain.NetworkDirect && b.Mode != domain.NetworkInherit {
				return opt, errors.New("unsupported registered network mode")
			}
			policy = domain.NetworkPolicy{Mode: b.Mode, BindingRevision: b.Version, PolicyVersion: b.PolicyVersion, ManifestDigest: b.ManifestDigest, RuntimeIdentity: b.RuntimeIdentity}
			record.NetworkBindingVersion = b.Version
			record.NetworkPolicyVersion = b.PolicyVersion
		}
	}
	if policy.Mode == domain.NetworkNamedProfile {
		return opt, errors.New("ask does not yet support named network profiles")
	}
	if err = policy.Validate(); err != nil {
		return opt, err
	}
	record.NetworkMode = string(policy.Mode)
	environment := strings.TrimSuffix(workerPath, filepath.Ext(workerPath)) + ".env"
	if _, err = fleetmodel.ReadSecureFile(environment, fleetmodel.SecureFileOptions{MaximumBytes: 1 << 20, RequirePrivate: true}); errors.Is(err, os.ErrNotExist) {
		environment = ""
	} else if err != nil {
		return opt, err
	}
	if err = resolveAskSource(ctx, repo, optionMap, o.from, agent.OrganizationID, record); err != nil {
		return opt, err
	}
	record.RoleSHA256 = fmt.Sprintf("%x", sha256.Sum256(role))
	record.WorkerSHA256 = fmt.Sprintf("%x", sha256.Sum256(workerBytes))
	record.Backend, record.Model, record.Effort, record.ModelVersion = backend.BackendID, settings.Model, settings.Effort, settings.Version
	return codexask.Options{Binary: binary, Workspace: profile.WorkspaceRoot, Role: string(role), Model: settings.Model, ReasoningEffort: settings.Effort, EnvironmentFile: environment, Network: policy}, nil
}

func resolveAskSource(ctx context.Context, repo *sqlite.Repository, options map[string]domain.ConsoleAgentOption, from, organization string, record *askAuditRecord) error {
	if from != "" {
		option, ok := options[from]
		if !ok || option.OrganizationID != organization {
			return errors.New("--from must name a registered Agent in the target organization")
		}
		agent, _, err := repo.GetAgent(ctx, from)
		if err != nil {
			return err
		}
		if agent.Status != domain.AgentIdentityActive || agent.OrganizationID != organization {
			return errors.New("--from Agent is inactive or outside target organization")
		}
		record.Source, record.SourceKind = from, "declared"
		return nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil
	}
	var match string
	for id, option := range options {
		if option.OrganizationID != organization {
			continue
		}
		agent, profile, e := repo.GetAgent(ctx, id)
		if e != nil || agent.Status != domain.AgentIdentityActive {
			continue
		}
		root, e := filepath.EvalSymlinks(profile.WorkspaceRoot)
		if e != nil {
			continue
		}
		relative, e := filepath.Rel(root, cwd)
		if e == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			if match != "" {
				record.SourceKind = "ambiguous_workspace"
				return nil
			}
			match = id
		}
	}
	if match != "" {
		record.Source, record.SourceKind = match, "workspace"
	} else {
		record.SourceKind = "human"
	}
	return nil
}
