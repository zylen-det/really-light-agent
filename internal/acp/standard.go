package acp

// This file contains the stdio-oriented ACP surface. ACP v2 is the primary
// negotiated protocol, with a schema-valid v1 compatibility path for clients
// that still use the legacy initialize and prompt shapes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"really-light-agent/internal/session"
	"really-light-agent/internal/version"
)

type StandardHandler struct {
	Manager       *session.Manager
	mu            sync.Mutex
	idem          map[string]string
	closed        closeRegistry
	ConfigOptions func(session.Snapshot) []map[string]any
	DefaultModel  func(context.Context) string
	mcpMu         sync.Mutex
	mcp           map[string][]*stdioMCP
}
type sessionCreateResult struct {
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Model     string `json:"model"`
	Reasoning string `json:"reasoning"`
	Leaf      string `json:"leaf"`
	TurnID    string `json:"turnId,omitempty"`
	Seq       uint64 `json:"seq"`
}

func NewStandardHandler(m *session.Manager) *StandardHandler {
	return &StandardHandler{Manager: m, idem: map[string]string{}, mcp: map[string][]*stdioMCP{}}
}

func advertisedCommands() []map[string]any {
	entries := []struct{ name, description string }{
		{"new", "Create a new session"},
		{"resume", "Resume a session"},
		{"fork", "Fork the current session"},
		{"tree", "Show session history"},
		{"jumpto", "Jump to a history position"},
		{"model", "Change the active model"},
		{"reasoning", "Change reasoning effort"},
		{"compact", "Toggle compaction for the next turn"},
		{"context", "Show context usage"},
		{"mcp", "List configured MCP servers"},
		{"skills", "List configured skills"},
		{"connect", "Connect to another backend"},
		{"disconnect", "Disconnect the current frontend"},
		{"settings", "Show session settings"},
		{"help", "Show available commands"},
		{"exit", "Exit the frontend"},
	}
	out := make([]map[string]any, 0, len(entries))
	for _, x := range entries {
		out = append(out, map[string]any{"name": x.name, "description": x.description, "type": "command"})
	}
	return out
}

type standardParams struct {
	SessionID     string           `json:"sessionId"`
	CWD           string           `json:"cwd"`
	Model         string           `json:"model"`
	Reasoning     string           `json:"reasoningEffort"`
	Prompt        any              `json:"prompt"`
	TurnID        string           `json:"turnId"`
	Mode          string           `json:"mode"`
	ConfigOptions []map[string]any `json:"configOptions"`
	MCPServers    []map[string]any `json:"mcpServers"`
}
type initParams struct {
	ProtocolVersion any `json:"protocolVersion"`
}

