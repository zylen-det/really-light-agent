package tui

import (
	"testing"

	"github.com/mattn/go-runewidth"
)

func TestDialogsFillAvailableWidth(t *testing.T) {
	for _, width := range []int{20, 80, 150} {
		model := newModelDialog()
		model.open = true
		resume := newResumeDialog()
		resume.open = true
		reasoning := reasoningDialog{open: true}
		provider := newProviderDialog()
		provider.open = true
		connect := newConnectDialog()
		connect.open = true
		for name, lines := range map[string][]string{
			"model": model.lines(width),
			"session": resume.lines(width, 24),
			"reasoning": reasoning.lines(width),
			"provider": provider.lines(width, 24),
			"backend": connect.lines(width),
		} {
			for _, line := range lines {
				if got := runewidth.StringWidth(stripANSI(line)); got != width {
					t.Errorf("%s width %d: got %d in %q", name, width, got, stripANSI(line))
				}
			}
		}
	}
}
