package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tui"
	"strings"
	"sync"
	"time"
)

type rpcClient struct {
	c          *acp.Conn
	url, token string
	infoName   string
	mu         sync.Mutex
	subs       map[string]chan session.Event
	subIDs     map[string]string
	nextSub    uint64
	closeOnce  sync.Once
	closeErr   error
}

func (x *rpcClient) ModelContextWindow(ctx context.Context, model string) (int64, error) {
	var result struct {
		ContextMax int64 `json:"contextMax"`
	}
	err := x.call(ctx, "rla/provider/model-context", map[string]string{"model": model}, &result)
	return result.ContextMax, err
}

func newRPCClient(ctx context.Context, url, token string) (*rpcClient, error) {
	c, e := acp.DialWebSocket(ctx, url, token)
	if e != nil {
		return nil, e
	}
	x := &rpcClient{c: c, url: url, token: token, subs: map[string]chan session.Event{}, subIDs: map[string]string{}}
	c.SetHandler(acp.HandlerFunc(func(_ context.Context, r acp.Request) (any, error) {
		if r.Method == "rla/session/event" {
			var p struct {
				session.Event
				SubscriptionID string `json:"subscriptionId"`
			}
			if json.Unmarshal(r.Params, &p) == nil {
				x.mu.Lock()
				if ch := x.subs[p.SessionID]; ch != nil && (p.SubscriptionID == "" || p.SubscriptionID == x.subIDs[p.SessionID]) {
					select {
					case ch <- p.Event:
					default:
						close(ch)
						delete(x.subs, p.SessionID)
						delete(x.subIDs, p.SessionID)
					}
				}
				x.mu.Unlock()
			}
		}
		return nil, nil
	}))
	go func() {
		_ = c.Serve(ctx)
		x.mu.Lock()
		for id, ch := range x.subs {
			close(ch)
			delete(x.subs, id)
			delete(x.subIDs, id)
		}
		x.mu.Unlock()
	}()
	rawInit, e := c.Call(ctx, "rla/initialize", map[string]any{
		"protocolVersion": acp.RLAProtocolVersion,
		"clientInfo":      map[string]string{"name": "rla-cli"},
	})
	if e != nil {
		_ = c.Close()
		return nil, e
	}
	var initRes struct {
		Info struct {
			Name string `json:"name"`
		} `json:"info"`
	}
	if b, err := json.Marshal(rawInit); err == nil {
		_ = json.Unmarshal(b, &initRes)
	}
	x.infoName = initRes.Info.Name
	return x, nil
}

