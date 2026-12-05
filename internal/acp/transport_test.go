package acp

import (
	"context"
	"encoding/json"
	"github.com/coder/websocket"
	"net/http/httptest"
	"really-light-agent/internal/session"
	"testing"
	"time"
)

func TestWebSocketV2NegotiationAndSessionShape(t *testing.T) {
	m, e := session.New(t.TempDir(), streamRunner{})
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	srv := httptest.NewServer(NewServer(NewHandler(m, nil), Auth{}))
	defer srv.Close()
	u := "ws" + srv.URL[4:]
	wc, _, e := websocket.Dial(context.Background(), u, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer wc.Close(websocket.StatusNormalClosure, "")
	c := NewConn(&wsIO{c: wc}, &wsIO{c: wc}, websocket.NetConn(context.Background(), wc, websocket.MessageText))
	c.SetHandler(HandlerFunc(func(context.Context, Request) (any, error) { return nil, nil }))
	go c.Serve(context.Background())
	v, e := c.Call(context.Background(), "initialize", map[string]any{"protocolVersion": 2})
	if e != nil {
		t.Fatal(e)
	}
	var init map[string]any
	bb, _ := json.Marshal(v)
	_ = json.Unmarshal(bb, &init)
	if init["protocolVersion"] != float64(2) {
		t.Fatalf("init=%v", init)
	}
	v, e = c.Call(context.Background(), "session/new", map[string]any{"cwd": t.TempDir()})
	if e != nil {
		t.Fatal(e)
	}
	var created map[string]any
	bb, _ = json.Marshal(v)
	_ = json.Unmarshal(bb, &created)
	if created["sessionId"] == nil {
		t.Fatalf("session=%v", created)
	}
}

func TestPlaintextPublicListenersRejected(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := HandlerFunc(func(context.Context, Request) (any, error) { return nil, nil })
	for _, fn := range []func() error{func() error { return ListenAndServe(ctx, "0.0.0.0:0", h, Auth{Remote: true}) }, func() error { return ListenAndServeReady(ctx, "0.0.0.0:0", h, Auth{Remote: true}, nil) }, func() error {
		return ListenAndServeIdle(ctx, "0.0.0.0:0", h, Auth{Remote: true}, time.Millisecond, nil)
	}} {
		if e := fn(); e == nil {
			t.Fatal("public plaintext listener accepted")
		}
	}
}
