// Package ecosystem discovers skills and manages trusted MCP server
// connections and tool schemas.
package ecosystem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/session"
)

const maxResource = 512 * 1024

type Item struct {
	Kind        string          `json:"kind,omitempty"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}
type MCPServer struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"`
	Command   string            `json:"command,omitempty"`
	URL       string            `json:"url,omitempty"`
	Trusted   bool              `json:"trusted"`
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// ServerTools holds the discovered MCP tools for a single enabled server.
type ServerTools struct {
	Server string
	Tools  []*mcp.Tool
}

type Manager struct {
	root      string
	home      string
	noHome    bool // suppress the implicit ~/.agents/skills scan (tests/hermetic setups)
	skills    []string
	mcp       []MCPServer
	mu        sync.Mutex
	clients   map[string]*mcp.ClientSession
	toolCache map[string][]*mcp.Tool
	mcpErrors map[string]string
}

func New(root string) *Manager {
	home, _ := os.UserHomeDir()
	return &Manager{
		root:      root,
		home:      home,
		clients:   make(map[string]*mcp.ClientSession),
		toolCache: make(map[string][]*mcp.Tool),
		mcpErrors: make(map[string]string),
	}
}

func (m *Manager) setMCPError(server string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mcpErrors == nil {
		m.mcpErrors = make(map[string]string)
	}
	if err == nil {
		delete(m.mcpErrors, server)
		return
	}
	m.mcpErrors[server] = err.Error()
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

func (m *Manager) findTrustedEnabledMCP(server string) (*MCPServer, error) {
	managed, err := m.loadManaged()
	if err != nil {
		return nil, err
	}
	if managed.Disabled["mcp:"+server] {
		return nil, errors.New("untrusted or unknown MCP server")
	}
	for i := range m.mcp {
		if m.mcp[i].Name == server && m.mcp[i].Trusted {
			s := m.mcp[i]
			return &s, nil
		}
	}
	for i := range managed.MCP {
		if managed.MCP[i].Name == server && managed.MCP[i].Trusted {
			s := managed.MCP[i]
			return &s, nil
		}
	}
	return nil, errors.New("untrusted or unknown MCP server")
}

// CallMCP invokes a tool on a trusted, enabled MCP server after authorization.
func (m *Manager) CallMCP(ctx context.Context, req session.Request, server, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	if req.Authorize == nil {
		return nil, errors.New("authorization required")
	}
	argsBlob, _ := json.Marshal(args)
	if len(argsBlob) == 0 {
		argsBlob = []byte("{}")
	}
	ok, e := req.Authorize(ctx, "mcp.call", fmt.Sprintf("MCP %s tool %s args %s", server, tool, string(argsBlob)))
	if e != nil || !ok {
		if e != nil {
			return nil, e
		}
		return nil, session.ErrPermissionDenied
	}
	cfg, err := m.findTrustedEnabledMCP(server)
	if err != nil {
		return nil, err
	}
	cs, _, err := m.ensureMCP(ctx, req.SessionID, server, cfg)
	if err != nil {
		return nil, err
	}
	return cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
}

// EnabledMCPTools returns the discovered tools for every trusted and enabled
// MCP server, spawning connections and paginating ListTools on first access
// and caching the results per session until toggled or closed. Failures on an
// individual server are returned as warnings rather than blocking other servers.
func (m *Manager) EnabledMCPTools(ctx context.Context, sessionID string) ([]ServerTools, []string, error) {
	managed, err := m.loadManaged()
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool)
	var enabled []MCPServer
	for _, s := range append(append([]MCPServer{}, m.mcp...), managed.MCP...) {
		if !s.Trusted || managed.Disabled["mcp:"+s.Name] || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		enabled = append(enabled, s)
	}
	sort.Slice(enabled, func(i, j int) bool { return enabled[i].Name < enabled[j].Name })

	out := make([]ServerTools, 0, len(enabled))
	var warnings []string
	for i := range enabled {
		srv := enabled[i]
		_, tools, err := m.ensureMCP(ctx, sessionID, srv.Name, &srv)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("MCP server %q failed to load tools: %v", srv.Name, err))
			continue
		}
		out = append(out, ServerTools{Server: srv.Name, Tools: tools})
	}
	return out, warnings, nil
}

// RefreshMCP invalidates cached schemas for server in sessionID and, if the
// server is trusted and enabled, eagerly connects and lists its tools.
func (m *Manager) RefreshMCP(ctx context.Context, sessionID, server string) error {
	m.invalidateMCP(server)
	cfg, err := m.findTrustedEnabledMCP(server)
	if err != nil {
		return nil
	}
	_, _, err = m.ensureMCP(ctx, sessionID, server, cfg)
	return err
}

func (m *Manager) invalidateMCP(server string) {
	suffix := "\x00" + server
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, client := range m.clients {
		if strings.HasSuffix(key, suffix) {
			_ = client.Close()
			delete(m.clients, key)
		}
	}
	for key := range m.toolCache {
		if strings.HasSuffix(key, suffix) {
			delete(m.toolCache, key)
		}
	}
}

