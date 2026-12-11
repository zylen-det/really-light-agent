// Package engine adapts Fantasy's streaming agent to the session Runner API.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"charm.land/catwalk/v3/pkg/embedded"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"really-light-agent/internal/session"
)

type revisionState struct {
	mu       sync.RWMutex
	messages []fantasy.Message
	cwd      string
}

func newRevisionState(messages []fantasy.Message, cwd string) *revisionState {
	r := &revisionState{cwd: cwd}
	r.Set(messages)
	return r
}
func (r *revisionState) Set(m []fantasy.Message) {
	r.mu.Lock()
	r.messages = append([]fantasy.Message(nil), m...)
	r.mu.Unlock()
}
func (r *revisionState) Read(path, revision string, start, end int) bool {
	if path == "" || revision == "" || start < 1 || end < start {
		return false
	}
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(r.cwd, full)
	}
	b, e := os.ReadFile(full)
	if e != nil {
		return false
	}
	h := sha256.Sum256(b)
	if hex.EncodeToString(h[:8]) != revision {
		return false
	}
	lineCount := len(strings.Split(string(b), "\n"))
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := map[string]bool{}
	matched := false
	for _, m := range r.messages {
		for _, p := range m.Content {
			if c, ok := p.(fantasy.ToolCallPart); ok {
				if c.ToolName != "read" {
					continue
				}
				var in struct {
					Path, Revision string
					Start, End     int
					ByteOffset     *int64 `json:"byte_offset"`
				}
				if json.Unmarshal([]byte(c.Input), &in) == nil && in.ByteOffset == nil && in.Path == path && in.Revision == revision {
					if in.Start < 1 {
						in.Start = 1
					}
					if in.End <= 0 || in.End > lineCount {
						in.End = lineCount
					}
					if in.Start != start || in.End != end {
						continue
					}
					ids[c.ToolCallID] = true
				}
			}
		}
	}
	for _, m := range r.messages {
		for _, p := range m.Content {
			if x, ok := p.(fantasy.ToolResultPart); ok && ids[x.ToolCallID] {
				if t, ok := x.Output.(fantasy.ToolResultOutputContentText); ok && !strings.HasPrefix(t.Text, "[Output truncated - ~") && !strings.Contains(t.Text, "[output truncated;") {
					matched = true
				}
			}
		}
	}
	if !matched {
		return false
	}
	return true
}

// Usage is deliberately provider-neutral and is safe to expose in events.
type Usage struct {
	Input          int64   `json:"input,omitempty"`
	Output         int64   `json:"output,omitempty"`
	Total          int64   `json:"total,omitempty"`
	Reasoning      int64   `json:"reasoning,omitempty"`
	CacheRead      int64   `json:"cache_read,omitempty"`
	CacheWrite     int64   `json:"cache_write,omitempty"`
	TTFTMS         int64   `json:"ttft_ms,omitempty"`
	TPS            float64 `json:"tps,omitempty"`
	ContextUsed    int64   `json:"context_used,omitempty"`
	ContextMax     int64   `json:"context_max,omitempty"`
	InputKnown     bool    `json:"input_known"`
	OutputKnown    bool    `json:"output_known"`
	ReasoningKnown bool    `json:"reasoning_known"`
	CacheKnown     bool    `json:"cache_known"`
}

// ModelFactory constructs a model lazily. Implementations should read the
// credential store only while constructing the model; secrets never enter an
// event or catalog response.
type ModelFactory func(context.Context, ModelConfig) (fantasy.LanguageModel, error)

// ModelConfig identifies a model and its non-secret connection settings.
type ModelConfig struct{ Provider, Model, BaseURL, Protocol, Reasoning string }

