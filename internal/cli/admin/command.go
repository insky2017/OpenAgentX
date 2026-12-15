package admincli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
	webAuth "openagentx/internal/auth/web"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
	openagentsqlite "openagentx/internal/persistence/sqlite"
)

type PasswordReader func(prompt string) (string, error)

type Dependencies struct {
	PreparedHandoff *openagentsqlite.PreparedHandoff
	Out             io.Writer
	Err             io.Writer
	ReadPassword    PasswordReader
	Now             func() time.Time
	NewID           func(prefix string) string
}

func DefaultDependencies() Dependencies {
	return Dependencies{
		Out: os.Stdout,
		Err: os.Stderr,
		ReadPassword: func(prompt string) (string, error) {
			if !term.IsTerminal(int(os.Stdin.Fd())) {
				return "", fmt.Errorf("interactive terminal is required for password input")
			}
			fmt.Fprint(os.Stderr, prompt)
			value, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			return string(value), err
		},
		Now:   time.Now,
		NewID: func(prefix string) string { return prefix + "-" + uuid.NewString() },
	}
}

func (d Dependencies) withDefaults() Dependencies {
	defaults := DefaultDependencies()
	if d.Out == nil {
		d.Out = defaults.Out
	}
	if d.Err == nil {
		d.Err = defaults.Err
	}
	if d.ReadPassword == nil {
		d.ReadPassword = defaults.ReadPassword
	}
	if d.Now == nil {
		d.Now = defaults.Now
	}
	if d.NewID == nil {
		d.NewID = defaults.NewID
	}
	return d
}

func ExecuteInit(args []string, dependencies Dependencies) int {
	deps := dependencies.withDefaults()
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(deps.Err)
	var databaseFlag localprofile.PathFlag
	flags.Var(&databaseFlag, "db", localprofile.PathUsage(localprofile.DatabasePath, "Target SQLite database path"))
	username := flags.String("owner-username", "owner", "Initial owner username")
	displayName := flags.String("owner-display-name", "Owner", "Initial owner display name")
	organizationID := flags.String("organization-id", "default", "Initial Organization ID")
	organizationName := flags.String("organization-name", "Default Organization", "Initial Organization name")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		initUsage(deps.Err)
		return 2
	}
	if flags.NArg() != 0 {
		initUsage(deps.Err)
		return 2
	}
	databasePath, err := localprofile.DefaultResolver().Resolve(localprofile.DatabasePath, databaseFlag.Override())
	if err != nil {
		fmt.Fprintf(deps.Err, "resolve initialization database: %v\n", err)
		return 2
	}
	ctx := context.Background()
	repository, err := openagentsqlite.Open(ctx, databasePath.Path, openagentsqlite.Options{Now: deps.Now})
	if err != nil {
		fmt.Fprintf(deps.Err, "initialize database: %v\n", err)
		return 1
	}
	defer repository.Close()
	initialized, err := repository.IsInitialized(ctx)
	if err != nil {
		fmt.Fprintf(deps.Err, "inspect initialization: %v\n", err)
		return 1
	}
	if initialized {
		fmt.Fprintln(deps.Out, "OpenAgentX is already initialized; no changes were made")
		return 0
	}
	password, err := deps.ReadPassword("Owner password: ")
	if err != nil {
		fmt.Fprintf(deps.Err, "read owner password: %v\n", err)
		return 1
	}
	confirmation, err := deps.ReadPassword("Confirm owner password: ")
	if err != nil {
		fmt.Fprintf(deps.Err, "confirm owner password: %v\n", err)
		return 1
	}
	if password != confirmation {
		fmt.Fprintln(deps.Err, "owner password confirmation does not match")
		return 1
	}
	if len(password) < 12 {
		fmt.Fprintln(deps.Err, "owner password must contain at least 12 characters")
		return 1
	}
	digest, err := webAuth.HashPassword(password)
	if err != nil {
		fmt.Fprintf(deps.Err, "hash owner password: %v\n", err)
		return 1
	}
	ownerID := deps.NewID("human-owner")
	webUserID := deps.NewID("web-user")
	now := deps.Now().UTC()
	owner := &domain.Principal{ID: ownerID, Kind: domain.PrincipalHuman, DisplayName: strings.TrimSpace(*displayName), Status: domain.IdentityActive}
	systemPrincipal := &domain.Principal{ID: "daemon", Kind: domain.PrincipalSystem, DisplayName: "OpenAgentX daemon", Status: domain.IdentityActive}
	organization := &domain.Organization{ID: strings.TrimSpace(*organizationID), Name: strings.TrimSpace(*organizationName), Status: domain.IdentityActive}
	webUser := &domain.WebUserRecord{ID: webUserID, PrincipalID: ownerID, Username: strings.TrimSpace(*username), PasswordDigest: digest, Roles: []domain.WebRole{domain.WebRoleOwner}, Status: domain.IdentityActive, PasswordSetAt: now}
	events := []*domain.JournalEvent{
		newEvent(deps, ownerID, "", "principal", ownerID, "principal.created", map[string]any{"kind": domain.PrincipalHuman}),
		newEvent(deps, ownerID, "", "principal", systemPrincipal.ID, "principal.created", map[string]any{"kind": domain.PrincipalSystem}),
		newEvent(deps, ownerID, organization.ID, "organization", organization.ID, "organization.created", map[string]any{"name": organization.Name}),
		newEvent(deps, ownerID, organization.ID, "web_user", webUser.ID, "web_user.created", map[string]any{"username": webUser.Username, "roles": webUser.Roles}),
	}
	created, err := repository.Initialize(ctx, owner, systemPrincipal, organization, webUser, events)
	if err != nil {
		fmt.Fprintf(deps.Err, "initialize OpenAgentX: %v\n", err)
		return 1
	}
	if !created {
		fmt.Fprintln(deps.Out, "OpenAgentX is already initialized; no changes were made")
		return 0
	}
	fmt.Fprintf(deps.Out, "Initialized OpenAgentX owner %q and Organization %q\n", webUser.Username, organization.ID)
	return 0
}

