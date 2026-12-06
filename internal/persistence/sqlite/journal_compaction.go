package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"strings"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

type JournalCompactionResult struct {
	Preview            bool   `json:"preview"`
	TotalEvents        int64  `json:"total_events"`
	HeartbeatEvents    int64  `json:"heartbeat_events"`
	RemovableEvents    int64  `json:"removable_events"`
	DeletedEvents      int64  `json:"deleted_events"`
	LatestSequence     int64  `json:"latest_sequence"`
	NonHeartbeatSHA256 string `json:"non_heartbeat_sha256"`
	Vacuumed           bool   `json:"vacuumed"`
}

type compactWorker struct {
	actor, agent, organization string
	backends                   map[string]bool
	registered                 bool
}
type compactAnchor struct {
	sequence int64
	state    string
	at       time.Time
	interior bool
}

// CompactJournal accepts only a repository opened by OpenJournalMaintenance.
// The old official heartbeat protocol records successful guarded transactions:
// instance/generation/fencing and unexpired lease checks precede all writes;
// changed network acknowledgements emit their own event in the same transaction.
// We preserve every non-heartbeat as a global barrier and both ends of every
// equal-state run. The 30s interval is ONLY an extra conservative filter, never
// evidence that a historical lease had a particular duration.
func (r *Repository) CompactJournal(ctx context.Context, confirm, vacuum bool) (*JournalCompactionResult, error) {
	if !r.journalMaintenance {
		return nil, fmt.Errorf("exclusive journal maintenance repository required")
	}
	if vacuum && !confirm {
		return nil, fmt.Errorf("vacuum requires confirm")
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result := &JournalCompactionResult{Preview: !confirm}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM event_journal`).Scan(&result.LatestSequence); err != nil {
		return nil, err
	}
	workers := map[string]*compactWorker{}
	rows, err := tx.QueryContext(ctx, `SELECT w.worker_instance_id,w.authenticated_principal,w.agent_id,a.organization_id FROM worker_instances w JOIN agents a ON a.agent_id=w.agent_id WHERE generation>0`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, actor, agent, organization string
		if err = rows.Scan(&id, &actor, &agent, &organization); err != nil {
			rows.Close()
			return nil, err
		}
		workers[id] = &compactWorker{actor: actor, agent: agent, organization: organization, backends: map[string]bool{}}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT worker_instance_id,backend_id FROM runtime_backend_registrations`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, backend string
		if err = rows.Scan(&id, &backend); err != nil {
			rows.Close()
			return nil, err
		}
		if w := workers[id]; w != nil {
			w.backends[backend] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `CREATE TEMP TABLE compact_journal_candidates(sequence INTEGER PRIMARY KEY)`); err != nil {
		return nil, err
	}
	anchors := map[string]compactAnchor{}
	candidates := make([]int64, 0, 500)
	flush := func() error {
		if len(candidates) == 0 {
			return nil
		}
		marks := make([]string, len(candidates))
		args := make([]any, len(candidates))
		for i, n := range candidates {
			marks[i] = "(?)"
			args[i] = n
		}
		_, e := tx.ExecContext(ctx, `INSERT INTO compact_journal_candidates VALUES `+strings.Join(marks, ","), args...)
		candidates = candidates[:0]
		return e
	}
	rows, err = tx.QueryContext(ctx, `SELECT sequence,event_id,organization_id,aggregate_type,aggregate_id,event_type,actor_principal_id,payload_json,created_at FROM event_journal ORDER BY sequence`)
	if err != nil {
		return nil, err
	}
	nonHeartbeat := sha256.New()
	for rows.Next() {
		var seq int64
		var id, kind, aggregate, eventType, actor, payload, created string
		var org sql.NullString
		if err = rows.Scan(&seq, &id, &org, &kind, &aggregate, &eventType, &actor, &payload, &created); err != nil {
			break
		}
		result.TotalEvents++
		if kind != "worker_instance" || eventType != "worker.heartbeat" {
			hashJournalRow(nonHeartbeat, seq, id, org, kind, aggregate, eventType, actor, payload, created)
			clear(anchors)
			if kind == "worker_instance" && eventType == "worker.registered" {
				if w := workers[aggregate]; w != nil && w.actor == actor {
					var p struct {
						AgentID string `json:"agent_id"`
					}
					if json.Unmarshal([]byte(payload), &p) == nil && p.AgentID == w.agent {
						w.registered = true
					}
				}
			}
			continue
		}
		result.HeartbeatEvents++
		w := workers[aggregate]
		state, valid := legacyHeartbeatState(payload, w)
		at, timeErr := time.Parse(time.RFC3339Nano, created)
		if !valid || w.actor != actor || org.Valid && org.String != w.organization || !w.registered || timeErr != nil || at.IsZero() {
			clear(anchors)
			continue
		}
		previous, exists := anchors[aggregate]
		consecutive := exists && previous.state == state && at.After(previous.at) && at.Sub(previous.at) < 30*time.Second
		if consecutive && previous.interior && previous.sequence != result.LatestSequence {
			candidates = append(candidates, previous.sequence)
			result.RemovableEvents++
			if len(candidates) == cap(candidates) {
				if err = flush(); err != nil {
					break
				}
			}
		}
		anchors[aggregate] = compactAnchor{sequence: seq, state: state, at: at, interior: consecutive}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err = flush(); err != nil {
		return nil, err
	}
	result.NonHeartbeatSHA256 = hex.EncodeToString(nonHeartbeat.Sum(nil))
	if !confirm {
		return result, nil
	}
	// Capture and restore the exact append-only trigger definition within the
	// delete transaction. Failure (including injected faults) rolls back DDL too.
	var trigger string
	if err = tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='trigger' AND name='event_journal_reject_delete'`).Scan(&trigger); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DROP TRIGGER event_journal_reject_delete`); err != nil {
		return nil, err
	}
	deleted, err := tx.ExecContext(ctx, `DELETE FROM event_journal WHERE sequence IN (SELECT sequence FROM compact_journal_candidates) AND sequence<>?`, result.LatestSequence)
	if err != nil {
		return nil, err
	}
	if result.DeletedEvents, err = deleted.RowsAffected(); err != nil {
		return nil, err
	}
	if result.DeletedEvents != result.RemovableEvents {
		return nil, fmt.Errorf("compaction row count mismatch")
	}
	if _, err = tx.ExecContext(ctx, trigger); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DROP TABLE compact_journal_candidates`); err != nil {
		return nil, err
	}
	var latest int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM event_journal`).Scan(&latest); err != nil {
		return nil, err
	}
	if latest != result.LatestSequence {
		return nil, fmt.Errorf("compaction changed journal high watermark")
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return nil, err
	}
	if err = commit(tx); err != nil {
		return nil, err
	}
	if vacuum {
		// Exclusive locking mode and the lifecycle lock remain held across commit,
		// checkpoint and vacuum, so no daemon can enter the gap between operations.
		var busy, log, checkpointed int
		if err = r.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &checkpointed); err != nil || busy != 0 {
			return result, fmt.Errorf("compaction committed; checkpoint failed: busy=%d error=%v", busy, err)
		}
		if _, err = r.db.ExecContext(ctx, `VACUUM`); err != nil {
			return result, fmt.Errorf("compaction committed; vacuum failed: %w", err)
		}
		if err = r.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &checkpointed); err != nil || busy != 0 {
			return result, fmt.Errorf("compaction committed; final checkpoint failed: busy=%d error=%v", busy, err)
		}
		result.Vacuumed = true
	}
	return result, nil
}

