package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	catalog *engine.Catalog
	creds   *engine.CredentialStore
	root    string
	manager *session.Manager
	toolset *tools.Set
}

func (p *providerExtension) Handle(ctx context.Context, r acp.Request) (any, error) {
	switch r.Method {
	case "rla/system-context/get":
		return map[string]string{"content": engine.ReadGlobalSystemContext(p.root)}, nil
	case "rla/system-context/set":
		var x struct {
			Content string `json:"content"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		if e := engine.WriteGlobalSystemContext(p.root, x.Content); e != nil {
			return nil, e
		}
		return map[string]bool{"ok": true}, nil
	case "rla/provider/refresh":
		if len(r.Params) > 0 && string(r.Params) != "null" && string(r.Params) != "{}" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "refresh takes no parameters"}
		}
		added, e := p.catalog.Refresh(ctx)
		if e != nil {
			return nil, e
		}
		return map[string]any{"refreshed": true, "added": added, "providers": len(p.catalog.List())}, nil
	case "rla/provider/list":
		out := p.catalog.List()
		defaults := make(map[string]engine.ProviderConfig)
		for _, item := range engine.EmbeddedProviders() {
			defaults[item.ID] = item
		}
		for i := range out {
			out[i].Models = nil
			out[i].Connected = isProviderConnected(out[i], p.creds, defaults)
		}
		return out, nil
	case "rla/provider/models":
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		return map[string]any{"models": p.availableModelIDs(ctx)}, nil
	case "rla/provider/model-context":
		var params struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(r.Params, &params) != nil || strings.TrimSpace(params.Model) == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "model is required"}
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		return map[string]int64{"contextMax": engine.ModelContextWindow(ctx, p.catalog, p.creds, params.Model)}, nil
	case "rla/session/set-permission-mode":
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
	case "rla/session/reasoning-options", "rla/session/set-reasoning":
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
		options, err := engine.ReasoningOptionsFor(ctx, p.catalog, p.creds, snapshot.Model)
		if err != nil {
			return nil, err
		}
		if r.Method == "rla/session/set-reasoning" {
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
	case "rla/provider/connect":
		var x struct {
			ID, Name, Protocol, BaseURL string
			APIKey                      string `json:"apiKey"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		x.ID = strings.TrimSpace(x.ID)
		if x.ID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "id required"}
		}
		x.APIKey = engine.NormalizeAPIKey(x.APIKey)
		if e := engine.ValidateAPIKey(x.APIKey); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		authKey := x.APIKey
		if authKey == "" && p.creds != nil {
			authKey, _ = p.creds.Secret(x.ID)
		}
		var models []string
		var modelInfo []engine.ModelInfo
		var defaultHeaders map[string]string
		if existing, ok := p.catalog.Get(x.ID); ok && len(existing.DefaultHeaders) > 0 {
			defaultHeaders = existing.DefaultHeaders
		}
		if embedded, ok := engine.EmbeddedProvider(x.ID); ok {
			if strings.TrimSpace(x.Name) == "" {
				x.Name = embedded.Name
			}
			if strings.TrimSpace(x.Protocol) == "" {
				x.Protocol = embedded.Protocol
			}
			if strings.TrimSpace(x.BaseURL) == "" {
				x.BaseURL = embedded.BaseURL
			}
			if len(defaultHeaders) == 0 {
				defaultHeaders = embedded.DefaultHeaders
			}
			if strings.TrimSpace(x.BaseURL) != "" {
				if e := engine.CheckProviderAuth(ctx, x.ID, x.Protocol, x.BaseURL, authKey); e != nil {
					return nil, e
				}
			}
			modelInfo = append([]engine.ModelInfo(nil), embedded.Models...)
			models = make([]string, 0, len(modelInfo))
			for _, m := range modelInfo {
				models = append(models, m.ID)
			}
		} else {
			info, e := engine.DiscoverModelInfo(ctx, x.ID, x.Protocol, x.BaseURL, authKey)
			if e != nil {
				return nil, e
			}
			models = make([]string, 0, len(info.Models))
			for _, m := range info.Models {
				models = append(models, m.ID)
			}
			modelInfo = make([]engine.ModelInfo, 0, len(info.Models))
			existing, _ := p.catalog.Get(x.ID)
			for _, m := range info.Models {
				// The provider's own report is the first-class metadata; a stored
				// entry only contributes explicit user overrides (reasoning
				// options, context window) when discovery reports nothing.
				info0 := engine.ModelInfo{ID: m.ID, ContextWindow: m.ContextWindow, MaxOutput: m.MaxOutput, Reasoning: m.Reasoning, ReasoningOptions: m.ReasoningOptions}
				for _, known := range existing.Models {
					if known.ID == m.ID {
						if len(info0.ReasoningOptions) == 0 {
							info0.ReasoningOptions = known.ReasoningOptions
						}
						if info0.ContextWindow == 0 {
							info0.ContextWindow = known.ContextWindow
						}
						if info0.MaxOutput == 0 {
							info0.MaxOutput = known.MaxOutput
						}
						info0.Reasoning = info0.Reasoning || known.Reasoning
						break
					}
				}
				modelInfo = append(modelInfo, info0)
			}
		}
		if x.APIKey != "" && p.creds != nil {
			if e := p.creds.Set(x.ID, x.APIKey); e != nil {
				return nil, e
			}
		}
		if e := p.catalog.Add(engine.ProviderConfig{ID: x.ID, Name: x.Name, Protocol: x.Protocol, BaseURL: x.BaseURL, DefaultHeaders: defaultHeaders, Models: modelInfo}); e != nil {
			return nil, e
		}
		return map[string]any{"id": x.ID, "models": models}, nil
	case "rla/provider/add":
		var x struct {
			ID, Name, Protocol, BaseURL string
			Models                      []engine.ModelInfo
			APIKey                      string `json:"apiKey"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		x.ID = strings.TrimSpace(x.ID)
		if x.ID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "id required"}
		}
		x.APIKey = engine.NormalizeAPIKey(x.APIKey)
		if e := engine.ValidateAPIKey(x.APIKey); e != nil {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: e.Error()}
		}
		var defaultHeaders map[string]string
		if existing, ok := p.catalog.Get(x.ID); ok && len(existing.DefaultHeaders) > 0 {
			defaultHeaders = existing.DefaultHeaders
		} else if embedded, ok := engine.EmbeddedProvider(x.ID); ok {
			defaultHeaders = embedded.DefaultHeaders
		}
		if e := p.catalog.Add(engine.ProviderConfig{ID: x.ID, Name: x.Name, Protocol: x.Protocol, BaseURL: x.BaseURL, DefaultHeaders: defaultHeaders, Models: x.Models}); e != nil {
			return nil, e
		}
		if x.APIKey != "" && p.creds != nil {
			if e := p.creds.Set(x.ID, x.APIKey); e != nil {
				return nil, e
			}
		}
		return map[string]any{"id": x.ID, "configured": true}, nil
	case "rla/provider/remove":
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
	case "rla/session/compact":
		if p.manager == nil {
			return nil, &acp.Error{Code: acp.InternalError, Message: "session manager unavailable"}
		}
		var x struct {
			SessionID string `json:"sessionId"`
		}
		if e := json.Unmarshal(r.Params, &x); e != nil || x.SessionID == "" {
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "sessionId is required"}
		}
		queued, e := p.manager.Compact(x.SessionID)
		if e != nil {
			return nil, providerSessionError(e, x.SessionID)
		}
		return map[string]any{"sessionId": x.SessionID, "queued": queued, "message": compactMessage(queued)}, nil
	case "rla/ecosystem/manage":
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
		if err := json.Unmarshal(r.Params, &x); err != nil || x.SessionID == "" || (x.Kind != "skill" && x.Kind != "mcp" && x.Kind != "extension") {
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
		var warning string
		switch x.Action {
		case "toggle":
			err = p.toolset.SetEcosystemEnabled(x.Kind, x.Name, x.Enabled)
			if err == nil && x.Kind == "mcp" && x.Enabled {
				if refreshErr := p.toolset.RefreshMCP(ctx, x.SessionID, x.Name); refreshErr != nil {
					warning = refreshErr.Error()
				}
			}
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
			if err == nil {
				if refreshErr := p.toolset.RefreshMCP(ctx, x.SessionID, x.Name); refreshErr != nil {
					warning = refreshErr.Error()
				}
			}
		case "remove":
			if x.Kind == "mcp" {
				err = p.toolset.RemoveMCP(x.Name)
			} else {
				err = p.toolset.RemoveSkill(x.Name)
			}
		default:
			return nil, &acp.Error{Code: acp.InvalidParams, Message: "unknown ecosystem action"}
		}
		if err != nil {
			return nil, err
		}
		res := map[string]any{"ok": true}
		if warning != "" {
			res["warning"] = warning
		}
		return res, nil
	case "rla/ecosystem/list":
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

func isProviderConnected(provider engine.ProviderConfig, creds *engine.CredentialStore, defaults map[string]engine.ProviderConfig) bool {
	if provider.Connected {
		return true
	}
	if creds != nil {
		if key, ok := creds.Secret(provider.ID); ok && strings.TrimSpace(key) != "" {
			return true
		}
	}
	// Catalogs created before the connected flag may contain custom or
	// overridden providers. Embedded templates alone are not connections.
	if base, ok := defaults[provider.ID]; !ok || !sameProviderTemplate(provider, base) {
		return true
	}
	return false
}

func (p *providerExtension) catalogModelIDs() []string {
	seen := map[string]bool{}
	var ids []string
	defaults := make(map[string]engine.ProviderConfig)
	for _, item := range engine.EmbeddedProviders() {
		defaults[item.ID] = item
	}
	for _, provider := range p.catalog.List() {
		if !isProviderConnected(provider, p.creds, defaults) {
			continue
		}
		for _, model := range provider.Models {
			modelID := strings.TrimSpace(model.ID)
			if modelID == "" || !engine.IsChatModel(modelID) {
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

// providerSessionError keeps the private slash methods consistent with the
// standard session handlers. In particular, clients can distinguish a stale
// session id from an internal runtime failure without relying on message text.
func providerSessionError(err error, id string) error {
	if errors.Is(err, os.ErrNotExist) {
		return &acp.Error{Code: -32002, Message: "session not found", Data: map[string]string{"sessionId": id}}
	}
	return err
}
