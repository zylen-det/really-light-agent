// Package engine adapts Fantasy's streaming agent to the session Runner API.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/catwalk/v3/pkg/embedded"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/openrouter"
	"really-light-agent/internal/session"
)

// ModelFactory constructs a model lazily. Implementations should read the
// credential store only while constructing the model; secrets never enter an
// event or catalog response.
type ModelFactory func(context.Context, ModelConfig) (fantasy.LanguageModel, error)

// ModelConfig identifies a model and its non-secret connection settings.
type ModelConfig struct{ Provider, Model, BaseURL, Protocol, Reasoning, SessionID string }

// ProviderConfig is non-secret provider metadata. API keys are held by
// CredentialStore and are never embedded here or returned by ListProviders.
type ProviderConfig struct {
	ID             string            `json:"id"`
	Name           string            `json:"name,omitempty"`
	Protocol       string            `json:"protocol"`
	BaseURL        string            `json:"base_url,omitempty"`
	DefaultHeaders map[string]string `json:"default_headers,omitempty"`
	Models         []ModelInfo       `json:"models,omitempty"`
	Connected      bool              `json:"connected,omitempty"`
}
type ModelInfo struct {
	ID               string   `json:"id"`
	ContextWindow    int64    `json:"context_window,omitempty"`
	MaxOutput        int64    `json:"max_output,omitempty"`
	Reasoning        bool     `json:"reasoning,omitempty"`
	ReasoningOptions []string `json:"reasoning_options,omitempty"`
	CacheTTLSeconds  int64    `json:"cache_ttl_seconds,omitempty"`
	CacheLookback    int      `json:"cache_lookback,omitempty"`
	PrefixBinding    bool     `json:"prefix_binding,omitempty"`
}

func cloneHeaders(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		if strings.TrimSpace(k) != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IsChatModel reports whether a catalog model ID represents an interactive
// chat/coding model rather than an embedding, TTS, image, music, or
// computer-use-only model.
func IsChatModel(id string) bool {
	lower := strings.ToLower(strings.TrimSpace(id))
	if lower == "" {
		return false
	}
	if i := strings.IndexByte(lower, '/'); i >= 0 {
		lower = lower[i+1:]
	}
	for _, needle := range []string{
		"embedding", "embed-",
		"-tts", "tts-",
		"lyria",
		"imagen", "-image", "image-", "dall-e",
		"computer-use",
		"whisper", "transcribe",
		"moderation",
		"realtime",
		"sora", "veo",
		"babbage", "davinci",
		"aqa",
	} {
		if strings.Contains(lower, needle) {
			return false
		}
	}
	return true
}

// OpenAICompatible returns metadata for a custom OpenAI-compatible endpoint
// (including local servers such as llama.cpp).
func OpenAICompatible(id, baseURL string, models []ModelInfo) ProviderConfig {
	return ProviderConfig{ID: id, Name: id, Protocol: "openai-compatible", BaseURL: strings.TrimRight(baseURL, "/"), Models: models}
}

// Catalog is a small local model registry. It is intentionally independent of
// credentials and can be read offline; refreshing Catwalk is a caller concern.
type Catalog struct {
	mu        sync.RWMutex
	path      string
	providers map[string]ProviderConfig
	mtime     time.Time
}

// Refresh explicitly refreshes the offline embedded Catwalk metadata. Built-in
// provider model lists are wholesale replaced from the embedded catalog while
// preserving Connected status and user-edited provider fields (Name, Protocol,
// BaseURL). Custom providers not in the embedded catalog are left untouched.
func (c *Catalog) Refresh(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	c.reload()
	c.mu.Lock()
	defer c.mu.Unlock()
	updated := 0
	for _, p := range EmbeddedProviders() {
		existing, ok := c.providers[p.ID]
		if !ok {
			c.providers[p.ID] = p
			updated++
			continue
		}
		merged := p
		merged.Models = append([]ModelInfo(nil), p.Models...)
		merged.Connected = existing.Connected
		if strings.TrimSpace(existing.Name) != "" {
			merged.Name = existing.Name
		}
		if strings.TrimSpace(existing.Protocol) != "" {
			merged.Protocol = existing.Protocol
		}
		if strings.TrimSpace(existing.BaseURL) != "" {
			merged.BaseURL = existing.BaseURL
		}
		if len(existing.DefaultHeaders) > 0 {
			merged.DefaultHeaders = cloneHeaders(existing.DefaultHeaders)
		}
		if !reflect.DeepEqual(existing, merged) {
			c.providers[p.ID] = merged
			updated++
		}
	}
	if updated > 0 {
		if err := c.saveLocked(); err != nil {
			return updated, err
		}
	}
	return updated, nil
}

func OpenCatalog(root string) (*Catalog, error) {
	if root == "" {
		return nil, errors.New("engine: empty catalog root")
	}
	c := &Catalog{path: filepath.Join(root, "providers.json"), providers: map[string]ProviderConfig{}}
	b, err := os.ReadFile(c.path)
	if os.IsNotExist(err) {
		for _, p := range EmbeddedProviders() {
			c.providers[p.ID] = p
		}
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &c.providers); err != nil {
		return nil, err
	}
	if st, e := os.Stat(c.path); e == nil {
		c.mtime = st.ModTime()
	}
	// Catalogs persisted before endpoint resolution may still carry literal
	// "$*_API_ENDPOINT" placeholders (e.g. gemini, anthropic). Those are never
	// valid user input—Add requires http(s) endpoints—so repair them here and
	// persist once instead of surfacing the placeholder in /connect.
	if err = c.repairPlaceholdersLocked(); err != nil {
		return nil, err
	}
	return c, nil
}

// repairPlaceholdersLocked replaces placeholder endpoints left in a persisted
// catalog and saves the file when anything changed. It never touches explicit
// user-provided values.
func (c *Catalog) repairPlaceholdersLocked() error {
	changed := false
	for id, p := range c.providers {
		resolved := resolveProviderEndpoint(id, p.BaseURL)
		if resolved != p.BaseURL {
			p.BaseURL = resolved
			changed = true
		}
		if strings.EqualFold(id, "gemini") && strings.EqualFold(p.Protocol, "completions") &&
			(p.BaseURL == "" || strings.EqualFold(strings.TrimRight(p.BaseURL, "/"), defaultProviderEndpoints["gemini"])) {
			p.Protocol = "google"
			changed = true
		}
		if changed {
			c.providers[id] = p
		}
	}
	if !changed {
		return nil
	}
	return c.saveLocked()
}

// defaultProviderEndpoints maps built-in providers whose baked-in Catwalk
// config only carries a $PLACEHOLDER api_endpoint (expanded by the catwalk
// service at runtime) to their canonical public API endpoint. Values match
// the fantasy provider defaults so offline catalog metadata and the runtime
// agree on where requests go.
var defaultProviderEndpoints = map[string]string{
	"anthropic": "https://api.anthropic.com",
	"gemini":    "https://generativelanguage.googleapis.com/v1beta",
	"openai":    "https://api.openai.com/v1",
}

// resolveProviderEndpoint replaces placeholder endpoints with the canonical
// default. Placeholders look like "$ANTHROPIC_API_ENDPOINT"; the embedded
// catalog never expands them, so without this step /connect would surface a
// literal placeholder as the base URL.
func resolveProviderEndpoint(id, endpoint string) string {
	if strings.HasPrefix(endpoint, "$") && strings.HasSuffix(endpoint, "_API_ENDPOINT") {
		if resolved, ok := defaultProviderEndpoints[strings.ToLower(id)]; ok {
			return resolved
		}
		// Unknown placeholder providers (e.g. azure) keep an empty endpoint so
		// the runtime default or an explicit user value applies instead of a
		// literal placeholder leaking into requests.
		return ""
	}
	return endpoint
}

// EmbeddedProviders returns the pinned Catwalk catalog without network access.
func EmbeddedProviders() []ProviderConfig {
	all := embedded.GetAll()
	out := make([]ProviderConfig, 0, len(all))
	for _, p := range all {
		proto := string(p.Type)
		if strings.EqualFold(string(p.ID), "gemini") && strings.EqualFold(proto, "completions") {
			proto = "google"
		}
		pc := ProviderConfig{
			ID:             string(p.ID),
			Name:           p.Name,
			Protocol:       proto,
			BaseURL:        resolveProviderEndpoint(string(p.ID), p.APIEndpoint),
			DefaultHeaders: cloneHeaders(p.DefaultHeaders),
		}
		for _, m := range p.Models {
			pc.Models = append(pc.Models, ModelInfo{ID: m.ID, ContextWindow: m.ContextWindow, MaxOutput: m.DefaultMaxTokens, Reasoning: m.CanReason(), ReasoningOptions: m.ReasoningEffortLevels()})
		}
		out = append(out, pc)
	}
	return out
}

// EmbeddedProvider returns the pinned Catwalk entry for id, if present.
func EmbeddedProvider(id string) (ProviderConfig, bool) {
	target := strings.TrimSpace(id)
	for _, p := range EmbeddedProviders() {
		if p.ID == target {
			return p, true
		}
	}
	return ProviderConfig{}, false
}
func (c *Catalog) Add(p ProviderConfig) error {
	if strings.TrimSpace(p.ID) == "" {
		return errors.New("engine: empty provider id")
	}
	if err := validateProviderMetadata(p); err != nil {
		return err
	}
	if p.Protocol == "" {
		p.Protocol = "openai-compatible"
	}
	p.Connected = true
	c.mu.Lock()
	defer c.mu.Unlock()
	c.providers[p.ID] = p
	return c.saveLocked()
}
func (c *Catalog) Remove(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.providers, id)
	return c.saveLocked()
}
func (c *Catalog) Get(id string) (ProviderConfig, bool) {
	c.reload()
	c.mu.RLock()
	defer c.mu.RUnlock()
	p, ok := c.providers[id]
	p.Models = append([]ModelInfo(nil), p.Models...)
	return p, ok
}
func (c *Catalog) List() []ProviderConfig {
	c.reload()
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]ProviderConfig, 0, len(c.providers))
	for _, p := range c.providers {
		p.Models = append([]ModelInfo(nil), p.Models...)
		out = append(out, p)
	}
	return out
}

