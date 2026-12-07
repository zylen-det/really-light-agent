package acp

import (
	"context"
	"encoding/json"
	"really-light-agent/internal/session"
	"strings"
	"testing"
	"time"
)

type testRunner struct{}

func (testRunner) Run(_ context.Context, req session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "delta", Text: "ok"})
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
}
