package domain

type AgentDefinition struct {
	Version        int    `yaml:"version" json:"version"`
	AgentID        string `yaml:"agent_id" json:"agent_id"`
	PrincipalID    string `yaml:"principal_id" json:"principal_id"`
	OrganizationID string `yaml:"organization_id" json:"organization_id"`
	DisplayName    string `yaml:"display_name" json:"display_name"`
	Profile        struct {
		Summary                   string   `yaml:"summary,omitempty" json:"summary,omitempty"`
		InstructionsPath          string   `yaml:"instructions_path" json:"instructions_path"`
		WorkspaceRoot             string   `yaml:"workspace_root" json:"workspace_root"`
		DefaultExecutionProfileID *string  `yaml:"default_execution_profile_id,omitempty" json:"default_execution_profile_id,omitempty"`
		Capabilities              []string `yaml:"capabilities" json:"capabilities"`
	} `yaml:"profile" json:"profile"`
}