// defaultReasoningEfforts is offered when a non-llama.cpp OpenAI-compatible
// server does not report reasoning metadata of its own. llama.cpp providers
// probe the server for the template's real levels first (see
// reasoning_levels.go); those servers are the first-class authority on what
// their models accept, so instead of blocking selection we offer the standard
// levels and let the server reject what it does not take.
var defaultReasoningEfforts = []string{"low", "medium", "high"}

// reasoningPassthrough reports whether requests go straight to a server that
// owns its model semantics (custom endpoints, llama.cpp, completions).
func reasoningPassthrough(protocol string) bool {
	switch strings.ToLower(protocol) {
	case "openai-compatible", "completions", "llamacpp", "llama.cpp":
		return true
	}
	return false
}

// ReasoningOptions resolves selectable effort levels for a model. Explicit
// catalog metadata (from the server or user overrides) wins; llama.cpp
// providers then probe /props for the levels the model's chat template
// accepts; other OpenAI-compatible providers fall back to the standard
// levels; the remaining providers keep the conservative behavior of only
// answering with embedded catalog metadata.
func ReasoningOptions(ctx context.Context, catalog *Catalog, model string) ([]string, error) {
	return ReasoningOptionsFor(ctx, catalog, nil, model)
}

// ReasoningOptionsFor is ReasoningOptions with optional credentials, used to
// probe authenticated llama.cpp servers.
func ReasoningOptionsFor(ctx context.Context, catalog *Catalog, credentials *CredentialStore, model string) ([]string, error) {
	provider, id := splitModel(model)
	if strings.EqualFold(provider, "codex") {
		return CodexReasoningOptions(ctx, id)
	}
	if catalog == nil {
		return nil, nil
	}
	cp, ok := catalog.Get(provider)
	if !ok {
		return nil, nil
	}
	protocol := reasoningProtocol(provider, cp.Protocol, cp.BaseURL)
	if protocol == "" {
		return nil, nil
	}
	var selected *ModelInfo
	for _, m := range cp.Models {
		if m.ID == id {
			copy := m
			selected = &copy
			break
		}
	}
	if selected != nil && len(selected.ReasoningOptions) > 0 {
		return append([]string(nil), selected.ReasoningOptions...), nil
	}
	// llama.cpp is the authority on what its models accept: probe /props for
	// the chat template's reasoning effort levels and offer only those.
	// Servers without the probe (or a model not loaded yet) report nothing and
	// fall through to the static default list below. Generic
	// openai-compatible custom endpoints are probed too: only llama.cpp-style
	// servers answer with chat_template_caps, so adoption is self-limiting.
	probe := (isLlamaCppServer(provider, cp.Protocol) || strings.EqualFold(cp.Protocol, "openai-compatible")) && cp.BaseURL != ""
	if probe {
		key := ""
		if credentials != nil {
			key, _ = credentials.Secret(provider)
		}
		if levels, ok := CachedReasoningEffortLevels(ctx, cp.BaseURL, id, key); ok {
			return levels, nil
		}
	}
	if reasoningPassthrough(cp.Protocol) || reasoningPassthrough(provider) {
		return append([]string(nil), defaultReasoningEfforts...), nil
	}
	for _, original := range EmbeddedProviders() {
		if original.ID == provider {
			for _, m := range original.Models {
				if m.ID == id && m.Reasoning {
					return append([]string(nil), m.ReasoningOptions...), nil
				}
			}
			break
		}
	}
	return nil, nil
}

// resolveProtocol maps a provider ID, catalog protocol, and optional base URL
// to the canonical runtime protocol ("anthropic", "openai", "google", "codex",
// "llamacpp", or "openai-compatible").
func resolveProtocol(provider, protocol, baseURL string) string {
	prov := strings.ToLower(strings.TrimSpace(provider))
	proto := strings.ToLower(strings.TrimSpace(protocol))
	if prov == "codex" {
		return "codex"
	}
	if proto == "google" || proto == "gemini" {
		return "google"
	}
	if prov == "gemini" || prov == "google" {
		trimmedBase := strings.TrimRight(strings.ToLower(strings.TrimSpace(baseURL)), "/")
		if proto == "" || (proto == "completions" && !strings.HasSuffix(trimmedBase, "/openai")) {
			return "google"
		}
	}
	switch proto {
	case "messages", "anthropic":
		return "anthropic"
	case "responses", "openai":
		return "openai"
	case "llamacpp", "llama.cpp":
		return "llamacpp"
	case "openai-compatible", "completions":
		return "openai-compatible"
	}
	switch prov {
	case "anthropic":
		return "anthropic"
	case "openai", "":
		return "openai"
	case "google", "gemini":
		return "google"
	case "llamacpp", "llama.cpp":
		return "llamacpp"
	case "openai-compatible":
		return "openai-compatible"
	}
	return prov
}

func reasoningProtocol(provider, protocol, baseURL string) string {
	switch p := resolveProtocol(provider, protocol, baseURL); p {
	case "codex", "openai", "anthropic", "google", "openai-compatible", "llamacpp":
		return p
	default:
		return ""
	}
}

func validateProviderMetadata(p ProviderConfig) error {
	if p.BaseURL == "" {
		return nil
	}
	u, e := url.Parse(p.BaseURL)
	if e != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("engine: invalid provider endpoint")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("engine: provider endpoint contains forbidden credentials or data")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("engine: provider endpoint must use http or https")
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return errors.New("engine: plain HTTP provider endpoints must be loopback")
	}
	return nil
}
func isLoopbackHost(h string) bool { return h == "localhost" || h == "127.0.0.1" || h == "::1" }
func (c *Catalog) reload() {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, e := os.Stat(c.path)
	if e != nil || !st.ModTime().After(c.mtime) {
		return
	}
	b, e := os.ReadFile(c.path)
	if e != nil {
		return
	}
	var p map[string]ProviderConfig
	if json.Unmarshal(b, &p) == nil {
		c.providers = p
		c.mtime = st.ModTime()
	}
}
func (c *Catalog) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0700); err != nil {
		return err
	}
	b, e := json.MarshalIndent(c.providers, "", "  ")
	if e != nil {
		return e
	}
	tmp := c.path + ".tmp"
	if e = os.WriteFile(tmp, b, 0600); e != nil {
		return e
	}
	if e = os.Rename(tmp, c.path); e != nil {
		return e
	}
	if st, e2 := os.Stat(c.path); e2 == nil {
		c.mtime = st.ModTime()
	}
	return nil
}

// ToolFactory supplies session-scoped tools. A nil factory means no tools.
type ToolFactory func(context.Context, session.Request) ([]fantasy.AgentTool, error)

// TurnEndHook runs at the end of a turn after streaming finishes or fails.
type TurnEndHook func(ctx context.Context, req session.Request, err error)

type Config struct {
	Factory         ModelFactory
	Tools           ToolFactory
	MaxHistoryChars int
	Credentials     *CredentialStore
	Catalog         *Catalog
	// SkillLookup resolves @skill references in prompts to SKILL.md content.
	// Unknown or disabled skills report false and are left untouched.
	SkillLookup  func(name string) (string, bool)
	TurnEndHooks []TurnEndHook
}

type Runner struct {
	factory      ModelFactory
	tools        ToolFactory
	maxHistory   int
	catalog      *Catalog
	credentials  *CredentialStore
	skills       func(name string) (string, bool)
	turnEndHooks []TurnEndHook
	root         string
}

func New(root string, cfg Config) *Runner {
	max := cfg.MaxHistoryChars
	if cfg.Credentials == nil {
		cfg.Credentials, _ = OpenCredentials(root)
	}
	if cfg.Catalog == nil {
		cfg.Catalog, _ = OpenCatalog(root)
	}
	if cfg.Factory == nil {
		cfg.Factory = DefaultFactory(cfg.Credentials, cfg.Catalog)
	}
	return &Runner{
		factory:      cfg.Factory,
		tools:        cfg.Tools,
		maxHistory:   max,
		catalog:      cfg.Catalog,
		credentials:  cfg.Credentials,
		skills:       cfg.SkillLookup,
		turnEndHooks: append([]TurnEndHook(nil), cfg.TurnEndHooks...),
		root:         root,
	}
}

