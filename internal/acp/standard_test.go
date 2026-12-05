package acp

import (
	"context"
	"encoding/json"
	"really-light-agent/internal/session"
	"strings"
	"testing"
)

type testRunner struct{}

func (testRunner) Run(_ context.Context, req session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "delta", Text: "ok"})
	return nil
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
