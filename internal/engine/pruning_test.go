package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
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
	if !ok || err != nil || c.pendingSummary == nil || lm.summaries < 2 {
		t.Fatalf("ok=%v err=%v pending=%v summaries=%d", ok, err, c.pendingSummary, lm.summaries)
	}
	view := c.view(msgs)
	if len(view) != 3 || messageText(view[0]) != "project rules" || messageText(view[2]) != "continue" {
		t.Fatal("lost system instructions or recent request")
	}
}

func TestSupersededToolResultsRules(t *testing.T) {
	msgs := []fantasy.Message{
		// 1. read a.go (lines 1-50) -> later read a.go (lines 1-100) => superseded
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "r1", ToolName: "read", Input: `{"path":"a.go","start":1,"end":50}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "r1", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("a", 400)}},
		}},
		// 2. read a.go (lines 200-250, disjoint) -> should NOT be superseded by r3 (1-100), but WILL be dirty+superseded after edit+r4
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "r2", ToolName: "read", Input: `{"path":"a.go","start":200,"end":250}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "r2", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("b", 400)}},
		}},
		// 3. read a.go (lines 1-100) -> supersedes r1, not r2
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "r3", ToolName: "read", Input: `{"path":"a.go","start":1,"end":100}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "r3", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("c", 400)}},
		}},
		// 4. write c.go supersedes earlier read c.go
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "r6", ToolName: "read", Input: `{"path":"c.go"}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "r6", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("e", 400)}},
		}},
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "w1", ToolName: "write", Input: `{"path":"c.go","content":"new"}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "w1", Output: fantasy.ToolResultOutputContentText{Text: "written"}},
		}},
	}
	sup := supersededToolResults(msgs)
	if sup["r1"] != "a.go" {
		t.Fatalf("expected r1 superseded, got %+v", sup)
	}
	if _, ok := sup["r2"]; ok {
		t.Fatalf("disjoint r2 should not be superseded yet, got %+v", sup)
	}
	if _, ok := sup["r3"]; ok {
		t.Fatalf("latest r3 should not be superseded, got %+v", sup)
	}
	if sup["r6"] != "c.go" {
		t.Fatalf("r6 should be superseded by write w1, got %+v", sup)
	}
}

type cacheSimStep struct {
	toolName string
	toolArgs func(revA, revB string) string
}

// cacheSimModel simulates a real provider's prefix KV cache: identical leading
// message parts across consecutive requests are reported as CacheReadTokens,
// while new or rewritten suffix parts are reported as InputTokens.
type cacheSimModel struct {
	fantasy.LanguageModel
	script      []cacheSimStep
	step        int
	prevParts   []string
	revA, revB  string
	callPrompts [][]fantasy.Message
	logs        []string
	disableCache bool
}

var revTagRE = regexp.MustCompile(`\[([^#\]]+)#([0-9a-f]+)\]`)

func serializePart(p fantasy.MessagePart) string {
	b, _ := json.Marshal(p)
	return string(b)
}

func flattenParts(msgs []fantasy.Message) ([]string, []int64) {
	var parts []string
	var costs []int64
	for _, m := range msgs {
		rolePrefix := string(m.Role) + ":"
		for _, p := range m.Content {
			parts = append(parts, rolePrefix+serializePart(p))
			costs = append(costs, estimateTokens(fantasy.Message{Content: []fantasy.MessagePart{p}}))
		}
	}
	return parts, costs
}

func (m *cacheSimModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	m.callPrompts = append(m.callPrompts, call.Prompt)
	for _, msg := range call.Prompt {
		for _, p := range msg.Content {
			if tr, ok := p.(fantasy.ToolResultPart); ok {
				if txt, ok := tr.Output.(fantasy.ToolResultOutputContentText); ok {
					for _, match := range revTagRE.FindAllStringSubmatch(txt.Text, -1) {
						if match[1] == "a.go" {
							m.revA = match[2]
						} else if match[1] == "b.go" {
							m.revB = match[2]
						}
					}
				}
			}
		}
	}

	curParts, curCosts := flattenParts(call.Prompt)
	prefixLen := 0
	if !m.disableCache {
		for prefixLen < len(curParts) && prefixLen < len(m.prevParts) && curParts[prefixLen] == m.prevParts[prefixLen] {
			prefixLen++
		}
	}
	var cached, uncached int64
	for i, cost := range curCosts {
		if i < prefixLen {
			cached += cost
		} else {
			uncached += cost
		}
	}
	m.prevParts = curParts
	total := cached + uncached
	rate := 0.0
	if total > 0 {
		rate = float64(cached) / float64(total) * 100
	}
	supCount := 0
	for _, msg := range call.Prompt {
		for _, p := range msg.Content {
			if tr, ok := p.(fantasy.ToolResultPart); ok {
				if txt, ok := tr.Output.(fantasy.ToolResultOutputContentText); ok && strings.HasPrefix(txt.Text, "[Superseded - ~") {
					supCount++
				}
			}
		}
	}
	idx := m.step
	m.step++
	m.logs = append(m.logs, fmt.Sprintf("step=%d total_tokens=%d cached=%d uncached=%d cache_rate=%.1f%% superseded_pruned=%d",
		idx+1, total, cached, uncached, rate, supCount))

	return func(yield func(fantasy.StreamPart) bool) {
		if idx < len(m.script) {
			s := m.script[idx]
			id := fmt.Sprintf("call-%d", idx+1)
			args := s.toolArgs(m.revA, m.revB)
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: id, ToolCallName: s.toolName, ToolCallInput: args}) {
				return
			}
			yield(fantasy.StreamPart{
				Type:         fantasy.StreamPartTypeFinish,
				FinishReason: fantasy.FinishReasonToolCalls,
				Usage:        fantasy.Usage{InputTokens: uncached, CacheReadTokens: cached, OutputTokens: 20, TotalTokens: total + 20},
			})
			return
		}
		_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t1"})
		_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t1", Delta: "done"})
		_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "t1"})
		yield(fantasy.StreamPart{
			Type:         fantasy.StreamPartTypeFinish,
			FinishReason: fantasy.FinishReasonStop,
			Usage:        fantasy.Usage{InputTokens: uncached, CacheReadTokens: cached, OutputTokens: 5, TotalTokens: total + 5},
		})
	}, nil
}

