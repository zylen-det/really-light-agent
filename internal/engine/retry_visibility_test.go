package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

type retryStatusPayload struct {
	Kind       string `json:"kind"`
	Attempt    int    `json:"attempt"`
	MaxRetries int    `json:"maxRetries"`
	DelayMS    int64  `json:"delayMs"`
	Reason     string `json:"reason"`
	StatusCode int    `json:"statusCode"`
}

func newMockOpenAICompatRunner(t *testing.T, srvURL string, tools ToolFactory) *Runner {
	t.Helper()
	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.Add(OpenAICompatible("mock", srvURL, []ModelInfo{{ID: "test-model"}})); err != nil {
		t.Fatal(err)
	}
	creds, err := OpenCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	return New(root, Config{
		Catalog:     cat,
		Credentials: creds,
		Tools:       tools,
	})
}

func writeSSEText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", text)
	fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func parseRetryStatuses(events []session.Event) ([]string, []retryStatusPayload) {
	var texts []string
	var payloads []retryStatusPayload
	for _, ev := range events {
		if ev.Type != "status" {
			continue
		}
		var p retryStatusPayload
		if json.Unmarshal(ev.Data, &p) == nil && p.Kind == "retry" {
			texts = append(texts, ev.Text)
			payloads = append(payloads, p)
		}
	}
	return texts, payloads
}

