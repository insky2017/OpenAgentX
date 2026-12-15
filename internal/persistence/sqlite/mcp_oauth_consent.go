package sqlite

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"

	"openagentx/internal/domain"
)

// OAuth consent forms have their own single-use CSRF nonces, so opening a
// consent tab never rotates the console's Web-session CSRF token.
type MCPOAuthForm struct {
	SessionDigest, UserID, PrincipalID, Digest string
}

func (r *Repository) NewMCPOAuthForm(ctx context.Context, digest string) (string, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var organization string
	if err = tx.QueryRowContext(ctx, `SELECT name FROM organizations WHERE organization_id='default' AND status='active'`).Scan(&organization); err != nil {
		return "", err
	}
	now := r.now().Unix()
	if _, err = tx.ExecContext(ctx, `DELETE FROM mcp_oauth_forms WHERE expires<=?`, now); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO mcp_oauth_forms(digest,expires) VALUES(?,?)`, digest, now+600); err != nil {
		return "", err
	}
	return organization, commit(tx)
}

func consumeMCPForm(ctx context.Context, tx *sql.Tx, form MCPOAuthForm, now time.Time) error {
	s, err := getWebSession(ctx, tx, form.SessionDigest)
	if err != nil || s.WebUserID != form.UserID || s.RevokedAt != nil || !now.Before(s.IdleExpiresAt) || !now.Before(s.AbsoluteExpiresAt) {
		return domain.ErrUnauthorized
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM mcp_oauth_forms WHERE digest=? AND expires>? AND EXISTS (
		SELECT 1 FROM web_users u JOIN principals p ON p.principal_id=u.principal_id
		JOIN organizations o ON o.organization_id='default'
		WHERE u.web_user_id=? AND u.principal_id=? AND `+mcpOAuthAccount+`)`, form.Digest, now.Unix(), form.UserID, form.PrincipalID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return domain.ErrUnauthorized
	}
	return nil
}

type MCPOAuthConsent struct {
	Form                                                   MCPOAuthForm
	ClientID, Resource, RedirectURI, Challenge, CodeDigest string
}

func (r *Repository) DecideMCPOAuth(ctx context.Context, c MCPOAuthConsent, allow bool) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := r.now().UTC()
	if err = consumeMCPForm(ctx, tx, c.Form, now); err != nil {
		return err
	}
	g := domain.MCPGrant{ID: "grant-" + uuid.NewString(), ClientID: c.ClientID, PrincipalID: c.Form.PrincipalID, OrganizationID: "default"}
	if !allow {
		return r.finishMCPOAuth(ctx, tx, g, "denied")
	}
	if c.CodeDigest == "" || c.Challenge == "" {
		return domain.ErrUnauthorized
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO mcp_oauth_grants
		(grant_id,client_id,web_user_id,principal_id,organization_id,resource,scope,created_at,redirect_uri,challenge,code_digest,code_expires)
		SELECT ?,?,?,?,?,resource,'oax.full',?,?,?,?,? FROM mcp_oauth_resource
		WHERE resource=? AND EXISTS(SELECT 1 FROM mcp_oauth_clients c,json_each(c.redirects) d WHERE c.client_id=? AND d.value=?)`,
		g.ID, g.ClientID, c.Form.UserID, g.PrincipalID, g.OrganizationID, formatTime(now), c.RedirectURI, c.Challenge, c.CodeDigest, now.Unix()+120,
		c.Resource, g.ClientID, c.RedirectURI)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return domain.ErrUnauthorized
	}
	return r.finishMCPOAuth(ctx, tx, g, "authorized")
}

type MCPAuthorization struct {
	ID, ClientID, Name, RedirectURI string
	CreatedAt                       time.Time
}

func (r *Repository) MCPAuthorizations(ctx context.Context, userID, resource string) ([]MCPAuthorization, error) {
	rows, err := r.readDB().QueryContext(ctx, `SELECT g.grant_id,g.client_id,c.name,g.redirect_uri,g.created_at
		FROM mcp_oauth_grants g JOIN mcp_oauth_clients c ON c.client_id=g.client_id
		WHERE g.web_user_id=? AND g.resource=? AND g.revoked_at IS NULL AND
		(g.access_digest IS NOT NULL OR g.code_expires>?) ORDER BY g.created_at DESC,g.rowid DESC`, userID, resource, r.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []MCPAuthorization
	for rows.Next() {
		var g MCPAuthorization
		var created string
		if err = rows.Scan(&g.ID, &g.ClientID, &g.Name, &g.RedirectURI, &created); err != nil {
			return nil, err
		}
		g.CreatedAt, err = parseTime(created)
		if err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

func (r *Repository) RevokeMCPAuthorization(ctx context.Context, form MCPOAuthForm, resource, grantID string) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = consumeMCPForm(ctx, tx, form, r.now().UTC()); err != nil {
		return err
	}
	return r.revokeMCPOAuth(ctx, tx, `web_user_id=? AND principal_id=? AND grant_id=? AND resource=?`, form.UserID, form.PrincipalID, grantID, resource)
}