func TestSupersededPruningE2ECacheMetrics(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0755); err != nil {
		t.Fatal(err)
	}
	// ~9.6KB per file (~2400 tokens per read, under the 16KB single-read cap)
	var linesA, linesB []string
	for i := 1; i <= 120; i++ {
		linesA = append(linesA, fmt.Sprintf("func alpha%03d() int { return %d // padding to simulate realistic source file }", i, i))
		linesB = append(linesB, fmt.Sprintf("func beta%03d() int { return %d // padding to simulate realistic source file }", i, i))
	}
	if err := os.WriteFile(filepath.Join(workDir, "a.go"), []byte(strings.Join(linesA, "\n")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "b.go"), []byte(strings.Join(linesB, "\n")), 0644); err != nil {
		t.Fatal(err)
	}

	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	// 32k context window, 5m cache TTL, no prefix binding
	model := ModelInfo{ID: "sim", ContextWindow: 32768, CacheTTLSeconds: 300}
	if err = cat.Add(OpenAICompatible("local", "http://127.0.0.1:1", []ModelInfo{model})); err != nil {
		t.Fatal(err)
	}

	lm := &cacheSimModel{
		script: []cacheSimStep{
			{toolName: "read", toolArgs: func(_, _ string) string { return `{"path":"a.go"}` }},
			{toolName: "read", toolArgs: func(_, _ string) string { return `{"path":"b.go"}` }},
			{toolName: "edit", toolArgs: func(_, _ string) string {
				return `{"path":"a.go","edits":[{"oldText":"func alpha001() int { return 1 // padding to simulate realistic source file }","newText":"func alpha001() int { return 999 // edited }"}]}`
			}},
			{toolName: "read", toolArgs: func(_, _ string) string { return `{"path":"a.go"}` }},
			// Verify b.go was NOT pruned
			{toolName: "read", toolArgs: func(_, _ string) string {
				return `{"path":"b.go"}`
			}},
			// Edit a.go again and re-read a.go to trigger a second superseded chain
			{toolName: "edit", toolArgs: func(_, _ string) string {
				return `{"path":"a.go","edits":[{"oldText":"func alpha002() int { return 2 // padding to simulate realistic source file }","newText":"func alpha002() int { return 888 // edited }"}]}`
			}},
			{toolName: "read", toolArgs: func(_, _ string) string { return `{"path":"a.go"}` }},
		},
	}

	toolSet := tools.New(root)
	runner := New(root, Config{
		Catalog: cat,
		Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) { return lm, nil },
		Tools:   toolSet.Tools,
	})

	cache := &session.PromptCache{Model: "local/sim"}
	var events []session.Event
	err = runner.Run(context.Background(), session.Request{
		Model:       "local/sim",
		CWD:         workDir,
		PromptCache: cache,
		Prompt:      "read a.go and b.go, edit a.go twice and verify",
		PromptSeq:   1,
		Authorize:   func(context.Context, string, string) (bool, error) { return true, nil },
	}, func(e session.Event) {
		events = append(events, e)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate cache TTL expiry (cold cache) before next turn:
	// superseded reads from Turn 1 should be pruned immediately without breaking b.go.
	cache.LastRequest = time.Now().Add(-10 * time.Minute)
	lm.step = len(lm.script)
	lm.script = append(lm.script, cacheSimStep{
		toolName: "read",
		toolArgs: func(_, _ string) string {
			return `{"path":"a.go"}`
		},
	})
	// Build history from Turn 1 events + new prompt
	var hist []session.Message
	seq := uint64(1)
	hist = append(hist, session.Message{Role: "user", Text: "read a.go and b.go, edit a.go twice and verify", Seq: seq})
	for _, ev := range events {
		switch ev.Type {
		case "tool_end":
			var tr fantasy.ToolResultContent
			_ = json.Unmarshal(ev.Data, &tr)
			var text string
			if txt, ok := tr.Result.(fantasy.ToolResultOutputContentText); ok {
				text = txt.Text
			}
			// Find matching tool_input
			var input string
			for _, ev2 := range events {
				if ev2.Type == "tool_input" {
					var ti struct{ ID, Name, Input string }
					_ = json.Unmarshal(ev2.Data, &ti)
					if ti.ID == tr.ToolCallID {
						input = ti.Input
						break
					}
				}
			}
			seq++
			hist = append(hist, session.Message{Role: "tool", ToolID: tr.ToolCallID, ToolName: tr.ToolName, ToolInput: input, Text: text, Seq: seq})
		}
	}
	seq++
	err = runner.Run(context.Background(), session.Request{
		Model:       "local/sim",
		CWD:         workDir,
		PromptCache: cache,
		History:     hist,
		Prompt:      "check b.go again",
		PromptSeq:   seq,
		Authorize:   func(context.Context, string, string) (bool, error) { return true, nil },
	}, func(session.Event) {})
	if err != nil {
		t.Fatal(err)
	}

	for _, line := range lm.logs {
		t.Log(line)
	}

	// Verify Turn 2 (after cold TTL) pruned earlier reads of a.go while keeping b.go's read unpruned
	lastPrompt := lm.callPrompts[len(lm.callPrompts)-1]
	supA := 0
	bPreserved := false
	for _, msg := range lastPrompt {
		for _, p := range msg.Content {
			if tr, ok := p.(fantasy.ToolResultPart); ok {
				if txt, ok := tr.Output.(fantasy.ToolResultOutputContentText); ok {
					if strings.HasPrefix(txt.Text, "[Superseded - ~") && strings.Contains(txt.Text, "a.go") {
						supA++
					}
					if strings.Contains(txt.Text, "func beta001()") && !strings.HasPrefix(txt.Text, "[Superseded") {
						bPreserved = true
					}
				}
			}
		}
	}
	if supA < 2 {
		t.Fatalf("expected at least 2 superseded reads of a.go to be pruned, got %d", supA)
	}
	if !bPreserved {
		t.Fatal("expected b.go read to remain unpruned")
	}
}

type sseUsageSpec struct {
	omitDetails bool
	prompt      int64
	cached      int64
	cacheWrite  int64
}

type sseStepSpec struct {
	toolName string
	toolArgs string
	usage    sseUsageSpec
}

func runOpenAICompatPruningE2E(t *testing.T, workDir string, model ModelInfo, steps []sseStepSpec) (*session.PromptCache, []string) {
	t.Helper()
	var mu sync.Mutex
	var rawBodies []string
	stepIdx := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		rawBodies = append(rawBodies, string(b))
		idx := stepIdx
		stepIdx++
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		var usage sseUsageSpec
		if idx < len(steps) {
			usage = steps[idx].usage
			s := steps[idx]
			callChunk := map[string]any{
				"id":     fmt.Sprintf("chat-%d", idx+1),
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    fmt.Sprintf("call-%d", idx+1),
							"type":  "function",
							"function": map[string]any{
								"name":      s.toolName,
								"arguments": s.toolArgs,
							},
						}},
					},
					"finish_reason": nil,
				}},
			}
			cb, _ := json.Marshal(callChunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", cb)
		} else {
			if len(steps) > 0 {
				usage = steps[len(steps)-1].usage
			}
			textChunk := map[string]any{
				"id":     fmt.Sprintf("chat-%d", idx+1),
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{"role": "assistant", "content": "done"},
					"finish_reason": nil,
				}},
			}
			tb, _ := json.Marshal(textChunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", tb)
		}

		usageMap := map[string]any{
			"prompt_tokens":     usage.prompt,
			"completion_tokens": 20,
			"total_tokens":      usage.prompt + 20,
		}
		if !usage.omitDetails {
			usageMap["prompt_tokens_details"] = map[string]any{
				"cached_tokens":      usage.cached,
				"cache_write_tokens": usage.cacheWrite,
			}
		}
		finishReason := "stop"
		if idx < len(steps) {
			finishReason = "tool_calls"
		}
		finChunk := map[string]any{
			"id":      fmt.Sprintf("chat-%d", idx+1),
			"object":  "chat.completion.chunk",
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": finishReason}},
			"usage":   usageMap,
		}
		fb, _ := json.Marshal(finChunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", fb)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cat, creds := newTestCatalogAndCreds(t, OpenAICompatible("local", srv.URL, []ModelInfo{model}), "sk-test")
	toolSet := tools.New(workDir)
	toolSet.SetHome("")
	defer toolSet.Close()

	runner := New(t.TempDir(), Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     defaultFactoryWithClient(creds, cat, srv.Client()),
		Tools:       toolSet.Tools,
	})
	cache := &session.PromptCache{Model: "local/" + model.ID}
	if err := runner.Run(context.Background(), session.Request{
		Model:       cache.Model,
		CWD:         workDir,
		PromptCache: cache,
		Prompt:      "read, edit, read a.go",
		PromptSeq:   1,
		Authorize:   func(context.Context, string, string) (bool, error) { return true, nil },
	}, func(session.Event) {}); err != nil {
		t.Fatal(err)
	}
	return cache, rawBodies
}

