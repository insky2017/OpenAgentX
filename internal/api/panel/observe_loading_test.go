package panel

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	"openagentx/internal/auth/web"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// The fast path must not fetch event bodies, even if they are malformed or an
// expensive history reader is unavailable. Its watermark precedes projections.
type snapshotOnlyState struct {
	*testPanelState
	historyCalls int
	afterExists  func()
}

func (s *snapshotOnlyState) ListTaskJournalBefore(context.Context, string, int64, int) ([]domain.JournalEvent, error) {
	s.historyCalls++
	return nil, errors.New("event body reader must not be called")
}
func (s *snapshotOnlyState) HasTaskJournalThrough(ctx context.Context, id string, through int64) (bool, error) {
	exists, err := s.testPanelState.HasTaskJournalThrough(ctx, id, through)
	if s.afterExists != nil {
		s.afterExists()
	}
	return exists, err
}

func TestTaskSnapshotSkipsBodiesAndKeepsLowerWatermark(t *testing.T) {
	for _, hasHistory := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty", true: "history"}[hasHistory], func(t *testing.T) {
			state := &snapshotOnlyState{testPanelState: &testPanelState{tasks: []domain.Task{{ID: "task-snapshot", Status: domain.TaskStatusRunning}}, journal: []domain.JournalEvent{{Sequence: 7, AggregateType: "task", AggregateID: "other"}}}}
			if hasHistory {
				state.journal[0].AggregateID = "task-snapshot"
				state.journal[0].Payload = json.RawMessage(`{invalid`)
			}
			state.afterExists = func() {
				state.tasks[0].Status = domain.TaskStatusSucceeded
				state.journal = append(state.journal, domain.JournalEvent{Sequence: 8, AggregateType: "task", AggregateID: "task-snapshot"})
			}
			panel := newAuthenticatedPanel(t, web.RoleOwner, state)
			req := httptest.NewRequest(http.MethodGet, openapi.ObserveTasksPath+"/task-snapshot?limit=0", nil)
			req.AddCookie(panel.cookie)
			response := httptest.NewRecorder()
			panel.handler.ServeHTTP(response, req)
			var detail openapi.TaskReadModel
			if response.Code != 200 {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
				t.Fatal(err)
			}
			if state.historyCalls != 0 || detail.Events == nil || len(detail.Events) != 0 || detail.SnapshotSequence != 7 || detail.LiveAfterSequence != 7 || detail.HasOlderEvents != hasHistory || detail.HasMoreLiveEvents || detail.Task.Status != domain.TaskStatusSucceeded {
				t.Fatalf("snapshot=%+v body calls=%d", detail, state.historyCalls)
			}
			wantBefore := int64(0)
			if hasHistory {
				wantBefore = 8
			}
			if detail.HistoryBeforeSequence != wantBefore {
				t.Fatalf("history cursor=%d", detail.HistoryBeforeSequence)
			}
		})
	}
}

func TestTaskSnapshotCursorAndLimitBoundaries(t *testing.T) {
	for _, query := range []string{"limit=0&after_sequence=0", "limit=0&before_sequence=0", "limit=0&after_sequence=", "limit=0&before_sequence=", "limit=-1", "limit=500", "limit=abc"} {
		if _, err := observeCursor(httptest.NewRequest(http.MethodGet, "/tasks/t?"+query, nil)); err == nil {
			t.Errorf("accepted %s", query)
		}
	}
	for query, want := range map[string]int{"": 200, "limit=0": 0, "limit=1": 1, "limit=499": 499} {
		got, err := observeCursor(httptest.NewRequest(http.MethodGet, "/tasks/t?"+query, nil))
		if err != nil || got.Limit != want {
			t.Errorf("%s: %+v %v", query, got, err)
		}
	}
}

func TestPanelHTTPSnapshotGzipPreservesSafeProjectionAndReview(t *testing.T) {
	fixture := newPanelIntegrationFixture(t, false)
	task, run := finishPanelReviewRun(t, fixture, openruntime.TurnResultSucceeded)
	panel := reviewPanel(t, fixture)
	result := postReview(t, panel, task.ID, openapi.ReviewTaskRequest{Meta: openapi.CommandMeta{IdempotencyKey: "snapshot-review", ExpectedVersion: task.Version}, RunID: run.ID, RunVersion: run.Version, Decision: "accepted", Note: "verified"}, nil)
	if result.Code != 200 {
		t.Fatalf("review status=%d", result.Code)
	}
	server := httptest.NewServer(panel.handler)
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	defer client.CloseIdleConnections()
	var original openapi.TaskReadModel
	for _, encoding := range []string{"identity", "gzip"} {
		req, _ := http.NewRequest(http.MethodGet, server.URL+openapi.ObserveTasksPath+"/"+task.ID+"?limit=0", nil)
		req.Header.Set("Accept-Encoding", encoding)
		req.AddCookie(fixture.cookie)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var reader io.Reader = resp.Body
		if encoding == "gzip" {
			if resp.Header.Get("Content-Encoding") != "gzip" {
				t.Fatal("missing gzip encoding")
			}
			zr, err := gzip.NewReader(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer zr.Close()
			reader = zr
		}
		body, err := io.ReadAll(reader)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Vary"), "Accept-Encoding") {
			t.Fatalf("status=%d headers=%v", resp.StatusCode, resp.Header)
		}
		for _, secret := range []string{"fencing_token", "requested_execution_json", "resolved_execution_json", "panel-worker-token", "idempotency_key"} {
			if strings.Contains(string(body), secret) {
				t.Fatalf("leaked %s", secret)
			}
		}
		var detail openapi.TaskReadModel
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Events == nil || len(detail.Events) != 0 || len(detail.RunAttempts) != 1 || len(detail.Messages) == 0 || detail.Review == nil || detail.Review.Decision != "accepted" || !detail.HasOlderEvents || detail.HistoryBeforeSequence != detail.SnapshotSequence+1 || detail.LiveAfterSequence != detail.SnapshotSequence {
			t.Fatalf("snapshot=%+v", detail)
		}
		if encoding == "identity" {
			original = detail
		} else if !reflect.DeepEqual(original, detail) {
			t.Fatal("compressed projection differs")
		}
	}
	req, _ := http.NewRequest(http.MethodGet, server.URL+openapi.ObserveTasksPath+"/"+task.ID+"?limit=0", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated snapshot status=%d", resp.StatusCode)
	}
}

