package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openagentx/agents/router"
)

const single = `{"candidates":[{"target":"pay","reason":"负责支付","assignment":"查支付"}],"clarification":""}`
const unclear = `{"candidates":[],"clarification":"先确认依赖关系"}`

func completion(content string) string {
	encoded, _ := json.Marshal(content)
	return fmt.Sprintf(`{"usage":{},"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","refusal":null,"content":%s}}]}`, encoded)
}

func fixture(t *testing.T, handler http.HandlerFunc) *Model {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "router.json")
	config := fmt.Sprintf(`{"endpoint":"%s/v1/chat/completions","model":"fixture","timeout_seconds":1,"api_key_file":"test.key"}`, server.URL)
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "test.key"), []byte("placeholder\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRouteContractAndFreshDirectory(t *testing.T) {
	content := "查支付\n查权益"
	directory := []Maintainer{
		{AgentID: "pay", DisplayName: "支付", Summary: "负责支付", Capabilities: []string{"payment"}, Ready: true},
		{AgentID: "rights", DisplayName: "权益", Capabilities: []string{}, Ready: true, CanStartNow: true},
		{AgentID: "offline", Capabilities: []string{}},
		{AgentID: "router", Ready: true}, {AgentID: "orchestrator", Ready: true},
	}
	var calls atomic.Int32
	m := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer placeholder" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected request metadata")
		}
		var req struct {
			Model    string              `json:"model"`
			Messages []map[string]string `json:"messages"`
			Stream   bool                `json:"stream"`
			Format   map[string]any      `json:"response_format"`
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if d.Decode(&req) != nil || req.Model != "fixture" || req.Stream || len(req.Messages) != 2 ||
			req.Messages[0]["role"] != "system" || req.Messages[0]["content"] != router.Instructions() || req.Messages[1]["role"] != "user" {
			t.Error("expected only a role and one bounded input, no tools or additional messages")
			return
		}
		var input struct {
			Content   string       `json:"content"`
			Intent    string       `json:"intent"`
			Directory []Maintainer `json:"directory"`
		}
		d = json.NewDecoder(strings.NewReader(req.Messages[1]["content"]))
		d.DisallowUnknownFields()
		if d.Decode(&input) != nil || input.Content != content || input.Intent != "query" || len(input.Directory) != 3 || input.Directory[0].CanStartNow {
			t.Error("invalid input projection")
		}
		eligible := []string{"pay", "rights"}
		if call == 2 {
			eligible = []string{"pay"}
		}
		actual, _ := json.Marshal(req.Format)
		expected, _ := json.Marshal(eligible)
		if !strings.Contains(string(actual), `"enum":`+string(expected)) || !strings.Contains(string(actual), `"strict":true`) {
			t.Error("expected strict schema for ready targets only")
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if call == 1 {
			io.WriteString(w, completion(`{"candidates":[{"target":"pay","reason":"支付","assignment":"查支付"},{"target":"rights","reason":"权益","assignment":"查权益"}],"clarification":""}`))
		} else {
			io.WriteString(w, completion(unclear))
		}
	})
	ctx := context.Background()
	got, err := m.Route(ctx, content, "query", directory)
	if err != nil || len(got.Candidates) != 2 || got.Candidates[0].Target != "pay" || got.Candidates[1].Assignment != "查权益" {
		t.Fatalf("expected two independent suggestions, err=%v", err)
	}
	directory[1].Ready, directory[1].CanStartNow = false, false
	got, err = m.Route(ctx, content, "query", directory)
	if err != nil || got.Clarification != "先确认依赖关系" || len(got.Candidates) != 0 {
		t.Fatalf("missing clarification, err=%v", err)
	}
	directory[0].Ready = false
	got, err = m.Route(ctx, content, "query", directory)
	if err != nil || got.Clarification == "" || calls.Load() != 2 {
		t.Fatal("empty eligible set should not call a model")
	}
}

func TestRejectIncompleteOrUnauthorizedDecision(t *testing.T) {
	var out atomic.Value
	m := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, out.Load().(string))
	})
	directory := []Maintainer{{AgentID: "pay", Ready: true}, {AgentID: "other", Ready: true}, {AgentID: "offline"}, {AgentID: "router", Ready: true}}
	base := completion(single)
	for name, body := range map[string]string{
		"empty":             "",
		"key echoed":        completion(strings.Replace(single, "负责支付", "placeholder", 1)),
		"trailing":          base + "{}",
		"length":            strings.Replace(base, `"stop"`, `"length"`, 1),
		"duplicate finish":  strings.Replace(base, `"stop"`, `"length","finish_reason":"stop"`, 1),
		"wrong role":        strings.Replace(base, `"assistant"`, `"user"`, 1),
		"refusal":           strings.Replace(base, `"refusal":null`, `"refusal":"provider diagnostics"`, 1),
		"tool":              strings.Replace(base, `"refusal":null`, `"tool_calls":[{}]`, 1),
		"oversize":          base + strings.Repeat(" ", maxResponseBytes),
		"multiple":          `{"choices":[{},{}]}`,
		"mixed":             completion(strings.Replace(single, `"clarification":""`, `"clarification":"还需确认"`, 1)),
		"empty list":        completion(`{"candidates":[],"clarification":""}`),
		"missing field":     completion(`{"candidates":[]}`),
		"null":              completion(`{"candidates":null,"clarification":"确认"}`),
		"unexpected intent": completion(strings.Replace(single, `"reason":`, `"intent":"mutation","reason":`, 1)),
		"wrong case":        completion(strings.Replace(single, `"target"`, `"Target"`, 1)),
		"duplicate key":     completion(strings.Replace(single, `"target":`, `"target":"other","target":`, 1)),
		"self":              completion(strings.Replace(single, `"pay"`, `"router"`, 1)),
		"offline":           completion(strings.Replace(single, `"pay"`, `"offline"`, 1)),
		"unknown":           completion(strings.Replace(single, `"pay"`, `"unknown"`, 1)),
		"repeated target":   completion(strings.Replace(single, `[{`, `[{"target":"pay","reason":"支付","assignment":"另一项"},{`, 1)),
		"repeated task":     completion(strings.Replace(single, `[{`, `[{"target":"other","reason":"支付","assignment":" 查支付 "},{`, 1)),
	} {
		t.Run(name, func(t *testing.T) {
			out.Store(body)
			got, err := m.Route(context.Background(), "查支付", "query", directory)
			if err == nil || !reflect.DeepEqual(got, Decision{}) || strings.Contains(err.Error(), "provider diagnostics") {
				t.Fatal("expected a sanitized error and no partial output")
			}
		})
	}
}

func TestRedirectTimeoutAndIndependentCalls(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	m := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Error("followed redirect")
			return
		}
		switch calls.Add(1) {
		case 1:
			http.Redirect(w, r, "/forbidden", http.StatusTemporaryRedirect)
		case 2:
			close(started)
			<-release
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, completion(single))
		}
	})
	route := func() error {
		_, err := m.Route(context.Background(), "查支付", "query", []Maintainer{{AgentID: "pay", Ready: true}})
		return err
	}
	if route() == nil {
		t.Fatal("accepted a redirect")
	}
	slow := make(chan error, 1)
	go func() { slow <- route() }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("slow request never reached server")
	}
	if route() != nil {
		t.Fatal("another request could not finish")
	}
	select {
	case <-slow:
		t.Fatal("another request blocked until timeout")
	default:
	}
	if !errors.Is(<-slow, context.DeadlineExceeded) {
		t.Fatal("missing deadline")
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected retry")
	}
}