func (x *rpcClient) Reconnect(ctx context.Context) (tui.Client, error) {
	return newRPCClient(ctx, x.url, x.token)
}
func (x *rpcClient) call(ctx context.Context, m string, p any, v any) error {
	r, e := x.c.Call(ctx, m, p)
	if e != nil {
		return e
	}
	b, e := json.Marshal(r)
	if e == nil && v != nil {
		e = json.Unmarshal(b, v)
	}
	return e
}
func (x *rpcClient) Subscribe(ctx context.Context, id string, after uint64) (<-chan session.Event, error) {
	return x.subscribe(ctx, id, after, false)
}
func (x *rpcClient) SubscribeRecent(ctx context.Context, id string) (<-chan session.Event, error) {
	return x.subscribe(ctx, id, 0, true)
}
func (x *rpcClient) SubscribeWindow(ctx context.Context, id string, width, height int) (session.Snapshot, []session.Event, <-chan session.Event, error) {
	x.mu.Lock()
	ch := make(chan session.Event, 512)
	if old := x.subs[id]; old != nil {
		close(old)
	}
	x.subs[id] = ch
	x.nextSub++
	subscriptionID := fmt.Sprint(x.nextSub)
	x.subIDs[id] = subscriptionID
	x.mu.Unlock()
	var result struct {
		Snapshot session.Snapshot `json:"snapshot"`
		Events   []session.Event  `json:"events"`
	}
	err := x.call(ctx, "rla/session/subscribe", map[string]any{"sessionId": id, "width": width, "height": height, "subscriptionId": subscriptionID}, &result)
	if err == nil {
		return result.Snapshot, result.Events, ch, nil
	}
	x.mu.Lock()
	if x.subs[id] == ch {
		delete(x.subs, id)
		delete(x.subIDs, id)
		close(ch)
	}
	x.mu.Unlock()
	var rpcErr *acp.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == acp.ServerError && strings.Contains(rpcErr.Message, "subscription superseded") {
		return session.Snapshot{}, nil, nil, fmt.Errorf("%w: %v", tui.ErrSubscriptionSuperseded, err)
	}
	return session.Snapshot{}, nil, nil, err
}
func (x *rpcClient) subscribe(ctx context.Context, id string, after uint64, recent bool) (<-chan session.Event, error) {
	x.mu.Lock()
	ch := make(chan session.Event, 512)
	// There is one active stream per session on this client. Replacing a
	// stream must wake the previous TUI listener; otherwise it can remain
	// blocked forever after a session switch/reconnect.
	if old := x.subs[id]; old != nil {
		close(old)
	}
	x.subs[id] = ch
	x.nextSub++
	subscriptionID := fmt.Sprint(x.nextSub)
	x.subIDs[id] = subscriptionID
	x.mu.Unlock()
	var s session.Snapshot
	params := map[string]any{"sessionId": id, "after": after, "subscriptionId": subscriptionID}
	if recent {
		params["limit"] = 200
	}
	err := x.call(ctx, "rla/session/subscribe", params, &s)
	if e := err; e != nil {
		x.mu.Lock()
		if x.subs[id] == ch {
			delete(x.subs, id)
			delete(x.subIDs, id)
			close(ch)
		}
		x.mu.Unlock()
		var rpcErr *acp.Error
		if errors.As(e, &rpcErr) && rpcErr.Code == acp.ServerError && strings.Contains(rpcErr.Message, "subscription superseded") {
			return nil, fmt.Errorf("%w: %v", tui.ErrSubscriptionSuperseded, e)
		}
		return nil, e
	}
	return ch, nil
}
func (x *rpcClient) Prompt(ctx context.Context, id, prompt string) error {
	_, e := x.PromptID(ctx, id, prompt)
	return e
}
func (x *rpcClient) PromptWithMode(ctx context.Context, id, prompt, mode string) error {
	return x.call(ctx, "rla/session/prompt", map[string]any{"sessionId": id, "prompt": prompt, "mode": mode}, nil)
}
func (x *rpcClient) PromptImages(ctx context.Context, id, prompt string, images []session.Image) error {
	return x.call(ctx, "rla/session/prompt", map[string]any{"sessionId": id, "prompt": prompt, "images": images}, nil)
}
func (x *rpcClient) PromptID(ctx context.Context, id, prompt string) (string, error) {
	var v struct {
		TurnID string `json:"turnId"`
	}
	e := x.call(ctx, "rla/session/prompt", map[string]any{"sessionId": id, "prompt": prompt}, &v)
	return v.TurnID, e
}
func (x *rpcClient) Cancel(ctx context.Context, id string) error {
	return x.call(ctx, "rla/session/cancel", map[string]string{"sessionId": id}, nil)
}
func (x *rpcClient) Permission(ctx context.Context, id, pid string, allow bool) error {
	return x.call(ctx, "rla/permission/resolve", map[string]any{"sessionId": id, "permissionId": pid, "allow": allow}, nil)
}
func (x *rpcClient) StartBackground(ctx context.Context, id, command string) (session.Background, error) {
	var bg session.Background
	e := x.call(ctx, "rla/session/background/start", map[string]string{"sessionId": id, "command": command}, &bg)
	return bg, e
}
func (x *rpcClient) Backgrounds(ctx context.Context, id string) ([]session.Background, error) {
	var result struct {
		Backgrounds []session.Background `json:"backgrounds"`
	}
	e := x.call(ctx, "rla/session/background/list", map[string]string{"sessionId": id}, &result)
	return result.Backgrounds, e
}
func (x *rpcClient) KillBackground(ctx context.Context, id, bgID string) error {
	return x.call(ctx, "rla/session/background/kill", map[string]string{"sessionId": id, "backgroundId": bgID}, nil)
}
func (x *rpcClient) BackgroundLog(ctx context.Context, id, bgID string, limit int) (string, error) {
	var result struct {
		Text string `json:"text"`
	}
	e := x.call(ctx, "rla/session/background/log", map[string]any{"sessionId": id, "backgroundId": bgID, "limit": limit}, &result)
	return result.Text, e
}
func (x *rpcClient) Create(ctx context.Context, cwd, model, reasoning string) (session.Snapshot, error) {
	var s session.Snapshot
	if cwd == "" {
		cwd = "."
	}
	absolute, err := filepath.Abs(cwd)
	if err != nil {
		return s, err
	}
	cwd = absolute
	e := x.call(ctx, "rla/session/new", map[string]string{"cwd": cwd, "model": model, "reasoning": reasoning}, &s)
	return s, e
}
func (x *rpcClient) Get(ctx context.Context, id string) (session.Snapshot, error) {
	var s session.Snapshot
	err := x.call(ctx, "rla/session/get", map[string]string{"sessionId": id}, &s)
	return s, err
}
func (x *rpcClient) String() string {
	if x == nil || x.c == nil {
		return ""
	}
	return fmt.Sprintf("%p", x.c)
}
func (x *rpcClient) Command(ctx context.Context, id, method, arg string) error {
	switch method {
	case "permission":
		return x.call(ctx, "rla/session/set-permission-mode", map[string]string{"sessionId": id, "mode": arg}, nil)
	case "resume":
		var s session.Snapshot
		return x.call(ctx, "rla/session/get", map[string]string{"sessionId": arg}, &s)
	case "fork":
		var s session.Snapshot
		return x.call(ctx, "rla/session/fork", map[string]string{"sessionId": id, "leaf": arg}, &s)
	case "tree":
		_, e := x.c.Call(ctx, "rla/session/history", map[string]any{"sessionId": id, "offset": 0, "limit": 100})
		return e
	case "model", "reasoning":
		var s session.Snapshot
		if e := x.call(ctx, "rla/session/get", map[string]string{"sessionId": id}, &s); e != nil {
			return e
		}
		if method == "model" {
			if s.Model != arg {
				s.Reasoning = ""
			}
			s.Model = arg
		} else {
			return x.call(ctx, "rla/session/set-reasoning", map[string]string{"sessionId": id, "value": arg}, nil)
		}
		return x.call(ctx, "rla/session/configure", map[string]any{"sessionId": id, "model": s.Model, "reasoning": s.Reasoning}, nil)
	case "jumpto":
		return x.call(ctx, "rla/session/switch", map[string]string{"sessionId": id, "leaf": arg}, nil)
	case "queue-clear":
		return x.call(ctx, "rla/session/clear-queue", map[string]string{"sessionId": id}, nil)
	}
	return fmt.Errorf("unsupported command %s", method)
}