func (h *StandardHandler) Handle(ctx context.Context, r Request) (any, error) {
	if h == nil || h.Manager == nil {
		return nil, &Error{Code: InternalError, Message: "session manager unavailable"}
	}
	// ACP v1 only exposes the legacy prompt surface for this handler.  Keep
	// methods that are capability-gated in v1 honest: a client must receive
	// method-not-found when it probes a method we did not advertise.
	if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() < 2 {
		switch r.Method {
		case "session/list", "session/close", "session/delete", "session/fork":
			return nil, &Error{Code: MethodNotFound, Message: fmt.Sprintf("ACP method %q is not advertised", r.Method)}
		}
	}
	switch r.Method {
	case "initialize":
		var raw map[string]any
		if e := json.Unmarshal(r.Params, &raw); e != nil {
			return nil, &Error{Code: InvalidParams, Message: e.Error()}
		}
		pv, ok := raw["protocolVersion"]
		if !ok {
			return nil, &Error{Code: InvalidParams, Message: "protocolVersion is required"}
		}
		n, ok := pv.(float64)
		if !ok || n != float64(int(n)) {
			return nil, &Error{Code: InvalidParams, Message: "protocolVersion must be an integer"}
		}
		if n < 0 || n > 65535 {
			return nil, &Error{Code: InvalidParams, Message: "protocolVersion out of range"}
		}
		if n == 0 {
			return nil, &Error{Code: -32022, Message: "unsupported protocol version", Data: map[string]any{"requested": 0, "supported": []int{1, 2}}}
		}
		if n > 2 {
			n = 2
		}
		p := initParams{ProtocolVersion: n}
		v := 1
		if n, ok := p.ProtocolVersion.(float64); ok && n >= 2 {
			if c := ConnFromContext(ctx); c != nil {
				c.SetProtocolVersion(2)
				v = 2
			}
		}
		result := map[string]any{"protocolVersion": v}
		if v >= 2 {
			// ACP v2 puts capabilities at the response root.  Capability
			// markers are objects ({}), not legacy boolean flags.
			result["capabilities"] = map[string]any{"session": map[string]any{
				"delete":  map[string]any{},
				"options": map[string]any{},
				"fork":    map[string]any{},
				"mcp":     map[string]any{"stdio": map[string]any{}},
			}}
			result["info"] = map[string]any{"name": "really-light-agent", "version": version.Get()}
			// These are the only optional session methods implemented by the
			// standard handler. Advertising them makes capability-gated clients
			// use the methods instead of treating a successful response as a
			// protocol violation.
		} else {
			result["agentCapabilities"] = map[string]any{"promptCapabilities": map[string]any{"image": false, "audio": false, "embeddedContext": false}}
			result["agentInfo"] = map[string]any{"name": "really-light-agent", "version": version.Get()}
		}
		return result, nil
	case "session/new":
		var p standardParams
		if err := json.Unmarshal(r.Params, &p); err != nil {
			return nil, &Error{Code: InvalidParams, Message: err.Error()}
		}
		if strings.TrimSpace(p.CWD) == "" {
			return nil, &Error{Code: InvalidParams, Message: "cwd is required"}
		}
		if !filepath.IsAbs(p.CWD) {
			return nil, &Error{Code: InvalidParams, Message: "cwd must be absolute"}
		}
		if len(p.MCPServers) > 0 {
			for _, server := range p.MCPServers {
				typ, hasType := server["type"].(string)
				if c := ConnFromContext(ctx); c == nil || c.ProtocolVersion() >= 2 {
					if !hasType || typ != "stdio" {
						return nil, &Error{Code: InvalidParams, Message: "mcp transport is not supported"}
					}
				} else if hasType && typ != "" && typ != "stdio" {
					return nil, &Error{Code: InvalidParams, Message: "mcp transport is not supported"}
				}
			}
			if e := validateUniqueMCPNames(p.MCPServers); e != nil {
				return nil, &Error{Code: InvalidParams, Message: e.Error()}
			}
		}
		if p.Model == "" {
			p.Model = os.Getenv("RLA_MODEL")
			if p.Model == "" && h.DefaultModel != nil {
				p.Model = h.DefaultModel(ctx)
			}
		}
		model, reasoning, permission, e := h.initialConfig(p.CWD, p.Model, p.Reasoning, "", p.ConfigOptions)
		if e != nil {
			return nil, e
		}
		s, e := h.Manager.Create(p.CWD, model, reasoning)
		if e != nil {
			return nil, e
		}
		if permission != "" {
			if e = h.Manager.SetPermissionMode(s.ID, permission); e != nil {
				_ = h.Manager.Delete(s.ID)
				return nil, e
			}
			s, _ = h.Manager.Get(s.ID)
		}
		if c := ConnFromContext(ctx); c != nil && len(p.MCPServers) > 0 {
			if e := h.startMCP(ctx, s.ID, p.CWD, p.MCPServers); e != nil {
				_ = h.Manager.Delete(s.ID)
				return nil, &Error{Code: InvalidParams, Message: e.Error()}
			}
		}
		result := map[string]any{"sessionId": s.ID, "configOptions": h.configOptionsFor(ctx, s)}
		if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
			result["availableCommands"] = advertisedCommands()
		}
		return result, nil
	case "session/set_config_option":
		return h.setConfig(ctx, r.Params)
	case "session/options":
		var p standardParams
		if e := json.Unmarshal(r.Params, &p); e != nil {
			return nil, &Error{Code: InvalidParams, Message: e.Error()}
		}
		if p.SessionID == "" {
			if strings.TrimSpace(p.CWD) == "" || !filepath.IsAbs(p.CWD) {
				return nil, &Error{Code: InvalidParams, Message: "cwd must be absolute"}
			}
			model := os.Getenv("RLA_MODEL")
			if model == "" && h.DefaultModel != nil {
				model = h.DefaultModel(ctx)
			}
			s := session.Snapshot{CWD: p.CWD, Model: model, Reasoning: p.Reasoning}
			result := map[string]any{"configOptions": h.configOptionsFor(ctx, s)}
			if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
				result["availableCommands"] = advertisedCommands()
			}
			return result, nil
		}
		s, e := h.Manager.Get(p.SessionID)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		result := map[string]any{"configOptions": h.configOptionsFor(ctx, s)}
		if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
			result["availableCommands"] = advertisedCommands()
		}
		return result, nil
	case "session/close":
		var p standardParams
		_ = json.Unmarshal(r.Params, &p)
		if p.SessionID == "" {
			return nil, &Error{Code: InvalidParams, Message: "sessionId required"}
		}
		if _, e := h.Manager.Get(p.SessionID); e != nil {
			if errors.Is(e, os.ErrNotExist) {
				return map[string]any{}, nil
			}
			return nil, sessionError(e, p.SessionID)
		}
		snap, ch, done, e := h.Manager.Subscribe(p.SessionID, 0)
		_ = snap
		if e == nil {
			_ = h.Manager.Cancel(p.SessionID)
			deadline := time.NewTimer(2 * time.Second)
			wait := true
			for wait {
				select {
				case ev, ok := <-ch:
					if !ok {
						wait = false
					} else if ev.Type == "turn_end" {
						if c := ConnFromContext(ctx); c != nil {
							// Install the barrier before publishing the final
							// cancellation.  Other forwarding goroutines are then
							// suppressed, while this one forced update remains before
							// the close response.
							c.MarkClosed(p.SessionID)
							h.notifyWith(ctx, p.SessionID, ev, true, false)
						} else {
							h.notify(ctx, p.SessionID, ev)
						}
						wait = false
					}
				case <-deadline.C:
					wait = false
				}
			}
			deadline.Stop()
			done()
		}
		h.stopMCP(p.SessionID)
		// Close the connection's view before returning the response.  Prompt
		// forwarding runs independently from the close request; marking first
		// makes its final select drop any queued session events rather than
		// writing them after the successful close response.
		if c := ConnFromContext(ctx); c != nil {
			c.MarkClosed(p.SessionID)
		} else {
			h.closed.mark(p.SessionID)
		}
		return map[string]any{}, nil
	case "session/list":
		return h.sessionList(ctx, r.Params)
	case "session/delete":
		return h.sessionDelete(ctx, r.Params)
	case "session/fork":
		if c := ConnFromContext(ctx); c == nil || c.ProtocolVersion() < 2 {
			return nil, &Error{Code: MethodNotFound, Message: "session fork is not advertised"}
		}
		var p struct {
			SessionID     string           `json:"sessionId"`
			CWD           string           `json:"cwd"`
			CursorID      *string          `json:"cursorId"`
			ConfigOptions []map[string]any `json:"configOptions"`
			MCPServers    []map[string]any `json:"mcpServers"`
		}
		if e := json.Unmarshal(r.Params, &p); e != nil {
			return nil, &Error{Code: InvalidParams, Message: e.Error()}
		}
		if p.SessionID == "" || strings.TrimSpace(p.CWD) == "" || !filepath.IsAbs(p.CWD) {
			return nil, &Error{Code: InvalidParams, Message: "sessionId and absolute cwd are required"}
		}
		if p.CursorID != nil && strings.TrimSpace(*p.CursorID) != "" {
			return nil, &Error{Code: InvalidParams, Message: "cursorId is not supported"}
		}
		if len(p.MCPServers) > 0 {
			for _, server := range p.MCPServers {
				if typ, ok := server["type"].(string); !ok || typ != "stdio" {
					return nil, &Error{Code: InvalidParams, Message: "mcp transport is not supported"}
				}
			}
			if e := validateUniqueMCPNames(p.MCPServers); e != nil {
				return nil, &Error{Code: InvalidParams, Message: e.Error()}
			}
		}
		source, e := h.Manager.Get(p.SessionID)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		model, reasoning, permission, e := h.initialConfig(p.CWD, source.Model, source.Reasoning, source.PermissionMode, p.ConfigOptions)
		if e != nil {
			return nil, e
		}
		forked, e := h.Manager.ForkAt(p.SessionID, "", p.CWD)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		if model != forked.Model || reasoning != forked.Reasoning {
			if e = h.Manager.Configure(forked.ID, model, reasoning); e != nil {
				_ = h.Manager.Delete(forked.ID)
				return nil, e
			}
			forked, _ = h.Manager.Get(forked.ID)
		}
		if permission != forked.PermissionMode {
			if e = h.Manager.SetPermissionMode(forked.ID, permission); e != nil {
				_ = h.Manager.Delete(forked.ID)
				return nil, e
			}
			forked, _ = h.Manager.Get(forked.ID)
		}
		if len(p.MCPServers) > 0 {
			if e := h.startMCP(ctx, forked.ID, p.CWD, p.MCPServers); e != nil {
				_ = h.Manager.Delete(forked.ID)
				return nil, &Error{Code: InvalidParams, Message: e.Error()}
			}
		}
		return map[string]any{"sessionId": forked.ID, "configOptions": h.configOptionsFor(ctx, forked)}, nil
	case "session/load", "session/resume":
		if c := ConnFromContext(ctx); c == nil || c.ProtocolVersion() < 2 {
			return nil, &Error{Code: MethodNotFound, Message: "session resume is not advertised"}
		}
		var p standardParams
		_ = json.Unmarshal(r.Params, &p)
		if p.SessionID == "" {
			return nil, &Error{Code: InvalidParams, Message: "sessionId required"}
		}
		snap, e := h.Manager.Get(p.SessionID)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		if len(p.MCPServers) > 0 {
			for _, server := range p.MCPServers {
				if typ, ok := server["type"].(string); !ok || typ != "stdio" {
					return nil, &Error{Code: InvalidParams, Message: "mcp transport is not supported"}
				}
			}
			if e := validateUniqueMCPNames(p.MCPServers); e != nil {
				return nil, &Error{Code: InvalidParams, Message: e.Error()}
			}
			if e := h.startMCP(ctx, p.SessionID, snap.CWD, p.MCPServers); e != nil {
				return nil, &Error{Code: InvalidParams, Message: e.Error()}
			}
		}
		if c := ConnFromContext(ctx); c != nil {
			c.ClearClosed(p.SessionID)
		}
		if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
			var raw map[string]json.RawMessage
			_ = json.Unmarshal(r.Params, &raw)
			v, exists := raw["replayFrom"]
			replay := exists && len(v) > 0 && string(v) != "null"
			if replay {
				var spec struct {
					Type  string `json:"type"`
					Limit int    `json:"limit"`
				}
				if json.Unmarshal(v, &spec) != nil {
					return nil, &Error{Code: InvalidParams, Message: "invalid replayFrom"}
				}
				switch spec.Type {
				case "start":
					after := uint64(0)
					_, ch, closeFn, se := h.Manager.Subscribe(p.SessionID, after)
					if se != nil {
						return nil, se
					}
					// replayFrom:start means the client wants the complete durable
					// transcript.  The subscription was intentionally opened at
					// cursor zero above; passing snap.Seq here would discard every
					// buffered history event because replayInitial treats its after
					// argument as the event cursor.
					first := h.replayInitial(ctx, p.SessionID, 0, ch)
					go func() { defer closeFn(); h.forwardFrom(ctx, p.SessionID, snap.TurnID, ch, first, true, snap.Seq) }()
				case "recent":
					recent, ch, closeFn, se := h.Manager.SubscribeRecent(p.SessionID, spec.Limit)
					if se != nil {
						return nil, se
					}
					// Only the tail window is replayed; older turns are fetched on
					// demand by the web UI as the user scrolls up.
					first := h.replayInitial(ctx, p.SessionID, 0, ch)
					go func() { defer closeFn(); h.forwardFrom(ctx, p.SessionID, recent.TurnID, ch, first, true, recent.Seq) }()
				default:
					return nil, &Error{Code: InvalidParams, Message: "replayFrom must be {type:start} or {type:recent,limit}"}
				}
			} else {
				if c := ConnFromContext(ctx); c != nil {
					_ = c.Notify("session/update", map[string]any{"sessionId": p.SessionID, "update": map[string]any{"sessionUpdate": "state_update", "state": "idle"}})
				}
				h.sessionInfo(ctx, p.SessionID, snap)
			}
		}
		result := map[string]any{
			"sessionId":       snap.ID,
			"cwd":             snap.CWD,
			"model":           snap.Model,
			"reasoningEffort": snap.Reasoning,
			"configOptions":   h.configOptionsFor(ctx, snap),
		}
		if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
			result["availableCommands"] = advertisedCommands()
		}
		return result, nil
	case "session/prompt":
		return h.prompt(ctx, r)
	case "session/cancel":
		var p standardParams
		_ = json.Unmarshal(r.Params, &p)
		if p.SessionID == "" {
			return nil, &Error{Code: InvalidParams, Message: "sessionId required"}
		}
		if e := h.Manager.Cancel(p.SessionID); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "_rla/session/replay-before":
		var p struct {
			SessionID string `json:"sessionId"`
			Before    uint64 `json:"before"`
			Limit     int    `json:"limit"`
		}
		if e := json.Unmarshal(r.Params, &p); e != nil {
			return nil, &Error{Code: InvalidParams, Message: e.Error()}
		}
		if p.SessionID == "" {
			return nil, &Error{Code: InvalidParams, Message: "sessionId required"}
		}
		entries, e := historyPageBefore(h.Manager, p.SessionID, p.Before, p.Limit)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		version := uint32(2)
		if c := ConnFromContext(ctx); c != nil {
			version = c.ProtocolVersion()
		}
		updates := make([]map[string]any, 0, len(entries))
		var oldest, newest uint64
		for _, entry := range entries {
			ev := entry.Event()
			// Historical usage snapshots must not overwrite the live context
			// meter, and permissions are transcript records rather than prompts.
			if ev.Type == "usage" || ev.Type == "permission" {
				continue
			}
			_, update, ok := buildSessionUpdate(ev, version, true)
			if !ok {
				continue
			}
			updates = append(updates, update)
			if oldest == 0 || ev.Seq < oldest {
				oldest = ev.Seq
			}
			if ev.Seq > newest {
				newest = ev.Seq
			}
		}
		return map[string]any{"updates": updates, "oldest": oldest, "newest": newest, "count": len(updates)}, nil
	case "session/resolve_permission", "session/permission_response":
		var p struct {
			SessionID, PermissionID string
			Allow                   bool
		}
		if e := json.Unmarshal(r.Params, &p); e != nil {
			return nil, &Error{Code: InvalidParams, Message: e.Error()}
		}
		if e := h.Manager.ResolvePermission(p.SessionID, p.PermissionID, p.Allow); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	default:
		return nil, &Error{Code: MethodNotFound, Message: fmt.Sprintf("ACP method %q not implemented", r.Method)}
	}
}

