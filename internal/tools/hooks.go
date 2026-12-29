package tools

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"charm.land/fantasy"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/session"
)

//go:embed rtk_hook.sh
var rtkHookScript string

// PreToolHook runs before a tool executes. It may inspect or rewrite the
// ToolCall (for example, rewriting a shell command) or return an error to block
// execution. Hooks may also return an updated context (e.g. with permission notes).
type PreToolHook func(ctx context.Context, req session.Request, call *fantasy.ToolCall) (context.Context, error)

// PostToolHook runs after a tool executes and may inspect or transform the
// ToolResponse.
type PostToolHook func(ctx context.Context, req session.Request, call fantasy.ToolCall, resp *fantasy.ToolResponse, err error) error

// HookEntry defines a declarative command hook compatible with Crush/Claude
// hook configuration (PreToolUse / PostToolUse / TurnEnd).
type HookEntry struct {
	Name    string `json:"name,omitempty"`
	Matcher string `json:"matcher,omitempty"`
	Command string `json:"command"`
}

// HooksConfig holds declarative hook lists. It accepts both top-level
// PreToolUse/PostToolUse/TurnEnd fields and nested {"hooks": {...}} wrappers.
type HooksConfig struct {
	PreToolUse  []HookEntry `json:"PreToolUse,omitempty"`
	PostToolUse []HookEntry `json:"PostToolUse,omitempty"`
	TurnEnd     []HookEntry `json:"TurnEnd,omitempty"`
	Stop        []HookEntry `json:"Stop,omitempty"`
}

type hooksFileWrapper struct {
	Hooks *HooksConfig `json:"hooks,omitempty"`
	HooksConfig
}

type extensionInfo struct {
	Name        string
	Description string
}

type permissionNoteKey struct{}
type originalCommandKey struct{}

// WithOriginalCommand attaches the pre-rewrite command string to ctx.
// If ctx already carries an original command from an earlier hook, it is preserved.
func WithOriginalCommand(ctx context.Context, cmd string) context.Context {
	if cmd == "" || originalCommand(ctx) != "" {
		return ctx
	}
	return context.WithValue(ctx, originalCommandKey{}, cmd)
}

func originalCommand(ctx context.Context) string {
	v, _ := ctx.Value(originalCommandKey{}).(string)
	return v
}

// WithPermissionNote attaches an extra note to ctx for tools that present an
// authorization prompt (for example, recording an RTK-rewritten command).
func WithPermissionNote(ctx context.Context, note string) context.Context {
	if note == "" {
		return ctx
	}
	if prev := permissionNote(ctx); prev != "" {
		note = prev + "\n" + note
	}
	return context.WithValue(ctx, permissionNoteKey{}, note)
}

func permissionNote(ctx context.Context) string {
	v, _ := ctx.Value(permissionNoteKey{}).(string)
	return v
}

func (s *Set) registerBuiltinRTKHook() {
	const name = "rtk"
	s.registerExtension(name, "PreToolUse (sh): rewrite shell commands via rtk")
	h, err := newCommandPreToolHook(HookEntry{
		Name:    name,
		Matcher: "^(bash|command)$",
		Command: rtkHookScript,
	}, func() bool {
		return s.eco == nil || s.eco.IsEnabled("extension", name)
	})
	if err == nil && h != nil {
		s.AddPreToolHook(h)
	}
}

func (s *Set) registerExtension(name, description string) {
	if name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.extensions {
		if s.extensions[i].Name == name {
			return
		}
	}
	s.extensions = append(s.extensions, extensionInfo{Name: name, Description: description})
}

func (s *Set) extensionList() []ecosystem.ManagedItem {
	s.mu.Lock()
	exts := append([]extensionInfo(nil), s.extensions...)
	s.mu.Unlock()
	out := make([]ecosystem.ManagedItem, 0, len(exts))
	for _, ext := range exts {
		enabled := s.eco == nil || s.eco.IsEnabled("extension", ext.Name)
		health := "enabled"
		if !enabled {
			health = "disabled"
		}
		out = append(out, ecosystem.ManagedItem{
			Kind:        "extension",
			Name:        ext.Name,
			Description: ext.Description,
			Enabled:     enabled,
			Health:      health,
			Removable:   false,
		})
	}
	return out
}

