package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"really-light-agent/internal/session"
	"strconv"
	"sync"
	"sync/atomic"
)

type connContextKey struct{}

func ConnFromContext(ctx context.Context) *Conn {
	c, _ := ctx.Value(connContextKey{}).(*Conn)
	return c
}

const Version = "2.0"

type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message) }

const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
	ServerError    = -32000
)

type Handler interface {
	Handle(context.Context, Request) (any, error)
}
type HandlerFunc func(context.Context, Request) (any, error)

func (f HandlerFunc) Handle(c context.Context, r Request) (any, error) { return f(c, r) }

type MessageReader interface{ ReadMessage() ([]byte, error) }
type MessageWriter interface{ WriteMessage([]byte) error }
const (
	connModeNone uint32 = 0
	connModeRLA  uint32 = 1
	connModeACP  uint32 = 2
)

type Conn struct {
	read        func() ([]byte, error)
	write       func([]byte) error
	close       func() error
	mu          sync.Mutex
	pending     map[string]chan Response
	seq         uint64
	handler     Handler
	done        chan struct{}
	closeOnce   sync.Once
	closeErr    error
	protocol    atomic.Uint32
	mode        atomic.Uint32
	initialized atomic.Bool
	standard    bool
	touched     atomic.Bool
	closedMu    sync.Mutex
	closed      map[string]bool
	subMu       sync.Mutex
	sources     map[string]*EventSource
}

// registerSource replaces an older subscription from the same frontend. The
// sequence prevents a slower, superseded subscribe request winning the race.
func (c *Conn) registerSource(source *EventSource) bool {
	if source.SubscriptionID == "" || source.Snapshot.ID == "" {
		return true
	}
	c.subMu.Lock()
	if c.sources == nil {
		c.sources = make(map[string]*EventSource)
	}
	old := c.sources[source.Snapshot.ID]
	if old != nil {
		next, e1 := strconv.ParseUint(source.SubscriptionID, 10, 64)
		prior, e2 := strconv.ParseUint(old.SubscriptionID, 10, 64)
		if e1 == nil && e2 == nil && next < prior {
			c.subMu.Unlock()
			return false
		}
	}
	c.sources[source.Snapshot.ID] = source
	c.subMu.Unlock()
	if old != nil {
		old.Close()
	}
	return true
}

func (c *Conn) releaseSource(source *EventSource) {
	if source.SubscriptionID != "" && source.Snapshot.ID != "" {
		c.subMu.Lock()
		if c.sources[source.Snapshot.ID] == source {
			delete(c.sources, source.Snapshot.ID)
		}
		c.subMu.Unlock()
	}
	source.Close()
}

func (c *Conn) Mode() uint32 { return c.mode.Load() }

func (c *Conn) SetModeRLA(v uint32) {
	c.mode.Store(connModeRLA)
	c.protocol.Store(v)
}

func (c *Conn) SetModeACP() {
	c.mode.Store(connModeACP)
	c.standard = true
}

func (c *Conn) ProtocolVersion() uint32 {
	v := c.protocol.Load()
	if v == 0 {
		return 1
	}
	return v
}
func (c *Conn) SetProtocolVersion(v uint32) {
	if v < 1 {
		v = 1
	}
	c.protocol.Store(v)
}
func (c *Conn) MarkClosed(id string) {
	// Serialize the state transition with wire writes.  This gives a close
	// request a real ordering barrier: a notification that was already writing
	// finishes before the session is marked closed, while later notifications
	// are dropped before they can pass the response.
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closedMu.Lock()
	if c.closed == nil {
		c.closed = map[string]bool{}
	}
	c.closed[id] = true
	c.closedMu.Unlock()
}
func (c *Conn) ClearClosed(id string) { c.closedMu.Lock(); delete(c.closed, id); c.closedMu.Unlock() }
func (c *Conn) IsClosed(id string) bool {
	c.closedMu.Lock()
	defer c.closedMu.Unlock()
	return c.closed[id]
}

