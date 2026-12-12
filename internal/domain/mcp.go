package domain

// MCPGrant is derived by the OAuth adapter. AccessID is only used for
// request-time revocation checks, never persisted in command receipts.
type MCPGrant struct {
	ID, ClientID, PrincipalID, OrganizationID, AccessID string
}

// MCPWrite contains only the inputs accepted by the command adapter.
// RouteID is assigned exclusively by the control plane.
type MCPWrite struct {
	Operation, TaskID, Target, Intent, Content, IdempotencyKey string
	Decision, Comment, RouteID, RunID                          string
	ExpectedVersion, RunVersion                                int64
}
