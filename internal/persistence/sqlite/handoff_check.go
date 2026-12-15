package sqlite

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"openagentx/internal/domain"
)

// PreparedHandoff binds the local owner's confirmation to the installation,
// immutable preparation snapshot and exact original thread. The journal stores
// only fingerprints. Session publication continues to use the Worker protocol.
type PreparedHandoff struct {
	InstallationID, OwnerID, AgentID, ThreadID, InputDigest string
	// Never persisted in an event or returned by the preview.
	WebSessionDigest, WebCSRFDigest string    `json:"-"`
	OwnerPasswordSetAt              time.Time `json:"-"`
}

func (h PreparedHandoff) threadDigest() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(h.ThreadID)))
}

func (r *Repository) CheckPreparedHandoff(ctx context.Context, h PreparedHandoff, registered bool) error {
	return checkPreparedHandoff(ctx, r.db, h, registered, r.now())
}

func checkPreparedHandoff(ctx context.Context, q sessionQuery, h PreparedHandoff, registered bool, now time.Time) error {
	if h.InstallationID == "" || h.OwnerID == "" || h.AgentID == "" || h.ThreadID == "" || len(h.InputDigest) != 64 {
		return domain.ErrInvalidInput("incomplete handoff identity")
	}
	if h.WebSessionDigest != "" || h.WebCSRFDigest != "" {
		// Repeat this check under the registration write lock. An intervening
		// logout, password reset or CSRF rotation invalidates the preview.
		session, err := getWebSession(ctx, q, h.WebSessionDigest)
		if err != nil || session.RevokedAt != nil || session.WebUserID != h.OwnerID ||
			h.WebCSRFDigest == "" || session.CSRFDigest != h.WebCSRFDigest ||
			!now.Before(session.IdleExpiresAt) || !now.Before(session.AbsoluteExpiresAt) {
			return domain.ErrUnauthorized
		}
	}
	var installation string
	var exists, same, conflict bool
	err := q.QueryRowContext(ctx, `SELECT installation_id,
        EXISTS (SELECT 1 FROM agents WHERE agent_id=?1),
        EXISTS (SELECT 1 FROM event_journal WHERE aggregate_type='agent' AND aggregate_id=?1 AND event_type='agent.created'
            AND json_extract(payload_json,'$.handoff_digest')=?3 AND json_extract(payload_json,'$.handoff_thread_digest')=?4),
        EXISTS (SELECT 1 FROM agent_sessions WHERE (agent_id<>?1 AND provider_session_id=?2)
              OR (agent_id=?1 AND (pending_task_id IS NOT NULL OR provider_session_id<>?2))
            UNION ALL SELECT 1 FROM session_bindings WHERE state='active' AND agent_id<>?1 AND provider_session_id=?2
            UNION ALL SELECT 1 FROM external_session_bindings WHERE state='active' AND (thread_id=?2 OR agent_id=?1)
            UNION ALL SELECT 1 FROM event_journal e JOIN agents a ON e.aggregate_id=a.agent_id
              WHERE e.aggregate_type='agent' AND e.event_type='agent.created' AND a.agent_id<>?1
                AND json_extract(e.payload_json,'$.handoff_thread_digest')=?4)
        FROM installation_metadata WHERE singleton=1`, h.AgentID, h.ThreadID, h.InputDigest, h.threadDigest()).Scan(&installation, &exists, &same, &conflict)
	if err != nil {
		return err
	}
	if installation != h.InstallationID || exists != registered || registered != same || conflict {
		return domain.ErrConflict("handoff installation, registration or session ownership changed")
	}
	return nil
}

func (r *Repository) ApplyPreparedHandoff(ctx context.Context, h PreparedHandoff, principal *domain.Principal, agent *domain.AgentIdentity, profile *domain.AgentProfileRecord, events []*domain.JournalEvent) (bool, error) {
	if agent == nil || h.AgentID != agent.ID || h.OwnerID == "" {
		return false, domain.ErrInvalidInput("handoff identity mismatch")
	}
	return r.applyAgent(ctx, principal, agent, profile, events, h.OwnerID, &h)
}
