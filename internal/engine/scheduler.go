package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"charm.land/fantasy"
)

const maxToolConcurrency = 8

type toolClass uint8

const (
	classBarrier toolClass = iota
	classReadOnly
	classReadObserve
	classReadPath
	classWritePath
	classQueue
)

type toolClassification struct {
	class toolClass
	key   string
}

type unwrappableTool interface {
	Unwrap() fantasy.AgentTool
}

type mcpAnnotatedTool interface {
	MCPAnnotations() (isMCP, readOnly, destructive bool)
}

type hookedToolRunner interface {
	RunPre(ctx context.Context, call fantasy.ToolCall) (context.Context, fantasy.ToolCall, *fantasy.ToolResponse)
	RunInnerAndPost(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error)
}

func unwrapAgentTool(t fantasy.AgentTool) fantasy.AgentTool {
	for t != nil {
		u, ok := t.(unwrappableTool)
		if !ok {
			break
		}
		next := u.Unwrap()
		if next == nil || next == t {
			break
		}
		t = next
	}
	return t
}

func canonicalToolPath(cwd, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	p := raw
	if !filepath.IsAbs(p) && cwd != "" {
		p = filepath.Join(cwd, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	// Resolve symlinks on the deepest existing ancestor so new files (e.g. write)
	// share the same canonical path as existing files in symlinked directories.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, make([]string, 0, len(tail))...)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
	return abs
}

func classifyToolCall(cwd string, tool fantasy.AgentTool, call fantasy.ToolCallContent) toolClassification {
	base := unwrapAgentTool(tool)
	if m, ok := base.(mcpAnnotatedTool); ok {
		if isMCP, readOnly, destructive := m.MCPAnnotations(); isMCP {
			if readOnly && !destructive {
				return toolClassification{class: classReadObserve}
			}
			return toolClassification{class: classBarrier}
		}
	}

	name := call.ToolName
	if base != nil && base.Info().Name != "" {
		name = base.Info().Name
	}

	switch name {
	case "read":
		var in struct {
			Path string `json:"path"`
		}
		if json.Unmarshal([]byte(call.Input), &in) == nil {
			if key := canonicalToolPath(cwd, in.Path); key != "" {
				return toolClassification{class: classReadPath, key: key}
			}
		}
		return toolClassification{class: classReadOnly}
	case "edit", "write":
		var in struct {
			Path string `json:"path"`
		}
		if json.Unmarshal([]byte(call.Input), &in) == nil {
			if key := canonicalToolPath(cwd, in.Path); key != "" {
				return toolClassification{class: classWritePath, key: key}
			}
		}
		return toolClassification{class: classBarrier}
	case "web_fetch", "web_search":
		return toolClassification{class: classReadOnly}
	case "command":
		var in struct {
			Parallel bool `json:"parallel"`
		}
		if json.Unmarshal([]byte(call.Input), &in) == nil && in.Parallel {
			return toolClassification{class: classReadObserve}
		}
		return toolClassification{class: classBarrier}
	case "browser":
		return toolClassification{class: classQueue, key: "browser"}
	default:
		return toolClassification{class: classBarrier}
	}
}

func buildToolDependencies(specs []toolClassification) [][]int {
	deps := make([][]int, len(specs))
	lastBarrier := -1
	lastWriteByPath := make(map[string]int)
	readsSinceWriteByPath := make(map[string][]int)
	var writesSinceBarrier []int
	var observesSinceWrite []int
	lastByQueue := make(map[string]int)

	for i, s := range specs {
		var d []int
		addDep := func(j int) {
			if j >= 0 {
				d = append(d, j)
			}
		}

		switch s.class {
		case classBarrier:
			// Wait for all calls since the previous barrier (which transitively
			// includes everything at or before the previous barrier).
			for j := lastBarrier + 1; j < i; j++ {
				addDep(j)
			}
			if len(d) == 0 && lastBarrier >= 0 {
				addDep(lastBarrier)
			}
			lastBarrier = i
			clear(lastWriteByPath)
			clear(readsSinceWriteByPath)
			writesSinceBarrier = nil
			observesSinceWrite = nil
			clear(lastByQueue)

		case classReadOnly:
			addDep(lastBarrier)

		case classReadObserve:
			addDep(lastBarrier)
			for _, w := range writesSinceBarrier {
				addDep(w)
			}
			observesSinceWrite = append(observesSinceWrite, i)

		case classReadPath:
			if w, ok := lastWriteByPath[s.key]; ok {
				addDep(w)
			} else {
				addDep(lastBarrier)
			}
			readsSinceWriteByPath[s.key] = append(readsSinceWriteByPath[s.key], i)

		case classWritePath:
			if w, ok := lastWriteByPath[s.key]; ok {
				addDep(w)
			} else {
				addDep(lastBarrier)
			}
			for _, r := range readsSinceWriteByPath[s.key] {
				addDep(r)
			}
			for _, o := range observesSinceWrite {
				addDep(o)
			}
			lastWriteByPath[s.key] = i
			delete(readsSinceWriteByPath, s.key)
			writesSinceBarrier = append(writesSinceBarrier, i)

		case classQueue:
			if prev, ok := lastByQueue[s.key]; ok {
				addDep(prev)
			} else {
				addDep(lastBarrier)
			}
			lastByQueue[s.key] = i
		}

		deps[i] = d
	}
	return deps
}

type pathLockTable struct {
	mu    sync.Mutex
	locks map[string]*sync.RWMutex
}

func (p *pathLockTable) get(key string) *sync.RWMutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.locks == nil {
		p.locks = make(map[string]*sync.RWMutex)
	}
	rw := p.locks[key]
	if rw == nil {
		rw = &sync.RWMutex{}
		p.locks[key] = rw
	}
	return rw
}

func executeScheduledTools(
	ctx context.Context,
	cwd string,
	toolMap map[string]fantasy.AgentTool,
	calls []fantasy.ToolCallContent,
	onResult func(fantasy.ToolResultContent) error,
) []fantasy.ToolResultContent {
	if len(calls) == 0 {
		return nil
	}

	specs := make([]toolClassification, len(calls))
	for i, c := range calls {
		specs[i] = classifyToolCall(cwd, toolMap[c.ToolName], c)
	}
	deps := buildToolDependencies(specs)

	done := make([]chan struct{}, len(calls))
	for i := range done {
		done[i] = make(chan struct{})
	}
	results := make([]fantasy.ToolResultContent, len(calls))
	sem := make(chan struct{}, maxToolConcurrency)
	pathLocks := &pathLockTable{}
	var barrierMu sync.RWMutex

	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Add(1)
		go func(idx int, tc fantasy.ToolCallContent, initial toolClassification, waitFor []int) {
			defer wg.Done()
			defer close(done[idx])

			for _, dep := range waitFor {
				select {
				case <-done[dep]:
				case <-ctx.Done():
					res := fantasy.ToolResultContent{
						ToolCallID: tc.ToolCallID,
						ToolName:   tc.ToolName,
						Result:     fantasy.ToolResultOutputContentError{Error: ctx.Err()},
					}
					results[idx] = res
					if onResult != nil {
						_ = onResult(res)
					}
					return
				}
			}

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				res := fantasy.ToolResultContent{
					ToolCallID: tc.ToolCallID,
					ToolName:   tc.ToolName,
					Result:     fantasy.ToolResultOutputContentError{Error: ctx.Err()},
				}
				results[idx] = res
				if onResult != nil {
					_ = onResult(res)
				}
				return
			}

			res := executeSingleScheduledTool(ctx, cwd, toolMap, tc, initial, pathLocks, &barrierMu)
			results[idx] = res
			if onResult != nil {
				_ = onResult(res)
			}
		}(i, call, specs[i], deps[i])
	}
	wg.Wait()
	return results
}