// ProviderConfig is non-secret provider metadata. API keys are held by
// CredentialStore and are never embedded here or returned by ListProviders.
type ProviderConfig struct {
	ID        string      `json:"id"`
	Name      string      `json:"name,omitempty"`
	Protocol  string      `json:"protocol"`
	BaseURL   string      `json:"base_url,omitempty"`
	Models    []ModelInfo `json:"models,omitempty"`
	Connected bool        `json:"connected,omitempty"`
}
type ModelInfo struct {
	ID               string   `json:"id"`
	ContextWindow    int64    `json:"context_window,omitempty"`
	MaxOutput        int64    `json:"max_output,omitempty"`
	Reasoning        bool     `json:"reasoning,omitempty"`
	ReasoningOptions []string `json:"reasoning_options,omitempty"`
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

// Refresh explicitly refreshes the offline embedded Catwalk metadata. Existing
// provider entries are treated as user overrides and are never overwritten.
// It performs no network access; a future network refresh can be layered by a
// caller after validating and merging its data through Add.
func (c *Catalog) Refresh(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	c.reload()
	c.mu.Lock()
	defer c.mu.Unlock()
	added := 0
	for _, p := range EmbeddedProviders() {
		if _, ok := c.providers[p.ID]; !ok {
			c.providers[p.ID] = p
			added++
		}
	}
	if added > 0 {
		if err := c.saveLocked(); err != nil {
			return added, err
		}
	}
	return added, nil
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
		if resolved == p.BaseURL {
			continue
		}
		p.BaseURL = resolved
		c.providers[id] = p
		changed = true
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
		pc := ProviderConfig{ID: string(p.ID), Name: p.Name, Protocol: string(p.Type), BaseURL: resolveProviderEndpoint(string(p.ID), p.APIEndpoint)}
		for _, m := range p.Models {
			pc.Models = append(pc.Models, ModelInfo{ID: m.ID, ContextWindow: m.ContextWindow, MaxOutput: m.DefaultMaxTokens, Reasoning: m.CanReason(), ReasoningOptions: m.ReasoningEffortLevels()})
		}
		out = append(out, pc)
	}
	return out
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
	protocol := reasoningProtocol(provider, cp.Protocol)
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

func reasoningProtocol(provider, protocol string) string {
	switch strings.ToLower(protocol) {
	case "openai-compatible", "completions":
		return "openai-compatible"
	case "llamacpp", "llama.cpp":
		return "llamacpp"
	}
	switch strings.ToLower(provider) {
	case "codex", "openai", "anthropic", "openai-compatible", "llamacpp", "llama.cpp":
		return strings.ToLower(provider)
	}
	return ""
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

type Config struct {
	Factory         ModelFactory
	Tools           ToolFactory
	MaxHistoryChars int
	Credentials     *CredentialStore
	Catalog         *Catalog
	// SkillLookup resolves @skill references in prompts to SKILL.md content.
	// Unknown or disabled skills report false and are left untouched.
	SkillLookup func(name string) (string, bool)
}

type Runner struct {
	factory     ModelFactory
	tools       ToolFactory
	maxHistory  int
	catalog     *Catalog
	credentials *CredentialStore
	skills      func(name string) (string, bool)
	root        string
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
	return &Runner{factory: cfg.Factory, tools: cfg.Tools, maxHistory: max, catalog: cfg.Catalog, credentials: cfg.Credentials, skills: cfg.SkillLookup, root: root}
}

// DefaultFactory lazily creates Fantasy providers. A missing key is allowed
// for local OpenAI-compatible endpoints; hosted providers fail with a safe,
// provider-only error and never include the credential value. OAuth is not
// fabricated here: the pinned Fantasy provider constructors expose API-key
// options, not a generic OAuth exchange or refresh contract. Provider-specific
// OAuth should be added only when its official client flow is wired separately.
func DefaultFactory(creds *CredentialStore, catalog *Catalog) ModelFactory {
	client := sharedHTTPClient()
	return func(ctx context.Context, cfg ModelConfig) (fantasy.LanguageModel, error) {
		if strings.EqualFold(cfg.Provider, "codex") {
			return newCodexModel(ctx, cfg.Model)
		}
		key := ""
		if creds != nil {
			key, _ = creds.Secret(cfg.Provider)
		}
		base := cfg.BaseURL
		protocol := strings.ToLower(cfg.Protocol)
		if catalog != nil {
			if cp, ok := catalog.Get(cfg.Provider); ok {
				if base == "" {
					base = cp.BaseURL
				}
				if protocol == "" {
					protocol = strings.ToLower(cp.Protocol)
				}
			}
		}
		if base != "" {
			if err := validateEndpoint(base); err != nil {
				return nil, err
			}
		}
		p := strings.ToLower(cfg.Provider)
		if protocol == "openai-compatible" || protocol == "completions" {
			p = "openai-compatible"
		}
		var provider fantasy.Provider
		var err error
		switch p {
		case "openai-compatible", "llamacpp", "llama.cpp":
			opts := []openaicompat.Option{openaicompat.WithAPIKey(key), openaicompat.WithHTTPClient(client)}
			if base != "" {
				opts = append(opts, openaicompat.WithBaseURL(base))
			}
			provider, err = openaicompat.New(opts...)
		case "openai", "":
			opts := []openai.Option{openai.WithAPIKey(key), openai.WithHTTPClient(client)}
			if base != "" {
				opts = append(opts, openai.WithBaseURL(base))
			}
			provider, err = openai.New(opts...)
		case "anthropic":
			opts := []anthropic.Option{anthropic.WithAPIKey(key), anthropic.WithHTTPClient(client)}
			if base != "" {
				opts = append(opts, anthropic.WithBaseURL(base))
			}
			provider, err = anthropic.New(opts...)
		case "google", "gemini":
			opts := []google.Option{google.WithGeminiAPIKey(key), google.WithHTTPClient(client)}
			if base != "" {
				opts = append(opts, google.WithBaseURL(base))
			}
			provider, err = google.New(opts...)
		default:
			return nil, fmt.Errorf("engine: unsupported provider %q", cfg.Provider)
		}
		if err != nil {
			return nil, fmt.Errorf("engine: initialize %s provider: %w", cfg.Provider, err)
		}
		if provider == nil {
			return nil, errors.New("engine: provider initialization failed")
		}
		lm, err := provider.LanguageModel(ctx, cfg.Model)
		if err != nil {
			return nil, fmt.Errorf("engine: initialize %s model: %w", cfg.Provider, err)
		}
		return lm, nil
	}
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

func sharedHTTPClient() *http.Client {
	return &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) == 0 {
			return nil
		}
		prev := via[len(via)-1].URL
		if req.URL.Scheme != prev.Scheme || req.URL.Host != prev.Host {
			return http.ErrUseLastResponse
		}
		return nil
	}}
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
		return errors.New("engine: no model selected; connect a provider and select a model")
	}
	provider, modelName := splitModel(modelID)
	lm, err := r.factory(ctx, ModelConfig{Provider: provider, Model: modelName, Reasoning: req.Reasoning})
	if err != nil {
		return fmt.Errorf("engine: create model: %w", err)
	}
	maxChars := r.maxHistory
	contextMax := int64(0)
	maxOutput := int64(0)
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
					break
				}
			}
		}
	}
	var discoverContext func() int64
	if contextMax == 0 && providerConfig.BaseURL != "" && (protocol == "openai-compatible" || protocol == "llamacpp" || protocol == "llama.cpp") {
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
	providerOptions := reasoningProviderOptions(reasoningProtocol(provider, protocol), req.Reasoning)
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
	if contextMax > 0 {
		budget := contextInputBudget(contextMax, maxOutput) * 4
		if budget > 0 && (maxChars <= 0 || budget < int64(maxChars)) {
			maxChars = int(budget)
		}
	}
	if maxChars <= 0 {
		maxChars = 120000
	}
	// Expand @skill references (inserted by the TUI composer's "@" picker)
	// into the model-facing prompt. The persisted transcript keeps the short
	// @name token; only the model view carries the full skill body.
	prompt := req.Prompt
	if r.skills != nil && strings.Contains(prompt, "@") {
		prompt = expandSkillRefs(prompt, r.skills)
	}
	msgs, msgSeqs, compacted, summary, preparation, start := contextMessagesDetailed(req.History, prompt, req.PromptSeq, maxChars, req.ForceCompact)
	if len(req.Images) > 0 {
		if req.Prompt == "" {
			msgs = append(msgs, fantasy.Message{Role: fantasy.MessageRoleUser})
			msgSeqs = append(msgSeqs, req.PromptSeq)
		}
		msgs[len(msgs)-1].Content = appendImageParts(msgs[len(msgs)-1].Content, req.Images)
	}
	digest := ""
	if preparation != nil {
		digest = summaryDigest(preparation.material())
	}
	revisions := newRevisionState(msgs, req.CWD)
	if req.ReadRevision == nil {
		req.ReadRevision = revisions.Read
	}
	if compacted {
		newSummary := false
		if persisted := persistedSummary(req.History, digest); persisted != "" {
			summary = persisted
		} else {
			newSummary = true
			emit(session.Event{Type: "status", Text: "Compacting context…"})
			generated, e := generateCompactionSummary(ctx, lm, preparation)
			if e != nil {
				return fmt.Errorf("engine: compact context: %w", e)
			}
			summary = generated
		}
		// Keep the durable event separate from the model view, then include the
		// resolved digest in the compacted prompt.  The original history remains
		// untouched while the model still receives the decisions from the
		// omitted prefix on every subsequent step.
		summaryText := "[context-summary digest=" + digest + "] " + summary
		if newSummary {
			var covered uint64
			if start > 0 {
				covered = req.History[start-1].Seq
			}
			emit(session.Event{Type: "summary", Text: summaryText, Data: mustJSON(map[string]uint64{"covered_seq": covered})})
		}
		msgs = append([]fantasy.Message{{Role: fantasy.MessageRoleSystem, Content: []fantasy.MessagePart{fantasy.TextPart{Text: summaryText}}}}, msgs...)
		msgSeqs = append([]uint64{0}, msgSeqs...)
	}
	// Inject system context (global system.md + project AGENT.md) as a leading
	// system message. Placed after compaction so instructions come first.
	if sys := systemContext(r.root, req.CWD); sys != "" {
		sysMsg := fantasy.Message{Role: fantasy.MessageRoleSystem, Content: []fantasy.MessagePart{fantasy.TextPart{Text: sys}}}
		msgs = append([]fantasy.Message{sysMsg}, msgs...)
		msgSeqs = append([]uint64{0}, msgSeqs...)
	}
	if r.tools != nil {
		ts, e := r.tools(ctx, req)
		if e != nil {
			return e
		}
		agent := fantasy.NewAgent(lm, fantasy.WithTools(ts...))
		return r.stream(ctx, agent, req, msgs, msgSeqs, contextMax, maxOutput, providerOptions, revisions, discoverContext, emit)
	}
	return r.stream(ctx, fantasy.NewAgent(lm), req, msgs, msgSeqs, contextMax, maxOutput, providerOptions, revisions, discoverContext, emit)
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
	default:
		return nil
	}
}

