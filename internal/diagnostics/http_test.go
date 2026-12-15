package diagnostics

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServerCorrelatesSlowPhasesWithoutContent(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	r := httptest.NewRequest("POST", "/workers/private-agent?token=secret-query", strings.NewReader("secret-body"))
	r.Header.Set("Authorization", "Bearer secret-auth")
	id := ClientRequest(r)
	rec := httptest.NewRecorder()
	MeasureJSON(rec, r, "POST /workers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if RequestID(r.Context()) != id {
			t.Fatal("missing request correlation")
		}
		Worker(r.Context(), "private-agent", time.Second)
		PollWait(r.Context(), time.Millisecond)
		From(r.Context()).Transaction(3*time.Millisecond, time.Millisecond, time.Second, time.Millisecond, true, "")
		http.Error(w, "secret-response", http.StatusServiceUnavailable)
	})
	s := buf.String()
	for _, key := range []string{id, "db_pool_wait_us=3000", "tx_active_us=1000000", "lease_remaining_ms=1000", "commit_state=committed", "long_poll_wait_ms=1"} {
		if !strings.Contains(s, key) {
			t.Fatalf("missing %s in %q", key, s)
		}
	}
	if strings.Contains(s, "secret-") || strings.Contains(s, "private-agent") || strings.Contains(s, r.Header.Get(traceHeader)) || rec.Header().Get("X-Request-ID") != id {
		t.Fatal("unexpected request data disclosure or missing response ID")
	}
}

func TestClusterRequiresDistinctWorkersAndRateLimits(t *testing.T) {
	var c Cluster
	now := time.Now()
	if c.record(now, "a") || c.record(now, "a") || c.record(now.Add(61*time.Second), "b") || !c.record(now.Add(62*time.Second), "a") || c.record(now.Add(63*time.Second), "b") {
		t.Fatal("bad cluster detection")
	}
}
