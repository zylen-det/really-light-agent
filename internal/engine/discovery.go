package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// authSpec declares how a provider's model-list endpoint wants to be
// authenticated: which header carries the API key, plus any fixed extra
// headers the scheme requires. Bearer is the universal default and is never
// listed here; only the exceptions live in this table, so supporting a new
// provider family means adding one row, not a new code branch.
type authSpec struct {
	header string
	extra  map[string]string
}

// providerAuthOverrides maps provider family IDs (e.g. "gemini") to their
// non-Bearer auth scheme. Provider family takes precedence over wire
// protocol because the two are not the same thing: the built-in Gemini
// provider speaks the "completions" wire format but authenticates with an
// x-goog-api-key header, and Google rejects API keys sent as Bearer tokens
// with HTTP 401.
var providerAuthOverrides = map[string]authSpec{
	"gemini":    {header: "x-goog-api-key"},
	"google":    {header: "x-goog-api-key"},
	"anthropic": {header: "x-api-key", extra: map[string]string{"anthropic-version": "2023-06-01"}},
}

// protocolAuthOverrides is the fallback table keyed by wire protocol for
// providers whose family ID is unknown (custom providers reusing a known
// protocol). Same shape as providerAuthOverrides.
var protocolAuthOverrides = map[string]authSpec{
	"messages":  {header: "x-api-key", extra: map[string]string{"anthropic-version": "2023-06-01"}},
	"anthropic": {header: "x-api-key", extra: map[string]string{"anthropic-version": "2023-06-01"}},
	"google":    {header: "x-goog-api-key"},
	"gemini":    {header: "x-goog-api-key"},
}

// DiscoveredModel is the metadata a provider reports about its own models.
// Providers are the first-class authority on their models; this struct is the
// shape connect-time discovery fills into the catalog.
type DiscoveredModel struct {
	ID               string
	ContextWindow    int64
	MaxOutput        int64
	Reasoning        bool
	ReasoningOptions []string
}

// Info carries the full model list reported by a provider endpoint.
type Info struct {
	Models []DiscoveredModel
}

func doModelsListRequest(ctx context.Context, providerID, protocol, rawBaseURL, apiKey string) (*http.Response, error) {
	endpoint, err := modelsListURL(protocol, rawBaseURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("list models request: %w", err)
	}
	resolved := resolveProtocol(providerID, protocol, rawBaseURL)
	scheme, ok := protocolAuthOverrides[resolved]
	if !ok && resolved != "openai-compatible" && resolved != "llamacpp" && resolved != "openai" && resolved != "codex" {
		scheme, ok = providerAuthOverrides[strings.ToLower(strings.TrimSpace(providerID))]
	}
	apiKey = NormalizeAPIKey(apiKey)
	if apiKey != "" {
		if ok {
			req.Header.Set(scheme.header, apiKey)
			for k, v := range scheme.extra {
				req.Header.Set(k, v)
			}
		} else {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	if embedded, ok := EmbeddedProvider(providerID); ok {
		for k, v := range sanitizeDefaultHeaders(embedded.DefaultHeaders) {
			if req.Header.Get(k) == "" {
				req.Header.Set(k, v)
			}
		}
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list models request failed: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		resp.Body.Close()
		return nil, fmt.Errorf("list models request failed: HTTP %s", resp.Status)
	}
	return resp, nil
}

// CheckProviderAuth performs a lightweight auth check against the provider's
// models endpoint without using or returning its model list.
func CheckProviderAuth(ctx context.Context, providerID, protocol, rawBaseURL, apiKey string) error {
	resp, err := doModelsListRequest(ctx, providerID, protocol, rawBaseURL, apiKey)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func supportsGenerateContent(methods []string) bool {
	if methods == nil {
		return true
	}
	for _, m := range methods {
		if m == "generateContent" {
			return true
		}
	}
	return false
}

// DiscoverModelInfo asks the provider at baseURL what models it serves and
// what they support. Built-in providers keep their baked-in Catwalk metadata;
// this path exists for custom endpoints (llama.cpp and other OpenAI-compatible
// servers) and catalog-not-provided providers.
//
// Authentication follows the same layering as crush: Bearer is the universal
// default; the provider family ID (e.g. "gemini") then overrides it from a
// declarative table, and finally the wire protocol can override too for
// custom providers. Wire format and provider family are not the same thing:
// the built-in Gemini provider speaks the "completions" wire format but
// authenticates with an x-goog-api-key header, and Google rejects API keys
// sent as Bearer tokens with HTTP 401.
func DiscoverModelInfo(ctx context.Context, providerID, protocol, rawBaseURL, apiKey string) (Info, error) {
	resp, err := doModelsListRequest(ctx, providerID, protocol, rawBaseURL, apiKey)
	if err != nil {
		return Info{}, err
	}
	defer resp.Body.Close()
	var payload struct {
		Data []struct {
			ID                         string   `json:"id"`
			ContextWindow              int64    `json:"context_window"`
			MaxOutputTokens            int64    `json:"max_output_tokens"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"data"`
		Models []struct {
			ID                         string   `json:"id"`
			Name                       string   `json:"name"`
			InputTokenLimit            int64    `json:"inputTokenLimit"`
			OutputTokenLimit           int64    `json:"outputTokenLimit"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return Info{}, fmt.Errorf("list models response is invalid")
	}
	seen := map[string]bool{}
	info := Info{}
	add := func(raw string, contextWindow, maxOutput int64) {
		id := strings.TrimSpace(raw)
		id = strings.TrimPrefix(id, "models/")
		if id != "" && !seen[id] {
			seen[id] = true
			info.Models = append(info.Models, DiscoveredModel{
				ID:            id,
				ContextWindow: contextWindow,
				MaxOutput:     maxOutput,
			})
		}
	}
	for _, model := range payload.Data {
		if supportsGenerateContent(model.SupportedGenerationMethods) {
			add(model.ID, model.ContextWindow, model.MaxOutputTokens)
		}
	}
	for _, model := range payload.Models {
		if !supportsGenerateContent(model.SupportedGenerationMethods) {
			continue
		}
		if model.ID != "" {
			add(model.ID, model.InputTokenLimit, model.OutputTokenLimit)
		} else {
			add(model.Name, model.InputTokenLimit, model.OutputTokenLimit)
		}
	}
	if len(info.Models) == 0 {
		return Info{}, fmt.Errorf("list models returned no models")
	}
	return info, nil
}

// modelsListURL builds the /models endpoint for a provider base URL, keeping
// the same safety rules as catalog validation (http(s) only, no embedded
// credentials, plain HTTP restricted to loopback).
func modelsListURL(protocol, raw string) (string, error) {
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
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return "", fmt.Errorf("plain HTTP provider URLs must use localhost")
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/models") {
		if path == "" {
			switch strings.ToLower(strings.TrimSpace(protocol)) {
			case "messages", "anthropic":
				path = "/v1"
			case "google", "gemini":
				path = "/v1beta"
			}
		}
		path += "/models"
	}
	u.Path = path
	return u.String(), nil
}
