package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func (r *Repository) CreateProxyProfile(ctx context.Context, profile *domain.ProxyProfile) error {
	if profile == nil {
		return domain.ErrInvalidInput("network profile is required")
	}
	if err := profile.Validate(); err != nil {
		return err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO network_profiles(profile_id, version, status, mode, host, port, config_file, secret_ref, created_by, created_at, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, profile.ID, profile.Version, profile.Status, profile.Mode, profile.Host, profile.Port, nullableString(valueOrNil(profile.ConfigFile)), nullableString(valueOrNil(profile.SecretRef)), profile.CreatedBy, formatTime(profile.CreatedAt), formatTime(profile.UpdatedAt))
	if err != nil {
		return fmt.Errorf("create network profile: %w", err)
	}
	return commit(tx)
}

func (r *Repository) GetProxyProfile(ctx context.Context, id string, version int64) (*domain.ProxyProfile, error) {
	query := `SELECT profile_id, version, status, mode, host, port, config_file, secret_ref, created_by, created_at, updated_at FROM network_profiles WHERE profile_id=?`
	args := []any{id}
	if version > 0 {
		query += " AND version=?"
		args = append(args, version)
	} else {
		query += " ORDER BY version DESC LIMIT 1"
	}
	var p domain.ProxyProfile
	var configFile, secretRef, createdAt, updatedAt sql.NullString
	err := r.readDB().QueryRowContext(ctx, query, args...).Scan(&p.ID, &p.Version, &p.Status, &p.Mode, &p.Host, &p.Port, &configFile, &secretRef, &p.CreatedBy, &createdAt, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get network profile: %w", err)
	}
	p.ConfigFile, p.SecretRef = configFile.String, secretRef.String
	p.CreatedAt, err = parseTime(createdAt.String)
	if err != nil {
		return nil, err
	}
	p.UpdatedAt, err = parseTime(updatedAt.String)
	if err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *Repository) ListProxyProfiles(ctx context.Context, limit int) ([]domain.ProxyProfile, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := r.readDB().QueryContext(ctx, `SELECT p.profile_id, p.version, p.status, p.mode, p.host, p.port, p.config_file, p.secret_ref, p.created_by, p.created_at, p.updated_at FROM network_profiles p JOIN (SELECT profile_id, MAX(version) version FROM network_profiles GROUP BY profile_id) latest ON latest.profile_id=p.profile_id AND latest.version=p.version ORDER BY p.profile_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := make([]domain.ProxyProfile, 0)
	for rows.Next() {
		var p domain.ProxyProfile
		var configFile, secretRef, createdAt, updatedAt sql.NullString
		if err := rows.Scan(&p.ID, &p.Version, &p.Status, &p.Mode, &p.Host, &p.Port, &configFile, &secretRef, &p.CreatedBy, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		p.ConfigFile, p.SecretRef = configFile.String, secretRef.String
		p.CreatedAt, err = parseTime(createdAt.String)
		if err != nil {
			return nil, err
		}
		p.UpdatedAt, err = parseTime(updatedAt.String)
		if err != nil {
			return nil, err
		}
		if err := p.Validate(); err != nil {
			return nil, err
		}
		profiles = append(profiles, p)
	}
	return profiles, rows.Err()
}

func (r *Repository) PublishProxyProfile(ctx context.Context, id string, expectedVersion int64, actor string, now time.Time) (*domain.ProxyProfile, error) {
	if expectedVersion <= 0 {
		return nil, domain.ErrInvalidInput("expected profile version must be positive")
	}
	if err := domain.ValidateOpaqueID("profile actor", actor); err != nil {
		return nil, err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var p domain.ProxyProfile
	var configFile, secretRef, createdAt, updatedAt string
	err = tx.QueryRowContext(ctx, `SELECT profile_id, version, status, mode, host, port, COALESCE(config_file,''), COALESCE(secret_ref,''), created_by, created_at, updated_at FROM network_profiles WHERE profile_id=? AND version=?`, id, expectedVersion).Scan(&p.ID, &p.Version, &p.Status, &p.Mode, &p.Host, &p.Port, &configFile, &secretRef, &p.CreatedBy, &createdAt, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, domain.ErrConflict("network profile version is stale")
	}
	if err != nil {
		return nil, err
	}
	if p.Status == domain.NetworkProfilePublished {
		return nil, domain.ErrConflict("network profile is already published")
	}
	p.Version++
	p.Status = domain.NetworkProfilePublished
	p.CreatedBy = actor
	p.ConfigFile, p.SecretRef = configFile, secretRef
	p.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return nil, err
	}
	p.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return nil, err
	}
	p.UpdatedAt = now.UTC()
	if err := p.Validate(); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO network_profiles(profile_id, version, status, mode, host, port, config_file, secret_ref, created_by, created_at, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.ID, p.Version, p.Status, p.Mode, p.Host, p.Port, nullableString(valueOrNil(p.ConfigFile)), nullableString(valueOrNil(p.SecretRef)), p.CreatedBy, formatTime(p.CreatedAt), formatTime(p.UpdatedAt))
	if err != nil {
		return nil, err
	}
	if err := commit(tx); err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *Repository) BindNetworkProfile(ctx context.Context, binding *domain.NetworkBinding, expectedVersion int64) error {
	if binding == nil {
		return domain.ErrInvalidInput("network binding is required")
	}
	if expectedVersion == 0 {
		if binding.Version == 0 {
			binding.Version = 1
		}
		if binding.DesiredStatus == "" {
			binding.DesiredStatus = "pending"
		}
	}
	if binding.Mode == "" {
		binding.Mode = domain.NetworkNamedProfile
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM network_profiles WHERE profile_id=? AND version=?`, binding.ProfileID, binding.ProfileVersion).Scan(&status); err == sql.ErrNoRows {
		return domain.ErrNotFound
	} else if err != nil {
		return err
	}
	if status != string(domain.NetworkProfilePublished) {
		return domain.ErrConflict("only published network profiles can be bound")
	}
	if expectedVersion == 0 {
		binding.Version = 1
		_, err = tx.ExecContext(ctx, `INSERT INTO network_profile_bindings(agent_id, backend_id, mode, profile_id, profile_version, version, desired_status, updated_at) VALUES(?, ?, 'named_profile', ?, ?, ?, ?, ?)`, binding.AgentID, binding.BackendID, binding.ProfileID, binding.ProfileVersion, binding.Version, "pending", formatTime(binding.UpdatedAt))
	} else {
		binding.Version = expectedVersion + 1
		result, execErr := tx.ExecContext(ctx, `UPDATE network_profile_bindings SET mode='named_profile',profile_id=?,profile_version=?,policy_version=NULL,test_id=NULL,version=?,desired_status='pending',diagnostic=NULL,updated_at=? WHERE agent_id=? AND backend_id=? AND version=?`, binding.ProfileID, binding.ProfileVersion, binding.Version, formatTime(binding.UpdatedAt), binding.AgentID, binding.BackendID, expectedVersion)
		if execErr == nil {
			var count int64
			count, execErr = result.RowsAffected()
			if count != 1 {
				execErr = domain.ErrConflict("network binding version is stale")
			}
		}
		err = execErr
	}
	if err != nil {
		return fmt.Errorf("bind network profile: %w", err)
	}
	return commit(tx)
}

func (r *Repository) ListNetworkBindings(ctx context.Context, agentID string) ([]domain.NetworkBinding, error) {
	return listNetworkBindings(ctx, r.readDB(), agentID)
}

func getNetworkBindingWithQueryer(ctx context.Context, queryer networkBindingQueryer, agentID, backendID string) (*domain.NetworkBinding, error) {
	bindings, err := listNetworkBindings(ctx, queryer, agentID)
	if err != nil {
		return nil, err
	}
	for i := range bindings {
		if bindings[i].BackendID == backendID {
			return &bindings[i], nil
		}
	}
	return nil, domain.ErrNotFound
}

func (r *Repository) ListWorkerNetworkBindings(ctx context.Context, guard domain.WorkerWriteGuard) ([]domain.NetworkBinding, error) {
	tx, err := r.beginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	credential, err := r.loadGuardedWorker(ctx, tx, &guard)
	if err != nil {
		return nil, err
	}
	bindings, err := listNetworkBindings(ctx, tx, guard.AgentID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT backend_id, descriptor_json FROM runtime_backend_registrations WHERE worker_instance_id=?`, guard.WorkerInstanceID)
	if err != nil {
		return nil, fmt.Errorf("list Worker network-capable Backends: %w", err)
	}
	capable := make(map[string]bool)
	for rows.Next() {
		var backendID, descriptorJSON string
		if err := rows.Scan(&backendID, &descriptorJSON); err != nil {
			rows.Close()
			return nil, err
		}
		var descriptor openruntime.AdapterDescriptor
		if err := json.Unmarshal([]byte(descriptorJSON), &descriptor); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode Worker network-capable Backend: %w", err)
		}
		for _, mode := range descriptor.NetworkModes {
			if mode == string(domain.NetworkNamedProfile) || mode == string(domain.NetworkInherit) {
				capable[backendID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	result := make([]domain.NetworkBinding, 0, len(bindings))
	for _, binding := range bindings {
		if capable[binding.BackendID] && inheritBindingEligible(ctx, tx, credential.Worker, binding) {
			result = append(result, binding)
			continue
		}
		if capable[binding.BackendID] && binding.Mode == domain.NetworkInherit {
			stage, err := recoveryOffer(ctx, tx, credential.Worker, guard, binding)
			if err != nil {
				return nil, err
			}
			if stage != "" {
				binding.RecoveryStage = stage
				if stage == domain.InheritProbe {
					binding.InheritPolicy.InheritEvidence = ""
				}
				result = append(result, binding)
			}
			continue
		}
		// Manifest-backed bindings are delivered through immutable network
		// work items together with their transient secret payload. The legacy
		// heartbeat path cannot safely materialize them.
		if capable[binding.BackendID] && binding.Profile != nil && binding.Profile.ManifestDigest == "" {
			result = append(result, binding)
		}
	}
	return result, nil
}

type networkBindingQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func listNetworkBindings(ctx context.Context, queryer networkBindingQueryer, agentID string) ([]domain.NetworkBinding, error) {
	rows, err := queryer.QueryContext(ctx, `SELECT b.agent_id,b.backend_id,b.mode,COALESCE(b.profile_id,''),COALESCE(b.profile_version,0),COALESCE(b.policy_version,0),COALESCE(b.test_id,''),b.version,b.desired_status,
		COALESCE(b.applied_worker_id,''),COALESCE(b.applied_generation,0),COALESCE(b.applied_mode,''),COALESCE(b.applied_profile_id,''),COALESCE(b.applied_profile_version,0),COALESCE(b.applied_policy_version,0),COALESCE(b.applied_binding_revision,0),
		COALESCE(b.diagnostic,''),COALESCE(b.manifest_digest,''),COALESCE(b.runtime_identity_json,''),b.updated_at,
		p.status,p.mode,p.host,p.port,COALESCE(p.config_file,''),COALESCE(b.secret_version,p.secret_ref,''),COALESCE(p.direct_ips_json,'[]'),p.created_by,p.created_at,p.updated_at,COALESCE(previous.network_json,'')
		FROM network_profile_bindings b LEFT JOIN network_profiles p ON p.profile_id=b.profile_id AND p.version=b.profile_version
		LEFT JOIN runtime_backend_registrations previous ON previous.worker_instance_id=b.applied_worker_id AND previous.backend_id=b.backend_id
		WHERE (?='' OR b.agent_id=?) ORDER BY b.agent_id,b.backend_id`, agentID, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.NetworkBinding, 0)
	for rows.Next() {
		var b domain.NetworkBinding
		var updated, diagnostic, identityJSON, previousNetworkJSON string
		var profileStatus, profileMode, profileHost, profileConfig, profileSecret, profileCreatedBy, directJSON, profileCreated, profileUpdated sql.NullString
		var profilePort sql.NullInt64
		if err := rows.Scan(&b.AgentID, &b.BackendID, &b.Mode, &b.ProfileID, &b.ProfileVersion, &b.PolicyVersion, &b.TestID, &b.Version, &b.DesiredStatus,
			&b.AppliedWorkerID, &b.AppliedGeneration, &b.AppliedMode, &b.AppliedProfileID, &b.AppliedProfileVersion, &b.AppliedPolicyVersion, &b.AppliedBindingRevision,
			&diagnostic, &b.ManifestDigest, &identityJSON, &updated, &profileStatus, &profileMode, &profileHost, &profilePort, &profileConfig, &profileSecret, &directJSON, &profileCreatedBy, &profileCreated, &profileUpdated, &previousNetworkJSON); err != nil {
			return nil, err
		}
		b.UpdatedAt, err = parseTime(updated)
		if err != nil {
			return nil, err
		}
		if err := b.Validate(); err != nil {
			return nil, err
		}
		if identityJSON != "" && json.Unmarshal([]byte(identityJSON), &b.RuntimeIdentity) != nil {
			return nil, domain.ErrInvalidManifest
		}
		if b.Mode == domain.NetworkNamedProfile {
			if !profileStatus.Valid || !profileCreated.Valid || !profileUpdated.Valid {
				return nil, domain.ErrInvalidManifest
			}
			createdAt, parseErr := parseTime(profileCreated.String)
			if parseErr != nil {
				return nil, parseErr
			}
			profileUpdatedAt, parseErr := parseTime(profileUpdated.String)
			if parseErr != nil {
				return nil, parseErr
			}
			var direct []string
			if err := json.Unmarshal([]byte(directJSON.String), &direct); err != nil {
				return nil, domain.ErrInvalidManifest
			}
			b.Profile = &domain.ProxyProfile{ID: b.ProfileID, Version: b.ProfileVersion, Status: domain.NetworkProfileStatus(profileStatus.String), Mode: profileMode.String, Host: profileHost.String, Port: int(profilePort.Int64), ConfigFile: profileConfig.String, SecretRef: profileSecret.String, DirectIPs: direct, ManifestDigest: b.ManifestDigest, RuntimeIdentity: b.RuntimeIdentity, CreatedBy: profileCreatedBy.String, CreatedAt: createdAt, UpdatedAt: profileUpdatedAt}
		}
		if b.Mode == domain.NetworkInherit && b.DesiredStatus == "applied" && b.AppliedMode == b.Mode && b.AppliedBindingRevision == b.Version && b.AppliedPolicyVersion == b.PolicyVersion {
			var previous domain.NetworkPolicy
			if json.Unmarshal([]byte(previousNetworkJSON), &previous) == nil && previous.Validate() == nil && previous.InheritEvidence != "" && previous.Mode == b.Mode && previous.PolicyVersion == b.PolicyVersion && previous.BindingRevision == b.Version && previous.ManifestDigest == b.ManifestDigest && previous.RuntimeIdentity == b.RuntimeIdentity {
				b.InheritPolicy = &previous
			}
		}
		b.Diagnostic = diagnostic
		if b.Profile != nil {
			if err := b.Profile.Validate(); err != nil {
				return nil, err
			}
		}
		result = append(result, b)
	}
	return result, rows.Err()
}

func valueOrNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