func NewConn(r MessageReader, w MessageWriter, cl io.Closer) *Conn {
	c := &Conn{read: r.ReadMessage, write: w.WriteMessage, pending: map[string]chan Response{}, done: make(chan struct{})}
	if cl != nil {
		c.close = cl.Close
	} else {
		c.close = func() error { return nil }
	}
	return c
}
func (c *Conn) SetHandler(h Handler) {
	c.handler = h
	switch h.(type) {
	case *EditorAdapter:
		c.standard = true
		c.mode.Store(connModeACP)
	}
}
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		close(c.done)
		c.closeErr = c.close()
	})
	return c.closeErr
}
func (c *Conn) send(v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.write(b)
}
func key(id json.RawMessage) string { return string(id) }
func (c *Conn) Serve(ctx context.Context) error {
	for {
		b, e := c.read()
		if e != nil {
			c.Close()
			if errors.Is(e, io.EOF) {
				return nil
			}
			return e
		}
		var x struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   *Error          `json:"error"`
		}
		if e = json.Unmarshal(b, &x); e != nil {
			code := ParseError
			if len(bytes.TrimSpace(b)) > 0 && bytes.TrimSpace(b)[0] == '[' {
				code = InvalidRequest
			}
			_ = c.send(Response{JSONRPC: Version, ID: json.RawMessage("null"), Error: &Error{Code: code, Message: e.Error()}})
			continue
		}
		if x.Method == "" {
			var r Response
			if json.Unmarshal(b, &r) == nil {
				c.mu.Lock()
				ch := c.pending[key(r.ID)]
				delete(c.pending, key(r.ID))
				c.mu.Unlock()
				if ch != nil {
					ch <- r
				}
			}
			continue
		}
		req := Request{JSONRPC: x.JSONRPC, ID: x.ID, Method: x.Method, Params: x.Params}
		if c.handler == nil {
			if len(req.ID) > 0 {
				_ = c.send(Response{JSONRPC: Version, ID: req.ID, Error: &Error{Code: MethodNotFound, Message: "no handler"}})
			}
			continue
		}
		// Session events and ACP updates must stay in wire order; dispatching
		// each notification in a separate goroutine can reorder deltas, resets,
		// replay, and live state transitions.
		if (req.Method == "rla/session/event" || req.Method == "session/update") && len(req.ID) == 0 {
			c.dispatch(ctx, req)
		} else {
			go c.dispatch(ctx, req)
		}
	}
}
func (c *Conn) dispatch(ctx context.Context, r Request) {
	ctx = context.WithValue(ctx, connContextKey{}, c)
	if c.standard && !c.initialized.Load() && r.Method != "initialize" {
		if len(r.ID) > 0 {
			_ = c.send(Response{JSONRPC: Version, ID: r.ID, Error: &Error{Code: InvalidRequest, Message: "initialize must be called first"}})
		}
		return
	}
	if c.standard && c.initialized.Load() && r.Method == "initialize" && c.touched.Load() {
		if len(r.ID) > 0 {
			_ = c.send(Response{JSONRPC: Version, ID: r.ID, Error: &Error{Code: InvalidRequest, Message: "initialize must be called first"}})
		}
		return
	}
	if c.standard && c.initialized.Load() && r.Method != "initialize" {
		c.touched.Store(true)
	}
	v, e := c.handler.Handle(ctx, r)
	if (r.Method == "initialize" || r.Method == "rla/initialize") && e == nil {
		c.initialized.Store(true)
	}
	if len(r.ID) == 0 {
		return
	}
	// Subscriptions acknowledge with a snapshot, then replay/live-stream events
	// as private metadata notifications so standard ACP clients can ignore them.
	var sub *EventSource
	if source, ok := v.(*EventSource); ok {
		sub = source
		if !c.registerSource(sub) {
			sub.Close()
			_ = c.send(Response{JSONRPC: Version, ID: r.ID, Error: &Error{Code: ServerError, Message: "subscription superseded"}})
			return
		}
		if sub.Window {
			v = map[string]any{"snapshot": sub.Snapshot, "events": sub.Initial}
		} else {
			v = sub.Snapshot
		}
	}
	o := Response{JSONRPC: Version, ID: r.ID, Result: v}
	if e != nil {
		o.Result = nil
		if x, ok := e.(*Error); ok {
			o.Error = x
		} else {
			o.Error = &Error{Code: InternalError, Message: e.Error()}
		}
	}
	if err := c.send(o); err != nil {
		if sub != nil {
			c.releaseSource(sub)
		}
		return
	}
	if sub != nil {
		go func() {
			defer c.releaseSource(sub)
			for {
				select {
				case ev, ok := <-sub.Events:
					if !ok {
						return
					}
					payload := rlaEventPayload{Event: ev, SubscriptionID: sub.SubscriptionID}
					if c.Notify("rla/session/event", payload) != nil {
						return
					}
				case <-c.done:
					return
				}
			}
		}()
	}
}
func (c *Conn) Notify(m string, p any) error {
	return c.notify(m, p, false)
}

// notify allows the close path to publish the final cancelled/idle update
// after it has installed the session-close barrier.  It is intentionally not
// part of the public protocol surface.
func (c *Conn) notify(m string, p any, allowClosed bool) error {
	b, e := json.Marshal(Request{JSONRPC: Version, Method: m, Params: raw(p)})
	if e != nil {
		return e
	}
	var sid struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw(p), &sid)
	c.mu.Lock()
	defer c.mu.Unlock()
	if sid.SessionID != "" && !allowClosed {
		c.closedMu.Lock()
		closed := c.closed[sid.SessionID]
		c.closedMu.Unlock()
		if closed {
			return nil
		}
	}
	return c.write(b)
}

type rlaEventPayload struct {
	session.Event
	SubscriptionID string `json:"subscriptionId,omitempty"`
}

func (c *Conn) notifyClosed(m string, p any) error { return c.notify(m, p, true) }
func raw(v any) json.RawMessage                    { b, _ := json.Marshal(v); return b }
func (c *Conn) Call(ctx context.Context, m string, p any) (any, error) {
	if c == nil {
		return nil, io.EOF
	}
	var scoped struct {
		SessionID string `json:"sessionId"`
	}
	if b, e := json.Marshal(p); e == nil {
		_ = json.Unmarshal(b, &scoped)
	}
	if scoped.SessionID != "" && c.IsClosed(scoped.SessionID) {
		return nil, &Error{Code: -32002, Message: "session is closed", Data: map[string]string{"sessionId": scoped.SessionID}}
	}
	select {
	case <-c.done:
		return nil, io.EOF
	default:
	}
	c.mu.Lock()
	c.seq++
	id := json.RawMessage(fmt.Sprintf("%d", c.seq))
	ch := make(chan Response, 1)
	c.pending[key(id)] = ch
	c.mu.Unlock()
	if e := c.send(Request{JSONRPC: Version, ID: id, Method: m, Params: raw(p)}); e != nil {
		c.mu.Lock()
		delete(c.pending, key(id))
		c.mu.Unlock()
		return nil, e
	}
	select {
	case r := <-ch:
		if r.Error != nil {
			return nil, r.Error
		}
		return r.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, key(id))
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		return nil, io.EOF
	}
}
