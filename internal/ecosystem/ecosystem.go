// Package ecosystem discovers skills, trusted plugin manifests, and configured
// MCP descriptors without eagerly starting external processes.
package ecosystem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/session"
)

const maxResource = 512 * 1024

type Item struct {
	Kind        string          `json:"kind,omitempty"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	URI         string          `json:"uri,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}
type Plugin struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Manifest    string `json:"manifest,omitempty"`
	Trusted     bool   `json:"trusted"`
}
type MCPServer struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"`
	Command   string            `json:"command,omitempty"`
	URL       string            `json:"url,omitempty"`
	Trusted   bool              `json:"trusted"`
	Env       map[string]string `json:"env,omitempty"`
}
type Manager struct {
	root    string
	skills  []string
	plugins []Plugin
	mcp     []MCPServer
	mu      sync.Mutex
	clients map[string]*mcp.ClientSession
}

func New(root string) *Manager {
	return &Manager{root: root, clients: make(map[string]*mcp.ClientSession)}
}
func (m *Manager) AddSkillPath(path string) { m.skills = append(m.skills, path) }
func (m *Manager) AddPlugin(p Plugin)       { m.plugins = append(m.plugins, p) }
func (m *Manager) AddMCP(s MCPServer)       { m.mcp = append(m.mcp, s) }

// LoadPluginManifest loads a local manifest only when the caller explicitly
// marks the path trusted. It never executes plugin code during discovery.
func (m *Manager) LoadPluginManifest(path string, trusted bool) error {
	if !trusted {
		return errors.New("plugin manifest is not trusted")
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	var p Plugin
	if e = json.Unmarshal(b, &p); e != nil {
		return e
	}
	if p.Name == "" {
		return errors.New("plugin manifest has no name")
	}
	p.Manifest = path
	p.Trusted = true
	m.AddPlugin(p)
	return nil
}

func (m *Manager) InstallPlugin(ctx context.Context, req session.Request, source, name string) (Plugin, error) {
	if req.Authorize == nil {
		return Plugin{}, errors.New("authorization required")
	}
	ok, e := req.Authorize(ctx, "plugin.install", fmt.Sprintf("Install plugin %s as %s", source, name))
	if e != nil || !ok {
		if e != nil {
			return Plugin{}, e
		}
		return Plugin{}, errors.New("permission denied")
	}
	if name == "" {
		name = filepath.Base(strings.TrimSuffix(source, "/"))
	}
	if !validName(name) {
		return Plugin{}, errors.New("invalid plugin name")
	}
	dest := filepath.Join(m.root, "plugins", name)
	if filepath.IsAbs(source) {
		st, e := os.Stat(source)
		if e != nil || !st.IsDir() {
			return Plugin{}, errors.New("local plugin source must be a directory")
		}
		if e = os.MkdirAll(dest, 0700); e != nil {
			return Plugin{}, e
		}
		if e = copyDir(source, dest); e != nil {
			return Plugin{}, e
		}
	} else {
		u, e := url.Parse(source)
		if e != nil || u.Scheme != "https" {
			return Plugin{}, errors.New("git plugin source must use HTTPS")
		}
		if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
			return Plugin{}, e
		}
		cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", source, dest)
		if out, e := cmd.CombinedOutput(); e != nil {
			return Plugin{}, fmt.Errorf("git clone: %w: %s", e, out)
		}
	}
	for _, f := range []string{"plugin.json", "manifest.json"} {
		p := filepath.Join(dest, f)
		if _, e := os.Stat(p); e == nil {
			if e = m.LoadPluginManifest(p, true); e != nil {
				return Plugin{}, e
			}
			return m.plugins[len(m.plugins)-1], nil
		}
	}
	return Plugin{}, errors.New("installed plugin has no plugin.json or manifest.json")
}
func validName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\") && !strings.Contains(s, "..")
}
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(src, p)
		if rel == "." {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		return os.WriteFile(target, b, 0600)
	})
}

