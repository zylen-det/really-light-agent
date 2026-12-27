package tui

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// paletteItem is intentionally small: the palette is a frontend affordance,
// while command execution remains in commandInput so the TUI and ACP keep one
// command path.
type paletteItem struct {
	name        string
	description string
}

type paletteState struct {
	open     bool
	selected int
	query    string
	parent   string
}

var paletteItems = []paletteItem{
	{name: "new", description: "start a fresh session"},
	{name: "resume", description: "resume another session"},
	{name: "fork", description: "branch the current session"},
	{name: "btw", description: "ask a side question with current context"},
	{name: "steer", description: "redirect the active turn at the next step"},
	{name: "queue", description: "queue a follow-up message after this turn"},
	{name: "tree", description: "show session history"},
	{name: "jumpto", description: "jump to a history position"},
	{name: "model", description: "change the active model"},
	{name: "reasoning", description: "change reasoning effort"},
	{name: "permission", description: "choose ask or yolo"},
	{name: "ps", description: "manage background commands"},
	{name: "compact", description: "toggle compaction for the next turn"},
	{name: "image", description: "attach an image file"},
	{name: "mcp", description: "manage global MCP servers"},
	{name: "skill", description: "manage global skills (/skills alias)"},
	{name: "extension", description: "manage extensions and hooks (/extensions alias)"},
	{name: "connect", description: "connect a model provider"},
	{name: "backend", description: "connect to another ACP backend"},
	{name: "disconnect", description: "detach from daemon (session keeps running)"},
	{name: "settings", description: "show session settings"},
	{name: "theme", description: "manage color themes"},
	{name: "help", description: "show keyboard shortcuts and commands"},
	{name: "exit", description: "quit the TUI"},
}

var paletteSubcommands = map[string][]paletteItem{
	"skill":  {{name: "list", description: "list and toggle skills"}, {name: "install", description: "install a local skill"}},
	"skills": {{name: "list", description: "list and toggle skills"}, {name: "install", description: "install a local skill"}},
	"mcp":        {{name: "list", description: "list and toggle MCP servers"}, {name: "connect", description: "register an MCP server"}},
	"extension":  {{name: "list", description: "list and toggle extensions and hooks"}},
	"extensions": {{name: "list", description: "list and toggle extensions and hooks"}},
	"theme":  {{name: "list", description: "list and select themes"}, {name: "install", description: "install a local theme"}},
}

func helpText() string {
	var lines []string
	lines = append(lines, "Commands")
	for _, item := range paletteItems {
		lines = append(lines, fmt.Sprintf("  %-16s %s", "/"+item.name, item.description))
	}
	lines = append(lines, "", "Shortcuts")
	for _, item := range []paletteItem{
		{"Ctrl+K", "open command palette"},
		{"Ctrl+E", "edit a long prompt"},
		{"Shift+Enter", "insert a newline"},
		{"Ctrl+B", "toggle Vim mode (scroll/search)"},
		{"Ctrl+C", "quit the TUI"},
		{"@skill", "insert an enabled skill reference (skills only)"},
		{"Esc", "cancel active turn"},
	} {
		lines = append(lines, fmt.Sprintf("  %-16s %s", item.name, item.description))
	}
	lines = append(lines, "", "Vim mode")
	for _, item := range []paletteItem{
		{"i / a / Enter", "return to input"},
		{"j / k", "scroll transcript"},
		{"Ctrl+D / Ctrl+U", "scroll half a page"},
		{"gg / G", "scroll to top / bottom"},
		{"/", "search transcript"},
		{"n / N", "next / previous search result"},
	} {
		lines = append(lines, fmt.Sprintf("  %-16s %s", item.name, item.description))
	}
	lines = append(lines, "", "Status bar")
	for _, item := range []paletteItem{
		{"ctx used/max", "context window tokens used / model limit"},
		{"Cache XX%", "cumulative session prompt-cache hit rate"},
		{"YOLO / ASK", "permission mode (auto-allow vs ask)"},
	} {
		lines = append(lines, fmt.Sprintf("  %-16s %s", item.name, item.description))
	}
	return strings.Join(lines, "\n")
}

func (m *Model) openPalette() {
	m.palette.open = true
	m.palette.selected = 0
	m.palette.query = ""
	m.palette.parent = ""
}

func (m *Model) closePalette() {
	m.palette.open = false
	m.palette.selected = 0
	m.palette.query = ""
	m.palette.parent = ""
}

func (m *Model) paletteQuery() string {
	return strings.TrimSpace(m.palette.query)
}

func (m *Model) paletteCommandPart() string {
	part, _, _ := strings.Cut(m.paletteQuery(), " ")
	return part
}

func (m *Model) paletteMatches() []paletteItem {
	query := strings.ToLower(m.paletteCommandPart())
	source := paletteItems
	if m.palette.parent != "" {
		source = paletteSubcommands[m.palette.parent]
	}
	if query == "" {
		return append([]paletteItem(nil), source...)
	}
	items := make([]paletteItem, 0, len(source))
	for _, item := range source {
		if searchRank(query, []string{item.name}, []string{item.description}) >= 0 {
			items = append(items, item)
		}
	}
	// Keep the palette deterministic even if the static list is extended by a
	// provider in the future.
	sort.SliceStable(items, func(i, j int) bool {
		ri := searchRank(query, []string{items[i].name}, []string{items[i].description})
		rj := searchRank(query, []string{items[j].name}, []string{items[j].description})
		if ri != rj {
			return ri < rj
		}
		return items[i].name < items[j].name
	})
	return items
}

