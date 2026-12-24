package ecosystem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"really-light-agent/internal/session"
	"strings"
)

type ManagedItem struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Enabled     bool   `json:"enabled"`
}
type managedConfig struct {
	Disabled map[string]bool `json:"disabled"`
	MCP      []MCPServer     `json:"mcp"`
}

func (m *Manager) loadManaged() (managedConfig, error) {
	c := managedConfig{Disabled: map[string]bool{}}
	b, err := os.ReadFile(filepath.Join(m.root, "ecosystem.json"))
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if c.Disabled == nil {
		c.Disabled = map[string]bool{}
	}
	return c, nil
}
func (m *Manager) saveManaged(c managedConfig) error {
	if err := os.MkdirAll(m.root, 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(m.root, ".ecosystem-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(m.root, "ecosystem.json"))
}
func (m *Manager) enabled(kind, name string) bool {
	c, e := m.loadManaged()
	return e == nil && !c.Disabled[kind+":"+name]
}
func (m *Manager) ManagedList(ctx context.Context, kind string) ([]ManagedItem, error) {
	c, err := m.loadManaged()
	if err != nil {
		return nil, err
	}
	items, err := m.Discover(ctx, session.Request{})
	if err != nil {
		return nil, err
	}
	var out []ManagedItem
	for _, i := range items {
		if i.Kind == kind {
			out = append(out, ManagedItem{Kind: i.Kind, Name: i.Name, Description: i.Description, Enabled: !c.Disabled[i.Kind+":"+i.Name]})
		}
	}
	return out, nil
}
func (m *Manager) SetEnabled(kind, name string, enabled bool) error {
	items, err := m.ManagedList(context.Background(), kind)
	if err != nil {
		return err
	}
	found := false
	for _, i := range items {
		if i.Name == name {
			found = true
			break
		}
	}
	if !found {
		return os.ErrNotExist
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.loadManaged()
	if err != nil {
		return err
	}
	if enabled {
		delete(c.Disabled, kind+":"+name)
	} else {
		c.Disabled[kind+":"+name] = true
	}
	if err = m.saveManaged(c); err != nil {
		return err
	}
	if kind == "mcp" {
		suffix := "\x00" + name
		for key := range m.toolCache {
			if strings.HasSuffix(key, suffix) {
				delete(m.toolCache, key)
			}
		}
		if !enabled {
			for key, client := range m.clients {
				if strings.HasSuffix(key, suffix) {
					_ = client.Close()
					delete(m.clients, key)
				}
			}
		}
	}
	return nil
}
func (m *Manager) InstallSkill(source, name string) error {
	if !filepath.IsAbs(source) {
		return errors.New("skill source must be an absolute directory")
	}
	if name == "" {
		// Default to the SKILL.md frontmatter name so the install directory
		// and every list surface agree on one identity. Fall back to the
		// source directory's base name when the frontmatter name is missing
		// or unusable as a directory name.
		if fm, _, e := metadata(filepath.Join(source, "SKILL.md")); e == nil && validName(fm) {
			name = fm
		} else {
			name = filepath.Base(filepath.Clean(source))
		}
	}
	if !validName(name) {
		return errors.New("invalid skill name")
	}
	if _, _, err := metadata(filepath.Join(source, "SKILL.md")); err != nil {
		return err
	}
	parent := filepath.Join(m.root, ".agents", "skills")
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	dest := filepath.Join(parent, name)
	if _, err := os.Lstat(dest); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	temp, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	if err = copyDir(source, temp); err != nil {
		return err
	}
	return os.Rename(temp, dest)
}
func (m *Manager) RegisterMCP(s MCPServer) error {
	if !validName(s.Name) {
		return errors.New("invalid server name")
	}
	switch s.Transport {
	case "stdio":
		if strings.TrimSpace(s.Command) == "" || s.URL != "" {
			return errors.New("stdio requires command")
		}
	case "http":
		if _, err := safeMCPURL(s.URL); err != nil {
			return err
		}
		if s.Command != "" {
			return errors.New("http cannot include command")
		}
	default:
		return errors.New("transport must be stdio or http")
	}
	s.Trusted = true
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.loadManaged()
	if err != nil {
		return err
	}
	for _, v := range append(append([]MCPServer{}, m.mcp...), c.MCP...) {
		if v.Name == s.Name {
			return fmt.Errorf("MCP server already exists")
		}
	}
	c.MCP = append(c.MCP, s)
	return m.saveManaged(c)
}
