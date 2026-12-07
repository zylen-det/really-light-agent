package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
	"sort"
	"strings"
	"time"
)

type providerExtension struct {
	catalog       *engine.Catalog
	creds         *engine.CredentialStore
	AllowMutation bool
	root          string
	manager       *session.Manager
	toolset       *tools.Set
}

func (p *providerExtension) Handle(ctx context.Context, r acp.Request) (any, error) {
	switch r.Method {
	case "_rla/provider/refresh":
		if !p.AllowMutation {
			return nil, &acp.Error{Code: acp.ServerError, Message: "provider refresh requires authenticated daemon"}
		}
		if len(r.Params) > 0 && string(r.Params) != "null" && string(r.Params) != "{}" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "refresh takes no parameters"}
		}
		added, e := p.catalog.Refresh(ctx)
		if e != nil {
			return nil, e
		}
		return map[string]any{"refreshed": true, "added": added, "providers": len(p.catalog.List())}, nil
	case "_rla/provider/list":
		out := p.catalog.List()
		for i := range out {
			out[i].Models = nil
		}
		return out, nil
	case "_rla/provider/models":
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		return map[string]any{"models": p.availableModelIDs(ctx)}, nil
	case "_rla/provider/model-context":
		var params struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(r.Params, &params) != nil || strings.TrimSpace(params.Model) == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "model is required"}
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		return map[string]int64{"contextMax": engine.ModelContextWindow(ctx, p.catalog, p.creds, params.Model)}, nil
	case "_rla/session/set-permission-mode":
		if p.manager == nil {
			return nil, &acp.Error{Code: acp.InternalError, Message: "session manager unavailable"}
		}
		var x struct {
			SessionID string `json:"sessionId"`
			Mode      string `json:"mode"`
		}
		if err := json.Unmarshal(r.Params, &x); err != nil || x.SessionID == "" || (x.Mode != "ask" && x.Mode != "yolo") {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "sessionId and mode (ask or yolo) required"}
		}
		if err := p.manager.SetPermissionMode(x.SessionID, x.Mode); err != nil {
			return nil, providerSessionError(err, x.SessionID)
		}
		return map[string]string{"mode": x.Mode}, nil
	case "_rla/session/reasoning-options", "_rla/session/set-reasoning":
		if p.manager == nil {
			return nil, &acp.Error{Code: acp.InternalError, Message: "session manager unavailable"}
		}
		var x struct {
			SessionID string `json:"sessionId"`
			Value     string `json:"value"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil || x.SessionID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "sessionId is required"}
		}
		snapshot, err := p.manager.Get(x.SessionID)
		if err != nil {
			return nil, providerSessionError(err, x.SessionID)
		}
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		options, err := engine.ReasoningOptions(ctx, p.catalog, snapshot.Model)
		if err != nil {
			return nil, err
		}
		if r.Method == "_rla/session/set-reasoning" {
			valid := x.Value == ""
			for _, option := range options {
				if option == x.Value {
					valid = true
					break
				}
			}
			if !valid {
				return nil, &acp.Error{Code: acp.InvalidParams, Message: "reasoning effort is not supported by the current model"}
			}
			if err = p.manager.SetReasoning(x.SessionID, snapshot.Model, x.Value); err != nil {
				return nil, err
			}
		}
		return map[string]any{"model": snapshot.Model, "current": snapshot.Reasoning, "options": options}, nil
	case "_rla/provider/connect":
		if !p.AllowMutation {
			return nil, &acp.Error{Code: acp.ServerError, Message: "provider connection requires authenticated daemon"}
		}
		var x struct {
			ID, Name, Protocol, BaseURL string
			APIKey                      string `json:"apiKey"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		if strings.TrimSpace(x.ID) == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "id required"}
		}
		models, e := listProviderModels(ctx, x.Protocol, x.BaseURL, x.APIKey)
		if e != nil {
			return nil, e
		}
		modelInfo := make([]engine.ModelInfo, 0, len(models))
		existing, _ := p.catalog.Get(x.ID)
		for _, id := range models {
			info := engine.ModelInfo{ID: id}
			for _, known := range existing.Models {
				if known.ID == id {
					info = known
					break
				}
			}
			modelInfo = append(modelInfo, info)
		}
		if x.APIKey != "" && p.creds != nil {
			if e = p.creds.Set(x.ID, x.APIKey); e != nil {
				return nil, e
			}
		}
		if e = p.catalog.Add(engine.ProviderConfig{ID: x.ID, Name: x.Name, Protocol: x.Protocol, BaseURL: x.BaseURL, Models: modelInfo}); e != nil {
			return nil, e
		}
		return map[string]any{"id": x.ID, "models": models}, nil
	case "_rla/provider/add":
		if !p.AllowMutation {
			return nil, &acp.Error{Code: acp.ServerError, Message: "provider mutation requires authenticated daemon"}
		}
		var x struct {
			ID, Name, Protocol, BaseURL string
			Models                      []engine.ModelInfo
			APIKey                      string `json:"apiKey"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		if x.ID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "id required"}
		}
		if e := p.catalog.Add(engine.ProviderConfig{ID: x.ID, Name: x.Name, Protocol: x.Protocol, BaseURL: x.BaseURL, Models: x.Models}); e != nil {
			return nil, e
		}
		if x.APIKey != "" {
			if e := p.creds.Set(x.ID, x.APIKey); e != nil {
				return nil, e
			}
		}
		return map[string]any{"id": x.ID, "configured": true}, nil
	case "_rla/provider/remove":
		if !p.AllowMutation {
			return nil, &acp.Error{Code: acp.ServerError, Message: "provider mutation requires authenticated daemon"}
		}
		var x struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(r.Params, &x)
		if x.ID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "id required"}
		}
		if e := p.catalog.Remove(x.ID); e != nil {
			return nil, e
		}
		if p.creds != nil {
			if e := p.creds.Delete(x.ID); e != nil {
				return nil, e
			}
		}
		return map[string]any{"removed": x.ID}, nil
	case "_rla/session/compact":
		if p.manager == nil {
			return nil, &acp.Error{Code: acp.InternalError, Message: "session manager unavailable"}
		}
		var x struct {
			SessionID string `json:"sessionId"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil || x.SessionID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "sessionId is required"}
		}
		s, e := p.manager.Compact(x.SessionID)
		if e != nil {
			return nil, providerSessionError(e, x.SessionID)
		}
		return map[string]any{"sessionId": s.ID, "queued": true, "message": "context compaction scheduled for the next turn"}, nil
	case "_rla/ecosystem/manage":
		if !p.AllowMutation {
			return nil, &acp.Error{Code: acp.ServerError, Message: "ecosystem management requires authenticated daemon"}
		}
		if p.toolset == nil || p.manager == nil {
			return nil, &acp.Error{Code: acp.InternalError, Message: "ecosystem unavailable"}
		}
		var x struct {
			SessionID string `json:"sessionId"`
			Action    string `json:"action"`
			Kind      string `json:"kind"`
			Name      string `json:"name"`
			Source    string `json:"source"`
			Transport string `json:"transport"`
			Enabled   bool   `json:"enabled"`
			Confirmed bool   `json:"confirmed"`
		}
		if err := json.Unmarshal(r.Params, &x); err != nil || x.SessionID == "" || (x.Kind != "skill" && x.Kind != "mcp") {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "sessionId and valid kind required"}
		}
		if _, err := p.manager.Get(x.SessionID); err != nil {
			return nil, providerSessionError(err, x.SessionID)
		}
		if x.Action == "list" {
			items, err := p.toolset.ManagedList(ctx, x.Kind)
			if err != nil {
				return nil, err
			}
			return map[string]any{"items": items}, nil
		}
		if !x.Confirmed {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "explicit confirmation required"}
		}
		var err error
		switch x.Action {
		case "toggle":
			err = p.toolset.SetEcosystemEnabled(x.Kind, x.Name, x.Enabled)
		case "install":
			if x.Kind != "skill" {
				return nil, &acp.Error{Code: acp.InvalidParams, Message: "install supports skills only"}
			}
			err = p.toolset.InstallSkill(x.Source, x.Name)
		case "connect":
			if x.Kind != "mcp" {
				return nil, &acp.Error{Code: acp.InvalidParams, Message: "connect supports MCP only"}
			}
			server := ecosystem.MCPServer{Name: x.Name, Transport: x.Transport}
			if x.Transport == "stdio" {
				server.Command = x.Source
			} else {
				server.URL = x.Source
			}
			err = p.toolset.RegisterMCP(server)
		default:
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "unknown ecosystem action"}
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "_rla/ecosystem/list":
		if p.toolset == nil {
			return nil, &acp.Error{Code: acp.InternalError, Message: "tool discovery unavailable"}
		}
		if p.manager == nil {
			return nil, &acp.Error{Code: acp.InternalError, Message: "session manager unavailable"}
		}
		var x struct {
			SessionID string `json:"sessionId"`
			Kind      string `json:"kind"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		if x.SessionID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "sessionId is required"}
		}
		if _, e := p.manager.Get(x.SessionID); e != nil {
			return nil, providerSessionError(e, x.SessionID)
		}
		items, e := p.toolset.Discover(ctx, session.Request{SessionID: x.SessionID})
		if e != nil {
			return nil, e
		}
		if x.Kind != "" {
			filtered := items[:0]
			for _, item := range items {
				if item.Kind == x.Kind {
					filtered = append(filtered, item)
				}
			}
			items = filtered
		}
		if items == nil {
			items = []ecosystem.Item{}
		}
		return map[string]any{"items": items}, nil
	default:
		return nil, &acp.Error{Code: acp.MethodNotFound, Message: fmt.Sprintf("unknown provider method %s", r.Method)}
	}
}

func (p *providerExtension) catalogModelIDs() []string {
	seen := map[string]bool{}
	var ids []string
	defaults := make(map[string]engine.ProviderConfig)
	for _, item := range engine.EmbeddedProviders() {
		defaults[item.ID] = item
	}
	for _, provider := range p.catalog.List() {
		connected := provider.Connected
		if p.creds != nil {
			if key, ok := p.creds.Secret(provider.ID); ok && strings.TrimSpace(key) != "" {
				connected = true
			}
		}
		// Catalogs created before the connected flag may contain custom or
		// overridden providers. Embedded templates alone are not connections.
		if !connected {
			if base, ok := defaults[provider.ID]; !ok || !sameProviderTemplate(provider, base) {
				connected = true
			}
		}
		if !connected {
			continue
		}
		for _, model := range provider.Models {
			modelID := strings.TrimSpace(model.ID)
			if modelID == "" {
				continue
			}
			id := provider.ID + "/" + modelID
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

func (p *providerExtension) availableModelIDs(ctx context.Context) []string {
	seen := map[string]bool{}
	ids := make([]string, 0)
	for _, id := range append(p.catalogModelIDs(), engine.CodexModels(ctx)...) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (p *providerExtension) defaultModel(ctx context.Context) string {
	if p.manager != nil {
		sessions, err := p.manager.List(0, 0)
		if err == nil {
			var latest session.Snapshot
			for _, s := range sessions {
				if s.Model != "" && !s.UpdatedAt.IsZero() && (latest.Model == "" || s.UpdatedAt.After(latest.UpdatedAt)) {
					latest = s
				}
			}
			if latest.Model != "" {
				return latest.Model
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if models := engine.CodexModels(ctx); len(models) > 0 {
		return models[0]
	}
	if p.catalog != nil {
		if models := p.catalogModelIDs(); len(models) > 0 {
			return models[0]
		}
	}
	return ""
}

func sameProviderTemplate(a, b engine.ProviderConfig) bool {
	return a.Protocol == b.Protocol && a.BaseURL == b.BaseURL
}

func listProviderModels(ctx context.Context, protocol, rawBaseURL, apiKey string) ([]string, error) {
	endpoint, err := providerModelsURL(protocol, rawBaseURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("list models request: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "messages", "anthropic":
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	case "google", "gemini":
		if apiKey != "" {
			req.Header.Set("x-goog-api-key", apiKey)
		}
	default:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list models request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.CopyN(io.Discard, resp.Body, 512)
		return nil, fmt.Errorf("list models request failed: HTTP %s", resp.Status)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("list models response is invalid")
	}
	seen := map[string]bool{}
	var models []string
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		id = strings.TrimPrefix(id, "models/")
		if id != "" && !seen[id] {
			seen[id] = true
			models = append(models, id)
		}
	}
	for _, model := range payload.Data {
		add(model.ID)
	}
	for _, model := range payload.Models {
		if model.ID != "" {
			add(model.ID)
		} else {
			add(model.Name)
		}
	}
	sort.Strings(models)
	if len(models) == 0 {
		return nil, fmt.Errorf("list models returned no models")
	}
	return models, nil
}

func providerModelsURL(protocol, raw string) (string, error) {
	u, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid provider base URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("provider base URL must use http:// or https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("provider base URL cannot contain credentials, query, or fragment")
	}
	if u.Scheme == "http" && !isLoopbackProviderHost(u.Hostname()) {
		return "", fmt.Errorf("plain HTTP provider URLs must use localhost")
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/models") {
		if path == "" && (strings.EqualFold(protocol, "messages") || strings.EqualFold(protocol, "anthropic")) {
			path = "/v1"
		}
		path += "/models"
	}
	u.Path = path
	return u.String(), nil
}

func isLoopbackProviderHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// providerSessionError keeps the private slash methods consistent with the
// standard session handlers. In particular, clients can distinguish a stale
// session id from an internal runtime failure without relying on message text.
func providerSessionError(err error, id string) error {
	if errors.Is(err, os.ErrNotExist) {
		return &acp.Error{Code: -32002, Message: "session not found", Data: map[string]string{"sessionId": id}}
	}
	return err
}