func (m *Model) paletteClamp() {
	items := m.paletteMatches()
	if len(items) == 0 {
		m.palette.selected = 0
		return
	}
	if m.palette.selected < 0 {
		m.palette.selected = len(items) - 1
	}
	if m.palette.selected >= len(items) {
		m.palette.selected = 0
	}
}

func (m *Model) paletteMove(delta int) {
	items := m.paletteMatches()
	if len(items) == 0 {
		m.palette.selected = 0
		return
	}
	m.palette.selected = (m.palette.selected + delta) % len(items)
	if m.palette.selected < 0 {
		m.palette.selected += len(items)
	}
}

// paletteKey handles keys while the command palette owns focus. The bool
// reports whether the key was consumed by the palette.
func (m *Model) paletteKey(k tea.Key) (tea.Cmd, bool) {
	if !m.palette.open {
		return nil, false
	}
	switch k.Code {
	case tea.KeyEscape:
		if m.palette.parent != "" {
			m.palette.query = m.palette.parent
			m.palette.parent = ""
			m.palette.selected = 0
			return nil, true
		}
		m.closePalette()
		return nil, true
	case tea.KeyEnter:
		raw := strings.TrimSpace(m.palette.query)
		_, argPart, _ := strings.Cut(raw, " ")
		items := m.paletteMatches()
		parent := m.palette.parent
		var selectedName string
		if len(items) > 0 {
			selectedName = items[m.palette.selected].name
		}
		m.closePalette()

		if len(items) == 0 {
			if raw == "" && parent == "" {
				return nil, true
			}
			full := raw
			if parent != "" {
				full = strings.TrimSpace(parent + " " + raw)
			}
			return m.runSlashCommand("/" + full), true
		}

		name := selectedName
		if parent != "" {
			name = parent + " " + name
		}
		args := strings.TrimSpace(argPart)
		if args == "" && (name == "btw" || name == "steer" || name == "queue" || name == "image") {
			m.input = "/" + name + " "
			m.inputCursor = len([]rune(m.input))
			return nil, true
		}
		if args != "" {
			return m.runSlashCommand("/" + name + " " + args), true
		}
		return m.runSlashCommand("/" + name), true
	case tea.KeyUp:
		m.paletteMove(-1)
		return nil, true
	case tea.KeyDown:
		m.paletteMove(1)
		return nil, true
	case tea.KeyTab:
		if strings.Contains(m.paletteQuery(), " ") {
			return nil, true
		}
		items := m.paletteMatches()
		if len(items) == 0 {
			return nil, true
		}
		m.palette.query = items[m.palette.selected].name
		m.palette.selected = 0
		return nil, true
	case tea.KeyBackspace:
		if m.palette.parent != "" && m.palette.query == "" {
			m.palette.query = m.palette.parent
			m.palette.parent = ""
			m.palette.selected = 0
			return nil, true
		}
		runes := []rune(m.palette.query)
		if len(runes) > 0 {
			m.palette.query = string(runes[:len(runes)-1])
		}
		m.paletteClamp()
		return nil, true
	}
	if k.Text == " " && m.palette.parent == "" && !strings.Contains(m.palette.query, " ") {
		items := m.paletteMatches()
		if len(items) > 0 {
			name := items[m.palette.selected].name
			if _, ok := paletteSubcommands[name]; ok {
				m.palette.parent = name
				m.palette.query = ""
				m.palette.selected = 0
				return nil, true
			}
		}
	}
	if k.Text != "" {
		m.palette.query += k.Text
		m.paletteClamp()
		return nil, true
	}
	return nil, false
}

func (m *Model) paletteLines() []string {
	if !m.palette.open {
		return nil
	}
	items := m.paletteMatches()
	const maxItems = 7
	start := 0
	if len(items) > maxItems {
		start = m.palette.selected - maxItems + 1
		if start < 0 {
			start = 0
		}
		if start+maxItems > len(items) {
			start = len(items) - maxItems
		}
		items = items[start : start+maxItems]
	}
	prefix := ""
	if m.palette.parent != "" {
		prefix = m.palette.parent + " "
	}
	lines := []string{fmt.Sprintf("╭─ Commands  /%s%s", prefix, m.paletteQuery())}
	if len(items) == 0 {
		if m.palette.parent == "theme" && m.paletteQuery() != "" {
			lines = append(lines, "│  press enter to apply theme "+m.paletteQuery())
		} else {
			lines = append(lines, "│  no matching commands")
		}
	} else {
		for i, item := range items {
			marker := "│  "
			if i+start == m.palette.selected {
				marker = "│› "
			}
			label := item.name
			description := item.description
			if m.palette.parent == "" {
				label = "/" + label
				if subs, ok := paletteSubcommands[item.name]; ok {
					for _, sub := range subs {
						label += " [" + sub.name + "]"
					}
				}
			}
			lines = append(lines, marker+fmt.Sprintf("%-11s %s", label, description))
		}
	}
	if m.palette.parent != "" {
		lines = append(lines, "╰─ ↑/↓ choose · enter run · esc back")
	} else {
		lines = append(lines, "╰─ ↑/↓ choose · [space] expand · enter run · esc close")
	}
	return lines
}