func ExecuteAgent(args []string, dependencies Dependencies) int {
	deps := dependencies.withDefaults()
	if len(args) == 0 || args[0] != "apply" {
		agentUsage(deps.Err)
		return 2
	}
	flags := flag.NewFlagSet("agent apply", flag.ContinueOnError)
	flags.SetOutput(deps.Err)
	var databaseFlag localprofile.PathFlag
	flags.Var(&databaseFlag, "db", localprofile.PathUsage(localprofile.DatabasePath, "Target SQLite database path"))
	definitionPath := flags.String("file", "", "Agent identity definition")
	ownerUsername := flags.String("owner-username", "owner", "Owner username")
	if err := flags.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		agentUsage(deps.Err)
		return 2
	}
	if flags.NArg() != 0 || strings.TrimSpace(*definitionPath) == "" {
		agentUsage(deps.Err)
		return 2
	}
	databasePath, err := localprofile.DefaultResolver().Resolve(localprofile.DatabasePath, databaseFlag.Override())
	if err != nil {
		fmt.Fprintf(deps.Err, "resolve Agent database: %v\n", err)
		return 2
	}
	definition, err := LoadAgentDefinition(*definitionPath)
	if err != nil {
		fmt.Fprintf(deps.Err, "load Agent identity: %v\n", err)
		return 1
	}
	ctx := context.Background()
	repository, err := openagentsqlite.Open(ctx, databasePath.Path, openagentsqlite.Options{Now: deps.Now})
	if err != nil {
		fmt.Fprintf(deps.Err, "open database: %v\n", err)
		return 1
	}
	defer repository.Close()
	owner, err := repository.GetWebUserByUsername(ctx, strings.TrimSpace(*ownerUsername))
	if err != nil || owner.Status != domain.IdentityActive || !owner.HasRole(domain.WebRoleOwner) {
		fmt.Fprintln(deps.Err, "Agent apply requires an active owner")
		return 1
	}
	password, err := deps.ReadPassword("Owner password: ")
	if err != nil {
		fmt.Fprintf(deps.Err, "read owner password: %v\n", err)
		return 1
	}
	if !webAuth.VerifyPassword(owner.PasswordDigest, password) {
		fmt.Fprintln(deps.Err, "owner authentication failed")
		return 1
	}
	created, err := applyDefinition(ctx, repository, owner, definition, deps)
	if err != nil {
		fmt.Fprintf(deps.Err, "apply Agent identity: %v\n", err)
		return 1
	}
	if created {
		fmt.Fprintf(deps.Out, "Created Agent %q in Organization %q\n", definition.AgentID, definition.OrganizationID)
	} else {
		fmt.Fprintf(deps.Out, "Agent %q is unchanged; no events were appended\n", definition.AgentID)
	}
	return 0
}

// ApplyWebHandoff accepts only a locally prepared identity. The repository
// checks both the initial owner and the live Web session in the transaction.
func ApplyWebHandoff(ctx context.Context, repository *openagentsqlite.Repository, h openagentsqlite.PreparedHandoff, definition *AgentDefinition) error {
	if h.WebSessionDigest == "" || h.WebCSRFDigest == "" || definition == nil {
		return domain.ErrUnauthorized
	}
	owner, err := repository.InitialLocalOwner(ctx)
	if err != nil || owner.ID != h.OwnerID {
		return domain.ErrUnauthorized
	}
	deps := DefaultDependencies()
	deps.PreparedHandoff = &h
	_, err = applyDefinition(ctx, repository, owner, definition, deps)
	return err
}

