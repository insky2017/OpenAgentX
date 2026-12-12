package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"openagentx/internal/domain"
)

const (
	MCPAccessLifetime  = 15 * time.Minute
	MCPRefreshLifetime = 30 * 24 * time.Hour
)

type MCPOAuthExchange struct {
	ClientID, Resource                  string
	CodeDigest, RedirectURI, Challenge  string
	RefreshDigest                       string
	NextAccessDigest, NextRefreshDigest string
}

// Serialized with BOTH consent and revocation by the repository's immediate
// transaction. A failed exchange must never consume a usable credential.
func (r *Repository) ExchangeMCPOAuth(ctx context.Context, x MCPOAuthExchange) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := r.now().UTC()
	if x.NextAccessDigest == "" || (x.CodeDigest == "") == (x.RefreshDigest == "") {
		return domain.ErrUnauthorized
	}
	var g domain.MCPGrant
	event := "exchanged"
	if x.CodeDigest != "" {
		g, err = readMCPGrant(ctx, tx, ` AND g.resource=? AND g.client_id=? AND g.code_digest=? AND g.code_expires>?
			AND g.challenge=? AND g.redirect_uri=?`, x.Resource, x.ClientID, x.CodeDigest, now.Unix(), x.Challenge, x.RedirectURI)
	} else {
		event = "refreshed"
		g, err = readMCPGrant(ctx, tx, ` AND g.resource=? AND g.client_id=? AND g.refresh_digest=? AND g.refresh_expires>?`,
			x.Resource, x.ClientID, x.RefreshDigest, now.Unix())
		if errors.Is(err, domain.ErrUnauthorized) {
			// RFC 9700 §4.14.2. A spent refresh token cannot identify which
			// presenter is legitimate. Invalidate further renewal for this grant.
			used, e := readMCPGrant(ctx, tx, ` AND g.resource=? AND g.client_id=? AND g.refresh_expires>?
				AND g.grant_id=(SELECT grant_id FROM mcp_oauth_spent WHERE refresh_digest=?)`, x.Resource, x.ClientID, now.Unix(), x.RefreshDigest)
			if e != nil {
				return e
			}
			// Keep the current digest addressable by /revoke. Otherwise a
			// concurrent revoke using the winning response can become a no-op.
			if _, e = tx.ExecContext(ctx, `UPDATE mcp_oauth_grants SET refresh_expires=0 WHERE grant_id=?`, used.ID); e != nil {
				return e
			}
			if e = r.finishMCPOAuth(ctx, tx, used, "refresh_replayed"); e != nil {
				return e
			}
			return domain.ErrUnauthorized
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO mcp_oauth_spent(refresh_digest,access_digest,grant_id)
				SELECT refresh_digest,access_digest,grant_id FROM mcp_oauth_grants WHERE grant_id=?`, g.ID)
		}
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_grants SET
		code_digest=NULL,code_expires=NULL,challenge=NULL,access_digest=?,access_expires=?,
		refresh_digest=NULLIF(?,''),refresh_expires=?
		WHERE grant_id=? AND revoked_at IS NULL AND EXISTS (
			SELECT 1 FROM mcp_oauth_clients c WHERE c.client_id=? AND c.allow_refresh=?)`,
		x.NextAccessDigest, now.Add(MCPAccessLifetime).Unix(), x.NextRefreshDigest, now.Add(MCPRefreshLifetime).Unix(),
		g.ID, g.ClientID, x.NextRefreshDigest != "")
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return domain.ErrUnauthorized
	}
	return r.finishMCPOAuth(ctx, tx, g, event)
}

func (r *Repository) RevokeMCPOAuthToken(ctx context.Context, resource, clientID, tokenDigest string) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A revocation racing a successful rotation must still find the grant
	// belonging to the old token. Never use an unauthenticated client hint.
	return r.revokeMCPOAuth(ctx, tx, `resource=? AND client_id=? AND (access_digest=? OR refresh_digest=? OR
		grant_id IN (SELECT grant_id FROM mcp_oauth_spent WHERE refresh_digest=? OR access_digest=?))`,
		resource, clientID, tokenDigest, tokenDigest, tokenDigest, tokenDigest)
}

func (r *Repository) revokeMCPOAuth(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	var g domain.MCPGrant
	err := tx.QueryRowContext(ctx, `SELECT grant_id,client_id,principal_id,organization_id FROM mcp_oauth_grants
		WHERE revoked_at IS NULL AND `+where, args...).Scan(&g.ID, &g.ClientID, &g.PrincipalID, &g.OrganizationID)
	if errors.Is(err, sql.ErrNoRows) {
		return commit(tx)
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE mcp_oauth_grants SET revoked_at=?,code_digest=NULL,access_digest=NULL,refresh_digest=NULL WHERE grant_id=?`, r.now().Unix(), g.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM mcp_oauth_spent WHERE grant_id=?`, g.ID); err != nil {
		return err
	}
	return r.finishMCPOAuth(ctx, tx, g, "revoked")
}