// DefaultFactory lazily creates Fantasy providers. A missing key is allowed
// for local OpenAI-compatible endpoints; hosted providers fail with a safe,
// provider-only error and never include the credential value. OAuth is not
// fabricated here: the pinned Fantasy provider constructors expose API-key
// options, not a generic OAuth exchange or refresh contract. Provider-specific
// OAuth should be added only when its official client flow is wired separately.
func DefaultFactory(creds *CredentialStore, catalog *Catalog) ModelFactory {
	return defaultFactoryWithClient(creds, catalog, sharedHTTPClient())
}

func defaultFactoryWithClient(creds *CredentialStore, catalog *Catalog, client *http.Client) ModelFactory {
	if client == nil {
		client = sharedHTTPClient()
	} else {
		c := *client
		c.Transport = wrapUsageTransport(c.Transport)
		client = &c
	}
	return func(ctx context.Context, cfg ModelConfig) (fantasy.LanguageModel, error) {
		if strings.EqualFold(cfg.Provider, "codex") {
			return newCodexModel(ctx, cfg.Model, cfg.SessionID)
		}
		key := ""
		if creds != nil {
			key, _ = creds.Secret(cfg.Provider)
		}
		key = NormalizeAPIKey(key)
		if err := ValidateAPIKey(key); err != nil {
			return nil, &session.CategorizedError{
				Info: session.ErrorInfo{
					Category: "auth",
					Message:  fmt.Sprintf("invalid API key for provider %q: contains whitespace", cfg.Provider),
					NextStep: fmt.Sprintf("Run /connect %s to re-enter your API key without spaces or line breaks.", cfg.Provider),
				},
				Err: err,
			}
		}
		base := cfg.BaseURL
		protocol := strings.ToLower(cfg.Protocol)
		var headers map[string]string
		if catalog != nil {
			if cp, ok := catalog.Get(cfg.Provider); ok {
				if base == "" {
					base = cp.BaseURL
				}
				if protocol == "" {
					protocol = strings.ToLower(cp.Protocol)
				}
				headers = sanitizeDefaultHeaders(cp.DefaultHeaders)
			}
		}
		if len(headers) == 0 {
			if embedded, ok := EmbeddedProvider(cfg.Provider); ok {
				headers = sanitizeDefaultHeaders(embedded.DefaultHeaders)
			}
		}
		if base != "" {
			if err := validateEndpoint(base); err != nil {
				return nil, err
			}
		}
		if isOpenCodeGo(cfg.Provider, base) {
			if headers == nil {
				headers = make(map[string]string, 2)
			}
			if !hasHeaderKey(headers, "User-Agent") {
				headers["User-Agent"] = "really-light-agent/1"
			}
			if sid := strings.TrimSpace(cfg.SessionID); sid != "" && !hasHeaderKey(headers, "x-opencode-session") {
				headers["x-opencode-session"] = sid
			}
		}
		p := resolveProtocol(cfg.Provider, protocol, base)
		isOpenRouter := strings.EqualFold(cfg.Provider, "openrouter")
		if key == "" && (p == "openai" || p == "anthropic" || p == "google" || isOpenRouter || (p == "openai-compatible" && base == "")) {
			envs := providerEnvVarNames(cfg.Provider)
			nextStep := fmt.Sprintf("Run /connect %s to configure an API key.", cfg.Provider)
			if len(envs) > 0 {
				nextStep = fmt.Sprintf("Run /connect %s to configure an API key, or set %s.", cfg.Provider, strings.Join(envs, " / "))
			}
			return nil, &session.CategorizedError{
				Info: session.ErrorInfo{
					Category: "auth",
					Message:  fmt.Sprintf("missing API key for provider %q", cfg.Provider),
					NextStep: nextStep,
				},
			}
		}
		var provider fantasy.Provider
		var err error
		switch {
		case isOpenRouter && (base == "" || strings.TrimRight(base, "/") == openrouter.DefaultURL):
			opts := []openrouter.Option{openrouter.WithAPIKey(key), openrouter.WithHTTPClient(client)}
			if len(headers) > 0 {
				opts = append(opts, openrouter.WithHeaders(headers))
			}
			provider, err = openrouter.New(opts...)
		case p == "openai-compatible" || p == "llamacpp":
			opts := []openaicompat.Option{openaicompat.WithAPIKey(key), openaicompat.WithHTTPClient(client)}
			if base != "" {
				opts = append(opts, openaicompat.WithBaseURL(base))
			}
			if len(headers) > 0 {
				opts = append(opts, openaicompat.WithHeaders(headers))
			}
			provider, err = openaicompat.New(opts...)
		case p == "openai":
			opts := []openai.Option{openai.WithAPIKey(key), openai.WithHTTPClient(client)}
			if base != "" {
				opts = append(opts, openai.WithBaseURL(base))
			}
			if len(headers) > 0 {
				opts = append(opts, openai.WithHeaders(headers))
			}
			provider, err = openai.New(opts...)
		case p == "anthropic":
			opts := []anthropic.Option{anthropic.WithAPIKey(key), anthropic.WithHTTPClient(client)}
			if base != "" {
				opts = append(opts, anthropic.WithBaseURL(base))
			}
			if len(headers) > 0 {
				opts = append(opts, anthropic.WithHeaders(headers))
			}
			provider, err = anthropic.New(opts...)
		case p == "google":
			opts := []google.Option{google.WithGeminiAPIKey(key), google.WithHTTPClient(client)}
			if base != "" {
				// The Google SDK adds /v1beta when constructing the request path.
				opts = append(opts, google.WithBaseURL(strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1beta")))
			}
			provider, err = google.New(opts...)
		default:
			return nil, fmt.Errorf("engine: unsupported provider %q", cfg.Provider)
		}
		if err != nil {
			return nil, sanitizeProviderError(cfg.Provider, cfg.Model, fmt.Errorf("engine: initialize %s provider: %w", cfg.Provider, err))
		}
		if provider == nil {
			return nil, errors.New("engine: provider initialization failed")
		}
		lm, err := provider.LanguageModel(ctx, cfg.Model)
		if err != nil {
			return nil, sanitizeProviderError(cfg.Provider, cfg.Model, fmt.Errorf("engine: initialize %s model: %w", cfg.Provider, err))
		}
		return wrapToolCallFinishModel(lm), nil
	}
}

// toolCallFinishModel normalizes providers (such as Gemini's OpenAI-compatible
// endpoint) that emit complete tool calls followed by finish_reason "stop"
// instead of "tool_calls". Without this, fantasy fires OnToolCall and then
// skips execution because stepFinishReason != FinishReasonToolCalls.
type toolCallFinishModel struct {
	inner fantasy.LanguageModel
}

func wrapToolCallFinishModel(lm fantasy.LanguageModel) fantasy.LanguageModel {
	if lm == nil {
		return nil
	}
	return &toolCallFinishModel{inner: lm}
}

func (m *toolCallFinishModel) Provider() string { return m.inner.Provider() }
func (m *toolCallFinishModel) Model() string    { return m.inner.Model() }

func (m *toolCallFinishModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	resp, err := m.inner.Generate(ctx, call)
	if err == nil && resp != nil && resp.FinishReason == fantasy.FinishReasonStop && len(resp.Content.ToolCalls()) > 0 {
		resp.FinishReason = fantasy.FinishReasonToolCalls
	}
	return resp, err
}

func (m *toolCallFinishModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	stream, err := m.inner.Stream(ctx, call)
	if err != nil {
		return nil, err
	}
	return func(yield func(fantasy.StreamPart) bool) {
		sawToolCall := false
		for part := range stream {
			if part.Type == fantasy.StreamPartTypeToolCall {
				sawToolCall = true
			} else if part.Type == fantasy.StreamPartTypeFinish && part.FinishReason == fantasy.FinishReasonStop && sawToolCall {
				part.FinishReason = fantasy.FinishReasonToolCalls
			}
			if !yield(part) {
				return
			}
		}
	}, nil
}

func (m *toolCallFinishModel) GenerateObject(ctx context.Context, call fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return m.inner.GenerateObject(ctx, call)
}

func (m *toolCallFinishModel) StreamObject(ctx context.Context, call fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return m.inner.StreamObject(ctx, call)
}

func validateEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("engine: invalid provider endpoint")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("engine: provider endpoint must use http or https")
	}
	if u.User != nil {
		return fmt.Errorf("engine: provider endpoint must not contain credentials")
	}
	return nil
}

const streamIdleTimeout = 2 * time.Minute

type idleTimeoutTransport struct {
	base http.RoundTripper
	idle time.Duration
}