func applyDefinition(ctx context.Context, repository *openagentsqlite.Repository, owner *domain.WebUserRecord, definition *AgentDefinition, deps Dependencies) (bool, error) {
	principal := &domain.Principal{ID: definition.PrincipalID, Kind: domain.PrincipalAgent, DisplayName: definition.DisplayName, Status: domain.IdentityActive}
	agent := &domain.AgentIdentity{ID: definition.AgentID, PrincipalID: definition.PrincipalID, OrganizationID: definition.OrganizationID, DisplayName: definition.DisplayName, Status: domain.AgentIdentityActive, Version: 1}
	profile := &domain.AgentProfileRecord{AgentID: definition.AgentID, Version: 1, InstructionsPath: definition.Profile.InstructionsPath, WorkspaceRoot: definition.Profile.WorkspaceRoot, DefaultExecutionProfileID: definition.Profile.DefaultExecutionProfileID, Capabilities: definition.Profile.Capabilities, Summary: definition.Profile.Summary}
	events := []*domain.JournalEvent{
		newEvent(deps, owner.PrincipalID, definition.OrganizationID, "principal", principal.ID, "principal.created", map[string]any{"kind": domain.PrincipalAgent}),
		newEvent(deps, owner.PrincipalID, definition.OrganizationID, "agent", agent.ID, "agent.created", map[string]any{"display_name": agent.DisplayName, "profile_version": profile.Version}),
	}
	if deps.PreparedHandoff != nil {
		h := *deps.PreparedHandoff
		h.OwnerPasswordSetAt = owner.PasswordSetAt
		return repository.ApplyPreparedHandoff(ctx, h, principal, agent, profile, events)
	}
	return repository.ApplyAgent(ctx, principal, agent, profile, events)
}

func newEvent(deps Dependencies, actorID, organizationID, aggregateType, aggregateID, eventType string, payload any) *domain.JournalEvent {
	encoded, _ := json.Marshal(payload)
	return &domain.JournalEvent{ID: deps.NewID("event"), OrganizationID: organizationID, AggregateType: aggregateType, AggregateID: aggregateID, EventType: eventType, ActorPrincipalID: actorID, Payload: encoded, CreatedAt: deps.Now().UTC()}
}

func initUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: openagentx init [--db <path>] [--owner-username owner] [--organization-id default]")
	fmt.Fprintf(writer, "Default database source: $%s > $%s > ~/.openagentx/data/openagentx.db\n", localprofile.EnvDatabasePath, localprofile.EnvHome)
}

func agentUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: openagentx agent apply [--db <path>] --file <identity.yaml> [--owner-username owner]")
	fmt.Fprintf(writer, "Default database source: $%s > $%s > ~/.openagentx/data/openagentx.db\n", localprofile.EnvDatabasePath, localprofile.EnvHome)
}

type AgentDefinition = domain.AgentDefinition

func LoadAgentDefinition(path string) (*AgentDefinition, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	var definition AgentDefinition
	if err := decoder.Decode(&definition); err != nil {
		return nil, err
	}
	if definition.Version != 1 {
		return nil, domain.ErrInvalidInput("Agent identity version must be 1")
	}
	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	definition.Profile.InstructionsPath, err = resolveDefinitionPath(base, definition.Profile.InstructionsPath)
	if err != nil {
		return nil, fmt.Errorf("resolve instructions_path: %w", err)
	}
	definition.Profile.WorkspaceRoot, err = resolveDefinitionPath(base, definition.Profile.WorkspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace_root: %w", err)
	}
	principal := domain.Principal{ID: definition.PrincipalID, Kind: domain.PrincipalAgent, DisplayName: definition.DisplayName, Status: domain.IdentityActive}
	agent := domain.AgentIdentity{ID: definition.AgentID, PrincipalID: definition.PrincipalID, OrganizationID: definition.OrganizationID, DisplayName: definition.DisplayName, Status: domain.AgentIdentityActive, Version: 1}
	profile := domain.AgentProfileRecord{AgentID: definition.AgentID, Version: 1, InstructionsPath: definition.Profile.InstructionsPath, WorkspaceRoot: definition.Profile.WorkspaceRoot, DefaultExecutionProfileID: definition.Profile.DefaultExecutionProfileID, Capabilities: definition.Profile.Capabilities, Summary: definition.Profile.Summary}
	if err := principal.Validate(); err != nil {
		return nil, err
	}
	if err := agent.Validate(); err != nil {
		return nil, err
	}
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	instructions, err := os.Stat(profile.InstructionsPath)
	if err != nil || !instructions.Mode().IsRegular() || instructions.Size() == 0 {
		return nil, domain.ErrInvalidInput("instructions_path must be a non-empty regular file")
	}
	workspace, err := os.Stat(profile.WorkspaceRoot)
	if err != nil || !workspace.IsDir() {
		return nil, domain.ErrInvalidInput("workspace_root must be an existing directory")
	}
	return &definition, nil
}

func resolveDefinitionPath(base, value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", domain.ErrInvalidInput("path cannot be empty")
	}
	if !filepath.IsAbs(trimmed) {
		trimmed = filepath.Join(base, trimmed)
	}
	return filepath.Abs(filepath.Clean(trimmed))
}
