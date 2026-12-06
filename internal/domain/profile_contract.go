package domain

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type AgentProfileRecord struct {
	Summary                   string    `json:"summary,omitempty"`
	AgentID                   string    `json:"agent_id"`
	Version                   int64     `json:"profile_version"`
	InstructionsPath          string    `json:"instructions_path"`
	WorkspaceRoot             string    `json:"workspace_root"`
	DefaultExecutionProfileID *string   `json:"default_execution_profile_id,omitempty"`
	Capabilities              []string  `json:"capabilities"`
	CreatedAt                 time.Time `json:"created_at"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

func (p AgentProfileRecord) Validate() error {
	if !ValidAgentSummary(p.Summary) {
		return ErrInvalidInput("summary must be a single line of at most 240 Unicode characters")
	}
	if err := ValidateIdentifier("agent_id", p.AgentID); err != nil {
		return err
	}
	if err := ValidatePositiveVersion("profile version", p.Version); err != nil {
		return err
	}
	if strings.TrimSpace(p.InstructionsPath) == "" || strings.TrimSpace(p.WorkspaceRoot) == "" {
		return ErrInvalidInput("profile instructions_path and workspace_root are required")
	}
	if p.DefaultExecutionProfileID != nil {
		if err := ValidateOpaqueID("default_execution_profile_id", *p.DefaultExecutionProfileID); err != nil {
			return err
		}
	}
	seen := make(map[string]struct{}, len(p.Capabilities))
	for _, capability := range p.Capabilities {
		if err := ValidateIdentifier("capability", capability); err != nil {
			return err
		}
		if _, exists := seen[capability]; exists {
			return ErrInvalidInput("profile capabilities must be unique")
		}
		seen[capability] = struct{}{}
	}
	return nil
}

// ValidAgentSummary bounds public directory text without changing stored prose.
func ValidAgentSummary(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > 240 {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}
