package engine_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
)

type fakeStepModel struct {
	mu    sync.Mutex
	calls []fantasy.Call
	steps func(step int, call fantasy.Call) []fantasy.StreamPart
}

func (m *fakeStepModel) Provider() string { return "fake" }
func (m *fakeStepModel) Model() string    { return "fake-model" }
func (m *fakeStepModel) Generate(context.Context, fantasy.Call) (*fantasy.Response, error) {
	return &fantasy.Response{FinishReason: fantasy.FinishReasonStop}, nil
}
func (m *fakeStepModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, nil
}
func (m *fakeStepModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, nil
}
func (m *fakeStepModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	m.mu.Lock()
	step := len(m.calls)
	m.calls = append(m.calls, call)
	m.mu.Unlock()
	parts := m.steps(step, call)
	return func(yield func(fantasy.StreamPart) bool) {
		for _, p := range parts {
			if !yield(p) {
				return
			}
		}
	}, nil
}

func fileRev(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

func allowAll(context.Context, string, string) (bool, error) { return true, nil }

func newE2ERunner(t *testing.T, root string, ts *tools.Set, model fantasy.LanguageModel) *engine.Runner {
	t.Helper()
	return engine.New(root, engine.Config{
		Tools: ts.Tools,
		Factory: func(context.Context, engine.ModelConfig) (fantasy.LanguageModel, error) {
			return model, nil
		},
	})
}

func TestParallelE2E_SameFileEditOrderAndDependentRevision(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.txt")
	bPath := filepath.Join(dir, "b.txt")
	initial := []byte("alpha\nbeta\n")
	if err := os.WriteFile(aPath, initial, 0600); err != nil {
		t.Fatal(err)
	}
	rev0 := fileRev(initial)

	ts := tools.New(dir)
	ts.SetHome("")
	defer ts.Close()

	var mu sync.Mutex
	var trace []string
	var activeOnA atomic.Int32
	ts.AddPreToolHook(func(_ context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
		if call.Name == "edit" && strings.Contains(call.Input, `"a.txt"`) {
			if activeOnA.Add(1) > 1 {
				t.Errorf("concurrent edit on same file a.txt")
			}
		}
		mu.Lock()
		trace = append(trace, "start:"+call.ID)
		mu.Unlock()
		return nil, nil
	})
	ts.AddPostToolHook(func(_ context.Context, _ session.Request, call fantasy.ToolCall, _ *fantasy.ToolResponse, _ error) error {
		if call.Name == "edit" && strings.Contains(call.Input, `"a.txt"`) {
			activeOnA.Add(-1)
		}
		mu.Lock()
		trace = append(trace, "end:"+call.ID)
		mu.Unlock()
		return nil
	})

	var toolResults []fantasy.ToolResultPart
	lm := &fakeStepModel{
		steps: func(step int, call fantasy.Call) []fantasy.StreamPart {
			if step == 0 {
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeToolCall, ID: "e1", ToolCallName: "edit", ToolCallInput: fmt.Sprintf(`{"path":"a.txt","revision":%q,"edits":[{"start":1,"end":1,"content":"ALPHA"}]}`, rev0)},
					{Type: fantasy.StreamPartTypeToolCall, ID: "e2", ToolCallName: "edit", ToolCallInput: fmt.Sprintf(`{"path":"a.txt","revision":%q,"edits":[{"start":2,"end":2,"content":"BETA"}]}`, rev0)},
					{Type: fantasy.StreamPartTypeToolCall, ID: "w1", ToolCallName: "write", ToolCallInput: `{"path":"b.txt","content":"first"}`},
					{Type: fantasy.StreamPartTypeToolCall, ID: "w2", ToolCallName: "write", ToolCallInput: `{"path":"b.txt","content":"second"}`},
					{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
				}
			}
			for _, m := range call.Prompt {
				if m.Role == fantasy.MessageRoleTool {
					for _, p := range m.Content {
						if tr, ok := p.(fantasy.ToolResultPart); ok {
							toolResults = append(toolResults, tr)
						}
					}
				}
			}
			return []fantasy.StreamPart{
				{Type: fantasy.StreamPartTypeTextStart, ID: "t1"},
				{Type: fantasy.StreamPartTypeTextDelta, ID: "t1", Delta: "done"},
				{Type: fantasy.StreamPartTypeTextEnd, ID: "t1"},
				{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop},
			}
		},
	}

	runner := newE2ERunner(t, dir, ts, lm)
	if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
		t.Fatal(err)
	}

	// e1 must complete before e2 starts, and w1 must complete before w2 starts.
	e1End := slices.Index(trace, "end:e1")
	e2Start := slices.Index(trace, "start:e2")
	if e1End < 0 || e2Start < 0 || e1End > e2Start {
		t.Fatalf("expected e1 to finish before e2 starts; trace=%v", trace)
	}
	w1End := slices.Index(trace, "end:w1")
	w2Start := slices.Index(trace, "start:w2")
	if w1End < 0 || w2Start < 0 || w1End > w2Start {
		t.Fatalf("expected w1 to finish before w2 starts; trace=%v", trace)
	}

	// e2 had rev0 which became stale after e1 ran first -> proves sequential dependency.
	if len(toolResults) != 4 {
		t.Fatalf("expected 4 tool results, got %d", len(toolResults))
	}
	if errOut, ok := toolResults[1].Output.(fantasy.ToolResultOutputContentError); !ok || !strings.Contains(errOut.Error.Error(), "stale file revision") {
		t.Fatalf("expected e2 to fail with stale file revision after e1, got: %#v", toolResults[1].Output)
	}
	gotB, _ := os.ReadFile(bPath)
	if string(gotB) != "second" {
		t.Fatalf("b.txt = %q, want %q", string(gotB), "second")
	}
}