func (s *Set) hasExtension(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ext := range s.extensions {
		if ext.Name == name {
			return true
		}
	}
	return false
}

// LoadHooksFile reads a Crush/Claude-compatible hooks.json (or crush.json)
// file. Missing files return an empty HooksConfig with nil error.
func LoadHooksFile(path string) (HooksConfig, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return HooksConfig{}, nil
	}
	if err != nil {
		return HooksConfig{}, err
	}
	var w hooksFileWrapper
	if err := json.Unmarshal(b, &w); err != nil {
		return HooksConfig{}, err
	}
	if w.Hooks != nil {
		return *w.Hooks, nil
	}
	return w.HooksConfig, nil
}

func hookDisplayName(event string, idx int, entry HookEntry) string {
	if strings.TrimSpace(entry.Name) != "" {
		return strings.TrimSpace(entry.Name)
	}
	base := filepath.Base(strings.Fields(strings.TrimSpace(entry.Command))[0])
	if base != "" && base != "." && base != "/" {
		return fmt.Sprintf("%s:%s#%d", event, base, idx+1)
	}
	return fmt.Sprintf("%s#%d", event, idx+1)
}

// ConfigureHooks registers declarative PreToolUse, PostToolUse, and TurnEnd hooks on s.
func (s *Set) ConfigureHooks(cfg HooksConfig) error {
	for i, entry := range cfg.PreToolUse {
		if strings.TrimSpace(entry.Command) == "" {
			continue
		}
		name := hookDisplayName("PreToolUse", i, entry)
		s.registerExtension(name, fmt.Sprintf("PreToolUse (%s): %s", entry.Matcher, entry.Command))
		h, err := newCommandPreToolHook(entry, func() bool {
			return s.eco == nil || s.eco.IsEnabled("extension", name)
		})
		if err != nil {
			return err
		}
		if h != nil {
			s.AddPreToolHook(h)
		}
	}
	for i, entry := range cfg.PostToolUse {
		if strings.TrimSpace(entry.Command) == "" {
			continue
		}
		name := hookDisplayName("PostToolUse", i, entry)
		s.registerExtension(name, fmt.Sprintf("PostToolUse (%s): %s", entry.Matcher, entry.Command))
		h, err := newCommandPostToolHook(entry, func() bool {
			return s.eco == nil || s.eco.IsEnabled("extension", name)
		})
		if err != nil {
			return err
		}
		if h != nil {
			s.AddPostToolHook(h)
		}
	}
	entries := append(append([]HookEntry(nil), cfg.TurnEnd...), cfg.Stop...)
	for i, entry := range entries {
		cmdStr := expandHookCommand(entry.Command)
		if cmdStr == "" {
			continue
		}
		name := hookDisplayName("TurnEnd", i, entry)
		s.registerExtension(name, "TurnEnd: "+entry.Command)
		s.mu.Lock()
		s.turnEndHooks = append(s.turnEndHooks, func(ctx context.Context, req session.Request, runErr error) {
			if s.eco != nil && !s.eco.IsEnabled("extension", name) {
				return
			}
			payload := map[string]any{
				"hook_event_name": "TurnEnd",
				"session_id":      req.SessionID,
				"cwd":             req.CWD,
			}
			if runErr != nil {
				payload["error"] = runErr.Error()
			}
			_, _, _ = runHookCommand(ctx, req.CWD, cmdStr, payload)
		})
		s.mu.Unlock()
	}
	return nil
}

func compileMatcher(pattern string) (*regexp.Regexp, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, nil
	}
	return regexp.Compile(pattern)
}

func expandHookCommand(command string) string {
	command = strings.TrimSpace(command)
	if strings.HasPrefix(command, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, command[2:])
		}
	}
	return command
}

