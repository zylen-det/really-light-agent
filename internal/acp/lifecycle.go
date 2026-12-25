package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"really-light-agent/internal/session"
	"strconv"
	"time"
)

type sessionListParams struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	CWD    string `json:"cwd,omitempty"`
}
type sessionListItem struct {
	SessionID string    `json:"sessionId"`
	CWD       string    `json:"cwd"`
	Model     string    `json:"model,omitempty"`
	Reasoning string    `json:"reasoningEffort,omitempty"`
	Title     string    `json:"title,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}
type sessionListResult struct {
	Sessions   []sessionListItem `json:"sessions"`
	NextCursor string            `json:"nextCursor,omitempty"`
}

func (h *EditorAdapter) sessionList(_ context.Context, raw json.RawMessage) (any, error) {
	return listSessions(h.Manager, raw)
}

func listSessions(m *session.Manager, raw json.RawMessage) (any, error) {
	var p sessionListParams
	if len(raw) > 0 {
		if e := json.Unmarshal(raw, &p); e != nil {
			return nil, &Error{Code: InvalidParams, Message: e.Error()}
		}
	}
	offset := 0
	if p.Cursor != "" {
		n, e := strconv.Atoi(p.Cursor)
		if e != nil || n < 0 {
			return nil, &Error{Code: InvalidParams, Message: "cursor must be a non-negative offset"}
		}
		offset = n
	}
	if p.Limit < 0 || p.Limit > 1000 {
		return nil, &Error{Code: InvalidParams, Message: "limit out of range"}
	}
	all, e := m.List(0, 0)
	if e != nil {
		return nil, e
	}
	if p.CWD != "" {
		if !filepath.IsAbs(p.CWD) {
			return nil, &Error{Code: InvalidParams, Message: "cwd must be absolute"}
		}
		want, _ := filepath.Abs(p.CWD)
		filtered := all[:0]
		for _, x := range all {
			got, _ := filepath.Abs(x.CWD)
			if got == want {
				filtered = append(filtered, x)
			}
		}
		all = filtered
	}
	if offset > len(all) {
		offset = len(all)
	}
	end := len(all)
	if p.Limit > 0 && offset+p.Limit < end {
		end = offset + p.Limit
	}
	xs := all[offset:end]
	if e != nil {
		return nil, e
	}
	next := ""
	if p.Limit > 0 && len(xs) == p.Limit {
		next = strconv.Itoa(offset + len(xs))
	}
	out := make([]sessionListItem, 0, len(xs))
	for _, s := range xs {
		out = append(out, sessionListItem{SessionID: s.ID, CWD: s.CWD, Model: s.Model, Reasoning: s.Reasoning, Title: s.Title, UpdatedAt: s.UpdatedAt})
	}
	return sessionListResult{Sessions: out, NextCursor: next}, nil
}
func (h *EditorAdapter) sessionDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	if e := json.Unmarshal(raw, &p); e != nil || p.SessionID == "" {
		return nil, &Error{Code: InvalidParams, Message: "sessionId is required"}
	}
	if _, e := h.Manager.Get(p.SessionID); e != nil {
		if errors.Is(e, os.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, sessionError(e, p.SessionID)
	}
	_, ch, done, e := h.Manager.Subscribe(p.SessionID, 0)
	if e != nil {
		return nil, e
	}
	if e := h.Manager.Delete(p.SessionID); e != nil {
		done()
		if errors.Is(e, os.ErrNotExist) {
			// ACP delete is deliberately idempotent: deleting an unknown or
			// already deleted session succeeds with an empty result.
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("delete session: %w", e)
	}
	var final *session.Event
	for ev := range ch {
		if ev.Type == "turn_end" {
			x := ev
			final = &x
		}
	}
	done()
	h.stopMCP(p.SessionID)
	if final != nil {
		if c := ConnFromContext(ctx); c != nil {
			c.MarkClosed(p.SessionID)
			h.notifyWith(ctx, p.SessionID, *final, true, false)
		} else {
			h.notify(ctx, p.SessionID, *final)
		}
	} else if c := ConnFromContext(ctx); c != nil {
		c.MarkClosed(p.SessionID)
	} else {
		h.closed.mark(p.SessionID)
	}
	return map[string]any{}, nil
}
