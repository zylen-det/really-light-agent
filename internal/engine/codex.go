package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	codexauth "github.com/joeychilson/openresponses/codex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Read the CLI's model metadata; do not guess limits when it is unavailable.
func codexCachedContextWindow(model string) int64 {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return 0
		}
		root = filepath.Join(home, ".codex")
	}
	data, err := os.ReadFile(filepath.Join(root, "models_cache.json"))
	if err != nil {
		return 0
	}
	var cache struct {
		Models []struct {
			Slug          string `json:"slug"`
			ContextWindow int64  `json:"context_window"`
		} `json:"models"`
	}
	if json.Unmarshal(data, &cache) != nil {
		return 0
	}
	for _, entry := range cache.Models {
		if entry.Slug == model && entry.ContextWindow > 0 {
			return entry.ContextWindow
		}
	}
	return 0
}

// codexClient uses the Codex app-server protocol for model discovery and
// credential refresh; model requests use the Fantasy provider adapter.
type codexClient struct {
	cmd     *exec.Cmd
	input   io.WriteCloser
	scanner *bufio.Scanner
	nextID  int
}
type codexMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func startCodex(ctx context.Context) (*codexClient, error) {
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--listen", "stdio://")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		_ = in.Close()
		return nil, fmt.Errorf("start Codex CLI: %w", err)
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	c := &codexClient{cmd: cmd, input: in, scanner: sc}
	if err = c.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "rla", "version": "0.1.0"}}, nil); err != nil {
		c.close()
		return nil, err
	}
	if err = c.write(map[string]any{"method": "initialized"}); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}
func (c *codexClient) close() {
	_ = c.input.Close()
	if c.cmd.Process != nil {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	}
	_ = c.cmd.Wait()
}
func (c *codexClient) write(v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	b = append(b, '\n')
	_, e = c.input.Write(b)
	return e
}
func (c *codexClient) read() (codexMessage, error) {
	var m codexMessage
	if !c.scanner.Scan() {
		if e := c.scanner.Err(); e != nil {
			return m, e
		}
		return m, io.EOF
	}
	if e := json.Unmarshal(c.scanner.Bytes(), &m); e != nil {
		return m, e
	}
	return m, nil
}
func (c *codexClient) call(method string, params any, result any) error {
	c.nextID++
	id := c.nextID
	if e := c.write(map[string]any{"id": id, "method": method, "params": params}); e != nil {
		return e
	}
	for {
		m, e := c.read()
		if e != nil {
			return fmt.Errorf("Codex %s: %w", method, e)
		}
		if m.Method != "" {
			if len(m.ID) > 0 && string(m.ID) != "null" {
				if e = c.write(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "unsupported client request"}}); e != nil {
					return e
				}
			}
			continue
		}
		if string(m.ID) != fmt.Sprint(id) {
			continue
		}
		if m.Error != nil {
			return fmt.Errorf("Codex %s: %s", method, m.Error.Message)
		}
		if result != nil {
			return json.Unmarshal(m.Result, result)
		}
		return nil
	}
}

// CodexModels queries the installed CLI's current model catalog. When model
// discovery is unavailable, callers can still offer the configured default.
func CodexModels(ctx context.Context) []string {
	if _, err := exec.LookPath("codex"); err != nil {
		return nil
	}
	credentials, err := codexauth.LoadCredentials("")
	if err != nil || credentials.AccessToken == "" {
		return nil
	}
	status, err := exec.CommandContext(ctx, "codex", "login", "status").CombinedOutput()
	if err != nil || !strings.Contains(strings.ToLower(string(status)), "chatgpt") {
		return nil
	}
	models := []string{"codex/default"}
	c, err := startCodex(ctx)
	if err != nil {
		return models
	}
	defer c.close()
	var result struct {
		Data []struct {
			Model string `json:"model"`
			ID    string `json:"id"`
		} `json:"data"`
		Next string `json:"nextCursor"`
	}
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		params := map[string]any{"limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if c.call("model/list", params, &result) != nil {
			break
		}
		for _, item := range result.Data {
			name := item.Model
			if name == "" {
				name = item.ID
			}
			if name != "" {
				models = append(models, "codex/"+name)
			}
		}
		if result.Next == "" || result.Next == cursor {
			break
		}
		cursor = result.Next
	}
	return models
}

// CodexReasoningOptions uses the CLI's model catalog instead of guessing which
// effort levels an account's selected model supports.
func CodexReasoningOptions(ctx context.Context, model string) ([]string, error) {
	if model == "default" {
		var err error
		model, err = codexDefaultModel(ctx)
		if err != nil {
			return nil, err
		}
	}
	c, err := startCodex(ctx)
	if err != nil {
		return nil, err
	}
	defer c.close()
	cursor := ""
	for page := 0; page < 20; page++ {
		var result struct {
			Data []struct {
				ID      string `json:"id"`
				Model   string `json:"model"`
				Efforts []struct {
					Value string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
			Next string `json:"nextCursor"`
		}
		params := map[string]any{"limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if err := c.call("model/list", params, &result); err != nil {
			return nil, err
		}
		for _, item := range result.Data {
			if item.ID == model || item.Model == model {
				var options []string
				for _, effort := range item.Efforts {
					if effort.Value != "" {
						options = append(options, effort.Value)
					}
				}
				return options, nil
			}
		}
		if result.Next == "" || result.Next == cursor {
			break
		}
		cursor = result.Next
	}
	return nil, nil
}