// Reject duplicate keys as well as unknown/missing fields. Canonicalization
// changes only the comparison key; persisted event bytes are never rewritten.
func strictObject(raw string) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(strings.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	result := map[string]json.RawMessage{}
	for d.More() {
		tok, err = d.Token()
		if err != nil {
			return nil, false
		}
		key, ok := tok.(string)
		if !ok {
			return nil, false
		}
		if _, seen := result[key]; seen {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		result[key] = value
	}
	tok, err = d.Token()
	if err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, false
	}
	return result, true
}
func legacyHeartbeatState(payload string, w *compactWorker) (string, bool) {
	if w == nil || len(w.backends) == 0 {
		return "", false
	}
	obj, ok := strictObject(payload)
	if !ok || len(obj) != 2 || obj["status"] == nil || obj["backend_health"] == nil {
		return "", false
	}
	var status domain.WorkerStatus
	if json.Unmarshal(obj["status"], &status) != nil || (status != domain.WorkerStatusOnline && status != domain.WorkerStatusDegraded && status != domain.WorkerStatusDraining) {
		return "", false
	}
	health, ok := strictObject(string(obj["backend_health"]))
	if !ok || len(health) != len(w.backends) {
		return "", false
	}
	normalized := map[string]openruntime.BackendHealth{}
	for backend, value := range health {
		var h openruntime.BackendHealth
		if !w.backends[backend] || json.Unmarshal(value, &h) != nil || !h.Valid() {
			return "", false
		}
		normalized[backend] = h
	}
	encoded, _ := json.Marshal(normalized)
	return string(status) + ":" + string(encoded), true
}
func hashJournalRow(h hash.Hash, seq int64, id string, org sql.NullString, fields ...string) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%d:%t:", seq, org.Valid)
	for _, s := range append([]string{id, org.String}, fields...) {
		fmt.Fprintf(&b, "%d:", len(s))
		b.WriteString(s)
	}
	h.Write(b.Bytes())
}
