package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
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
	}
}

func themeDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "rla", "themes")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".config", "rla", "themes")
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

func headerLine(title, cwd string, width int) string {
	if title == "" {
		title = "New conversation"
	}
	text := sanitize(title)
	if cwd != "" {
		text += " - " + sanitize(displayPath(cwd))
	}
	return brandStyle.Render(clipText(text, width))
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
