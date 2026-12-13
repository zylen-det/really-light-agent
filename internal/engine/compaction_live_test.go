//go:build live

package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"really-light-agent/internal/session"
)

// Run explicitly with GEMINI_API_KEY set and -tags live. Only synthetic
// history is sent. A 32K local budget exercises both paths at low API cost.
func TestLiveGemmaCompaction(t *testing.T) {
	key := os.Getenv("GEMINI_API_KEY")
	if key == "" {
		t.Skip("GEMINI_API_KEY is unavailable")
	}
	t.Setenv("RLA_API_KEY_GEMINI", key)
	const model = "gemma-4-31b-it"
	runLiveCompaction(t, key, ProviderConfig{ID: "gemini", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta"}, model)
}

func TestLiveDeepSeekCompaction(t *testing.T) {
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		t.Skip("DEEPSEEK_API_KEY is unavailable")
	}
	t.Setenv("RLA_API_KEY_DEEPSEEK", key)
	runLiveCompaction(t, key, OpenAICompatible("deepseek", "https://api.deepseek.com/v1", nil), "deepseek-flash")
}

func runLiveCompaction(t *testing.T, key string, provider ProviderConfig, model string) {
	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	provider.Models = []ModelInfo{{ID: model, ContextWindow: 32768}}
	if err = cat.Add(provider); err != nil {
		t.Fatal(err)
	}
	runner := New(root, Config{Catalog: cat})
	for _, mode := range []string{"prune", "checkpoint"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			history := []session.Message{
				{Role: "user", Seq: 1, Text: "The exact project identifier is LIME-724. Preserve this identifier in every handoff."},
				{Role: "tool", Seq: 2, ToolID: "old", ToolName: "read", ToolInput: `{"path":"old.log"}`, Text: strings.Repeat("sample record ", 7000)},
				{Role: "tool", Seq: 3, ToolID: "recent", ToolName: "read", ToolInput: `{"path":"new.log"}`, Text: strings.Repeat("sample record ", 800)},
				{Role: "user", Seq: 4, Text: "Our current release is R9."},
				{Role: "assistant", Seq: 5, Text: "Understood."},
			}
			cache := &session.PromptCache{Model: provider.ID + "/" + model}
			if mode == "checkpoint" {
				// Only one tool result remains, so the recent-output budget protects it.
				history[2] = session.Message{Role: "assistant", Seq: 3, Text: history[2].Text}
			}
			var answer strings.Builder
			var summaries int
			err := runner.Run(ctx, session.Request{Model: cache.Model, CWD: root, History: history, PromptSeq: 6, PromptCache: cache, Prompt: "Return only the exact project identifier and current release, separated by a space."}, func(e session.Event) {
				switch e.Type {
				case "summary":
					summaries++
				case "delta":
					answer.WriteString(e.Text)
				case "usage":
					var u Usage
					if json.Unmarshal(e.Data, &u) == nil {
						t.Logf("input=%d output=%d cache_read=%d", u.Input, u.Output, u.CacheRead)
					}
				}
			})
			if err != nil {
				t.Fatal(strings.ReplaceAll(err.Error(), key, "[redacted]"))
			}
			t.Logf("pruned=%d summaries=%d answer=%q", len(cache.Pruned), summaries, answer.String())
			if mode == "prune" && (!cache.Pruned[2] || summaries != 0) {
				t.Fatal("expected pruning only")
			}
			if mode == "checkpoint" && summaries != 1 {
				t.Fatal("expected one checkpoint")
			}
			if !strings.Contains(answer.String(), "LIME-724") || !strings.Contains(answer.String(), "R9") {
				t.Fatal("lost context")
			}
		})
	}
}