func executeSingleScheduledTool(
	ctx context.Context,
	cwd string,
	toolMap map[string]fantasy.AgentTool,
	tc fantasy.ToolCallContent,
	initial toolClassification,
	pathLocks *pathLockTable,
	barrierMu *sync.RWMutex,
) fantasy.ToolResultContent {
	result := fantasy.ToolResultContent{
		ToolCallID:       tc.ToolCallID,
		ToolName:         tc.ToolName,
		ProviderExecuted: false,
	}
	if tc.Invalid {
		result.Result = fantasy.ToolResultOutputContentError{Error: tc.ValidationError}
		return result
	}
	tool, exists := toolMap[tc.ToolName]
	if !exists || tool == nil {
		result.Result = fantasy.ToolResultOutputContentError{Error: errors.New("tool not found: " + tc.ToolName)}
		return result
	}

	call := fantasy.ToolCall{
		ID:    tc.ToolCallID,
		Name:  tc.ToolName,
		Input: tc.Input,
	}

	var (
		toolResp fantasy.ToolResponse
		err      error
	)

	if hr, ok := tool.(hookedToolRunner); ok {
		var blocked *fantasy.ToolResponse
		ctx, call, blocked = runPreSafely(ctx, hr, call)
		if blocked != nil {
			toolResp = *blocked
		} else {
			final := initial
			if call.Input != tc.Input {
				rewritten := tc
				rewritten.Input = call.Input
				final = classifyToolCall(cwd, tool, rewritten)
			}
			unlock := acquirePostHookLocks(final, initial, pathLocks, barrierMu)
			toolResp, err = runToolSafely(ctx, hr.RunInnerAndPost, call)
			unlock()
		}
	} else {
		unlock := acquirePostHookLocks(initial, initial, pathLocks, barrierMu)
		toolResp, err = runToolSafely(ctx, tool.Run, call)
		unlock()
	}

	result.ClientMetadata = toolResp.Metadata
	result.StopTurn = toolResp.StopTurn
	switch {
	case err != nil:
		result.Result = fantasy.ToolResultOutputContentError{Error: err}
	case toolResp.IsError:
		result.Result = fantasy.ToolResultOutputContentError{Error: errors.New(toolResp.Content)}
	case toolResp.Type == "image", toolResp.Type == "media":
		result.Result = fantasy.ToolResultOutputContentMedia{
			Data:      base64.StdEncoding.EncodeToString(toolResp.Data),
			MediaType: toolResp.MediaType,
			Text:      toolResp.Content,
		}
	default:
		result.Result = fantasy.ToolResultOutputContentText{Text: toolResp.Content}
	}
	return result
}