func newCommandPreToolHook(entry HookEntry, isEnabled func() bool) (PreToolHook, error) {
	re, err := compileMatcher(entry.Matcher)
	if err != nil {
		return nil, err
	}
	cmdStr := expandHookCommand(entry.Command)
	if cmdStr == "" {
		return nil, nil
	}
	return func(ctx context.Context, req session.Request, call *fantasy.ToolCall) (context.Context, error) {
		if call == nil || (isEnabled != nil && !isEnabled()) {
			return ctx, nil
		}
		if re != nil && !re.MatchString(call.Name) {
			return ctx, nil
		}
		var inputObj any
		if call.Input != "" {
			_ = json.Unmarshal([]byte(call.Input), &inputObj)
		}
		if inputObj == nil {
			inputObj = map[string]any{}
		}
		payload := map[string]any{
			"hook_event_name": "PreToolUse",
			"session_id":      req.SessionID,
			"cwd":             req.CWD,
			"tool_name":       call.Name,
			"tool_input":      inputObj,
		}
		stdout, stderr, code := runHookCommand(ctx, req.CWD, cmdStr, payload)
		if code == 2 {
			msg := strings.TrimSpace(stderr)
			if msg == "" {
				msg = "blocked by PreToolUse hook"
			}
			return ctx, errors.New(msg)
		}
		if code != 0 || len(stdout) == 0 {
			return ctx, nil
		}
		var out struct {
			UpdatedInput       map[string]any `json:"updatedInput"`
			ToolInput          map[string]any `json:"tool_input"`
			HookSpecificOutput *struct {
				PermissionDecision       string         `json:"permissionDecision"`
				PermissionDecisionReason string         `json:"permissionDecisionReason"`
				UpdatedInput             map[string]any `json:"updatedInput"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(stdout, &out); err != nil {
			return ctx, nil
		}
		if out.HookSpecificOutput != nil && out.HookSpecificOutput.PermissionDecision == "deny" {
			reason := strings.TrimSpace(out.HookSpecificOutput.PermissionDecisionReason)
			if reason == "" {
				reason = "denied by PreToolUse hook"
			}
			return ctx, errors.New(reason)
		}
		var updated map[string]any
		switch {
		case out.HookSpecificOutput != nil && len(out.HookSpecificOutput.UpdatedInput) > 0:
			updated = out.HookSpecificOutput.UpdatedInput
		case len(out.UpdatedInput) > 0:
			updated = out.UpdatedInput
		case len(out.ToolInput) > 0:
			updated = out.ToolInput
		}
		if len(updated) == 0 {
			return ctx, nil
		}
		merged, _ := inputObj.(map[string]any)
		if merged == nil {
			merged = make(map[string]any, len(updated))
		}
		origCmd, _ := merged["command"].(string)
		for k, v := range updated {
			merged[k] = v
		}
		encoded, err := json.Marshal(merged)
		if err != nil {
			return ctx, nil
		}
		call.Input = string(encoded)
		if newCmd, _ := merged["command"].(string); origCmd != "" && newCmd != "" && newCmd != origCmd {
			ctx = WithOriginalCommand(ctx, origCmd)
			ctx = WithPermissionNote(ctx, "Original: "+origCmd+"\nHook rewrote: "+newCmd)
		}
		return ctx, nil
	}, nil
}

func newCommandPostToolHook(entry HookEntry, isEnabled func() bool) (PostToolHook, error) {
	re, err := compileMatcher(entry.Matcher)
	if err != nil {
		return nil, err
	}
	cmdStr := expandHookCommand(entry.Command)
	if cmdStr == "" {
		return nil, nil
	}
	return func(ctx context.Context, req session.Request, call fantasy.ToolCall, resp *fantasy.ToolResponse, _ error) error {
		if isEnabled != nil && !isEnabled() {
			return nil
		}
		if re != nil && !re.MatchString(call.Name) {
			return nil
		}
		var inputObj any
		if call.Input != "" {
			_ = json.Unmarshal([]byte(call.Input), &inputObj)
		}
		payload := map[string]any{
			"hook_event_name": "PostToolUse",
			"session_id":      req.SessionID,
			"cwd":             req.CWD,
			"tool_name":       call.Name,
			"tool_input":      inputObj,
			"tool_response": map[string]any{
				"content":  resp.Content,
				"is_error": resp.IsError,
			},
		}
		stdout, _, code := runHookCommand(ctx, req.CWD, cmdStr, payload)
		if code != 0 || len(stdout) == 0 {
			return nil
		}
		var out struct {
			UpdatedOutput      *string `json:"updatedOutput"`
			HookSpecificOutput *struct {
				UpdatedOutput *string `json:"updatedOutput"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(stdout, &out); err != nil {
			return nil
		}
		if out.HookSpecificOutput != nil && out.HookSpecificOutput.UpdatedOutput != nil {
			resp.Content = *out.HookSpecificOutput.UpdatedOutput
		} else if out.UpdatedOutput != nil {
			resp.Content = *out.UpdatedOutput
		}
		return nil
	}, nil
}

func runHookCommand(ctx context.Context, dir, command string, payload any) ([]byte, string, int) {
	hookCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	body, _ := json.Marshal(payload)
	cmd := exec.CommandContext(hookCtx, "sh", "-c", command)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, n: 256 * 1024}
	cmd.Stderr = &limitedWriter{w: &stderr, n: 64 * 1024}
	err := cmd.Run()
	if err == nil {
		return bytes.TrimSpace(stdout.Bytes()), stderr.String(), 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return bytes.TrimSpace(stdout.Bytes()), stderr.String(), exit.ExitCode()
	}
	return nil, stderr.String(), 1
}

type hookedTool struct {
	inner fantasy.AgentTool
	req   session.Request
	pre   []PreToolHook
	post  []PostToolHook
}

func (h *hookedTool) Info() fantasy.ToolInfo    { return h.inner.Info() }
func (h *hookedTool) Unwrap() fantasy.AgentTool { return h.inner }
func (h *hookedTool) HasHooks() bool            { return len(h.pre) > 0 || len(h.post) > 0 }
func (h *hookedTool) ProviderOptions() fantasy.ProviderOptions {
	return h.inner.ProviderOptions()
}
func (h *hookedTool) SetProviderOptions(opts fantasy.ProviderOptions) {
	h.inner.SetProviderOptions(opts)
}
func (h *hookedTool) SetParallel(p bool) {
	if x, ok := h.inner.(interface{ SetParallel(bool) }); ok {
		x.SetParallel(p)
	}
}

// RunPre executes pre-tool hooks on call, returning the updated context and
// call. If a pre-hook blocks execution, blockedResp is non-nil.
func (h *hookedTool) RunPre(ctx context.Context, call fantasy.ToolCall) (context.Context, fantasy.ToolCall, *fantasy.ToolResponse) {
	if call.Name == "" {
		call.Name = h.inner.Info().Name
	}
	origInput := call.Input
	for _, fn := range h.pre {
		nextCtx, err := fn(ctx, h.req, &call)
		if err != nil {
			resp := fantasy.NewTextErrorResponse(err.Error())
			return ctx, call, &resp
		}
		if nextCtx != nil {
			ctx = nextCtx
		}
	}
	if call.Input != origInput && originalCommand(ctx) == "" {
		if origCmd := extractCommandField(origInput); origCmd != "" && origCmd != extractCommandField(call.Input) {
			ctx = WithOriginalCommand(ctx, origCmd)
		}
	}
	return ctx, call, nil
}

func extractCommandField(raw string) string {
	if raw == "" {
		return ""
	}
	var obj struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return ""
	}
	return obj.Command
}

// RunInnerAndPost executes the underlying tool and post-tool hooks.
func (h *hookedTool) RunInnerAndPost(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	if call.Name == "" {
		call.Name = h.inner.Info().Name
	}
	resp, err := h.inner.Run(ctx, call)
	for _, fn := range h.post {
		if postErr := fn(ctx, h.req, call, &resp, err); postErr != nil && err == nil {
			err = postErr
		}
	}
	return resp, err
}

func (h *hookedTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	var blocked *fantasy.ToolResponse
	ctx, call, blocked = h.RunPre(ctx, call)
	if blocked != nil {
		return *blocked, nil
	}
	return h.RunInnerAndPost(ctx, call)
}