func makeLargeGoFile(t *testing.T, dir, name string, linesCount int) {
	t.Helper()
	var lines []string
	for i := 1; i <= linesCount; i++ {
		lines = append(lines, fmt.Sprintf("func alpha%03d() int { return %d // padding to simulate realistic source file }", i, i))
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "\n")), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestSupersededPruningAdaptsToCacheMissE2E(t *testing.T) {
	workDir := t.TempDir()
	makeLargeGoFile(t, workDir, "a.go", 220)
	// Real OpenAICompatible config without manual CacheTTLSeconds; server reports cached_tokens=0.
	model := ModelInfo{ID: "uncached", ContextWindow: 65536}
	steps := []sseStepSpec{
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 1000, cached: 0}},
		{toolName: "edit", toolArgs: `{"path":"a.go","edits":[{"oldText":"func alpha001() int { return 1 // padding to simulate realistic source file }","newText":"func alpha001() int { return 999 // edited }"}]}`, usage: sseUsageSpec{prompt: 5200, cached: 0}},
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 5400, cached: 0}},
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 9500, cached: 0}},
	}
	cache, bodies := runOpenAICompatPruningE2E(t, workDir, model, steps)
	if !cache.LastCacheKnown || cache.LastCacheHit {
		t.Fatalf("expected LastCacheKnown=true, LastCacheHit=false; got known=%v hit=%v", cache.LastCacheKnown, cache.LastCacheHit)
	}
	if !strings.Contains(bodies[len(bodies)-1], "[Superseded - ~") {
		t.Fatalf("expected superseded read to be pruned after 1-step cache miss")
	}
}