func (r *Runner) stream(ctx context.Context, agent fantasy.Agent, req session.Request, msgs []fantasy.Message, msgSeqs []uint64, contextMax, maxOutput int64, providerOptions fantasy.ProviderOptions, revisions *revisionState, discoverContext func() int64, emit func(session.Event)) error {
	var mu sync.Mutex
	var metricMu sync.Mutex
	started := time.Now()
	var first time.Time
	var steerHistory []fantasy.Message
	providerUsage := false
	compaction := &stepCompaction{initialSeqs: msgSeqs}
	type reasoningPart struct {
		id, text string
		started  time.Time
	}
	reasoningParts := make(map[string]*reasoningPart)
	reasoningSeq := 0
	var stepReasoningIDs []string
	startReasoning := func(id string) *reasoningPart {
		reasoningSeq++
		part := &reasoningPart{id: fmt.Sprint(reasoningSeq), started: time.Now().UTC()}
		reasoningParts[id] = part
		stepReasoningIDs = append(stepReasoningIDs, part.id)
		emit(session.Event{Type: "reasoning_start", Timestamp: &part.started, Data: raw(map[string]string{"id": part.id})})
		return part
	}
	finishReasoning := func(part *reasoningPart) {
		ended := time.Now().UTC()
		emit(session.Event{Type: "reasoning_end", Text: part.text, Timestamp: &ended, Data: mustJSON(map[string]any{"id": part.id, "startedAt": part.started, "endedAt": ended})})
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
	result, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Messages:        msgs,
		ProviderOptions: providerOptions,
		OnChunk: func(part fantasy.StreamPart) error {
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
			emit(session.Event{Type: "delta", Text: text})
			return nil
		},
		OnReasoningStart: func(id string, initial fantasy.ReasoningContent) error {
			part := startReasoning(id)
			if initial.Text != "" {
				part.text = initial.Text
				emit(session.Event{Type: "reasoning_delta", Text: initial.Text, Data: raw(map[string]string{"id": part.id})})
			}
			return nil
		},
		OnReasoningDelta: func(id, text string) error {
			part := reasoningParts[id]
			if part == nil {
				part = startReasoning(id)
			}
			part.text += text
			emit(session.Event{Type: "reasoning_delta", Text: text, Data: raw(map[string]string{"id": part.id})})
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
			emit(session.Event{Type: "tool_start", Text: name, Data: raw(map[string]string{"id": id, "name": name})})
			return nil
		},
		OnToolCall: func(call fantasy.ToolCallContent) error {
			emit(session.Event{Type: "tool_input", Data: raw(map[string]string{"id": call.ToolCallID, "name": call.ToolName, "input": call.Input})})
			return nil
		},
		OnToolResult: func(v fantasy.ToolResultContent) error {
			emit(session.Event{Type: "tool_end", Data: mustJSON(v)})
			return nil
		},
		OnStreamFinish: func(u fantasy.Usage, _ fantasy.FinishReason, _ fantasy.ProviderMetadata) error {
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
			mu.Lock()
			compaction.lastUsed = u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens
			mu.Unlock()
			emit(session.Event{Type: "usage", Data: mustJSON(Usage{Input: u.InputTokens, Output: u.OutputTokens, Total: u.TotalTokens, Reasoning: u.ReasoningTokens, CacheRead: u.CacheReadTokens, CacheWrite: u.CacheCreationTokens, TTFTMS: f.Sub(s).Milliseconds(), TPS: tps, ContextUsed: u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens, ContextMax: contextMax, InputKnown: known && (u.InputTokens > 0 || u.CacheReadTokens > 0 || u.CacheCreationTokens > 0), OutputKnown: known && u.OutputTokens > 0, ReasoningKnown: known && u.ReasoningTokens > 0, CacheKnown: known && (u.CacheReadTokens > 0 || u.CacheCreationTokens > 0)})})
			if u.ReasoningTokens > 0 && len(stepReasoningIDs) == 1 {
				emit(session.Event{Type: "reasoning_usage", Data: mustJSON(map[string]any{"id": stepReasoningIDs[0], "tokens": u.ReasoningTokens})})
			}
			return nil
		},
		OnStepStart: func(int) error {
			stepReasoningIDs = nil
			metricMu.Lock()
			started = time.Now()
			first = time.Time{}
			metricMu.Unlock()
			return nil
		},
		PrepareStep: func(stepCtx context.Context, in fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
			mu.Lock()
			defer mu.Unlock()
			steerMessages := steers()
			view := compaction.view(in.Messages)
			view = pruneMessages(view, contextMax, maxOutput)
			view = append(view, steerMessages...)
			if compaction.needsCompaction(view, contextMax, maxOutput) {
				compacted, err := compaction.compact(stepCtx, in.Model, in.Messages, emit)
				if err != nil {
					return stepCtx, fantasy.PrepareStepResult{}, err
				}
				if !compacted {
					return stepCtx, fantasy.PrepareStepResult{}, errors.New("context is nearly full and no earlier messages can be compacted")
				}
				view = compaction.view(in.Messages)
				view = pruneMessages(view, contextMax, maxOutput)
				view = append(view, steerMessages...)
			}
			compaction.lastSize = estimateMessagesTokens(view)
			in.Messages = view
			revisions.Set(in.Messages)
			return stepCtx, fantasy.PrepareStepResult{Model: in.Model, Messages: in.Messages}, nil
		},
	})
	for _, part := range reasoningParts {
		finishReasoning(part)
	}
	if err != nil {
		return err
	}
	_ = result
	return nil
}

