package network

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"openagentx/internal/domain"
)

// InheritEvidence re-observes the Linux host, effective Runtime environment,
// credential/config files and an actual HTTP(S) endpoint. Only a keyed digest
// leaves the Worker: raw environment and credential bytes are never persisted.
// A different integrity key, boot, namespace or configuration cannot reuse it.
func (m *Materializer) InheritEvidence(ctx context.Context, env []string, policy domain.NetworkPolicy, health func(context.Context) error) (string, error) {
	before, target, binary, err := inheritSnapshot(env, policy)
	if err != nil {
		return "", domain.ErrUnsupportedCapability
	}
	// -q must be first: user curlrc files must not inject headers or side effects.
	cmd := exec.CommandContext(ctx, binary, "-q", "--silent", "--head", "--output", "/dev/null", "--connect-timeout", "5", "--max-time", "10", "--proto", "=https,http", "--", target)
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return "", domain.ErrAgentNotReady
	}
	if err := health(ctx); err != nil {
		return "", domain.ErrAgentNotReady
	}
	after, _, _, err := inheritSnapshot(env, policy)
	if err != nil || string(before) != string(after) {
		return "", domain.ErrStaleVersion
	}
	return m.authenticate("inherit-network-v1", before), nil
}

func inheritSnapshot(env []string, policy domain.NetworkPolicy) ([]byte, string, string, error) {
	values := make(map[string]string)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	target := values["OPENAI_BASE_URL"]
	if target == "" {
		target = "https://chatgpt.com/"
	}
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return nil, "", "", domain.ErrUnsupportedCapability
	}
	// The transport probe sends no auth, custom path, query or model request.
	u.Path, u.RawPath, u.RawQuery, u.Fragment = "/", "", "", ""
	binary, err := exec.LookPath("curl")
	if err != nil {
		return nil, "", "", err
	}
	binary, err = filepath.EvalSymlinks(binary)
	if err != nil {
		return nil, "", "", err
	}
	binaryDigest, err := fileSHA(binary)
	if err != nil {
		return nil, "", "", err
	}
	snapshot := map[string]any{"version": 1, "uid": os.Getuid(), "curl_sha256": binaryDigest, "target": u.String()}
	// Exclude UI/temporary process values, retain all network, trust, Runtime
	// credential and wrapper inputs. Secrets are input to HMAC, never plain hashes.
	selected := make([]string, 0)
	for key, value := range values {
		// A local CLI probe paired with a shared daemon must not reuse a
		// private app-server's proof, even when the CLI environment is identical.
		if key == "OPENAGENTX_CODEX_DAEMON_ENDPOINT" {
			snapshot["codex_daemon_endpoint"] = value
		}
		_, proxy := proxyKeys[key]
		if proxy || strings.HasPrefix(key, "SSL_") || strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "AGY_") || key == "HOME" || key == "CODEX_HOME" || key == "PATH" || strings.HasSuffix(key, "CA_BUNDLE") || key == "NIX_SSL_CERT_FILE" {
			selected = append(selected, key+"="+value)
		}
	}
	sort.Strings(selected)
	snapshot["environment"] = selected
	for _, path := range []string{"/etc/machine-id", "/proc/sys/kernel/random/boot_id", "/etc/resolv.conf", "/etc/hosts"} {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, "", "", err
		}
		snapshot[path] = string(data)
	}
	netns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return nil, "", "", err
	}
	ipv4, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil, "", "", err
	}
	v4Routes := []string{}
	for _, line := range strings.Split(string(ipv4), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 11 && fields[0] != "Iface" {
			fields[4], fields[5] = "0", "0"
			v4Routes = append(v4Routes, strings.Join(fields, " "))
		}
	}
	sort.Strings(v4Routes)
	snapshot["ipv4_routes"] = v4Routes
	snapshot["network_namespace"] = netns
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, "", "", err
	}
	addresses := []string{}
	for _, iface := range interfaces {
		items, err := iface.Addrs()
		if err != nil {
			return nil, "", "", err
		}
		addresses = append(addresses, iface.Name+":"+iface.HardwareAddr.String()+":"+iface.Flags.String())
		for _, addr := range items {
			addresses = append(addresses, iface.Name+":"+addr.String())
		}
	}
	sort.Strings(addresses)
	snapshot["interfaces"] = addresses
	// IPv6 reference/use counts are traffic counters, not route configuration.
	ipv6, err := os.ReadFile("/proc/net/ipv6_route")
	if err != nil {
		return nil, "", "", err
	}
	routes := []string{}
	for _, line := range strings.Split(string(ipv6), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 10 {
			fields[6], fields[7] = "0", "0"
			routes = append(routes, strings.Join(fields, " "))
		}
	}
	sort.Strings(routes)
	snapshot["ipv6_routes"] = routes
	codexHome := values["CODEX_HOME"]
	if codexHome == "" {
		codexHome = filepath.Join(values["HOME"], ".codex")
	}
	if !filepath.IsAbs(codexHome) {
		return nil, "", "", domain.ErrUnsupportedCapability
	}
	for _, leaf := range []string{"config.toml", "auth.json"} {
		path := filepath.Join(codexHome, leaf)
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			err = nil
			data = nil
			if leaf == "auth.json" {
				data = []byte("{}")
			}
		}
		if err != nil || len(data) > 4<<20 {
			return nil, "", "", domain.ErrUnsupportedCapability
		}
		if leaf == "auth.json" {
			var auth struct {
				Mode   string `json:"auth_mode"`
				APIKey string `json:"OPENAI_API_KEY"`
				Tokens struct {
					AccountID string `json:"account_id"`
				} `json:"tokens"`
			}
			if json.Unmarshal(data, &auth) != nil {
				return nil, "", "", domain.ErrUnsupportedCapability
			}
			snapshot[leaf] = auth
		} else {
			filtered, err := networkRelevantCodexConfig(data)
			if err != nil {
				return nil, "", "", err
			}
			snapshot[leaf] = filtered
		}
	}
	// Trust store contents matter even when the configured pathname is unchanged.
	for _, key := range []string{"SSL_CERT_FILE", "NIX_SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"} {
		if path := values[key]; path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, "", "", err
			}
			snapshot[key+"_contents"] = string(data)
		}
	}
	policy.InheritEvidence = ""
	snapshot["policy"] = policy
	// System trust and custom trust directories are network inputs too.
	trustDirs := []string{"/etc/ssl/certs"}
	if values["SSL_CERT_DIR"] != "" {
		trustDirs = append(trustDirs, strings.Split(values["SSL_CERT_DIR"], ":")...)
	}
	for _, dir := range trustDirs {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 1024 {
			return nil, "", "", domain.ErrUnsupportedCapability
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			info, err := os.Stat(path)
			if err != nil {
				return nil, "", "", domain.ErrUnsupportedCapability
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if info.Size() > 4<<20 {
				return nil, "", "", domain.ErrUnsupportedCapability
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, "", "", domain.ErrUnsupportedCapability
			}
			snapshot["trust:"+path] = string(data)
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return nil, "", "", fmt.Errorf("encode inherit evidence")
	}
	return encoded, u.String(), binary, nil
}

// Preserve unknown settings conservatively. Only presentation/history sections
// and simple UI/model selection scalars are excluded; provider, endpoint, auth,
// sandbox and network settings still invalidate the fingerprint. This is not a
// general TOML parser and never attempts to interpret secret values.
func networkRelevantCodexConfig(data []byte) (string, error) {
	// Multiline TOML may contain apparent table headers. Retain such documents
	// in full rather than interpreting string content as an excluded UI table.
	if bytes.Contains(data, []byte("\"\"\"")) || bytes.Contains(data, []byte("'''")) {
		return string(data), nil
	}
	uiKeys := map[string]bool{"model": true, "model_reasoning_effort": true, "model_verbosity": true, "personality": true, "hide_agent_reasoning": true, "show_raw_agent_reasoning": true, "suppress_unstable_features_warning": true}
	section := ""
	var kept []string
	for _, raw := range bytes.Split(data, []byte("\n")) {
		line := strings.TrimSpace(string(raw))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = strings.Trim(strings.SplitN(line, "#", 2)[0], "[] \t")
		}
		if section == "tui" || strings.HasPrefix(section, "tui.") || section == "notice" || strings.HasPrefix(section, "notice.") || section == "history" {
			continue
		}
		if section == "" {
			key, value, found := strings.Cut(line, "=")
			if found && uiKeys[strings.TrimSpace(key)] {
				if strings.Contains(value, "\"\"\"") || strings.Contains(value, "'''") {
					return "", domain.ErrUnsupportedCapability
				}
				continue
			}
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n"), nil
}
