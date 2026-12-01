package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	AuthKindLocalPeer        = "local_peer"
	AuthKindBearer           = "bearer"
	AuthLoginPath            = "/api/auth/v1/login"
	AuthLogoutPath           = "/api/auth/v1/logout"
	AuthSessionPath          = "/api/auth/v1/session"
	CLIAuthLoginPath         = "/api/auth/v1/cli/login"
	CLIAuthLogoutPath        = "/api/auth/v1/cli/logout"
	CLIAuthSessionPath       = "/api/auth/v1/cli/session"
	CLIInstallationProbePath = "/api/auth/v1/cli/installation"
)

type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (r LoginRequest) Validate() error {
	if strings.TrimSpace(r.Username) == "" || r.Password == "" {
		return fmt.Errorf("username and password are required")
	}
	return nil
}

type WebPrincipal struct {
	UserID   string   `json:"user_id"`
	Username string   `json:"username"`
	Roles    []string `json:"roles"`
}

type WebSessionResponse struct {
	Principal         WebPrincipal `json:"principal"`
	CSRFToken         string       `json:"csrf_token"`
	IdleExpiresAt     time.Time    `json:"idle_expires_at"`
	AbsoluteExpiresAt time.Time    `json:"absolute_expires_at"`
}

type CLIInstallationResponse struct {
	InstallationID string   `json:"installation_id"`
	AuthKinds      []string `json:"auth_kinds,omitempty"`
}

type CLIPrincipal struct {
	TokenID     string   `json:"token_id,omitempty"`
	UserID      string   `json:"user_id"`
	PrincipalID string   `json:"principal_id"`
	Username    string   `json:"username"`
	Roles       []string `json:"roles"`
	Scopes      []string `json:"scopes"`
}

type CLISessionResponse struct {
	AuthKind          string       `json:"auth_kind,omitempty"`
	Principal         CLIPrincipal `json:"principal"`
	InstallationID    string       `json:"installation_id"`
	AbsoluteExpiresAt time.Time    `json:"absolute_expires_at"`
}

// A connection identity has no token lifetime. Keep the Go value compatible
// with existing bearer consumers while omitting expiry from local wire output.
func (s CLISessionResponse) MarshalJSON() ([]byte, error) {
	type wire struct {
		AuthKind          string       `json:"auth_kind,omitempty"`
		Principal         CLIPrincipal `json:"principal"`
		InstallationID    string       `json:"installation_id"`
		AbsoluteExpiresAt *time.Time   `json:"absolute_expires_at,omitempty"`
	}
	value := wire{AuthKind: s.AuthKind, Principal: s.Principal, InstallationID: s.InstallationID}
	if s.AuthKind != AuthKindLocalPeer {
		value.AbsoluteExpiresAt = &s.AbsoluteExpiresAt
	}
	return json.Marshal(value)
}

type CLILoginResponse struct {
	CLISessionResponse
	Token string `json:"token"`
}

func (s CLILoginResponse) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		AuthKind          string       `json:"auth_kind,omitempty"`
		Principal         CLIPrincipal `json:"principal"`
		InstallationID    string       `json:"installation_id"`
		AbsoluteExpiresAt time.Time    `json:"absolute_expires_at"`
		Token             string       `json:"token"`
	}{s.AuthKind, s.Principal, s.InstallationID, s.AbsoluteExpiresAt, s.Token})
}
