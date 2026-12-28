package tools

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
)

const (
	editToolDescription  = `Edit file via edits:[{start,end?,block?,content}] using [path#revision]. Batch all changes to a file in one call, merging nearby changes without spanning large unchanged regions. block=true replaces a syntactic block at start (omit end). Every edit changes line numbers and revision—use the edit response for follow-up edits, not an earlier read.`
	diffContextLines     = 2
	staleContextLines    = 4
	maxHunkMergeGap      = 4
	maxEditDiffBytes     = 4096
	maxStaleContextLines = 80
	maxStaleContextBytes = 4096
	editDiffTruncMarker  = "[diff truncated]"
)

type lineEdit struct {
	Start   int     `json:"start" description:"1-based start line."`
	End     int     `json:"end,omitempty" description:"1-based inclusive end line (omit for 1 line or block=true)."`
	Block   bool    `json:"block,omitempty" description:"Replace full brace/indent block starting at start."`
	Content *string `json:"content" description:"Replacement text (\"\" deletes)."`
}

type editInput struct {
	Path     string     `json:"path"`
	Revision string     `json:"revision"`
	Edits    []lineEdit `json:"edits" description:"Non-overlapping edits for this revision."`
}

type normalizedEdit struct {
	start   int
	end     int
	isBlock bool
	repl    []string
}

type lineWindow struct {
	start int
	end   int
}

func applyEdits(b []byte, in editInput) (out []byte, smallestStart int, diff string, errMsg string) {
	out, smallestStart, _, diff, errMsg = applyEditsWithSnapshots(b, in, in.Path, nil)
	return out, smallestStart, diff, errMsg
}

func applyEditsWithSnapshots(b []byte, in editInput, resolvedPath string, reg *snapshotRegistry) (out []byte, smallestStart int, warning string, diff string, errMsg string) {
	if in.Revision == "" {
		return nil, 0, "", "", "revision is required; pass the hash from [path#revision]"
	}
	if len(in.Edits) == 0 {
		return nil, 0, "", "", "edits array is required (use a 1-element array for a single change)"
	}

	for _, ed := range in.Edits {
		if ed.Start < 1 {
			return nil, 0, "", "", "start line (>= 1) is required"
		}
		if ed.Block && ed.End != 0 {
			return nil, 0, "", "", "block=true cannot be combined with end"
		}
		if !ed.Block && ed.End != 0 && ed.End < ed.Start {
			return nil, 0, "", "", fmt.Sprintf("line range %d-%d invalid (end < start)", ed.Start, ed.End)
		}
		if ed.Content == nil {
			return nil, 0, "", "", "content is required"
		}
	}

	curContent := string(b)
	curRev := revision(b)
	curLines := strings.Split(curContent, "\n")
	curTrailingNL := strings.HasSuffix(curContent, "\n")

	if in.Revision != curRev {
		return applyStaleEdits(curLines, curTrailingNL, curRev, in, resolvedPath, reg)
	}

	norm, errMsg := resolveEditsOnLines(curLines, curTrailingNL, in.Path, in.Edits)
	if errMsg != "" {
		return nil, 0, "", "", errMsg
	}

	if errMsg := checkSortedNoOverlap(norm); errMsg != "" {
		return nil, 0, "", "", errMsg
	}

	out, diff = applyNormalizedEdits(curLines, norm)
	return out, norm[0].start, "", diff, ""
}

func resolveEditsOnLines(lines []string, hasTrailingNL bool, filePath string, edits []lineEdit) ([]normalizedEdit, string) {
	norm := make([]normalizedEdit, 0, len(edits))
	for _, ed := range edits {
		end := ed.End
		if ed.Block {
			var errMsg string
			end, errMsg = detectBlockEnd(lines, hasTrailingNL, ed.Start, filePath)
			if errMsg != "" {
				return nil, errMsg
			}
		} else {
			if end == 0 {
				end = ed.Start
			}
			if end > len(lines) {
				return nil, fmt.Sprintf("line range %d-%d out of bounds (1-%d)", ed.Start, end, len(lines))
			}
		}
		var repl []string
		if *ed.Content != "" {
			repl = strings.Split(*ed.Content, "\n")
		}
		norm = append(norm, normalizedEdit{start: ed.Start, end: end, isBlock: ed.Block, repl: repl})
	}
	return norm, ""
}