func (t *idleTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.idle <= 0 {
		return t.base.RoundTrip(req)
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel(nil)
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		cancel(nil)
		return resp, nil
	}
	b := &idleTimeoutBody{
		inner:  resp.Body,
		idle:   t.idle,
		cancel: cancel,
	}
	b.timer = time.AfterFunc(t.idle, func() {
		b.expired.Store(true)
		cancel(context.DeadlineExceeded)
		_ = b.inner.Close()
	})
	resp.Body = b
	return resp, nil
}

type idleTimeoutBody struct {
	inner   io.ReadCloser
	idle    time.Duration
	cancel  context.CancelCauseFunc
	mu      sync.Mutex
	timer   *time.Timer
	closed  bool
	expired atomic.Bool
}

func (b *idleTimeoutBody) stop() {
	b.mu.Lock()
	b.closed = true
	if b.timer != nil {
		b.timer.Stop()
	}
	b.mu.Unlock()
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	n, err := b.inner.Read(p)
	if n > 0 {
		b.mu.Lock()
		if !b.closed && b.timer != nil {
			b.timer.Reset(b.idle)
		}
		b.mu.Unlock()
	}
	if err != nil {
		b.stop()
		if b.expired.Load() && !errors.Is(err, io.EOF) {
			return n, fmt.Errorf("stream idle timeout after %s: %w", b.idle, context.DeadlineExceeded)
		}
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.stop()
	b.cancel(nil)
	return b.inner.Close()
}

func newStreamingHTTPClient(idle time.Duration) *http.Client {
	var base http.RoundTripper = http.DefaultTransport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := dt.Clone()
		cloned.ResponseHeaderTimeout = idle
		base = cloned
	}
	return &http.Client{
		// No total Timeout: active long-thinking SSE streams must not be killed
		// while bytes keep arriving. Stalled headers/bodies are bounded by idle.
		Transport: wrapUsageTransport(&idleTimeoutTransport{base: base, idle: idle}),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) == 0 {
				return nil
			}
			prev := via[len(via)-1].URL
			if req.URL.Scheme != prev.Scheme || req.URL.Host != prev.Host {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

func sharedHTTPClient() *http.Client {
	return newStreamingHTTPClient(streamIdleTimeout)
}

func (r *Runner) Run(ctx context.Context, req session.Request, emit func(session.Event)) error {
	if r.factory == nil {
		return errors.New("engine: no model factory configured")
	}
	if emit == nil {
		return errors.New("engine: nil event callback")
	}
	modelID := req.Model
	if strings.TrimSpace(modelID) == "" {
		return &session.CategorizedError{
			Info: session.ErrorInfo{
				Category: "model",
				Message:  "no model selected",
				NextStep: "Run /connect to configure a provider and /model to select a model.",
			},
		}
	}
	provider, modelName := splitModel(modelID)
	lm, err := r.factory(ctx, ModelConfig{Provider: provider, Model: modelName, Reasoning: req.Reasoning, SessionID: req.SessionID})
	if err != nil {
		return sanitizeProviderError(provider, modelName, err)
	}
	contextMax := int64(0)
	maxOutput := int64(0)
	var modelInfo ModelInfo
	protocol := ""
	var providerConfig ProviderConfig
	if r.catalog != nil {
		if cp, ok := r.catalog.Get(provider); ok {
			providerConfig = cp
			protocol = cp.Protocol
			for _, mi := range cp.Models {
				if mi.ID == modelName {
					contextMax = mi.ContextWindow
					maxOutput = mi.MaxOutput
					modelInfo = mi
					break
				}
			}
		}
	}
	if contextMax == 0 {
		if ep, ok := EmbeddedProvider(provider); ok {
			for _, mi := range ep.Models {
				if mi.ID == modelName {
					contextMax = mi.ContextWindow
					if maxOutput == 0 {
						maxOutput = mi.MaxOutput
					}
					break
				}
			}
		}
	}
	resolvedProto := resolveProtocol(provider, protocol, providerConfig.BaseURL)
	var discoverContext func() int64
	if contextMax == 0 && providerConfig.BaseURL != "" && (resolvedProto == "openai-compatible" || resolvedProto == "llamacpp") {
		key := ""
		if r.credentials != nil {
			key, _ = r.credentials.Secret(provider)
		}
		discoverContext = func() int64 { return discoverCompatibleContext(ctx, providerConfig.BaseURL, modelName, key) }
		contextMax = discoverContext()
	}
	if strings.EqualFold(provider, "codex") && contextMax == 0 {
		name := modelName
		if name == "default" {
			if resolved, e := codexDefaultModel(ctx); e == nil {
				name = resolved
			}
		}
		contextMax = codexCachedContextWindow(name)
	}
	proto := reasoningProtocol(provider, protocol, providerConfig.BaseURL)
	providerOptions := reasoningProviderOptions(proto, req.Reasoning)
	if req.Reasoning != "" && !strings.EqualFold(provider, "codex") {
		options, _ := ReasoningOptionsFor(ctx, r.catalog, r.credentials, req.Model)
		valid := false
		for _, value := range options {
			if value == req.Reasoning {
				valid = true
				break
			}
		}
		if !valid {
			providerOptions = nil
		}
	}
	providerOptions = withOpenAIPromptCacheKey(providerOptions, proto, provider, req.SessionID)
	policy := newPrunePolicy(provider, protocol, providerConfig.BaseURL, modelInfo, req)
	// Expand @skill references (inserted by the TUI composer's "@" picker)
	// into the model-facing prompt. The persisted transcript keeps the short
	// @name token; only the model view carries the full skill body.
	prompt := req.Prompt
	if r.skills != nil && strings.Contains(prompt, "@") {
		prompt = expandSkillRefs(prompt, r.skills)
	}
	msgs, msgSeqs, preparation, start := contextMessagesDetailed(req.History, prompt, req.PromptSeq, req.ForceCompact)
	if len(req.Images) > 0 {
		if req.Prompt == "" {
			msgs = append(msgs, fantasy.Message{Role: fantasy.MessageRoleUser})
			msgSeqs = append(msgSeqs, req.PromptSeq)
		}
		msgs[len(msgs)-1].Content = appendImageParts(msgs[len(msgs)-1].Content, req.Images)
	}
	compaction := &compactor{maxChars: r.maxHistory, window: contextMax, maxOutput: maxOutput}
	if preparation != nil {
		var summary string
		digest := summaryDigest(preparation.material())
		policy.cache.Pruned = nil
		policy.cache.PrunedCalls = nil
		newSummary := false
		if persisted := persistedSummary(req.History, digest); persisted != "" {
			summary = persisted
		} else {
			newSummary = true
			emit(session.Event{Type: "status", Text: "Compacting context…"})
			generated, e := generateCompactionSummary(ctx, lm, preparation, contextMax, maxOutput)
			if e != nil {
				return fmt.Errorf("engine: compact context: %w", e)
			}
			summary = generated
		}
		// Keep the durable event separate from the model view, then include the
		// summary as a user message so every provider (including Gemini) receives it.
		// Defer persisting the summary event until the next LLM step succeeds.
		summaryText := contextSummaryMarker + digest + "] " + summary
		if newSummary {
			var covered uint64
			if start > 0 {
				covered = req.History[start-1].Seq
			}
			compaction.pendingSummary = &session.Event{Type: "summary", Role: "user", Text: summaryText, Data: mustJSON(map[string]uint64{"covered_seq": covered})}
		}
		msgs = append([]fantasy.Message{fantasy.NewUserMessage(formatCompactionSummary(summary))}, msgs...)
		msgSeqs = append([]uint64{0}, msgSeqs...)
	}
	var ts []fantasy.AgentTool
	if r.tools != nil {
		if req.Warn == nil {
			req.Warn = func(msg string) {
				emit(session.Event{Type: "status", Text: msg})
			}
		}
		var e error
		ts, e = r.tools(ctx, req)
		if e != nil {
			return e
		}
	}
	// Inject builtin tool guidance + system context (global system.md + project
	// AGENT.md) as a leading system message. Placed after compaction so
	// instructions come first.
	cwd := req.CWD
	if cwd == "" {
		cwd = r.root
	}
	var sysParts []string
	if toolPrompt := buildBuiltinToolPrompt(ts, modelName, provider, cwd); toolPrompt != "" {
		sysParts = append(sysParts, toolPrompt)
	}
	if userSys := systemContext(r.root, req.CWD); userSys != "" {
		sysParts = append(sysParts, userSys)
	}
	if len(sysParts) > 0 {
		sysMsg := fantasy.Message{Role: fantasy.MessageRoleSystem, Content: []fantasy.MessagePart{fantasy.TextPart{Text: strings.Join(sysParts, "\n\n")}}}
		msgs = append([]fantasy.Message{sysMsg}, msgs...)
		msgSeqs = append([]uint64{0}, msgSeqs...)
	}
	compaction.initialSeqs = msgSeqs
	if preparation == nil && req.LastContextUsed > 0 && len(msgs) > 0 {
		compaction.lastUsed = req.LastContextUsed
		compaction.lastSize = estimateMessagesTokens(msgs[:len(msgs)-1])
	}
	var (
		retryAttempt atomic.Int64
		stepIndex    atomic.Int64
		onRetryReset func() []string
	)
	resetRetryAttempt := func() {
		retryAttempt.Store(0)
	}
	onRetry := func(err *fantasy.ProviderError, delay time.Duration) {
		retryNum := int(retryAttempt.Add(1))
		var peTools []string
		if onRetryReset != nil {
			peTools = onRetryReset()
		}
		curStep := int(stepIndex.Load())
		newAttempt := retryNum + 1
		emit(messageResetEvent(curStep, newAttempt, fantasy.DefaultRetryOptions().MaxRetries, err, delay, peTools))
		emit(retryStatusEvent(curStep, retryNum, newAttempt, fantasy.DefaultRetryOptions().MaxRetries, err, delay))
	}
	var runErr error
	providerOptions = withParallelToolCalls(providerOptions, proto, provider, providerConfig.BaseURL, len(ts) > 0)
	runErr = sanitizeProviderError(provider, modelName, r.stream(ctx, lm, ts, onRetry, proto, req, msgs, compaction, contextMax, policy, providerOptions, discoverContext, &stepIndex, &retryAttempt, resetRetryAttempt, &onRetryReset, emit))
	for _, h := range r.turnEndHooks {
		h(ctx, req, runErr)
	}
	return runErr
}

func messageResetEvent(stepIdx, newAttempt, maxRetries int, err *fantasy.ProviderError, delay time.Duration, providerExecutedTools []string) session.Event {
	reason, statusCode := retryReason(err)
	payload := map[string]any{
		"stepIndex":  stepIdx,
		"attempt":    newAttempt,
		"maxRetries": maxRetries,
		"delayMs":    delay.Milliseconds(),
		"reason":     reason,
	}
	if statusCode > 0 {
		payload["statusCode"] = statusCode
	}
	if len(providerExecutedTools) > 0 {
		payload["providerExecutedTools"] = providerExecutedTools
	}
	return session.Event{
		Type:      "message_reset",
		MessageID: fmt.Sprintf("s%d", stepIdx),
		Attempt:   newAttempt,
		Status:    string(session.StatusRetrying),
		Data:      mustJSON(payload),
	}
}

func retryStatusEvent(stepIdx, retryNum, newAttempt, maxRetries int, err *fantasy.ProviderError, delay time.Duration) session.Event {
	reason, statusCode := retryReason(err)
	text := fmt.Sprintf("%s: retrying in %s (attempt %d/%d)…", reason, formatRetryDuration(delay), retryNum, maxRetries)
	payload := map[string]any{
		"kind":       "retry",
		"attempt":    retryNum,
		"maxRetries": maxRetries,
		"delayMs":    delay.Milliseconds(),
		"reason":     reason,
	}
	if statusCode > 0 {
		payload["statusCode"] = statusCode
	}
	return session.Event{
		Type:      "status",
		MessageID: fmt.Sprintf("s%d", stepIdx),
		Attempt:   newAttempt,
		Text:      text,
		Data:      mustJSON(payload),
	}
}

func retryReason(pe *fantasy.ProviderError) (string, int) {
	if pe == nil {
		return "Network error", 0
	}
	switch pe.StatusCode {
	case http.StatusTooManyRequests:
		return "Rate limited (429)", pe.StatusCode
	case http.StatusRequestTimeout:
		return "Request timeout (408)", pe.StatusCode
	case http.StatusConflict:
		return "Conflict (409)", pe.StatusCode
	case 529:
		return "Overloaded (529)", pe.StatusCode
	}
	if pe.StatusCode >= http.StatusInternalServerError {
		return fmt.Sprintf("Server error (%d)", pe.StatusCode), pe.StatusCode
	}
	if pe.ErrorType == "rate_limit_error" {
		return "Rate limited", pe.StatusCode
	}
	if pe.ErrorType == "overloaded_error" {
		return "Provider overloaded", pe.StatusCode
	}
	if msg := sanitizeRetryReason(pe.Message); msg != "" {
		return msg, pe.StatusCode
	}
	return "Transient provider error", pe.StatusCode
}

func sanitizeRetryReason(msg string) string {
	msg = goStructDumpRe.ReplaceAllString(msg, "")
	msg = goPtrRe.ReplaceAllString(msg, "")
	msg = strings.Join(strings.Fields(msg), " ")
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	const maxLen = 80
	if len(msg) > maxLen {
		return strings.TrimSpace(msg[:maxLen-1]) + "…"
	}
	return msg
}

func formatRetryDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		if d%time.Second == 0 {
			return fmt.Sprintf("%ds", int(d/time.Second))
		}
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

var (
	goStructDumpRe = regexp.MustCompile(`&[A-Za-z0-9_.]+\{[^}]*\}`)
	goPtrRe        = regexp.MustCompile(`\(\*?[A-Za-z0-9_.]+\)\(0x[0-9a-fA-F]+\)`)
)

// sanitizeProviderError normalizes raw SDK/HTTP errors at the engine boundary
// into categorized human messages with actionable next steps, stripping any
// Go struct dumps or pointer addresses.
func sanitizeProviderError(provider, modelName string, err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	var ce *session.CategorizedError
	if errors.As(err, &ce) && ce != nil {
		return err
	}
	msg := strings.TrimSpace(err.Error())
	msg = goStructDumpRe.ReplaceAllString(msg, "")
	msg = goPtrRe.ReplaceAllString(msg, "")
	msg = strings.Join(strings.Fields(msg), " ")
	msg = strings.TrimRight(msg, ":")
	if msg == "" {
		msg = fmt.Sprintf("provider %q request failed", provider)
	}
	lower := strings.ToLower(msg)
	info := session.ErrorInfo{
		Category: "provider",
		Message:  msg,
	}
	switch {
	case strings.Contains(lower, "api key") || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "invalid_api_key") || strings.Contains(lower, "authentication") || strings.Contains(lower, "401"):
		info.Category = "auth"
		if strings.Contains(lower, "missing") || strings.Contains(lower, "empty") || strings.Contains(lower, "required") {
			info.Message = fmt.Sprintf("missing or invalid API key for provider %q", provider)
		}
		info.NextStep = fmt.Sprintf("Run /connect %s to update your API key.", provider)
	case strings.Contains(lower, "payment required") || strings.Contains(lower, "quota") || strings.Contains(lower, "billing") || strings.Contains(lower, "credits are depleted") || strings.Contains(lower, "402"):
		info.Category = "quota"
		info.StatusCode = 402
		info.NextStep = "Check your provider billing or switch models with /model."
	case strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests") || strings.Contains(lower, "429"):
		info.Category = "rate_limit"
		info.StatusCode = 429
		info.Retryable = true
		info.NextStep = "Wait a moment and retry, or switch models with /model."
	case strings.Contains(lower, "model") && (strings.Contains(lower, "not found") || strings.Contains(lower, "does not exist") || strings.Contains(lower, "unknown") || strings.Contains(lower, "404")):
		info.Category = "model"
		info.StatusCode = 404
		if modelName != "" {
			info.Message = fmt.Sprintf("model %q not found for provider %q", modelName, provider)
		}
		info.NextStep = "Run /model to select an available model."
	case strings.Contains(lower, "connection refused") || strings.Contains(lower, "no such host") || strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "timeout") || strings.Contains(lower, "eof"):
		info.Category = "network"
		info.Retryable = true
		info.NextStep = "Check your network connection or provider base URL."
	}
	return &session.CategorizedError{Info: info, Err: err}
}

