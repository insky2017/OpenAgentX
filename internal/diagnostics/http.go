package diagnostics

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// The two ends derive a correlation ID from a nonce, never logging a raw
// client header. No IDs or URL parameters supplied by a user become labels.
const traceHeader = "X-Oax-Request-Nonce"

func ClientRequest(r *http.Request) string {
	nonce := uuid.NewString()
	r.Header.Set(traceHeader, nonce)
	return correlation(nonce)
}

func correlation(nonce string) string {
	if id, err := uuid.Parse(nonce); err != nil || id.Version() != 4 || id.String() != nonce {
		return uuid.NewString()
	}
	sum := sha256.Sum256([]byte("openagentx-request/" + nonce))
	return hex.EncodeToString(sum[:16])
}

type traceKey struct{}
type Trace struct {
	start                                  time.Time
	wait, pool, begin, hold, commit, lease atomic.Int64
	worker                                 atomic.Pointer[string]
	committed                              atomic.Bool
	stage                                  atomic.Pointer[string]
}

func From(ctx context.Context) *Trace {
	t, _ := ctx.Value(traceKey{}).(*Trace)
	return t
}

func (t *Trace) Transaction(acquire, begin, active, commit time.Duration, committed bool, failure string) {
	if t == nil {
		return
	}
	t.pool.Add(int64(acquire))
	t.begin.Add(int64(begin))
	t.hold.Add(int64(active))
	t.commit.Add(int64(commit))
	if committed {
		t.committed.Store(true)
	}
	if failure != "" {
		t.stage.Store(&failure)
	}
}

func Worker(ctx context.Context, id string, remaining time.Duration) {
	if t := From(ctx); t != nil {
		// Only called after authorization, including generation and fencing.
		t.worker.Store(&id)
		t.lease.Store(remaining.Milliseconds())
	}
}

func PollWait(ctx context.Context, elapsed time.Duration) {
	if t := From(ctx); t != nil {
		t.wait.Add(int64(elapsed))
	}
}

type response struct {
	http.ResponseWriter
	status int
	write  time.Duration
	failed bool
}

func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *response) WriteHeader(code int) {
	start := time.Now()
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
	w.write += time.Since(start)
}
func (w *response) Write(b []byte) (int, error) {
	start := time.Now()
	if w.status == 0 {
		w.status = 200
	}
	n, err := w.ResponseWriter.Write(b)
	w.write += time.Since(start)
	w.failed = w.failed || err != nil
	return n, err
}

// Cluster retains two timestamps and a single authenticated ID at most.
// Do not collect goroutine dumps, query text, payloads, secrets or arguments.
type Cluster struct {
	mu             sync.Mutex
	last, reported time.Time
	worker         string
}

func (c *Cluster) record(now time.Time, worker string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	report := c.worker != "" && c.worker != worker && now.Sub(c.last) <= time.Minute && now.Sub(c.reported) >= time.Minute
	if report {
		c.reported = now
	}
	c.last, c.worker = now, worker
	return report
}

var cluster Cluster
var samples atomic.Uint64

// MeasureJSON is only for bounded request/response routes. Do not wrap SSE.
// Pass a registered route pattern or constant, never a raw target.
func MeasureJSON(w http.ResponseWriter, r *http.Request, route string, next http.HandlerFunc) {
	id := correlation(r.Header.Get(traceHeader))
	t := &Trace{start: time.Now()}
	t.lease.Store(-1)
	ctx := context.WithValue(WithRequestID(r.Context(), id), traceKey{}, t)
	r = r.WithContext(ctx)
	w.Header().Set("X-Request-ID", id)
	out := &response{ResponseWriter: w}
	defer func() {
		duration, wait := time.Since(t.start), time.Duration(t.wait.Load())
		slow := duration-wait >= 500*time.Millisecond
		failure := out.failed || out.status >= 400 || out.status == 0 || ctx.Err() != nil
		if !failure && !slow && samples.Add(1)%1024 != 0 {
			return
		}
		level := slog.LevelDebug
		if slow || failure {
			level = slog.LevelWarn
		}
		state, stage := "unconfirmed", ""
		if t.committed.Load() {
			state = "committed"
		}
		if failure {
			stage = "handler"
		}
		if s := t.stage.Load(); s != nil {
			stage = *s
		}
		if out.failed {
			stage = "response_write"
		} else if ctx.Err() != nil && stage == "handler" {
			stage = "peer_disconnected"
		}
		slog.Log(ctx, level, "control_request", "request_id", id, "route", route, "status", out.status,
			"request_duration_ms", duration.Milliseconds(), "long_poll_wait_ms", wait.Milliseconds(),
			"db_pool_wait_us", time.Duration(t.pool.Load()).Microseconds(), "tx_begin_wait_us", time.Duration(t.begin.Load()).Microseconds(),
			"tx_active_us", time.Duration(t.hold.Load()).Microseconds(), "tx_commit_us", time.Duration(t.commit.Load()).Microseconds(),
			"response_write_us", out.write.Microseconds(), "lease_remaining_ms", t.lease.Load(), "commit_state", state, "failure_stage", stage)
		if worker := t.worker.Load(); worker != nil && (out.failed || ctx.Err() != nil || out.status == http.StatusGatewayTimeout) && cluster.record(time.Now(), *worker) {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			slog.Warn("control_worker_disconnect_cluster", "request_id", id, "window_s", 60, "goroutines", runtime.NumGoroutine(), "heap_bytes", m.HeapAlloc, "gc_cycles", m.NumGC, "gc_pause_ns_total", m.PauseTotalNs)
		}
	}()
	next(out, r)
}
