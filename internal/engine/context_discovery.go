package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ModelContextWindow resolves the configured or discoverable runtime limit.
func ModelContextWindow(ctx context.Context, catalog *Catalog, credentials *CredentialStore, id string) int64 {
	provider, name := splitModel(id)
	if catalog != nil {
		if cfg, ok := catalog.Get(provider); ok {
			for _, model := range cfg.Models {
				if model.ID == name && model.ContextWindow > 0 {
					return model.ContextWindow
				}
			}
			resolved := resolveProtocol(provider, cfg.Protocol, cfg.BaseURL)
			if cfg.BaseURL != "" && (resolved == "openai-compatible" || resolved == "llamacpp") {
				key := ""
				if credentials != nil {
					key, _ = credentials.Secret(provider)
				}
				if cw := discoverCompatibleContext(ctx, cfg.BaseURL, name, key); cw > 0 {
					return cw
				}
			}
		}
	}
	if embedded, ok := EmbeddedProvider(provider); ok {
		for _, model := range embedded.Models {
			if model.ID == name && model.ContextWindow > 0 {
				return model.ContextWindow
			}
		}
	}
	if strings.EqualFold(provider, "codex") {
		if name == "default" {
			resolved, err := codexDefaultModel(ctx)
			if err != nil {
				return 0
			}
			name = resolved
		}
		return codexCachedContextWindow(name)
	}
	return 0
}

// discoverCompatibleContext uses provider metadata without loading a model.
// llama.cpp's context_length is the training limit, so its active per-slot
// context must instead come from /props or the loaded model's meta.n_ctx.
func discoverCompatibleContext(parent context.Context, base, model, key string) int64 {
	u, err := url.Parse(base)
	if err != nil || validateEndpoint(base) != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(target *url.URL, out any) bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return false
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out) == nil
	}
	modelsURL := *u
	modelsURL.Path = strings.TrimRight(u.Path, "/") + "/models"
	var list struct {
		Data []struct {
			ID            string `json:"id"`
			OwnedBy       string `json:"owned_by"`
			ContextWindow int64  `json:"context_window"`
			ContextLength int64  `json:"context_length"`
			Meta          struct {
				NCtx int64 `json:"n_ctx"`
			} `json:"meta"`
		} `json:"data"`
	}
	if !get(&modelsURL, &list) {
		return 0
	}
	for _, item := range list.Data {
		if item.ID != model && strings.TrimPrefix(strings.TrimSpace(item.ID), "models/") != model {
			continue
		}
		if strings.EqualFold(item.OwnedBy, "llamacpp") {
			if item.Meta.NCtx > 0 {
				return item.Meta.NCtx
			}
			props := *u
			props.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1") + "/props"
			q := url.Values{"model": {model}, "autoload": {"false"}}
			props.RawQuery = q.Encode()
			var payload struct {
				Default struct {
					NCtx int64 `json:"n_ctx"`
				} `json:"default_generation_settings"`
			}
			if get(&props, &payload) && payload.Default.NCtx > 0 {
				return payload.Default.NCtx
			}
			return 0
		}
		if item.ContextWindow > 0 {
			return item.ContextWindow
		}
		if item.ContextLength > 0 {
			return item.ContextLength
		}
	}
	return 0
}
