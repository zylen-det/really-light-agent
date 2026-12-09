package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// llama.cpp reports, in GET /props -> chat_template_caps, the reasoning
// effort levels the loaded model's chat template actually renders
// (reasoning_effort_levels). Reasoning effort is a property of the model's
// chat template, not of the wire protocol, so the TUI and webui menus must
// offer only those levels; anything else is rejected by llama-server with
// HTTP 400. Servers without the probe (older builds) report nothing, and we
// keep the static fallback in that case.

const (
	// effortLevelsTTL is how long a successful probe result is reused.
	effortLevelsTTL = 2 * time.Minute
	// effortLevelsMissTTL is how long a failed/empty probe result is reused,
	// so a cold or older server is not re-probed on every dialog open.
	effortLevelsMissTTL = 15 * time.Second
	// effortLevelsProbeTimeout bounds a single /props request.
	effortLevelsProbeTimeout = 2 * time.Second
)

type effortLevelsEntry struct {
	levels []string
	ok     bool
	at     time.Time
}

var effortLevelsCache sync.Map // "<base>|<model>" -> effortLevelsEntry

// CachedReasoningEffortLevels returns the reasoning effort levels a
// llama.cpp-style server reports for a model via /props. The probe uses
// autoload=false and never loads a model: when the model is not loaded yet
// (or the server predates chat_template_caps) it reports nothing and the
// caller falls back to the static default list. Successful results are
// cached for effortLevelsTTL; misses for effortLevelsMissTTL.
func CachedReasoningEffortLevels(parent context.Context, base, model, apiKey string) ([]string, bool) {
	if strings.TrimSpace(base) == "" || strings.TrimSpace(model) == "" {
		return nil, false
	}
	key := base + "|" + model
	now := time.Now()
	if v, ok := effortLevelsCache.Load(key); ok {
		e := v.(effortLevelsEntry)
		ttl := effortLevelsTTL
		if !e.ok {
			ttl = effortLevelsMissTTL
		}
		if now.Sub(e.at) < ttl {
			return append([]string(nil), e.levels...), e.ok
		}
	}
	levels, ok := fetchReasoningEffortLevels(parent, base, model, apiKey)
	effortLevelsCache.Store(key, effortLevelsEntry{levels: levels, ok: ok, at: now})
	return append([]string(nil), levels...), ok
}

func fetchReasoningEffortLevels(parent context.Context, base, model, apiKey string) ([]string, bool) {
	u, err := url.Parse(base)
	if err != nil || validateEndpoint(base) != nil {
		return nil, false
	}
	props := *u
	props.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1") + "/props"
	q := url.Values{"model": {model}, "autoload": {"false"}}
	props.RawQuery = q.Encode()
	ctx, cancel := context.WithTimeout(parent, effortLevelsProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, props.String(), nil)
	if err != nil {
		return nil, false
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var payload struct {
		ChatTemplateCaps struct {
			ReasoningEffortLevels []string `json:"reasoning_effort_levels"`
		} `json:"chat_template_caps"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, false
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(payload.ChatTemplateCaps.ReasoningEffortLevels))
	for _, level := range payload.ChatTemplateCaps.ReasoningEffortLevels {
		level = strings.ToLower(strings.TrimSpace(level))
		if level == "" || seen[level] {
			continue
		}
		seen[level] = true
		out = append(out, level)
	}
	return out, len(out) > 0
}

// isLlamaCppServer reports whether a provider family or wire protocol
// identifies a llama.cpp backend, the one backend that reports
// chat_template_caps.reasoning_effort_levels.
func isLlamaCppServer(provider, protocol string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "llamacpp", "llama.cpp":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "llamacpp", "llama.cpp":
		return true
	}
	return false
}