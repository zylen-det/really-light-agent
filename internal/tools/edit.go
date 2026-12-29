package tools

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	editToolDescription = "Edit a single file using exact text replacement. Every edits[].oldText must match a unique, non-overlapping region of the original file. If two changes affect the same block or nearby lines, merge them into one edit instead of emitting overlapping edits. Do not include large unchanged regions just to connect distant changes."
	missHintMaxLines    = 12
)

type textEdit struct {
	OldText *string `json:"oldText" description:"Exact text for one targeted replacement. It must be unique in the original file and must not overlap with any other edits[].oldText in the same call."`
	NewText *string `json:"newText" description:"Replacement text for this targeted edit."`
}

type editInput struct {
	Path  string     `json:"path" description:"Path to the file to edit (relative or absolute)"`
	Edits []textEdit `json:"edits" description:"One or more targeted replacements. Each edit is matched against the original file, not incrementally. Do not include overlapping or nested edits. If two changes touch the same block or nearby lines, merge them into one edit instead."`
}

type byteSpan struct {
	start int
	end   int
}

type resolvedEdit struct {
	start   int
	end     int
	newText string
}

func applyEdits(b []byte, in editInput) (out []byte, errMsg string) {
	if len(in.Edits) == 0 {
		return nil, "edits array is required (use a 1-element array for a single change)"
	}
	for _, ed := range in.Edits {
		if ed.OldText == nil {
			return nil, "oldText is required"
		}
		if *ed.OldText == "" {
			return nil, "oldText must not be empty"
		}
		if ed.NewText == nil {
			return nil, "newText is required"
		}
	}

	orig := string(b)
	hasCRLF := strings.Contains(orig, "\r\n")
	resolved := make([]resolvedEdit, 0, len(in.Edits))

	for _, ed := range in.Edits {
		matches := findMatchesWithTolerance(orig, *ed.OldText)
		if len(matches) == 0 {
			return nil, buildMissError(in.Path, orig, *ed.OldText, *ed.NewText)
		}
		if len(matches) > 1 {
			return nil, fmt.Sprintf("oldText matched %d times in %s; add surrounding context to match uniquely", len(matches), in.Path)
		}
		repl := *ed.NewText
		if hasCRLF {
			repl = strings.ReplaceAll(strings.ReplaceAll(repl, "\r\n", "\n"), "\n", "\r\n")
		}
		resolved = append(resolved, resolvedEdit{
			start:   matches[0].start,
			end:     matches[0].end,
			newText: repl,
		})
	}

	slices.SortFunc(resolved, func(a, b resolvedEdit) int {
		if c := cmp.Compare(a.start, b.start); c != 0 {
			return c
		}
		return cmp.Compare(a.end, b.end)
	})
	for i := 1; i < len(resolved); i++ {
		if resolved[i].start < resolved[i-1].end {
			return nil, "overlapping edits in batch; merge nearby changes into one edit"
		}
	}

	var buf strings.Builder
	buf.Grow(len(orig))
	cursor := 0
	for _, ed := range resolved {
		buf.WriteString(orig[cursor:ed.start])
		buf.WriteString(ed.newText)
		cursor = ed.end
	}
	buf.WriteString(orig[cursor:])
	return []byte(buf.String()), ""
}

// findMatchesWithTolerance tries opencode v2 tolerance layers in order:
// 1. exact
// 2. typographic normalization (curly quotes, dashes, special spaces)
// 3. per-line trailing-whitespace-insensitive
// 4. CRLF/LF difference
// Uniqueness is judged at the first layer that finds at least one match.
func findMatchesWithTolerance(orig, oldText string) []byteSpan {
	if m := findAllExact(orig, oldText); len(m) > 0 {
		return m
	}
	if m := findAllTypographic(orig, oldText); len(m) > 0 {
		return m
	}
	if m := findAllTrailingWS(orig, oldText); len(m) > 0 {
		return m
	}
	if m := findAllCRLF(orig, oldText); len(m) > 0 {
		return m
	}
	return nil
}

func findAllExact(haystack, needle string) []byteSpan {
	if needle == "" {
		return nil
	}
	var out []byteSpan
	pos := 0
	for pos <= len(haystack)-len(needle) {
		idx := strings.Index(haystack[pos:], needle)
		if idx < 0 {
			break
		}
		start := pos + idx
		out = append(out, byteSpan{start: start, end: start + len(needle)})
		pos = start + 1
	}
	return out
}

func normalizeTypographicRune(r rune) (byte, bool) {
	switch r {
	case '\u2018', '\u2019', '\u201A', '\u201B':
		return '\'', true
	case '\u201C', '\u201D', '\u201E', '\u201F':
		return '"', true
	case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
		return '-', true
	case '\u00A0', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2007', '\u2008', '\u2009', '\u200A', '\u202F', '\u205F', '\u3000':
		return ' ', true
	default:
		return 0, false
	}
}

func normalizeTypographicWithOffsets(s string) (string, []int) {
	var b strings.Builder
	b.Grow(len(s))
	offsets := make([]int, 0, len(s)+1)
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if rep, ok := normalizeTypographicRune(r); ok {
			b.WriteByte(rep)
			offsets = append(offsets, i)
		} else {
			b.WriteString(s[i : i+w])
			for k := range w {
				offsets = append(offsets, i+k)
			}
		}
		i += w
	}
	offsets = append(offsets, len(s))
	return b.String(), offsets
}

func findAllTypographic(orig, oldText string) []byteSpan {
	normOrig, offsets := normalizeTypographicWithOffsets(orig)
	normOld, _ := normalizeTypographicWithOffsets(oldText)
	raw := findAllExact(normOrig, normOld)
	if len(raw) == 0 {
		return nil
	}
	out := make([]byteSpan, len(raw))
	for i, sp := range raw {
		out[i] = byteSpan{start: offsets[sp.start], end: offsets[sp.end]}
	}
	return out
}