func sessionError(err error, id string) error {
	if errors.Is(err, os.ErrNotExist) {
		return &Error{Code: -32002, Message: "session not found", Data: map[string]string{"sessionId": id}}
	}
	return err
}

func (h *StandardHandler) prompt(ctx context.Context, r Request) (any, error) {
	var raw struct {
		SessionID      string          `json:"sessionId"`
		Prompt         json.RawMessage `json:"prompt"`
		Mode           string          `json:"mode"`
		RequestID      string          `json:"requestId"`
		IdempotencyKey *string         `json:"idempotencyKey"`
	}
	if err := json.Unmarshal(r.Params, &raw); err != nil {
		return nil, &Error{Code: InvalidParams, Message: err.Error()}
	}
	text := promptText(raw.Prompt)
	if text == "" {
		return nil, &Error{Code: InvalidParams, Message: "prompt must contain text"}
	}
	closed := h.closed.isClosed(raw.SessionID)
	if c := ConnFromContext(ctx); c != nil {
		closed = c.IsClosed(raw.SessionID)
	}
	if closed {
		return nil, sessionError(os.ErrNotExist, raw.SessionID)
	}
	snap, ch, closeFn, err := h.Manager.Subscribe(raw.SessionID, 0)
	_ = snap
	if err != nil {
		return nil, sessionError(err, raw.SessionID)
	}
	requestID := ""
	if raw.IdempotencyKey != nil {
		if n := utf8.RuneCountInString(*raw.IdempotencyKey); n == 0 || n > 255 {
			return nil, &Error{Code: InvalidParams, Message: "idempotencyKey must contain 1-255 characters"}
		}
		requestID = *raw.IdempotencyKey
	}
	if requestID == "" {
		requestID = raw.RequestID
	}
	if requestID != "" {
		h.mu.Lock()
		if h.idem == nil {
			h.idem = map[string]string{}
		}
		if old, ok := h.idem[requestID]; ok && old != text {
			h.mu.Unlock()
			return nil, &Error{Code: InvalidParams, Message: "idempotency key reused with different prompt"}
		}
		h.idem[requestID] = text
		h.mu.Unlock()
	}
	turn, err := h.Manager.Submit(raw.SessionID, requestID, text, raw.Mode)
	if err != nil {
		return nil, sessionError(err, raw.SessionID)
	}
	if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
		go func() {
			time.Sleep(5 * time.Millisecond)
			_ = c.Notify("session/update", map[string]any{"sessionId": raw.SessionID, "update": map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": text}, "messageId": turn, "role": "user"}})
			defer closeFn()
			h.forward(ctx, raw.SessionID, turn, ch)
		}()
		return map[string]any{"messageId": turn}, nil
	}
	defer closeFn()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case ev, ok := <-ch:
			if !ok {
				return nil, errors.New("session event stream closed")
			}
			if ev.Type == "state_update" && (ev.Text == "running" || ev.Text == "requires_action") {
				continue
			}
			if ev.Type == "permission" {
				h.requestPermission(ctx, raw.SessionID, ev)
			} else if ev.TurnID == turn {
				h.notify(ctx, raw.SessionID, ev)
			}
			if (ev.TurnID == "" || ev.TurnID == turn) && ev.Type == "turn_end" {
				reason := "end_turn"
				if ev.Text == "cancelled" {
					reason = "cancelled"
				}
				if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
					return map[string]any{"stopReason": reason, "turnId": turn}, nil
				}
				return map[string]any{"stopReason": reason}, nil
			}
		}
	}
}

