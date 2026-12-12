package tui

import (
	"fmt"
	"html"
	"net/url"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var markdownParser = goldmark.New(goldmark.WithExtensions(extension.GFM))

func renderMarkdownLines(input string, width int) []string {
	// Provider output can already contain terminal styling. Strip complete
	// control sequences before parsing, so their parameters never become text
	// when individual Markdown nodes are sanitized.
	source := []byte(strings.ReplaceAll(ansi.Strip(input), "\r\n", "\n"))
	doc := markdownParser.Parser().Parse(text.NewReader(source))
	r := markdownTerminal{source: source, width: max(8, width)}
	r.blocks(doc, "")
	if len(r.lines) == 0 {
		return []string{""}
	}
	return r.lines
}

type markdownTerminal struct {
	source []byte
	width  int
	lines  []string
}

func wrapMarkdownLine(s string, available int) []string {
	available = max(1, available)
	// CJK text normally wraps between characters, even without spaces. Tell
	// the ANSI-aware wrapper about those breakpoints so it does not move an
	// entire Chinese phrase to the next line after an English word or link.
	var breakpoints strings.Builder
	for _, ch := range s {
		if unicode.In(ch, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			breakpoints.WriteRune(ch)
		}
	}
	// ansi.Wrap never breaks a run of consecutive breakpoint (wide)
	// characters once the line is full, so long CJK runs overflow the
	// terminal width and the terminal's own wrapping garbles the output.
	// Hard-wrap any over-wide line so every emitted line fits.
	var parts []string
	for _, line := range strings.Split(ansi.Wrap(s, available, breakpoints.String()), "\n") {
		if available >= 2 && ansi.StringWidth(line) > available {
			line = ansi.Hardwrap(line, available, false)
		}
		parts = append(parts, strings.Split(line, "\n")...)
	}
	return parts
}

func (r *markdownTerminal) add(s, prefix string) {
	available := max(1, r.width-lipgloss.Width(prefix))
	for _, part := range wrapMarkdownLine(s, available) {
		r.lines = append(r.lines, prefix+part)
	}
}
func (r *markdownTerminal) blocks(parent ast.Node, prefix string) {
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		switch v := n.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading:
			text := r.inline(n)
			if _, ok := n.(*ast.Heading); ok {
				text = headingStyle.Render(text)
			}
			r.add(text, prefix)
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			lines := n.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				line := strings.TrimSuffix(string(seg.Value(r.source)), "\n")
				for _, part := range wrapCodeLine(sanitize(line), max(1, r.width-lipgloss.Width(prefix)-2)) {
					r.lines = append(r.lines, prefix+fillStyledLine(codeBlockStyle, "│ "+part, max(1, r.width-lipgloss.Width(prefix))))
				}
			}
		case *ast.List:
			number := v.Start
			for item := v.FirstChild(); item != nil; item = item.NextSibling() {
				marker := "- "
				if v.IsOrdered() {
					marker = fmt.Sprintf("%d. ", number)
					number++
				}
				before := len(r.lines)
				r.blocks(item, prefix+strings.Repeat(" ", len(marker)))
				if len(r.lines) > before {
					r.lines[before] = prefix + accentStyle.Render(marker) + strings.TrimPrefix(r.lines[before], prefix+strings.Repeat(" ", len(marker)))
				}
			}
		case *ast.Blockquote:
			r.blocks(n, prefix+accentStyle.Render("│ "))
		case *ast.ThematicBreak:
			r.add(strings.Repeat("─", max(1, r.width-lipgloss.Width(prefix))), prefix)
		case *extast.Table:
			// Table rows are drawn as fixed-column lines; cells wider than
			// their column wrap onto additional lines padded to the same
			// column width so the │/├─┼─┤ grid stays aligned.
			const tableFrame = 3
			available := max(8, r.width-lipgloss.Width(prefix)-tableFrame)
			var rows [][]string
			var widths []int
			for row := n.FirstChild(); row != nil; row = row.NextSibling() {
				var cells []string
				for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
					value := r.inline(cell)
					cells = append(cells, value)
					index := len(cells) - 1
					if index == len(widths) {
						widths = append(widths, 0)
					}
					widths[index] = max(widths[index], lipgloss.Width(value))
				}
				rows = append(rows, cells)
			}
			// Shrink the widest columns until the whole table fits.
			total := func() int {
				sum := 0
				for _, w := range widths {
					sum += w
				}
				return sum
			}
			// A single column that cannot even fit its frame is not a table;
			// fall back to wrapped text so content is not truncated away.
			if len(widths) == 1 && widths[0]+tableFrame > available {
				for _, cells := range rows {
					r.add(cells[0], prefix)
				}
				return
			}
			for len(widths) > 0 && total()+len(widths)*tableFrame > available {
				widest := 0
				for j, w := range widths {
					if w > widths[widest] {
						widest = j
					}
				}
				widths[widest] = max(1, widths[widest]-1)
			}
			for j := range widths {
				widths[j] = max(1, widths[j])
			}
			addTableLine := func(line string) {
				r.lines = append(r.lines, prefix+ansi.Truncate(line, max(1, r.width-lipgloss.Width(prefix)), ""))
			}
			for i, cells := range rows {
				wrapped := make([][]string, len(widths))
				maxLines := 1
				for j := range widths {
					cell := ""
					if j < len(cells) {
						cell = cells[j]
					}
					lines := wrapMarkdownLine(cell, widths[j])
					if len(lines) == 0 {
						lines = []string{""}
					}
					wrapped[j] = lines
					if len(lines) > maxLines {
						maxLines = len(lines)
					}
				}
				for lineIdx := 0; lineIdx < maxLines; lineIdx++ {
					var pieces []string
					for j := range widths {
						sub := ""
						if lineIdx < len(wrapped[j]) {
							sub = wrapped[j][lineIdx]
						}
						if i == 0 && sub != "" {
							sub = headingStyle.Render(sub)
						}
						// ansi.Truncate is escape-aware so styled cells (bold,
						// inline code, links) survive width clamping with intact SGR
						// sequences.
						piece := ansi.Truncate(sub, widths[j], "")
						pieces = append(pieces, piece+strings.Repeat(" ", max(0, widths[j]-ansi.StringWidth(piece))))
					}
					addTableLine(accentStyle.Render("│ ") + strings.Join(pieces, accentStyle.Render(" │ ")) + accentStyle.Render(" │"))
				}
				if i == 0 && len(widths) > 0 {
					var bars []string
					for _, w := range widths {
						bars = append(bars, strings.Repeat("─", max(1, w)))
					}
					addTableLine(accentStyle.Render("├─" + strings.Join(bars, "─┼─") + "─┤"))
				}
			}
		case *ast.HTMLBlock:
			// Render raw HTML literally rather than interpreting terminal control codes.
			lines := n.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				r.add(sanitize(strings.TrimSuffix(string(seg.Value(r.source)), "\n")), prefix)
			}
		default:
			if n.HasChildren() {
				r.blocks(n, prefix)
			}
		}
		if n.NextSibling() != nil {
			switch n.(type) {
			case *ast.List, *ast.Paragraph, *ast.Heading, *ast.FencedCodeBlock, *ast.CodeBlock, *ast.Blockquote, *extast.Table:
				r.lines = append(r.lines, "")
			}
		}
	}
}
func (r *markdownTerminal) inline(parent ast.Node) string {
	var b strings.Builder
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		switch v := n.(type) {
		case *ast.Text:
			b.WriteString(sanitize(html.UnescapeString(string(util.UnescapePunctuations(v.Segment.Value(r.source))))))
			if v.HardLineBreak() || v.SoftLineBreak() {
				b.WriteByte('\n')
			}
		case *ast.String:
			b.WriteString(sanitize(string(v.Value)))
		case *ast.CodeSpan:
			b.WriteString(inlineCodeStyle.Render(r.inline(n)))
		case *ast.Emphasis:
			if v.Level == 2 {
				b.WriteString(headingStyle.Render(r.inline(n)))
			} else {
				b.WriteString(lipgloss.NewStyle().Italic(true).Render(r.inline(n)))
			}
		case *ast.Link:
			label := r.inline(n)
			dest := sanitize(string(v.Destination))
			b.WriteString(markdownLink(label, dest))
		case *ast.AutoLink:
			b.WriteString(markdownLink(sanitize(string(v.Label(r.source))), sanitize(string(v.URL(r.source)))))
		case *ast.Image:
			b.WriteString("[image: " + r.inline(n) + "]")
		case *extast.Strikethrough:
			b.WriteString(lipgloss.NewStyle().Strikethrough(true).Render(r.inline(n)))
		case *extast.TaskCheckBox:
			if v.IsChecked {
				b.WriteString("[x] ")
			} else {
				b.WriteString("[ ] ")
			}
		default:
			if n.HasChildren() {
				b.WriteString(r.inline(n))
			}
		}
	}
	return b.String()
}

// OSC 8 links are handled by the terminal; only web URLs are exposed as clickable.
func markdownLink(label, dest string) string {
	// Nested inline styles may already contain ANSI sequences; styling those
	// bytes again corrupts them. Apply the link style to the visible label.
	styled := accentStyle.Underline(true).Render(ansi.Strip(label))
	u, err := url.Parse(dest)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(dest, "\x1b\x07\r\n") {
		return styled
	}
	return "\x1b]8;;" + u.String() + "\x1b\\" + styled + "\x1b]8;;\x1b\\"
}