type lineSpan struct {
	start int
	end   int
	hasNL bool
}

func splitLineSpans(s string) []lineSpan {
	var spans []lineSpan
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			spans = append(spans, lineSpan{start: start, end: i, hasNL: true})
			start = i + 1
		}
	}
	spans = append(spans, lineSpan{start: start, end: len(s), hasNL: false})
	return spans
}

func findAllTrailingWS(orig, oldText string) []byteSpan {
	hasTrailingNL := strings.HasSuffix(oldText, "\n")
	oldBody := strings.TrimSuffix(oldText, "\n")
	oldLines := strings.Split(oldBody, "\n")
	if len(oldLines) == 0 {
		return nil
	}
	origSpans := splitLineSpans(orig)
	if len(origSpans) < len(oldLines) {
		return nil
	}
	trimmedOld := make([]string, len(oldLines))
	for i, l := range oldLines {
		trimmedOld[i] = strings.TrimRight(l, " \t")
	}

	var out []byteSpan
	for i := 0; i <= len(origSpans)-len(oldLines); i++ {
		matched := true
		for k := range oldLines {
			line := orig[origSpans[i+k].start:origSpans[i+k].end]
			if strings.TrimRight(line, " \t") != trimmedOld[k] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		last := origSpans[i+len(oldLines)-1]
		end := last.end
		if hasTrailingNL {
			if !last.hasNL {
				continue
			}
			end++
		}
		out = append(out, byteSpan{start: origSpans[i].start, end: end})
	}
	return out
}

func findAllCRLF(orig, oldText string) []byteSpan {
	if !strings.Contains(orig, "\r\n") && !strings.Contains(oldText, "\r\n") {
		return nil
	}
	var b strings.Builder
	b.Grow(len(orig))
	offsets := make([]int, 0, len(orig)+1)
	for i := 0; i < len(orig); i++ {
		if i+1 < len(orig) && orig[i] == '\r' && orig[i+1] == '\n' {
			b.WriteByte('\n')
			offsets = append(offsets, i)
			i++
			continue
		}
		b.WriteByte(orig[i])
		offsets = append(offsets, i)
	}
	offsets = append(offsets, len(orig))
	lfOrig := b.String()
	lfOld := strings.ReplaceAll(oldText, "\r\n", "\n")

	var raw []byteSpan
	if m := findAllExact(lfOrig, lfOld); len(m) > 0 {
		raw = m
	} else if m := findAllTypographic(lfOrig, lfOld); len(m) > 0 {
		raw = m
	} else if m := findAllTrailingWS(lfOrig, lfOld); len(m) > 0 {
		raw = m
	}
	if len(raw) == 0 {
		return nil
	}
	out := make([]byteSpan, len(raw))
	for i, sp := range raw {
		out[i] = byteSpan{start: offsets[sp.start], end: offsets[sp.end]}
	}
	return out
}

func textPresentInFile(orig, text string) bool {
	if text == "" {
		return false
	}
	return len(findMatchesWithTolerance(orig, text)) > 0
}

func stripAllWhitespace(s string) string {
	return strings.Join(strings.Fields(s), "")
}

func buildMissError(path, orig, oldText, newText string) string {
	var msg strings.Builder
	fmt.Fprintf(&msg, "oldText not found in %s", path)
	if textPresentInFile(orig, newText) {
		msg.WriteString("\n(hint: newText is already present in the file; this edit may already be applied)")
	}
	if hint := nearestBlockHint(path, orig, oldText); hint != "" {
		msg.WriteByte('\n')
		msg.WriteString(hint)
	}
	return msg.String()
}

func nearestBlockHint(path, orig, oldText string) string {
	origLF := strings.ReplaceAll(orig, "\r\n", "\n")
	origLines := strings.Split(strings.TrimSuffix(origLF, "\n"), "\n")
	if len(origLines) == 0 || (len(origLines) == 1 && origLines[0] == "") {
		return ""
	}
	oldLF := strings.ReplaceAll(oldText, "\r\n", "\n")
	oldLines := strings.Split(strings.TrimSuffix(oldLF, "\n"), "\n")

	origNorm := make([]string, len(origLines))
	for i, l := range origLines {
		origNorm[i] = stripAllWhitespace(l)
	}
	oldNorm := make([]string, len(oldLines))
	for i, l := range oldLines {
		oldNorm[i] = stripAllWhitespace(l)
	}

	votes := make(map[int]int)
	for oi, o := range oldNorm {
		if o == "" {
			continue
		}
		for fi, f := range origNorm {
			if f == o {
				votes[fi-oi]++
			}
		}
	}
	bestShift, bestVotes := 0, 0
	for shift, v := range votes {
		if v > bestVotes || (v == bestVotes && shift < bestShift) {
			bestVotes = v
			bestShift = shift
		}
	}
	if bestVotes == 0 {
		return ""
	}

	center := max(1, bestShift+1)
	winStart := max(1, center-2)
	winEnd := min(len(origLines), winStart+missHintMaxLines-1)
	if winEnd-winStart+1 < missHintMaxLines && winStart > 1 {
		winStart = max(1, winEnd-missHintMaxLines+1)
	}

	var out strings.Builder
	fmt.Fprintf(&out, "Nearest match in %s (lines %d-%d):\n", path, winStart, winEnd)
	for ln := winStart; ln <= winEnd; ln++ {
		fmt.Fprintf(&out, "%d: %s\n", ln, origLines[ln-1])
	}
	return strings.TrimSuffix(out.String(), "\n")
}
