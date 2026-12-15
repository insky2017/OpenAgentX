package admincli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	webauth "openagentx/internal/auth/web"
	"openagentx/internal/localprofile"
	"openagentx/internal/persistence/sqlite"
)

func resetOwnerPassword(args []string, deps Dependencies) int {
	flags := flag.NewFlagSet("user reset-password", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var db localprofile.PathFlag
	flags.Var(&db, "db", "Existing local database")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		userUsage(deps.Out)
		return 0
	}
	if err != nil || flags.NArg() != 0 {
		fmt.Fprintln(deps.Err, "仅接受可选的 --db PATH，不能通过参数提供密码或选择其他账号。")
		return 2
	}
	if !localprofile.IndependentTerminal(os.Stdin) {
		fmt.Fprintln(deps.Err, "请用安装 OpenAgentX 的系统用户，在独立本机前台终端重置密码。")
		return 1
	}
	path, err := localprofile.DefaultResolver().Resolve(localprofile.DatabasePath, db.Override())
	if err != nil {
		fmt.Fprintln(deps.Err, "无法确定本机数据库路径。")
		return 2
	}
	ctx := context.Background()
	recovery, err := sqlite.OpenOwnerRecovery(ctx, path.Path, sqlite.Options{Now: deps.Now})
	if err != nil {
		fmt.Fprintln(deps.Err, "无法打开当前版本的本机数据库，请核对安装版本、文件归属和目录权限。")
		return 1
	}
	defer recovery.Close()
	owner, err := recovery.Owner(ctx)
	if err != nil || !validUserText(owner.Username) {
		fmt.Fprintln(deps.Err, "无法唯一确认启用中的初始管理员，已停止。")
		return 1
	}
	phrase := "reset " + owner.Username
	fmt.Fprintf(deps.Err, "将重置 %q 的初始管理员 %q 的密码。该账号的 Web 会话、CLI 令牌和 MCP 应用授权会失效。\n请输入 %s ：", path.Path, owner.Username, phrase)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || strings.TrimSuffix(line, "\n") != phrase {
		fmt.Fprintln(deps.Err, "未确认重置，密码未改。")
		return 1
	}
	password, err := readNewPassword(deps)
	if err != nil {
		fmt.Fprintln(deps.Err, err)
		return 1
	}
	if len(password) > 1024 || webauth.VerifyPassword(owner.PasswordDigest, password) {
		fmt.Fprintln(deps.Err, "新密码不能超过 1024 字节，也不能与原密码相同。")
		return 1
	}
	digest, err := webauth.HashPassword(password)
	if err != nil || !localprofile.IndependentTerminal(os.Stdin) || recovery.Reset(ctx, owner, digest) != nil {
		fmt.Fprintln(deps.Err, "未确认密码重置，请检查本机账号、安装及当前终端后重新核对。")
		return 1
	}
	fmt.Fprintf(deps.Out, "已重置初始管理员 %q 的密码。请重新登录指挥台，需要时重新授权 MCP 应用。\n", owner.Username)
	return 0
}
