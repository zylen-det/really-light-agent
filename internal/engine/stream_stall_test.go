package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/google"
	"really-light-agent/internal/session"
)

func TestGoogleStreamStallTimeoutAndRetryBehavior(t *testing.T) {
	for _, tc := range []struct {
		name             string
		sendInitialChunk bool
	}{
		{name: "stall_before_first_chunk", sendInitialChunk: false},
		{name: "stall_after_thought_chunk", sendInitialChunk: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if tc.sendInitialChunk {
					fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"thinking...\",\"thought\":true}]}}]}\n\n")
				}
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
			}))
			defer srv.Close()

			httpTimeout := 150 * time.Millisecond
			r := New(t.TempDir(), Config{
				Factory: func(ctx context.Context, cfg ModelConfig) (fantasy.LanguageModel, error) {
					p, err := google.New(
						google.WithGeminiAPIKey("test-key"),
						google.WithBaseURL(srv.URL),
						google.WithHTTPClient(&http.Client{Timeout: httpTimeout}),
					)
					if err != nil {
						return nil, err
					}
					return p.LanguageModel(ctx, cfg.Model)
				},
			})

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			start := time.Now()
			err := r.Run(ctx, session.Request{
				SessionID: "s1",
				CWD:       t.TempDir(),
				Model:     "gemini/gemini-flash-latest",
				Prompt:    "hello",
			}, func(session.Event) {})
			elapsed := time.Since(start)
			t.Logf("%s: hits=%d elapsed=%v err=%v", tc.name, hits.Load(), elapsed, err)
			if err == nil {
				t.Fatalf("expected error on stalled stream")
			}
		})
	}
}
