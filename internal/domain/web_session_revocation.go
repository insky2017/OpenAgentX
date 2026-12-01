package domain

type RevokeWebSessionsInput struct {
	InstallationID string `json:"installation_id"`
	Apply          bool   `json:"apply"`
	ExpectedCount  *int   `json:"expected_count,omitempty"`
}

type RevokeWebSessionsResult struct {
	InstallationID string `json:"installation_id"`
	EligibleCount  int    `json:"eligible_count"`
	RevokedCount   int    `json:"revoked_count"`
	Applied        bool   `json:"applied"`
}