func TestFantasyRetry429WithRetryAfterThenSuccess(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After-Ms", "30")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded","type":"rate_limit_error"}}`))
			return
		}
		writeSSEText(w, "ok-after-429")
	}))
	defer srv.Close()

	runner := newMockOpenAICompatRunner(t, srv.URL, nil)
	var events []session.Event
	var reply strings.Builder
	err := runner.Run(context.Background(), session.Request{
		SessionID: "s-429",
		CWD:       t.TempDir(),
		Model:     "mock/test-model",
		Prompt:    "hello",
	}, func(ev session.Event) {
		events = append(events, ev)
		if ev.Type == "delta" {
			reply.WriteString(ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2", hits.Load())
	}
	if reply.String() != "ok-after-429" {
		t.Fatalf("reply = %q, want %q", reply.String(), "ok-after-429")
	}
	texts, payloads := parseRetryStatuses(events)
	if len(payloads) != 1 {
		t.Fatalf("retry status count = %d, want 1 (%#v)", len(payloads), texts)
	}
	p := payloads[0]
	if p.Attempt != 1 || p.MaxRetries != 3 {
		t.Fatalf("attempt/maxRetries = %d/%d, want 1/3", p.Attempt, p.MaxRetries)
	}
	if p.DelayMS != 30 {
		t.Fatalf("delayMs = %d, want 30", p.DelayMS)
	}
	if p.StatusCode != 429 || !strings.Contains(strings.ToLower(p.Reason), "429") {
		t.Fatalf("unexpected reason/statusCode: %+v", p)
	}
	if !strings.Contains(texts[0], "attempt 1/3") {
		t.Fatalf("unexpected status text: %q", texts[0])
	}
}

func TestFantasyRetryMultipleAttemptsAndExhaustion(t *testing.T) {
	t.Run("multiple_retries_then_success", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			n := hits.Add(1)
			if n <= 2 {
				w.Header().Set("Retry-After-Ms", "15")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"backend busy"}}`))
				return
			}
			writeSSEText(w, "recovered")
		}))
		defer srv.Close()

		runner := newMockOpenAICompatRunner(t, srv.URL, nil)
		var events []session.Event
		err := runner.Run(context.Background(), session.Request{
			SessionID: "s-multi",
			CWD:       t.TempDir(),
			Model:     "mock/test-model",
			Prompt:    "hello",
		}, func(ev session.Event) {
			events = append(events, ev)
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if hits.Load() != 3 {
			t.Fatalf("hits = %d, want 3", hits.Load())
		}
		_, payloads := parseRetryStatuses(events)
		if len(payloads) != 2 || payloads[0].Attempt != 1 || payloads[1].Attempt != 2 {
			t.Fatalf("unexpected retry attempts: %+v", payloads)
		}
	})

	t.Run("exhaustion_after_3_retries_surfaces_error", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			hits.Add(1)
			w.Header().Set("Retry-After-Ms", "10")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"still down"}}`))
		}))
		defer srv.Close()

		runner := newMockOpenAICompatRunner(t, srv.URL, nil)
		var events []session.Event
		err := runner.Run(context.Background(), session.Request{
			SessionID: "s-exhaust",
			CWD:       t.TempDir(),
			Model:     "mock/test-model",
			Prompt:    "hello",
		}, func(ev session.Event) {
			events = append(events, ev)
		})
		if err == nil {
			t.Fatal("expected error after exhausting retries")
		}
		if hits.Load() != 4 {
			t.Fatalf("hits = %d, want 4 (1 initial + 3 retries)", hits.Load())
		}
		_, payloads := parseRetryStatuses(events)
		if len(payloads) != 3 || payloads[0].Attempt != 1 || payloads[1].Attempt != 2 || payloads[2].Attempt != 3 {
			t.Fatalf("unexpected retry payloads: %+v", payloads)
		}
	})
}

func TestFantasyNoRetryOn401(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer srv.Close()

	runner := newMockOpenAICompatRunner(t, srv.URL, nil)
	var events []session.Event
	err := runner.Run(context.Background(), session.Request{
		SessionID: "s-401",
		CWD:       t.TempDir(),
		Model:     "mock/test-model",
		Prompt:    "hello",
	}, func(ev session.Event) {
		events = append(events, ev)
	})
	if err == nil {
		t.Fatal("expected error on 401")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1 (401 must not retry)", hits.Load())
	}
	_, payloads := parseRetryStatuses(events)
	if len(payloads) != 0 {
		t.Fatalf("expected 0 retry statuses on 401, got %+v", payloads)
	}
}

func TestFantasyCancelDuringRetryBackoff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		w.Header().Set("Retry-After-Ms", "5000")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
	}))
	defer srv.Close()

	runner := newMockOpenAICompatRunner(t, srv.URL, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	err := runner.Run(ctx, session.Request{
		SessionID: "s-cancel",
		CWD:       t.TempDir(),
		Model:     "mock/test-model",
		Prompt:    "hello",
	}, func(ev session.Event) {
		if _, payloads := parseRetryStatuses([]session.Event{ev}); len(payloads) == 1 {
			cancel()
		}
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if elapsed >= 1500*time.Millisecond {
		t.Fatalf("cancellation took %v, expected prompt return << 5s backoff", elapsed)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1 (must not retry after cancel)", hits.Load())
	}
}

type mockStreamModel struct {
	streamFn func(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error)
}

func (m *mockStreamModel) Provider() string { return "mock" }
func (m *mockStreamModel) Model() string    { return "mock-model" }
func (m *mockStreamModel) Generate(context.Context, fantasy.Call) (*fantasy.Response, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *mockStreamModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	return m.streamFn(ctx, call)
}
func (m *mockStreamModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *mockStreamModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, fmt.Errorf("not implemented")
}

func TestFantasyRetryPartialStreamResetAndSessionNoDuplicate(t *testing.T) {
	var attempts atomic.Int32
	model := &mockStreamModel{
		streamFn: func(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			n := attempts.Add(1)
			return func(yield func(fantasy.StreamPart) bool) {
				if n == 1 {
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t1"}) {
						return
					}
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t1", Delta: "partial-"}) {
						return
					}
					yield(fantasy.StreamPart{
						Type: fantasy.StreamPartTypeError,
						Error: &fantasy.ProviderError{
							StatusCode:      http.StatusInternalServerError,
							Message:         "stream interrupted",
							ResponseHeaders: map[string]string{"retry-after-ms": "15"},
						},
					})
					return
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t2"}) {
					return
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t2", Delta: "full-response"}) {
					return
				}
				yield(fantasy.StreamPart{
					Type:         fantasy.StreamPartTypeFinish,
					FinishReason: fantasy.FinishReasonStop,
					Usage:        fantasy.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5},
				})
			}, nil
		},
	}

	root := t.TempDir()
	runner := New(root, Config{
		Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) {
			return model, nil
		},
	})
	mgr, err := session.New(root, runner)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := mgr.Create(root, "mock/mock-model", "")
	if err != nil {
		t.Fatal(err)
	}
	_, ch, cancelSub, err := mgr.Subscribe(sess.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelSub()

	turnID, err := mgr.Submit(sess.ID, "", "hello", "")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []session.Event
	timeout := time.After(5 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-ch:
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			if ev.Type == "turn_end" && ev.TurnID == turnID {
				done = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for turn_end")
		}
	}

	snap, err := mgr.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Text != "full-response" {
		t.Fatalf("session text = %q, want %q (partial- must not be duplicated)", snap.Text, "full-response")
	}
	texts, payloads := parseRetryStatuses(events)
	if len(payloads) != 1 || payloads[0].Attempt != 1 {
		t.Fatalf("unexpected retry statuses: texts=%v payloads=%+v", texts, payloads)
	}
	wantMsgID := turnID + ":s0"
	var seenStart, seenReset, seenEnd bool
	for _, ev := range events {
		switch ev.Type {
		case "message_start":
			if ev.MessageID == wantMsgID && ev.Attempt == 1 {
				seenStart = true
			}
		case "message_reset":
			if ev.MessageID == wantMsgID && ev.Attempt == 2 && ev.Status == string(session.StatusRetrying) {
				seenReset = true
			}
		case "message_end":
			if ev.MessageID == wantMsgID && ev.Attempt == 2 && ev.Status == string(session.StatusComplete) {
				seenEnd = true
			}
		}
	}
	if !seenStart || !seenReset || !seenEnd {
		t.Fatalf("missing message lifecycle events: start=%t reset=%t end=%t", seenStart, seenReset, seenEnd)
	}
	hist, err := mgr.History(sess.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range hist {
		if strings.Contains(entry.Text, "partial-") {
			t.Fatalf("failed retry attempt persisted in history: %+v", entry)
		}
	}
}

func TestFantasyRetryPerStepCounterResetWithTools(t *testing.T) {
	var step1Attempts, step2Attempts, toolRuns atomic.Int32
	model := &mockStreamModel{
		streamFn: func(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			hasToolResult := false
			for _, msg := range call.Prompt {
				if msg.Role == fantasy.MessageRoleTool {
					hasToolResult = true
					break
				}
			}
			if !hasToolResult {
				if step1Attempts.Add(1) == 1 {
					return nil, &fantasy.ProviderError{
						StatusCode:      http.StatusTooManyRequests,
						Message:         "rate limited step 1",
						ResponseHeaders: map[string]string{"retry-after-ms": "15"},
					}
				}
				return func(yield func(fantasy.StreamPart) bool) {
					if !yield(fantasy.StreamPart{
						Type:          fantasy.StreamPartTypeToolCall,
						ID:            "call-1",
						ToolCallName:  "echo",
						ToolCallInput: `{"v":"hi"}`,
					}) {
						return
					}
					yield(fantasy.StreamPart{
						Type:         fantasy.StreamPartTypeFinish,
						FinishReason: fantasy.FinishReasonToolCalls,
					})
				}, nil
			}
			if step2Attempts.Add(1) == 1 {
				return nil, &fantasy.ProviderError{
					StatusCode:      http.StatusTooManyRequests,
					Message:         "rate limited step 2",
					ResponseHeaders: map[string]string{"retry-after-ms": "15"},
				}
			}
			return func(yield func(fantasy.StreamPart) bool) {
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t1"}) {
					return
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t1", Delta: "done"}) {
					return
				}
				yield(fantasy.StreamPart{
					Type:         fantasy.StreamPartTypeFinish,
					FinishReason: fantasy.FinishReasonStop,
				})
			}, nil
		},
	}

	root := t.TempDir()
	runner := New(root, Config{
		Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) {
			return model, nil
		},
		Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
			return []fantasy.AgentTool{
				fantasy.NewAgentTool("echo", "echo", func(ctx context.Context, in map[string]any, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
					toolRuns.Add(1)
					return fantasy.NewTextResponse("ok"), nil
				}),
			}, nil
		},
	})

	var events []session.Event
	err := runner.Run(context.Background(), session.Request{
		SessionID: "s-steps",
		CWD:       root,
		Model:     "mock/mock-model",
		Prompt:    "use tool",
	}, func(ev session.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if toolRuns.Load() != 1 {
		t.Fatalf("toolRuns = %d, want 1", toolRuns.Load())
	}
	_, payloads := parseRetryStatuses(events)
	if len(payloads) != 2 {
		t.Fatalf("retry status count = %d, want 2 (%+v)", len(payloads), payloads)
	}
	if payloads[0].Attempt != 1 || payloads[1].Attempt != 1 {
		t.Fatalf("expected per-step attempt reset to 1 on both steps, got %+v", payloads)
	}
	resetsByMsg := map[string]int{}
	endsByMsg := map[string]int{}
	for _, ev := range events {
		switch ev.Type {
		case "message_reset":
			resetsByMsg[ev.MessageID] = ev.Attempt
		case "message_end":
			endsByMsg[ev.MessageID] = ev.Attempt
		}
	}
	if resetsByMsg["s0"] != 2 || endsByMsg["s0"] != 2 {
		t.Fatalf("unexpected s0 lifecycle reset=%#v end=%#v", resetsByMsg, endsByMsg)
	}
	if resetsByMsg["s1"] != 2 || endsByMsg["s1"] != 2 {
		t.Fatalf("unexpected s1 lifecycle reset=%#v end=%#v", resetsByMsg, endsByMsg)
	}
}
