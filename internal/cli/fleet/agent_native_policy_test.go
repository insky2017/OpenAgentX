package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	openapi "openagentx/internal/api"
)

// Authorization and destination selection are a security boundary: automatic
// native mode must never upgrade a viewer or override an explicit UI choice.
func TestDefaultNativeModeRequiresEveryEligibilityCondition(t *testing.T) {
	for _, scenario := range []string{"eligible", "noninteractive", "viewer", "no-control", "agy", "remote-socket", "wrong-agent", "missing-config", "web", "console", "no-open", "native", "resume"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFleetFixture(t)
			writeManifest(t, f, "quote")
			setCodexWorker(t, f, "quote")
			o := agentOptions{id: "quote", paths: fleetPaths{workerDir: f.workerDir, socket: f.socket}}
			p := openapi.CLIPrincipal{Roles: []string{"owner"}, Scopes: []string{"console.read", "console.control"}}
			interactive := true
			command := "open"
			switch scenario {
			case "noninteractive":
				interactive = false
			case "viewer":
				p.Roles = []string{"viewer"}
			case "no-control":
				p.Scopes = []string{"console.read"}
			case "agy":
				path := filepath.Join(f.workerDir, "quote.yaml")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), "codex-app-server", "agy-batch")), 0600); err != nil {
					t.Fatal(err)
				}
			case "remote-socket":
				o.paths.socket = filepath.Join(f.home, "other.sock")
			case "wrong-agent":
				o.id = "risk"
			case "missing-config":
				o.paths.workerDir = filepath.Join(f.home, "absent")
			case "web":
				o.web = true
			case "console":
				o.console = true
			case "no-open":
				o.noOpen = true
			case "native":
				o.native = true
			case "resume":
				command = "resume"
			}
			got := defaultNativeMode(command, o, Dependencies{IsInteractive: func() bool { return interactive }}, p)
			if got != (scenario == "eligible") {
				t.Fatalf("mode=%v for %s", got, scenario)
			}
		})
	}
}

func TestAgentWebModeExclusionAndLegacyNoOpenCompatibility(t *testing.T) {
	modes := []string{"--web", "--native", "--console", "--no-open"}
	for i, a := range modes {
		for _, b := range modes[i+1:] {
			if a == "--console" && b == "--no-open" {
				continue
			}
			if _, err := parseAgentOptions("open", []string{"quote", a, b}, DefaultDependencies()); err == nil {
				t.Fatalf("accepted %s %s", a, b)
			}
		}
	}
	o, err := parseAgentOptions("open", []string{"quote", "--console", "--no-open"}, DefaultDependencies())
	if err != nil || !o.console || !o.noOpen {
		t.Fatalf("legacy no-open override rejected: %+v %v", o, err)
	}
	for _, mode := range modes {
		if _, err := parseAgentOptions("open", []string{"quote", mode}, DefaultDependencies()); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
	}
}
