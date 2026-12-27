package tools

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	editToolDescription = `Edit lines using revision from [path#revision] + 1-based lines. Batch changes in one call: edits=[{start,end?,content}] (no end=1 line, content="" deletes) or single start/end/content. Returns diff + new revision.`
	diffContextLines    = 2
	maxHunkMergeGap     = 4
	maxEditDiffBytes    = 4096
	editDiffTruncMarker = "[diff truncated]"
)

type lineEdit struct {
	Start   int     `json:"start"`
	End     int     `json:"end,omitempty"`
	Content *string `json:"content"`
}

type editInput struct {
	Path     string     `json:"path"`
	Revision string     `json:"revision"`
	Start    int        `json:"start,omitempty"`
	End      int        `json:"end,omitempty"`
	Content  *string    `json:"content,omitempty"`
	Edits    []lineEdit `json:"edits,omitempty"`
}

type normalizedEdit struct {
	start int
	end   int
	repl  []string
}

func applyEdits(b []byte, in editInput) (out []byte, smallestStart int, diff string, errMsg string) {
	if in.Revision == "" {
		return nil, 0, "", "revision is required; pass the hash from [path#revision]"
	}
	if in.Revision != revision(b) {
		return nil, 0, "", "stale file revision; reread before editing"
	}

	hasSingle := in.Start != 0 || in.End != 0 || in.Content != nil
	if len(in.Edits) > 0 && hasSingle {
		return nil, 0, "", "cannot specify both edits and top-level start/end/content; use one form"
	}
	raw := in.Edits
	if len(raw) == 0 && hasSingle {
		raw = []lineEdit{{Start: in.Start, End: in.End, Content: in.Content}}
	}
	if len(raw) == 0 {
		return nil, 0, "", "at least one edit is required"
	}

	lines := strings.Split(string(b), "\n")
	norm := make([]normalizedEdit, 0, len(raw))
	for _, ed := range raw {
		if ed.Start < 1 {
			return nil, 0, "", "start line (>= 1) is required"
		}
		end := ed.End
		if end == 0 {
			end = ed.Start
		}
		if end < ed.Start {
			return nil, 0, "", fmt.Sprintf("line range %d-%d invalid (end < start)", ed.Start, end)
		}
		if end > len(lines) {
			return nil, 0, "", fmt.Sprintf("line range %d-%d out of bounds (1-%d)", ed.Start, end, len(lines))
		}
		if ed.Content == nil {
			return nil, 0, "", "content is required"
		}
		var repl []string
		if *ed.Content != "" {
			repl = strings.Split(*ed.Content, "\n")
		}
		norm = append(norm, normalizedEdit{start: ed.Start, end: end, repl: repl})
	}

	slices.SortFunc(norm, func(a, b normalizedEdit) int {
		return cmp.Compare(a.start, b.start)
	})
	for i := 1; i < len(norm); i++ {
		if norm[i].start <= norm[i-1].end {
			return nil, 0, "", fmt.Sprintf("overlapping edit ranges %d-%d and %d-%d", norm[i-1].start, norm[i-1].end, norm[i].start, norm[i].end)
		}
	}

	// Single forward pass over sorted non-overlapping edits uses original 1-based line numbers directly.
	var updated []string
	cursor := 0
	for _, ed := range norm {
		updated = append(updated, lines[cursor:ed.start-1]...)
		updated = append(updated, ed.repl...)
		cursor = ed.end
	}
	updated = append(updated, lines[cursor:]...)

	return []byte(strings.Join(updated, "\n")), norm[0].start, buildEditDiff(lines, norm), ""
}

func buildEditDiff(lines []string, norm []normalizedEdit) string {
	var buf strings.Builder
	contentLimit := maxEditDiffBytes - len(editDiffTruncMarker) - 1
	truncated := false

	appendLine := func(s string) bool {
		sep := 0
		if buf.Len() > 0 {
			sep = 1
		}
		if buf.Len()+sep+len(s) <= contentLimit {
			if sep == 1 {
				buf.WriteByte('\n')
			}
			buf.WriteString(s)
			return true
		}
		avail := contentLimit - buf.Len() - sep
		if avail > 0 {
			clip := min(avail, len(s))
			for clip > 0 && !utf8.RuneStart(s[clip]) {
				clip--
			}
			if clip > 0 {
				if sep == 1 {
					buf.WriteByte('\n')
				}
				buf.WriteString(s[:clip])
			}
		}
		truncated = true
		return false
	}

	cumDelta := 0
	for lo := 0; lo < len(norm) && !truncated; {
		hi := lo
		for hi+1 < len(norm) && norm[hi+1].start-norm[hi].end-1 <= maxHunkMergeGap {
			hi++
		}
		ctxStart := max(1, norm[lo].start-diffContextLines)
		ctxEnd := min(len(lines), norm[hi].end+diffContextLines)
		oldCount := ctxEnd - ctxStart + 1
		hunkDelta := 0
		for k := lo; k <= hi; k++ {
			hunkDelta += len(norm[k].repl) - (norm[k].end - norm[k].start + 1)
		}
		newStart := ctxStart + cumDelta
		newCount := oldCount + hunkDelta

		if !appendLine(fmt.Sprintf("@@ -%d,%d +%d,%d @@", ctxStart, oldCount, newStart, newCount)) {
			break
		}
		cursor := ctxStart
		for k := lo; k <= hi; k++ {
			for ; cursor < norm[k].start; cursor++ {
				if !appendLine(" " + lines[cursor-1]) {
					break
				}
			}
			if truncated {
				break
			}
			for lineNo := norm[k].start; lineNo <= norm[k].end; lineNo++ {
				if !appendLine("-" + lines[lineNo-1]) {
					break
				}
			}
			if truncated {
				break
			}
			for _, added := range norm[k].repl {
				if !appendLine("+" + added) {
					break
				}
			}
			if truncated {
				break
			}
			cursor = norm[k].end + 1
		}
		for ; !truncated && cursor <= ctxEnd; cursor++ {
			if !appendLine(" " + lines[cursor-1]) {
				break
			}
		}
		cumDelta += hunkDelta
		lo = hi + 1
	}

	if truncated {
		if buf.Len() > 0 {
			buf.WriteByte('\n')
		}
		buf.WriteString(editDiffTruncMarker)
	}
	return buf.String()
}
