package web

import (
	"context"
	"sync"
	"time"

	"openagentx/internal/domain"
)

type SessionStore interface {
	CreateWebSession(context.Context, *domain.WebSessionRecord, time.Time) error
	GetWebSession(context.Context, string) (*domain.WebSessionRecord, error)
	RenewWebSession(context.Context, string, string, time.Time, time.Duration, time.Duration) (*domain.WebSessionRecord, bool, error)
	RotateWebSessionCSRF(context.Context, string, string, time.Time) error
	RevokeWebSession(context.Context, string, time.Time) error
}

type memorySessionStore struct {
	mu       sync.Mutex
	sessions map[string]domain.WebSessionRecord
}

func NewMemorySessionStore() SessionStore {
	return &memorySessionStore{sessions: make(map[string]domain.WebSessionRecord)}
}

func (s *memorySessionStore) CreateWebSession(_ context.Context, record *domain.WebSessionRecord, _ time.Time) error {
	if record == nil {
		return domain.ErrInvalidInput("Web Session is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.sessions[record.SessionDigest]; exists {
		return domain.ErrConflict("Web Session already exists")
	}
	s.sessions[record.SessionDigest] = *record
	return nil
}

func (s *memorySessionStore) GetWebSession(_ context.Context, digest string) (*domain.WebSessionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, exists := s.sessions[digest]
	if !exists {
		return nil, domain.ErrNotFound
	}
	return cloneSessionRecord(record), nil
}

func (s *memorySessionStore) RotateWebSessionCSRF(_ context.Context, digest, csrfDigest string, updatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, exists := s.sessions[digest]
	if !exists || record.RevokedAt != nil {
		return domain.ErrNotFound
	}
	if !updatedAt.Before(record.IdleExpiresAt) || !updatedAt.Before(record.AbsoluteExpiresAt) {
		return domain.ErrUnauthorized
	}
	record.CSRFDigest = csrfDigest
	s.sessions[digest] = record
	return nil
}

func (s *memorySessionStore) RevokeWebSession(_ context.Context, digest string, revokedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, exists := s.sessions[digest]
	if !exists {
		return nil
	}
	value := revokedAt.UTC()
	record.RevokedAt = &value
	s.sessions[digest] = record
	return nil
}

func cloneSessionRecord(record domain.WebSessionRecord) *domain.WebSessionRecord {
	if record.RevokedAt != nil {
		value := *record.RevokedAt
		record.RevokedAt = &value
	}
	return &record
}

func (s *memorySessionStore) RenewWebSession(_ context.Context, digest, csrf string, now time.Time, ttl, threshold time.Duration) (*domain.WebSessionRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.sessions[digest]
	if !ok || record.RevokedAt != nil || record.CSRFDigest != csrf || !now.Before(record.IdleExpiresAt) || !now.Before(record.AbsoluteExpiresAt) {
		return nil, false, domain.ErrUnauthorized
	}
	expiry := record.IdleExpiresAt
	if record.AbsoluteExpiresAt.Before(expiry) {
		expiry = record.AbsoluteExpiresAt
	}
	changed := expiry.Sub(now) < threshold
	if changed {
		next := now.Add(ttl)
		if next.After(record.IdleExpiresAt) {
			record.IdleExpiresAt = next
		}
		if next.After(record.AbsoluteExpiresAt) {
			record.AbsoluteExpiresAt = next
		}
		if now.After(record.LastActivityAt) {
			record.LastActivityAt = now
		}
		s.sessions[digest] = record
	}
	return cloneSessionRecord(record), changed, nil
}