func acquirePostHookLocks(final, initial toolClassification, pathLocks *pathLockTable, barrierMu *sync.RWMutex) func() {
	var unlocks []func()
	// If a pre-hook downgraded a parallel command to a barrier, take an
	// exclusive lock; otherwise take a shared read lock.
	if final.class == classBarrier && initial.class != classBarrier {
		barrierMu.Lock()
		unlocks = append(unlocks, barrierMu.Unlock)
	} else {
		barrierMu.RLock()
		unlocks = append(unlocks, barrierMu.RUnlock)
	}
	if final.key != "" {
		switch final.class {
		case classReadPath:
			rw := pathLocks.get(final.key)
			rw.RLock()
			unlocks = append(unlocks, rw.RUnlock)
		case classWritePath:
			rw := pathLocks.get(final.key)
			rw.Lock()
			unlocks = append(unlocks, rw.Unlock)
		}
	}
	return func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
}

func runPreSafely(ctx context.Context, hr hookedToolRunner, call fantasy.ToolCall) (outCtx context.Context, outCall fantasy.ToolCall, blocked *fantasy.ToolResponse) {
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			resp := fantasy.NewTextErrorResponse(fmt.Sprintf("tool %q pre-hook panicked: %v\n\n%s", call.Name, r, stack))
			outCtx = ctx
			outCall = call
			blocked = &resp
		}
	}()
	return hr.RunPre(ctx, call)
}

func runToolSafely(ctx context.Context, fn func(context.Context, fantasy.ToolCall) (fantasy.ToolResponse, error), call fantasy.ToolCall) (resp fantasy.ToolResponse, err error) {
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			resp = fantasy.NewTextErrorResponse(fmt.Sprintf("tool %q panicked: %v\n\n%s", call.Name, r, stack))
			err = nil
		}
	}()
	return fn(ctx, call)
}

// Ensure os is referenced only if needed; remove unused import if not.
var _ = os.PathSeparator
