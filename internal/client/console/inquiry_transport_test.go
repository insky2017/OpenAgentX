package console

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"openagentx/internal/api"
	"openagentx/internal/domain"
)

func TestInquiryWritesAreNotRepeatedAfterLostReceipt(t *testing.T) {
	for _, operation := range []string{"dispatch", "cancel"} {
		for _, mode := range []string{"response_lost", "redirect"} {
			t.Run(operation+"/"+mode, func(t *testing.T) {
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/warm" {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					io.Copy(io.Discard, r.Body)
					n := requests.Add(1)
					if r.Header.Get("Idempotency-Key") != "durable-key" {
						t.Error("missing idempotency header")
					}
					if n > 1 {
						fmt.Fprint(w, `{}`)
						return
					}
					if mode == "redirect" {
						http.Redirect(w, r, "/duplicate", http.StatusTemporaryRedirect)
						return
					}
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
				}))
				defer server.Close()
				client := &Client{httpClient: server.Client(), baseURL: server.URL, localPeer: true}
				resp, err := client.httpClient.Get(server.URL + "/warm")
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				meta := api.CommandMeta{IdempotencyKey: "durable-key"}
				if operation == "dispatch" {
					_, err = client.Dispatch(context.Background(), api.CreateTaskRequest{Meta: meta, Inquiry: &domain.InquiryContext{}})
				} else {
					_, err = client.Cancel(context.Background(), "task", api.CancelTaskRequest{Meta: meta, OnlyQueued: true})
				}
				if err == nil || requests.Load() != 1 {
					t.Fatalf("err=%v writes=%d", err, requests.Load())
				}
			})
		}
	}
}
