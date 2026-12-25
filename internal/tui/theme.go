package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
)

type ThemeSpec struct {
	Brand     string `json:"brand"`
	Muted     string `json:"muted"`
	Accent    string `json:"accent"`
	Error     string `json:"error"`
	Permission string `json:"permission"`
	UserFg    string `json:"user_fg"`
	UserBg    string `json:"user_bg"`
	CodeFg    string `json:"code_fg"`
	CodeBg    string `json:"code_bg"`
	ToolFg    string `json:"tool_fg"`
	ToolBg    string `json:"tool_bg"`
	DiffAddFg string `json:"diff_add_fg"`
	DiffAddBg string `json:"diff_add_bg"`
	DiffRemFg string `json:"diff_rem_fg"`
	DiffRemBg string `json:"diff_rem_bg"`
	InputFg   string `json:"input_fg"`
	InputBg   string `json:"input_bg"`
}

var builtinThemes = map[string]ThemeSpec{
	"default": {
		Brand: "252", Muted: "243", Accent: "#CD9B68", Error: "203", Permission: "221",
		UserFg: "250", UserBg: "236", CodeFg: "249", CodeBg: "235", ToolFg: "246", ToolBg: "234",
		DiffAddFg: "#8fce8f", DiffAddBg: "234", DiffRemFg: "#e08080", DiffRemBg: "234",
		InputFg: "250", InputBg: "235",
	},
	// terminal adapts to the host terminal's own ANSI palette and background.
	"terminal": {
		Brand: "15", Muted: "8", Accent: "3", Error: "1", Permission: "3",
		UserFg: "", UserBg: "", CodeFg: "", CodeBg: "", ToolFg: "8", ToolBg: "",
		DiffAddFg: "2", DiffAddBg: "", DiffRemFg: "1", DiffRemBg: "",
		InputFg: "", InputBg: "",
	},
	"light": {
		Brand: "235", Muted: "244", Accent: "#9A5B13", Error: "160", Permission: "136",
		UserFg: "236", UserBg: "254", CodeFg: "237", CodeBg: "255", ToolFg: "241", ToolBg: "254",
		DiffAddFg: "28", DiffAddBg: "254", DiffRemFg: "160", DiffRemBg: "254",
		InputFg: "236", InputBg: "254",
	},
}

var activeThemeName = "default"

func init() {
	if name := strings.TrimSpace(os.Getenv("RLA_THEME")); name != "" {
		_ = applyTheme(name)
		return
	}
	if b, err := os.ReadFile(persistedThemePath()); err == nil {
		if name := strings.TrimSpace(string(b)); name != "" {
			_ = applyTheme(name)
		}
	}
}

func configDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "rla")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".config", "rla")
}

func persistedThemePath() string {
	return filepath.Join(configDir(), "theme")
}

func savePersistedTheme(name string) {
	dir := configDir()
	if os.MkdirAll(dir, 0700) == nil {
		_ = os.WriteFile(persistedThemePath(), []byte(name+"\n"), 0600)
	}
}

func themeDir() string {
	return filepath.Join(configDir(), "themes")
}