// pruneMessages preserves message and tool-result structure while replacing
// only verbose, old text. It stays inactive well below the context budget to
// protect stable cache prefixes.
func pruneMessages(msgs []fantasy.Message, contextWindow, maxOutput int64) []fantasy.Message {
	if contextWindow <= 0 {
		return msgs
	}
	limit := contextWindow * 4
	reserve := maxOutput * 4
	if reserve <= 0 {
		reserve = 16000
	}
	threshold := limit - reserve
	if threshold <= 0 {
		return msgs
	}
	total := messageChars(msgs)
	if int64(total) < threshold*80/100 {
		return msgs
	}
	// Approximate OMP's 40k-token protected tail, 50-token minimum result,
	// and 20k-token minimum savings using bytes as a conservative heuristic.
	type candidate struct{ message, part, size int }
	var candidates []candidate
	protected, savings := 0, 0
	protectedCalls := map[string]bool{}
	for _, message := range msgs {
		for _, part := range message.Content {
			if call, ok := part.(fantasy.ToolCallPart); ok {
				var input struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal([]byte(call.Input), &input)
				if call.ToolName == "skill" || (call.ToolName == "read" && (strings.HasPrefix(input.Path, "skill://") || strings.HasPrefix(input.Path, "xd://skills/"))) {
					protectedCalls[call.ToolCallID] = true
				}
			}
		}
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		for j := len(msgs[i].Content) - 1; j >= 0; j-- {
			t, ok := msgs[i].Content[j].(fantasy.ToolResultPart)
			if !ok {
				continue
			}
			value, ok := t.Output.(fantasy.ToolResultOutputContentText)
			if !ok || strings.HasPrefix(value.Text, "[Output truncated - ~") {
				continue
			}
			size := len(value.Text)
			if protected < 160000 {
				protected += size
				continue
			}
			if size < 200 || protectedCalls[t.ToolCallID] {
				continue
			}
			candidates = append(candidates, candidate{i, j, size})
			savings += size - 40
		}
	}
	if savings < 80000 {
		return msgs
	}
	out := append([]fantasy.Message(nil), msgs...)
	cloned := make(map[int]bool)
	for _, c := range candidates {
		if !cloned[c.message] {
			out[c.message].Content = append([]fantasy.MessagePart(nil), out[c.message].Content...)
			cloned[c.message] = true
		}
		t := out[c.message].Content[c.part].(fantasy.ToolResultPart)
		t.Output = fantasy.ToolResultOutputContentText{Text: fmt.Sprintf("[Output truncated - ~%d tokens]", (c.size+3)/4)}
		out[c.message].Content[c.part] = t
	}
	return out
}
func messageChars(msgs []fantasy.Message) int {
	n := 0
	for _, m := range msgs {
		for _, p := range m.Content {
			if t, ok := p.(fantasy.TextPart); ok {
				n += len(t.Text)
			}
			if c, ok := p.(fantasy.ToolCallPart); ok {
				n += len(c.ToolName) + len(c.Input)
			}
			if t, ok := p.(fantasy.ToolResultPart); ok {
				if x, ok := t.Output.(fantasy.ToolResultOutputContentText); ok {
					n += len(x.Text)
				}
			}
		}
	}
	return n
}