// skillRefRe matches @skill references: "@" followed by a name that is safe
// to use as a skill directory name. Email-like or URL-like usages (@user,
// @domain.tld after a dot) still resolve when the token names an installed
// skill and are left verbatim otherwise.
var skillRefRe = regexp.MustCompile(`@([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?)`)

// expandSkillRefs replaces resolvable @name tokens with the skill's SKILL.md
// content wrapped in a tag the model can follow. Unresolvable tokens stay as
// typed so ordinary text containing "@" is never altered.
func expandSkillRefs(prompt string, lookup func(name string) (string, bool)) string {
	return skillRefRe.ReplaceAllStringFunc(prompt, func(token string) string {
		name := token[1:]
		body, ok := lookup(name)
		if !ok {
			return token
		}
		return "<skill name=\"" + name + "\">\n" + strings.TrimSpace(body) + "\n</skill>"
	})
}

func summaryDigest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:8]) }
func persistedSummary(history []session.Message, digest string) string {
	for i := len(history) - 1; i >= 0; i-- {
		prefix := "[context-summary digest=" + digest + "] "
		if (history[i].Role == "assistant" || history[i].Role == "system") && strings.HasPrefix(history[i].Text, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(history[i].Text, prefix))
		}
	}
	return ""
}

func reasoningProviderOptions(provider, reasoning string) fantasy.ProviderOptions {
	if reasoning == "" {
		return nil
	}
	switch strings.ToLower(provider) {
	case "codex":
		e := openai.ReasoningEffort(reasoning)
		return fantasy.ProviderOptions{openai.Name: &openai.ResponsesProviderOptions{ReasoningEffort: &e}}
	case "openai":
		e := openai.ReasoningEffort(reasoning)
		return fantasy.ProviderOptions{openai.Name: &openai.ProviderOptions{ReasoningEffort: &e}}
	case "openai-compatible", "llamacpp", "llama.cpp":
		e := openai.ReasoningEffort(reasoning)
		return fantasy.ProviderOptions{openaicompat.Name: &openaicompat.ProviderOptions{ReasoningEffort: &e}}
	case "anthropic":
		e := anthropic.Effort(reasoning)
		return fantasy.ProviderOptions{anthropic.Name: &anthropic.ProviderOptions{Effort: &e}}
	case "google":
		lvl := strings.ToUpper(strings.TrimSpace(reasoning))
		switch lvl {
		case google.ThinkingLevelMinimal, google.ThinkingLevelLow, google.ThinkingLevelMedium, google.ThinkingLevelHigh:
			inc := true
			return fantasy.ProviderOptions{google.Name: &google.ProviderOptions{
				ThinkingConfig: &google.ThinkingConfig{
					ThinkingLevel:   &lvl,
					IncludeThoughts: &inc,
				},
			}}
		default:
			return nil
		}
	default:
		return nil
	}
}

