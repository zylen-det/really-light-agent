package tui

import (
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"really-light-agent/internal/session"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

func TestMarkdownGoldmarkRendering(t *testing.T) {
	source := "# Title\n\n**bold** and *italic* and `code` [link](https://example.com)\n\n- one\n  - nested\n\n| A | B |\n|---|---|\n| x | y |\n\n```go\nprintln(1)\n```"
	rendered := stripANSI(strings.Join(renderMarkdownLines(source, 70), "\n"))
	for _, want := range []string{"Title", "bold", "italic", "code", "link", "one", "nested", "│ A │ B │", "│ x │ y │", "println(1)"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("missing %q in %q", want, rendered)
		}
	}
	if strings.Contains(rendered, "**bold**") || strings.Contains(rendered, "```go") {
		t.Fatalf("raw markup: %q", rendered)
	}
}
func TestMarkdownWrapAndUntrustedControls(t *testing.T) {
	for _, row := range renderMarkdownLines("**這是一段很長的文字 and a long URL https://example.com/abc**\x1b[31m", 20) {
		plain := stripANSI(row)
		if runewidth.StringWidth(plain) > 20 {
			t.Fatalf("too wide: %q", plain)
		}
		if strings.Contains(plain, "\x1b") {
			t.Fatalf("escape: %q", plain)
		}
	}
}
func BenchmarkMarkdownGoldmarkTerminal(b *testing.B) {
	input := strings.Repeat("# Header\n\n**bold** [link](https://example.com)\n\n- one\n- two\n\n```go\nprintln(1)\n```\n\n", 20)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		renderMarkdownLines(input, 80)
	}
}

func TestMarkdownLinkOSC8Safety(t *testing.T) {
	safe := markdownLink("example", "https://example.com/a")
	if !strings.Contains(safe, "https://example.com/a") || stripANSI(safe) != "example" {
		t.Fatalf("safe link: %q", safe)
	}
	for _, dest := range []string{"file:///etc/passwd", "javascript:alert(1)", "https://example.com/\x1b]8;;evil"} {
		if strings.Contains(markdownLink("label", dest), "\x1b]8;") {
			t.Fatalf("unsafe URL accepted: %q", dest)
		}
	}
}

func TestMarkdownLinkVisibleInTerminalCells(t *testing.T) {
	for _, source := range []string{"before [visible label](https://example.com) after", "before [**visible label**](https://example.com) after", "before [中文連結](https://example.com) after"} {
		rows := renderMarkdownLines(source, 80)
		cells := uv.NewStyledString(strings.Join(rows, "\n")).Lines(ansi.GraphemeWidth)
		var visible strings.Builder
		linked := 0
		for _, line := range cells {
			for _, cell := range line {
				visible.WriteString(cell.Content)
				if cell.Link.URL == "https://example.com" {
					linked++
				}
			}
		}
		if linked == 0 || (!strings.Contains(visible.String(), "visible label") && !strings.Contains(visible.String(), "中文連結")) {
			t.Fatalf("invisible link: %q linked=%d rows=%q", visible.String(), linked, rows)
		}
	}
}

func TestMarkdownLinkSurvivesFullTUIView(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 50, 24
	m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "assistant", Text: "before [visible label](https://example.com) after"})
	lines := uv.NewStyledString(m.View().Content).Lines(ansi.GraphemeWidth)
	for _, line := range lines {
		var text strings.Builder
		linked := 0
		for _, cell := range line {
			text.WriteString(cell.Content)
			if cell.Link.URL == "https://example.com" {
				linked++
			}
		}
		if strings.Contains(text.String(), "before visible label after") && linked == len("visible label") {
			return
		}
	}
	t.Fatalf("link label missing from view: %q", m.View().Content)
}

func TestMarkdownCJKParagraphWithLinkWrapsNaturally(t *testing.T) {
	source := "這是一段比較長的測試文字，用來確認 Markdown 連結在一般段落中是否能正常顯示。當你閱讀到這一句時，應該會看到一個清楚可見的連結：[OpenAI 官方網站](https://example.com)。連結的前後文字應該自然接在一起，中間不應該有一大片空白。"
	for _, width := range []int{60, 100} {
		rows := renderMarkdownLines(source, width)
		if got := runewidth.StringWidth(stripANSI(rows[0])); got < width-2 {
			t.Fatalf("width %d: first line wraps prematurely at %d cells: %q", width, got, stripANSI(rows[0]))
		}
		plain := stripANSI(strings.Join(rows, "\n"))
		if !strings.Contains(plain, "OpenAI 官方網站。連結的前後文字") {
			t.Fatalf("width %d: link or following text wrapped prematurely: %q", width, plain)
		}
		for _, row := range rows {
			if got := runewidth.StringWidth(stripANSI(row)); got > width {
				t.Fatalf("width %d: row is %d cells: %q", width, got, stripANSI(row))
			}
		}
		linked := 0
		for _, line := range uv.NewStyledString(strings.Join(rows, "\n")).Lines(ansi.GraphemeWidth) {
			for _, cell := range line {
				if cell.Link.URL == "https://example.com" {
					linked++
				}
			}
		}
		if linked != len([]rune("OpenAI 官方網站")) {
			t.Fatalf("width %d: got %d linked cells", width, linked)
		}
	}
}

