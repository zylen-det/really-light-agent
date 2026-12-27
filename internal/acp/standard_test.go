package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"really-light-agent/internal/session"
	"strings"
	"sync"
	"testing"
	"time"
)

type testRunner struct{}

func (testRunner) Run(_ context.Context, req session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "delta", Text: "ok"})
	return nil
}

type memWire struct {
	in  chan []byte
	out chan []byte
}

func (w *memWire) ReadMessage() ([]byte, error) { b := <-w.in; return b, nil }
func (w *memWire) WriteMessage(b []byte) error  { w.out <- append([]byte(nil), b...); return nil }

type streamRunner struct{}

func (streamRunner) Run(_ context.Context, _ session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "delta", Text: "hello", TurnID: ""})
	return nil
}

type resumeRunner struct{}

func (resumeRunner) Run(_ context.Context, _ session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "text", Text: "replayed answer"})
	return nil
}

func TestV2SessionLoadReplaysUserAndAgentMessages(t *testing.T) {
	a, b := make(chan []byte, 64), make(chan []byte, 64)
	serverWire := &memWire{in: a, out: b}
	clientWire := &memWire{in: b, out: a}
	m, err := session.New(t.TempDir(), resumeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	server := NewConn(serverWire, serverWire, nil)
	server.SetHandler(NewEditorAdapter(m))
	updates := make(chan map[string]any, 64)
	client := NewConn(clientWire, clientWire, nil)
	client.SetHandler(HandlerFunc(func(_ context.Context, r Request) (any, error) {
		if r.Method == "session/update" {
			var params struct {
				Update map[string]any `json:"update"`
			}
			if json.Unmarshal(r.Params, &params) == nil {
				updates <- params.Update
			}
		}
		return nil, nil
	}))
	go server.Serve(context.Background())
	go client.Serve(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err = client.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	created, err := client.Call(ctx, "session/new", map[string]any{"cwd": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var sessionResult sessionCreateResult
	createdJSON, _ := json.Marshal(created)
	_ = json.Unmarshal(createdJSON, &sessionResult)
	if sessionResult.SessionID == "" {
		t.Fatal("session/new did not return a session id")
	}
	if _, err = client.Call(ctx, "session/prompt", map[string]any{"sessionId": sessionResult.SessionID, "prompt": "hello"}); err != nil {
		t.Fatal(err)
	}
	// Wait until the live turn has settled before starting the replay.
	waitForSessionState(t, updates, "idle")
	if _, err = client.Call(ctx, "session/load", map[string]any{
		"sessionId":  sessionResult.SessionID,
		"replayFrom": map[string]string{"type": "start"},
	}); err != nil {
		t.Fatal(err)
	}
	seenUser, seenAgent := false, false
	deadline := time.After(2 * time.Second)
	for !(seenUser && seenAgent) {
		select {
		case update := <-updates:
			switch update["sessionUpdate"] {
			case "user_message_chunk":
				seenUser = true
			case "agent_message_chunk":
				seenAgent = true
			}
		case <-deadline:
			t.Fatalf("replay missing user=%t agent=%t", seenUser, seenAgent)
		}
	}
}

func waitForSessionState(t *testing.T, updates <-chan map[string]any, want string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case update := <-updates:
			if update["sessionUpdate"] == "state_update" && update["state"] == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for session state %q", want)
		}
	}
}

func TestStandardV1PromptWaitsForTurn(t *testing.T) {
	m, err := session.New(t.TempDir(), testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := NewEditorAdapter(m)
	n, err := h.Handle(context.Background(), Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "session/new", Params: raw(map[string]any{"cwd": t.TempDir()})})
	if err != nil {
		t.Fatal(err)
	}
	var created sessionCreateResult
	bb, _ := json.Marshal(n)
	_ = json.Unmarshal(bb, &created)
	s := session.Snapshot{ID: created.SessionID, CWD: created.CWD, Model: created.Model, Reasoning: created.Reasoning, Leaf: created.Leaf, TurnID: created.TurnID, Seq: created.Seq}
	v, err := h.Handle(context.Background(), Request{JSONRPC: "2.0", ID: json.RawMessage("2"), Method: "session/prompt", Params: raw(map[string]any{"sessionId": s.ID, "prompt": []map[string]string{{"type": "text", "text": "hello"}}})})
	if err != nil {
		t.Fatal(err)
	}
	res := v.(map[string]any)
	if res["stopReason"] != "end_turn" {
		t.Fatalf("result=%v", res)
	}
}

func TestStandardInitializeNegotiatesPreview(t *testing.T) {
	m, err := session.New(t.TempDir(), testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := NewEditorAdapter(m)
	v, err := h.Handle(context.Background(), Request{Method: "initialize", Params: raw(map[string]any{"protocolVersion": 2})})
	if err != nil {
		t.Fatal(err)
	}
	if v == nil {
		t.Fatal("nil initialize result")
	}
	if got := v.(map[string]any)["protocolVersion"]; got != 1 {
		t.Fatalf("protocolVersion=%v", got)
	}
}

func TestPromptIdempotencyKeyUsesRuntimeRequestID(t *testing.T) {
	m, err := session.New(t.TempDir(), testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := NewEditorAdapter(m)
	n, err := h.Handle(context.Background(), Request{Method: "session/new", Params: raw(map[string]any{"cwd": t.TempDir()})})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(n)
	var s sessionCreateResult
	_ = json.Unmarshal(b, &s)
	p := raw(map[string]any{"sessionId": s.SessionID, "prompt": "same", "idempotencyKey": "client-retry-1"})
	a, err := h.Handle(context.Background(), Request{ID: json.RawMessage("11"), Method: "session/prompt", Params: p})
	if err != nil {
		t.Fatal(err)
	}
	q, err := h.Handle(context.Background(), Request{ID: json.RawMessage("12"), Method: "session/prompt", Params: p})
	if err != nil {
		t.Fatal(err)
	}
	if a.(map[string]any)["turnId"] != q.(map[string]any)["turnId"] {
		t.Fatalf("retry created a new turn: %v vs %v", a, q)
	}
}

func TestIdempotencyMismatchAndUnsupportedBlock(t *testing.T) {
	m, _ := session.New(t.TempDir(), testRunner{})
	defer m.Close()
	h := NewEditorAdapter(m)
	n, _ := h.Handle(context.Background(), Request{Method: "session/new", Params: raw(map[string]any{"cwd": t.TempDir()})})
	b, _ := json.Marshal(n)
	var s sessionCreateResult
	_ = json.Unmarshal(b, &s)
	_, _ = h.Handle(context.Background(), Request{Method: "session/prompt", Params: raw(map[string]any{"sessionId": s.SessionID, "prompt": "one", "idempotencyKey": "k"})})
	_, err := h.Handle(context.Background(), Request{Method: "session/prompt", Params: raw(map[string]any{"sessionId": s.SessionID, "prompt": "two", "idempotencyKey": "k"})})
	if err == nil || err.(*Error).Code != InvalidParams {
		t.Fatalf("mismatch error=%v", err)
	}
	_, err = h.Handle(context.Background(), Request{Method: "session/prompt", Params: raw(map[string]any{"sessionId": s.SessionID, "prompt": []map[string]string{{"type": "image", "text": "x"}}})})
	if err == nil {
		t.Fatal("unsupported block accepted")
	}
}

func TestIdempotencyKeyMaximumLength(t *testing.T) {
	m, _ := session.New(t.TempDir(), testRunner{})
	defer m.Close()
	h := NewEditorAdapter(m)
	n, _ := h.Handle(context.Background(), Request{Method: "session/new", Params: raw(map[string]any{"cwd": t.TempDir()})})
	b, _ := json.Marshal(n)
	var s sessionCreateResult
	_ = json.Unmarshal(b, &s)
	_, err := h.Handle(context.Background(), Request{Method: "session/prompt", Params: raw(map[string]any{"sessionId": s.SessionID, "prompt": "x", "idempotencyKey": strings.Repeat("a", 256)})})
	if err == nil || err.(*Error).Code != InvalidParams {
		t.Fatalf("boundary error=%v", err)
	}
}

func TestToolCallUpdateKeepsCompletionOnOriginalCall(t *testing.T) {
	start := toolCallUpdate(session.Event{
		Type: "tool_start",
		Data: json.RawMessage(`{"id":"call-1","name":"command"}`),
	})
	input := toolCallUpdate(session.Event{
		Type: "tool_input",
		Data: json.RawMessage(`{"id":"call-1","name":"command","input":"{\"command\":\"git status\"}"}`),
	})
	end := toolCallUpdate(session.Event{
		Type: "tool_end",
		Data: json.RawMessage(`{"type":"tool-result","data":{"tool_call_id":"call-1","tool_name":"command","result":{"type":"text","data":{"text":"clean"}}}}`),
	})

	if start["toolCallId"] != "call-1" || input["toolCallId"] != "call-1" || end["toolCallId"] != "call-1" {
		t.Fatalf("tool call identity was not preserved: start=%v input=%v end=%v", start, input, end)
	}
	if start["kind"] != "execute" || input["kind"] != "execute" || end["kind"] != "execute" {
		t.Fatalf("command was not classified as execute: start=%v input=%v end=%v", start, input, end)
	}
	if end["status"] != "completed" {
		t.Fatalf("completed tool has status %v", end["status"])
	}
	content, ok := end["content"].([]map[string]any)
	if !ok || len(content) != 1 || content[0]["type"] != "content" {
		t.Fatalf("tool result content=%v", end["content"])
	}
}

func TestPermissionConfigOptionPersistsOnSession(t *testing.T) {
	m, err := session.New(t.TempDir(), testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := NewEditorAdapter(m)
	h.ConfigOptions = func(s session.Snapshot) []map[string]any {
		return []map[string]any{{
			"configId":     "permission",
			"type":         "select",
			"name":         "Permission",
			"currentValue": s.PermissionMode,
			"options": []map[string]any{
				{"value": "ask", "name": "Ask"},
				{"value": "yolo", "name": "Yolo"},
			},
		}}
	}
	created, err := h.Handle(context.Background(), Request{Method: "session/new", Params: raw(map[string]any{"cwd": t.TempDir()})})
	if err != nil {
		t.Fatal(err)
	}
	var result sessionCreateResult
	createdJSON, _ := json.Marshal(created)
	_ = json.Unmarshal(createdJSON, &result)
	if initialSnap, err := m.Get(result.SessionID); err != nil || initialSnap.PermissionMode != "yolo" {
		t.Fatalf("initial permission mode=%q err=%v, want yolo", initialSnap.PermissionMode, err)
	}
	if _, err = h.Handle(context.Background(), Request{Method: "session/set_config_option", Params: raw(map[string]any{
		"sessionId": result.SessionID,
		"configId":  "permission",
		"type":      "id",
		"value":     "yolo",
	})}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := m.Get(result.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.PermissionMode != "yolo" {
		t.Fatalf("permission mode=%q", snapshot.PermissionMode)
	}
	if _, err = h.Handle(context.Background(), Request{Method: "session/set_config_option", Params: raw(map[string]any{
		"sessionId": result.SessionID,
		"configId":  "model",
		"type":      "id",
		"value":     "gemini/gemini-3-pro",
	})}); err != nil {
		t.Fatalf("custom model set_config_option failed: %v", err)
	}
	snapshot, err = m.Get(result.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Model != "gemini/gemini-3-pro" {
		t.Fatalf("model=%q, want gemini/gemini-3-pro", snapshot.Model)
	}
}

func TestBuildSessionUpdateCarriesEventSeqInMeta(t *testing.T) {
	_, update, ok := buildSessionUpdate(session.Event{Type: "message", Role: "user", Text: "hi", TurnID: "turn-1", Seq: 7}, 2, true)
	if !ok {
		t.Fatal("expected a user message update")
	}
	if _, hasRootSeq := update["seq"]; hasRootSeq {
		t.Fatalf("unexpected root seq field on ACP update: %#v", update)
	}
	meta, _ := update["_meta"].(map[string]any)
	rlaMeta, _ := meta["rla"].(map[string]any)
	if rlaMeta["seq"] != uint64(7) {
		t.Fatalf("_meta.rla.seq=%v", rlaMeta["seq"])
	}
	if update["sessionUpdate"] != "user_message_chunk" {
		t.Fatalf("update=%v", update)
	}
}

func TestV2SessionLoadRecentReplaysTailOnly(t *testing.T) {
	a, b := make(chan []byte, 64), make(chan []byte, 64)
	serverWire := &memWire{in: a, out: b}
	clientWire := &memWire{in: b, out: a}
	m, err := session.New(t.TempDir(), resumeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	server := NewConn(serverWire, serverWire, nil)
	server.SetHandler(NewEditorAdapter(m))
	updates := make(chan map[string]any, 64)
	client := NewConn(clientWire, clientWire, nil)
	client.SetHandler(HandlerFunc(func(_ context.Context, r Request) (any, error) {
		if r.Method == "session/update" {
			var params struct {
				Update map[string]any `json:"update"`
			}
			if json.Unmarshal(r.Params, &params) == nil {
				updates <- params.Update
			}
		}
		return nil, nil
	}))
	go server.Serve(context.Background())
	go client.Serve(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err = client.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	created, err := client.Call(ctx, "session/new", map[string]any{"cwd": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var result sessionCreateResult
	createdJSON, _ := json.Marshal(created)
	_ = json.Unmarshal(createdJSON, &result)
	for i := 0; i < 4; i++ {
		if _, err = client.Call(ctx, "session/prompt", map[string]any{"sessionId": result.SessionID, "prompt": fmt.Sprintf("prompt %d", i)}); err != nil {
			t.Fatal(err)
		}
		waitForSessionState(t, updates, "idle")
	}
	for {
		select {
		case <-updates:
		default:
			goto drained
		}
	}
drained:
	if _, err = client.Call(ctx, "session/load", map[string]any{
		"sessionId":  result.SessionID,
		"replayFrom": map[string]any{"type": "recent", "limit": 2},
	}); err != nil {
		t.Fatal(err)
	}
	// Notification handlers run concurrently, so collect updates in any order
	// until the tail arrives rather than assuming wire order in this channel.
	sawComplete, sawOld, sawTail := false, false, false
	observe := func(update map[string]any) {
		if update["sessionUpdate"] == "replay_complete" {
			sawComplete = true
			return
		}
		if update["sessionUpdate"] != "user_message_chunk" {
			return
		}
		content, _ := update["content"].(map[string]any)
		switch content["text"] {
		case "prompt 0":
			sawOld = true
		case "prompt 3":
			sawTail = true
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for !(sawComplete && sawTail) && time.Now().Before(deadline) {
		select {
		case update := <-updates:
			observe(update)
		case <-time.After(25 * time.Millisecond):
		}
	}
	// Let any updates dispatched just before replay_complete land.
	time.Sleep(50 * time.Millisecond)
	for {
		select {
		case update := <-updates:
			observe(update)
		default:
			goto checked
		}
	}
checked:
	if sawOld {
		t.Fatal("recent replay included an old turn")
	}
	if !sawTail {
		t.Fatal("recent replay omitted the latest turn")
	}
}

func TestBuildSessionUpdateMessageStateAndSymmetry(t *testing.T) {
	assistantMsg := session.Event{
		Seq:       7,
		Type:      "message",
		Role:      "assistant",
		TurnID:    "t1",
		MessageID: "t1:s0",
		Attempt:   2,
		Status:    "complete",
		Text:      "hello world",
	}
	_, liveUpdate, liveOK := buildSessionUpdate(assistantMsg, 2, false)
	_, replayUpdate, replayOK := buildSessionUpdate(assistantMsg, 2, true)
	if !liveOK || !replayOK {
		t.Fatalf("expected symmetric live/replay assistant updates, got live=%t replay=%t", liveOK, replayOK)
	}
	for _, u := range []map[string]any{liveUpdate, replayUpdate} {
		if u["sessionUpdate"] != "agent_message_chunk" || u["messageId"] != "t1:s0" {
			t.Fatalf("unexpected assistant update: %#v", u)
		}
		for _, forbidden := range []string{"seq", "attempt", "status", "role", "partId"} {
			if _, exists := u[forbidden]; exists {
				t.Fatalf("forbidden root field %q on ACP update: %#v", forbidden, u)
			}
		}
		rlaMeta := u["_meta"].(map[string]any)["rla"].(map[string]any)
		if rlaMeta["attempt"] != 2 || rlaMeta["status"] != "complete" || rlaMeta["seq"] != uint64(7) {
			t.Fatalf("unexpected _meta.rla: %#v", rlaMeta)
		}
		content, _ := u["content"].(map[string]any)
		if content["text"] != "hello world" {
			t.Fatalf("unexpected assistant content: %#v", u)
		}
	}

	thought := session.Event{
		Seq:       8,
		Type:      "reasoning_end",
		TurnID:    "t1",
		MessageID: "t1:s0",
		Attempt:   2,
		Text:      "pondered",
		Data:      []byte(`{"id":"r1"}`),
	}
	_, liveThought, ok1 := buildSessionUpdate(thought, 2, false)
	_, replayThought, ok2 := buildSessionUpdate(thought, 2, true)
	if !ok1 || !ok2 || liveThought["sessionUpdate"] != "agent_thought" || replayThought["sessionUpdate"] != "agent_thought" || liveThought["messageId"] != "t1:s0" {
		t.Fatalf("unexpected reasoning_end updates: live=%#v (%t) replay=%#v (%t)", liveThought, ok1, replayThought, ok2)
	}
	if rlaMeta := liveThought["_meta"].(map[string]any)["rla"].(map[string]any); rlaMeta["partId"] != "r1" {
		t.Fatalf("expected partId in _meta.rla, got %#v", rlaMeta)
	}

	resetEv := session.Event{
		Seq:       9,
		Type:      "message_reset",
		TurnID:    "t1",
		MessageID: "t1:s0",
		Attempt:   1,
		Status:    "retrying",
		Data:      []byte(`{"reason":"Rate limited (429)"}`),
	}
	_, resetUpdate, ok := buildSessionUpdate(resetEv, 2, false)
	if !ok || resetUpdate["sessionUpdate"] != "agent_message" || resetUpdate["messageId"] != "t1:s0" {
		t.Fatalf("unexpected message_reset update: ok=%t update=%#v", ok, resetUpdate)
	}
	if content, ok := resetUpdate["content"].([]any); !ok || len(content) != 0 {
		t.Fatalf("expected empty content[] overwrite on message_reset, got %#v", resetUpdate["content"])
	}

	startEv := session.Event{Seq: 10, Type: "message_start", TurnID: "t1", MessageID: "t1:s0", Attempt: 2, Status: "streaming"}
	if _, u, ok := buildSessionUpdate(startEv, 2, false); !ok || u["sessionUpdate"] != "_rla/message_start" {
		t.Fatalf("unexpected message_start update: ok=%t u=%#v", ok, u)
	}
	endEv := session.Event{Seq: 11, Type: "message_end", TurnID: "t1", MessageID: "t1:s0", Attempt: 2, Status: "complete"}
	if _, u, ok := buildSessionUpdate(endEv, 2, false); !ok || u["sessionUpdate"] != "_rla/message_end" {
		t.Fatalf("unexpected message_end update: ok=%t u=%#v", ok, u)
	}

	userMsg := session.Event{Type: "message", Role: "user", TurnID: "t1", Text: "hi"}
	if _, update, ok := buildSessionUpdate(userMsg, 2, false); !ok || update["sessionUpdate"] != "user_message_chunk" || update["messageId"] != "t1:user" {
		t.Fatalf("expected live user message with turnId:user, got ok=%t update=%#v", ok, update)
	}
	legacyAssistant := session.Event{Seq: 42, Type: "message", Role: "assistant", TurnID: "t-old", Text: "legacy"}
	if _, update, ok := buildSessionUpdate(legacyAssistant, 2, true); !ok || update["messageId"] != "t-old" {
		t.Fatalf("expected legacy turnId fallback, got ok=%t update=%#v", ok, update)
	}
	noTurn := session.Event{Seq: 43, Type: "message", Role: "assistant", Text: "orphan"}
	if _, update, ok := buildSessionUpdate(noTurn, 2, true); !ok || update["messageId"] != "history-43" {
		t.Fatalf("expected history-<seq> fallback, got ok=%t update=%#v", ok, update)
	}
}

type retryToolStepRunner struct{}

func (retryToolStepRunner) Run(_ context.Context, _ session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "message_start", Role: "assistant", Attempt: 1, Status: "streaming", Data: []byte(`{"stepIndex":0}`)})
	emit(session.Event{Type: "reasoning_start", Role: "assistant", Attempt: 1, Data: []byte(`{"id":"r1"}`)})
	emit(session.Event{Type: "reasoning_delta", Role: "assistant", Attempt: 1, Text: "bad thought", Data: []byte(`{"id":"r1"}`)})
	emit(session.Event{Type: "delta", Role: "assistant", Attempt: 1, Text: "partial-"})
	emit(session.Event{Type: "tool_start", Role: "assistant", Attempt: 1, Text: "echo", Data: []byte(`{"id":"call-bad","name":"echo"}`)})
	emit(session.Event{Type: "tool_input", Role: "assistant", Attempt: 1, Data: []byte(`{"id":"call-bad","name":"echo"}`)})
	emit(session.Event{Type: "message_reset", Role: "assistant", Attempt: 1, Status: "retrying", Data: []byte(`{"reason":"500"}`)})
	emit(session.Event{Type: "status", Attempt: 1, Text: "Retry 1/2", Data: []byte(`{"kind":"retry","attempt":1}`)})

	emit(session.Event{Type: "reasoning_start", Role: "assistant", Attempt: 2, Data: []byte(`{"id":"r1"}`)})
	emit(session.Event{Type: "reasoning_delta", Role: "assistant", Attempt: 2, Text: "clean thought", Data: []byte(`{"id":"r1"}`)})
	emit(session.Event{Type: "reasoning_end", Role: "assistant", Attempt: 2, Text: "clean thought", Data: []byte(`{"id":"r1"}`)})
	emit(session.Event{Type: "delta", Role: "assistant", Attempt: 2, Text: "final-"})
	emit(session.Event{Type: "delta", Role: "assistant", Attempt: 2, Text: "s0"})
	emit(session.Event{Type: "tool_start", Role: "assistant", Attempt: 2, Text: "echo", Data: []byte(`{"id":"call-ok","name":"echo"}`)})
	emit(session.Event{Type: "tool_input", Role: "assistant", Attempt: 2, Data: []byte(`{"id":"call-ok","name":"echo","input":"{}"}`)})
	emit(session.Event{Type: "message_end", Role: "assistant", Attempt: 2, Status: "complete"})
	emit(session.Event{Type: "tool_end", Attempt: 2, Text: "echo", Data: []byte(`{"type":"tool-result","data":{"tool_call_id":"call-ok","tool_name":"echo","result":{"type":"text","data":{"text":"ok"}}}}`)})

	emit(session.Event{Type: "message_start", Role: "assistant", Attempt: 1, Status: "streaming", Data: []byte(`{"stepIndex":1}`)})
	emit(session.Event{Type: "delta", Role: "assistant", Attempt: 1, Text: "after-tool"})
	emit(session.Event{Type: "message_end", Role: "assistant", Attempt: 1, Status: "complete"})
	return nil
}

func TestV2SessionLoadEquivalenceAfterRetryResetE2E(t *testing.T) {
	a, b := make(chan []byte, 128), make(chan []byte, 128)
	serverWire := &memWire{in: a, out: b}
	clientWire := &memWire{in: b, out: a}
	m, err := session.New(t.TempDir(), retryToolStepRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	server := NewConn(serverWire, serverWire, nil)
	server.SetHandler(NewEditorAdapter(m))

	var mu sync.Mutex
	var liveUpdates []map[string]any
	var replayUpdates []map[string]any
	collectingReplay := false
	idleCh := make(chan struct{}, 4)

	client := NewConn(clientWire, clientWire, nil)
	client.SetHandler(HandlerFunc(func(_ context.Context, r Request) (any, error) {
		if r.Method == "session/update" {
			var params struct {
				Update map[string]any `json:"update"`
			}
			if json.Unmarshal(r.Params, &params) == nil {
				mu.Lock()
				if collectingReplay {
					replayUpdates = append(replayUpdates, params.Update)
				} else {
					liveUpdates = append(liveUpdates, params.Update)
					if params.Update["sessionUpdate"] == "state_update" && params.Update["state"] == "idle" {
						select {
						case idleCh <- struct{}{}:
						default:
						}
					}
				}
				mu.Unlock()
			}
		}
		return nil, nil
	}))
	go server.Serve(context.Background())
	go client.Serve(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := client.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	rawCreated, err := client.Call(ctx, "session/new", map[string]any{"cwd": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var created sessionCreateResult
	createdBytes, _ := json.Marshal(rawCreated)
	_ = json.Unmarshal(createdBytes, &created)

	rawPrompt, err := client.Call(ctx, "session/prompt", map[string]any{"sessionId": created.SessionID, "prompt": "run step"})
	if err != nil {
		t.Fatal(err)
	}
	var promptRes struct {
		MessageID string `json:"messageId"`
	}
	promptBytes, _ := json.Marshal(rawPrompt)
	_ = json.Unmarshal(promptBytes, &promptRes)
	if promptRes.MessageID == "" {
		t.Fatal("missing messageId from session/prompt")
	}

	select {
	case <-idleCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for turn idle")
	}

	mu.Lock()
	collectingReplay = true
	mu.Unlock()

	if _, err := client.Call(ctx, "session/load", map[string]any{
		"sessionId":  created.SessionID,
		"replayFrom": map[string]string{"type": "start"},
	}); err != nil {
		t.Fatal(err)
	}

	// Drain asynchronous replay notifications until steady.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(replayUpdates)
		mu.Unlock()
		if n >= 5 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)

	// Strict standard ACP v2 client: ignores _meta and _rla/* variants completely.
	foldACP := func(updates []map[string]any) (texts map[string]string, thoughts map[string]string, tools map[string]string) {
		texts = map[string]string{}
		thoughts = map[string]string{}
		tools = map[string]string{}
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
		for _, u := range updates {
			for _, forbidden := range []string{"seq", "attempt", "partId", "role"} {
				if _, exists := u[forbidden]; exists {
					t.Fatalf("non-standard root field %q on ACP update: %#v", forbidden, u)
				}
			}
			kind, _ := u["sessionUpdate"].(string)
			mid, _ := u["messageId"].(string)
			switch kind {
			case "agent_message":
				texts[mid] = textOfBlocks(u["content"])
			case "agent_message_chunk":
				content, _ := u["content"].(map[string]any)
				txt, _ := content["text"].(string)
				texts[mid] += txt
			case "agent_thought_chunk":
				content, _ := u["content"].(map[string]any)
				txt, _ := content["text"].(string)
				thoughts[mid] += txt
			case "agent_thought":
				thoughts[mid] = textOfBlocks(u["content"])
			case "tool_call_update":
				cid, _ := u["toolCallId"].(string)
				st, _ := u["status"].(string)
				tools[cid] = st
			}
		}
		return texts, thoughts, tools
	}

	mu.Lock()
	liveCopy := append([]map[string]any(nil), liveUpdates...)
	replayCopy := append([]map[string]any(nil), replayUpdates...)
	mu.Unlock()

	liveTexts, liveThoughts, liveTools := foldACP(liveCopy)
	replayTexts, replayThoughts, replayTools := foldACP(replayCopy)

	s0 := promptRes.MessageID + ":s0"
	s1 := promptRes.MessageID + ":s1"

	if liveTexts[s0] != "final-s0" || replayTexts[s0] != "final-s0" {
		t.Fatalf("s0 text mismatch: live=%q replay=%q", liveTexts[s0], replayTexts[s0])
	}
	if liveTexts[s1] != "after-tool" || replayTexts[s1] != "after-tool" {
		t.Fatalf("s1 text mismatch: live=%q replay=%q", liveTexts[s1], replayTexts[s1])
	}
	if liveThoughts[s0] != "clean thought" || replayThoughts[s0] != "clean thought" {
		t.Fatalf("s0 thought mismatch: live=%q replay=%q", liveThoughts[s0], replayThoughts[s0])
	}
	if liveTools["call-ok"] != "completed" || replayTools["call-ok"] != "completed" {
		t.Fatalf("s0 completed tool mismatch: live=%#v replay=%#v", liveTools, replayTools)
	}
	if liveTools["call-bad"] != "failed" {
		t.Fatalf("expected failed attempt tool call-bad to transition to failed on reset, got %#v", liveTools)
	}
	if _, leaked := replayTools["call-bad"]; leaked {
		t.Fatalf("failed attempt tool leaked into replay view: %#v", replayTools)
	}
}

// gatedRunner blocks mid-turn so a second client can attach while the
// turn another frontend started is still running.
type gatedRunner struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *gatedRunner) Run(_ context.Context, _ session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "delta", Text: "before attach"})
	r.once.Do(func() { close(r.started) })
	<-r.release
	emit(session.Event{Type: "delta", Text: "after attach"})
	return nil
}

func TestV2SessionLoadDuringRunningTurnStreamsLiveUntilTurnEnd(t *testing.T) {
	runner := &gatedRunner{started: make(chan struct{}), release: make(chan struct{})}
	m, err := session.New(t.TempDir(), runner)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	connect := func() (*Conn, chan map[string]any) {
		a, b := make(chan []byte, 64), make(chan []byte, 64)
		serverWire := &memWire{in: a, out: b}
		clientWire := &memWire{in: b, out: a}
		server := NewConn(serverWire, serverWire, nil)
		server.SetHandler(NewEditorAdapter(m))
		updates := make(chan map[string]any, 64)
		client := NewConn(clientWire, clientWire, nil)
		client.SetHandler(HandlerFunc(func(_ context.Context, r Request) (any, error) {
			if r.Method == "session/update" {
				var params struct {
					Update map[string]any `json:"update"`
				}
				if json.Unmarshal(r.Params, &params) == nil {
					updates <- params.Update
				}
			}
			return nil, nil
		}))
		go server.Serve(context.Background())
		go client.Serve(context.Background())
		return client, updates
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, _ := connect()
	if _, err = first.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	created, err := first.Call(ctx, "session/new", map[string]any{"cwd": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var result sessionCreateResult
	createdJSON, _ := json.Marshal(created)
	_ = json.Unmarshal(createdJSON, &result)
	if _, err = first.Call(ctx, "session/prompt", map[string]any{"sessionId": result.SessionID, "prompt": "hello"}); err != nil {
		t.Fatal(err)
	}
	<-runner.started

	// A second frontend attaches mid-turn, like the Web UI reattaching to
	// a session the TUI started. It must keep receiving live updates
	// after the replay snapshot, without sending a prompt of its own.
	second, updates := connect()
	if _, err = second.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	if _, err = second.Call(ctx, "session/load", map[string]any{
		"sessionId":  result.SessionID,
		"replayFrom": map[string]any{"type": "recent", "limit": 80},
	}); err != nil {
		t.Fatal(err)
	}
	var seen []map[string]any
	waitForUpdate := func(what string, match func(map[string]any) bool) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case update := <-updates:
				seen = append(seen, update)
				if match(update) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s; seen=%#v", what, seen)
			}
		}
	}
	waitForUpdate("replay_complete", func(update map[string]any) bool {
		return update["sessionUpdate"] == "replay_complete"
	})
	close(runner.release)
	waitForUpdate("live delta after attach", func(update map[string]any) bool {
		if update["sessionUpdate"] != "agent_message_chunk" {
			return false
		}
		content, _ := update["content"].(map[string]any)
		return content["text"] == "after attach"
	})
	waitForUpdate("idle state at turn end", func(update map[string]any) bool {
		return update["sessionUpdate"] == "state_update" && update["state"] == "idle"
	})
}

type permissionRunner struct {
	allowCh chan bool
}

func (r *permissionRunner) Run(ctx context.Context, req session.Request, emit func(session.Event)) error {
	ok, err := req.Authorize(ctx, "bash", "run echo hi")
	if err != nil {
		return err
	}
	r.allowCh <- ok
	if ok {
		emit(session.Event{Type: "delta", Text: "allowed"})
	}
	return nil
}

func TestNewSessionRejectsNonexistentCWD(t *testing.T) {
	m, err := session.New(t.TempDir(), testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	h := NewEditorAdapter(m)
	missing := t.TempDir() + "/does-not-exist"
	if _, err := h.Handle(context.Background(), Request{Method: "session/new", Params: raw(map[string]any{"cwd": missing})}); err == nil {
		t.Fatal("expected session/new to reject nonexistent cwd")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("expected nonexistent cwd not to be created, stat err=%v", err)
	}
}

func TestPermissionSurvivesFrontendDisconnectAndSecondFrontendAnswers(t *testing.T) {
	allowCh := make(chan bool, 1)
	m, err := session.New(t.TempDir(), &permissionRunner{allowCh: allowCh})
	if err != nil {
		t.Fatal(err)
	}
	h := NewEditorAdapter(m)

	// Start server over WebSocket so two independent frontends can connect/disconnect.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrCh := make(chan string, 1)
	go func() {
		_ = ListenAndServeReady(ctx, "127.0.0.1:0", h, Auth{}, func(addr string) { addrCh <- addr })
	}()
	addr := <-addrCh
	wsURL := "ws://" + addr

	// Frontend 1 connects, creates session in ask mode, starts prompt that triggers permission.
	c1, err := DialWebSocket(ctx, wsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	go func() { _ = c1.Serve(ctx) }()
	if _, err := c1.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	c1PermSeen := make(chan struct{}, 1)
	c1.SetHandler(HandlerFunc(func(_ context.Context, r Request) (any, error) {
		if r.Method == "session/request_permission" {
			select {
			case c1PermSeen <- struct{}{}:
			default:
			}
			// Block until c1 disconnects without answering!
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}))
	var created struct {
		SessionID string `json:"sessionId"`
	}
	cwd := t.TempDir()
	rawCreated, err := c1.Call(ctx, "session/new", map[string]any{"cwd": cwd})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(rawCreated)
	if err := json.Unmarshal(b, &created); err != nil {
		t.Fatal(err)
	}
	if err := m.SetPermissionMode(created.SessionID, "ask"); err != nil {
		t.Fatal(err)
	}
	if _, err := c1.Call(ctx, "session/prompt", map[string]any{"sessionId": created.SessionID, "prompt": []map[string]string{{"type": "text", "text": "go"}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c1PermSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for permission request on frontend 1")
	}

	// Disconnect frontend 1 while permission is pending.
	c1.Close()
	time.Sleep(50 * time.Millisecond)

	// Permission must still be pending (not denied!).
	if pending := m.PendingPermissions(created.SessionID); len(pending) != 1 {
		t.Fatalf("pending permissions after disconnect=%d, want 1", len(pending))
	}

	// Frontend 2 connects, loads the session, receives the pending permission, and allows it.
	c2, err := DialWebSocket(ctx, wsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	go func() { _ = c2.Serve(ctx) }()
	if _, err := c2.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); err != nil {
		t.Fatal(err)
	}
	c2.SetHandler(HandlerFunc(func(_ context.Context, r Request) (any, error) {
		if r.Method == "session/request_permission" {
			return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow"}}, nil
		}
		return nil, nil
	}))
	if _, err := c2.Call(ctx, "session/load", map[string]any{"sessionId": created.SessionID, "replayFrom": map[string]any{"type": "recent", "limit": 40}}); err != nil {
		t.Fatal(err)
	}
	select {
	case allowed := <-allowCh:
		if !allowed {
			t.Fatal("expected tool permission to be allowed by frontend 2")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for frontend 2 to resolve pending permission")
	}
}

func TestUsageUpdateIncludesDetailedRLAMeta(t *testing.T) {
	ev := session.Event{
		Type: "usage",
		Seq:  7,
		Data: json.RawMessage(`{"input":200,"input_total":1000,"cache_read":800,"output":50,"reasoning":20,"total":1050,"context_used":1000,"context_max":272000,"input_known":true,"output_known":true,"reasoning_known":true,"cache_known":true,"total_known":true}`),
	}
	method, update, ok := buildSessionUpdate(ev, 2, false)
	if !ok || method != "session/update" {
		t.Fatalf("buildSessionUpdate ok=%v method=%q", ok, method)
	}
	if update["sessionUpdate"] != "usage_update" || update["used"] != int64(1000) || update["size"] != int64(272000) {
		t.Fatalf("unexpected usage_update: %+v", update)
	}
	meta, _ := update["_meta"].(map[string]any)
	rla, _ := meta["rla"].(map[string]any)
	detail, _ := rla["usage"].(map[string]any)
	if detail["cache_known"] != true || detail["reasoning_known"] != true || detail["cache_read"] != float64(800) {
		t.Fatalf("unexpected _meta.rla.usage: %+v", detail)
	}
}