func splitModel(id string) (string, string) {
	if i := strings.IndexByte(id, '/'); i > 0 {
		return id[:i], id[i+1:]
	}
	return "", id
}
func raw(v any) json.RawMessage      { b, _ := json.Marshal(v); return b }
func mustJSON(v any) json.RawMessage { return raw(v) }

func contextMessages(history []session.Message, prompt string, limit int, force bool) ([]fantasy.Message, bool, string, string) {
	msgs, _, compacted, summary, preparation, _ := contextMessagesDetailed(history, prompt, 0, limit, force)
	dropped := ""
	if preparation != nil {
		dropped = preparation.material()
	}
	return msgs, compacted, summary, dropped
}

func contextMessagesDetailed(history []session.Message, prompt string, promptSeq uint64, limit int, force bool) ([]fantasy.Message, []uint64, bool, string, *compactionPreparation, int) {
	msgs, seqs, historyIndex := buildContextMessages(history, prompt, promptSeq)
	tokens := estimateMessagesTokens(msgs)
	// A forced compaction should do useful work whenever there is a prior
	// message that can be dropped. The old >2 guard made /compact a no-op after
	// the first completed exchange (history then has exactly two messages).
	compacted := tokens*4 > int64(limit) || (force && len(history) > 1 && tokens > 0)
	if !compacted {
		return msgs, seqs, false, "", nil, 0
	}
	start := 0
	previousSummary := ""
	if len(msgs) > 0 && msgs[0].Role == fantasy.MessageRoleSystem {
		if body, ok := contextSummaryBody(messageText(msgs[0])); ok {
			previousSummary = body
			start = 1
		}
	}
	keepRecent := defaultCompactionKeepRecentTokens
	if force {
		// /compact should make progress even on a short session. Pi's manual
		// compaction refuses when keepRecentTokens covers the whole session.
		keepRecent = 0
	}
	preparation, ok := prepareCompaction(msgs, start, keepRecent, previousSummary)
	if !ok {
		return msgs, seqs, false, "", nil, 0
	}
	firstKept := preparation.firstKept
	historyStart := len(history)
	if firstKept >= 0 && firstKept < len(historyIndex) {
		historyStart = historyIndex[firstKept]
	}
	if historyStart > len(history) {
		historyStart = len(history)
	}
	summary := fmt.Sprintf("Earlier conversation context omitted; %d recent messages retained (summary unavailable).", len(history)-historyStart)
	return msgs[firstKept:], seqs[firstKept:], true, summary, preparation, historyStart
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
func (c *CredentialStore) Set(provider, key string) error {
	if strings.TrimSpace(provider) == "" {
		return errors.New("engine: empty provider")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[provider] = key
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
	v, ok := c.values[provider]
	if !ok {
		// Environment credentials are an opt-in escape hatch for ephemeral
		// deployments; they are read but never persisted or listed.
		name := "RLA_API_KEY_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_", "/", "_").Replace(provider))
		v = os.Getenv(name)
		ok = v != ""
	}
	return v, ok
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
