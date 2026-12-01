package fleet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/credentialstore"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
)

var (
	errCredentialExpired = errors.New("stored CLI credential is expired")
	errCredentialChanged = errors.New("CLI credential changed during the request")
	errSessionMismatch   = errors.New("server CLI session does not match stored credential")
)

type missingStatusAgent string

func (id missingStatusAgent) Error() string { return fmt.Sprintf("Agent %s 不存在", string(id)) }

// credentialReadError distinguishes a local credential read failure from a socket
// permission or connection failure while preserving its original cause.
type credentialReadError struct{ err error }

func (e *credentialReadError) Error() string { return "read local CLI credential: " + e.err.Error() }
func (e *credentialReadError) Unwrap() error { return e.err }

// sessionRequestError marks the authenticated session endpoint, so callers that
// historically delete rejected credentials do not delete them on a probe error.
type sessionRequestError struct{ err error }

func (e *sessionRequestError) Error() string { return e.err.Error() }
func (e *sessionRequestError) Unwrap() error { return e.err }

type sessionPermissionError struct {
	role  domain.WebRole
	scope domain.CLIScope
}

func (e *sessionPermissionError) Error() string {
	return fmt.Sprintf("CLI session lacks required role %s and scope %s", e.role, e.scope)
}

// sessionError describes one failure and suggests login only when credentials
// are missing or rejected. It never includes error text from remote responses.
func sessionError(err error, socketPath, credentialsPath string) string {
	login := func(reason string) string {
		return reason + "。请在交互终端登录。\n" + loginCommand(socketPath, credentialsPath)
	}
	var missingAgent missingStatusAgent
	if errors.As(err, &missingAgent) {
		return missingAgent.Error() + "。可用 openagentx agent status 查看已登记的 Agent。"
	}
	if errors.Is(err, credentialstore.ErrNotFound) {
		return login("尚未保存此控制面的 CLI 登录凭据")
	}
	var local *credentialReadError
	if errors.As(err, &local) || errors.Is(err, credentialstore.ErrUnsafeCredential) {
		message := "本地 CLI 凭据文件不可读取或不安全。\n请检查文件及父目录的所有者、权限和格式（文件不宽于 0600，目录不宽于 0700）。"
		if credentialsPath != "" {
			message += "\nls -ld -- " + quoteLoginPath(filepath.Dir(credentialsPath)) + " " + quoteLoginPath(credentialsPath)
		}
		return message
	}
	var apiErr *consoleclient.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401:
			return login("CLI 登录凭据已失效或被控制面拒绝（HTTP 401）")
		case 403:
			return "当前 CLI 身份无权执行此操作（HTTP 403）。\n请管理员核对当前身份对目标资源的角色和权限。"
		default:
			return fmt.Sprintf("控制面请求失败（HTTP %d）。请检查所选控制面的日志。本机用户服务日志可用以下命令读取。\njournalctl --user -u openagentx.service -n 50 --no-pager", apiErr.StatusCode)
		}
	}
	if errors.Is(err, errCredentialExpired) {
		return login("CLI 登录凭据已过期")
	}
	if errors.Is(err, errCredentialChanged) {
		return "本地 CLI 凭据在查询期间发生变化。请重新核对登录状态。"
	}
	if errors.Is(err, errSessionMismatch) || errors.Is(err, consoleclient.ErrCredentialMismatch) {
		return login("CLI 登录凭据与当前控制面会话不匹配")
	}
	var permission *sessionPermissionError
	if errors.As(err, &permission) {
		return fmt.Sprintf("当前 CLI 身份缺少所需角色或 scope（role: %s，scope: %s）。\n请管理员核对当前身份对目标资源的权限。", permission.role, permission.scope)
	}
	if errors.Is(err, os.ErrPermission) {
		return "无权限访问控制面 socket。请检查 socket 及父目录的所有者和访问权限。\nls -ld -- " + quoteLoginPath(socketPath) + " " + quoteLoginPath(filepath.Dir(socketPath))
	}
	if errors.Is(err, context.Canceled) {
		return "控制面请求已取消。需要继续检查时，可重新运行原查询命令。"
	}
	var netErr net.Error
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, consoleclient.ErrInvalidSocket) || errors.As(err, &netErr) {
		return "无法连接控制面。请检查服务和所选 socket。\n" + socketInspectionCommand(socketPath)
	}
	return "CLI 请求失败，尚不能判定为登录失效。请检查所选控制面的日志。本机用户服务日志可用以下命令读取。\njournalctl --user -u openagentx.service -n 50 --no-pager"
}

func socketInspectionCommand(socketPath string) string {
	resolver := localprofile.Resolver{LookupEnv: func(string) (string, bool) { return "", false }, UserHomeDir: os.UserHomeDir}
	defaultPath, err := resolver.Resolve(localprofile.SocketPath, localprofile.Override{})
	if socketPath == "" || (err == nil && defaultPath.Path == socketPath) {
		return "systemctl --user status openagentx.service --no-pager"
	}
	return "ls -ld -- " + quoteLoginPath(socketPath)
}

// loginCommand keeps the ordinary command short, but preserves explicit path
// overrides that would otherwise select a different local profile.
func loginCommand(socketPath, credentialsPath string) string {
	return commandWithProfile("openagentx console login", socketPath, credentialsPath)
}

func commandWithProfile(command, socketPath, credentialsPath string) string {
	resolver := localprofile.DefaultResolver()
	for _, option := range []struct {
		resource   localprofile.Resource
		flag, path string
	}{
		{localprofile.SocketPath, "--socket", socketPath},
		{localprofile.CredentialsPath, "--credentials", credentialsPath},
	} {
		if option.path == "" {
			continue
		}
		defaultPath, err := resolver.Resolve(option.resource, localprofile.Override{})
		if err != nil || defaultPath.Path != option.path {
			command += " " + option.flag + " " + quoteLoginPath(option.path)
		}
	}
	return command
}

func quoteLoginPath(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
