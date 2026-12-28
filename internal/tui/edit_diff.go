package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
)

type editDiffLine struct {
	prefix, text     string
	oldLine, newLine int
}

// editDiff compares the exact replacement arguments, not the surrounding file.
func editDiff(input string) ([]editDiffLine, int, int, bool) {
	var args struct {
		Old   *string `json:"old"`
		New   *string `json:"new"`
		Edits []struct {
			OldText *string `json:"oldText"`
			NewText *string `json:"newText"`
		} `json:"edits"`
	}
	if json.Unmarshal([]byte(input), &args) != nil {
		return nil, 0, 0, false
	}
	if args.Old != nil && args.New != nil {
		return diffPair(*args.Old, *args.New)
	}
	if len(args.Edits) == 0 {
		return nil, 0, 0, false
	}
	var all []editDiffLine
	totalAdd, totalRem := 0, 0
	for _, ed := range args.Edits {
		if ed.OldText == nil || ed.NewText == nil {
			continue
		}
		lines, added, removed, ok := diffPair(*ed.OldText, *ed.NewText)
		if ok {
			all = append(all, lines...)
			totalAdd += added
			totalRem += removed
		}
	}
	if len(all) == 0 {
		return nil, 0, 0, false
	}
	return all, totalAdd, totalRem, true
}

func diffPair(oldText, newText string) ([]editDiffLine, int, int, bool) {
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	old, newLines := split(oldText), split(newText)
	// Avoid expensive matching for unusually large tool arguments.
	var ops []difflib.OpCode
	if len(old)+len(newLines) > 2000 {
		ops = []difflib.OpCode{{Tag: 'r', I2: len(old), J2: len(newLines)}}
	} else {
		ops = difflib.NewMatcher(old, newLines).GetOpCodes()
	}
	var lines []editDiffLine
	added, removed := 0, 0
	for _, op := range ops {
		if op.Tag == 'e' {
			for i, s := range old[op.I1:op.I2] {
				lines = append(lines, editDiffLine{prefix: " ", text: s, oldLine: op.I1 + i + 1, newLine: op.J1 + i + 1})
			}
			continue
		}
		for i, s := range old[op.I1:op.I2] {
			lines = append(lines, editDiffLine{prefix: "-", text: s, oldLine: op.I1 + i + 1})
			removed++
		}
		for i, s := range newLines[op.J1:op.J2] {
			lines = append(lines, editDiffLine{prefix: "+", text: s, newLine: op.J1 + i + 1})
			added++
		}
	}
	return lines, added, removed, true
}

func editDiffLabel(added, removed int) string { return fmt.Sprintf("(+%d -%d)", added, removed) }

// editStartLine is emitted only after an edit succeeds. Older histories and
// failed edits have no reliable file position and must not guess one.
func editStartLine(detail string) int {
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(toolResultDetail(detail)), "edited (start line %d)", &n); err != nil || n < 1 {
		return 0
	}
	return n
}