func (x *rpcClient) ReasoningOptions(ctx context.Context, id string) ([]string, error) {
	var out struct {
		Options []string `json:"options"`
	}
	err := x.call(ctx, "rla/session/reasoning-options", map[string]string{"sessionId": id}, &out)
	return out.Options, err
}

func (x *rpcClient) ProviderConnect(ctx context.Context, cfg tui.ProviderConfig) ([]string, error) {
	params := map[string]any{
		"id":       cfg.ID,
		"name":     cfg.ID,
		"protocol": cfg.Protocol,
		"baseURL":  cfg.BaseURL,
	}
	if cfg.APIKey != "" {
		params["apiKey"] = cfg.APIKey
	}
	var out struct {
		Models []string `json:"models"`
	}
	if err := x.call(ctx, "rla/provider/connect", params, &out); err != nil {
		var rpcErr *acp.Error
		if errors.As(err, &rpcErr) && rpcErr.Code == acp.MethodNotFound {
			return nil, fmt.Errorf("connected daemon does not support provider connection; restart it with the current rla binary")
		}
		return nil, err
	}
	return out.Models, nil
}

func (x *rpcClient) ProviderTemplates(ctx context.Context) ([]tui.ProviderTemplate, error) {
	var out []tui.ProviderTemplate
	if err := x.call(ctx, "rla/provider/list", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (x *rpcClient) ModelOptions(ctx context.Context, _ string) ([]string, error) {
	var out struct {
		Models []string `json:"models"`
	}
	if err := x.call(ctx, "rla/provider/models", nil, &out); err != nil {
		return nil, err
	}
	return out.Models, nil
}

func (x *rpcClient) ListSessions(ctx context.Context) ([]tui.SessionItem, error) {
	var out struct {
		Sessions []struct {
			ID        string    `json:"sessionId"`
			CWD       string    `json:"cwd"`
			Model     string    `json:"model"`
			Title     string    `json:"title"`
			UpdatedAt time.Time `json:"updatedAt"`
		} `json:"sessions"`
	}
	if err := x.call(ctx, "rla/session/list", nil, &out); err != nil {
		return nil, err
	}
	items := make([]tui.SessionItem, 0, len(out.Sessions))
	for _, item := range out.Sessions {
		if strings.TrimSpace(item.Title) == "" {
			continue
		}
		items = append(items, tui.SessionItem{ID: item.ID, CWD: item.CWD, Model: item.Model, Title: item.Title, UpdatedAt: item.UpdatedAt})
	}
	return items, nil
}

func (x *rpcClient) Session(ctx context.Context, id, method, arg string) (session.Snapshot, error) {
	var s session.Snapshot
	switch method {
	case "new":
		cwd := ""
		if id != "" {
			current, err := x.Get(ctx, id)
			if err != nil {
				return s, err
			}
			cwd = current.CWD
			if strings.TrimSpace(arg) == "" {
				arg = current.Model
			}
		}
		return x.Create(ctx, cwd, arg, "")
	case "resume":
		e := x.call(ctx, "rla/session/get", map[string]string{"sessionId": arg}, &s)
		return s, e
	case "fork":
		e := x.call(ctx, "rla/session/fork", map[string]string{"sessionId": id, "leaf": arg}, &s)
		return s, e
	case "delete":
		e := x.call(ctx, "rla/session/delete", map[string]string{"sessionId": id}, nil)
		return s, e
	default:
		return s, fmt.Errorf("unsupported session command %s", method)
	}
}
func (x *rpcClient) History(ctx context.Context, id string, offset, limit int) ([]session.Entry, error) {
	var out []session.Entry
	e := x.call(ctx, "rla/session/history", map[string]any{"sessionId": id, "offset": offset, "limit": limit}, &out)
	return out, e
}

func (x *rpcClient) HistoryBefore(ctx context.Context, id string, before uint64, limit int) ([]session.Entry, error) {
	var out []session.Entry
	err := x.call(ctx, "rla/session/history-before", map[string]any{"sessionId": id, "before": before, "limit": limit}, &out)
	return out, err
}
func (x *rpcClient) HistoryAfter(ctx context.Context, id string, after uint64, limit int) ([]session.Entry, error) {
	var out []session.Entry
	err := x.call(ctx, "rla/session/history-after", map[string]any{"sessionId": id, "after": after, "limit": limit}, &out)
	return out, err
}
func (x *rpcClient) SearchHistory(ctx context.Context, id, query string, from uint64, backward bool) (uint64, bool, error) {
	var result struct {
		Seq     uint64 `json:"seq"`
		Wrapped bool   `json:"wrapped"`
	}
	err := x.call(ctx, "rla/session/history-search", map[string]any{"sessionId": id, "query": query, "after": from, "backward": backward}, &result)
	return result.Seq, result.Wrapped, err
}

func compactMessage(queued bool) string {
	if queued {
		return "context compaction scheduled for the next turn"
	}
	return "scheduled context compaction canceled"
}

func (x *rpcClient) Slash(ctx context.Context, id, method, arg string) (string, error) {
	switch method {
	case "compact":
		var out struct {
			Queued  bool   `json:"queued"`
			Message string `json:"message"`
		}
		if e := x.call(ctx, "rla/session/compact", map[string]string{"sessionId": id}, &out); e != nil {
			return "", e
		}
		if out.Message == "" {
			out.Message = compactMessage(out.Queued)
		}
		return out.Message, nil
	case "mcp", "skills":
		kind := map[string]string{"mcp": "mcp", "skills": "skill"}[method]
		var out struct {
			Items []struct {
				Kind        string `json:"kind"`
				Name        string `json:"name"`
				Description string `json:"description"`
				URI         string `json:"uri"`
			} `json:"items"`
		}
		if e := x.call(ctx, "rla/ecosystem/list", map[string]string{"sessionId": id, "kind": kind}, &out); e != nil {
			return "", e
		}
		if len(out.Items) == 0 {
			return fmt.Sprintf("no configured %s", method), nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s:\n", method)
		for _, item := range out.Items {
			fmt.Fprintf(&b, "- %s", item.Name)
			if item.Description != "" {
				fmt.Fprintf(&b, ": %s", item.Description)
			}
			if item.URI != "" {
				fmt.Fprintf(&b, " (%s)", item.URI)
			}
			b.WriteByte('\n')
		}
		return strings.TrimSpace(b.String()), nil
	default:
		return "", fmt.Errorf("unsupported slash command /%s", method)
	}
}

func (x *rpcClient) Connect(ctx context.Context, url, token string) (tui.Client, error) {
	if strings.TrimSpace(url) == "" {
		return nil, fmt.Errorf("websocket URL is required")
	}
	return newRPCClient(ctx, url, token)
}

func (x *rpcClient) Disconnect(context.Context) error {
	if x == nil || x.c == nil {
		return nil
	}
	x.closeOnce.Do(func() { x.closeErr = x.c.Close() })
	return x.closeErr
}

func (x *rpcClient) Ecosystem(ctx context.Context, id, kind, action, name, source, transport string, enabled, confirmed bool) ([]tui.EcosystemItem, error) {
	var out struct {
		Items []tui.EcosystemItem `json:"items"`
	}
	err := x.call(ctx, "rla/ecosystem/manage", map[string]any{"sessionId": id, "kind": kind, "action": action, "name": name, "source": source, "transport": transport, "enabled": enabled, "confirmed": confirmed}, &out)
	return out.Items, err
}

func (x *rpcClient) GetSystemContext(ctx context.Context) (string, error) {
	var out struct {
		Content string `json:"content"`
	}
	err := x.call(ctx, "rla/system-context/get", nil, &out)
	return out.Content, err
}

func (x *rpcClient) SetSystemContext(ctx context.Context, content string) error {
	return x.call(ctx, "rla/system-context/set", map[string]string{"content": content}, nil)
}
