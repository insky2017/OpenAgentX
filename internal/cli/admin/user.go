package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	webauth "openagentx/internal/auth/web"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
	"openagentx/internal/persistence/sqlite"
)

// ExecuteUser is local, interactive administration; passwords are never flags,
// files or environment inputs. The repository rechecks authorization in its tx.
func ExecuteUser(args []string, dependencies Dependencies) int {
	deps := dependencies.withDefaults()
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		userUsage(deps.Out)
		return 0
	}
	command := args[0]
	if command == "list" {
		return listUsers(args[1:], deps)
	}
	if command == "reset-password" {
		return resetOwnerPassword(args[1:], deps)
	}
	if command != "create" && command != "disable" {
		userUsage(deps.Err)
		return 2
	}
	flags := flag.NewFlagSet("user "+command, flag.ContinueOnError)
	// Do not echo rejected arguments, which could include a misplaced password.
	flags.SetOutput(io.Discard)
	username := flags.String("username", "", "Target username")
	ownerUsername := flags.String("owner-username", "owner", "Existing owner username")
	var displayName, role string
	if command == "create" {
		flags.StringVar(&displayName, "display-name", "", "Human display name")
		flags.StringVar(&role, "role", "", "viewer or caller")
	}
	var databaseFlag localprofile.PathFlag
	flags.Var(&databaseFlag, "db", "Existing initialized SQLite database")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			userUsage(deps.Out)
			return 0
		}
		fmt.Fprintln(deps.Err, "参数无效；密码只能在终端隐藏输入。")
		userUsage(deps.Err)
		return 2
	}
	*username, *ownerUsername = strings.TrimSpace(*username), strings.TrimSpace(*ownerUsername)
	if flags.NArg() != 0 || !validUserText(*username) || !validUserText(*ownerUsername) {
		fmt.Fprintln(deps.Err, "必须指定有效的 --username 和 owner 用户名，不接受位置参数。")
		return 2
	}
	if command == "create" {
		if role != "viewer" && role != "caller" {
			fmt.Fprintln(deps.Err, "仅支持 --role viewer 或 --role caller。")
			return 2
		}
		displayName = strings.TrimSpace(displayName)
		if displayName == "" {
			displayName = *username
		}
		if !validUserText(displayName) {
			fmt.Fprintln(deps.Err, "显示名称不能包含控制字符。")
			return 2
		}
	}
	databasePath, err := localprofile.DefaultResolver().Resolve(localprofile.DatabasePath, databaseFlag.Override())
	if err != nil {
		fmt.Fprintf(deps.Err, "解析账号数据库路径失败：%v\n", err)
		return 2
	}
	ctx := context.Background()
	repository, err := sqlite.OpenUserAdministration(ctx, databasePath.Path, sqlite.Options{Now: deps.Now})
	if err != nil {
		fmt.Fprintf(deps.Err, "打开现有账号数据库失败：%v\n", err)
		return 1
	}
	defer repository.Close()
	owner, err := repository.UserAdministrationOwner(ctx, *ownerUsername)
	if err != nil {
		fmt.Fprintln(deps.Err, "账号管理需要有效且启用的 human owner。")
		return 1
	}
	password, err := deps.ReadPassword("Owner 密码：")
	if err != nil || !webauth.VerifyPassword(owner.PasswordDigest, password) {
		fmt.Fprintln(deps.Err, "Owner 认证失败；请在交互终端隐藏输入正确密码。")
		return 1
	}
	if command == "disable" {
		changed, err := repository.DisableWebUser(ctx, owner, *username)
		if err != nil {
			fmt.Fprintf(deps.Err, "禁用账号失败：%v\n", err)
			return 1
		}
		if changed {
			fmt.Fprintf(deps.Out, "已禁用账号 %q，并撤销该账号的有效 Web 会话。\n", *username)
		} else {
			fmt.Fprintf(deps.Out, "账号 %q 已禁用；未重复修改或追加事件。\n", *username)
		}
		return 0
	}
	password, err = readNewPassword(deps)
	if err != nil {
		fmt.Fprintln(deps.Err, err)
		return 1
	}
	digest, err := webauth.HashPassword(password)
	if err != nil {
		fmt.Fprintln(deps.Err, "密码哈希失败；未创建账号。")
		return 1
	}
	user, err := repository.CreateWebUser(ctx, owner, *username, displayName, digest, domain.WebRole(role))
	if err != nil {
		fmt.Fprintf(deps.Err, "创建账号失败：%v\n", err)
		return 1
	}
	fmt.Fprintf(deps.Out, "已创建 %s 账号 %q。\n", role, user.Username)
	return 0
}

func readNewPassword(deps Dependencies) (string, error) {
	password, err := deps.ReadPassword("新密码（至少 12 个字符）：")
	if err != nil {
		return "", errors.New("读取新密码失败，需要交互终端隐藏输入。")
	}
	confirmation, err := deps.ReadPassword("再次输入新密码：")
	if err != nil || password != confirmation {
		return "", errors.New("密码确认失败，两次输入必须一致。")
	}
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < 12 || strings.TrimSpace(password) == "" {
		return "", errors.New("密码至少需要 12 个字符，且不能全为空白。")
	}
	return password, nil
}

func validUserText(value string) bool {
	return value != "" && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func userUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: openagentx user create --username NAME [--display-name NAME] --role viewer|caller [--owner-username owner] [--db PATH]")
	fmt.Fprintln(w, "       openagentx user list [--db PATH] [--json]")
	fmt.Fprintln(w, "       openagentx user reset-password [--db PATH]  本机独立终端重置初始管理员密码，撤销该账号 Web、CLI 和 MCP 授权")
	fmt.Fprintln(w, "       openagentx user disable --username NAME [--owner-username owner] [--db PATH]")
	fmt.Fprintln(w, "list 本机只读列出账号，不要求密码，不创建或迁移数据库，不读取密码哈希。")
	fmt.Fprintln(w, "create/disable 需要现有 human owner 的密码；新密码隐藏输入两次，至少 12 个字符。仅能禁用单一 viewer/caller 角色的 human 账号（包括已有账号），不修改 owner。")
}