func TestOpenAICompatRealConfigPreservesWarmCacheE2E(t *testing.T) {
	workDir := t.TempDir()
	makeLargeGoFile(t, workDir, "a.go", 220)
	// Real OpenAICompatible config without manual CacheTTLSeconds.
	model := ModelInfo{ID: "deepseek", ContextWindow: 65536}
	steps := []sseStepSpec{
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 1000, cached: 0}},
		{toolName: "edit", toolArgs: `{"path":"a.go","edits":[{"oldText":"func alpha001() int { return 1 // padding to simulate realistic source file }","newText":"func alpha001() int { return 999 // edited }"}]}`, usage: sseUsageSpec{prompt: 5200, cached: 4000}},
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 5400, cached: 5000}},
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 9500, cached: 9000}},
	}
	cache, bodies := runOpenAICompatPruningE2E(t, workDir, model, steps)
	if !cache.LastCacheKnown || !cache.LastCacheHit {
		t.Fatalf("expected LastCacheKnown=true, LastCacheHit=true; got known=%v hit=%v", cache.LastCacheKnown, cache.LastCacheHit)
	}
	for i, body := range bodies {
		if strings.Contains(body, "[Superseded - ~") {
			t.Fatalf("step %d unexpectedly pruned superseded read under warm openai-compatible cache", i+1)
		}
	}
}