func withOpenAIPromptCacheKey(opts fantasy.ProviderOptions, proto, provider, sessionID string) fantasy.ProviderOptions {
	if sessionID == "" || (proto != "openai" && !(proto == "" && provider == "")) {
		return opts
	}
	out := make(fantasy.ProviderOptions, len(opts)+1)
	for k, v := range opts {
		out[k] = v
	}
	key := sessionID
	if cur, ok := out[openai.Name].(*openai.ProviderOptions); ok && cur != nil {
		cp := *cur
		cp.PromptCacheKey = &key
		out[openai.Name] = &cp
	} else {
		out[openai.Name] = &openai.ProviderOptions{PromptCacheKey: &key}
	}
	return out
}

func withParallelToolCalls(opts fantasy.ProviderOptions, proto, provider, baseURL string, hasTools bool) fantasy.ProviderOptions {
	if !hasTools {
		return opts
	}
	clone := func() fantasy.ProviderOptions {
		out := make(fantasy.ProviderOptions, len(opts)+1)
		for k, v := range opts {
			out[k] = v
		}
		return out
	}
	switch {
	case proto == "codex":
		t := true
		out := clone()
		if cur, ok := out[openai.Name].(*openai.ResponsesProviderOptions); ok && cur != nil {
			cp := *cur
			cp.ParallelToolCalls = &t
			out[openai.Name] = &cp
		} else {
			out[openai.Name] = &openai.ResponsesProviderOptions{ParallelToolCalls: &t}
		}
		return out
	case proto == "openai" || (proto == "" && provider == ""):
		t := true
		out := clone()
		if cur, ok := out[openai.Name].(*openai.ProviderOptions); ok && cur != nil {
			cp := *cur
			cp.ParallelToolCalls = &t
			out[openai.Name] = &cp
		} else {
			out[openai.Name] = &openai.ProviderOptions{ParallelToolCalls: &t}
		}
		return out
	case strings.EqualFold(provider, "openrouter") && (baseURL == "" || strings.TrimRight(baseURL, "/") == openrouter.DefaultURL):
		t := true
		out := clone()
		if cur, ok := out[openrouter.Name].(*openrouter.ProviderOptions); ok && cur != nil {
			cp := *cur
			cp.ParallelToolCalls = &t
			out[openrouter.Name] = &cp
		} else {
			out[openrouter.Name] = &openrouter.ProviderOptions{ParallelToolCalls: &t}
		}
		return out
	case proto == "anthropic":
		f := false
		out := clone()
		if cur, ok := out[anthropic.Name].(*anthropic.ProviderOptions); ok && cur != nil {
			cp := *cur
			cp.DisableParallelToolUse = &f
			out[anthropic.Name] = &cp
		} else {
			out[anthropic.Name] = &anthropic.ProviderOptions{DisableParallelToolUse: &f}
		}
		return out
	default:
		return opts
	}
}

func markAnthropicPromptCache(msgs []fantasy.Message) []fantasy.Message {
	if len(msgs) == 0 {
		return msgs
	}
	out := append([]fantasy.Message(nil), msgs...)
	lastNonSys := -1
	for i := len(out) - 1; i >= 0; i-- {
		if out[i].Role != fantasy.MessageRoleSystem {
			lastNonSys = i
			break
		}
	}
	cc := &anthropic.ProviderCacheControlOptions{CacheControl: anthropic.CacheControl{Type: "ephemeral"}}
	for i, m := range out {
		want := (i == 0 && m.Role == fantasy.MessageRoleSystem) || i == lastNonSys
		_, has := m.ProviderOptions[anthropic.Name]
		if want == has {
			continue
		}
		if want {
			po := make(fantasy.ProviderOptions, len(m.ProviderOptions)+1)
			for k, v := range m.ProviderOptions {
				po[k] = v
			}
			po[anthropic.Name] = cc
			m.ProviderOptions = po
		} else {
			po := make(fantasy.ProviderOptions, len(m.ProviderOptions))
			for k, v := range m.ProviderOptions {
				if k != anthropic.Name {
					po[k] = v
				}
			}
			if len(po) == 0 {
				po = nil
			}
			m.ProviderOptions = po
		}
		out[i] = m
	}
	return out
}

