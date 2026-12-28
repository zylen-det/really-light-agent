package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
		// 4. read b.go -> later read b.go returns "unchanged" => r4 must NOT be superseded
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "r4", ToolName: "read", Input: `{"path":"b.go"}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "r4", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("d", 400)}},
		}},
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ToolCallPart{ToolCallID: "r5", ToolName: "read", Input: `{"path":"b.go","revision":"abc"}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "r5", Output: fantasy.ToolResultOutputContentText{Text: "unchanged"}},
		}},
		// 5. write c.go supersedes earlier read c.go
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
	if _, ok := sup["r4"]; ok {
		t.Fatalf("r4 should not be superseded by unchanged r5, got %+v", sup)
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
			{toolName: "edit", toolArgs: func(revA, _ string) string {
				return fmt.Sprintf(`{"path":"a.go","revision":%q,"edits":[{"start":1,"end":1,"content":"func alpha001() int { return 999 // edited }"}]}`, revA)
			}},
			{toolName: "read", toolArgs: func(_, _ string) string { return `{"path":"a.go"}` }},
			// Verify b.go was NOT pruned so revision check returns "unchanged"
			{toolName: "read", toolArgs: func(_, revB string) string {
				return fmt.Sprintf(`{"path":"b.go","revision":%q}`, revB)
			}},
			// Edit a.go again and re-read a.go to trigger a second superseded chain
			{toolName: "edit", toolArgs: func(revA, _ string) string {
				return fmt.Sprintf(`{"path":"a.go","revision":%q,"edits":[{"start":2,"end":2,"content":"func alpha002() int { return 888 // edited }"}]}`, revA)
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
		toolArgs: func(_, revB string) string {
			return fmt.Sprintf(`{"path":"b.go","revision":%q}`, revB)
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

	// Verify Turn 2 (after cold TTL) pruned both earlier reads of a.go while keeping b.go unpruned
	lastPrompt := lm.callPrompts[len(lm.callPrompts)-1]
	supA := 0
	bUnchanged := false
	for _, msg := range lastPrompt {
		for _, p := range msg.Content {
			if tr, ok := p.(fantasy.ToolResultPart); ok {
				if txt, ok := tr.Output.(fantasy.ToolResultOutputContentText); ok {
					if strings.HasPrefix(txt.Text, "[Superseded - ~") && strings.Contains(txt.Text, "a.go") {
						supA++
					}
					if txt.Text == "unchanged" {
						bUnchanged = true
					}
				}
			}
		}
	}
	if supA < 2 {
		t.Fatalf("expected at least 2 superseded reads of a.go to be pruned, got %d", supA)
	}
	if !bUnchanged {
		t.Fatal("expected b.go revision check to return unchanged (b.go must remain unpruned)")
	}
}

func TestSupersededPruningAdaptsToCacheMissE2E(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0755); err != nil {
		t.Fatal(err)
	}
	var linesA []string
	for i := 1; i <= 120; i++ {
		linesA = append(linesA, fmt.Sprintf("func alpha%03d() int { return %d // padding to simulate realistic source file }", i, i))
	}
	if err := os.WriteFile(filepath.Join(workDir, "a.go"), []byte(strings.Join(linesA, "\n")), 0644); err != nil {
		t.Fatal(err)
	}
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	// Model claims a 5m TTL, but the simulated endpoint returns CacheReadTokens=0 (cache miss).
	model := ModelInfo{ID: "uncached", ContextWindow: 32768, CacheTTLSeconds: 300}
	if err = cat.Add(OpenAICompatible("local", "http://127.0.0.1:1", []ModelInfo{model})); err != nil {
		t.Fatal(err)
	}

	lm := &cacheSimModel{
		disableCache: true,
		script: []cacheSimStep{
			{toolName: "read", toolArgs: func(_, _ string) string { return `{"path":"a.go"}` }},
			{toolName: "edit", toolArgs: func(revA, _ string) string {
				return fmt.Sprintf(`{"path":"a.go","revision":%q,"edits":[{"start":1,"end":1,"content":"func alpha001() int { return 999 // edited }"}]}`, revA)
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
	cache := &session.PromptCache{Model: "local/uncached"}
	if err := runner.Run(context.Background(), session.Request{
		Model:       "local/uncached",
		CWD:         workDir,
		PromptCache: cache,
		Prompt:      "read, edit, read a.go",
		PromptSeq:   1,
		Authorize:   func(context.Context, string, string) (bool, error) { return true, nil },
	}, func(session.Event) {}); err != nil {
		t.Fatal(err)
	}
	for _, line := range lm.logs {
		t.Log(line)
	}
	if !cache.LastCacheKnown || cache.LastCacheHit {
		t.Fatalf("expected LastCacheKnown=true, LastCacheHit=false; got known=%v hit=%v", cache.LastCacheKnown, cache.LastCacheHit)
	}
	// On the final step (after the 2nd read), step 2+ already saw CacheReadTokens=0
	// so the earlier read of a.go should be pruned immediately without waiting for TTL.
	lastPrompt := lm.callPrompts[len(lm.callPrompts)-1]
	supCount := 0
	for _, msg := range lastPrompt {
		for _, p := range msg.Content {
			if tr, ok := p.(fantasy.ToolResultPart); ok {
				if txt, ok := tr.Output.(fantasy.ToolResultOutputContentText); ok && strings.HasPrefix(txt.Text, "[Superseded - ~") {
					supCount++
				}
			}
		}
	}
	if supCount != 1 {
		t.Fatalf("expected 1 superseded read pruned immediately after cache miss, got %d", supCount)
	}
}