func TestCacheRateSignalDilutionVsConsecutiveMissE2E(t *testing.T) {
	t.Run("dilution with growing CacheRead does not clear warm", func(t *testing.T) {
		workDir := t.TempDir()
		makeLargeGoFile(t, workDir, "a.go", 220)
		model := ModelInfo{ID: "deepseek", ContextWindow: 65536}
		steps := []sseStepSpec{
			{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 4500, cached: 1024}},
			{toolName: "edit", toolArgs: `{"path":"a.go","edits":[{"oldText":"func alpha001() int { return 1 // padding to simulate realistic source file }","newText":"func alpha001() int { return 999 // edited }"}]}`, usage: sseUsageSpec{prompt: 12000, cached: 1536}}, // 12.8% < 25%, but CacheRead grew
			{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 12500, cached: 4096}},
		}
		cache, bodies := runOpenAICompatPruningE2E(t, workDir, model, steps)
		if !cache.LastCacheHit || cache.LowCacheStreak != 0 {
			t.Fatalf("expected LastCacheHit=true, LowCacheStreak=0; got hit=%v streak=%d", cache.LastCacheHit, cache.LowCacheStreak)
		}
		for i, body := range bodies {
			if strings.Contains(body, "[Superseded - ~") {
				t.Fatalf("step %d unexpectedly pruned on dilution", i+1)
			}
		}
	})

	t.Run("two consecutive low-rate steps without CacheRead growth clear warm", func(t *testing.T) {
		workDir := t.TempDir()
		makeLargeGoFile(t, workDir, "a.go", 220)
		model := ModelInfo{ID: "deepseek", ContextWindow: 65536}
		steps := []sseStepSpec{
			{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 5000, cached: 1024}},
			{toolName: "edit", toolArgs: `{"path":"a.go","edits":[{"oldText":"func alpha001() int { return 1 // padding to simulate realistic source file }","newText":"func alpha001() int { return 999 // edited }"}]}`, usage: sseUsageSpec{prompt: 5000, cached: 1000}}, // streak 1
			{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 5500, cached: 1000}}, // streak 2 -> clear
			{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 9500, cached: 1000}},
		}
		cache, bodies := runOpenAICompatPruningE2E(t, workDir, model, steps)
		if cache.LastCacheHit || cache.LowCacheStreak < 2 {
			t.Fatalf("expected LastCacheHit=false, LowCacheStreak>=2; got hit=%v streak=%d", cache.LastCacheHit, cache.LowCacheStreak)
		}
		if strings.Contains(bodies[2], "[Superseded - ~") {
			t.Fatalf("should not prune after only 1 low-rate step")
		}
		if !strings.Contains(bodies[3], "[Superseded - ~") {
			t.Fatalf("expected superseded read pruned after 2 consecutive low-rate steps")
		}
	})

	t.Run("CacheWrite > 0 protects warm state", func(t *testing.T) {
		workDir := t.TempDir()
		makeLargeGoFile(t, workDir, "a.go", 220)
		model := ModelInfo{ID: "anthropic-proxy", ContextWindow: 65536}
		steps := []sseStepSpec{
			{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 5000, cached: 0, cacheWrite: 2000}},
			{toolName: "edit", toolArgs: `{"path":"a.go","edits":[{"oldText":"func alpha001() int { return 1 // padding to simulate realistic source file }","newText":"func alpha001() int { return 999 // edited }"}]}`, usage: sseUsageSpec{prompt: 6000, cached: 0, cacheWrite: 2500}},
			{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 6200, cached: 5000}},
		}
		cache, bodies := runOpenAICompatPruningE2E(t, workDir, model, steps)
		if !cache.LastCacheHit {
			t.Fatalf("expected LastCacheHit=true when CacheWrite > 0")
		}
		for i, body := range bodies {
			if strings.Contains(body, "[Superseded - ~") {
				t.Fatalf("step %d unexpectedly pruned during CacheWrite protection", i+1)
			}
		}
	})
}

