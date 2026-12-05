package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"really-light-agent/internal/session"
)

func TestCompatibleContextDiscovery(t *testing.T) {
	loaded := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"llama","owned_by":"llamacpp","context_length":262144},{"id":"custom","context_length":8192}]}`)
		case "/props":
			if r.URL.Query().Get("autoload") != "false" || r.URL.Query().Get("model") != "llama" {
				t.Errorf("unexpected query %s", r.URL.RawQuery)
			}
			if !loaded {
				http.Error(w, "not loaded", 404)
				return
			}
			fmt.Fprint(w, `{"default_generation_settings":{"n_ctx":65536}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if got := discoverCompatibleContext(context.Background(), srv.URL+"/v1", "llama", ""); got != 0 {
		t.Fatalf("unloaded model should not report training limit: %d", got)
	}
	loaded = true
	if got := discoverCompatibleContext(context.Background(), srv.URL+"/v1", "llama", ""); got != 65536 {
		t.Fatalf("llama runtime context: %d", got)
	}
	if got := discoverCompatibleContext(context.Background(), srv.URL+"/v1", "custom", ""); got != 8192 {
		t.Fatalf("custom context: %d", got)
	}
}

func TestRunnerDiscoversLlamaContextAfterModelLoads(t *testing.T) {
	loaded := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			fmt.Fprint(w, `{"data":[{"id":"local-model","owned_by":"llamacpp","context_length":262144}]}`)
		case "/props":
			if !loaded {
				http.Error(w, "not loaded", 404)
				return
			}
			fmt.Fprint(w, `{"default_generation_settings":{"n_ctx":65536}}`)
		case "/chat/completions":
			loaded = true
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":2,\"total_tokens\":102}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	root := t.TempDir()
	catalog, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = catalog.Add(OpenAICompatible("local", srv.URL, []ModelInfo{{ID: "local-model"}})); err != nil {
		t.Fatal(err)
	}
	runner := New(root, Config{Catalog: catalog})
	var usage Usage
	err = runner.Run(context.Background(), session.Request{Model: "local/local-model", Prompt: "hello"}, func(e session.Event) {
		if e.Type == "usage" {
			_ = json.Unmarshal(e.Data, &usage)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if usage.ContextMax != 65536 || usage.ContextUsed != 100 {
		t.Fatalf("usage = %+v", usage)
	}
}
