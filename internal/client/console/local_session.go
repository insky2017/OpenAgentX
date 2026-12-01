package console

import (
	"context"
	"fmt"
	"slices"

	openapi "openagentx/internal/api"
)

// LocalSession is shared by CLI entry points without loading a credential file.
// Capability absence is a version/configuration error, never a token fallback.
func LocalSession(ctx context.Context, client any) (openapi.CLISessionResponse, error) {
	local, ok := client.(interface {
		UseLocalPeer(context.Context) (openapi.CLISessionResponse, error)
	})
	if !ok {
		return openapi.CLISessionResponse{}, fmt.Errorf("client does not support local peer authentication")
	}
	return local.UseLocalPeer(ctx)
}

func (c *Client) UseLocalPeer(ctx context.Context) (openapi.CLISessionResponse, error) {
	c.localPeer, c.bearerToken, c.installationID = false, "", ""
	probe, err := c.ProbeInstallation(ctx)
	if err != nil {
		return openapi.CLISessionResponse{}, err
	}
	if !slices.Contains(probe.AuthKinds, openapi.AuthKindLocalPeer) {
		return openapi.CLISessionResponse{}, fmt.Errorf("daemon does not support local owner authentication; verify daemon version and initialization identity; explicit --credentials selects bearer login")
	}
	var session openapi.CLISessionResponse
	_, err = c.do(ctx, "GET", openapi.CLIAuthSessionPath, nil, nil, &session, false, "", false)
	if err != nil {
		return openapi.CLISessionResponse{}, err
	}
	if err = ValidateLocalSession(session, probe.InstallationID); err != nil {
		return openapi.CLISessionResponse{}, err
	}
	c.localPeer, c.installationID = true, session.InstallationID
	return session, nil
}

func ValidateLocalSession(s openapi.CLISessionResponse, installation string) error {
	if s.AuthKind != openapi.AuthKindLocalPeer || s.InstallationID == "" || s.InstallationID != installation ||
		s.Principal.TokenID != "" || !s.AbsoluteExpiresAt.IsZero() || s.Principal.PrincipalID == "" ||
		s.Principal.UserID == "" || s.Principal.Username == "" || !slices.Contains(s.Principal.Roles, "owner") ||
		!slices.Contains(s.Principal.Scopes, "console.read") {
		return fmt.Errorf("invalid installation-bound local owner identity")
	}
	return nil
}