func TestNoCacheFieldsConservativeE2E(t *testing.T) {
	workDir := t.TempDir()
	makeLargeGoFile(t, workDir, "a.go", 220)
	model := ModelInfo{ID: "no-cache-fields", ContextWindow: 65536}
	steps := []sseStepSpec{
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 1000, omitDetails: true}},
		{toolName: "edit", toolArgs: `{"path":"a.go","edits":[{"oldText":"func alpha001() int { return 1 // padding to simulate realistic source file }","newText":"func alpha001() int { return 999 // edited }"}]}`, usage: sseUsageSpec{prompt: 5200, omitDetails: true}},
		{toolName: "read", toolArgs: `{"path":"a.go"}`, usage: sseUsageSpec{prompt: 5400, omitDetails: true}},
	}
	cache, bodies := runOpenAICompatPruningE2E(t, workDir, model, steps)
	if cache.LastCacheKnown {
		t.Fatalf("expected LastCacheKnown=false when server omits cache fields")
	}
	for i, body := range bodies {
		if strings.Contains(body, "[Superseded - ~") {
			t.Fatalf("step %d unexpectedly pruned when CacheKnown=false below 60%%", i+1)
		}
	}
}

func TestNewPrunePolicyMinimalList(t *testing.T) {
	if p := newPrunePolicy("anthropic", "", "", ModelInfo{}, session.Request{}); p.ttl != 5*time.Minute || p.lookback != 20 {
		t.Fatalf("anthropic policy = %+v", p)
	}
	for _, tc := range []struct{ prov, proto string }{
		{"openai", "openai"},
		{"codex", "codex"},
		{"google", "google"},
		{"local", "openai-compatible"},
	} {
		if p := newPrunePolicy(tc.prov, tc.proto, "", ModelInfo{}, session.Request{}); p.ttl != 0 {
			t.Fatalf("%s/%s ttl = %v, want 0", tc.prov, tc.proto, p.ttl)
		}
	}
	neg := newPrunePolicy("local", "openai-compatible", "", ModelInfo{CacheTTLSeconds: -1, PrefixBinding: true}, session.Request{})
	if neg.ttl >= 0 {
		t.Fatalf("expected negative ttl override, got %v", neg.ttl)
	}
	msgs := withRecentTurns([]fantasy.Message{toolResultMessage(strings.Repeat("a", 80000)), toolResultMessage(strings.Repeat("b", 12000))})
	seqs := []uint64{1, 2, 3, 4}
	out := neg.prune(msgs, seqs, 32768, 19661, time.Now())
	if estimateMessagesTokens(out) >= estimateMessagesTokens(msgs) {
		t.Fatalf("expected negative ttl override to disable warm guard")
	}
}
