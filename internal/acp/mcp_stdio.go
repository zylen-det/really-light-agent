package acp

// The ACP v1 contract requires agents to support MCP over stdio.  This small
// adapter deliberately performs only the transport handshake here; tool
// discovery and calls continue through the runtime ecosystem manager.  It
// keeps the child process owned by its session and avoids a global process
// pool, which is important for isolation and predictable shutdown.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"really-light-agent/internal/version"
	"path/filepath"
	"strings"
	"sync"
)

type stdioMCP struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{}
	once  sync.Once
}

func validateUniqueMCPNames(servers []map[string]any) error {
	seen := make(map[string]struct{}, len(servers))
	for _, server := range servers {
		name, _ := server["name"].(string)
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("duplicate MCP server name %q", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

func (h *EditorAdapter) startMCP(ctx context.Context, sessionID, cwd string, servers []map[string]any) error {
	for _, server := range servers {
		proc, err := launchStdioMCP(ctx, cwd, server)
		if err != nil {
			h.stopMCP(sessionID)
			return err
		}
		h.mcpMu.Lock()
		if h.mcp == nil {
			h.mcp = make(map[string][]*stdioMCP)
		}
		h.mcp[sessionID] = append(h.mcp[sessionID], proc)
		h.mcpMu.Unlock()
	}
	return nil
}

func launchStdioMCP(ctx context.Context, cwd string, server map[string]any) (*stdioMCP, error) {
	_ = ctx // The child belongs to the session, not to this short-lived RPC.
	command, _ := server["command"].(string)
	if strings.TrimSpace(command) == "" || !filepath.IsAbs(command) {
		return nil, errors.New("stdio MCP command must be an absolute path")
	}
	args, err := stringList(server["args"])
	if err != nil {
		return nil, fmt.Errorf("stdio MCP args: %w", err)
	}
	cmd := exec.Command(command, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	if env, ok := server["env"]; ok {
		pairs, err := environmentList(env)
		if err != nil {
			return nil, fmt.Errorf("stdio MCP env: %w", err)
		}
		cmd.Env = append(os.Environ(), pairs...)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// MCP stderr is diagnostic data and must never corrupt the ACP stream.
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	proc := &stdioMCP{cmd: cmd, stdin: stdin, done: make(chan struct{})}
	go func() {
		// Drain stdout so a verbose server cannot deadlock on a full pipe.  The
		// handshake response is intentionally not needed by ACP session setup.
		_, _ = io.Copy(io.Discard, stdout)
		_ = cmd.Wait()
		close(proc.done)
	}()

	init := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "really-light-agent", "version": version.Get()},
		},
	}
	b, err := json.Marshal(init)
	if err != nil {
		proc.close()
		return nil, err
	}
	if _, err = stdin.Write(append(b, '\n')); err != nil {
		proc.close()
		return nil, err
	}
	return proc, nil
}

func stringList(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	values, ok := raw.([]any)
	if !ok {
		if valuesTyped, okTyped := raw.([]string); okTyped {
			return append([]string(nil), valuesTyped...), nil
		}
		return nil, errors.New("must be an array of strings")
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		s, ok := value.(string)
		if !ok {
			return nil, errors.New("must be an array of strings")
		}
		out = append(out, s)
	}
	return out, nil
}

func environmentList(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	if values, ok := raw.([]any); ok {
		out := make([]string, 0, len(values))
		for _, value := range values {
			entry, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("must be an array of name/value objects")
			}
			name, nameOK := entry["name"].(string)
			val, valueOK := entry["value"].(string)
			if !nameOK || name == "" || !valueOK {
				return nil, errors.New("must be an array of name/value objects")
			}
			out = append(out, name+"="+val)
		}
		return out, nil
	}
	if values, ok := raw.(map[string]any); ok {
		out := make([]string, 0, len(values))
		for name, value := range values {
			val, ok := value.(string)
			if name == "" || !ok {
				return nil, errors.New("must be an object of string values")
			}
			out = append(out, name+"="+val)
		}
		return out, nil
	}
	return nil, errors.New("must be an environment object or array")
}

func (p *stdioMCP) close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		_ = p.stdin.Close()
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.done
	})
}

func (h *EditorAdapter) stopMCP(sessionID string) {
	h.mcpMu.Lock()
	procs := h.mcp[sessionID]
	delete(h.mcp, sessionID)
	h.mcpMu.Unlock()
	for _, proc := range procs {
		proc.close()
	}
}

// Close releases all MCP children owned by this adapter.  ServeStdio calls
// this through the optional closer interface; long-lived WebSocket servers can
// call it during their normal shutdown path as well.
func (h *EditorAdapter) Close() error {
	h.mcpMu.Lock()
	ids := make([]string, 0, len(h.mcp))
	for id := range h.mcp {
		ids = append(ids, id)
	}
	h.mcpMu.Unlock()
	for _, id := range ids {
		h.stopMCP(id)
	}
	return nil
}