func checkSortedNoOverlap(norm []normalizedEdit) string {
	slices.SortFunc(norm, func(a, b normalizedEdit) int {
		return cmp.Compare(a.start, b.start)
	})
	for i := 1; i < len(norm); i++ {
		if norm[i].start <= norm[i-1].end {
			return fmt.Sprintf("overlapping edit ranges %d-%d and %d-%d", norm[i-1].start, norm[i-1].end, norm[i].start, norm[i].end)
		}
	}
	return ""
}

func applyNormalizedEdits(lines []string, norm []normalizedEdit) ([]byte, string) {
	// Single forward pass over sorted non-overlapping edits uses 1-based line numbers directly.
	var updated []string
	cursor := 0
	for _, ed := range norm {
		updated = append(updated, lines[cursor:ed.start-1]...)
		updated = append(updated, ed.repl...)
		cursor = ed.end
	}
	updated = append(updated, lines[cursor:]...)
	return []byte(strings.Join(updated, "\n")), buildEditDiff(lines, norm)
}

func applyStaleEdits(curLines []string, curTrailingNL bool, curRev string, in editInput, resolvedPath string, reg *snapshotRegistry) (out []byte, smallestStart int, warning string, diff string, errMsg string) {
	snapContent, known := "", false
	if reg != nil {
		snapContent, known = reg.get(resolvedPath, in.Revision)
	}
	if !known {
		wins := rawEditWindows(in.Edits)
		ctx := formatTargetContextLines(in.Path, curRev, curLines, curTrailingNL, wins)
		return nil, 0, "", "", fmt.Sprintf("stale file revision: unknown revision %s (never issued in this session for %s); current revision is %s\n%s", in.Revision, in.Path, curRev, ctx)
	}

	oldLines := strings.Split(snapContent, "\n")
	oldTrailingNL := strings.HasSuffix(snapContent, "\n")
	oldNorm, errMsg := resolveEditsOnLines(oldLines, oldTrailingNL, in.Path, in.Edits)
	if errMsg != "" {
		wins := rawEditWindows(in.Edits)
		ctx := formatTargetContextLines(in.Path, curRev, curLines, curTrailingNL, wins)
		return nil, 0, "", "", fmt.Sprintf("stale file revision %s (%s); current revision is %s\n%s", in.Revision, errMsg, curRev, ctx)
	}

	ops := difflib.NewMatcher(oldLines, curLines).GetOpCodes()
	mapped := make([]normalizedEdit, 0, len(oldNorm))
	var failReasons []string

	for _, ed := range oldNorm {
		mStart, mEnd, ok := remapUnchangedRange(ops, ed.start, ed.end)
		if !ok {
			failReasons = append(failReasons, fmt.Sprintf("range %d-%d overlaps changed lines", ed.start, ed.end))
			continue
		}
		if ed.isBlock {
			curEnd, bErr := detectBlockEnd(curLines, curTrailingNL, mStart, in.Path)
			if bErr != "" || curEnd != mEnd {
				failReasons = append(failReasons, fmt.Sprintf("block at line %d changed boundary", ed.start))
				continue
			}
		}
		mapped = append(mapped, normalizedEdit{
			start:   mStart,
			end:     mEnd,
			isBlock: ed.isBlock,
			repl:    ed.repl,
		})
	}

	if len(failReasons) > 0 {
		wins := approxMappedWindows(ops, oldNorm)
		ctx := formatTargetContextLines(in.Path, curRev, curLines, curTrailingNL, wins)
		return nil, 0, "", "", fmt.Sprintf("stale file revision %s (%s); current revision is %s\n%s", in.Revision, strings.Join(failReasons, "; "), curRev, ctx)
	}

	if overlapErr := checkSortedNoOverlap(mapped); overlapErr != "" {
		wins := make([]lineWindow, 0, len(mapped))
		for _, ed := range mapped {
			wins = append(wins, lineWindow{start: ed.start, end: ed.end})
		}
		ctx := formatTargetContextLines(in.Path, curRev, curLines, curTrailingNL, wins)
		return nil, 0, "", "", fmt.Sprintf("stale file revision %s (%s after remapping); current revision is %s\n%s", in.Revision, overlapErr, curRev, ctx)
	}

	out, diff = applyNormalizedEdits(curLines, mapped)
	warn := fmt.Sprintf("[warning: file changed since revision %s; line anchors were remapped to current revision %s]", in.Revision, curRev)
	return out, mapped[0].start, warn, diff, ""
}

