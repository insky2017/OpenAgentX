package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"openagentx/internal/domain"
)

// The optional OAuth service owns this schema. Standard Web/CLI installations
// do not need to migrate or enable it. Tokens never cross this boundary in clear.
const mcpOAuthSchema = `
CREATE TABLE IF NOT EXISTS mcp_oauth_resource (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), resource TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS mcp_oauth_clients (
 client_id TEXT PRIMARY KEY, name TEXT NOT NULL, redirects TEXT NOT NULL,
 method TEXT NOT NULL, secret_digest TEXT NOT NULL, registered INTEGER NOT NULL,
 allow_refresh INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS mcp_oauth_registrations ON mcp_oauth_clients(registered,created_at);
CREATE TABLE IF NOT EXISTS mcp_oauth_forms (
 digest TEXT PRIMARY KEY, expires INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS mcp_oauth_form_expiry ON mcp_oauth_forms(expires);
CREATE TABLE IF NOT EXISTS mcp_oauth_grants (
 grant_id TEXT PRIMARY KEY, client_id TEXT NOT NULL REFERENCES mcp_oauth_clients(client_id),
 web_user_id TEXT NOT NULL REFERENCES web_users(web_user_id),
 principal_id TEXT NOT NULL REFERENCES principals(principal_id),
 organization_id TEXT NOT NULL REFERENCES organizations(organization_id),
 resource TEXT NOT NULL, scope TEXT NOT NULL CHECK(scope='oax.full'),
 created_at TEXT NOT NULL, revoked_at INTEGER,
 redirect_uri TEXT, challenge TEXT, code_digest TEXT UNIQUE, code_expires INTEGER,
 access_digest TEXT UNIQUE, access_expires INTEGER,
 refresh_digest TEXT UNIQUE, refresh_expires INTEGER
);
CREATE INDEX IF NOT EXISTS mcp_oauth_user ON mcp_oauth_grants(web_user_id,revoked_at);
CREATE TABLE IF NOT EXISTS mcp_oauth_spent (
 refresh_digest TEXT PRIMARY KEY, access_digest TEXT NOT NULL UNIQUE,
 grant_id TEXT NOT NULL REFERENCES mcp_oauth_grants(grant_id)
);
CREATE INDEX IF NOT EXISTS mcp_oauth_spent_grant ON mcp_oauth_spent(grant_id);`

func (r *Repository) InitMCPOAuth(ctx context.Context, resource string) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, mcpOAuthSchema); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO mcp_oauth_resource VALUES(1,?)
		ON CONFLICT(singleton) DO UPDATE SET resource=excluded.resource`, resource); err != nil {
		return err
	}
	return commit(tx)
}

type MCPOAuthClient struct {
	ID, Name, Method, SecretDigest string
	Redirects                      []string
	Registered, AllowRefresh       bool
}

var ErrMCPRegistrationLimit = errors.New("too many OAuth registrations")

func (r *Repository) RegisterMCPOAuthClient(ctx context.Context, c MCPOAuthClient) error {
	redirects, err := json.Marshal(c.Redirects)
	if err != nil {
		return err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !c.Registered {
		var n int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM mcp_oauth_clients WHERE registered=0 AND created_at>?`, r.now().Unix()-60).Scan(&n); err != nil {
			return err
		}
		if n >= 60 {
			return ErrMCPRegistrationLimit
		}
	}
	// Registration is immutable. Re-loading an identical provisioned client
	// must not let a new configuration silently inherit another app's grants.
	result, err := tx.ExecContext(ctx, `INSERT INTO mcp_oauth_clients
		(client_id,name,redirects,method,secret_digest,registered,allow_refresh,created_at)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(client_id) DO UPDATE SET registered=1
		WHERE registered=1 AND excluded.registered=1 AND name=excluded.name
		AND redirects=excluded.redirects AND method=excluded.method
		AND secret_digest=excluded.secret_digest AND allow_refresh=excluded.allow_refresh`,
		c.ID, c.Name, string(redirects), c.Method, c.SecretDigest, c.Registered, c.AllowRefresh, r.now().Unix())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return domain.ErrConflict("OAuth client registration differs")
	}
	return commit(tx)
}

func (r *Repository) MCPOAuthClient(ctx context.Context, id string) (MCPOAuthClient, error) {
	var c MCPOAuthClient
	var redirects string
	err := r.readDB().QueryRowContext(ctx, `SELECT client_id,name,method,secret_digest,registered,allow_refresh,redirects
		FROM mcp_oauth_clients WHERE client_id=?`, id).Scan(&c.ID, &c.Name, &c.Method, &c.SecretDigest, &c.Registered, &c.AllowRefresh, &redirects)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal([]byte(redirects), &c.Redirects)
	return c, err
}