func (m *Manager) CallMCP(ctx context.Context, req session.Request, server, tool string, args map[string]any) (string, error) {
	if req.Authorize == nil {
		return "", errors.New("authorization required")
	}
	ok, e := req.Authorize(ctx, "mcp.call", fmt.Sprintf("MCP %s tool %s args %v", server, tool, args))
	if e != nil || !ok {
		if e != nil {
			return "", e
		}
		return "", errors.New("permission denied")
	}
	var cfg *MCPServer
	for i := range m.mcp {
		if m.mcp[i].Name == server {
			cfg = &m.mcp[i]
			break
		}
	}
	if cfg == nil || !cfg.Trusted {
		return "", errors.New("untrusted or unknown MCP server")
	}
	key := req.SessionID + "\x00" + server
	m.mu.Lock()
	cs := m.clients[key]
	m.mu.Unlock()
	if cs == nil {
		var tr mcp.Transport
		if cfg.Command != "" {
			parts := strings.Fields(cfg.Command)
			if len(parts) == 0 {
				return "", errors.New("empty MCP command")
			}
			cmd := exec.Command(parts[0], parts[1:]...)
			if cfg.Env != nil {
				cmd.Env = os.Environ()
				for k, v := range cfg.Env {
					cmd.Env = append(cmd.Env, k+"="+v)
				}
			}
			tr = &mcp.CommandTransport{Command: cmd, MaxLineLength: 2 * 1024 * 1024}
		} else {
			u, e := safeMCPURL(cfg.URL)
			if e != nil {
				return "", e
			}
			tr = &mcp.StreamableClientTransport{Endpoint: u}
		}
		cs, e = mcp.NewClient(&mcp.Implementation{Name: "really-light-agent", Version: "0.1"}, nil).Connect(ctx, tr, nil)
		if e != nil {
			return "", e
		}
		if _, e = cs.ListTools(ctx, nil); e != nil {
			cs.Close()
			return "", e
		}
		m.mu.Lock()
		m.clients[key] = cs
		m.mu.Unlock()
	}
	r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if e != nil {
		return "", e
	}
	var out strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			out.WriteString(t.Text)
		}
	}
	return out.String(), nil
}

// ListMCPTools performs lazy discovery and exposes provider schemas through
// the same trust/authorization boundary as calls.
func (m *Manager) ListMCPTools(ctx context.Context, req session.Request, server string) ([]Item, error) {
	if req.Authorize == nil {
		return nil, errors.New("authorization required")
	}
	ok, e := req.Authorize(ctx, "mcp.discover", "List tools for MCP server "+server)
	if e != nil || !ok {
		if e != nil {
			return nil, e
		}
		return nil, errors.New("permission denied")
	}
	var cfg *MCPServer
	for i := range m.mcp {
		if m.mcp[i].Name == server {
			cfg = &m.mcp[i]
			break
		}
	}
	if cfg == nil || !cfg.Trusted {
		return nil, errors.New("untrusted or unknown MCP server")
	}
	key := req.SessionID + "\x00" + server
	m.mu.Lock()
	cs := m.clients[key]
	m.mu.Unlock()
	if cs == nil {
		cs, e = m.connectMCP(ctx, server, cfg, key)
		if e != nil {
			return nil, e
		}
	}
	r, e := cs.ListTools(ctx, nil)
	if e != nil {
		return nil, e
	}
	out := make([]Item, 0, len(r.Tools))
	for _, t := range r.Tools {
		schema, _ := json.Marshal(t.InputSchema)
		out = append(out, Item{Kind: "mcpTool", Name: t.Name, Description: t.Description, URI: "xd://mcp/" + server + "/" + t.Name, Schema: schema})
	}
	return out, nil
}

func (m *Manager) connectMCP(ctx context.Context, server string, cfg *MCPServer, key string) (*mcp.ClientSession, error) {
	var tr mcp.Transport
	if cfg.Command != "" {
		parts := strings.Fields(cfg.Command)
		if len(parts) == 0 {
			return nil, errors.New("empty MCP command")
		}
		cmd := exec.Command(parts[0], parts[1:]...)
		if cfg.Env != nil {
			cmd.Env = os.Environ()
			for k, v := range cfg.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		tr = &mcp.CommandTransport{Command: cmd, MaxLineLength: 2 * 1024 * 1024}
	} else {
		u, e := safeMCPURL(cfg.URL)
		if e != nil {
			return nil, e
		}
		tr = &mcp.StreamableClientTransport{Endpoint: u}
	}
	cs, e := mcp.NewClient(&mcp.Implementation{Name: "really-light-agent", Version: "0.1"}, nil).Connect(ctx, tr, nil)
	if e != nil {
		return nil, e
	}
	m.mu.Lock()
	m.clients[key] = cs
	m.mu.Unlock()
	return cs, nil
}
func safeMCPURL(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("MCP HTTP endpoint must use HTTPS")
	}
	return raw, nil
}
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var first error
	for k, c := range m.clients {
		if e := c.Close(); e != nil && first == nil {
			first = e
		}
		delete(m.clients, k)
	}
	return first
}

