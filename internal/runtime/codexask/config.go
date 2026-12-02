package codexask

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"openagentx/internal/fleet"
	"openagentx/internal/runtime/network"
)

func prepare(job string, opt Options) (string, []string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", nil, errors.New("无法确定本机用户目录")
	}
	binary, err := installedCodex(home, opt.Binary)
	if err != nil {
		return "", nil, err
	}
	ws, err := filepath.EvalSymlinks(opt.Workspace)
	if err != nil || !filepath.IsAbs(ws) || ws != filepath.Clean(opt.Workspace) ||
		ws == "/" || containsPath(ws, home) || containsPath(ws, job) || strings.TrimSpace(opt.Role) == "" || strings.TrimSpace(opt.Model) == "" {
		return "", nil, errors.New("目标 Agent 的工作目录、职责或模型无效")
	}
	settings, err := targetEnvironment(opt.EnvironmentFile)
	if err != nil {
		return "", nil, err
	}
	authRoot := settings["CODEX_HOME"]
	if authRoot == "" {
		authRoot = filepath.Join(home, ".codex")
	}
	if !filepath.IsAbs(authRoot) || containsPath(ws, authRoot) {
		return "", nil, errors.New("目标工作目录与 Codex 认证目录重叠或认证路径无效")
	}
	private := filepath.Join(job, "codex")
	if err := os.Mkdir(private, 0700); err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(job, "canary"), []byte("private"), 0600); err != nil {
		return "", nil, err
	}
	if settings["OPENAI_API_KEY"] == "" {
		auth, err := fleet.ReadSecureFile(filepath.Join(authRoot, "auth.json"), fleet.SecureFileOptions{MaximumBytes: 1 << 20, RequirePrivate: true})
		if err != nil {
			return "", nil, errors.New("无法读取目标使用的私有 Codex 登录凭据")
		}
		if err = os.WriteFile(filepath.Join(private, "auth.json"), auth, 0600); err != nil {
			return "", nil, err
		}
	}
	// With an explicit legacy -s flag Codex discards the named filesystem
	// restrictions. Select the derived :read-only policy in both invocations.
	conf := permissionConfig(ws, binary, opt.Role, opt.ReasoningEffort)
	if err = os.WriteFile(filepath.Join(private, "config.toml"), []byte(conf), 0600); err != nil {
		return "", nil, err
	}
	base := []string{"HOME=" + job, "CODEX_HOME=" + private, "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "SHELL=/bin/sh"}
	for name, val := range settings {
		if name != "CODEX_HOME" {
			base = append(base, name+"="+val)
		}
	}
	env, err := network.Environment(base, opt.Network, "codex-app-server", binary)
	if err != nil {
		return "", nil, errors.New("目标的 Codex 网络策略不支持只读询问")
	}
	return binary, env, nil
}

func containsPath(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// Only use the installed Codex executable; a registered arbitrary shell wrapper
// cannot attest to the sandbox around its own children.
func installedCodex(home, requested string) (string, error) {
	if requested == "" {
		requested = "codex"
	}
	for _, path := range []string{filepath.Join(home, ".local", "bin", "codex"), "/usr/local/bin/codex", "/usr/bin/codex"} {
		actual, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		if requested != "codex" {
			selected, err := filepath.EvalSymlinks(requested)
			if !filepath.IsAbs(requested) || err != nil || actual != selected {
				continue
			}
		}
		f, err := os.Open(actual)
		if err != nil {
			continue
		}
		var magic [4]byte
		n, readErr := f.Read(magic[:])
		f.Close()
		if n == 4 && readErr == nil && bytes.Equal(magic[:], []byte{0x7f, 'E', 'L', 'F'}) {
			return actual, nil
		}
	}
	return "", errors.New("目标未使用可验证只读沙箱的已安装 Codex 可执行文件")
}

func targetEnvironment(path string) (map[string]string, error) {
	if path == "" {
		return map[string]string{}, nil
	}
	data, err := fleet.ReadSecureFile(path, fleet.SecureFileOptions{MaximumBytes: 128 << 10, RequirePrivate: true})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("无法安全读取目标 Worker 环境文件")
	}
	out := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, errors.New("目标 Worker 环境文件格式无效")
		}
		switch name {
		case "CODEX_HOME", "OPENAI_API_KEY", "OPENAI_BASE_URL", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy":
		default:
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, "\"") {
			value, err = strconv.Unquote(value)
			if err != nil {
				return nil, errors.New("目标 Worker 环境变量引号无效")
			}
		} else if strings.HasPrefix(value, "'") {
			if len(value) < 2 || !strings.HasSuffix(value, "'") {
				return nil, errors.New("目标 Worker 环境变量引号无效")
			}
			value = value[1 : len(value)-1]
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, errors.New("目标 Worker 环境变量包含无效字符")
		}
		out[name] = value
	}
	return out, nil
}

func permissionConfig(workspace, binary, role, effort string) string {
	var s strings.Builder
	s.WriteString(`default_permissions = "oax_ask"
approval_policy = "never"
suppress_unstable_features_warning = true
web_search = "disabled"
allow_login_shell = false
project_doc_max_bytes = 0
`)
	fmt.Fprintf(&s, "developer_instructions = %s\n", tomlString(role+"\n本轮是一次独立的领域只读询问。源码事实请在工作目录中读取后作答，并给出相应文件。工具无法读取时如实报告。"))
	if effort != "" {
		fmt.Fprintf(&s, "model_reasoning_effort = %s\n", tomlString(effort))
	}
	fmt.Fprintf(&s, "[projects.%s]\ntrust_level = \"untrusted\"\n", tomlString(workspace))
	s.WriteString(`[agents]
enabled = false
[features]
apps = false
plugins = false
hooks = false
multi_agent_v2 = false
skip_host_skill_discovery = true
shell_snapshot = false
browser_use = false
in_app_browser = false
[skills]
include_instructions = false
[skills.bundled]
enabled = false
[shell_environment_policy]
inherit = "none"
[shell_environment_policy.set]
PATH = "/usr/bin:/bin"
LANG = "C.UTF-8"
[permissions.oax_ask]
extends = ":read-only"
[permissions.oax_ask.network]
enabled = false
[permissions.oax_ask.filesystem]
":root" = "deny"
":minimal" = "read"
`)
	fmt.Fprintf(&s, "%s = \"read\"\n", tomlString(workspace))
	// The official launcher re-execs itself under the sandbox. Expose the
	// standalone distribution only; neither the enclosing CODEX_HOME nor its
	// authentication or history directories are part of the profile.
	runtimeRoot := binary
	if filepath.Base(filepath.Dir(binary)) == "bin" && strings.Contains(binary, "/packages/standalone/releases/") {
		runtimeRoot = filepath.Dir(filepath.Dir(binary))
	}
	fmt.Fprintf(&s, "%s = \"read\"\n", tomlString(runtimeRoot))
	for _, part := range []string{".git", ".codex", ".agents", ".env*"} {
		fmt.Fprintf(&s, "%s = \"deny\"\n", tomlString(filepath.Join(workspace, part)))
	}
	return s.String()
}

func tomlString(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