func TestParallelE2E_ReadAndDifferentFileEditBarrier(t *testing.T) {
	t.Run("multiple reads run in parallel", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("aaa"), 0600)
		_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("bbb"), 0600)

		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var entered atomic.Int32
		allEntered := make(chan struct{})
		ts.AddPreToolHook(func(ctx context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
			if call.Name == "read" {
				if entered.Add(1) == 3 {
					close(allEntered)
				}
				select {
				case <-allEntered:
				case <-time.After(2 * time.Second):
					return nil, fmt.Errorf("barrier timeout: reads did not run in parallel")
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, nil
		})

		lm := &fakeStepModel{
			steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "r1", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "r2", ToolCallName: "read", ToolCallInput: `{"path":"b.txt"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "r3", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}

		runner := newE2ERunner(t, dir, ts, lm)
		if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if entered.Load() != 3 {
			t.Fatalf("entered=%d, want 3", entered.Load())
		}
	})

	t.Run("different file edits run in parallel", func(t *testing.T) {
		dir := t.TempDir()
		a := []byte("old-a\n")
		b := []byte("old-b\n")
		_ = os.WriteFile(filepath.Join(dir, "a.txt"), a, 0600)
		_ = os.WriteFile(filepath.Join(dir, "b.txt"), b, 0600)

		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var entered atomic.Int32
		allEntered := make(chan struct{})
		ts.AddPreToolHook(func(ctx context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
			if call.Name == "edit" {
				if entered.Add(1) == 2 {
					close(allEntered)
				}
				select {
				case <-allEntered:
				case <-time.After(2 * time.Second):
					return nil, fmt.Errorf("barrier timeout: different-file edits did not run in parallel")
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, nil
		})

		lm := &fakeStepModel{
			steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "e1", ToolCallName: "edit", ToolCallInput: fmt.Sprintf(`{"path":"a.txt","revision":%q,"edits":[{"start":1,"end":1,"content":"new-a"}]}`, fileRev(a))},
						{Type: fantasy.StreamPartTypeToolCall, ID: "e2", ToolCallName: "edit", ToolCallInput: fmt.Sprintf(`{"path":"b.txt","revision":%q,"edits":[{"start":1,"end":1,"content":"new-b"}]}`, fileRev(b))},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}

		runner := newE2ERunner(t, dir, ts, lm)
		if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		gotA, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
		gotB, _ := os.ReadFile(filepath.Join(dir, "b.txt"))
		if string(gotA) != "new-a\n" || string(gotB) != "new-b\n" {
			t.Fatalf("unexpected contents a=%q b=%q", string(gotA), string(gotB))
		}
	})
}

func TestParallelE2E_MixedReadEditReadSameFile(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.txt")
	v1 := []byte("v1\n")
	if err := os.WriteFile(aPath, v1, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(aPath, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}

	ts := tools.New(dir)
	ts.SetHome("")
	defer ts.Close()

	var results []fantasy.ToolResultPart
	lm := &fakeStepModel{
		steps: func(step int, call fantasy.Call) []fantasy.StreamPart {
			if step == 0 {
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeToolCall, ID: "r_before", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
					{Type: fantasy.StreamPartTypeToolCall, ID: "e_mid", ToolCallName: "edit", ToolCallInput: fmt.Sprintf(`{"path":"link.txt","revision":%q,"edits":[{"start":1,"end":1,"content":"v2"}]}`, fileRev(v1))},
					{Type: fantasy.StreamPartTypeToolCall, ID: "r_after", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
					{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
				}
			}
			for _, m := range call.Prompt {
				if m.Role == fantasy.MessageRoleTool {
					for _, p := range m.Content {
						if tr, ok := p.(fantasy.ToolResultPart); ok {
							results = append(results, tr)
						}
					}
				}
			}
			return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
		},
	}

	runner := newE2ERunner(t, dir, ts, lm)
	if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
		t.Fatal(err)
	}

	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	rBefore := results[0].Output.(fantasy.ToolResultOutputContentText).Text
	rAfter := results[2].Output.(fantasy.ToolResultOutputContentText).Text
	if !strings.Contains(rBefore, "1:v1") || !strings.Contains(rBefore, fileRev(v1)) {
		t.Fatalf("read before edit should see v1, got: %q", rBefore)
	}
	v2 := []byte("v2\n")
	if !strings.Contains(rAfter, "1:v2") || !strings.Contains(rAfter, fileRev(v2)) {
		t.Fatalf("read after edit should see v2 (via symlink canonicalization), got: %q", rAfter)
	}
}

func TestParallelE2E_CommandModesAndPermissions(t *testing.T) {
	t.Run("unmarked command acts as barrier", func(t *testing.T) {
		dir := t.TempDir()
		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var mu sync.Mutex
		var trace []string
		ts.AddPreToolHook(func(_ context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
			mu.Lock()
			trace = append(trace, "start:"+call.ID)
			mu.Unlock()
			return nil, nil
		})
		ts.AddPostToolHook(func(_ context.Context, _ session.Request, call fantasy.ToolCall, _ *fantasy.ToolResponse, _ error) error {
			mu.Lock()
			trace = append(trace, "end:"+call.ID)
			mu.Unlock()
			return nil
		})

		lm := &fakeStepModel{
			steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "w1", ToolCallName: "write", ToolCallInput: `{"path":"a.txt","content":"hello"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "c1", ToolCallName: "command", ToolCallInput: `{"command":"cat a.txt"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "r1", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}
		runner := newE2ERunner(t, dir, ts, lm)
		if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		want := []string{"start:w1", "end:w1", "start:c1", "end:c1", "start:r1", "end:r1"}
		if !slices.Equal(trace, want) {
			t.Fatalf("trace = %v, want %v", trace, want)
		}
	})

	t.Run("parallel=true commands run concurrently and wait for prior writes", func(t *testing.T) {
		dir := t.TempDir()
		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var entered atomic.Int32
		bothEntered := make(chan struct{})
		ts.AddPreToolHook(func(ctx context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
			if call.Name == "command" {
				if entered.Add(1) == 2 {
					close(bothEntered)
				}
				select {
				case <-bothEntered:
				case <-time.After(2 * time.Second):
					return nil, fmt.Errorf("barrier timeout: parallel=true commands did not run concurrently")
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, nil
		})

		var cmdOut string
		lm := &fakeStepModel{
			steps: func(step int, call fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "w0", ToolCallName: "write", ToolCallInput: `{"path":"a.txt","content":"fresh"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "c1", ToolCallName: "command", ToolCallInput: `{"command":"cat a.txt","parallel":true}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "c2", ToolCallName: "command", ToolCallInput: `{"command":"printf ok","parallel":true}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "w1", ToolCallName: "write", ToolCallInput: `{"path":"a.txt","content":"after"}`},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				for _, m := range call.Prompt {
					if m.Role == fantasy.MessageRoleTool {
						for _, p := range m.Content {
							if tr, ok := p.(fantasy.ToolResultPart); ok && tr.ToolCallID == "c1" {
								if txt, ok := tr.Output.(fantasy.ToolResultOutputContentText); ok {
									cmdOut = txt.Text
								}
							}
						}
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}
		runner := newE2ERunner(t, dir, ts, lm)
		if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if cmdOut != "fresh" {
			t.Fatalf("parallel command saw %q, want %q (after w0, before w1)", cmdOut, "fresh")
		}
		got, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
		if string(got) != "after" {
			t.Fatalf("final a.txt = %q, want %q", string(got), "after")
		}
	})

	t.Run("parallel=true command still requires serialized permission prompts", func(t *testing.T) {
		stateDir := t.TempDir()
		workDir := t.TempDir()
		ts := tools.New(workDir)
		ts.SetHome("")
		defer ts.Close()

		lm := &fakeStepModel{
			steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "c1", ToolCallName: "command", ToolCallInput: `{"command":"echo one","parallel":true}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "c2", ToolCallName: "command", ToolCallInput: `{"command":"echo two","parallel":true}`},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeTextStart, ID: "t1"},
					{Type: fantasy.StreamPartTypeTextDelta, ID: "t1", Delta: "done"},
					{Type: fantasy.StreamPartTypeTextEnd, ID: "t1"},
					{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop},
				}
			},
		}

		runner := newE2ERunner(t, stateDir, ts, lm)
		mgr, err := session.New(stateDir, runner)
		if err != nil {
			t.Fatal(err)
		}
		defer mgr.Close()

		snap, err := mgr.Create(workDir, "fake/m", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := mgr.SetPermissionMode(snap.ID, "ask"); err != nil {
			t.Fatal(err)
		}

		_, ch, unsub, err := mgr.Subscribe(snap.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer unsub()

		if _, err := mgr.Submit(snap.ID, "req-1", "run both", ""); err != nil {
			t.Fatal(err)
		}

		var permCount int
		var done bool
		deadline := time.After(5 * time.Second)
		for !done {
			select {
			case ev := <-ch:
				if ev.Type == "permission" {
					var p session.Permission
					if err := json.Unmarshal(ev.Data, &p); err != nil {
						t.Fatal(err)
					}
					// Verify no second permission prompt is queued while this one is pending.
					select {
					case ev2 := <-ch:
						if ev2.Type == "permission" {
							t.Fatalf("received concurrent permission prompt before resolving first")
						}
						if ev2.Type == "turn_end" {
							done = true
						}
					case <-time.After(30 * time.Millisecond):
					}
					permCount++
					if err := mgr.ResolvePermission(snap.ID, p.ID, true); err != nil {
						t.Fatal(err)
					}
				} else if ev.Type == "turn_end" {
					done = true
				}
			case <-deadline:
				t.Fatalf("timeout waiting for serialized permissions (resolved=%d)", permCount)
			}
		}
		if permCount != 2 {
			t.Fatalf("expected 2 serialized permission prompts, got %d", permCount)
		}
	})
}

func TestParallelE2E_BrowserMCPAndHooks(t *testing.T) {
	t.Run("browser calls are serialized", func(t *testing.T) {
		dir := t.TempDir()
		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var active atomic.Int32
		var maxActive atomic.Int32
		ts.AddPreToolHook(func(_ context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
			if call.Name == "browser" {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				active.Add(-1)
				// Short-circuit actual chromedp launch by returning a controlled error.
				return nil, fmt.Errorf("mock-browser-done")
			}
			return nil, nil
		})

		lm := &fakeStepModel{
			steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "b1", ToolCallName: "browser", ToolCallInput: `{"action":"snapshot"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "b2", ToolCallName: "browser", ToolCallInput: `{"action":"snapshot"}`},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}
		runner := newE2ERunner(t, dir, ts, lm)
		if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if maxActive.Load() != 1 {
			t.Fatalf("expected browser maxActive=1, got %d", maxActive.Load())
		}
	})

	t.Run("hooks preserve classification and protect rewritten paths", func(t *testing.T) {
		dir := t.TempDir()
		a := []byte("aaa\n")
		b := []byte("bbb\n")
		_ = os.WriteFile(filepath.Join(dir, "a.txt"), a, 0600)
		_ = os.WriteFile(filepath.Join(dir, "b.txt"), b, 0600)

		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var readEntered atomic.Int32
		readsParallel := make(chan struct{})
		var activeOnB atomic.Int32
		var maxOnB atomic.Int32

		ts.AddPreToolHook(func(ctx context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
			if call.Name == "read" {
				if readEntered.Add(1) == 2 {
					close(readsParallel)
				}
				select {
				case <-readsParallel:
				case <-time.After(2 * time.Second):
					return nil, fmt.Errorf("hooked reads did not run in parallel")
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if call.Name == "edit" && strings.Contains(call.Input, `"a.txt"`) {
				// Rewrite target path from a.txt to b.txt in pre-hook.
				call.Input = fmt.Sprintf(`{"path":"b.txt","revision":%q,"start":1,"end":1,"content":"from-rewritten"}`, fileRev(b))
			}
			return nil, nil
		})
		ts.AddPostToolHook(func(_ context.Context, _ session.Request, call fantasy.ToolCall, _ *fantasy.ToolResponse, _ error) error {
			if call.Name == "edit" && strings.Contains(call.Input, `"b.txt"`) {
				cur := activeOnB.Add(1)
				for {
					prev := maxOnB.Load()
					if cur <= prev || maxOnB.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				activeOnB.Add(-1)
			}
			return nil
		})

		lm := &fakeStepModel{
			steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "r1", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "r2", ToolCallName: "read", ToolCallInput: `{"path":"b.txt"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "e1", ToolCallName: "edit", ToolCallInput: fmt.Sprintf(`{"path":"a.txt","revision":%q,"edits":[{"start":1,"end":1,"content":"x"}]}`, fileRev(a))},
						{Type: fantasy.StreamPartTypeToolCall, ID: "e2", ToolCallName: "edit", ToolCallInput: fmt.Sprintf(`{"path":"b.txt","revision":%q,"edits":[{"start":1,"end":1,"content":"y"}]}`, fileRev(b))},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}

		runner := newE2ERunner(t, dir, ts, lm)
		if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if maxOnB.Load() != 1 {
			t.Fatalf("expected rewritten path lock to serialize b.txt edits, maxOnB=%d", maxOnB.Load())
		}
	})
}

func TestParallelE2E_MCPAnnotations(t *testing.T) {
	if os.Getenv("RLA_ENGINE_MCP_HELPER") == "1" {
		srv := mcp.NewServer(&mcp.Implementation{Name: "par-srv", Version: "1.0.0"}, nil)
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "ro_ping",
			Description: "read-only ping",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ro-ok"}}}, nil, nil
		})
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "mut_ping",
			Description: "unknown side-effect ping",
		}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "mut-ok"}}}, nil, nil
		})
		_ = srv.Run(context.Background(), &mcp.StdioTransport{})
		return
	}

	dir := t.TempDir()
	ts := tools.New(dir)
	ts.SetHome("")
	defer ts.Close()

	if err := ts.RegisterMCP(ecosystem.MCPServer{
		Name:      "par",
		Transport: "stdio",
		Command:   fmt.Sprintf("%q -test.run ^TestParallelE2E_MCPAnnotations$", os.Args[0]),
		Env:       map[string]string{"RLA_ENGINE_MCP_HELPER": "1"},
	}); err != nil {
		t.Fatal(err)
	}

	var roEntered atomic.Int32
	roBoth := make(chan struct{})
	var mutActive atomic.Int32
	var mutMax atomic.Int32

	ts.AddPreToolHook(func(ctx context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
		if call.Name == "mcp__par__ro_ping" {
			if roEntered.Add(1) == 2 {
				close(roBoth)
			}
			select {
			case <-roBoth:
			case <-time.After(2 * time.Second):
				return nil, fmt.Errorf("readOnlyHint MCP tools did not run in parallel")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if call.Name == "mcp__par__mut_ping" {
			cur := mutActive.Add(1)
			for {
				prev := mutMax.Load()
				if cur <= prev || mutMax.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		return nil, nil
	})
	ts.AddPostToolHook(func(_ context.Context, _ session.Request, call fantasy.ToolCall, _ *fantasy.ToolResponse, _ error) error {
		if call.Name == "mcp__par__mut_ping" {
			mutActive.Add(-1)
		}
		return nil
	})

	lm := &fakeStepModel{
		steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
			if step == 0 {
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeToolCall, ID: "ro1", ToolCallName: "mcp__par__ro_ping", ToolCallInput: `{}`},
					{Type: fantasy.StreamPartTypeToolCall, ID: "ro2", ToolCallName: "mcp__par__ro_ping", ToolCallInput: `{}`},
					{Type: fantasy.StreamPartTypeToolCall, ID: "m1", ToolCallName: "mcp__par__mut_ping", ToolCallInput: `{}`},
					{Type: fantasy.StreamPartTypeToolCall, ID: "m2", ToolCallName: "mcp__par__mut_ping", ToolCallInput: `{}`},
					{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
				}
			}
			return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
		},
	}

	runner := newE2ERunner(t, dir, ts, lm)
	if err := runner.Run(context.Background(), session.Request{SessionID: "mcp-s", CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
		t.Fatal(err)
	}
	if roEntered.Load() != 2 {
		t.Fatalf("roEntered=%d, want 2", roEntered.Load())
	}
	if mutMax.Load() != 1 {
		t.Fatalf("unknown MCP mut_ping max concurrent=%d, want 1", mutMax.Load())
	}
}

func TestParallelE2E_ResultOrderFailureIsolationAndCancel(t *testing.T) {
	t.Run("reverse completion order still returns results in call order", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("first"), 0600)
		_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("second"), 0600)

		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		secondDone := make(chan struct{})
		ts.AddPreToolHook(func(ctx context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
			if strings.Contains(call.Input, `"a.txt"`) {
				select {
				case <-secondDone:
				case <-time.After(2 * time.Second):
					return nil, fmt.Errorf("timeout waiting for second read")
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, nil
		})
		ts.AddPostToolHook(func(_ context.Context, _ session.Request, call fantasy.ToolCall, _ *fantasy.ToolResponse, _ error) error {
			if strings.Contains(call.Input, `"b.txt"`) {
				close(secondDone)
			}
			return nil
		})

		var resultIDs []string
		lm := &fakeStepModel{
			steps: func(step int, call fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "call_0", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "call_1", ToolCallName: "read", ToolCallInput: `{"path":"b.txt"}`},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				for _, m := range call.Prompt {
					if m.Role == fantasy.MessageRoleTool {
						for _, p := range m.Content {
							if tr, ok := p.(fantasy.ToolResultPart); ok {
								resultIDs = append(resultIDs, tr.ToolCallID)
							}
						}
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}
		runner := newE2ERunner(t, dir, ts, lm)
		if err := runner.Run(context.Background(), session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(resultIDs, []string{"call_0", "call_1"}) {
			t.Fatalf("resultIDs = %v, want [call_0 call_1]", resultIDs)
		}
	})

	t.Run("denied tool does not block independent tools", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok-body"), 0600)
		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var results []fantasy.ToolResultPart
		lm := &fakeStepModel{
			steps: func(step int, call fantasy.Call) []fantasy.StreamPart {
				if step == 0 {
					return []fantasy.StreamPart{
						{Type: fantasy.StreamPartTypeToolCall, ID: "deny_0", ToolCallName: "write", ToolCallInput: `{"path":"deny.txt","content":"nope"}`},
						{Type: fantasy.StreamPartTypeToolCall, ID: "ok_1", ToolCallName: "read", ToolCallInput: `{"path":"ok.txt"}`},
						{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
					}
				}
				for _, m := range call.Prompt {
					if m.Role == fantasy.MessageRoleTool {
						for _, p := range m.Content {
							if tr, ok := p.(fantasy.ToolResultPart); ok {
								results = append(results, tr)
							}
						}
					}
				}
				return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop}}
			},
		}
		runner := newE2ERunner(t, dir, ts, lm)
		err := runner.Run(context.Background(), session.Request{
			CWD:    dir,
			Model:  "fake/m",
			Prompt: "go",
			Authorize: func(_ context.Context, tool, _ string) (bool, error) {
				return !strings.Contains(tool, "write"), nil
			},
		}, func(session.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 2 {
			t.Fatalf("expected 2 results, got %d", len(results))
		}
		if _, ok := results[0].Output.(fantasy.ToolResultOutputContentError); !ok {
			t.Fatalf("expected denied write error at index 0, got %#v", results[0].Output)
		}
		if txt, ok := results[1].Output.(fantasy.ToolResultOutputContentText); !ok || !strings.Contains(txt.Text, "ok-body") {
			t.Fatalf("expected ok.txt content at index 1, got %#v", results[1].Output)
		}
	})

	t.Run("context cancel stops in-flight parallel batch", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0600)
		_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0600)
		ts := tools.New(dir)
		ts.SetHome("")
		defer ts.Close()

		var entered atomic.Int32
		bothEntered := make(chan struct{})
		var exited atomic.Int32
		ts.AddPreToolHook(func(ctx context.Context, _ session.Request, _ *fantasy.ToolCall) (context.Context, error) {
			if entered.Add(1) == 2 {
				close(bothEntered)
			}
			<-ctx.Done()
			exited.Add(1)
			return nil, ctx.Err()
		})

		lm := &fakeStepModel{
			steps: func(step int, _ fantasy.Call) []fantasy.StreamPart {
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeToolCall, ID: "r1", ToolCallName: "read", ToolCallInput: `{"path":"a.txt"}`},
					{Type: fantasy.StreamPartTypeToolCall, ID: "r2", ToolCallName: "read", ToolCallInput: `{"path":"b.txt"}`},
					{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
				}
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-bothEntered
			cancel()
		}()

		runner := newE2ERunner(t, dir, ts, lm)
		err := runner.Run(ctx, session.Request{CWD: dir, Model: "fake/m", Prompt: "go", Authorize: allowAll}, func(session.Event) {})
		if err == nil {
			t.Fatal("expected context canceled error")
		}
		if exited.Load() != 2 {
			t.Fatalf("expected both in-flight tools to exit on cancel, exited=%d", exited.Load())
		}
	})
}