func (r *Runner) stream(ctx context.Context, lm fantasy.LanguageModel, ts []fantasy.AgentTool, onRetry fantasy.OnRetryCallback, proto string, req session.Request, msgs []fantasy.Message, compaction *compactor, contextMax int64, policy prunePolicy, providerOptions fantasy.ProviderOptions, discoverContext func() int64, stepIndex, retryAttempt *atomic.Int64, resetRetryAttempt func(), onRetryReset *func() []string, emit func(session.Event)) error {
	var mu sync.Mutex
	var metricMu sync.Mutex
	started := time.Now()
	var first time.Time
	var steerHistory []fantasy.Message
	providerUsage := false
	stepOpen := false
	expectedToolCalls := 0
	seenToolCalls := 0
	summarySeq := 0
	var providerExecutedTools []string
	type reasoningPart struct {
		id, text string
		started  time.Time
	}
	reasoningParts := make(map[string]*reasoningPart)
	reasoningSeq := 0
	var stepReasoningIDs []string
	emitStep := func(ev session.Event) {
		if ev.MessageID == "" {
			ev.MessageID = fmt.Sprintf("s%d", stepIndex.Load())
		}
		if ev.Attempt == 0 {
			ev.Attempt = int(retryAttempt.Load()) + 1
		}
		emit(ev)
	}
	if onRetryReset != nil {
		*onRetryReset = func() []string {
			reasoningParts = make(map[string]*reasoningPart)
			reasoningSeq = 0
			stepReasoningIDs = nil
			mu.Lock()
			expectedToolCalls = 0
			seenToolCalls = 0
			peTools := append([]string(nil), providerExecutedTools...)
			providerExecutedTools = nil
			mu.Unlock()
			metricMu.Lock()
			started = time.Now()
			first = time.Time{}
			metricMu.Unlock()
			return peTools
		}
	}
	startReasoning := func(id string) *reasoningPart {
		reasoningSeq++
		part := &reasoningPart{id: fmt.Sprint(reasoningSeq), started: time.Now().UTC()}
		reasoningParts[id] = part
		stepReasoningIDs = append(stepReasoningIDs, part.id)
		emitStep(session.Event{Type: "reasoning_start", Timestamp: &part.started, Data: raw(map[string]string{"id": part.id})})
		return part
	}
	finishReasoning := func(part *reasoningPart) {
		ended := time.Now().UTC()
		emitStep(session.Event{Type: "reasoning_end", Text: part.text, Timestamp: &ended, Data: mustJSON(map[string]any{"id": part.id, "startedAt": part.started, "endedAt": ended})})
	}
	steers := func() []fantasy.Message {
		if req.DrainSteer == nil {
			return nil
		}
		var fresh []fantasy.Message
		for _, text := range req.DrainSteer() {
			if strings.TrimSpace(text) != "" {
				emit(session.Event{Type: "steer", Text: text})
				fresh = append(fresh, fantasy.NewUserMessage(text))
			}
		}
		steerHistory = append(steerHistory, fresh...)
		// Fantasy reconstructs the prompt before each step. Reinsert the full
		// accumulated steer history so a steer survives tool boundaries and
		// subsequent PrepareStep calls.
		return append([]fantasy.Message(nil), steerHistory...)
	}
	ucap := &usageCapture{}
	ctx = withUsageCapture(ctx, ucap)
	err := runStreamSteps(ctx, lm, ts, req.CWD, msgs, providerOptions, streamStepCallbacks{
		OnRetry: onRetry,
		OnChunk: func(part fantasy.StreamPart) error {
			if part.Type == fantasy.StreamPartTypeToolCall {
				mu.Lock()
				expectedToolCalls++
				mu.Unlock()
			}
			if part.Usage.InputTokens > 0 || part.Usage.OutputTokens > 0 || part.Usage.TotalTokens > 0 || part.Usage.ReasoningTokens > 0 || part.Usage.CacheReadTokens > 0 || part.Usage.CacheCreationTokens > 0 {
				metricMu.Lock()
				providerUsage = true
				metricMu.Unlock()
			}
			return nil
		},
		OnTextDelta: func(_, text string) error {
			metricMu.Lock()
			if first.IsZero() {
				first = time.Now()
			}
			metricMu.Unlock()
			emitStep(session.Event{Type: "delta", Text: text})
			return nil
		},
		OnReasoningStart: func(id string, initial fantasy.ReasoningContent) error {
			part := startReasoning(id)
			if initial.Text != "" {
				part.text = initial.Text
				emitStep(session.Event{Type: "reasoning_delta", Text: initial.Text, Data: raw(map[string]string{"id": part.id})})
			}
			return nil
		},
		OnReasoningDelta: func(id, text string) error {
			part := reasoningParts[id]
			if part == nil {
				part = startReasoning(id)
			}
			part.text += text
			emitStep(session.Event{Type: "reasoning_delta", Text: text, Data: raw(map[string]string{"id": part.id})})
			return nil
		},
		OnReasoningEnd: func(id string, reasoning fantasy.ReasoningContent) error {
			if part := reasoningParts[id]; part != nil {
				if reasoning.Text != "" {
					part.text = reasoning.Text
				}
				finishReasoning(part)
				delete(reasoningParts, id)
			}
			return nil
		},
		OnToolInputStart: func(id, name string) error {
			emitStep(session.Event{Type: "tool_start", Text: name, Data: raw(map[string]string{"id": id, "name": name})})
			return nil
		},
		OnToolCall: func(call fantasy.ToolCallContent) error {
			emitStep(session.Event{Type: "tool_input", Data: raw(map[string]string{"id": call.ToolCallID, "name": call.ToolName, "input": call.Input})})
			mu.Lock()
			seenToolCalls++
			closeNow := stepOpen && seenToolCalls >= expectedToolCalls
			if closeNow {
				stepOpen = false
			}
			mu.Unlock()
			if closeNow {
				curStep := int(stepIndex.Load())
				emitStep(session.Event{
					Type:   "message_end",
					Status: string(session.StatusComplete),
					Data:   mustJSON(map[string]any{"stepIndex": curStep}),
				})
			}
			return nil
		},
		OnToolResult: func(v fantasy.ToolResultContent) error {
			if v.ProviderExecuted {
				mu.Lock()
				providerExecutedTools = append(providerExecutedTools, v.ToolCallID)
				mu.Unlock()
			}
			emitStep(session.Event{Type: "tool_end", Data: mustJSON(v)})
			return nil
		},
		OnStreamFinish: func(u fantasy.Usage, finishReason fantasy.FinishReason, _ fantasy.ProviderMetadata) error {
			if contextMax == 0 && discoverContext != nil {
				contextMax = discoverContext()
				discoverContext = nil
			}
			metricMu.Lock()
			if first.IsZero() {
				first = started
			}
			f := first
			s := started
			metricMu.Unlock()
			decode := time.Since(f).Seconds()
			tps := float64(0)
			if decode > 0 {
				tps = float64(u.OutputTokens) / decode
			}
			metricMu.Lock()
			known := providerUsage
			metricMu.Unlock()
			built := buildUsage(u, ucap, known, f.Sub(s).Milliseconds(), tps, contextMax)
			if decode > 0 && built.OutputKnown {
				built.TPS = float64(built.Output) / decode
			}
			abnormalFinish := finishReason == fantasy.FinishReasonLength ||
				finishReason == fantasy.FinishReasonError ||
				finishReason == fantasy.FinishReasonContentFilter ||
				finishReason == fantasy.FinishReasonUnknown
			mu.Lock()
			hadPrior := !policy.cache.LastRequest.IsZero()
			policy.cache.LastRequest = time.Now()
			if built.InputKnown && built.CacheKnown {
				policy.cache.LastCacheKnown = true
				switch {
				case hadPrior && built.InputTotal >= 4096 && built.CacheRead == 0 && built.CacheWrite == 0:
					policy.cache.LastCacheHit = false
					policy.cache.LowCacheStreak = 0
				case built.CacheWrite > 0:
					policy.cache.LastCacheHit = true
					policy.cache.LowCacheStreak = 0
				case hadPrior && built.InputTotal >= 4096 && built.CacheRead > 0 &&
					(built.CacheRead+built.CacheWrite)*4 < built.InputTotal &&
					built.CacheRead <= policy.cache.LastCacheRead:
					policy.cache.LowCacheStreak++
					if policy.cache.LowCacheStreak >= 2 {
						policy.cache.LastCacheHit = false
					} else {
						policy.cache.LastCacheHit = true
					}
				default:
					policy.cache.LastCacheHit = true
					policy.cache.LowCacheStreak = 0
				}
				policy.cache.LastCacheRead = built.CacheRead
			}
			compaction.lastUsed = built.ContextUsed
			closeNow := stepOpen && (expectedToolCalls == 0 || abnormalFinish)
			if closeNow {
				stepOpen = false
			}
			mu.Unlock()
			emitStep(session.Event{Type: "usage", Data: mustJSON(built)})
			if built.Reasoning > 0 && len(stepReasoningIDs) == 1 {
				emitStep(session.Event{Type: "reasoning_usage", Data: mustJSON(map[string]any{"id": stepReasoningIDs[0], "tokens": built.Reasoning})})
			}
			if closeNow {
				curStep := int(stepIndex.Load())
				emitStep(session.Event{
					Type:   "message_end",
					Status: string(session.StatusComplete),
					Data:   mustJSON(map[string]any{"stepIndex": curStep, "finishReason": string(finishReason)}),
				})
			}
			return nil
		},
		OnStepStart: func(stepNumber int) error {
			stepIndex.Store(int64(stepNumber))
			if resetRetryAttempt != nil {
				resetRetryAttempt()
			}
			mu.Lock()
			stepOpen = true
			expectedToolCalls = 0
			seenToolCalls = 0
			providerExecutedTools = nil
			mu.Unlock()
			stepReasoningIDs = nil
			reasoningParts = make(map[string]*reasoningPart)
			reasoningSeq = 0
			metricMu.Lock()
			started = time.Now()
			first = time.Time{}
			metricMu.Unlock()
			emitStep(session.Event{
				Type:   "message_start",
				Status: string(session.StatusStreaming),
				Data:   mustJSON(map[string]any{"stepIndex": stepNumber}),
			})
			return nil
		},
		PrepareStep: func(stepCtx context.Context, in fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
			mu.Lock()
			steerMessages := steers()
			compaction.window = contextMax
			view, err := compaction.prepare(stepCtx, in.Model, in.Messages, steerMessages, policy, emit)
			if err != nil {
				mu.Unlock()
				return stepCtx, fantasy.PrepareStepResult{}, err
			}
			var summaryToEmit *session.Event
			if compaction.pendingSummary != nil {
				summary := *compaction.pendingSummary
				compaction.pendingSummary = nil
				summarySeq++
				summary.MessageID = fmt.Sprintf("summary:%d", summarySeq)
				summary.Status = string(session.StatusComplete)
				summaryToEmit = &summary
			}
			in.Messages = view
			if proto == "anthropic" {
				in.Messages = markAnthropicPromptCache(in.Messages)
			}
			mu.Unlock()
			if summaryToEmit != nil {
				emit(*summaryToEmit)
			}
			return stepCtx, fantasy.PrepareStepResult{Model: in.Model, Messages: in.Messages}, nil
		},
	})
	for _, part := range reasoningParts {
		finishReasoning(part)
	}
	if err != nil {
		return err
	}
	mu.Lock()
	stillOpen := stepOpen
	stepOpen = false
	mu.Unlock()
	if stillOpen {
		curStep := int(stepIndex.Load())
		emitStep(session.Event{
			Type:   "message_end",
			Status: string(session.StatusComplete),
			Data:   mustJSON(map[string]any{"stepIndex": curStep}),
		})
	}
	return nil
}

func splitModel(id string) (string, string) {
	if i := strings.IndexByte(id, '/'); i > 0 {
		return id[:i], id[i+1:]
	}
	return "", id
}
func raw(v any) json.RawMessage      { b, _ := json.Marshal(v); return b }
func mustJSON(v any) json.RawMessage { return raw(v) }

