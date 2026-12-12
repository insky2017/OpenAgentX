// Package routing consults a stateless routing model. It has no task or
// credential-store access and cannot dispatch work.
package routing

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
)

type Model struct {
	endpoint string
	model    string
	apiKey   string
	timeout  time.Duration
	client   *http.Client
}

// New loads operator-owned configuration once. No network call, inherited
// proxy, session credentials or implicit provider defaults are involved.
func New(configPath string) (*Model, error) {
	data, err := privateFile(configPath, 16<<10)
	if err != nil {
		return nil, errors.New("router: require a private, owned configuration file")
	}
	var endpoint, model, keyFile string
	timeout := 20
	if !object(data, map[string]any{
		"endpoint": &endpoint, "model": &model, "api_key_file": &keyFile, "timeout_seconds": &timeout,
	}, false) || model == "" || len(model) > 256 || strings.TrimSpace(model) != model ||
		strings.IndexFunc(model, unicode.IsControl) >= 0 || timeout < 1 || timeout > 120 {
		return nil, errors.New("router: invalid configuration")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(endpoint, "?#") {
		return nil, errors.New("router: invalid endpoint")
	}
	local := net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, errors.New("router: HTTPS required outside literal loopback IPs")
	}
	var key string
	if keyFile != "" {
		if !filepath.IsAbs(keyFile) {
			keyFile = filepath.Join(filepath.Dir(configPath), keyFile)
		}
		data, err := privateFile(keyFile, 4096)
		key = strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if err != nil || key == "" || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			return nil, errors.New("router: invalid private API key file")
		}
	} else if !local {
		return nil, errors.New("router: api_key_file required outside loopback")
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableCompression:     true,
			MaxResponseHeaderBytes: 16 << 10,
			IdleConnTimeout:        30 * time.Second,
		},
	}
	return &Model{endpoint: endpoint, model: model, apiKey: key, client: client, timeout: time.Duration(timeout) * time.Second}, nil
}

func privateFile(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > limit {
		return nil, errors.New("router: unsafe file")
	}
	return boundedRead(file, limit)
}

func boundedRead(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("router: unreadable or oversized input")
	}
	return data, nil
}
