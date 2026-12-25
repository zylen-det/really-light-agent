package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
)

type e2eStreamModel struct {
	provider   string
	model      string
	streamFn   func(context.Context, fantasy.Call) (fantasy.StreamResponse, error)
	generateFn func(context.Context, fantasy.Call) (*fantasy.Response, error)
}

func (m *e2eStreamModel) Provider() string {
	if m.provider != "" {
		return m.provider
	}
	return "mock"
}

func (m *e2eStreamModel) Model() string {
	if m.model != "" {
		return m.model
	}
	return "test-model"
}

func (m *e2eStreamModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	if m.generateFn != nil {
		return m.generateFn(ctx, call)
	}
	return nil, errors.New("generate not implemented")
}

func (m *e2eStreamModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	return m.streamFn(ctx, call)
}

func (m *e2eStreamModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, errors.New("not implemented")
}

func (m *e2eStreamModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, errors.New("not implemented")
}

func newE2ESessionEnv(t *testing.T, model *e2eStreamModel, ctxWindow int64) (*session.Manager, *engine.Runner, string, string) {
	t.Helper()
	root := t.TempDir()
	workDir := t.TempDir()
	if ctxWindow <= 0 {
		ctxWindow = 64000
	}
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.Add(engine.ProviderConfig{
		ID:        "mock",
		Name:      "mock",
		Protocol:  "openai-compatible",
		BaseURL:   "http://127.0.0.1:0/v1",
		Connected: true,
		Models:    []engine.ModelInfo{{ID: "test-model", ContextWindow: ctxWindow}},
	}); err != nil {
		t.Fatal(err)
	}
	creds, err := engine.OpenCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	ts := tools.New(root)
	t.Cleanup(func() { _ = ts.Close() })
	r := engine.New(root, engine.Config{
		Catalog:     cat,
		Credentials: creds,
		Factory: func(context.Context, engine.ModelConfig) (fantasy.LanguageModel, error) {
			return model, nil
		},
		Tools:       ts.Tools,
		SkillLookup: ts.SkillContent,
	})
	mgr, err := session.New(filepath.Join(root, "sessions"), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr, r, root, workDir
}

func collectUntilTurnEnd(t *testing.T, ch <-chan session.Event, turnID string, timeout time.Duration) []session.Event {
	t.Helper()
	deadline := time.After(timeout)
	var out []session.Event
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("event channel closed before turn_end (%q)", turnID)
			}
			out = append(out, ev)
			if ev.Type == "turn_end" && (turnID == "" || ev.TurnID == turnID) {
				return out
			}
		case <-deadline:
			t.Fatalf("timed out waiting for turn_end (%q); got %d events", turnID, len(out))
		}
	}
}

func foldSessionEvents(events []session.Event) (textsByMsg map[string]string, thoughtsByMsg map[string]string, toolsByMsg map[string]map[string]string, orderedText string) {
	textsByMsg = map[string]string{}
	thoughtsByMsg = map[string]string{}
	toolsByMsg = map[string]map[string]string{}
	var order []string
	seenOrder := map[string]bool{}
	dropMsg := func(mid string) {
		delete(textsByMsg, mid)
		delete(thoughtsByMsg, mid)
		delete(toolsByMsg, mid)
		for i, k := range order {
			if k == mid {
				order = append(order[:i], order[i+1:]...)
				delete(seenOrder, mid)
				break
			}
		}
	}
	ensureOrder := func(mid string) {
		if mid != "" && !seenOrder[mid] {
			seenOrder[mid] = true
			order = append(order, mid)
		}
	}
	for _, ev := range events {
		switch ev.Type {
		case "message_reset":
			dropMsg(ev.MessageID)
		case "delta", "text", "token":
			ensureOrder(ev.MessageID)
			textsByMsg[ev.MessageID] += ev.Text
		case "message":
			if ev.Role != "user" && ev.Role != "system" && ev.Status != string(session.StatusFailed) && ev.Status != string(session.StatusDiscarded) {
				ensureOrder(ev.MessageID)
				if _, exists := textsByMsg[ev.MessageID]; !exists {
					textsByMsg[ev.MessageID] = ev.Text
				} else if ev.MessageID == "" {
					textsByMsg[ev.MessageID] += ev.Text
				}
			}
		case "reasoning_delta":
			thoughtsByMsg[ev.MessageID] += ev.Text
		case "reasoning_end":
			thoughtsByMsg[ev.MessageID] = ev.Text
		case "tool_start", "tool_input":
			var d struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if json.Unmarshal(ev.Data, &d) == nil && d.ID != "" {
				if toolsByMsg[ev.MessageID] == nil {
					toolsByMsg[ev.MessageID] = map[string]string{}
				}
				toolsByMsg[ev.MessageID][d.ID] = "started:" + d.Name
			}
		case "tool_end":
			var d struct {
				Data struct {
					ToolCallID string `json:"tool_call_id"`
				} `json:"data"`
			}
			if json.Unmarshal(ev.Data, &d) == nil && d.Data.ToolCallID != "" {
				if toolsByMsg[ev.MessageID] == nil {
					toolsByMsg[ev.MessageID] = map[string]string{}
				}
				toolsByMsg[ev.MessageID][d.Data.ToolCallID] = "done"
			}
		}
	}
	var b strings.Builder
	for _, mid := range order {
		b.WriteString(textsByMsg[mid])
	}
	return textsByMsg, thoughtsByMsg, toolsByMsg, b.String()
}

