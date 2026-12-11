// Package ecosystem discovers skills and configured MCP descriptors without
// eagerly starting external processes.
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
	home    string
	noHome  bool // suppress the implicit ~/.agents/skills scan (tests/hermetic setups)
	skills  []string
	mcp     []MCPServer
	mu      sync.Mutex
	clients map[string]*mcp.ClientSession
}

func New(root string) *Manager {
	home, _ := os.UserHomeDir()
	return &Manager{root: root, home: home, clients: make(map[string]*mcp.ClientSession)}
}

// SetHome overrides the home directory used for the implicit ~/.agents/skills
// scan. Passing an empty string disables the home scan entirely.
func (m *Manager) SetHome(home string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.home = home
}

// defaultSkillPaths returns the implicitly scanned skill directories: the
// state root's .agents/skills plus the user-level ~/.agents/skills convention
// (mirrors ~/.claude/skills style user-level discovery). Extra operator
// configured paths are appended separately via AddSkillPath.
func (m *Manager) defaultSkillPaths() []string {
	paths := []string{filepath.Join(m.root, ".agents", "skills")}
	if m.home != "" && !m.noHome {
		paths = append(paths, filepath.Join(m.home, ".agents", "skills"))
	}
	return paths
}
func (m *Manager) AddSkillPath(path string) { m.skills = append(m.skills, path) }
func (m *Manager) AddMCP(s MCPServer)       { m.mcp = append(m.mcp, s) }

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
	managed, err := m.loadManaged()
	if err != nil {
		return "", err
	}
	servers := append(append([]MCPServer{}, m.mcp...), managed.MCP...)
	for i := range servers {
		if servers[i].Name == server {
			cfg = &servers[i]
			break
		}
	}
	if cfg == nil || !cfg.Trusted || !m.enabled("mcp", server) {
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
	managed, err := m.loadManaged()
	if err != nil {
		return nil, err
	}
	servers := append(append([]MCPServer{}, m.mcp...), managed.MCP...)
	for i := range servers {
		if servers[i].Name == server {
			cfg = &servers[i]
			break
		}
	}
	if cfg == nil || !cfg.Trusted || !m.enabled("mcp", server) {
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
	// Plain http endpoints are allowed for local/LAN MCP servers.
	if e != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("MCP endpoint must use http or https")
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
	paths := m.defaultSkillPaths()
	paths = append(paths, m.skills...)
	for _, base := range paths {
		ents, _ := os.ReadDir(base)
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(base, e.Name(), "SKILL.md")
			_, desc, err := metadata(p)
			if err != nil {
				continue
			}
			// The directory name is the canonical skill identity: it is what
			// the xd:// URI, Read, and the managed list all use. The
			// frontmatter name may differ; showing it here would make the
			// discover list disagree with every other surface.
			out = append(out, Item{Kind: "skill", Name: e.Name(), Description: desc, URI: "xd://skills/" + e.Name()})
		}
	}
	cfg, err := m.loadManaged()
	if err != nil {
		return nil, err
	}
	for _, s := range append(append([]MCPServer{}, m.mcp...), cfg.MCP...) {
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
		if !m.enabled("skill", parts[1]) {
			return nil, os.ErrNotExist
		}
		base := m.skillDir(parts[1])
		if base == "" {
			return nil, os.ErrNotExist
		}
		p := filepath.Join(base, "SKILL.md")
		return bounded(p)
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
// SkillContent returns the bounded SKILL.md content of an enabled skill,
// addressed by its canonical directory name (the xd://skills/<name>
// identity). It is the internal read path used to expand @skill references
// in prompts; disabled and unknown skills report false.
func (m *Manager) SkillContent(name string) (string, bool) {
	if !m.enabled("skill", name) {
		return "", false
	}
	base := m.skillDir(name)
	if base == "" {
		return "", false
	}
	b, e := bounded(filepath.Join(base, "SKILL.md"))
	if e != nil {
		return "", false
	}
	return string(b), true
}

func (m *Manager) skillDir(name string) string {
	if name == "" || strings.Contains(name, "/") || name == "." || name == ".." {
		return ""
	}
	for _, base := range append(m.defaultSkillPaths(), m.skills...) {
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