func availableThemes() []string {
	seen := map[string]bool{}
	var out []string
	for k := range builtinThemes {
		seen[k] = true
		out = append(out, k)
	}
	if entries, err := os.ReadDir(themeDir()); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				name := strings.TrimSuffix(e.Name(), ".json")
				if !seen[name] {
					seen[name] = true
					out = append(out, name)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func loadTheme(name string) (ThemeSpec, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = "default"
	}
	if spec, ok := builtinThemes[key]; ok {
		return spec, nil
	}
	if strings.ContainsAny(key, "/\\") || strings.Contains(key, "..") {
		return ThemeSpec{}, fmt.Errorf("invalid theme name %q", name)
	}
	b, err := os.ReadFile(filepath.Join(themeDir(), key+".json"))
	if err != nil {
		return ThemeSpec{}, fmt.Errorf("unknown theme %q (available: %s)", name, strings.Join(availableThemes(), ", "))
	}
	spec := builtinThemes["default"]
	if err := json.Unmarshal(b, &spec); err != nil {
		return ThemeSpec{}, fmt.Errorf("invalid theme %q: %w", name, err)
	}
	return spec, nil
}

func styleWith(fg, bg string, bold bool) lipgloss.Style {
	s := lipgloss.NewStyle()
	if bold {
		s = s.Bold(true)
	}
	if fg != "" {
		s = s.Foreground(lipgloss.Color(fg))
	}
	if bg != "" {
		s = s.Background(lipgloss.Color(bg))
	}
	return s
}

func applyTheme(name string) error {
	spec, err := loadTheme(name)
	if err != nil {
		return err
	}
	activeThemeName = strings.ToLower(strings.TrimSpace(name))
	if activeThemeName == "" {
		activeThemeName = "default"
	}
	brandStyle = styleWith(spec.Brand, "", true)
	mutedStyle = styleWith(spec.Muted, "", false)
	accentStyle = styleWith(spec.Accent, "", false)
	errorStyle = styleWith(spec.Error, "", false)
	permissionStyle = styleWith(spec.Permission, "", false)
	paletteTitleStyle = styleWith(spec.Brand, "", true)
	paletteSelectedStyle = styleWith(spec.Accent, "", false)
	paletteHintStyle = styleWith(spec.Muted, "", false)
	userBlockStyle = styleWith(spec.UserFg, spec.UserBg, false)
	codeBlockStyle = styleWith(spec.CodeFg, spec.CodeBg, false)
	diffAddedStyle = styleWith(spec.DiffAddFg, spec.DiffAddBg, false)
	diffRemovedStyle = styleWith(spec.DiffRemFg, spec.DiffRemBg, false)
	diffAddCountStyle = styleWith(spec.DiffAddFg, "", false)
	diffRemoveCountStyle = styleWith(spec.DiffRemFg, "", false)
	toolBlockStyle = styleWith(spec.ToolFg, spec.ToolBg, false)
	inputBlockStyle = styleWith(spec.InputFg, spec.InputBg, false)
	inputMutedStyle = styleWith(spec.Muted, spec.InputBg, false)
	headingStyle = styleWith(spec.Brand, "", true)
	inlineCodeStyle = styleWith(spec.Accent, spec.CodeBg, false)
	return nil
}

// The palette intentionally stays small and high contrast. Lip Gloss handles
// terminals that do not support true colour by downsampling the same styles.
var (
	brandStyle           = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("252"))
	mutedStyle           = lipgloss.NewStyle().Foreground(lipgloss.Color("243"))
	accentStyle          = lipgloss.NewStyle().Foreground(lipgloss.Color("#CD9B68"))
	errorStyle           = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	permissionStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("221"))
	paletteTitleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("252"))
	paletteSelectedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#CD9B68"))
	paletteHintStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("243"))
	userBlockStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Background(lipgloss.Color("236"))
	codeBlockStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("249")).Background(lipgloss.Color("235"))
	diffAddedStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("#8fce8f")).Background(lipgloss.Color("234"))
	diffRemovedStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("#e08080")).Background(lipgloss.Color("234"))
	diffAddCountStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#8fce8f"))
	diffRemoveCountStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#e08080"))
	toolBlockStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("246")).Background(lipgloss.Color("234"))
	inputBlockStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Background(lipgloss.Color("235"))
	inputMutedStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Background(lipgloss.Color("235"))
	headingStyle         = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("252"))
	inlineCodeStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#CD9B68")).Background(lipgloss.Color("235"))
)

func sessionLabel(title, cwd string) string {
	if title == "" {
		title = "New conversation"
	}
	text := sanitize(title)
	if cwd != "" {
		text += " - " + sanitize(displayPath(cwd))
	}
	return text
}

func statusBarLines(left, right string, width int) []string {
	if width <= 0 {
		return nil
	}
	left = clipText(left, width)
	leftW := runewidth.StringWidth(left)
	if right == "" {
		return []string{mutedStyle.Render(left)}
	}
	right = clipText(right, width)
	rightW := runewidth.StringWidth(right)
	if leftW+2+rightW <= width {
		gap := width - leftW - rightW
		return []string{mutedStyle.Render(left+strings.Repeat(" ", gap)) + brandStyle.Render(right)}
	}
	pad := maxInt(0, width-rightW)
	return []string{
		mutedStyle.Render(left),
		strings.Repeat(" ", pad) + brandStyle.Render(right),
	}
}

func displayPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || !filepath.IsAbs(path) {
		return path
	}
	rel, err := filepath.Rel(filepath.Clean(home), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	if rel == "." {
		return "~"
	}
	return "~" + string(filepath.Separator) + rel
}

func stylePaletteLine(line string, index, total int) string {
	switch {
	case index == 0:
		return paletteTitleStyle.Render(line)
	case index == total-1:
		return paletteHintStyle.Render(line)
	case strings.HasPrefix(line, "│›"):
		return paletteSelectedStyle.Render(line)
	default:
		return line
	}
}

func stripANSI(s string) string { return ansi.Strip(s) }

func installTheme(source, name string) (string, error) {
	if !filepath.IsAbs(source) {
		return "", fmt.Errorf("theme path must be absolute")
	}
	b, err := os.ReadFile(source)
	if err != nil {
		return "", err
	}
	spec := builtinThemes["default"]
	if err := json.Unmarshal(b, &spec); err != nil {
		return "", fmt.Errorf("invalid theme file %q: %w", source, err)
	}
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		base := filepath.Base(filepath.Clean(source))
		key = strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
	}
	if key == "" || strings.ContainsAny(key, "/\\") || strings.Contains(key, "..") {
		return "", fmt.Errorf("invalid theme name %q", key)
	}
	if _, ok := builtinThemes[key]; ok {
		return "", fmt.Errorf("cannot overwrite built-in theme %q", key)
	}
	dir := themeDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, key+".json"), b, 0644); err != nil {
		return "", err
	}
	return key, nil
}

func (m *Model) openThemeList() tea.Cmd {
	d := &m.jumptoDialog
	d.seq++
	d.open = true
	d.loading = false
	d.tree = false
	d.settings = false
	d.skillpick = false
	d.theme = true
	d.ecosystem = ""
	d.err = ""
	d.selected = 0
	d.query.SetValue("")
	_ = d.query.Focus()
	themes := availableThemes()
	d.items = make([]jumptoMessage, 0, len(themes))
	for i, name := range themes {
		role := ""
		if name == activeThemeName {
			role = "[active]"
			d.selected = i
		}
		d.items = append(d.items, jumptoMessage{id: name, role: role, text: name})
	}
	return nil
}

func (m *Model) selectTheme(name string) tea.Cmd {
	if err := applyTheme(name); err != nil {
		m.jumptoDialog.err = err.Error()
		return nil
	}
	savePersistedTheme(activeThemeName)
	m.markTranscriptDirty()
	m.jumptoDialog.close()
	epoch := m.epoch
	return func() tea.Msg {
		return eventsMsg{events: []session.Event{{Type: "command", Text: "Theme: " + activeThemeName}}, epoch: epoch}
	}
}

func (m *Model) themeCommand(arg string, epoch uint64) tea.Cmd {
	fields := strings.Fields(arg)
	if len(fields) == 0 || fields[0] == "list" {
		if len(fields) > 1 {
			m.recordError(fmt.Errorf("usage: /theme [list | install ABSOLUTE_PATH [NAME] | NAME]"))
			return nil
		}
		return m.openThemeList()
	}
	if fields[0] == "install" {
		if len(fields) == 1 {
			return m.openEcosystemForm("theme")
		}
		if len(fields) > 3 {
			m.recordError(fmt.Errorf("usage: /theme install ABSOLUTE_PATH [NAME]"))
			return nil
		}
		source := fields[1]
		if !filepath.IsAbs(source) {
			m.recordError(fmt.Errorf("theme path must be absolute"))
			return nil
		}
		name := ""
		if len(fields) == 3 {
			name = fields[2]
		}
		return m.confirmEcosystem(ecosystemPending{kind: "theme", action: "install", name: name, source: source})
	}
	if err := applyTheme(arg); err != nil {
		m.recordError(err)
		return nil
	}
	savePersistedTheme(activeThemeName)
	m.markTranscriptDirty()
	return func() tea.Msg {
		return eventsMsg{events: []session.Event{{Type: "command", Text: "Theme: " + activeThemeName}}, epoch: epoch}
	}
}