// All reads use the same account, resource and role predicates, including a
// second check under the command transaction's BEGIN IMMEDIATE write lock.
const mcpOAuthAccount = `u.status='active' AND p.status='active' AND p.kind='human'
 AND o.status='active' AND json_type(u.roles_json)='array'
 AND EXISTS(SELECT 1 FROM json_each(u.roles_json) WHERE value IN ('owner','operator'))
 AND NOT EXISTS(SELECT 1 FROM json_each(u.roles_json) WHERE type<>'text' OR value NOT IN ('owner','operator','caller','viewer'))`

const mcpOAuthGrant = `SELECT g.grant_id,g.client_id,g.principal_id,g.organization_id
 FROM mcp_oauth_grants g
 JOIN web_users u ON u.web_user_id=g.web_user_id AND u.principal_id=g.principal_id
 JOIN principals p ON p.principal_id=u.principal_id
 JOIN organizations o ON o.organization_id=g.organization_id
 JOIN mcp_oauth_resource m ON m.resource=g.resource
 WHERE g.scope='oax.full' AND g.revoked_at IS NULL AND openagentx_rfc3339nano_key(u.password_changed_at)<=openagentx_rfc3339nano_key(g.created_at) AND ` + mcpOAuthAccount

func readMCPGrant(ctx context.Context, q webSessionQuerier, where string, args ...any) (domain.MCPGrant, error) {
	var g domain.MCPGrant
	err := q.QueryRowContext(ctx, mcpOAuthGrant+where, args...).Scan(&g.ID, &g.ClientID, &g.PrincipalID, &g.OrganizationID)
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrUnauthorized
	}
	return g, err
}

func (r *Repository) AuthenticateMCP(ctx context.Context, resource, accessDigest string) (domain.MCPGrant, error) {
	if accessDigest == "" {
		return domain.MCPGrant{}, domain.ErrUnauthorized
	}
	g, err := readMCPGrant(ctx, r.readDB(), ` AND g.resource=? AND g.access_digest=? AND g.access_expires>?`, resource, accessDigest, r.now().Unix())
	if err == nil {
		g.AccessID = accessDigest
	}
	return g, err
}

func checkMCPGrant(ctx context.Context, q webSessionQuerier, g domain.MCPGrant, access bool, now time.Time) error {
	where := ` AND g.grant_id=? AND g.client_id=? AND g.principal_id=? AND g.organization_id=? AND g.access_digest IS NOT NULL`
	args := []any{g.ID, g.ClientID, g.PrincipalID, g.OrganizationID}
	if access {
		if g.AccessID == "" {
			return domain.ErrUnauthorized
		}
		where += ` AND g.access_digest=? AND g.access_expires>?`
		args = append(args, g.AccessID, now.Unix())
	}
	_, err := readMCPGrant(ctx, q, where, args...)
	return err
}

func (r *Repository) ValidateMCPGrant(ctx context.Context, g domain.MCPGrant) error {
	return checkMCPGrant(ctx, r.readDB(), g, true, r.now())
}

func validateMCPGrantTx(ctx context.Context, tx *sql.Tx, g domain.MCPGrant) error {
	return checkMCPGrant(ctx, tx, g, true, time.Now())
}

// Only for persisted routing accepted while the bearer was valid. A caller
// cannot obtain this path simply by omitting AccessID.
func (r *Repository) ValidateMCPAuthorization(ctx context.Context, g domain.MCPGrant) error {
	return checkMCPGrant(ctx, r.readDB(), g, false, time.Time{})
}

func validateMCPAuthorizationTx(ctx context.Context, tx *sql.Tx, g domain.MCPGrant) error {
	return checkMCPGrant(ctx, tx, g, false, time.Time{})
}

func (r *Repository) finishMCPOAuth(ctx context.Context, tx *sql.Tx, g domain.MCPGrant, eventType string) error {
	if err := r.inject(FaultAfterStateWrite); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"client_id": g.ClientID, "grant_id": g.ID, "scope": "oax.full"})
	if err != nil {
		return err
	}
	event := &domain.JournalEvent{ID: "event-" + uuid.NewString(), OrganizationID: g.OrganizationID,
		ActorPrincipalID: g.PrincipalID, AggregateType: "mcp_grant", AggregateID: g.ID,
		EventType: "mcp_grant." + eventType, Payload: payload, CreatedAt: r.now().UTC()}
	if err = event.Validate(); err != nil {
		return err
	}
	if err = insertJournal(ctx, tx, event); err != nil {
		return err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return err
	}
	return commit(tx)
}