func (m *Manager) ensureMCP(ctx context.Context, sessionID, server string, cfg *MCPServer) (*mcp.ClientSession, []*mcp.Tool, error) {
	key := sessionID + "\x00" + server
	m.mu.Lock()
	cs := m.clients[key]
	tools, hasTools := m.toolCache[key]
	m.mu.Unlock()
	if cs != nil && hasTools {
		return cs, tools, nil
	}
	if cs == nil {
		var err error
		cs, err = m.connectMCP(ctx, cfg)
		if err != nil {
			m.setMCPError(server, err)
			return nil, nil, err
		}
		tools, err = listAllTools(ctx, cs)
		if err != nil {
			_ = cs.Close()
			m.setMCPError(server, err)
			return nil, nil, err
		}
		m.mu.Lock()
		if existing := m.clients[key]; existing != nil {
			existingTools, ok := m.toolCache[key]
			m.mu.Unlock()
			_ = cs.Close()
			if ok {
				return existing, existingTools, nil
			}
			return existing, tools, nil
		}
		m.clients[key] = cs
		m.toolCache[key] = tools
		m.mu.Unlock()
		m.setMCPError(server, nil)
		return cs, tools, nil
	}
	tools, err := listAllTools(ctx, cs)
	if err != nil {
		m.setMCPError(server, err)
		return nil, nil, err
	}
	m.mu.Lock()
	m.toolCache[key] = tools
	m.mu.Unlock()
	m.setMCPError(server, nil)
	return cs, tools, nil
}

func listAllTools(ctx context.Context, cs *mcp.ClientSession) ([]*mcp.Tool, error) {
	var all []*mcp.Tool
	var cursor string
	seenCursors := make(map[string]bool)
	for {
		var params *mcp.ListToolsParams
		if cursor != "" {
			params = &mcp.ListToolsParams{Cursor: cursor}
		}
		res, err := cs.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" || seenCursors[res.NextCursor] {
			break
		}
		seenCursors[res.NextCursor] = true
		cursor = res.NextCursor
	}
	return all, nil
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, v := range h.headers {
		clone.Header.Set(k, v)
	}
	base := h.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func (m *Manager) connectMCP(ctx context.Context, cfg *MCPServer) (*mcp.ClientSession, error) {
	var tr mcp.Transport
	if cfg.Command != "" {
		parts, err := splitCommandArgs(cfg.Command)
		if err != nil {
			return nil, err
		}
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
		st := &mcp.StreamableClientTransport{Endpoint: u}
		if len(cfg.Headers) > 0 {
			st.HTTPClient = &http.Client{Transport: &headerRoundTripper{headers: cfg.Headers}}
		}
		tr = st
	}
	return mcp.NewClient(&mcp.Implementation{Name: "really-light-agent", Version: "0.1"}, nil).Connect(ctx, tr, nil)
}

// splitCommandArgs splits a shell-style command string into argv tokens,
// respecting single quotes, double quotes, and backslash escapes.
func splitCommandArgs(command string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inToken := false
	var quote rune
	escaped := false

	for _, r := range command {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if quote != 0 {
			if r == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
			continue
		}
		switch {
		case r == '\\':
			escaped = true
			inToken = true
		case r == '\'' || r == '"':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if escaped {
		return nil, errors.New("unterminated escape in MCP command")
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote in MCP command")
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}
func safeMCPURL(raw string) (string, error) {
	u, e := url.Parse(raw)
	// Plain http endpoints are allowed for local/LAN MCP servers.
	if e != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("MCP endpoint must use http or https")
	}
	return raw, nil
}
// EvictSession closes and removes cached MCP clients and tool schemas for sessionID.
func (m *Manager) EvictSession(sessionID string) {
	if sessionID == "" {
		return
	}
	prefix := sessionID + "\x00"
	m.mu.Lock()
	var toClose []*mcp.ClientSession
	for key, client := range m.clients {
		if strings.HasPrefix(key, prefix) {
			toClose = append(toClose, client)
			delete(m.clients, key)
		}
	}
	for key := range m.toolCache {
		if strings.HasPrefix(key, prefix) {
			delete(m.toolCache, key)
		}
	}
	m.mu.Unlock()
	for _, client := range toClose {
		_ = client.Close()
	}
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
	for k := range m.toolCache {
		delete(m.toolCache, k)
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
			// The directory name is the canonical skill identity that
			// SkillContent and the managed list both use.
			out = append(out, Item{Kind: "skill", Name: e.Name(), Description: desc})
		}
	}
	cfg, err := m.loadManaged()
	if err != nil {
		return nil, err
	}
	for _, s := range append(append([]MCPServer{}, m.mcp...), cfg.MCP...) {
		if s.Trusted {
			out = append(out, Item{Kind: "mcp", Name: s.Name, Description: s.Transport})
		}
	}
	return out, nil
}

// SkillContent returns the bounded SKILL.md content of an enabled skill,
// addressed by its canonical directory name. It is the internal read path used
// to expand @skill references in prompts; disabled and unknown skills report false.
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