func contextMessagesDetailed(history []session.Message, prompt string, promptSeq uint64, force bool) ([]fantasy.Message, []uint64, *compactionPreparation, int) {
	msgs, seqs, historyIndex := buildContextMessages(history, prompt, promptSeq)
	if !force || len(history) < 2 || estimateMessagesTokens(msgs) == 0 {
		return msgs, seqs, nil, 0
	}
	start := 0
	previousSummary := ""
	if len(msgs) > 0 {
		if body, ok := compactionSummaryBody(messageText(msgs[0])); ok {
			previousSummary = body
			start = 1
		}
	}
	// Manual compaction retains the current prompt even on short sessions.
	preparation, ok := prepareCompaction(msgs, start, 0, previousSummary)
	if !ok {
		return msgs, seqs, nil, 0
	}
	firstKept := preparation.firstKept
	historyStart := len(history)
	if firstKept >= 0 && firstKept < len(historyIndex) {
		historyStart = historyIndex[firstKept]
	}
	if historyStart > len(history) {
		historyStart = len(history)
	}
	return msgs[firstKept:], seqs[firstKept:], preparation, historyStart
}

// buildContextMessages expands session history into Fantasy's message
// sequence.  historyIndex maps each Fantasy message back to its source history
// entry so a Pi-style cut can be reported as a covered sequence number.
func buildContextMessages(history []session.Message, prompt string, promptSeq uint64) ([]fantasy.Message, []uint64, []int) {
	msgs := make([]fantasy.Message, 0, len(history)+1)
	seqs := make([]uint64, 0, len(history)+1)
	historyIndex := make([]int, 0, len(history)+1)
	for i, m := range history {
		if m.Role == "tool" && m.ToolID != "" && m.ToolName != "" {
			msgs = append(msgs, fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: m.ToolID, ToolName: m.ToolName, Input: m.ToolInput}}})
			var output fantasy.ToolResultOutputContent = fantasy.ToolResultOutputContentText{Text: m.Text}
			if m.ToolError {
				output = fantasy.ToolResultOutputContentError{Error: errors.New(m.Text)}
			}
			msgs = append(msgs, fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: m.ToolID, Output: output}}})
			seqs = append(seqs, m.Seq, m.Seq)
			historyIndex = append(historyIndex, i, i)
			continue
		}
		if m.Summary {
			body, ok := compactionSummaryBody(m.Text)
			if !ok {
				body = strings.TrimSpace(m.Text)
			}
			msgs = append(msgs, fantasy.NewUserMessage(formatCompactionSummary(body)))
			seqs = append(seqs, m.Seq)
			historyIndex = append(historyIndex, i)
			continue
		}
		role := fantasy.MessageRoleUser
		if m.Role == "assistant" {
			role = fantasy.MessageRoleAssistant
		} else if m.Role == "system" {
			role = fantasy.MessageRoleSystem
		}
		parts := []fantasy.MessagePart{fantasy.TextPart{Text: m.Text}}
		if role == fantasy.MessageRoleUser {
			parts = appendImageParts(parts, m.Images)
		}
		msgs = append(msgs, fantasy.Message{Role: role, Content: parts})
		seqs = append(seqs, m.Seq)
		historyIndex = append(historyIndex, i)
	}
	if prompt != "" {
		msgs = append(msgs, fantasy.NewUserMessage(prompt))
		seqs = append(seqs, promptSeq)
		historyIndex = append(historyIndex, len(history))
	}
	return sanitizeTranscriptPrefix(msgs, seqs, historyIndex)
}

// sanitizeTranscriptPrefix repairs transcripts whose first non-system message
// is a tool result or assistant message (e.g. from a bricked checkpoint),
// ensuring Gemini and other strict-adjacency providers always see a user turn first.
func sanitizeTranscriptPrefix(msgs []fantasy.Message, seqs []uint64, historyIndex []int) ([]fantasy.Message, []uint64, []int) {
	for len(msgs) > 0 && msgs[0].Role == fantasy.MessageRoleTool {
		msgs = msgs[1:]
		seqs = seqs[1:]
		historyIndex = historyIndex[1:]
	}
	if len(msgs) > 0 && msgs[0].Role == fantasy.MessageRoleAssistant {
		msgs = append([]fantasy.Message{fantasy.NewUserMessage("[Previous context continued]")}, msgs...)
		seqs = append([]uint64{0}, seqs...)
		historyIndex = append([]int{historyIndex[0]}, historyIndex...)
	}
	return msgs, seqs, historyIndex
}

func appendImageParts(parts []fantasy.MessagePart, images []session.Image) []fantasy.MessagePart {
	for _, image := range images {
		parts = append(parts, fantasy.FilePart{Filename: image.Name, MediaType: image.MediaType, Data: image.Data})
	}
	return parts
}

// CredentialStore is separate from ordinary config/history and writes with
// owner-only permissions. Get is intentionally not exposed by API listings.
type CredentialStore struct {
	mu     sync.Mutex
	path   string
	values map[string]string
	mtime  time.Time
}

func OpenCredentials(root string) (*CredentialStore, error) {
	if root == "" {
		return nil, errors.New("engine: empty credential root")
	}
	p := filepath.Join(root, "credentials.json")
	c := &CredentialStore{path: p, values: map[string]string{}}
	b, e := os.ReadFile(p)
	if os.IsNotExist(e) {
		return c, nil
	}
	if e != nil {
		return nil, e
	}
	if e = json.Unmarshal(b, &c.values); e != nil {
		return nil, e
	}
	if st, e := os.Stat(c.path); e == nil {
		c.mtime = st.ModTime()
	}
	return c, nil
}

// NormalizeAPIKey trims surrounding whitespace and strips any accidental
// "Bearer " prefix so credentials are stored and sent as raw tokens.
func NormalizeAPIKey(key string) string {
	k := strings.TrimSpace(key)
	if len(k) > 7 && strings.EqualFold(k[:7], "Bearer ") {
		k = strings.TrimSpace(k[7:])
	}
	return k
}

// ValidateAPIKey rejects normalized API keys that contain internal whitespace,
// which cannot form valid HTTP Authorization or API-key headers.
func ValidateAPIKey(key string) error {
	if norm := NormalizeAPIKey(key); norm != "" && strings.ContainsAny(norm, " \t\r\n") {
		return errors.New("API key must not contain spaces or line breaks")
	}
	return nil
}

func isAuthHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "authorization", "x-api-key", "x-goog-api-key", "api-key":
		return true
	default:
		return false
	}
}

func sanitizeDefaultHeaders(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" || isAuthHeader(trimmed) {
			continue
		}
		out[trimmed] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hasHeaderKey(headers map[string]string, name string) bool {
	for k := range headers {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func isOpenCodeGo(provider, baseURL string) bool {
	if strings.EqualFold(strings.TrimSpace(provider), "opencode-go") {
		return true
	}
	if baseURL == "" {
		return false
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "opencode.ai") && strings.HasPrefix(u.Path, "/zen/go")
}

func providerEnvVarNames(provider string) []string {
	norm := strings.ToUpper(strings.NewReplacer("-", "_", ".", "_", "/", "_").Replace(strings.TrimSpace(provider)))
	if norm == "" {
		return nil
	}
	names := []string{"RLA_API_KEY_" + norm}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "gemini", "google":
		names = append(names, "GEMINI_API_KEY", "GOOGLE_API_KEY")
	default:
		names = append(names, norm+"_API_KEY")
	}
	return names
}

func (c *CredentialStore) Set(provider, key string) error {
	if strings.TrimSpace(provider) == "" {
		return errors.New("engine: empty provider")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[provider] = NormalizeAPIKey(key)
	return c.save()
}
func (c *CredentialStore) Delete(provider string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.values, provider)
	return c.save()
}
func (c *CredentialStore) Secret(provider string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reloadLocked()
	if v, ok := c.values[provider]; ok {
		if norm := NormalizeAPIKey(v); norm != "" {
			return norm, true
		}
	} else {
		for k, v := range c.values {
			if strings.EqualFold(k, provider) {
				if norm := NormalizeAPIKey(v); norm != "" {
					return norm, true
				}
			}
		}
	}
	// Environment credentials are an opt-in escape hatch for ephemeral
	// deployments; they are read but never persisted or listed.
	for _, name := range providerEnvVarNames(provider) {
		if norm := NormalizeAPIKey(os.Getenv(name)); norm != "" {
			return norm, true
		}
	}
	return "", false
}
func (c *CredentialStore) Providers() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reloadLocked()
	out := make([]string, 0, len(c.values))
	for p := range c.values {
		out = append(out, p)
	}
	return out
}
func (c *CredentialStore) save() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0700); err != nil {
		return err
	}
	b, e := json.Marshal(c.values)
	if e != nil {
		return e
	}
	tmp := c.path + ".tmp"
	if e = os.WriteFile(tmp, b, 0600); e != nil {
		return e
	}
	if e = os.Rename(tmp, c.path); e != nil {
		return e
	}
	if st, e2 := os.Stat(c.path); e2 == nil {
		c.mtime = st.ModTime()
	}
	return nil
}
func (c *CredentialStore) reloadLocked() {
	st, e := os.Stat(c.path)
	if e != nil || !st.ModTime().After(c.mtime) {
		return
	}
	b, e := os.ReadFile(c.path)
	if e != nil {
		return
	}
	var v map[string]string
	if json.Unmarshal(b, &v) == nil {
		c.values = v
		c.mtime = st.ModTime()
	}
}
