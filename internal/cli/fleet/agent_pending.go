package fleet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	openapi "openagentx/internal/api"
	"openagentx/internal/domain"
)

// Pending entries never enter the authenticated public Agent directory, routing,
// or MCP. Only the local owner directory and the dedicated initial-owner
// handoff view may inspect private preparations.
func pendingIndex(paths fleetPaths) (map[string][]string, error) {
	ids := map[string][]string{}
	for _, subdir := range []string{"joins", "onboarding"} {
		files, err := os.ReadDir(filepath.Join(paths.workerDir, subdir))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			stem, ok := strings.CutSuffix(file.Name(), ".json")
			if !ok || file.IsDir() || file.Type()&os.ModeSymlink != 0 {
				continue
			}
			if subdir == "joins" {
				if domain.ValidateIdentifier("agent_id", stem) == nil {
					ids[stem] = nil
				}
			} else if d, e := readDraft(paths, stem); e == nil {
				ids[d.Fields.ID] = append(ids[d.Fields.ID], stem)
			}
		}
	}
	return ids, nil
}

func pendingStage(ctx context.Context, o agentOptions, session openapi.CLISessionResponse, registered bool, codes []string, deps Dependencies) (*agentStage, error) {
	r, e := pendingJoin(o)
	check := "openagentx agent handoff " + o.id + " --check"
	if e != nil {
		return &agentStage{State: "blocked", Registered: registered, BlockingReason: errHandoffInputs.Error(), NextAction: "核对本机交接资料和原后台配置后重新检查"}, nil
	}
	if r == nil {
		if registered || len(codes) == 0 {
			return nil, nil
		}
		review := make([]string, len(codes))
		for i, code := range codes {
			review[i] = "oax-join show " + code
		}
		return &agentStage{State: "pending_confirmation", BlockingReason: "草案待本机 owner 核对", NextAction: strings.Join(review, " 或 ")}, nil
	}
	resume := "openagentx agent resume " + o.id + " --no-open"
	s := agentStage{State: "local_prepared", Registered: registered, BlockingReason: "尚未登记", NextAction: resume}
	if registered {
		if r.ThreadID == "" {
			return nil, nil
		}
		s.State = "registered"
		s.BlockingReason = "已登记，后台接管尚未核实"
	}
	if r.ThreadID != "" {
		proof, err := handoffCheck(ctx, o, *r, session, registered, deps)
		s.Handoff = &proof.Report
		if err != nil {
			s.BlockingReason = err.Error()
			s.NextAction = check
		} else {
			s.BlockingReason = "等待本机 owner 在独立终端确认原会话交接"
			if _, err := webPreparation(o, *r); err == nil {
				s.BlockingReason = "等待初始管理员在指挥台「待办 → 负责人接入」或本机独立终端确认交接"
			}
			s.NextAction = resume
		}
	}
	return &s, nil
}

func showPending(ctx context.Context, o agentOptions, session openapi.CLISessionResponse, client consoleClient, deps Dependencies) (bool, error) {
	ids, err := pendingIndex(o.paths)
	if err != nil {
		return false, err
	}
	codes, found := ids[o.id]
	if !found && !o.check {
		return false, nil
	}
	options, err := client.ListAgentOptions(ctx)
	if err != nil {
		return false, err
	}
	entries, err := validateAgentOptions(options)
	if err != nil {
		return false, err
	}
	_, registered := entries[o.id]
	s, err := pendingStage(ctx, o, session, registered, codes, deps)
	if err != nil || s == nil {
		return false, err
	}
	if err = printStage(o, *s, deps); err != nil {
		return true, err
	}
	if o.check && (s.Handoff == nil || !s.Handoff.CanHandoff) {
		return true, errors.New("交接条件尚未满足，未执行接管")
	}
	return true, nil
}

type directoryEntry struct {
	domain.AgentIdentity
	Summary       string                 `json:"summary"`
	WorkspaceRoot string                 `json:"workspace_root"`
	Capabilities  []string               `json:"capabilities"`
	Readiness     openapi.AgentReadiness `json:"readiness"`
	*agentStage
}

func withPending(ctx context.Context, o agentOptions, session openapi.CLISessionResponse, live []directoryEntry, deps Dependencies) ([]directoryEntry, error) {
	ids, err := pendingIndex(o.paths)
	if err != nil {
		return nil, err
	}
	for i := range live {
		a := &live[i]
		stage := liveStage(a.Readiness)
		a.agentStage = &stage
		if codes, found := ids[a.ID]; found {
			delete(ids, a.ID)
			o.id = a.ID
			s, e := pendingStage(ctx, o, session, true, codes, deps)
			if e != nil {
				return nil, e
			}
			if s != nil {
				a.agentStage = s
			}
		}
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	slices.Sort(ordered)
	for _, id := range ordered {
		o.id = id
		s, e := pendingStage(ctx, o, session, false, ids[id], deps)
		if e != nil {
			return nil, e
		}
		if s == nil {
			return nil, fmt.Errorf("本机身份 %s 与控制中枢不一致，请检查 profile", id)
		}
		live = append(live, directoryEntry{AgentIdentity: domain.AgentIdentity{ID: id}, agentStage: s, Readiness: openapi.AgentReadiness{Reason: s.BlockingReason, NextAction: s.NextAction}})
	}
	return live, nil
}
