package acp

import (
	"context"
	"encoding/json"
	"really-light-agent/internal/session"
	"testing"
	"time"
)

type memWire struct {
	in  chan []byte
	out chan []byte
}

func (w *memWire) ReadMessage() ([]byte, error) { b := <-w.in; return b, nil }
func (w *memWire) WriteMessage(b []byte) error  { w.out <- append([]byte(nil), b...); return nil }
func TestStandardStreamUpdatesPrecedePromptResult(t *testing.T) {
	a, b := make(chan []byte, 32), make(chan []byte, 32)
	sw := &memWire{in: a, out: b}
	cw := &memWire{in: b, out: a}
	m, e := session.New(t.TempDir(), streamRunner{})
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	sc := NewConn(sw, sw, nil)
	sc.SetHandler(NewStandardHandler(m))
	cc := NewConn(cw, cw, nil)
	go sc.Serve(context.Background())
	go cc.Serve(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, e = cc.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); e != nil {
		t.Fatal(e)
	}
	v, e := cc.Call(ctx, "session/new", map[string]any{"cwd": t.TempDir()})
	if e != nil {
		t.Fatal(e)
	}
	var created sessionCreateResult
	bb, _ := json.Marshal(v)
	_ = json.Unmarshal(bb, &created)
	s := session.Snapshot{ID: created.SessionID}
	ack := make(chan any, 1)
	go func() {
		v, _ := cc.Call(context.Background(), "session/prompt", map[string]any{"sessionId": s.ID, "prompt": "hi"})
		ack <- v
	}()
	seenUpdate := false
	for i := 0; i < 5; i++ {
		select {
		case raw := <-b:
			var r struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			_ = json.Unmarshal(raw, &r)
			if r.Method == "session/update" {
				var p struct {
					Update struct {
						SessionUpdate string `json:"sessionUpdate"`
					} `json:"update"`
				}
				_ = json.Unmarshal(r.Params, &p)
				if p.Update.SessionUpdate != "" {
					seenUpdate = true
				}
			}
		case <-time.After(time.Second):
			t.Fatal("timed out")
		}
		if seenUpdate {
			break
		}
	}
	if !seenUpdate {
		t.Fatal("missing session/update")
	}
	select {
	case v := <-ack:
		var a map[string]any
		bb, _ := json.Marshal(v)
		_ = json.Unmarshal(bb, &a)
		if a["messageId"] == nil {
			t.Fatalf("missing v2 messageId: %v", a)
		}
	case <-time.After(time.Second):
		t.Fatal("missing v2 acknowledgement")
	}
}

type streamRunner struct{}

func (streamRunner) Run(_ context.Context, _ session.Request, emit func(session.Event)) error {
	emit(session.Event{Type: "delta", Text: "hello", TurnID: ""})
	return nil
}
