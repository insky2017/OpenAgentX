package admincli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"time"

	"openagentx/internal/localprofile"
	openagentsqlite "openagentx/internal/persistence/sqlite"
)

func ExecuteAdmin(args []string, dependencies Dependencies) int {
	deps := dependencies.withDefaults()
	if len(args) == 0 || args[0] != "compact-journal" {
		fmt.Fprintln(deps.Err, "Usage: openagentx admin compact-journal [--db PATH] [--confirm] [--vacuum] [--json]")
		if len(args) > 0 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
			return 0
		}
		return 2
	}
	flags := flag.NewFlagSet("admin compact-journal", flag.ContinueOnError)
	flags.SetOutput(deps.Err)
	var databaseFlag localprofile.PathFlag
	flags.Var(&databaseFlag, "db", localprofile.PathUsage(localprofile.DatabasePath, "Existing offline SQLite database with the current schema"))
	confirm := flags.Bool("confirm", false, "Delete proven redundant legacy heartbeats (default: preview only)")
	vacuum := flags.Bool("vacuum", false, "Reclaim disk space after deletion; requires --confirm")
	jsonOutput := flags.Bool("json", false, "Print structured summary")
	if err := flags.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *vacuum && !*confirm {
		fmt.Fprintln(deps.Err, "vacuum requires --confirm; positional arguments are not accepted")
		return 2
	}
	path, err := localprofile.DefaultResolver().Resolve(localprofile.DatabasePath, databaseFlag.Override())
	if err != nil {
		fmt.Fprintf(deps.Err, "resolve database: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	repo, err := openagentsqlite.OpenJournalMaintenance(ctx, path.Path, openagentsqlite.Options{Now: deps.Now})
	if err != nil {
		fmt.Fprintf(deps.Err, "日志维护被拒绝（请确认数据库离线、归属及 schema）：%v\n", err)
		return 1
	}
	defer repo.Close()
	result, err := repo.CompactJournal(ctx, *confirm, *vacuum)
	if result != nil {
		if *jsonOutput {
			if encodeErr := json.NewEncoder(deps.Out).Encode(result); encodeErr != nil {
				fmt.Fprintf(deps.Err, "write maintenance result: %v\n", encodeErr)
				return 1
			}
		} else {
			fmt.Fprintf(deps.Out, "preview=%t total=%d heartbeat=%d removable=%d deleted=%d latest_sequence=%d vacuumed=%t\n", result.Preview, result.TotalEvents, result.HeartbeatEvents, result.RemovableEvents, result.DeletedEvents, result.LatestSequence, result.Vacuumed)
		}
	}
	if err != nil {
		fmt.Fprintf(deps.Err, "compact journal: %v\n", err)
		return 1
	}
	return 0
}