func flattenFantasyPrompt(prompt fantasy.Prompt) string {
	var b strings.Builder
	for _, msg := range prompt {
		b.WriteString(string(msg.Role))
		b.WriteString(":")
		for _, part := range msg.Content {
			switch p := part.(type) {
			case fantasy.TextPart:
				b.WriteString(p.Text)
			case fantasy.ToolCallPart:
				b.WriteString("[call:" + p.ToolName + ":" + p.Input + "]")
			case fantasy.ToolResultPart:
				if tp, ok := p.Output.(fantasy.ToolResultOutputContentText); ok {
					b.WriteString("[result:" + tp.Text + "]")
				}
			}
			b.WriteString(" ")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func readSessionHistoryFile(t *testing.T, root, sessID string) []session.Entry {
	t.Helper()
	p := filepath.Join(root, "sessions", sessID, "history.jsonl")
	entries, err := session.ReadHistory(p)
	if err != nil {
		t.Fatalf("ReadHistory(%s): %v", p, err)
	}
	return entries
}

// Required E2E #1 (+ CLI --json / plain output):
// Flushed-boundary retry resets reasoning+text+pending tool and converges across ACP WS, history.jsonl, next LLM context, disk tools, and CLI binary.
func TestFlushedBoundaryRetryResetConvergesAcrossLayersE2E(t *testing.T) {
	t.Run("flushed_boundary_tool_and_acp_ws_convergence", func(t *testing.T) {
		var turn atomic.Int32
		var step0Attempts atomic.Int32
		var turn2PromptMu sync.Mutex
		var turn2Prompt string

		model := &e2eStreamModel{
			streamFn: func(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
				if turn.Load() == 2 {
					turn2PromptMu.Lock()
					turn2Prompt = flattenFantasyPrompt(call.Prompt)
					turn2PromptMu.Unlock()
					return func(yield func(fantasy.StreamPart) bool) {
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t2"}) {
							return
						}
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t2", Delta: "turn2-confirmed"}) {
							return
						}
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
					}, nil
				}

				hasToolResult := false
				for _, msg := range call.Prompt {
					if msg.Role == fantasy.MessageRoleTool {
						hasToolResult = true
						break
					}
				}
				if !hasToolResult {
					n := step0Attempts.Add(1)
					return func(yield func(fantasy.StreamPart) bool) {
						if n == 1 {
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: "r1"}) {
								return
							}
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: "r1", Delta: "bad thought"}) {
								return
							}
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningEnd, ID: "r1"}) {
								return
							}
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t1"}) {
								return
							}
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t1", Delta: "partial-attempt-1 "}) {
								return
							}
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "t1"}) {
								return
							}
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputStart, ID: "call-bad", ToolCallName: "write"}) {
								return
							}
							if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputDelta, ID: "call-bad", Delta: `{"path":"should_not_exist.txt","content":"bad"}`}) {
								return
							}
							yield(fantasy.StreamPart{
								Type: fantasy.StreamPartTypeError,
								Error: &fantasy.ProviderError{
									StatusCode:      http.StatusInternalServerError,
									Message:         "stream interrupted after flush",
									ResponseHeaders: map[string]string{"retry-after-ms": "15"},
								},
							})
							return
						}
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: "r2"}) {
							return
						}
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: "r2", Delta: "clean thought"}) {
							return
						}
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningEnd, ID: "r2"}) {
							return
						}
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t2"}) {
							return
						}
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t2", Delta: "final-step0 "}) {
							return
						}
						if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "t2"}) {
							return
						}
						if !yield(fantasy.StreamPart{
							Type:          fantasy.StreamPartTypeToolCall,
							ID:            "call-ok",
							ToolCallName:  "write",
							ToolCallInput: `{"path":"created.txt","content":"from-attempt-2"}`,
						}) {
							return
						}
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls})
					}, nil
				}
				return func(yield func(fantasy.StreamPart) bool) {
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t3"}) {
						return
					}
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t3", Delta: "all done"}) {
						return
					}
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			},
		}

		mgr, _, root, workDir := newE2ESessionEnv(t, model, 64000)
		h := acp.NewEditorAdapter(mgr)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		addrCh := make(chan string, 1)
		go func() {
			_ = acp.ListenAndServeReady(ctx, "127.0.0.1:0", h, acp.Auth{}, func(addr string) { addrCh <- addr })
		}()
		wsURL := "ws://" + <-addrCh

		c1, err := acp.DialWebSocket(ctx, wsURL, "")
		if err != nil {
			t.Fatal(err)
		}
		defer c1.Close()
		go func() { _ = c1.Serve(ctx) }()
		if _, err := c1.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
			t.Fatal(err)
		}
		var liveMu sync.Mutex
		var liveUpdates []map[string]any
		idleCh := make(chan struct{}, 4)
		c1.SetHandler(acp.HandlerFunc(func(_ context.Context, r acp.Request) (any, error) {
			if r.Method == "session/update" {
				var p struct {
					Update map[string]any `json:"update"`
				}
				if json.Unmarshal(r.Params, &p) == nil {
					liveMu.Lock()
					liveUpdates = append(liveUpdates, p.Update)
					if p.Update["sessionUpdate"] == "state_update" && p.Update["state"] == "idle" {
						select {
						case idleCh <- struct{}{}:
						default:
						}
					}
					liveMu.Unlock()
				}
			}
			return nil, nil
		}))

		createdRaw, err := c1.Call(ctx, "session/new", map[string]any{"cwd": workDir, "model": "mock/test-model"})
		if err != nil {
			t.Fatal(err)
		}
		var created struct {
			SessionID string `json:"sessionId"`
		}
		b, _ := json.Marshal(createdRaw)
		_ = json.Unmarshal(b, &created)

		turn.Store(1)
		if _, err := c1.Call(ctx, "session/prompt", map[string]any{"sessionId": created.SessionID, "prompt": "write created.txt"}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-idleCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Turn 1 idle")
		}

		// Verify disk side effects: attempt-1 tool did NOT execute; attempt-2 tool executed once.
		if _, err := os.Stat(filepath.Join(workDir, "should_not_exist.txt")); !os.IsNotExist(err) {
			t.Fatalf("failed-attempt tool wrote should_not_exist.txt (err=%v)", err)
		}
		gotFile, err := os.ReadFile(filepath.Join(workDir, "created.txt"))
		if err != nil || string(gotFile) != "from-attempt-2" {
			t.Fatalf("created.txt = %q (err=%v), want from-attempt-2", string(gotFile), err)
		}

		// Verify live ACP updates after folding message_reset contain 1 copy and no failed content.
		liveMu.Lock()
		updatesCopy := append([]map[string]any(nil), liveUpdates...)
		liveMu.Unlock()
		liveTexts := map[string]string{}
		liveThoughts := map[string]string{}
		var liveOrder []string
		seenLiveID := map[string]bool{}
		sawReset := false
		textOfBlocks := func(v any) string {
			arr, _ := v.([]any)
			var out string
			for _, item := range arr {
				m, _ := item.(map[string]any)
				if txt, ok := m["text"].(string); ok {
					out += txt
				}
			}
			return out
		}
		for _, u := range updatesCopy {
			kind, _ := u["sessionUpdate"].(string)
			mid, _ := u["messageId"].(string)
			switch kind {
			case "agent_message":
				txt := textOfBlocks(u["content"])
				if txt == "" {
					sawReset = true
				}
				liveTexts[mid] = txt
			case "agent_message_chunk":
				if !seenLiveID[mid] {
					seenLiveID[mid] = true
					liveOrder = append(liveOrder, mid)
				}
				c, _ := u["content"].(map[string]any)
				txt, _ := c["text"].(string)
				liveTexts[mid] += txt
			case "agent_thought_chunk":
				c, _ := u["content"].(map[string]any)
				txt, _ := c["text"].(string)
				liveThoughts[mid] += txt
			case "agent_thought":
				liveThoughts[mid] = textOfBlocks(u["content"])
			}
		}
		if !sawReset {
			t.Fatalf("expected live message_reset in ACP updates: %#v", updatesCopy)
		}
		joinedLive := ""
		for _, mid := range liveOrder {
			joinedLive += liveTexts[mid]
		}
		if strings.Contains(joinedLive, "partial-attempt-1") || !strings.Contains(joinedLive, "final-step0 all done") {
			t.Fatalf("unexpected live folded text %q (all=%#v)", joinedLive, liveTexts)
		}
		joinedThoughts := ""
		for _, v := range liveThoughts {
			joinedThoughts += v
		}
		if strings.Contains(joinedThoughts, "bad thought") || !strings.Contains(joinedThoughts, "clean thought") {
			t.Fatalf("unexpected live folded thoughts %q (all=%#v)", joinedThoughts, liveThoughts)
		}

		// Verify history.jsonl has 1 copy of final text and 0 failed-attempt / retrying entries.
		entries := readSessionHistoryFile(t, root, created.SessionID)
		rawHistBytes, _ := os.ReadFile(filepath.Join(root, "sessions", created.SessionID, "history.jsonl"))
		rawHist := string(rawHistBytes)
		if strings.Contains(rawHist, "partial-attempt-1") || strings.Contains(rawHist, "bad thought") || strings.Contains(rawHist, "should_not_exist") {
			t.Fatalf("failed retry attempt leaked into history.jsonl:\n%s", rawHist)
		}
		var step0Count, step1Count int
		for _, e := range entries {
			if e.Status == string(session.StatusRetrying) || e.Status == string(session.StatusDiscarded) {
				t.Fatalf("unexpected non-final status in history.jsonl: %+v", e)
			}
			if e.Type == "message" && e.Role == "assistant" {
				if e.Text == "final-step0 " {
					step0Count++
				}
				if e.Text == "all done" {
					step1Count++
				}
			}
		}
		if step0Count != 1 || step1Count != 1 {
			t.Fatalf("expected single copy of step 0 (%d) and step 1 (%d) text in history.jsonl:\n%s", step0Count, step1Count, rawHist)
		}

		// Turn 2: verify next LLM request receives 1 clean copy and zero failed attempt content.
		turn.Store(2)
		if _, err := c1.Call(ctx, "session/prompt", map[string]any{"sessionId": created.SessionID, "prompt": "verify context"}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-idleCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Turn 2 idle")
		}
		turn2PromptMu.Lock()
		gotPrompt := turn2Prompt
		turn2PromptMu.Unlock()
		if strings.Contains(gotPrompt, "partial-attempt-1") || strings.Contains(gotPrompt, "should_not_exist") {
			t.Fatalf("Turn 2 LLM prompt contained failed attempt:\n%s", gotPrompt)
		}
		if strings.Count(gotPrompt, "final-step0 ") != 1 || strings.Count(gotPrompt, "all done") != 1 {
			t.Fatalf("Turn 2 LLM prompt did not contain single copy of Turn 1 output:\n%s", gotPrompt)
		}
	})

	t.Run("compiled_binary_cli_json_and_plain_retry_e2e", func(t *testing.T) {
		bin := buildRLABinary(t)
		var hits atomic.Int32
		llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
			case "/v1/chat/completions":
				n := hits.Add(1)
				if n%2 == 1 {
					w.Header().Set("Retry-After-Ms", "15")
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":{"message":"transient busy"}}`))
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"cli-retry-ok\"},\"finish_reason\":null}]}\n\n")
				fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":3,\"total_tokens\":8}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			default:
				http.NotFound(w, r)
			}
		}))
		defer llm.Close()

		stateDir := t.TempDir()
		urlFile := filepath.Join(t.TempDir(), "daemon.url")
		provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"test-model"}]}}`, llm.URL+"/v1")
		if err := os.WriteFile(filepath.Join(stateDir, "providers.json"), []byte(provJSON), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		daemonCmd := exec.CommandContext(ctx, bin, "--state", stateDir, "--serve", "127.0.0.1:0", "--url-file", urlFile)
		if err := daemonCmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = daemonCmd.Process.Kill()
			_ = daemonCmd.Wait()
		}()
		var daemonURL string
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if b, err := os.ReadFile(urlFile); err == nil && strings.TrimSpace(string(b)) != "" {
				daemonURL = strings.TrimSpace(string(b))
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if daemonURL == "" {
			t.Fatal("daemon url-file not ready")
		}

		// Plain stdout mode via --connect: single clean answer despite 503 retry.
		plainCmd := exec.CommandContext(ctx, bin, "--state", stateDir, "--connect", daemonURL, "--model", "local/test-model", "say ok")
		plainOut, err := plainCmd.Output()
		if err != nil {
			t.Fatalf("plain cli failed: %v", err)
		}
		if string(plainOut) != "cli-retry-ok\n" {
			t.Fatalf("plain stdout = %q, want %q", string(plainOut), "cli-retry-ok\n")
		}

		// --json mode via --connect: JSONL includes messageId, status(retry), delta, message_end, turn_end.
		jsonCmd := exec.CommandContext(ctx, bin, "--state", stateDir, "--connect", daemonURL, "--model", "local/test-model", "--json", "say ok json")
		jsonOut, err := jsonCmd.Output()
		if err != nil {
			t.Fatalf("--json cli failed: %v", err)
		}
		var parsed []session.Event
		sc := bufio.NewScanner(bytes.NewReader(jsonOut))
		for sc.Scan() {
			var ev session.Event
			if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
				t.Fatalf("invalid jsonl line %q: %v", sc.Text(), err)
			}
			parsed = append(parsed, ev)
		}
		var sawRetryStatus, sawMsgEnd, sawTurnEnd bool
		_, _, _, folded := foldSessionEvents(parsed)
		for _, ev := range parsed {
			if ev.Type == "status" && strings.Contains(string(ev.Data), `"retry"`) {
				sawRetryStatus = true
			}
			if ev.Type == "message_end" && ev.Status == string(session.StatusComplete) && ev.MessageID != "" {
				sawMsgEnd = true
			}
			if ev.Type == "turn_end" {
				sawTurnEnd = true
			}
		}
		if !sawRetryStatus || !sawMsgEnd || !sawTurnEnd || folded != "cli-retry-ok" {
			t.Fatalf("unexpected --json output: retry=%t end=%t turnEnd=%t folded=%q raw:\n%s", sawRetryStatus, sawMsgEnd, sawTurnEnd, folded, string(jsonOut))
		}
	})

	t.Run("cli_stream_printer_discards_on_reset_and_error", func(t *testing.T) {
		origStdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		p := newCLIStreamPrinter(false)
		p.handle(session.Event{Type: "message_start", TurnID: "t1", MessageID: "t1:s0", Attempt: 1}, "t1")
		p.handle(session.Event{Type: "delta", TurnID: "t1", MessageID: "t1:s0", Attempt: 1, Text: "partial-stale-"}, "t1")
		p.handle(session.Event{Type: "message_reset", TurnID: "t1", MessageID: "t1:s0", Attempt: 2, Status: "retrying"}, "t1")
		p.handle(session.Event{Type: "delta", TurnID: "t1", MessageID: "t1:s0", Attempt: 2, Text: "clean-final"}, "t1")
		p.handle(session.Event{Type: "message_end", TurnID: "t1", MessageID: "t1:s0", Attempt: 2, Status: "complete"}, "t1")
		// Also test partial step aborted cleanly by failed message_end + failed turn_end.
		p.handle(session.Event{Type: "message_start", TurnID: "t1", MessageID: "t1:s1", Attempt: 1}, "t1")
		p.handle(session.Event{Type: "delta", TurnID: "t1", MessageID: "t1:s1", Attempt: 1, Text: "failed-s1"}, "t1")
		p.handle(session.Event{Type: "message_end", TurnID: "t1", MessageID: "t1:s1", Attempt: 1, Status: "failed"}, "t1")
		p.handle(session.Event{Type: "turn_end", TurnID: "t1", Text: "error", Data: json.RawMessage(`{"status":"error"}`)}, "t1")
		_ = w.Close()
		os.Stdout = origStdout
		outBytes, _ := io.ReadAll(r)
		_ = r.Close()
		got := string(outBytes)
		if got != "clean-final\n" {
			t.Fatalf("cliStreamPrinter plain stdout = %q, want %q", got, "clean-final\n")
		}
	})
}

// Required E2E #2: Mid-stream reconnect / late attach after retry converges identically without duplicate or lost deltas.
func TestReconnectMidStreamConvergesAcrossSubscribersE2E(t *testing.T) {
	var attempts atomic.Int32
	midEntered := make(chan struct{})
	midRelease := make(chan struct{})
	var midOnce sync.Once

	model := &e2eStreamModel{
		streamFn: func(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			n := attempts.Add(1)
			return func(yield func(fantasy.StreamPart) bool) {
				if n == 1 {
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t1"}) {
						return
					}
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t1", Delta: "attempt1-stale-"}) {
						return
					}
					yield(fantasy.StreamPart{
						Type: fantasy.StreamPartTypeError,
						Error: &fantasy.ProviderError{
							StatusCode:      http.StatusInternalServerError,
							Message:         "drop",
							ResponseHeaders: map[string]string{"retry-after-ms": "15"},
						},
					})
					return
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t2"}) {
					return
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t2", Delta: "partA-"}) {
					return
				}
				midOnce.Do(func() { close(midEntered) })
				<-midRelease
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t2", Delta: "partB-end"}) {
					return
				}
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
			}, nil
		},
	}

	mgr, _, _, workDir := newE2ESessionEnv(t, model, 64000)
	snap, err := mgr.Create(workDir, "mock/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	_, ch1, cancel1, err := mgr.Subscribe(snap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel1()

	turnID, err := mgr.Submit(snap.ID, "", "stream something", "")
	if err != nil {
		t.Fatal(err)
	}
	// Wait until attempt 2 has streamed "partA-" and is mid-step.
	<-midEntered
	var resetSeq uint64
	var sub1Pre []session.Event
	deadline := time.After(3 * time.Second)
	for seenPartA := false; !seenPartA; {
		select {
		case ev := <-ch1:
			sub1Pre = append(sub1Pre, ev)
			if ev.Type == "message_reset" {
				resetSeq = ev.Seq
			}
			if ev.Type == "delta" && strings.Contains(ev.Text, "partA-") {
				seenPartA = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for sub1 to observe partA-")
		}
	}
	if resetSeq == 0 {
		t.Fatalf("expected message_reset seq on sub1; events=%+v", sub1Pre)
	}

	// Open late subscribers mid-stream across all subscription modes.
	_, chFull, cancelFull, err := mgr.Subscribe(snap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelFull()

	_, chCursor, cancelCursor, err := mgr.Subscribe(snap.ID, resetSeq)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelCursor()

	_, winInit, chWin, cancelWin, err := mgr.SubscribeWindow(snap.ID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelWin()

	// Also attach ACP v2 session/load mid-turn.
	h := acp.NewEditorAdapter(mgr)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addrCh := make(chan string, 1)
	go func() {
		_ = acp.ListenAndServeReady(ctx, "127.0.0.1:0", h, acp.Auth{}, func(addr string) { addrCh <- addr })
	}()
	wsClient, err := acp.DialWebSocket(ctx, "ws://"+<-addrCh, "")
	if err != nil {
		t.Fatal(err)
	}
	defer wsClient.Close()
	go func() { _ = wsClient.Serve(ctx) }()
	if _, err := wsClient.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	var acpMu sync.Mutex
	var acpUpdates []map[string]any
	acpIdle := make(chan struct{}, 2)
	wsClient.SetHandler(acp.HandlerFunc(func(_ context.Context, r acp.Request) (any, error) {
		if r.Method == "session/update" {
			var p struct {
				Update map[string]any `json:"update"`
			}
			if json.Unmarshal(r.Params, &p) == nil {
				acpMu.Lock()
				acpUpdates = append(acpUpdates, p.Update)
				if p.Update["sessionUpdate"] == "state_update" && p.Update["state"] == "idle" {
					select {
					case acpIdle <- struct{}{}:
					default:
					}
				}
				acpMu.Unlock()
			}
		}
		return nil, nil
	}))
	if _, err := wsClient.Call(ctx, "session/load", map[string]any{
		"sessionId":  snap.ID,
		"replayFrom": map[string]any{"type": "recent", "limit": 80},
	}); err != nil {
		t.Fatal(err)
	}

	// Release mid-stream gate and collect all channels until turn_end.
	close(midRelease)

	sub1Events := append(sub1Pre, collectUntilTurnEnd(t, ch1, turnID, 3*time.Second)...)
	subFullEvents := collectUntilTurnEnd(t, chFull, turnID, 3*time.Second)
	subCursorEvents := collectUntilTurnEnd(t, chCursor, turnID, 3*time.Second)
	subWinEvents := append(winInit, collectUntilTurnEnd(t, chWin, turnID, 3*time.Second)...)

	select {
	case <-acpIdle:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ACP mid-stream subscriber idle")
	}

	for name, evs := range map[string][]session.Event{
		"sub1":      sub1Events,
		"subFull":   subFullEvents,
		"subCursor": subCursorEvents,
		"subWindow": subWinEvents,
	} {
		var prevSeq uint64
		for _, ev := range evs {
			if ev.Seq > 0 && ev.Seq < prevSeq {
				t.Fatalf("%s non-monotonic seq %d after %d", name, ev.Seq, prevSeq)
			}
			if ev.Seq > 0 {
				prevSeq = ev.Seq
			}
		}
		_, _, _, folded := foldSessionEvents(evs)
		if folded != "partA-partB-end" {
			t.Fatalf("%s converged text = %q, want %q", name, folded, "partA-partB-end")
		}
	}

	acpMu.Lock()
	var acpFolded strings.Builder
	for _, u := range acpUpdates {
		switch u["sessionUpdate"] {
		case "message_reset":
			acpFolded.Reset()
		case "agent_message_chunk":
			c, _ := u["content"].(map[string]any)
			txt, _ := c["text"].(string)
			acpFolded.WriteString(txt)
		}
	}
	acpMu.Unlock()
	if acpFolded.String() != "partA-partB-end" {
		t.Fatalf("ACP WS mid-stream load text = %q, want %q", acpFolded.String(), "partA-partB-end")
	}
}

// Required E2E #3: Fork during an in-flight activeStep excludes uncommitted buffer and remains isolated through parent retry/completion.
func TestForkDuringInFlightStepExcludesUncommittedActiveStepE2E(t *testing.T) {
	var parentAttempt atomic.Int32
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	model := &e2eStreamModel{
		streamFn: func(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			txt := flattenFantasyPrompt(call.Prompt)
			if strings.Contains(txt, "fork question") {
				return func(yield func(fantasy.StreamPart) bool) {
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "f1"}) {
						return
					}
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "f1", Delta: "fork-final"}) {
						return
					}
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			}
			n := parentAttempt.Add(1)
			return func(yield func(fantasy.StreamPart) bool) {
				if n == 1 {
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "p1"}) {
						return
					}
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "p1", Delta: "uncommitted-inflight-"}) {
						return
					}
					once.Do(func() { close(inFlight) })
					<-release
					yield(fantasy.StreamPart{
						Type: fantasy.StreamPartTypeError,
						Error: &fantasy.ProviderError{
							StatusCode:      http.StatusInternalServerError,
							Message:         "fail after fork",
							ResponseHeaders: map[string]string{"retry-after-ms": "15"},
						},
					})
					return
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "p2"}) {
					return
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "p2", Delta: "parent-final"}) {
					return
				}
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
			}, nil
		},
	}

	mgr, _, root, workDir := newE2ESessionEnv(t, model, 64000)
	parent, err := mgr.Create(workDir, "mock/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	_, ch, cancelSub, err := mgr.Subscribe(parent.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelSub()

	turnID, err := mgr.Submit(parent.ID, "", "parent question", "")
	if err != nil {
		t.Fatal(err)
	}
	<-inFlight
	for seen := false; !seen; {
		select {
		case ev := <-ch:
			if ev.Type == "delta" && strings.Contains(ev.Text, "uncommitted-inflight-") {
				seen = true
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for in-flight delta")
		}
	}

	forked, err := mgr.Fork(parent.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	forkHist, err := mgr.History(forked.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range forkHist {
		if strings.Contains(entry.Text, "uncommitted-inflight-") {
			t.Fatalf("forked history included uncommitted activeStep: %+v", entry)
		}
	}
	if forked.Text != "" {
		t.Fatalf("forked snapshot.Text = %q, want empty", forked.Text)
	}

	// Run fork turn independently and let parent fail + retry + finish.
	if _, err := mgr.Submit(forked.ID, "", "fork question", ""); err != nil {
		t.Fatal(err)
	}
	waitTurnDone(t, mgr, forked.ID)
	close(release)
	collectUntilTurnEnd(t, ch, turnID, 3*time.Second)

	parentSnap, err := mgr.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	forkSnap, err := mgr.Get(forked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parentSnap.Text != "parent-final" {
		t.Fatalf("parent text = %q, want parent-final", parentSnap.Text)
	}
	if forkSnap.Text != "fork-final" {
		t.Fatalf("fork text = %q, want fork-final", forkSnap.Text)
	}
	rawForkHist, _ := os.ReadFile(filepath.Join(root, "sessions", forked.ID, "history.jsonl"))
	if strings.Contains(string(rawForkHist), "uncommitted-inflight-") || strings.Contains(string(rawForkHist), "parent-final") {
		t.Fatalf("fork history contaminated by parent:\n%s", string(rawForkHist))
	}
}

// Required E2E #4: Manual and mid-turn auto compaction commit summary entity before following step (including across step retry).
func TestCompactionSummaryOrderingManualAndAutoWithRetryE2E(t *testing.T) {
	var modeMu sync.Mutex
	phase := "warmup"
	var turn3Attempts atomic.Int32
	var turn4Step1Attempts atomic.Int32

	model := &e2eStreamModel{
		generateFn: func(_ context.Context, _ fantasy.Call) (*fantasy.Response, error) {
			return &fantasy.Response{
				Content:      []fantasy.Content{fantasy.TextContent{Text: "## Summary\nRemember COBALT-77."}},
				FinishReason: fantasy.FinishReasonStop,
				Usage:        fantasy.Usage{InputTokens: 20, OutputTokens: 8, TotalTokens: 28},
			}, nil
		},
		streamFn: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			modeMu.Lock()
			curPhase := phase
			modeMu.Unlock()

			switch curPhase {
			case "warmup":
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "w"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "w", Delta: "warmup-reply " + strings.Repeat("pad ", 20)})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop, Usage: fantasy.Usage{InputTokens: 300, OutputTokens: 30, TotalTokens: 330}})
				}, nil
			case "manual_retry":
				if turn3Attempts.Add(1) == 1 {
					return func(yield func(fantasy.StreamPart) bool) {
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "m1"})
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "m1", Delta: "stale-after-manual-"})
						yield(fantasy.StreamPart{
							Type:  fantasy.StreamPartTypeError,
							Error: &fantasy.ProviderError{StatusCode: http.StatusServiceUnavailable, Message: "retry", ResponseHeaders: map[string]string{"retry-after-ms": "15"}},
						})
					}, nil
				}
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "m2"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "m2", Delta: "after-manual-compact"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop, Usage: fantasy.Usage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}})
				}, nil
			case "auto_mid_turn_retry":
				hasToolResult := false
				for _, msg := range call.Prompt {
					if msg.Role == fantasy.MessageRoleTool {
						hasToolResult = true
						break
					}
				}
				if !hasToolResult {
					return func(yield func(fantasy.StreamPart) bool) {
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "a0"})
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "a0", Delta: "checking file"})
						yield(fantasy.StreamPart{
							Type:          fantasy.StreamPartTypeToolCall,
							ID:            "call-auto",
							ToolCallName:  "write",
							ToolCallInput: `{"path":"note.txt","content":"auto"}`,
						})
						// Exceeds 12000-token contextInputBudget (9600) so PrepareStep compacts before step 1.
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls, Usage: fantasy.Usage{InputTokens: 10500, OutputTokens: 50, TotalTokens: 10550}})
					}, nil
				}
				if turn4Step1Attempts.Add(1) == 1 {
					return func(yield func(fantasy.StreamPart) bool) {
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "a1b"})
						yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "a1b", Delta: "bad-s1-"})
						yield(fantasy.StreamPart{
							Type:  fantasy.StreamPartTypeError,
							Error: &fantasy.ProviderError{StatusCode: http.StatusInternalServerError, Message: "s1 fail", ResponseHeaders: map[string]string{"retry-after-ms": "15"}},
						})
					}, nil
				}
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "a1g"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "a1g", Delta: "final-after-auto-compact"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop, Usage: fantasy.Usage{InputTokens: 200, OutputTokens: 15, TotalTokens: 215}})
				}, nil
			}
			return nil, errors.New("unexpected phase")
		},
	}

	mgr, _, root, workDir := newE2ESessionEnv(t, model, 12000)
	snap, err := mgr.Create(workDir, "mock/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"turn one context", "turn two context"} {
		if _, err := mgr.Submit(snap.ID, "", p, ""); err != nil {
			t.Fatal(err)
		}
		waitTurnDone(t, mgr, snap.ID)
	}

	// 1. Manual compaction + retry on s0.
	if on, err := mgr.Compact(snap.ID); err != nil || !on {
		t.Fatalf("Compact() = (%t, %v)", on, err)
	}
	_, chManual, cancelManual, err := mgr.Subscribe(snap.ID, snap.Seq)
	if err != nil {
		t.Fatal(err)
	}
	modeMu.Lock()
	phase = "manual_retry"
	modeMu.Unlock()
	t3, err := mgr.Submit(snap.ID, "", "turn three manual compact", "")
	if err != nil {
		t.Fatal(err)
	}
	t3Events := collectUntilTurnEnd(t, chManual, t3, 3*time.Second)
	cancelManual()

	idxSummary, idxS0Start, idxReset, summaryCount := -1, -1, -1, 0
	for i, ev := range t3Events {
		switch ev.Type {
		case "summary":
			summaryCount++
			if idxSummary < 0 {
				idxSummary = i
			}
		case "message_start":
			if ev.MessageID == t3+":s0" && idxS0Start < 0 {
				idxS0Start = i
			}
		case "message_reset":
			idxReset = i
		}
	}
	if summaryCount != 1 || idxSummary < 0 || idxS0Start < 0 || idxReset < 0 || !(idxSummary < idxS0Start && idxS0Start < idxReset) {
		t.Fatalf("manual compact ordering violated: summaryCount=%d idxSummary=%d idxS0Start=%d idxReset=%d", summaryCount, idxSummary, idxS0Start, idxReset)
	}

	// 2. Auto-compaction mid-turn between s0 and s1 + retry on s1.
	curSnap, err := mgr.Get(snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, chAuto, cancelAuto, err := mgr.Subscribe(snap.ID, curSnap.Seq)
	if err != nil {
		t.Fatal(err)
	}
	modeMu.Lock()
	phase = "auto_mid_turn_retry"
	modeMu.Unlock()
	t4, err := mgr.Submit(snap.ID, "", "turn four auto compact", "")
	if err != nil {
		t.Fatal(err)
	}
	t4Events := collectUntilTurnEnd(t, chAuto, t4, 3*time.Second)
	cancelAuto()

	var idxS0ToolEnd, idxAutoSummary, idxS1Start, idxS1Reset, idxS1End = -1, -1, -1, -1, -1
	autoSummaries := 0
	for i, ev := range t4Events {
		switch ev.Type {
		case "tool_end":
			if ev.MessageID == t4+":s0" {
				idxS0ToolEnd = i
			}
		case "summary":
			autoSummaries++
			idxAutoSummary = i
		case "message_start":
			if ev.MessageID == t4+":s1" {
				idxS1Start = i
			}
		case "message_reset":
			if ev.MessageID == t4+":s1" {
				idxS1Reset = i
			}
		case "message_end":
			if ev.MessageID == t4+":s1" {
				idxS1End = i
			}
		}
	}
	if autoSummaries != 1 || !(idxS0ToolEnd >= 0 && idxS0ToolEnd < idxAutoSummary && idxAutoSummary < idxS1Start && idxS1Start < idxS1Reset && idxS1Reset < idxS1End) {
		t.Fatalf("auto-compaction mid-turn ordering invalid: s0ToolEnd=%d summary=%d s1Start=%d s1Reset=%d s1End=%d count=%d",
			idxS0ToolEnd, idxAutoSummary, idxS1Start, idxS1Reset, idxS1End, autoSummaries)
	}

	hist := readSessionHistoryFile(t, root, snap.ID)
	finalSnap, err := mgr.Get(snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finalSnap.CompactCount != 2 || finalSnap.Text != "checking filefinal-after-auto-compact" {
		t.Fatalf("unexpected final snap: CompactCount=%d Text=%q", finalSnap.CompactCount, finalSnap.Text)
	}
	rawHistBytes, _ := os.ReadFile(filepath.Join(root, "sessions", snap.ID, "history.jsonl"))
	rawHist := string(rawHistBytes)
	if strings.Contains(rawHist, "stale-after-manual-") || strings.Contains(rawHist, "bad-s1-") {
		t.Fatalf("stale retry text leaked into history.jsonl:\n%s", rawHist)
	}
	lastSummaryIdx, lastReplyIdx := -1, -1
	for i, e := range hist {
		if e.Type == "summary" {
			lastSummaryIdx = i
		}
		if e.Type == "message" && strings.Contains(e.Text, "final-after-auto-compact") {
			lastReplyIdx = i
		}
	}
	if lastSummaryIdx < 0 || lastReplyIdx <= lastSummaryIdx {
		t.Fatalf("expected final-after-auto-compact after last summary in history.jsonl (summary=%d reply=%d)", lastSummaryIdx, lastReplyIdx)
	}
}

// Required E2E #5: Pre-messageId history.jsonl loads cleanly, replays deterministic messageId, and preserves full context for next turn.
func TestLegacyHistoryWithoutMessageIDLoadReplayAndNextTurnE2E(t *testing.T) {
	root := t.TempDir()
	workDir := t.TempDir()
	sessID := "legacy-sess-1"
	sessDir := filepath.Join(root, "sessions", sessID)
	if err := os.MkdirAll(sessDir, 0700); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	legacyEntries := []session.Entry{
		{ID: "1", ParentID: "", Seq: 1, Role: "user", Type: "message", Text: "old prompt", EventData: &session.Event{Seq: 1, Type: "message", Role: "user", TurnID: "t-leg-0", Text: "old prompt"}},
		{ID: "2", ParentID: "1", Seq: 2, Role: "assistant", Type: "message", Text: "old reply", EventData: &session.Event{Seq: 2, Type: "message", Role: "assistant", TurnID: "t-leg-0", Text: "old reply"}},
		{ID: "3", ParentID: "2", Seq: 3, Type: "turn_end", Text: "completed", EventData: &session.Event{Seq: 3, Type: "turn_end", TurnID: "t-leg-0", Text: "completed"}},
		{ID: "4", ParentID: "3", Seq: 4, Role: "user", Type: "summary", Text: "[rla-context-summary:abc123] earlier state summary", Data: json.RawMessage(`{"covered_seq":3}`), EventData: &session.Event{Seq: 4, Type: "summary", Role: "user", TurnID: "t-leg-1", Text: "[rla-context-summary:abc123] earlier state summary", Data: json.RawMessage(`{"covered_seq":3}`)}},
		{ID: "5", ParentID: "4", Seq: 5, Role: "user", Type: "message", Text: "inspect legacy", EventData: &session.Event{Seq: 5, Type: "message", Role: "user", TurnID: "t-leg-1", Text: "inspect legacy"}},
		{ID: "6", ParentID: "5", Seq: 6, Role: "assistant", Type: "message", Text: "seg-one ", Data: json.RawMessage(`{"segment":true}`), EventData: &session.Event{Seq: 6, Type: "message", Role: "assistant", TurnID: "t-leg-1", Text: "seg-one ", Data: json.RawMessage(`{"segment":true}`)}},
		{ID: "7", ParentID: "6", Seq: 7, Type: "tool_input", Data: json.RawMessage(`{"id":"lc1","name":"read","input":"{\"path\":\"x.txt\"}"}`), EventData: &session.Event{Seq: 7, Type: "tool_input", TurnID: "t-leg-1", Data: json.RawMessage(`{"id":"lc1","name":"read","input":"{\"path\":\"x.txt\"}"}`)}},
		{ID: "8", ParentID: "7", Seq: 8, Type: "tool_end", Data: json.RawMessage(`{"type":"tool-result","data":{"tool_call_id":"lc1","tool_name":"read","result":{"type":"text","data":{"text":"file-body"}}}}`), EventData: &session.Event{Seq: 8, Type: "tool_end", TurnID: "t-leg-1", Data: json.RawMessage(`{"type":"tool-result","data":{"tool_call_id":"lc1","tool_name":"read","result":{"type":"text","data":{"text":"file-body"}}}}`)}},
		{ID: "9", ParentID: "8", Seq: 9, Role: "assistant", Type: "message", Text: "seg-two", Data: json.RawMessage(`{"segment":true}`), EventData: &session.Event{Seq: 9, Type: "message", Role: "assistant", TurnID: "t-leg-1", Text: "seg-two", Data: json.RawMessage(`{"segment":true}`)}},
		{ID: "10", ParentID: "9", Seq: 10, Type: "usage", Data: json.RawMessage(`{"context_used":420,"context_max":64000}`), EventData: &session.Event{Seq: 10, Type: "usage", TurnID: "t-leg-1", Data: json.RawMessage(`{"context_used":420,"context_max":64000}`)}},
		{ID: "11", ParentID: "10", Seq: 11, Type: "turn_end", Text: "completed", EventData: &session.Event{Seq: 11, Type: "turn_end", TurnID: "t-leg-1", Text: "completed"}},
	}
	var histBuf strings.Builder
	for _, entry := range legacyEntries {
		b, _ := json.Marshal(entry)
		histBuf.Write(b)
		histBuf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(sessDir, "history.jsonl"), []byte(histBuf.String()), 0600); err != nil {
		t.Fatal(err)
	}
	metaJSON := fmt.Sprintf(`{"id":%q,"cwd":%q,"model":"mock/test-model","leaf":"11","seq":11,"eventSeq":11,"text":"seg-one seg-two","updatedAt":%q}`, sessID, workDir, now)
	if err := os.WriteFile(filepath.Join(sessDir, "session.json"), []byte(metaJSON), 0600); err != nil {
		t.Fatal(err)
	}

	var nextPromptMu sync.Mutex
	var nextPrompt string
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	_ = cat.Add(engine.ProviderConfig{ID: "mock", Name: "mock", Protocol: "openai-compatible", BaseURL: "http://127.0.0.1:0/v1", Connected: true, Models: []engine.ModelInfo{{ID: "test-model", ContextWindow: 64000}}})
	creds, err := engine.OpenCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	model := &e2eStreamModel{
		streamFn: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			nextPromptMu.Lock()
			nextPrompt = flattenFantasyPrompt(call.Prompt)
			nextPromptMu.Unlock()
			return func(yield func(fantasy.StreamPart) bool) {
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "n1"})
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "n1", Delta: "resumed-legacy-ok"})
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
			}, nil
		},
	}
	runner := engine.New(root, engine.Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     func(context.Context, engine.ModelConfig) (fantasy.LanguageModel, error) { return model, nil },
	})
	mgr, err := session.New(filepath.Join(root, "sessions"), runner)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	loadedSnap, err := mgr.Get(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedSnap.CompactCount != 1 {
		t.Fatalf("loaded legacy CompactCount = %d, want 1", loadedSnap.CompactCount)
	}

	// Verify Subscribe(0) and ACP session/load assign deterministic fallback messageId values.
	_, chSub, cancelSub, err := mgr.Subscribe(sessID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var replayed []session.Event
	for drain := true; drain; {
		select {
		case ev := <-chSub:
			replayed = append(replayed, ev)
		default:
			drain = false
		}
	}
	cancelSub()
	if len(replayed) != len(legacyEntries) {
		t.Fatalf("replayed %d entries, want %d", len(replayed), len(legacyEntries))
	}
	for _, ev := range replayed {
		if ev.Type == "turn_end" {
			continue
		}
		if ev.MessageID == "" {
			t.Fatalf("legacy event missing fallback MessageID: %+v", ev)
		}
		if ev.Type == "message" && ev.Role == "user" && !strings.HasSuffix(ev.MessageID, ":user") {
			t.Fatalf("legacy user messageId = %q, want :user suffix", ev.MessageID)
		}
	}

	// ACP v2 session/load replay check.
	h := acp.NewEditorAdapter(mgr)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addrCh := make(chan string, 1)
	go func() {
		_ = acp.ListenAndServeReady(ctx, "127.0.0.1:0", h, acp.Auth{}, func(addr string) { addrCh <- addr })
	}()
	c, err := acp.DialWebSocket(ctx, "ws://"+<-addrCh, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() { _ = c.Serve(ctx) }()
	if _, err := c.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	var acpMu sync.Mutex
	var acpReplayed []map[string]any
	replayDone := make(chan struct{}, 1)
	c.SetHandler(acp.HandlerFunc(func(_ context.Context, r acp.Request) (any, error) {
		if r.Method == "session/update" {
			var p struct {
				Update map[string]any `json:"update"`
			}
			if json.Unmarshal(r.Params, &p) == nil {
				acpMu.Lock()
				acpReplayed = append(acpReplayed, p.Update)
				if p.Update["sessionUpdate"] == "replay_complete" {
					select {
					case replayDone <- struct{}{}:
					default:
					}
				}
				acpMu.Unlock()
			}
		}
		return nil, nil
	}))
	if _, err := c.Call(ctx, "session/load", map[string]any{"sessionId": sessID, "replayFrom": map[string]string{"type": "start"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-replayDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for legacy session/load replay_complete")
	}
	acpMu.Lock()
	acpByMsg := map[string]string{}
	var acpAssistantText strings.Builder
	for _, u := range acpReplayed {
		if u["sessionUpdate"] == "agent_message_chunk" {
			mid, _ := u["messageId"].(string)
			if mid == "" {
				t.Fatalf("legacy ACP replay missing messageId: %#v", u)
			}
			content, _ := u["content"].(map[string]any)
			txt, _ := content["text"].(string)
			acpByMsg[mid] += txt
			if mid == "t-leg-1:s6" || mid == "t-leg-1:s9" {
				acpAssistantText.WriteString(txt)
			}
		}
	}
	acpMu.Unlock()
	if acpAssistantText.String() != "seg-one seg-two" || !strings.Contains(acpByMsg["t-leg-1:s4"], "earlier state summary") {
		t.Fatalf("ACP legacy assistant replay = %q (byMsg=%#v)", acpAssistantText.String(), acpByMsg)
	}

	// Submit new turn on resumed legacy session and inspect LLM prompt context.
	if _, err := mgr.Submit(sessID, "", "continue legacy", ""); err != nil {
		t.Fatal(err)
	}
	waitTurnDone(t, mgr, sessID)
	nextPromptMu.Lock()
	gotNextPrompt := nextPrompt
	nextPromptMu.Unlock()
	for _, want := range []string{"earlier state summary", "inspect legacy", "seg-one ", "file-body", "seg-two", "continue legacy"} {
		if !strings.Contains(gotNextPrompt, want) {
			t.Fatalf("resumed legacy LLM prompt missing %q:\n%s", want, gotNextPrompt)
		}
	}
	if strings.Contains(gotNextPrompt, "old prompt") {
		t.Fatalf("resumed legacy prompt should have skipped pre-summary turn:\n%s", gotNextPrompt)
	}
}

// Required E2E #6: Queue + Steer + /btw fork + step retry preserve single non-duplicated final replies in stream and history.jsonl.
func TestQueueSteerAndBTWFinalReplyRegressionE2E(t *testing.T) {
	toolEntered := make(chan struct{})
	toolRelease := make(chan struct{})
	var step1Retry atomic.Int32
	var steerSeen atomic.Bool

	model := &e2eStreamModel{
		streamFn: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			promptText := flattenFantasyPrompt(call.Prompt)
			if strings.Contains(promptText, "side question") {
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "btw"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "btw", Delta: "btw-ephemeral-answer"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			}
			if strings.Contains(promptText, "queued follow-up") {
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "q1"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "q1", Delta: "queued-final-reply"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			}
			hasToolResult := false
			for _, msg := range call.Prompt {
				if msg.Role == fantasy.MessageRoleTool {
					hasToolResult = true
					break
				}
			}
			if !hasToolResult {
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{
						Type:          fantasy.StreamPartTypeToolCall,
						ID:            "call-pause",
						ToolCallName:  "pause_tool",
						ToolCallInput: `{}`,
					})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls})
				}, nil
			}
			if strings.Contains(promptText, "use BETA") {
				steerSeen.Store(true)
			}
			if step1Retry.Add(1) == 1 {
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "s1b"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "s1b", Delta: "stale-steer-"})
					yield(fantasy.StreamPart{
						Type:  fantasy.StreamPartTypeError,
						Error: &fantasy.ProviderError{StatusCode: http.StatusInternalServerError, Message: "retry s1", ResponseHeaders: map[string]string{"retry-after-ms": "15"}},
					})
				}, nil
			}
			return func(yield func(fantasy.StreamPart) bool) {
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "s1g"})
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "s1g", Delta: "main-final-with-BETA"})
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
			}, nil
		},
	}

	root := t.TempDir()
	workDir := t.TempDir()
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	_ = cat.Add(engine.ProviderConfig{ID: "mock", Name: "mock", Protocol: "openai-compatible", BaseURL: "http://127.0.0.1:0/v1", Connected: true, Models: []engine.ModelInfo{{ID: "test-model", ContextWindow: 64000}}})
	creds, err := engine.OpenCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	runner := engine.New(root, engine.Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     func(context.Context, engine.ModelConfig) (fantasy.LanguageModel, error) { return model, nil },
		Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
			return []fantasy.AgentTool{
				fantasy.NewAgentTool("pause_tool", "pause", func(context.Context, map[string]any, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					close(toolEntered)
					<-toolRelease
					return fantasy.NewTextResponse("tool-ok"), nil
				}),
			}, nil
		},
	})
	mgr, err := session.New(filepath.Join(root, "sessions"), runner)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	snap, err := mgr.Create(workDir, "mock/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	_, liveCh, cancelSub, err := mgr.Subscribe(snap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelSub()

	t1, err := mgr.Submit(snap.ID, "", "start main turn", "")
	if err != nil {
		t.Fatal(err)
	}
	<-toolEntered

	// While Turn 1 is mid-tool: enqueue Turn 2, send steer, and run /btw fork+delete.
	t2, err := mgr.Submit(snap.ID, "q-req", "queued follow-up", "queue")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(snap.ID, "", "use BETA", "steer"); err != nil {
		t.Fatal(err)
	}
	btwFork, err := mgr.Fork(snap.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(btwFork.ID, "", "side question", ""); err != nil {
		t.Fatal(err)
	}
	btwDone := waitTurnDone(t, mgr, btwFork.ID)
	if btwDone.Text != "btw-ephemeral-answer" {
		t.Fatalf("btw fork reply = %q, want btw-ephemeral-answer", btwDone.Text)
	}
	if err := mgr.Delete(btwFork.ID); err != nil {
		t.Fatal(err)
	}

	// Release Turn 1 tool so steer injects into step 1, retries, completes Turn 1, then dequeues Turn 2.
	close(toolRelease)
	t1Events := collectUntilTurnEnd(t, liveCh, t1, 5*time.Second)
	t2Events := collectUntilTurnEnd(t, liveCh, t2, 5*time.Second)

	if !steerSeen.Load() {
		t.Fatal("steer message was not injected before step 1")
	}
	_, _, _, t1Text := foldSessionEvents(t1Events)
	_, _, _, t2Text := foldSessionEvents(t2Events)
	if t1Text != "main-final-with-BETA" || t2Text != "queued-final-reply" {
		t.Fatalf("live folded replies: t1=%q t2=%q", t1Text, t2Text)
	}

	rawHistBytes, _ := os.ReadFile(filepath.Join(root, "sessions", snap.ID, "history.jsonl"))
	rawHist := string(rawHistBytes)
	if strings.Contains(rawHist, "stale-steer-") || strings.Contains(rawHist, "side question") || strings.Contains(rawHist, "btw-ephemeral-answer") {
		t.Fatalf("parent history.jsonl contaminated:\n%s", rawHist)
	}
	histEntries := readSessionHistoryFile(t, root, snap.ID)
	var mainCount, queuedCount, steerCount int
	for _, e := range histEntries {
		if e.Type == "message" && e.Role == "assistant" {
			if e.Text == "main-final-with-BETA" {
				mainCount++
			}
			if e.Text == "queued-final-reply" {
				queuedCount++
			}
		}
		if e.Type == "steer" && e.Text == "use BETA" {
			steerCount++
		}
	}
	if mainCount != 1 || queuedCount != 1 || steerCount != 1 {
		t.Fatalf("parent history counts unexpected (main=%d queued=%d steer=%d):\n%s", mainCount, queuedCount, steerCount, rawHist)
	}
	if list, err := mgr.List(0, 50); err != nil || len(list) != 1 {
		t.Fatalf("expected 1 session remaining after /btw delete, got %d (err=%v)", len(list), err)
	}
}

// Required E2E #7: Retry exhaustion retains final failed partial with status="failed" in history.jsonl while excluding it from subsequent LLM context.
func TestRetryExhaustionTerminalFailureRetainsFailedPartialAndExcludesContextE2E(t *testing.T) {
	var turn atomic.Int32
	var turn1Attempts atomic.Int32
	var turn2PromptMu sync.Mutex
	var turn2Prompt string

	model := &e2eStreamModel{
		streamFn: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			switch turn.Load() {
			case 0:
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "ok0"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "ok0", Delta: "turn0-baseline-ok"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			case 1:
				n := turn1Attempts.Add(1)
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "tf"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "tf", Delta: fmt.Sprintf("partial-try-%d", n)})
					yield(fantasy.StreamPart{
						Type: fantasy.StreamPartTypeError,
						Error: &fantasy.ProviderError{
							StatusCode:      http.StatusServiceUnavailable,
							Message:         "exhaustion fail",
							ResponseHeaders: map[string]string{"retry-after-ms": "10"},
						},
					})
				}, nil
			default:
				turn2PromptMu.Lock()
				turn2Prompt = flattenFantasyPrompt(call.Prompt)
				turn2PromptMu.Unlock()
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "ok2"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "ok2", Delta: "turn2-recovered"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			}
		},
	}

	mgr, runner, root, workDir := newE2ESessionEnv(t, model, 64000)
	snap, err := mgr.Create(workDir, "mock/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(snap.ID, "", "turn zero prompt", ""); err != nil {
		t.Fatal(err)
	}
	waitTurnDone(t, mgr, snap.ID)

	_, ch1, cancel1, err := mgr.Subscribe(snap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	turn.Store(1)
	t1, err := mgr.Submit(snap.ID, "", "turn one failing prompt", "")
	if err != nil {
		t.Fatal(err)
	}
	t1Events := collectUntilTurnEnd(t, ch1, t1, 5*time.Second)
	cancel1()

	var sawFailedMsgEnd, sawErrEvent, sawErrTurnEnd bool
	for _, ev := range t1Events {
		if ev.TurnID != t1 {
			continue
		}
		if ev.Type == "message_end" && ev.MessageID == t1+":s0" && ev.Status == string(session.StatusFailed) {
			sawFailedMsgEnd = true
		}
		if ev.Type == "error" {
			sawErrEvent = true
		}
		if ev.Type == "turn_end" && ev.Text == "error" {
			sawErrTurnEnd = true
		}
	}
	if !sawFailedMsgEnd || !sawErrEvent || !sawErrTurnEnd {
		t.Fatalf("missing terminal failure lifecycle events: failedEnd=%t errEv=%t errTurn=%t", sawFailedMsgEnd, sawErrEvent, sawErrTurnEnd)
	}

	rawHistBytes, _ := os.ReadFile(filepath.Join(root, "sessions", snap.ID, "history.jsonl"))
	rawHist := string(rawHistBytes)
	for _, stale := range []string{"partial-try-1", "partial-try-2", "partial-try-3"} {
		if strings.Contains(rawHist, stale) {
			t.Fatalf("intermediate retry partial %q persisted in history.jsonl:\n%s", stale, rawHist)
		}
	}
	entries := readSessionHistoryFile(t, root, snap.ID)
	retainedFailed := false
	for _, e := range entries {
		if e.Type == "message" && e.Role == "assistant" && e.Text == "partial-try-4" && e.Status == string(session.StatusFailed) && e.MessageID == t1+":s0" && e.Attempt == 4 {
			retainedFailed = true
		}
	}
	if !retainedFailed {
		t.Fatalf("expected final attempt partial-try-4 with status=failed messageId=%s attempt=4 in history: %+v", t1+":s0", entries)
	}

	// Reload from disk in a fresh manager, submit Turn 2, verify failed partial/turn excluded from LLM context.
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	mgr2, err := session.New(filepath.Join(root, "sessions"), runner)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()

	turn.Store(2)
	if _, err := mgr2.Submit(snap.ID, "", "turn two prompt", ""); err != nil {
		t.Fatal(err)
	}
	done2 := waitTurnDone(t, mgr2, snap.ID)
	if done2.Text != "turn2-recovered" {
		t.Fatalf("Turn 2 text = %q, want turn2-recovered", done2.Text)
	}

	turn2PromptMu.Lock()
	gotTurn2Prompt := turn2Prompt
	turn2PromptMu.Unlock()
	if !strings.Contains(gotTurn2Prompt, "turn0-baseline-ok") {
		t.Fatalf("Turn 2 prompt missing earlier valid Turn 0:\n%s", gotTurn2Prompt)
	}
	if strings.Contains(gotTurn2Prompt, "partial-try-4") || strings.Contains(gotTurn2Prompt, "turn one failing prompt") {
		t.Fatalf("Turn 2 prompt leaked failed turn partial/prompt:\n%s", gotTurn2Prompt)
	}
}

// Required E2E #8: Cancel mid-stream leaves consistent history.jsonl (failed partial excluded from context) and supports clean reload + next turn.
func TestCancelMidStreamPersistsConsistentFailedStateAndAllowsNextTurnE2E(t *testing.T) {
	var turn atomic.Int32
	partialSent := make(chan struct{})
	var partialOnce sync.Once
	var turn2PromptMu sync.Mutex
	var turn2Prompt string

	model := &e2eStreamModel{
		streamFn: func(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			switch turn.Load() {
			case 0:
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "ok0"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "ok0", Delta: "before-cancel-ok"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			case 1:
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: "r1"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: "r1", Delta: "reason-partial"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "c1"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "c1", Delta: "partial-cancelled"})
					partialOnce.Do(func() { close(partialSent) })
					<-ctx.Done()
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: ctx.Err()})
				}, nil
			default:
				turn2PromptMu.Lock()
				turn2Prompt = flattenFantasyPrompt(call.Prompt)
				turn2PromptMu.Unlock()
				return func(yield func(fantasy.StreamPart) bool) {
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "ok2"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "ok2", Delta: "after-cancel-clean"})
					yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
				}, nil
			}
		},
	}

	mgr, runner, root, workDir := newE2ESessionEnv(t, model, 64000)
	snap, err := mgr.Create(workDir, "mock/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(snap.ID, "", "seed turn", ""); err != nil {
		t.Fatal(err)
	}
	waitTurnDone(t, mgr, snap.ID)

	_, ch1, cancelSub, err := mgr.Subscribe(snap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	turn.Store(1)
	t1, err := mgr.Submit(snap.ID, "", "cancel this turn", "")
	if err != nil {
		t.Fatal(err)
	}
	<-partialSent
	for seenDelta := false; !seenDelta; {
		select {
		case ev := <-ch1:
			if ev.TurnID == t1 && ev.Type == "delta" && strings.Contains(ev.Text, "partial-cancelled") {
				seenDelta = true
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for partial-cancelled on subscriber")
		}
	}
	if err := mgr.Cancel(snap.ID); err != nil {
		t.Fatal(err)
	}
	evs := collectUntilTurnEnd(t, ch1, t1, 3*time.Second)
	cancelSub()

	var sawFailedEnd, sawCancelled bool
	for _, ev := range evs {
		if ev.Type == "message_end" && ev.MessageID == t1+":s0" && ev.Status == string(session.StatusFailed) {
			sawFailedEnd = true
		}
		if ev.Type == "turn_end" && ev.Text == "cancelled" {
			sawCancelled = true
		}
	}
	if !sawFailedEnd || !sawCancelled {
		t.Fatalf("missing cancel lifecycle: failedEnd=%t cancelled=%t", sawFailedEnd, sawCancelled)
	}

	// Verify every line in history.jsonl is valid JSON and cancelled partial is marked failed.
	rawHistBytes, err := os.ReadFile(filepath.Join(root, "sessions", snap.ID, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawHistBytes)), "\n")
	if len(lines) < 3 {
		t.Fatalf("unexpected short history.jsonl:\n%s", string(rawHistBytes))
	}
	for i, line := range lines {
		var tmp map[string]any
		if err := json.Unmarshal([]byte(line), &tmp); err != nil {
			t.Fatalf("invalid jsonl at line %d (%q): %v", i+1, line, err)
		}
	}
	entries := readSessionHistoryFile(t, root, snap.ID)
	sawFailedPartial := false
	for _, e := range entries {
		if e.Type == "message" && e.Role == "assistant" && e.Text == "partial-cancelled" && e.Status == string(session.StatusFailed) {
			sawFailedPartial = true
		}
	}
	if !sawFailedPartial {
		t.Fatalf("expected cancelled partial marked status=failed in history: %+v", entries)
	}

	// Recreate manager and run next turn cleanly.
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	mgr2, err := session.New(filepath.Join(root, "sessions"), runner)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()

	turn.Store(2)
	if _, err := mgr2.Submit(snap.ID, "", "next turn after cancel", ""); err != nil {
		t.Fatal(err)
	}
	done2 := waitTurnDone(t, mgr2, snap.ID)
	if done2.Text != "after-cancel-clean" {
		t.Fatalf("post-cancel Turn 2 text = %q, want after-cancel-clean", done2.Text)
	}
	turn2PromptMu.Lock()
	gotTurn2 := turn2Prompt
	turn2PromptMu.Unlock()
	if !strings.Contains(gotTurn2, "before-cancel-ok") {
		t.Fatalf("post-cancel Turn 2 missing Turn 0 context:\n%s", gotTurn2)
	}
	if strings.Contains(gotTurn2, "partial-cancelled") || strings.Contains(gotTurn2, "reason-partial") {
		t.Fatalf("post-cancel Turn 2 leaked failed cancelled partial:\n%s", gotTurn2)
	}
}
