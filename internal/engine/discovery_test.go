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
