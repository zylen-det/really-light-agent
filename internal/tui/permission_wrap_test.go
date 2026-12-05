package tui

import (
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

func TestPermissionWrapsCommandAndSeparatesControls(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 30, 12
	m.pending = "permission"
	m.pendingName = "Run command: " + strings.Repeat("abc 你好 ", 20) + "THE-END"
	rows := m.transcriptWithPermission()
	var description strings.Builder
	for _, row := range rows[:len(rows)-1] {
		plain := stripANSI(row)
		if width := runewidth.StringWidth(plain); width > m.width {
			t.Fatalf("permission row exceeds width: %d: %q", width, plain)
		}
		description.WriteString(plain)
	}
	if got := description.String(); got != "Permission required  "+m.pendingName {
		t.Fatalf("command changed during wrapping: %q", got)
	}
	if got := stripANSI(rows[len(rows)-1]); got != "ctrl+y approve · ctrl+n deny" {
		t.Fatalf("controls = %q", got)
	}
	m.scroll(-100)
	if got := stripANSI(m.View().Content); !strings.Contains(got, "Permission required") {
		t.Fatalf("cannot scroll to start of permission: %q", got)
	}
	m.scroll(100)
	if got := stripANSI(m.View().Content); !strings.Contains(got, "THE-END") || !strings.Contains(got, "ctrl+y approve") {
		t.Fatalf("cannot scroll to end of permission: %q", got)
	}
}
