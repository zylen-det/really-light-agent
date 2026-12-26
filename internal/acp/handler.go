package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"really-light-agent/internal/session"
	"really-light-agent/internal/version"
	"strings"
)

const RLAProtocolVersion = 1

type Snapshot = session.Snapshot
type Entry = session.Entry

// RuntimeHandler is the daemon's top-level JSON-RPC router.
// Own frontends (TUI, CLI, WebUI) negotiate rla/initialize and use the unified
// rla/* protocol. External ACP editors negotiate initialize and are routed
// exclusively to the bounded EditorAdapter.
type RuntimeHandler struct {
	Manager      *session.Manager
	Extension    Handler
	Editor       *EditorAdapter
	DefaultModel func(context.Context) string
}

func NewHandler(m *session.Manager, ext Handler) Handler {
	return &RuntimeHandler{Manager: m, Extension: ext, Editor: NewEditorAdapter(m)}
}

// Close releases resources owned by the embedded editor adapter (MCP child
// processes) so callers that type-assert io.Closer — such as acp.ServeStdio —
// can clean up when serving a RuntimeHandler directly.
func (h *RuntimeHandler) Close() error {
	if h.Editor != nil {
		return h.Editor.Close()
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
	c := ConnFromContext(ctx)

	switch r.Method {
	case "initialize":
		if c != nil && c.Mode() == connModeRLA {
			return nil, &Error{Code: InvalidRequest, Message: "connection already initialized as rla"}
		}
		if h.Editor == nil {
			return nil, &Error{Code: MethodNotFound, Message: "ACP editor adapter unavailable"}
		}
		if c != nil {
			c.SetModeACP()
		}
		return h.Editor.Handle(ctx, r)
	case "rla/initialize":
		if c != nil && c.Mode() == connModeACP {
			return nil, &Error{Code: InvalidRequest, Message: "connection already initialized as ACP editor"}
		}
		var raw map[string]any
		if len(r.Params) > 0 {
			if e := json.Unmarshal(r.Params, &raw); e != nil {
				return nil, &Error{Code: InvalidParams, Message: e.Error()}
			}
		}
		pv, ok := raw["protocolVersion"]
		if !ok {
			return nil, &Error{Code: -32022, Message: "unsupported rla protocol version", Data: map[string]any{"requested": nil, "supported": []int{RLAProtocolVersion}}}
		}
		n, ok := pv.(float64)
		if !ok || n != float64(int(n)) || int(n) != RLAProtocolVersion {
			return nil, &Error{Code: -32022, Message: "unsupported rla protocol version", Data: map[string]any{"requested": pv, "supported": []int{RLAProtocolVersion}}}
		}
		if c != nil {
			c.SetModeRLA(RLAProtocolVersion)
		}
		res := map[string]any{
			"protocolVersion": RLAProtocolVersion,
			"info":            map[string]any{"name": "really-light-agent", "version": version.Get()},
			"capabilities": map[string]any{
				"prompts":   true,
				"streaming": true,
				"history":   true,
				"providers": true,
				"ecosystem": true,
			},
		}
		if cwd, err := os.Getwd(); err == nil && cwd != "" {
			res["defaultCwd"] = cwd
		}
		return res, nil
	}

	if c != nil {
		switch c.Mode() {
		case connModeACP:
			if h.Editor == nil {
				return nil, &Error{Code: MethodNotFound, Message: "ACP editor adapter unavailable"}
			}
			return h.Editor.Handle(ctx, r)
		case connModeNone:
			return nil, &Error{Code: InvalidRequest, Message: "rla/initialize or initialize must be called first"}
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
		Command        string          `json:"command"`
		BackgroundID   string          `json:"backgroundId"`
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
	case "rla/session/new":
		if strings.TrimSpace(p.CWD) != "" {
			if !filepath.IsAbs(p.CWD) {
				return nil, &Error{Code: InvalidParams, Message: "cwd must be absolute"}
			}
			info, statErr := os.Stat(p.CWD)
			if statErr != nil || !info.IsDir() {
				return nil, &Error{Code: InvalidParams, Message: fmt.Sprintf("invalid working directory: %s", p.CWD)}
			}
		}
		if p.Model == "" {
			p.Model = os.Getenv("RLA_MODEL")
			if p.Model == "" && h.DefaultModel != nil {
				p.Model = h.DefaultModel(ctx)
			}
		}
		return h.Manager.Create(p.CWD, p.Model, p.Reasoning)
	case "rla/session/get":
		s, e := h.Manager.Get(p.SessionID)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return s, nil
	case "rla/session/list":
		return listSessions(h.Manager, r.Params)
	case "rla/session/delete":
		if p.SessionID == "" {
			return nil, &Error{Code: InvalidParams, Message: "sessionId is required"}
		}
		if e := h.Manager.Delete(p.SessionID); e != nil {
			if errors.Is(e, os.ErrNotExist) {
				return map[string]any{}, nil
			}
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "rla/session/prompt":
		var id string
		var e error
		if len(p.Images) > 0 {
			id, e = h.Manager.SubmitImages(p.SessionID, p.RequestID, p.Prompt, p.Mode, p.Images)
		} else {
			id, e = h.Manager.Submit(p.SessionID, p.RequestID, p.Prompt, p.Mode)
		}
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]string{"turnId": id}, nil
	case "rla/session/cancel":
		if e := h.Manager.Cancel(p.SessionID); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "rla/session/history":
		entries, err := h.Manager.History(p.SessionID, p.Offset, p.Limit)
		if err != nil {
			return nil, sessionError(err, p.SessionID)
		}
		return withoutImageData(entries), nil
	case "rla/session/history-before":
		entries, err := h.Manager.HistoryBefore(p.SessionID, p.Before, p.Limit)
		if err != nil {
			return nil, sessionError(err, p.SessionID)
		}
		return withoutImageData(entries), nil
	case "rla/session/history-after":
		entries, err := h.Manager.HistoryAfter(p.SessionID, p.After, p.Limit)
		if err != nil {
			return nil, sessionError(err, p.SessionID)
		}
		return withoutImageData(entries), nil
	case "rla/session/history-search":
		seq, wrapped, e := h.Manager.SearchHistory(p.SessionID, p.Query, p.After, p.Backward)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{"seq": seq, "wrapped": wrapped}, nil
	case "rla/session/subscribe":
		if p.Width > 0 && p.Height > 0 {
			snap, events, ch, closeFn, e := h.Manager.SubscribeWindow(p.SessionID, p.Width, p.Height)
			if e != nil {
				return nil, sessionError(e, p.SessionID)
			}
			return &EventSource{Snapshot: snap, Initial: events, Window: true, Events: ch, Close: closeFn, SubscriptionID: p.SubscriptionID}, nil
		}
		if p.Limit > 0 && p.After == 0 {
			snap, ch, closeFn, e := h.Manager.SubscribeRecent(p.SessionID, p.Limit)
			if e != nil {
				return nil, sessionError(e, p.SessionID)
			}
			return &EventSource{Snapshot: snap, Events: ch, Close: closeFn, SubscriptionID: p.SubscriptionID}, nil
		}
		snap, ch, closeFn, e := h.Manager.Subscribe(p.SessionID, p.After)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return &EventSource{Snapshot: snap, Events: ch, Close: closeFn, SubscriptionID: p.SubscriptionID}, nil
	case "rla/session/switch":
		if e := h.Manager.Switch(p.SessionID, p.Leaf); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "rla/session/clear-queue":
		if e := h.Manager.ClearQueue(p.SessionID); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "rla/session/fork":
		s, e := h.Manager.Fork(p.SessionID, p.Leaf)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return s, nil
	case "rla/session/configure":
		if e := h.Manager.Configure(p.SessionID, p.Model, p.Reasoning); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "rla/permission/resolve":
		if e := h.Manager.ResolvePermission(p.SessionID, p.PermissionID, p.Allow); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "rla/session/background/start":
		bg, e := h.Manager.StartBackground(p.SessionID, p.Command)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return bg, nil
	case "rla/session/background/list":
		xs, e := h.Manager.Backgrounds(p.SessionID)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{"backgrounds": xs}, nil
	case "rla/session/background/kill":
		if e := h.Manager.KillBackground(p.SessionID, p.BackgroundID); e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{}, nil
	case "rla/session/background/log":
		text, e := h.Manager.BackgroundLog(p.SessionID, p.BackgroundID, p.Limit)
		if e != nil {
			return nil, sessionError(e, p.SessionID)
		}
		return map[string]any{"text": text}, nil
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
