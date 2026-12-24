package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func withRecentTurns(msgs []fantasy.Message) []fantasy.Message {
	return append(msgs, fantasy.NewUserMessage("previous"), fantasy.NewUserMessage("current"))
}

func pruneCold(msgs []fantasy.Message, window int64) []fantasy.Message {
	return (prunePolicy{cache: &session.PromptCache{}}).prune(msgs, nil, window, estimateMessagesTokens(msgs), time.Now())
}

func TestWindowBudgets(t *testing.T) {
	for _, tt := range []struct{ window, limit, tail int64 }{{32768, 26214, 4915}, {65536, 52428, 9830}, {131072, 104857, 19660}, {262144, 242144, 39321}} {
		if contextInputBudget(tt.window, 0) != tt.limit || tailBudget(tt.window) != tt.tail {
			t.Fatalf("window %d", tt.window)
		}
	}
}

func TestPruningThresholdAndProtection(t *testing.T) {
	for _, tc := range []struct {
		used  int64
		size  int
		prune bool
	}{
		{19660, 12000, false}, // below 60%
		{19661, 8000, false},  // less than 2048 tokens saved
		{19661, 12000, true},
	} {
		msgs := withRecentTurns([]fantasy.Message{fantasy.NewSystemMessage("rules"), toolResultMessage(strings.Repeat("s", 100)), toolResultMessage(strings.Repeat("a", tc.size)), toolResultMessage(strings.Repeat("b", 12000))})
		out := (prunePolicy{cache: &session.PromptCache{}}).prune(msgs, nil, 32768, tc.used, time.Now())
		if len(out) != len(msgs) || messageText(out[0]) != "rules" || messageText(out[4]) != "previous" || messageText(out[5]) != "current" {
			t.Fatal("changed prompt structure")
		}
		for i, want := range []int{100, tc.size, 12000} {
			result := out[i+1].Content[0].(fantasy.ToolResultPart)
			text := toolResultText(result)
			if i == 1 && tc.prune {
				if !strings.HasPrefix(text, "[Output truncated") {
					t.Fatal("old result not pruned at 60%")
				}
			} else if len(text) != want {
				t.Fatalf("unexpected pruning at usage %d, result %d", tc.used, i)
			}
		}
		if len(toolResultText(msgs[2].Content[0].(fantasy.ToolResultPart))) != tc.size {
			t.Fatal("mutated history")
		}
	}
}

func TestPruningGuard(t *testing.T) {
	now := time.Now()
	msgs := withRecentTurns([]fantasy.Message{toolResultMessage(strings.Repeat("a", 80000)), toolResultMessage(strings.Repeat("b", 12000))})
	seqs := []uint64{1, 2, 3, 4}
	p := newPrunePolicy("anthropic", "", "", ModelInfo{}, session.Request{})
	p.cache.LastRequest = now
	p.lookback = 3
	check := func(used int64, at time.Time, want bool) {
		t.Helper()
		out := p.prune(msgs, seqs, 32768, used, at)
		if (estimateMessagesTokens(out) < estimateMessagesTokens(msgs)) != want {
			t.Fatalf("pruning want %v, usage %d", want, used)
		}
	}
	check(19661, now, false)
	p.lookback = 20
	p.bound = true
	check(19661, now, false)
	check(19661, now.Add(6*time.Minute), true)
	check(100, now, true)
}

type budgetModel struct {
	compactStepModel
	checkpointInput string
}

func (m *budgetModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	m.checkpointInput = messageText(call.Prompt[len(call.Prompt)-1])
	return m.compactStepModel.Generate(ctx, call)
}

func (m *budgetModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	m.calls = append(m.calls, call)
	return func(yield func(fantasy.StreamPart) bool) {
		yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
	}, nil
}

