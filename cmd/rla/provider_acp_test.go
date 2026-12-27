package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
	"really-light-agent/internal/tui"
	"strings"
	"testing"
)

func TestProviderAddAndCredentialRevoke(t *testing.T) {
	root := t.TempDir()
	cat, e := engine.OpenCatalog(root)
	if e != nil {
		t.Fatal(e)
	}
	creds, e := engine.OpenCredentials(root)
	if e != nil {
		t.Fatal(e)
	}
	p := &providerExtension{catalog: cat, creds: creds}
	_, e = p.Handle(context.Background(), acp.Request{Method: "rla/provider/add", Params: json.RawMessage(`{"id":"x","apiKey":"secret"}`)})
	if e != nil {
		t.Fatal(e)
	}
	if e = creds.Set("x", "secret"); e != nil {
		t.Fatal(e)
	}
	_, e = p.Handle(context.Background(), acp.Request{Method: "rla/provider/remove", Params: json.RawMessage(`{"id":"x"}`)})
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := creds.Secret("x"); ok {
		t.Fatal("credential not revoked")
	}
}

func TestProviderConnectListsModelsAndStoresCredential(t *testing.T) {
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("models path=%q", r.URL.Path)
		}
		gotKey = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"alpha"},{"id":"beta"},{"id":"alpha"}]}`))
	}))
	defer srv.Close()
	root := t.TempDir()
	cat, e := engine.OpenCatalog(root)
	if e != nil {
		t.Fatal(e)
	}
	creds, e := engine.OpenCredentials(root)
	if e != nil {
		t.Fatal(e)
	}
	p := &providerExtension{catalog: cat, creds: creds}
	params, _ := json.Marshal(map[string]string{
		"id":       "local",
		"protocol": "openai-compatible",
		"baseURL":  srv.URL + "/v1",
		"apiKey":   "secret",
	})
	v, e := p.Handle(context.Background(), acp.Request{Method: "rla/provider/connect", Params: params})
	if e != nil {
		t.Fatal(e)
	}
	result, ok := v.(map[string]any)
	if !ok || gotKey != "Bearer secret" {
		t.Fatalf("connect result=%#v auth=%q", v, gotKey)
	}
	models, ok := result["models"].([]string)
	if !ok || len(models) != 2 || models[0] != "alpha" || models[1] != "beta" {
		t.Fatalf("models=%#v", result["models"])
	}
	stored, ok := cat.Get("local")
	if !ok || len(stored.Models) != 2 {
		t.Fatalf("stored provider=%+v", stored)
	}
	if key, ok := creds.Secret("local"); !ok || key != "secret" {
		t.Fatal("provider credential was not stored")
	}
	v, e = p.Handle(context.Background(), acp.Request{Method: "rla/provider/models"})
	if e != nil {
		t.Fatal(e)
	}
	allModels := v.(map[string]any)["models"].([]string)
	found := false
	for _, model := range allModels {
		if model == "local/alpha" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("catalog model IDs=%v", allModels)
	}
}

func TestProviderConnectRPCRoute(t *testing.T) {
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("models path=%q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"rpc-model"}]}`))
	}))
	defer modelServer.Close()

	root := t.TempDir()
	m, e := session.New(root, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	cat, e := engine.OpenCatalog(root)
	if e != nil {
		t.Fatal(e)
	}
	creds, e := engine.OpenCredentials(root)
	if e != nil {
		t.Fatal(e)
	}
	h := acp.NewHandler(m, &providerExtension{catalog: cat, creds: creds})
	acpServer := httptest.NewServer(acp.NewServer(h, acp.Auth{}))
	defer acpServer.Close()

	x, e := newRPCClient(context.Background(), "ws"+strings.TrimPrefix(acpServer.URL, "http"), "")
	if e != nil {
		t.Fatal(e)
	}
	defer x.Disconnect(context.Background())
	models, e := x.ProviderConnect(context.Background(), tui.ProviderConfig{
		ID:       "rpc-provider",
		Protocol: "openai-compatible",
		BaseURL:  modelServer.URL + "/v1",
		APIKey:   "rpc-secret",
	})
	if e != nil {
		t.Fatal(e)
	}
	if len(models) != 1 || models[0] != "rpc-model" {
		t.Fatalf("models=%v", models)
	}

	// Connecting a built-in provider against a fake discovery endpoint that
	// returns extra/non-chat models must keep the embedded Catwalk model list,
	// while still validating auth (HTTP 401 rejects the connect).
	embeddedGemini, ok := engine.EmbeddedProvider("gemini")
	if !ok || len(embeddedGemini.Models) == 0 {
		t.Fatal("gemini missing from embedded catalog")
	}
	fakeGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") == "bad-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"models/tts-non-chat"},{"name":"models/lyria-extra"}]}`))
	}))
	defer fakeGemini.Close()
	if _, e = x.ProviderConnect(context.Background(), tui.ProviderConfig{
		ID:       "gemini",
		Protocol: "google",
		BaseURL:  fakeGemini.URL + "/v1beta",
		APIKey:   "bad-key",
	}); e == nil {
		t.Fatal("expected bad-key auth check to fail")
	}
	gemModels, e := x.ProviderConnect(context.Background(), tui.ProviderConfig{
		ID:       "gemini",
		Protocol: "google",
		BaseURL:  fakeGemini.URL + "/v1beta",
		APIKey:   "good-key",
	})
	if e != nil {
		t.Fatal(e)
	}
	if len(gemModels) != len(embeddedGemini.Models) {
		t.Fatalf("gemini models len=%d, want %d", len(gemModels), len(embeddedGemini.Models))
	}
	storedGemini, ok := cat.Get("gemini")
	if !ok || !storedGemini.Connected || len(storedGemini.Models) != len(embeddedGemini.Models) {
		t.Fatalf("stored gemini=%+v", storedGemini)
	}
	for i, m := range storedGemini.Models {
		if m.ID != embeddedGemini.Models[i].ID {
			t.Fatalf("stored gemini model[%d]=%q, want %q", i, m.ID, embeddedGemini.Models[i].ID)
		}
	}
}

func TestProviderConnectRPCMethodNotFoundExplainsRestart(t *testing.T) {
	m, e := session.New(t.TempDir(), nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	acpServer := httptest.NewServer(acp.NewServer(acp.NewHandler(m, nil), acp.Auth{}))
	defer acpServer.Close()
	x, e := newRPCClient(context.Background(), "ws"+strings.TrimPrefix(acpServer.URL, "http"), "")
	if e != nil {
		t.Fatal(e)
	}
	defer x.Disconnect(context.Background())
	_, e = x.ProviderConnect(context.Background(), tui.ProviderConfig{ID: "stale", Protocol: "openai-compatible", BaseURL: "https://example.com/v1"})
	if e == nil || !strings.Contains(e.Error(), "does not support provider connection") {
		t.Fatalf("method-not-found error=%v", e)
	}
}

func TestSlashBackendCommands(t *testing.T) {
	root := t.TempDir()
	m, e := session.New(root, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	s, e := m.Create(root, "model", "")
	if e != nil {
		t.Fatal(e)
	}
	p := &providerExtension{manager: m, toolset: tools.New(root)}
	for _, want := range []bool{true, false} {
		message := "scheduled context compaction canceled"
		if want {
			message = "context compaction scheduled for the next turn"
		}
		v, e := p.Handle(context.Background(), acp.Request{Method: "rla/session/compact", Params: json.RawMessage(`{"sessionId":"` + s.ID + `"}`)})
		if e != nil {
			t.Fatal(e)
		}
		result, ok := v.(map[string]any)
		if !ok || result["queued"] != want || result["message"] != message {
			t.Fatalf("compact result=%#v, want queued=%v", v, want)
		}
	}
	v, e := p.Handle(context.Background(), acp.Request{Method: "rla/ecosystem/list", Params: json.RawMessage(`{"sessionId":"` + s.ID + `","kind":"skill"}`)})
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := v.(map[string]any); !ok {
		t.Fatalf("ecosystem result=%#v", v)
	}
}

func TestSlashBackendSessionValidationAndErrorMapping(t *testing.T) {
	m, e := session.New(t.TempDir(), nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	p := &providerExtension{manager: m, toolset: tools.New(t.TempDir())}

	_, e = p.Handle(context.Background(), acp.Request{Method: "rla/session/compact", Params: json.RawMessage(`{"sessionId":"missing"}`)})
	var rpcErr *acp.Error
	if !errors.As(e, &rpcErr) || rpcErr.Code != -32002 {
		t.Fatalf("compact missing session error=%v", e)
	}

	_, e = p.Handle(context.Background(), acp.Request{Method: "rla/ecosystem/list", Params: json.RawMessage(`{}`)})
	if !errors.As(e, &rpcErr) || rpcErr.Code != acp.InvalidParams {
		t.Fatalf("list missing session error=%v", e)
	}

	_, e = p.Handle(context.Background(), acp.Request{Method: "rla/ecosystem/list", Params: json.RawMessage(`{"sessionId":"missing"}`)})
	if !errors.As(e, &rpcErr) || rpcErr.Code != -32002 {
		t.Fatalf("list missing session error=%v", e)
	}

	p.toolset = nil
	_, e = p.Handle(context.Background(), acp.Request{Method: "rla/ecosystem/list", Params: json.RawMessage(`{"sessionId":"missing"}`)})
	if !errors.As(e, &rpcErr) || rpcErr.Code != acp.InternalError {
		t.Fatalf("nil toolset error=%v", e)
	}
}

func TestProviderACPEcosystemExtensionManage(t *testing.T) {
	root := t.TempDir()
	m, e := session.New(filepath.Join(root, "sessions"), nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	snap, e := m.Create("", root, "")
	if e != nil {
		t.Fatal(e)
	}
	p := &providerExtension{manager: m, toolset: tools.New(root)}

	v, e := p.Handle(context.Background(), acp.Request{
		Method: "rla/ecosystem/manage",
		Params: json.RawMessage(`{"sessionId":"` + snap.ID + `","kind":"extension","action":"list"}`),
	})
	if e != nil {
		t.Fatalf("list extensions failed: %v", e)
	}
	raw, _ := json.Marshal(v)
	if !strings.Contains(string(raw), `"rtk"`) {
		t.Fatalf("expected builtin rtk extension in %s", string(raw))
	}

	_, e = p.Handle(context.Background(), acp.Request{
		Method: "rla/ecosystem/manage",
		Params: json.RawMessage(`{"sessionId":"` + snap.ID + `","kind":"extension","action":"toggle","name":"rtk","enabled":false,"confirmed":true}`),
	})
	if e != nil {
		t.Fatalf("toggle extension failed: %v", e)
	}
	v, e = p.Handle(context.Background(), acp.Request{
		Method: "rla/ecosystem/manage",
		Params: json.RawMessage(`{"sessionId":"` + snap.ID + `","kind":"extension","action":"list"}`),
	})
	if e != nil {
		t.Fatalf("list extensions after toggle failed: %v", e)
	}
	raw, _ = json.Marshal(v)
	if !strings.Contains(string(raw), `"enabled":false`) {
		t.Fatalf("expected rtk disabled after toggle, got %s", string(raw))
	}
}

func TestModelCatalogOnlyShowsConnectedProviders(t *testing.T) {
	root := t.TempDir()
	var template engine.ProviderConfig
	for _, p := range engine.EmbeddedProviders() {
		if p.ID == "openai" && len(p.Models) > 0 {
			template = p
			break
		}
	}
	if template.ID == "" {
		t.Fatal("openai template missing")
	}
	t.Setenv("RLA_API_KEY_OPENAI", "")
	legacy := engine.ProviderConfig{ID: "legacy-local", Name: "Legacy local", Protocol: "openai-compatible", BaseURL: "http://localhost:1234/v1", Models: []engine.ModelInfo{{ID: "existing"}}}
	blob, err := json.Marshal(map[string]engine.ProviderConfig{"openai": template, legacy.ID: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "providers.json"), blob, 0600); err != nil {
		t.Fatal(err)
	}
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := engine.OpenCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	p := providerExtension{catalog: cat, creds: creds}
	got := p.catalogModelIDs()
	if len(got) != 1 || got[0] != "legacy-local/existing" {
		t.Fatalf("unconnected template included: %v", got)
	}
	if err = creds.Set("openai", "test-key"); err != nil {
		t.Fatal(err)
	}
	got = p.catalogModelIDs()
	found := false
	for _, item := range got {
		if strings.HasPrefix(item, "openai/") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("previously configured credential not recognized")
	}
	if err = cat.Add(engine.ProviderConfig{ID: "keyless", Protocol: "openai-compatible", BaseURL: "https://example.com/v1", Models: []engine.ModelInfo{{ID: "model"}}}); err != nil {
		t.Fatal(err)
	}
	found = false
	for _, item := range p.catalogModelIDs() {
		if item == "keyless/model" {
			found = true
		}
	}
	if !found {
		t.Fatal("explicit keyless provider excluded")
	}
	reloaded, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, ok := reloaded.Get("keyless"); !ok || !cfg.Connected {
		t.Fatal("connection marker was not saved")
	}
}

func TestReasoningOptionsAndValidatedSelection(t *testing.T) {
	root := t.TempDir()
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	err = cat.Add(engine.ProviderConfig{ID: "custom", Protocol: "openai-compatible", BaseURL: "http://localhost:1234/v1", Models: []engine.ModelInfo{{ID: "supported", Reasoning: true, ReasoningOptions: []string{"low", "high"}}, {ID: "plain"}}})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := session.New(filepath.Join(root, "sessions"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	s, err := mgr.Create(t.TempDir(), "custom/supported", "")
	if err != nil {
		t.Fatal(err)
	}
	p := &providerExtension{catalog: cat, manager: mgr}
	params, _ := json.Marshal(map[string]string{"sessionId": s.ID})
	value, err := p.Handle(context.Background(), acp.Request{Method: "rla/session/reasoning-options", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	options := value.(map[string]any)["options"].([]string)
	if len(options) != 2 || options[0] != "low" || options[1] != "high" {
		t.Fatalf("options=%v", options)
	}
	params, _ = json.Marshal(map[string]string{"sessionId": s.ID, "value": "high"})
	if _, err = p.Handle(context.Background(), acp.Request{Method: "rla/session/set-reasoning", Params: params}); err != nil {
		t.Fatal(err)
	}
	snap, _ := mgr.Get(s.ID)
	if snap.Reasoning != "high" {
		t.Fatalf("reasoning=%q", snap.Reasoning)
	}
	params, _ = json.Marshal(map[string]string{"sessionId": s.ID, "value": "unsupported"})
	if _, err = p.Handle(context.Background(), acp.Request{Method: "rla/session/set-reasoning", Params: params}); err == nil {
		t.Fatal("unsupported level accepted")
	}
	snap, _ = mgr.Get(s.ID)
	if snap.Reasoning != "high" {
		t.Fatal("invalid selection changed session")
	}
	if err = mgr.Configure(s.ID, "custom/plain", ""); err != nil {
		t.Fatal(err)
	}
	params, _ = json.Marshal(map[string]string{"sessionId": s.ID})
	value, err = p.Handle(context.Background(), acp.Request{Method: "rla/session/reasoning-options", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	got := value.(map[string]any)["options"].([]string)
	if len(got) != 3 || got[0] != "low" || got[1] != "medium" || got[2] != "high" {
		t.Fatalf("default options %v", got)
	}
	params, _ = json.Marshal(map[string]string{"sessionId": s.ID, "value": "medium"})
	if _, err = p.Handle(context.Background(), acp.Request{Method: "rla/session/set-reasoning", Params: params}); err != nil {
		t.Fatal(err)
	}
	if snap, _ := mgr.Get(s.ID); snap.Reasoning != "medium" {
		t.Fatalf("default-level selection=%q", snap.Reasoning)
	}
}

func TestReasoningThroughRPCAndModelSwitch(t *testing.T) {
	root := t.TempDir()
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = cat.Add(engine.ProviderConfig{ID: "custom", Protocol: "openai-compatible", BaseURL: "http://localhost:1234", Models: []engine.ModelInfo{{ID: "one", Reasoning: true, ReasoningOptions: []string{"low", "high"}}, {ID: "two"}}}); err != nil {
		t.Fatal(err)
	}
	mgr, err := session.New(filepath.Join(root, "sessions"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	s, err := mgr.Create(t.TempDir(), "custom/one", "")
	if err != nil {
		t.Fatal(err)
	}
	h := acp.NewHandler(mgr, &providerExtension{catalog: cat, manager: mgr})
	server := httptest.NewServer(acp.NewServer(h, acp.Auth{}))
	defer server.Close()
	x, err := newRPCClient(context.Background(), "ws"+strings.TrimPrefix(server.URL, "http"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer x.Disconnect(context.Background())
	opts, err := x.ReasoningOptions(context.Background(), s.ID)
	if err != nil || len(opts) != 2 {
		t.Fatalf("options=%v error=%v", opts, err)
	}
	if err = x.Command(context.Background(), s.ID, "reasoning", "high"); err != nil {
		t.Fatal(err)
	}
	if err = x.Command(context.Background(), s.ID, "model", "custom/two"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := mgr.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Model != "custom/two" || snapshot.Reasoning != "" {
		t.Fatalf("snapshot=%+v", snapshot)
	}
}

func TestCatalogConfigOptionsAdvertiseReasoningLevels(t *testing.T) {
	cat, err := engine.OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = cat.Add(engine.ProviderConfig{ID: "custom", Protocol: "openai-compatible", Models: []engine.ModelInfo{{ID: "supported", ReasoningOptions: []string{"low", "high"}}, {ID: "plain"}}}); err != nil {
		t.Fatal(err)
	}
	options := catalogConfigOptions(&providerExtension{catalog: cat})
	// Server-authoritative providers without explicit metadata get the
	// standard default levels instead of being locked out.
	unsupported := options(session.Snapshot{Model: "custom/plain"})
	if len(unsupported) != 3 || configOption(unsupported, "model") == nil || configOption(unsupported, "permission") == nil {
		t.Fatalf("default config=%v", unsupported)
	}
	defaults := configOption(unsupported, "reasoning")["options"].([]map[string]any)
	if len(defaults) != 4 || defaults[0]["value"] != "" || defaults[1]["value"] != "low" || defaults[2]["value"] != "medium" || defaults[3]["value"] != "high" {
		t.Fatalf("default levels=%v", defaults)
	}
	supported := options(session.Snapshot{Model: "custom/supported"})
	if len(supported) != 3 || configOption(supported, "reasoning") == nil || configOption(supported, "permission") == nil {
		t.Fatalf("supported config=%v", supported)
	}
	levels := configOption(supported, "reasoning")["options"].([]map[string]any)
	if len(levels) != 3 || levels[0]["value"] != "" || levels[1]["value"] != "low" || levels[2]["value"] != "high" {
		t.Fatalf("levels=%v", levels)
	}
}

func configOption(options []map[string]any, id string) map[string]any {
	for _, option := range options {
		if option["configId"] == id {
			return option
		}
	}
	return nil
}

func TestProviderConnectOpenRouterPreservesDefaultHeadersAndTrimsKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-or-connect-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("HTTP-Referer") == "" || r.Header.Get("X-Title") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"google/gemma-4-26b-a4b-it:free"}]}`))
	}))
	defer srv.Close()

	root := t.TempDir()
	cat, e := engine.OpenCatalog(root)
	if e != nil {
		t.Fatal(e)
	}
	creds, e := engine.OpenCredentials(root)
	if e != nil {
		t.Fatal(e)
	}
	p := &providerExtension{catalog: cat, creds: creds}
	params, _ := json.Marshal(map[string]string{
		"id":      "openrouter",
		"baseURL": srv.URL,
		"apiKey":  "  Bearer sk-or-connect-key\n",
	})
	if _, e = p.Handle(context.Background(), acp.Request{Method: "rla/provider/connect", Params: params}); e != nil {
		t.Fatalf("connect failed: %v", e)
	}
	key, ok := creds.Secret("openrouter")
	if !ok || key != "sk-or-connect-key" {
		t.Fatalf("stored key=%q ok=%v, want sk-or-connect-key", key, ok)
	}
	stored, ok := cat.Get("openrouter")
	if !ok || stored.DefaultHeaders["HTTP-Referer"] == "" || stored.DefaultHeaders["X-Title"] == "" {
		t.Fatalf("DefaultHeaders not preserved on connect: %+v", stored.DefaultHeaders)
	}

	badParams, _ := json.Marshal(map[string]string{
		"id":      "openrouter",
		"baseURL": srv.URL,
		"apiKey":  "sk-or-bad key",
	})
	if _, e = p.Handle(context.Background(), acp.Request{Method: "rla/provider/connect", Params: badParams}); e == nil {
		t.Fatal("expected connect to reject API key containing internal whitespace")
	}
}
