package tools

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	maxSearchRevisionFiles = 20
	binaryCheckBytes       = 8192
)

// augmentSearchOutput appends a delimited [revisions] section with [path#revision]
// tags when command output contains recognizable rg/grep path:line:content matches,
// and registers each tagged file snapshot in the session registry.
func augmentSearchOutput(work *Set, reg *snapshotRegistry, command, out string) string {
	if out == "" || work == nil || !invokesLineSearchTool(command) {
		return out
	}
	seen := make(map[string]bool)
	var tags []string
	truncated := false

	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimRight(line, "\r")
		candPath, ok := parseSearchResultPath(line)
		if !ok {
			continue
		}
		cleanRel, resolved, ok := resolveWorkspaceSearchPath(work, candPath)
		if !ok {
			continue
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true

		if len(tags) >= maxSearchRevisionFiles {
			truncated = true
			break
		}

		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotFileBytes {
			continue
		}
		b, err := os.ReadFile(resolved)
		if err != nil || int64(len(b)) > maxSnapshotFileBytes || isBinaryContent(b) {
			continue
		}
		rev := revision(b)
		if reg != nil {
			reg.put(resolved, rev, string(b))
		}
		tags = append(tags, fmt.Sprintf("[%s#%s]", cleanRel, rev))
	}

	if len(tags) == 0 {
		return out
	}

	var sb strings.Builder
	sb.WriteString(out)
	if !strings.HasSuffix(out, "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteString("---\n[revisions]\n")
	for _, t := range tags {
		sb.WriteString(t)
		sb.WriteByte('\n')
	}
	if truncated {
		fmt.Fprintf(&sb, "[revisions capped at %d files]\n", maxSearchRevisionFiles)
	}
	return sb.String()
}

func parseSearchResultPath(line string) (string, bool) {
	i := strings.IndexByte(line, ':')
	if i <= 0 {
		return "", false
	}
	candPath := line[:i]
	rest := line[i+1:]
	j := strings.IndexByte(rest, ':')
	if j <= 0 {
		return "", false
	}
	lineNumStr := rest[:j]
	for k := 0; k < len(lineNumStr); k++ {
		if lineNumStr[k] < '0' || lineNumStr[k] > '9' {
			return "", false
		}
	}
	n, err := strconv.Atoi(lineNumStr)
	if err != nil || n < 1 {
		return "", false
	}
	return candPath, true
}

func resolveWorkspaceSearchPath(work *Set, candPath string) (cleanRel, resolved string, ok bool) {
	if candPath == "" || strings.ContainsRune(candPath, 0) {
		return "", "", false
	}
	relPath := candPath
	if filepath.IsAbs(candPath) {
		absBase, err := filepath.Abs(work.root)
		if err != nil {
			return "", "", false
		}
		rel, err := filepath.Rel(absBase, candPath)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", "", false
		}
		relPath = rel
	}
	resolved, err := work.path(relPath)
	if err != nil {
		return "", "", false
	}
	return filepath.ToSlash(filepath.Clean(relPath)), resolved, true
}

func isBinaryContent(b []byte) bool {
	if len(b) > binaryCheckBytes {
		b = b[:binaryCheckBytes]
	}
	return bytes.IndexByte(b, 0) >= 0
}
