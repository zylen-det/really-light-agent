package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReasoningOptionsUsesReportedTemplateLevels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			if r.URL.Query().Get("autoload") != "false" || r.URL.Query().Get("model") != "qwen" {
				t.Errorf("unexpected query %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"chat_template_caps":{"supports_reasoning_effort":true,"reasoning_effort_levels":["low","high","xhigh"],"reasoning_effort_rejected":["medium","max"]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	catalog, err := OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = catalog.Add(ProviderConfig{ID: "local", Protocol: "llamacpp", BaseURL: srv.URL, Models: []ModelInfo{{ID: "qwen", Reasoning: true}}}); err != nil {
		t.Fatal(err)
	}
	got, err := ReasoningOptions(context.Background(), catalog, "local/qwen")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != "low" || got[1] != "high" || got[2] != "xhigh" {
		t.Fatalf("reasoning options = %v, want the template-reported levels", got)
	}
}

func TestReasoningOptionsFallsBackWhenServerReportsNoLevels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Older llama.cpp builds have no chat_template_caps at all.
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	catalog, err := OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = catalog.Add(ProviderConfig{ID: "old", Protocol: "llamacpp", BaseURL: srv.URL, Models: []ModelInfo{{ID: "m", Reasoning: true}}}); err != nil {
		t.Fatal(err)
	}
	got, err := ReasoningOptions(context.Background(), catalog, "old/m")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(defaultReasoningEfforts) {
		t.Fatalf("reasoning options = %v, want the static fallback", got)
	}
}

func TestReasoningOptionsCatalogMetadataWinsOverProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"chat_template_caps":{"reasoning_effort_levels":["low","xhigh"]}}`)
	}))
	defer srv.Close()
	catalog, err := OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = catalog.Add(ProviderConfig{ID: "explicit", Protocol: "llamacpp", BaseURL: srv.URL, Models: []ModelInfo{{ID: "m", Reasoning: true, ReasoningOptions: []string{"low", "medium"}}}}); err != nil {
		t.Fatal(err)
	}
	got, err := ReasoningOptions(context.Background(), catalog, "explicit/m")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1] != "medium" {
		t.Fatalf("reasoning options = %v, want explicit catalog metadata", got)
	}
}

func TestCachedReasoningEffortLevelsCachesMisses(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	for i := 0; i < 3; i++ {
		if _, ok := CachedReasoningEffortLevels(context.Background(), srv.URL, "m", ""); ok {
			t.Fatal("empty caps must not report levels")
		}
	}
	if hits != 1 {
		t.Fatalf("miss probe should be cached, got %d requests", hits)
	}
}