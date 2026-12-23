package acp

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/coder/websocket"
	"net/http"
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

func TestPlaintextPublicListenersAllowed(t *testing.T) {
	h := HandlerFunc(func(context.Context, Request) (any, error) { return nil, nil })
	listeners := []func(context.Context) error{
		func(ctx context.Context) error { return ListenAndServe(ctx, "0.0.0.0:0", h, Auth{}) },
		func(ctx context.Context) error { return ListenAndServeReady(ctx, "0.0.0.0:0", h, Auth{}, nil) },
		func(ctx context.Context) error {
			return ListenAndServeIdle(ctx, "0.0.0.0:0", h, Auth{}, time.Millisecond, nil)
		},
	}
	for _, listen := range listeners {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		e := listen(ctx)
		cancel()
		if e != nil && !errors.Is(e, http.ErrServerClosed) {
			t.Fatalf("public plaintext listener rejected: %v", e)
		}
	}
}

func TestWebSocketAllowsCrossOrigin(t *testing.T) {
	srv := httptest.NewServer(NewServer(HandlerFunc(func(context.Context, Request) (any, error) { return nil, nil }), Auth{}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, e := websocket.Dial(ctx, "ws"+srv.URL[4:], &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://100.94.235.53:1234"}},
	})
	if e != nil {
		t.Fatalf("cross-origin websocket rejected: %v", e)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func TestListenAndServeIdleReadyReportsBoundAddress(t *testing.T) {
	m, e := session.New(t.TempDir(), streamRunner{})
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	ready := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ListenAndServeIdleReady(ctx, "127.0.0.1:0", NewHandler(m, nil), Auth{}, 100*time.Millisecond, nil, func(addr string) {
			ready <- addr
		})
	}()
	bound := <-ready
	if bound == "" || bound == "127.0.0.1:0" {
		t.Fatalf("unexpected bound address %q", bound)
	}
	c, err := DialWebSocket(context.Background(), "ws://"+bound, "")
	if err != nil {
		t.Fatalf("dial bound idle server %s: %v", bound, err)
	}
	_ = c.Close()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("idle server exit: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle server did not shut down after idle timeout")
	}
}
