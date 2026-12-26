package network

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"os/exec"
	"strconv"
	"strings"

	"openagentx/internal/domain"
)

// ProbeEgress uses only the Runtime's effective proxy and trust settings.
// No provider credentials, custom paths, redirects or model requests. A 401
// or 403 still demonstrates transport, a proxy challenge or 5xx does not.
func ProbeEgress(ctx context.Context, env []string, endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return domain.ErrUnsupportedCapability
	}
	target := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}).String()
	// -q must be first so curlrc cannot inject credentials or side effects.
	cmd := exec.CommandContext(ctx, "curl", "-q", "--silent", "--head", "--globoff", "--output", "/dev/null", "--write-out", "%{http_code}", "--connect-timeout", "5", "--max-time", "10", "--proto", "=https,http", "--", target)
	cmd.Env = []string{}
	var upperHTTP string
	var lowerHTTP bool
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		if name == "HTTP_PROXY" {
			upperHTTP = value
		} else if name == "http_proxy" {
			lowerHTTP = true
		}
		if _, proxy := proxyKeys[name]; proxy || name == "SSL_CERT_FILE" || name == "SSL_CERT_DIR" || name == "CURL_CA_BUNDLE" {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	// curl ignores uppercase HTTP_PROXY. Use the Runtime's setting in this
	// non-CGI process even when the lowercase spelling is absent.
	if !lowerHTTP && upperHTTP != "" {
		cmd.Env = append(cmd.Env, "http_proxy="+upperHTTP)
	}
	output, err := cmd.Output()
	status, parseErr := strconv.Atoi(string(output))
	if err != nil || len(output) != 3 || parseErr != nil || status < 200 || status >= 500 || status == 407 || status == 408 || status == 429 {
		return domain.ErrAgentNotReady
	}
	return nil
}

func CodexEndpoint(env []string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "OPENAI_BASE_URL="); ok && value != "" {
			return value
		}
	}
	return "https://chatgpt.com/"
}

// The receipt attests to this check, not to a stable machine fingerprint.
// The caller must never compare it with an earlier Worker's receipt.
func (m *Materializer) InheritEvidence(ctx context.Context, env []string, policy domain.NetworkPolicy, health func(context.Context) error) (string, error) {
	if err := health(ctx); err != nil {
		return "", domain.ErrAgentNotReady
	}
	return m.ProbeInherit(ctx, env, CodexEndpoint(env), policy)
}

func (m *Materializer) ProbeInherit(ctx context.Context, env []string, endpoint string, policy domain.NetworkPolicy) (string, error) {
	if policy.Mode != domain.NetworkInherit || policy.Validate() != nil {
		return "", domain.ErrInvalidManifest
	}
	if err := ProbeEgress(ctx, env, endpoint); err != nil {
		return "", err
	}
	policy.InheritEvidence = ""
	data, err := json.Marshal(policy)
	if err != nil {
		return "", domain.ErrInvalidManifest
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return m.authenticate("inherit-network-v2", data, nonce[:]), nil
}