func TestPruningBeforeFirstRequest(t *testing.T) {
	for _, warm := range []bool{false, true} {
		name := "cold"
		if warm {
			name = "warm"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			cat, err := OpenCatalog(root)
			if err != nil {
				t.Fatal(err)
			}
			model := ModelInfo{ID: "small", ContextWindow: 32768, CacheTTLSeconds: 300, PrefixBinding: true}
			if err = cat.Add(OpenAICompatible("local", "http://127.0.0.1:1", []ModelInfo{model})); err != nil {
				t.Fatal(err)
			}
			lm := &budgetModel{}
			runner := New(root, Config{Catalog: cat, Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) { return lm, nil }})
			cache := &session.PromptCache{Model: "local/small"}
			if warm {
				cache.LastRequest = time.Now()
			}
			history := []session.Message{
				{Role: "user", Text: "original task", Seq: 1},
				{Role: "tool", ToolID: "old", ToolName: "read", ToolInput: "{}", Text: strings.Repeat("x", 96000), Seq: 2},
				{Role: "tool", ToolID: "latest", ToolName: "read", ToolInput: "{}", Text: strings.Repeat("y", 12000), Seq: 3},
				{Role: "user", Text: "last request", Seq: 4},
				{Role: "assistant", Text: "last answer", Seq: 5},
			}
			var checkpoints int
			err = runner.Run(context.Background(), session.Request{Model: cache.Model, PromptCache: cache, History: history, Prompt: "current", PromptSeq: 6}, func(e session.Event) {
				if e.Type == "summary" {
					checkpoints++
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(lm.calls) != 1 || checkpoints != lm.summaries || lm.summaries != map[bool]int{false: 0, true: 1}[warm] {
				t.Fatalf("calls=%d checkpoints=%d summaries=%d", len(lm.calls), checkpoints, lm.summaries)
			}
			prompt := lm.calls[0].Prompt
			if messageText(prompt[len(prompt)-1]) != "current" || estimateMessagesTokens(prompt) > 10000 || len(history[1].Text) != 96000 {
				t.Fatal("invalid view or mutated history")
			}
			if !warm && !cache.Pruned[2] {
				t.Fatal("old result not pruned")
			}
			if warm && !strings.Contains(lm.checkpointInput, "original task") {
				t.Fatal("checkpoint input lost original request")
			}
			if warm && !strings.Contains(messageText(prompt[0]), "<summary>") {
				t.Fatal("checkpoint missing")
			}
		})
	}
}

func TestWarmCacheSuffixAndModelOverrides(t *testing.T) {
	p := newPrunePolicy("local", "openai-compatible", "", ModelInfo{CacheTTLSeconds: 90, CacheLookback: 10}, session.Request{})
	if p.ttl != 90*time.Second || !p.allowsRewrite(true, 8000, 9) || p.allowsRewrite(true, 8001, 9) || p.allowsRewrite(true, 5, 10) || !p.allowsRewrite(false, 9000, 12) {
		t.Fatal("unexpected cache policy")
	}
}

func TestCheckpointAcrossModelWindowChange(t *testing.T) {
	lm := &compactStepModel{}
	msgs := []fantasy.Message{fantasy.NewSystemMessage("project rules"), fantasy.NewUserMessage(formatCompactionSummary("prior")), fantasy.NewUserMessage(strings.Repeat("舊", 50000)), fantasy.NewUserMessage("continue")}
	c := compactor{window: 32768}
	events := 0
	ok, err := c.compact(context.Background(), lm, msgs, func(e session.Event) {
		if e.Type == "summary" {
			events++
		}
	})
	if !ok || err != nil || c.pendingSummary == nil || lm.summaries != 2 {
		t.Fatalf("ok=%v err=%v pending=%v summaries=%d", ok, err, c.pendingSummary, lm.summaries)
	}
	view := c.view(msgs)
	if len(view) != 3 || messageText(view[0]) != "project rules" || messageText(view[2]) != "continue" {
		t.Fatal("lost system instructions or recent request")
	}
}
