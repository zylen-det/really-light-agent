package acp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// ErrUnauthorized is returned by DialWebSocket when the server rejects
// authentication with HTTP 401.
var ErrUnauthorized = errors.New("unauthorized")

// Auth controls remote access. A token is optional; when present, remote
// clients must send it as a bearer token.
type Auth struct {
	Token  string
	Remote bool
}

func (a Auth) Authorize(r *http.Request) bool {
	if !a.Remote {
		return true
	}
	v := r.Header.Get("Authorization")
	return a.Token != "" && v == "Bearer "+a.Token
}

type wsIO struct {
	c  *websocket.Conn
	mu sync.Mutex
}

func (w *wsIO) ReadMessage() ([]byte, error) {
	t, b, e := w.c.Read(context.Background())
	if e != nil {
		return nil, e
	}
	if t != websocket.MessageText {
		return nil, fmt.Errorf("unsupported websocket message")
	}
	return b, nil
}
func (w *wsIO) WriteMessage(b []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.c.Write(context.Background(), websocket.MessageText, b)
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.Auth.Authorize(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if strings.ToLower(r.Header.Get("Upgrade")) != "websocket" {
		if h := s.WebUI; h != nil {
			h.ServeHTTP(w, r)
			return
		}
		http.Error(w, "websocket required", 400)
		return
	}
	c, e := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The daemon is used behind Tailscale and from separately served Web UI
		// origins, so the browser Origin check must not restrict connections.
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionDisabled,
	})
	if e != nil {
		return
	}
	c.SetReadLimit(16 * 1024 * 1024)
	conn := NewConn(&wsIO{c: c}, &wsIO{c: c}, websocket.NetConn(context.Background(), c, websocket.MessageText))
	s.active.Add(1)
	conn.SetHandler(s.Handler)
	_ = conn.Serve(r.Context())
	s.active.Add(-1)
	if s.activity != nil {
		select {
		case s.activity <- struct{}{}:
		default:
		}
	}
}

// DefaultWebUI, when non-nil, is served for non-WebSocket HTTP requests
// (such as the embedded Web UI assets).
var DefaultWebUI http.Handler

type Server struct {
	Handler  Handler
	Auth     Auth
	WebUI    http.Handler
	active   atomic.Int64
	activity chan struct{}
}

func NewServer(h Handler, auth Auth) *Server {
	return &Server{Handler: h, Auth: auth, WebUI: DefaultWebUI, activity: make(chan struct{}, 1)}
}
func (s *Server) Connections() int64 { return s.active.Load() }

func ListenAndServeIdle(ctx context.Context, addr string, h Handler, auth Auth, idle time.Duration, busy func() bool) error {
	return ListenAndServeIdleReady(ctx, addr, h, auth, idle, busy, nil)
}

// ListenAndServeIdleReady is like ListenAndServeIdle but reports the effective
// bound address (including when addr uses port 0) before serving.
func ListenAndServeIdleReady(ctx context.Context, addr string, h Handler, auth Auth, idle time.Duration, busy func() bool, ready func(string)) error {
	if idle <= 0 {
		return ListenAndServeReady(ctx, addr, h, auth, ready)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if ready != nil {
		ready(ln.Addr().String())
	}
	s := NewServer(h, auth)
	srv := &http.Server{Handler: s}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t := time.NewTimer(idle)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = srv.Shutdown(context.Background())
			return nil
		case e := <-done:
			return e
		case <-s.activity:
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(idle)
		case <-t.C:
			if s.Connections() == 0 && (busy == nil || !busy()) {
				_ = srv.Shutdown(context.Background())
				return nil
			}
			t.Reset(idle)
		}
	}
}

func ListenAndServe(ctx context.Context, addr string, h Handler, auth Auth) error {
	srv := &http.Server{Addr: addr, Handler: &Server{Handler: h, Auth: auth}}
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	return srv.ListenAndServe()
}

// ListenAndServeReady is like ListenAndServe but reports the effective bound
// address (including when addr uses port 0) before serving.
func ListenAndServeReady(ctx context.Context, addr string, h Handler, auth Auth, ready func(string)) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: NewServer(h, auth)}
	if ready != nil {
		ready(ln.Addr().String())
	}
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	return srv.Serve(ln)
}
func ListenAndServeTLS(ctx context.Context, addr, certFile, keyFile string, h Handler, auth Auth, ready func(string)) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: NewServer(h, auth)}
	if ready != nil {
		ready(ln.Addr().String())
	}
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	return srv.ServeTLS(ln, certFile, keyFile)
}

func DialWebSocket(ctx context.Context, url string, token string) (*Conn, error) {
	opts := &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}}}
	c, resp, e := websocket.Dial(ctx, url, opts)
	if e != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: %v", ErrUnauthorized, e)
		}
		return nil, e
	}
	c.SetReadLimit(16 * 1024 * 1024)
	x := &wsIO{c: c}
	return NewConn(x, x, websocket.NetConn(ctx, c, websocket.MessageText)), nil
}