// remapUnchangedRange maps a 1-based inclusive range [start, end] in oldLines
// to curLines only when the entire range lies inside a single 'e' (equal) opcode,
// guaranteeing no lines inside the range were modified, deleted, or inserted into.
func remapUnchangedRange(ops []difflib.OpCode, start, end int) (mappedStart, mappedEnd int, ok bool) {
	iStart, iEnd := start-1, end
	for _, op := range ops {
		if op.Tag == 'e' && op.I1 <= iStart && iEnd <= op.I2 {
			return op.J1 + (iStart - op.I1) + 1, op.J1 + (iEnd - op.I1), true
		}
	}
	return 0, 0, false
}

func rawEditWindows(edits []lineEdit) []lineWindow {
	wins := make([]lineWindow, 0, len(edits))
	for _, ed := range edits {
		end := ed.End
		if ed.Block {
			end = ed.Start + 15
		} else if end < ed.Start {
			end = ed.Start
		}
		wins = append(wins, lineWindow{start: ed.Start, end: end})
	}
	return wins
}

func approxMappedWindows(ops []difflib.OpCode, edits []normalizedEdit) []lineWindow {
	mapLine := func(lineNo int, preferEnd bool) int {
		idx := lineNo - 1
		for _, op := range ops {
			if idx >= op.I1 && idx < op.I2 {
				if op.Tag == 'e' {
					return op.J1 + (idx - op.I1) + 1
				}
				if preferEnd && op.J2 > op.J1 {
					return op.J2
				}
				return op.J1 + 1
			}
			if op.I1 == op.I2 && idx == op.I1 {
				if preferEnd && op.J2 > op.J1 {
					return op.J2
				}
				return op.J1 + 1
			}
		}
		if len(ops) > 0 {
			last := ops[len(ops)-1]
			return max(1, last.J2)
		}
		return lineNo
	}
	wins := make([]lineWindow, 0, len(edits))
	for _, ed := range edits {
		s := mapLine(ed.start, false)
		e := mapLine(ed.end, true)
		if e < s {
			e = s
		}
		wins = append(wins, lineWindow{start: s, end: e})
	}
	return wins
}

func formatTargetContextLines(path, curRev string, curLines []string, hasTrailingNL bool, rawWindows []lineWindow) string {
	realCount := len(curLines)
	if hasTrailingNL && realCount > 0 && curLines[realCount-1] == "" {
		realCount--
	}
	if realCount == 0 {
		return fmt.Sprintf("[%s#%s]\n[empty file]", path, curRev)
	}

	wins := make([]lineWindow, 0, len(rawWindows))
	for _, w := range rawWindows {
		s := max(1, min(realCount, w.start)-staleContextLines)
		e := min(realCount, max(1, w.end)+staleContextLines)
		if e < s {
			s, e = e, s
		}
		wins = append(wins, lineWindow{start: s, end: e})
	}
	if len(wins) == 0 {
		wins = append(wins, lineWindow{start: 1, end: min(realCount, 1+2*staleContextLines)})
	}
	slices.SortFunc(wins, func(a, b lineWindow) int {
		if c := cmp.Compare(a.start, b.start); c != 0 {
			return c
		}
		return cmp.Compare(a.end, b.end)
	})
	merged := []lineWindow{wins[0]}
	for _, w := range wins[1:] {
		last := &merged[len(merged)-1]
		if w.start <= last.end+2 {
			if w.end > last.end {
				last.end = w.end
			}
		} else {
			merged = append(merged, w)
		}
	}

	var out strings.Builder
	fmt.Fprintf(&out, "[%s#%s]", path, curRev)
	linesWritten := 0
	truncated := false
	for idx, w := range merged {
		if truncated {
			break
		}
		if idx > 0 {
			out.WriteString("\n...")
		}
		for ln := w.start; ln <= w.end; ln++ {
			entry := fmt.Sprintf("\n%d:%s", ln, strings.ToValidUTF8(curLines[ln-1], "?"))
			if linesWritten >= maxStaleContextLines || out.Len()+len(entry) > maxStaleContextBytes {
				out.WriteString("\n[context truncated]")
				truncated = true
				break
			}
			out.WriteString(entry)
			linesWritten++
		}
	}
	return out.String()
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
