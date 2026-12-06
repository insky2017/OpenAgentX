package admincli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
	"openagentx/internal/persistence/sqlite"
)

func listUsers(args []string, deps Dependencies) int {
	flags := flag.NewFlagSet("user list", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	jsonOutput := flags.Bool("json", false, "Output safe account metadata as JSON")
	var databaseFlag localprofile.PathFlag
	flags.Var(&databaseFlag, "db", "Existing initialized SQLite database")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			userUsage(deps.Out)
			return 0
		}
		fmt.Fprintln(deps.Err, "参数无效；用法：openagentx user list [--db PATH] [--json]")
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(deps.Err, "user list 不接受位置参数。")
		return 2
	}
	path, err := localprofile.DefaultResolver().Resolve(localprofile.DatabasePath, databaseFlag.Override())
	if err != nil {
		fmt.Fprintf(deps.Err, "解析账号数据库路径失败：%v\n", err)
		return 2
	}
	users, err := sqlite.ListLocalUsers(context.Background(), path.Path)
	if err != nil {
		fmt.Fprintf(deps.Err, "只读列出账号失败：%v\n", err)
		return 1
	}
	if *jsonOutput {
		err = json.NewEncoder(deps.Out).Encode(users)
	} else {
		w := tabwriter.NewWriter(deps.Out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "用户名\t显示名称\t角色\t状态\t创建时间\t更新时间")
		for _, user := range users {
			roles := make([]string, len(user.Roles))
			for i, role := range user.Roles {
				roles[i] = string(role)
			}
			status := "禁用"
			if user.Status == domain.IdentityActive {
				status = "启用"
			}
			fmt.Fprintf(w, "%q\t%q\t%s\t%s\t%s\t%s\n", user.Username, user.DisplayName, strings.Join(roles, ","), status,
				user.CreatedAt.Format(time.RFC3339), user.UpdatedAt.Format(time.RFC3339))
		}
		err = w.Flush()
	}
	if err != nil {
		fmt.Fprintln(deps.Err, "输出账号列表失败。")
		return 1
	}
	return 0
}