func (h *StandardHandler) forward(ctx context.Context, id, turn string, ch <-chan session.Event) {
	h.forwardFrom(ctx, id, turn, ch, nil, false, 0)
}
func (h *StandardHandler) replayInitial(ctx context.Context, id string, after uint64, ch <-chan session.Event) *session.Event {
	var first *session.Event
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			if ev.Type == "permission" {
				// Permission records in a replay are historical transcript data,
				// not a new authorization request. Re-opening one here would
				// block the replay until the browser answers a stale prompt.
				continue
			}
			if ev.Seq > after {
				e := ev
				first = &e
				goto done
			}
			h.notifyWith(ctx, id, ev, false, true)
		case <-ctx.Done():
			return nil
		default:
			goto done
		}
	}
done:
	if snap, e := h.Manager.Get(id); e == nil {
		h.sessionInfo(ctx, id, snap)
	}
	return first
}
func (h *StandardHandler) forwardFrom(ctx context.Context, id, turn string, ch <-chan session.Event, first *session.Event, replay bool, replayUntil uint64) {
	activeSent := false
	finishReplay := func() {
		h.replayComplete(ctx, id, "")
		if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
			state := "idle"
			// A non-empty turn means the session was already running when the
			// subscription snapshot was taken, so live forwarding continues
			// below until that turn ends; report running even if the turn
			// finished while the replay was being sent, because its remaining
			// events (including turn_end) are still queued on ch in order.
			if turn != "" {
				state = "running"
			} else if snap, e := h.Manager.Get(id); e == nil && snap.Active {
				state = "running"
			}
			_ = c.Notify("session/update", map[string]any{"sessionId": id, "update": map[string]any{
				"sessionUpdate": "state_update", "state": state,
			}})
		}
	}
	// endReplay reports whether forwarding should stop at the replay
	// boundary.  When the client attached to a turn that was already
	// running (turn != ""), the same subscription stays open and switches
	// to live forwarding until that turn's turn_end; returning here was
	// what froze a reattaching Web UI client on its snapshot, because no
	// session/prompt subscription exists on its connection to carry the
	// rest of a turn another frontend started.  The decision uses the
	// snapshot turn, not the session's current state, so a turn that ends
	// during replay still delivers its queued final events.  A client that
	// attached while idle keeps the old behavior and stops here, so its
	// own later session/prompt remains the only live forwarder and events
	// are not duplicated.
	endReplay := func() bool {
		finishReplay()
		if turn == "" {
			return true
		}
		replay = false
		return false
	}
	if replay && first == nil {
		if endReplay() {
			return
		}
	} else if first != nil {
		h.sendRunning(ctx, id, &activeSent)
		if replay {
			h.notifyWith(ctx, id, *first, false, true)
		} else {
			h.forwardEvent(ctx, id, turn, *first)
		}
		if replay && (replayUntil == 0 || first.Seq >= replayUntil) && endReplay() {
			return
		}
	}
	// Replay events were preloaded into ch atomically with the snapshot,
	// so once the channel drains, the replay boundary is reached even if
	// no queued event carries Seq == replayUntil (an unflushed delta can
	// advance eventSeq without a persisted replay entry).  Waiting for a
	// boundary event would delay replay_complete until the next live
	// event arrives.
	for {
		var ev session.Event
		var ok bool
		if replay {
			select {
			case ev, ok = <-ch:
			case <-ctx.Done():
				return
			default:
				if endReplay() {
					return
				}
				continue
			}
		} else {
			select {
			case ev, ok = <-ch:
			case <-ctx.Done():
				return
			}
		}
		{
			if !ok {
				return
			}
			if replay && ev.Seq > replayUntil {
				// First event past the snapshot: it is live, not replay.
				// Fall through and forward it instead of dropping it.
				if endReplay() {
					return
				}
			} else if replay && ev.Type == "permission" {
				if replayUntil > 0 && ev.Seq >= replayUntil {
					if endReplay() {
						return
					}
				}
				continue
			}
			// A new prompt subscribes to the append-only history before its
			// turn starts, so the channel can contain completed turns from the
			// past.  Ignore those events before applying turn lifecycle rules;
			// otherwise the first historical turn_end would terminate forwarding
			// and the new turn would never reach the client.
			if !replay && turn != "" && ev.TurnID != "" && ev.TurnID != turn {
				continue
			}
			if ev.Type != "turn_end" {
				h.sendRunning(ctx, id, &activeSent)
			}
			if replay {
				h.notifyWith(ctx, id, ev, false, true)
			} else {
				h.forwardEvent(ctx, id, turn, ev)
			}
			if replay && replayUntil > 0 && ev.Seq >= replayUntil && endReplay() {
				return
			}
			if !replay && ev.Type == "turn_end" {
				return
			}
		}
	}
}
func (h *StandardHandler) sendRunning(ctx context.Context, id string, sent *bool) {
	if *sent {
		return
	}
	if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
		_ = c.Notify("session/update", map[string]any{"sessionId": id, "update": map[string]any{"sessionUpdate": "state_update", "state": "running"}})
	}
	*sent = true
}
func (h *StandardHandler) forwardEvent(ctx context.Context, id, turn string, ev session.Event) {
	if c := ConnFromContext(ctx); c != nil && c.IsClosed(id) {
		return
	}
	if ev.TurnID != "" && turn != "" && ev.TurnID != turn {
		return
	}
	if ev.Type == "permission" {
		h.requestPermission(ctx, id, ev)
	} else {
		h.notify(ctx, id, ev)
	}
}
func (h *StandardHandler) replayComplete(ctx context.Context, id, turn string) {
	if c := ConnFromContext(ctx); c != nil {
		_ = c.Notify("session/update", map[string]any{"sessionId": id, "update": map[string]any{"sessionUpdate": "replay_complete", "turnId": turn}})
	}
}
func (h *StandardHandler) sessionInfo(ctx context.Context, id string, s session.Snapshot) {
	if c := ConnFromContext(ctx); c != nil {
		_ = c.Notify("session/update", map[string]any{"sessionId": id, "update": map[string]any{"sessionUpdate": "session_info_update", "sessionId": s.ID, "cwd": s.CWD, "model": s.Model, "reasoningEffort": s.Reasoning, "turnId": s.TurnID, "text": s.Text, "updatedAt": s.UpdatedAt}})
	}
}

