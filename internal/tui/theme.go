package tui

import (
	"os"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
)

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
	toolBlockStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("246")).Background(lipgloss.Color("234"))
	inputBlockStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Background(lipgloss.Color("235"))
	inputMutedStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Background(lipgloss.Color("235"))
	headingStyle         = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("252"))
	inlineCodeStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#CD9B68")).Background(lipgloss.Color("235"))
)

func headerLine(title, cwd string, width int) string {
	if title == "" {
		title = "新对话"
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

func stripANSI(s string) string {
	// The TUI only emits SGR sequences through Lip Gloss. Counting visible
	// width without the escape bytes keeps header truncation deterministic.
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && (s[i] < '@' || s[i] > '~') {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
