package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDiscoverModelInfoOpenAICompatible(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path=%q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("auth=%q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"llama-3"},{"id":"llama-3"},{"id":"other"}]}`))
	}))
	defer srv.Close()
	info, err := DiscoverModelInfo(context.Background(), "", "openai-compatible", srv.URL+"/v1", "key")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Models) != 2 || info.Models[0].ID != "llama-3" || info.Models[1].ID != "other" {
		t.Fatalf("models=%+v", info.Models)
	}
}

func TestDiscoverModelInfoGeminiShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "key" {
			t.Errorf("auth=%q", r.Header.Get("x-goog-api-key"))
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-flash-latest"},{"name":"countTokens"}]}`))
	}))
	defer srv.Close()
	info, err := DiscoverModelInfo(context.Background(), "", "google", srv.URL+"/v1beta", "key")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Models) != 2 || info.Models[0].ID != "gemini-flash-latest" || info.Models[1].ID != "countTokens" {
		t.Fatalf("models=%+v", info.Models)
	}
}

func TestDiscoverModelInfoRejectsNonLoopbackPlaintext(t *testing.T) {
	if _, err := DiscoverModelInfo(context.Background(), "", "openai-compatible", "http://example.com/v1", ""); err == nil {
		t.Fatal("plaintext remote endpoint accepted")
	}
}

func TestDiscoverModelInfoHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := DiscoverModelInfo(context.Background(), "", "openai-compatible", srv.URL, ""); err == nil {
		t.Fatal("server error accepted")
	}
}

// TestDiscoverModelInfoGeminiCompletionsProtocol is the regression test for
// the built-in gemini catalog entry: its wire format is "completions" but its
// auth is an x-goog-api-key header. Google rejects API keys sent as Bearer
// tokens with HTTP 401, so the provider family must win over the protocol.
func TestDiscoverModelInfoGeminiCompletionsProtocol(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("bearer header sent to google endpoint: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("x-goog-api-key") != "key" {
			t.Errorf("auth=%q", r.Header.Get("x-goog-api-key"))
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"}]}`))
	}))
	defer srv.Close()
	info, err := DiscoverModelInfo(context.Background(), "gemini", "completions", srv.URL+"/v1beta", "key")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Models) != 1 || info.Models[0].ID != "gemini-2.5-flash" {
		t.Fatalf("models=%+v", info.Models)
	}
}

func TestDiscoverModelInfoGeminiOpenAICompatUsesBearer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/openai/models" {
			t.Errorf("path=%q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("auth=%q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("x-goog-api-key") != "" {
			t.Errorf("unexpected x-goog-api-key=%q", r.Header.Get("x-goog-api-key"))
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"models/gemini-2.5-flash","context_window":1048576}]}`))
	}))
	defer srv.Close()

	for _, proto := range []string{"completions", "openai-compatible"} {
		info, err := DiscoverModelInfo(context.Background(), "gemini", proto, srv.URL+"/v1beta/openai", "key")
		if err != nil {
			t.Fatalf("proto=%s err=%v", proto, err)
		}
		if len(info.Models) != 1 || info.Models[0].ID != "gemini-2.5-flash" {
			t.Fatalf("proto=%s models=%+v", proto, info.Models)
		}
	}

	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.Add(ProviderConfig{ID: "gemini", Protocol: "completions", BaseURL: srv.URL + "/v1beta/openai"}); err != nil {
		t.Fatal(err)
	}
	creds, _ := OpenCredentials(root)
	_ = creds.Set("gemini", "key")
	if got := ModelContextWindow(context.Background(), cat, creds, "gemini/gemini-2.5-flash"); got != 1048576 {
		t.Fatalf("contextWindow=%d, want 1048576", got)
	}
}

func TestDiscoverModelInfoFiltersSupportedGenerationMethods(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"models":[
			{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent","countTokens"]},
			{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]},
			{"name":"models/lyria-realtime-exp","supportedGenerationMethods":["bidiGenerateMusic"]},
			{"name":"models/empty-caps","supportedGenerationMethods":[]},
			{"name":"models/no-caps-field"}
		]}`))
	}))
	defer srv.Close()
	info, err := DiscoverModelInfo(context.Background(), "custom-gem", "google", srv.URL+"/v1beta", "key")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Models) != 2 || info.Models[0].ID != "gemini-2.5-flash" || info.Models[1].ID != "no-caps-field" {
		t.Fatalf("models=%+v, want [gemini-2.5-flash no-caps-field]", info.Models)
	}
}
