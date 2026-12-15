package workercli

import (
	"context"
	"errors"
	"io"
	"testing"

	"openagentx/internal/domain"
	"openagentx/internal/runtime/codex"
)

type lostSettingsReply struct {
	before, after domain.AgentModelSettings
	writes, reads int
}

func (f *lostSettingsReply) GetAgentModelSettings(context.Context, string, string) (domain.AgentModelSettings, error) {
	f.reads++
	if f.writes == 0 {
		return f.before, nil
	}
	return f.after, nil
}

func (f *lostSettingsReply) SetAgentModelSettings(_ context.Context, _ string, u domain.AgentModelSettingsUpdate) (domain.AgentModelSettings, error) {
	f.writes++
	if u.ExpectedVersion != f.before.Version || u.ExpectedThreadID != "same" {
		return f.before, errors.New("bad CAS")
	}
	return domain.AgentModelSettings{}, io.ErrUnexpectedEOF
}

func TestLostNativeSettingsResponseOnlyReadsBackExactChange(t *testing.T) {
	for _, tt := range []struct {
		name, model string
		version     int64
		ok          bool
	}{
		{"same version and values", "new", 4, true}, {"other model", "other", 4, false}, {"later concurrent write", "new", 5, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &lostSettingsReply{before: domain.AgentModelSettings{Version: 3, Model: "old", Effort: "medium"}, after: domain.AgentModelSettings{AgentID: "test", BackendID: "local", Version: tt.version, Model: tt.model, Effort: "medium"}}
			err := syncModelPreference(context.Background(), client, "test", "local", func() string { return "same" }, codex.ThreadObservation{ThreadID: "same", Model: "new"})
			if (err == nil) != tt.ok || client.writes != 1 || client.reads != 2 {
				t.Fatal(err, client.writes, client.reads)
			}
		})
	}
}