func TestMarkdownRemovesProviderTerminalControlsBeforeParsing(t *testing.T) {
	source := "圖片位於 [\x1b[38;2;205;155;104;48;5;235martifacts/tui/current-commands.png\x1b[m](artifacts/tui/current-commands.png)。"
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "assistant", Text: source})
	visible := stripANSI(m.View().Content)
	if !strings.Contains(visible, "圖片位於 artifacts/tui/current-commands.png。") || strings.Contains(visible, "38;2;205") || strings.Contains(visible, "[m") {
		t.Fatalf("control sequence leaked into output: %q", visible)
	}
}

func TestMarkdownCodeInsideLinkDoesNotLeakStyleCodes(t *testing.T) {
	for _, dest := range []string{"artifacts/tui/current-commands.png", "https://example.com/file"} {
		source := "圖片位於 [`artifacts/tui/current-commands.png`](" + dest + ")。"
		m := New(Options{})
		m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "assistant", Text: source})
		visible := stripANSI(m.View().Content)
		if !strings.Contains(visible, "圖片位於 artifacts/tui/current-commands.png。") || strings.Contains(visible, "38;2;205") || strings.Contains(visible, "[m") {
			t.Fatalf("nested link style leaked into output: %q", visible)
		}
	}
}

// Long runs of CJK characters are break points for ansi.Wrap, but the
// wrapper never breaks such a run once the line is full, so the line
// overflowed the terminal width and the terminal's own wrapping garbled the
// output. Every emitted line must fit the available width.
func TestMarkdownLongCJKRunNeverOverflowsWidth(t *testing.T) {
	source := "- 第二項 **超長中文粗體" + strings.Repeat("中文內容", 12) + "結尾** 結束\n\n" +
		"這是一段" + strings.Repeat("很長的文字沒有空格", 12) + "需要換行處理。"
	for _, width := range []int{20, 40, 60, 80} {
		for _, row := range renderMarkdownLines(source, width) {
			plain := stripANSI(row)
			if w := runewidth.StringWidth(plain); w > width {
				t.Fatalf("width %d: line %d cells too wide: %q", width, w, plain)
			}
		}
	}
}

// Table rows are fixed-column lines; a cell wider than the terminal used to
// flow through the text wrapper, which tore the │/├─┼─┤ grid apart and
// garbled the layout at wrap points. Wide cells must now be clipped so every
// row fits the width and the grid stays intact.
func TestMarkdownWideTableCellsClipInsteadOfTearingGrid(t *testing.T) {
	cjk := strings.Repeat("很長的文字內容需要換行處理", 4)
	sources := []string{
		"| A | B |\n|---|---|\n| alpha | **" + cjk + "** |\n",
		"| A | B |\n|---|---|\n| alpha | `" + strings.Repeat("xxxxxxxxxx", 6) + "` | tail |\n",
		"| A | B |\n|---|---|\n| alpha | [label " + cjk + "](https://example.com/some/long/path) |\n",
		"| A | B |\n|---|---|\n| alpha | " + cjk + " |\n",
	}
	for _, source := range sources {
		for _, width := range []int{20, 40, 80} {
			rows := renderMarkdownLines(source, width)
			if len(rows) < 3 {
				t.Fatalf("width %d: table lost rows: %q", width, rows)
			}
			for _, row := range rows {
				if w := ansi.StringWidth(row); w > width {
					t.Fatalf("width %d: row %d cells too wide: %q", width, w, stripANSI(row))
				}
			}
			// The separator row must stay one unbroken line so the grid
			// columns line up.
			sep := stripANSI(rows[1])
			if !strings.HasPrefix(sep, "├") || !strings.HasSuffix(sep, "┤") || strings.Contains(sep, " ") {
				t.Fatalf("width %d: broken separator: %q", width, sep)
			}
		}
	}
}

func TestMarkdownTableContentNotLostWhenClipped(t *testing.T) {
	// Narrow-but-fitting tables keep full content; only overflow is clipped.
	rows := renderMarkdownLines("| Name | Value |\n|---|---|\n| alpha | a longer value here |\n", 60)
	joined := stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(joined, "a longer value here") || !strings.Contains(joined, "alpha") {
		t.Fatalf("content lost: %q", joined)
	}
}

func TestMarkdownTableCellsWrapWithoutTearingGrid(t *testing.T) {
	source := "| Feature | Description | Status |\n|---|---|---|\n| Table | This cell has English words and 很長的中文測試內容 that wraps across lines | Ready |\n"
	rows := renderMarkdownLines(source, 50)
	if len(rows) <= 3 {
		t.Fatalf("expected wrapped table to span more than 3 lines, got %d: %q", len(rows), rows)
	}
	for _, row := range rows {
		if w := ansi.StringWidth(row); w > 50 {
			t.Fatalf("row exceeded width 50 (%d): %q", w, stripANSI(row))
		}
		plain := stripANSI(row)
		if !strings.HasPrefix(plain, "│") && !strings.HasPrefix(plain, "├") {
			t.Fatalf("broken table border: %q", plain)
		}
	}
	joined := stripANSI(strings.Join(rows, "\n"))
	for _, want := range []string{"English", "很長的中文測試", "內容", "across", "Ready"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("wrapped table lost %q in:\n%s", want, joined)
		}
	}
}