func (m *Manager) Discover(ctx context.Context, req session.Request) ([]Item, error) {
	_ = ctx
	var out []Item
	paths := append([]string{filepath.Join(m.root, ".agents", "skills")}, m.skills...)
	for _, base := range paths {
		ents, _ := os.ReadDir(base)
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(base, e.Name(), "SKILL.md")
			name, desc, err := metadata(p)
			if err != nil {
				continue
			}
			out = append(out, Item{Kind: "skill", Name: name, Description: desc, URI: "xd://skills/" + e.Name()})
		}
	}
	for _, p := range m.plugins {
		if p.Trusted {
			out = append(out, Item{Kind: "plugin", Name: p.Name, Description: p.Description, URI: "xd://plugins/" + p.Name})
		}
	}
	for _, s := range m.mcp {
		if s.Trusted {
			out = append(out, Item{Kind: "mcp", Name: s.Name, Description: s.Transport, URI: "xd://mcp/" + s.Name})
		}
	}
	return out, nil
}

func (m *Manager) Read(ctx context.Context, req session.Request, uri string) ([]byte, error) {
	if req.Authorize == nil {
		return nil, errors.New("authorization required")
	}
	ok, e := req.Authorize(ctx, "ecosystem.read", uri)
	if e != nil || !ok {
		if e != nil {
			return nil, e
		}
		return nil, errors.New("permission denied")
	}
	parts := strings.Split(strings.TrimPrefix(uri, "xd://"), "/")
	if len(parts) < 2 {
		return nil, fmt.Errorf("invalid xd URI")
	}
	switch parts[0] {
	case "skills":
		base := m.skillDir(parts[1])
		if base == "" {
			return nil, os.ErrNotExist
		}
		p := filepath.Join(base, "SKILL.md")
		return bounded(p)
	case "plugins":
		for _, p := range m.plugins {
			if p.Name == parts[1] && p.Trusted {
				return bounded(p.Manifest)
			}
		}
	case "mcp":
		if len(parts) >= 3 {
			xs, e := m.ListMCPTools(ctx, req, parts[1])
			if e != nil {
				return nil, e
			}
			for _, x := range xs {
				if x.Name == parts[2] {
					return json.Marshal(x)
				}
			}
		} else {
			xs, e := m.ListMCPTools(ctx, req, parts[1])
			if e != nil {
				return nil, e
			}
			return json.Marshal(xs)
		}
	}
	return nil, os.ErrNotExist
}
func (m *Manager) skillDir(name string) string {
	if name == "" || strings.Contains(name, "/") || name == "." || name == ".." {
		return ""
	}
	for _, base := range append([]string{filepath.Join(m.root, ".agents", "skills")}, m.skills...) {
		p := filepath.Join(base, name)
		if st, e := os.Stat(filepath.Join(p, "SKILL.md")); e == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
func bounded(path string) ([]byte, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	if len(b) > maxResource {
		return b[:maxResource], nil
	}
	return b, nil
}
func metadata(path string) (string, string, error) {
	b, e := bounded(path)
	if e != nil {
		return "", "", e
	}
	s := string(b)
	if !strings.HasPrefix(s, "---") {
		return filepath.Base(filepath.Dir(path)), "", nil
	}
	end := strings.Index(s[3:], "\n---")
	if end < 0 {
		return "", "", fmt.Errorf("invalid skill metadata")
	}
	front := s[3 : 3+end]
	var name, desc string
	for _, line := range strings.Split(front, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), "\"'")
		switch strings.TrimSpace(k) {
		case "name":
			name = v
		case "description":
			desc = v
		}
	}
	if name == "" {
		name = filepath.Base(filepath.Dir(path))
	}
	return name, desc, nil
}
