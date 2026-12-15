package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
	"openagentx/internal/domain"
)

const SessionLifetime = 14 * 24 * time.Hour
const RenewalThreshold = 12 * 24 * time.Hour
const DefaultMaxConcurrentLogins = 2

var ErrLoginBusy = errors.New("too many concurrent login attempts")

type Role string

const (
	RoleOwner    Role = "owner"
	RoleOperator Role = "operator"
	RoleViewer   Role = "viewer"
	RoleCaller   Role = "caller"
)

type User struct {
	ID, WebUserID, Username string
	Roles                   []Role
	PasswordDigest          string    `json:"-"`
	PasswordSetAt           time.Time `json:"-"`
}
type Session struct {
	IDDigest, token, CSRFDigest                           string
	User                                                  User
	CSRFToken                                             string
	CreatedAt, LastSeen, IdleExpiresAt, AbsoluteExpiresAt time.Time
	Revoked                                               bool
}
type Config struct {
	IdleTimeout, AbsoluteTimeout time.Duration
	Store                        SessionStore
	Now                          func() time.Time
	MaxConcurrentLogins          int
	VerifyPassword               func(encoded, password string) bool
}
type Manager struct {
	mu             sync.RWMutex
	users          map[string]User
	usersByWebID   map[string]User
	config         Config
	loginSlots     chan struct{}
	verifyPassword func(encoded, password string) bool
}

func NewManager(config Config) *Manager {
	if config.IdleTimeout <= 0 {
		config.IdleTimeout = SessionLifetime
	}
	if config.AbsoluteTimeout <= 0 {
		config.AbsoluteTimeout = SessionLifetime
	}
	if config.Store == nil {
		config.Store = NewMemorySessionStore()
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.MaxConcurrentLogins <= 0 {
		config.MaxConcurrentLogins = DefaultMaxConcurrentLogins
	}
	verify := config.VerifyPassword
	if verify == nil {
		verify = VerifyPassword
	}
	return &Manager{
		users:          make(map[string]User),
		usersByWebID:   make(map[string]User),
		config:         config,
		loginSlots:     make(chan struct{}, config.MaxConcurrentLogins),
		verifyPassword: verify,
	}
}

func HashPassword(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("password cannot be empty")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	sum := argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
	return "argon2id$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(sum), nil
}
func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 3 || parts[0] != "argon2id" {
		return false
	}
	salt, e1 := base64.RawStdEncoding.DecodeString(parts[1])
	want, e2 := base64.RawStdEncoding.DecodeString(parts[2])
	if e1 != nil || e2 != nil || len(salt) != 16 || len(want) != 32 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}
