package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"really-light-agent/internal/session"
)

type Snapshot = session.Snapshot
type Entry = session.Entry
type RuntimeHandler struct {
	Manager   *session.Manager
	Extension Handler
	Standard  *StandardHandler
}

func NewHandler(m *session.Manager, ext Handler) Handler {
	return &RuntimeHandler{Manager: m, Extension: ext, Standard: NewStandardHandler(m)}
}

// Close releases resources owned by the embedded standard handler (MCP child
// processes) so callers that type-assert io.Closer — such as acp.ServeStdio —
// can clean up when serving a RuntimeHandler directly.
func (h *RuntimeHandler) Close() error {
	if h.Standard != nil {
		return h.Standard.Close()
	}
	return nil
}

type EventSource struct {
	Snapshot       Snapshot
	Initial        []session.Event
	Window         bool
	SubscriptionID string
	Events         <-chan session.Event
	Close          func()
}

func (h *RuntimeHandler) Handle(ctx context.Context, r Request) (any, error) {
	if h.Standard != nil {
		if r.Method == "initialize" {
			var p struct {
				ProtocolVersion any `json:"protocolVersion"`
			}
			_ = json.Unmarshal(r.Params, &p)
			if n, ok := p.ProtocolVersion.(float64); ok && n >= 2 {
				return h.Standard.Handle(ctx, r)
			}
		}
		if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
			switch r.Method {
			case "session/new", "session/load", "session/resume", "session/list", "session/delete", "session/fork", "session/options", "session/set_config_option", "session/prompt", "_rla/session/prompt-images", "_rla/session/replay-before", "session/cancel", "session/resolve_permission", "session/permission_response":
				return h.Standard.Handle(ctx, r)
			}
		}
	}
	var p struct {
		SessionID      string          `json:"sessionId"`
		CWD            string          `json:"cwd"`
		Model          string          `json:"model"`
		Reasoning      string          `json:"reasoning"`
		Prompt         string          `json:"prompt"`
		Images         []session.Image `json:"images"`
		RequestID      string          `json:"requestId"`
		Mode           string          `json:"mode"`
		Leaf           string          `json:"leaf"`
		Offset         int             `json:"offset"`
		Limit          int             `json:"limit"`
		After          uint64          `json:"after"`
		Before         uint64          `json:"before"`
		PermissionID   string          `json:"permissionId"`
		Allow          bool            `json:"allow"`
		Width          int             `json:"width"`
		Height         int             `json:"height"`
		SubscriptionID string          `json:"subscriptionId"`
		Query          string          `json:"query"`
		Backward       bool            `json:"backward"`
	}
	if len(r.Params) > 0 {
		if e := json.Unmarshal(r.Params, &p); e != nil {
			return nil, &Error{Code: InvalidParams, Message: e.Error()}
		}
	}
	if h.Manager == nil {
		return nil, &Error{Code: InternalError, Message: "session manager unavailable"}
	}
	switch r.Method {
	case "initialize":
		return map[string]any{"protocolVersion": 2, "capabilities": map[string]any{"prompts": true, "streaming": true}}, nil
	case "session/new", "session/create":
		if p.Model == "" && h.Standard != nil {
			p.Model = os.Getenv("RLA_MODEL")
			if p.Model == "" && h.Standard.DefaultModel != nil {
				p.Model = h.Standard.DefaultModel(ctx)
			}
		}
		return h.Manager.Create(p.CWD, p.Model, p.Reasoning)
	case "session/get":
		return h.Manager.Get(p.SessionID)
	case "session/load", "session/resume":
		return h.Manager.Get(p.SessionID)
	case "session/list":
		return h.Standard.sessionList(ctx, r.Params)
	case "session/prompt", "prompt":
		id, e := h.Manager.Submit(p.SessionID, p.RequestID, p.Prompt, p.Mode)
		return map[string]string{"turnId": id}, e
	case "_rla/session/prompt-images":
		id, e := h.Manager.SubmitImages(p.SessionID, p.RequestID, p.Prompt, p.Mode, p.Images)
		return map[string]string{"turnId": id}, e
	case "session/cancel", "cancel":
		return nil, h.Manager.Cancel(p.SessionID)
	case "session/history", "history":
		entries, err := h.Manager.History(p.SessionID, p.Offset, p.Limit)
		return withoutImageData(entries), err
	case "_rla/session/history-before":
		entries, err := h.Manager.HistoryBefore(p.SessionID, p.Before, p.Limit)
		return withoutImageData(entries), err
	case "_rla/session/history-after":
		entries, err := h.Manager.HistoryAfter(p.SessionID, p.After, p.Limit)
		return withoutImageData(entries), err
	case "_rla/session/history-search":
		seq, wrapped, e := h.Manager.SearchHistory(p.SessionID, p.Query, p.After, p.Backward)
		if e != nil {
			return nil, e
		}
		return map[string]any{"seq": seq, "wrapped": wrapped}, nil
	case "session/subscribe":
		snap, ch, closeFn, e := h.Manager.Subscribe(p.SessionID, p.After)
		if e != nil {
			return nil, e
		}
		return &EventSource{Snapshot: snap, Events: ch, Close: closeFn, SubscriptionID: p.SubscriptionID}, nil
	case "_rla/session/subscribe-recent":
		snap, ch, closeFn, e := h.Manager.SubscribeRecent(p.SessionID, p.Limit)
		if e != nil {
			return nil, e
		}
		return &EventSource{Snapshot: snap, Events: ch, Close: closeFn, SubscriptionID: p.SubscriptionID}, nil
	case "_rla/session/subscribe-window":
		snap, events, ch, closeFn, e := h.Manager.SubscribeWindow(p.SessionID, p.Width, p.Height)
		if e != nil {
			return nil, e
		}
		return &EventSource{Snapshot: snap, Initial: events, Window: true, Events: ch, Close: closeFn, SubscriptionID: p.SubscriptionID}, nil
	case "session/switch", "switch":
		return nil, h.Manager.Switch(p.SessionID, p.Leaf)
	case "session/fork", "fork":
		return h.Manager.Fork(p.SessionID, p.Leaf)
	case "session/configure", "configure":
		return nil, h.Manager.Configure(p.SessionID, p.Model, p.Reasoning)
	case "permission/resolve":
		return nil, h.Manager.ResolvePermission(p.SessionID, p.PermissionID, p.Allow)
	default:
		if h.Extension != nil {
			return h.Extension.Handle(ctx, r)
		}
		return nil, &Error{Code: MethodNotFound, Message: fmt.Sprintf("method %q not found", r.Method)}
	}
}

func withoutImageData(entries []session.Entry) []session.Entry {
	for i := range entries {
		if entries[i].Role != "user" || len(entries[i].Data) == 0 {
			continue
		}
		var data map[string]json.RawMessage
		if json.Unmarshal(entries[i].Data, &data) == nil && data["images"] != nil {
			delete(data, "images")
			if len(data) == 0 {
				entries[i].Data = nil
			} else {
				entries[i].Data, _ = json.Marshal(data)
			}
		}
	}
	return entries
}
