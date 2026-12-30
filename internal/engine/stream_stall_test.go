package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// Unit test for streaming idle-timeout mechanics (cannot reasonably cover a
// >2m active stream in e2e). Verifies active streams survive past idleTimeout
// while silent stalled streams still time out promptly.
func TestStreamingHTTPClientIdleTimeout(t *testing.T) {
	idle := 120 * time.Millisecond

	t.Run("active_stream_exceeds_idle_timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			for i := range 6 {
				fmt.Fprintf(w, "data: chunk-%d\n\n", i)
				if fl != nil {
					fl.Flush()
				}
				select {
				case <-time.After(45 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
		}))
		defer srv.Close()

		c := newStreamingHTTPClient(idle)
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatalf("Get failed: %v", err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("active stream unexpectedly failed after exceeding idle timeout: %v", err)
		}
		if len(b) == 0 {
			t.Fatalf("expected streamed body")
		}
	})

	t.Run("stalled_stream_times_out", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "data: first\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		}))
		defer srv.Close()

		c := newStreamingHTTPClient(idle)
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatalf("Get failed: %v", err)
		}
		defer resp.Body.Close()
		start := time.Now()
		_, err = io.ReadAll(resp.Body)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on stalled stream, got %v (elapsed %v)", err, elapsed)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("stalled stream took too long to time out: %v", elapsed)
		}
	})
}