func (m *Manager) AddUser(user User) error {
	if strings.TrimSpace(user.ID) == "" || strings.TrimSpace(user.Username) == "" || user.PasswordDigest == "" {
		return fmt.Errorf("user identity and password digest are required")
	}
	if strings.TrimSpace(user.WebUserID) == "" {
		user.WebUserID = user.ID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[user.Username]; ok {
		return fmt.Errorf("user already exists")
	}
	if _, ok := m.usersByWebID[user.WebUserID]; ok {
		return fmt.Errorf("web user identity already exists")
	}
	m.users[user.Username] = user
	m.usersByWebID[user.WebUserID] = user
	return nil
}
func (m *Manager) Login(username, password string) (*Session, error) {
	select {
	case m.loginSlots <- struct{}{}:
		defer func() { <-m.loginSlots }()
	default:
		return nil, ErrLoginBusy
	}
	now := m.config.Now().UTC()
	user, ok := m.lookupUser(context.Background(), username, false)
	if !ok || !m.verifyPassword(user.PasswordDigest, password) {
		return nil, fmt.Errorf("invalid credentials")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	csrf := make([]byte, 32)
	if _, err := rand.Read(csrf); err != nil {
		return nil, err
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(id))
	csrfToken := base64.RawURLEncoding.EncodeToString(csrf)
	csrfDigest := sha256.Sum256([]byte(csrfToken))
	s := &Session{IDDigest: base64.RawURLEncoding.EncodeToString(digest[:]), token: id, User: user,
		CSRFToken: csrfToken, CSRFDigest: base64.RawURLEncoding.EncodeToString(csrfDigest[:]),
		CreatedAt: now, LastSeen: now, IdleExpiresAt: now.Add(m.config.IdleTimeout), AbsoluteExpiresAt: now.Add(m.config.AbsoluteTimeout)}
	record := &domain.WebSessionRecord{ID: s.IDDigest, WebUserID: user.WebUserID, SessionDigest: s.IDDigest,
		CSRFDigest: s.CSRFDigest, CreatedAt: s.CreatedAt, LastActivityAt: s.LastSeen,
		IdleExpiresAt: s.IdleExpiresAt, AbsoluteExpiresAt: s.AbsoluteExpiresAt}
	if err := m.config.Store.CreateWebSession(context.Background(), record, user.PasswordSetAt); err != nil {
		return nil, err
	}
	return s, nil
}

// Reauthenticate checks a sensitive action against the same account and
// concurrency budget as login. It never issues or extends a session.
func (m *Manager) Reauthenticate(s *Session, password string) error {
	select {
	case m.loginSlots <- struct{}{}:
		defer func() { <-m.loginSlots }()
	default:
		return ErrLoginBusy
	}
	if s == nil || password == "" || !m.verifyPassword(s.User.PasswordDigest, password) {
		return errors.New("invalid credentials")
	}
	return nil
}
func (m *Manager) Authenticate(r *http.Request) (*Session, error) {
	cookie, err := r.Cookie("openagentx_session")
	if err != nil {
		return nil, fmt.Errorf("unauthenticated")
	}
	sum := sha256.Sum256([]byte(cookie.Value))
	key := base64.RawURLEncoding.EncodeToString(sum[:])
	record, err := m.config.Store.GetWebSession(r.Context(), key)
	if err != nil {
		return nil, fmt.Errorf("session expired")
	}
	now := m.config.Now().UTC()
	if record.RevokedAt != nil || !now.Before(record.IdleExpiresAt) || !now.Before(record.AbsoluteExpiresAt) {
		return nil, fmt.Errorf("session expired")
	}
	user, ok := m.lookupUser(r.Context(), record.WebUserID, true)
	if !ok {
		return nil, fmt.Errorf("session user unavailable")
	}
	s := &Session{IDDigest: key, token: cookie.Value, User: user, CSRFDigest: record.CSRFDigest, CreatedAt: record.CreatedAt,
		LastSeen: record.LastActivityAt, IdleExpiresAt: record.IdleExpiresAt, AbsoluteExpiresAt: record.AbsoluteExpiresAt}
	return s, nil
}
func (m *Manager) RefreshCSRF(ctx context.Context, session *Session) error {
	if session == nil || session.IDDigest == "" {
		return fmt.Errorf("session is required")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(token))
	digestString := base64.RawURLEncoding.EncodeToString(digest[:])
	if err := m.config.Store.RotateWebSessionCSRF(ctx, session.IDDigest, digestString, m.config.Now().UTC()); err != nil {
		return err
	}
	session.CSRFToken = token
	session.CSRFDigest = digestString
	return nil
}
func (m *Manager) Revoke(ctx context.Context, session *Session) error {
	if session == nil {
		return nil
	}
	if err := m.config.Store.RevokeWebSession(ctx, session.IDDigest, m.config.Now().UTC()); err != nil {
		return err
	}
	session.Revoked = true
	return nil
}
func SetSessionCookie(response http.ResponseWriter, session *Session) {
	if session == nil || session.token == "" {
		return
	}
	http.SetCookie(response, &http.Cookie{Name: "openagentx_session", Value: session.token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: session.AbsoluteExpiresAt})
}
func RequireRole(session *Session, role Role) error {
	if session == nil {
		return fmt.Errorf("unauthenticated")
	}
	for _, candidate := range session.User.Roles {
		if candidate == role || candidate == RoleOwner {
			return nil
		}
	}
	return fmt.Errorf("forbidden")
}
func ValidateCSRF(session *Session, token string) error {
	if session == nil || token == "" || session.CSRFDigest == "" {
		return fmt.Errorf("invalid csrf token")
	}
	digest := sha256.Sum256([]byte(token))
	encoded := base64.RawURLEncoding.EncodeToString(digest[:])
	if subtle.ConstantTimeCompare([]byte(session.CSRFDigest), []byte(encoded)) != 1 {
		return fmt.Errorf("invalid csrf token")
	}
	return nil
}

// Production repositories resolve current account state on every request. In-memory
// managers retain explicit users for isolated callers without a user repository.
func (m *Manager) lookupUser(ctx context.Context, value string, byID bool) (User, bool) {
	if source, ok := m.config.Store.(interface {
		GetWebUserByID(context.Context, string) (*domain.WebUserRecord, error)
		GetWebUserByUsername(context.Context, string) (*domain.WebUserRecord, error)
	}); ok {
		var record *domain.WebUserRecord
		var err error
		if byID {
			record, err = source.GetWebUserByID(ctx, value)
		} else {
			record, err = source.GetWebUserByUsername(ctx, value)
		}
		if err != nil || record.Status != domain.IdentityActive || record.Validate() != nil {
			return User{}, false
		}
		user := User{ID: record.PrincipalID, WebUserID: record.ID, Username: record.Username, PasswordDigest: record.PasswordDigest, PasswordSetAt: record.PasswordSetAt}
		for _, role := range record.Roles {
			user.Roles = append(user.Roles, Role(role))
		}
		return user, true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if byID {
		user, ok := m.usersByWebID[value]
		return user, ok
	}
	user, ok := m.users[value]
	return user, ok
}

// Renew is the only activity write. Its store transaction rechecks revocation,
// expiry, account state and CSRF before applying the server-side threshold.
func (m *Manager) Renew(ctx context.Context, session *Session, csrf string) (bool, error) {
	if err := ValidateCSRF(session, csrf); err != nil {
		return false, err
	}
	record, changed, err := m.config.Store.RenewWebSession(ctx, session.IDDigest, session.CSRFDigest, m.config.Now().UTC(), SessionLifetime, RenewalThreshold)
	if err != nil {
		return false, err
	}
	session.LastSeen, session.IdleExpiresAt, session.AbsoluteExpiresAt = record.LastActivityAt, record.IdleExpiresAt, record.AbsoluteExpiresAt
	session.CSRFToken = csrf
	return changed, nil
}