func TestObserveGzipNegotiationAndScope(t *testing.T) {
	for _, tc := range []struct {
		encoding string
		gzip     bool
	}{
		{"", false}, {"identity", false}, {"gzip", true}, {"GZip; q=0.5", true}, {"br, gzip;q=0", false}, {"*;q=1", true}, {"gzip;q=0, *;q=1", false}, {"gzip;q=0.000", false}, {"gzip;q=1.000", true}, {"gzip;q=0.001", true}, {"gzip;q=-1", false}, {"gzip;q=2", false}, {"gzip;q=NaN", false}, {"gzip;q=invalid", false}, {"gzip;q=1, gzip;q=0", false}, {"gzip;level=1", false},
	} {
		t.Run(tc.encoding, func(t *testing.T) {
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "15")
				writeJSON(w, map[string]string{"state": "ok"})
			})
			req := httptest.NewRequest(http.MethodGet, openapi.ObserveHealthPath, nil)
			req.Header.Set("Accept-Encoding", tc.encoding)
			response := httptest.NewRecorder()
			response.Header().Set("Vary", "Origin")
			serveObserveJSON(next, response, req)
			if got := response.Header().Get("Content-Encoding") == "gzip"; got != tc.gzip {
				t.Fatalf("gzip=%v", got)
			}
			if tc.gzip && response.Header().Get("Content-Length") != "" {
				t.Fatal("stale uncompressed length")
			}
			if strings.Join(response.Header().Values("Vary"), ",") != "Origin,Accept-Encoding" {
				t.Fatalf("vary=%v", response.Header().Values("Vary"))
			}
		})
	}
	for _, path := range []string{openapi.ObserveEventsStreamPath, "/api/control/v1/tasks", "/api/console/v1/events"} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		serveObserveJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if w != recorder {
				t.Errorf("writer wrapped for %s", path)
			}
			writeJSON(w, map[string]bool{"ok": true})
		}), recorder, req)
		if recorder.Header().Get("Content-Encoding") != "" {
			t.Errorf("compressed %s", path)
		}
	}
}

func TestPanelHTTPSSEGzipOfferDoesNotDelayFirstFrame(t *testing.T) {
	fixture := newPanelIntegrationFixture(t, false)
	server := httptest.NewServer(panelIntegrationHandler(t, fixture))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+openapi.ObserveEventsStreamPath+"?mode=normal", nil)
	req.AddCookie(fixture.cookie)
	req.Header.Set("Accept-Encoding", "gzip")
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 || response.Header.Get("Content-Encoding") != "" || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("SSE status=%d headers=%v", response.StatusCode, response.Header)
	}
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "id: ") {
			return
		}
	}
	t.Fatalf("no live first frame before close/deadline: %v", scanner.Err())
}

func TestOverviewUsesLatestWorkersForReadiness(t *testing.T) {
	now := time.Now()
	base := &testPanelState{agents: []domain.AgentIdentity{{ID: "quiet"}}, workers: []domain.WorkerInstance{
		{ID: "quiet-current", AgentID: "quiet", Generation: 3, Status: domain.WorkerStatusOnline, LeaseUntil: now.Add(time.Hour)},
		{ID: "quiet-historical", AgentID: "quiet", Generation: 2, Status: domain.WorkerStatusOffline},
	}}
	// The legacy listing is an error so the endpoint cannot silently regress to
	// its historical, globally truncated ListWorkers read.
	state := &faultingPanelState{backendPanelState: &backendPanelState{testPanelState: base, backends: map[string][]openruntime.BackendRegistration{
		"quiet-current": {{BackendID: "local", Health: openruntime.BackendHealthy}},
	}}}
	panel := newAuthenticatedPanel(t, web.RoleOwner, state)
	req := httptest.NewRequest(http.MethodGet, openapi.ObserveOverviewPath, nil)
	req.AddCookie(panel.cookie)
	response := httptest.NewRecorder()
	panel.handler.ServeHTTP(response, req)
	var overview struct {
		Agents  []readyAgent              `json:"agents"`
		Workers []openapi.WorkerReadModel `json:"workers"`
	}
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d", response.Code)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if state.listWorkersCalls != 0 || len(overview.Workers) != 1 || overview.Workers[0].WorkerInstanceID != "quiet-current" || len(overview.Agents) != 1 || !overview.Agents[0].Readiness.Ready {
		t.Fatalf("overview=%+v legacy calls=%d", overview, state.listWorkersCalls)
	}
}