func (h *StandardHandler) requestPermission(ctx context.Context, sessionID string, ev session.Event) {
	c := ConnFromContext(ctx)
	if c == nil {
		_ = h.Manager.ResolvePermission(sessionID, ev.Text, false)
		return
	}
	var p struct{ ID, Tool, Description string }
	_ = json.Unmarshal(ev.Data, &p)
	if p.ID == "" {
		p.ID = ev.Text
	}
	if p.Description == "" {
		p.Description = ev.Text
	}
	r := map[string]any{"sessionId": sessionID, "toolCall": map[string]any{"toolCallId": p.ID, "title": p.Description, "kind": "other", "rawInput": map[string]any{"tool": p.Tool}}, "options": []map[string]any{{"optionId": "allow", "name": "Allow", "kind": "allow_once"}, {"optionId": "deny", "name": "Deny", "kind": "reject_once"}}}
	// No timeout: an approval waits for the client as long as the session
	// itself is willing to wait. Only a disconnect (context cancellation)
	// resolves the request.
	result, err := c.Call(ctx, "session/request_permission", r)
	allow := false
	if err == nil {
		var out struct {
			Outcome struct {
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		if b, e := json.Marshal(result); e == nil && json.Unmarshal(b, &out) == nil {
			allow = out.Outcome.OptionID == "allow" || out.Outcome.OptionID == "allow_once"
		}
	}
	_ = h.Manager.ResolvePermission(sessionID, p.ID, allow)
}
func (h *StandardHandler) notify(ctx context.Context, id string, ev session.Event) {
	h.notifyWith(ctx, id, ev, false, false)
}
func (h *StandardHandler) notifyWith(ctx context.Context, id string, ev session.Event, allowClosed, replay bool) {
	c := ConnFromContext(ctx)
	if c == nil {
		return
	}
	if c.IsClosed(id) && !allowClosed {
		return
	}
	send := c.Notify
	if allowClosed {
		send = c.notifyClosed
	}
	method, update, ok := buildSessionUpdate(ev, c.ProtocolVersion(), replay)
	if !ok {
		return
	}
	_ = send(method, map[string]any{"sessionId": id, "update": update})
}

// buildSessionUpdate translates one session event to the ACP update payload.
// It is shared by live forwarding and bounded history replay.
func buildSessionUpdate(ev session.Event, protocolVersion uint32, replay bool) (string, map[string]any, bool) {
	method := "session/update"
	if ev.Type == "permission" {
		method = "session/request_permission"
	}
	updateType := ev.Type
	// During live forwarding, delta/text already streamed the assistant reply;
	// the flushed assistant message entry is only for durable history replay.
	if ev.Type == "reasoning_start" || ev.Type == "reasoning_usage" || ev.Type == "reasoning_end" && !replay || ev.Type == "reasoning_delta" && replay || ev.Type == "message" && ev.Role != "user" && !replay {
		return "", nil, false
	}
	if protocolVersion >= 2 {
		switch ev.Type {
		case "reasoning_delta", "reasoning_end":
			updateType = "agent_thought_chunk"
		case "delta", "text":
			updateType = "agent_message_chunk"
		case "tool_start", "tool_input", "tool_end":
			updateType = "tool_call_update"
		case "message":
			if ev.Role == "user" {
				updateType = "user_message_chunk"
			} else {
				updateType = "agent_message_chunk"
			}
		case "summary":
			updateType = "agent_message_chunk"
		case "turn_end":
			// v2 represents completion with the idle state snapshot; the
			// legacy agent_turn_complete discriminator is not in the v2
			// SessionUpdate enum.
			if replay {
				return "", nil, false
			}
			updateType = "state_update"
		case "usage":
			updateType = "usage_update"
		}
	}
	if protocolVersion < 2 {
		if ev.Type == "reasoning_delta" || ev.Type == "reasoning_end" {
			updateType = "agent_thought_chunk"
		} else if ev.Type == "delta" || ev.Type == "text" {
			updateType = "agent_message_chunk"
		} else if ev.Type == "turn_end" {
			updateType = "agent_turn_complete"
		} else {
			return "", nil, false
		}
	}
	update := map[string]any{"sessionUpdate": updateType}
	if protocolVersion >= 2 && ev.Seq > 0 {
		// Clients use the durable event cursor to page older history.
		update["seq"] = ev.Seq
	}
	if updateType == "agent_turn_complete" && protocolVersion < 2 {
		return "", nil, false
	}
	if updateType == "agent_message_chunk" || updateType == "agent_thought_chunk" || updateType == "user_message_chunk" {
		update["content"] = map[string]any{"type": "text", "text": ev.Text}
		messageID := ev.TurnID
		if messageID == "" {
			messageID = fmt.Sprintf("history-%d", ev.Seq)
		}
		update["messageId"] = messageID
		if updateType == "user_message_chunk" {
			// A turn contains two transcript messages. Keep the user entry
			// separate from the assistant entry; sharing the turn ID makes the
			// Web UI merge the assistant reply into the user bubble on replay.
			update["messageId"] = messageID + ":user"
			update["role"] = "user"
		} else {
			update["role"] = "assistant"
		}
	} else if updateType == "agent_turn_complete" {
		stop := "end_turn"
		switch ev.Text {
		case "cancelled":
			stop = "cancelled"
		case "error":
			stop = "error"
		}
		update["stopReason"] = stop
	} else if updateType == "usage_update" {
		var usage struct {
			ContextUsed int64 `json:"context_used"`
			ContextMax  int64 `json:"context_max"`
		}
		_ = json.Unmarshal(ev.Data, &usage)
		update["used"] = usage.ContextUsed
		update["size"] = usage.ContextMax
	} else if updateType == "tool_call_update" {
		for key, value := range toolCallUpdate(ev) {
			update[key] = value
		}
	} else if updateType == "state_update" {
		state := "idle"
		if ev.Type != "turn_end" || ev.Text == "running" {
			state = ev.Text
		}
		update["state"] = state
		if ev.Type == "turn_end" {
			stop := "end_turn"
			if ev.Text == "cancelled" {
				stop = "cancelled"
			} else if ev.Text == "error" {
				stop = "error"
			}
			update["stopReason"] = stop
		}
	} else {
		update["text"] = ev.Text
		if len(ev.Data) > 0 {
			var data any
			if json.Unmarshal(ev.Data, &data) == nil {
				update["data"] = data
			}
		}
	}
	return method, update, true
}

// historyPageBefore returns up to limit entries before the cursor, extending
// the page backward so it starts at a turn boundary when possible. A page
// boundary inside a turn would split assistant segments and tool call/result
// groups across two independently rendered windows.
func historyPageBefore(m *session.Manager, id string, before uint64, limit int) ([]session.Entry, error) {
	entries, err := m.HistoryBefore(id, before, limit)
	if err != nil || len(entries) == 0 {
		return entries, err
	}
	turn := entries[0].Event().TurnID
	if turn == "" {
		return entries, nil
	}
	pageSize := limit
	if pageSize <= 0 || pageSize > 500 {
		pageSize = 200
	}
	for {
		first := entries[0].Event()
		prev, err := m.HistoryBefore(id, first.Seq, pageSize)
		if err != nil || len(prev) == 0 {
			return entries, err
		}
		start := len(prev)
		for start > 0 && prev[start-1].Event().TurnID == turn {
			start--
		}
		if start == len(prev) {
			// The immediately preceding entry belongs to another turn, so the
			// page already starts at a boundary.
			return entries, nil
		}
		entries = append(append([]session.Entry(nil), prev[start:]...), entries...)
		if start > 0 {
			return entries, nil
		}
	}
}

func toolCallUpdate(ev session.Event) map[string]any {
	update := map[string]any{}
	if ev.Type == "tool_start" || ev.Type == "tool_input" {
		var call struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Input string `json:"input"`
		}
		if json.Unmarshal(ev.Data, &call) != nil {
			return update
		}
		if call.ID != "" {
			update["toolCallId"] = call.ID
		}
		if call.Name != "" {
			update["title"] = call.Name
			update["kind"] = toolCallKind(call.Name)
		}
		update["status"] = "in_progress"
		if call.Input != "" {
			var input any
			if json.Unmarshal([]byte(call.Input), &input) == nil {
				update["rawInput"] = input
			} else {
				update["rawInput"] = call.Input
			}
		}
		return update
	}

	var result struct {
		Data struct {
			ToolCallID string `json:"tool_call_id"`
			ToolName   string `json:"tool_name"`
			Result     struct {
				Type string `json:"type"`
				Data struct {
					Text  string `json:"text"`
					Error string `json:"error"`
				} `json:"data"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal(ev.Data, &result) != nil || result.Data.ToolCallID == "" {
		return update
	}
	update["toolCallId"] = result.Data.ToolCallID
	if result.Data.ToolName != "" {
		update["title"] = result.Data.ToolName
		update["kind"] = toolCallKind(result.Data.ToolName)
	}
	status := "completed"
	text := result.Data.Result.Data.Text
	if result.Data.Result.Type == "error" {
		status = "failed"
		if result.Data.Result.Data.Error != "" {
			text = result.Data.Result.Data.Error
		}
	}
	update["status"] = status
	if text != "" {
		update["content"] = []map[string]any{{
			"type":    "content",
			"content": map[string]any{"type": "text", "text": text},
		}}
	}
	return update
}

func toolCallKind(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "read":
		return "read"
	case "edit", "write", "patch":
		return "edit"
	case "grep", "glob", "find", "search", "web_search", "web_search_exa":
		return "search"
	case "command", "bash", "shell", "execute", "run":
		return "execute"
	default:
		return "other"
	}
}

func promptText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, x := range blocks {
			if x.Type != "text" && x.Type != "resource_link" && x.Type != "" {
				return ""
			}
			b.WriteString(x.Text)
		}
		return b.String()
	}
	return ""
}

var _ Handler = (*StandardHandler)(nil)
