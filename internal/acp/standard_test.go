package acp

import (
	"context"
	"encoding/json"
	"fmt"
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
	server.SetHandler(NewStandardHandler(m))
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
	h := NewStandardHandler(m)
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
	h := NewStandardHandler(m)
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
	h := NewStandardHandler(m)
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
	h := NewStandardHandler(m)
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
	h := NewStandardHandler(m)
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
	h := NewStandardHandler(m)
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

func TestBuildSessionUpdateCarriesEventSeq(t *testing.T) {
	_, update, ok := buildSessionUpdate(session.Event{Type: "message", Role: "user", Text: "hi", TurnID: "turn-1", Seq: 7}, 2, true)
	if !ok {
		t.Fatal("expected a user message update")
	}
	if update["seq"] != uint64(7) {
		t.Fatalf("seq=%v", update["seq"])
	}
	if update["sessionUpdate"] != "user_message_chunk" {
		t.Fatalf("update=%v", update)
	}
}

func TestReplayBeforeReturnsMappedUpdates(t *testing.T) {
	m, err := session.New(t.TempDir(), resumeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := m.Submit(snap.ID, fmt.Sprintf("req-%d", i), fmt.Sprintf("prompt %d", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	var entries []session.Entry
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if entries, err = m.History(snap.ID, 0, 0); err != nil {
			t.Fatal(err)
		}
		if len(entries) >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(entries) < 3 {
		t.Fatalf("history did not settle: %d entries", len(entries))
	}
	newest := entries[len(entries)-1].Event().Seq
	h := NewStandardHandler(m)
	result, err := h.Handle(context.Background(), Request{Method: "_rla/session/replay-before", Params: raw(map[string]any{
		"sessionId": snap.ID,
		"before":    newest + 1,
		"limit":     50,
	})})
	if err != nil {
		t.Fatal(err)
	}
	page, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("result type %T", result)
	}
	updates, _ := page["updates"].([]map[string]any)
	if len(updates) == 0 {
		t.Fatal("expected history updates")
	}
	first, _ := updates[0]["content"].(map[string]any)
	if updates[0]["sessionUpdate"] != "user_message_chunk" || first["text"] != "prompt 0" {
		t.Fatalf("first update=%v", updates[0])
	}
	if page["oldest"] != entries[0].Event().Seq {
		t.Fatalf("oldest=%v want %d", page["oldest"], entries[0].Event().Seq)
	}
	for _, update := range updates {
		if update["sessionUpdate"] == "usage_update" || update["sessionUpdate"] == "agent_turn_complete" {
			t.Fatalf("unexpected historical update %v", update["sessionUpdate"])
		}
	}
}

func TestHistoryPageBeforeKeepsLeadingTurn(t *testing.T) {
	m, err := session.New(t.TempDir(), resumeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := m.Submit(snap.ID, fmt.Sprintf("req-%d", i), fmt.Sprintf("prompt %d", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	page, err := historyPageBefore(m, snap.ID, 0, 2)
	if err != nil || len(page) == 0 {
		t.Fatalf("page len=%d err=%v", len(page), err)
	}
	first := page[0].Event()
	prev, err := m.HistoryBefore(snap.ID, first.Seq, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(prev) > 0 && prev[len(prev)-1].Event().TurnID == first.TurnID {
		t.Fatalf("page starts mid-turn at seq %d", first.Seq)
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
	server.SetHandler(NewStandardHandler(m))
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

func TestBuildSessionUpdateSuppressesLiveFlushedAssistantMessage(t *testing.T) {
	assistantMsg := session.Event{Type: "message", Role: "assistant", Text: "hello world"}
	if _, _, ok := buildSessionUpdate(assistantMsg, 2, false); ok {
		t.Fatal("expected live flushed assistant message to be suppressed")
	}
	if _, update, ok := buildSessionUpdate(assistantMsg, 2, true); !ok || update["sessionUpdate"] != "agent_message_chunk" {
		t.Fatalf("expected replayed assistant message as agent_message_chunk, got ok=%t update=%v", ok, update)
	}
	userMsg := session.Event{Type: "message", Role: "user", Text: "hi"}
	if _, update, ok := buildSessionUpdate(userMsg, 2, false); !ok || update["sessionUpdate"] != "user_message_chunk" {
		t.Fatalf("expected live user message as user_message_chunk, got ok=%t update=%v", ok, update)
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
		server.SetHandler(NewStandardHandler(m))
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
	waitForUpdate := func(what string, match func(map[string]any) bool) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case update := <-updates:
				if match(update) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", what)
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
