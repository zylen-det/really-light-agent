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
// tags when command output contains recognizable rg/grep path:line:content matches
// or line:content matches for a single-file search, and registers each tagged
// file snapshot in the session registry.
func augmentSearchOutput(work *Set, reg *snapshotRegistry, command, origCommand, out string) string {
	if out == "" || work == nil {
		return out
	}
	if !invokesLineSearchTool(command) && (origCommand == "" || !invokesLineSearchTool(origCommand)) {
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
		if len(tags) >= maxSearchRevisionFiles {
			truncated = true
			break
		}
		if tag, ok := tagWorkspaceFile(work, reg, seen, candPath); ok {
			tags = append(tags, tag)
		}
	}

	if len(tags) == 0 && hasLineNumberedOutput(out) {
		cmdForOperands := command
		if origCommand != "" {
			cmdForOperands = origCommand
		}
		if singlePath, ok := singleFileSearchOperand(cmdForOperands); ok {
			if tag, ok := tagWorkspaceFile(work, reg, seen, singlePath); ok {
				tags = append(tags, tag)
			}
		}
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

func tagWorkspaceFile(work *Set, reg *snapshotRegistry, seen map[string]bool, candPath string) (string, bool) {
	cleanRel, resolved, ok := resolveWorkspaceSearchPath(work, candPath)
	if !ok {
		return "", false
	}
	if seen != nil {
		if seen[resolved] {
			return "", false
		}
		seen[resolved] = true
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotFileBytes {
		return "", false
	}
	b, err := os.ReadFile(resolved)
	if err != nil || int64(len(b)) > maxSnapshotFileBytes || isBinaryContent(b) {
		return "", false
	}
	rev := revision(b)
	if reg != nil {
		reg.put(resolved, rev, string(b))
	}
	return fmt.Sprintf("[%s#%s]", cleanRel, rev), true
}

func hasLineNumberedOutput(out string) bool {
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if j := strings.IndexByte(line, ':'); j > 0 && isPositiveInt(line[:j]) {
			return true
		}
	}
	return false
}

func isPositiveInt(s string) bool {
	if s == "" {
		return false
	}
	for k := 0; k < len(s); k++ {
		if s[k] < '0' || s[k] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1
}

type shellCmd struct {
	name string
	args []string
}

func singleFileSearchOperand(command string) (string, bool) {
	var cmds []shellCmd
	scanShellWords(command, func(w string, isCmdPos bool, _ string) {
		if isCmdPos {
			cmds = append(cmds, shellCmd{name: w})
			return
		}
		if len(cmds) > 0 {
			cmds[len(cmds)-1].args = append(cmds[len(cmds)-1].args, w)
		}
	})

	var toolBase string
	var toolArgs []string
	searchCount := 0
	for _, c := range cmds {
		base := filepath.Base(c.name)
		if base == "cd" || base == "pushd" || base == "popd" {
			return "", false
		}
		if b, args, ok := lineSearchArgs(base, c.args); ok {
			searchCount++
			if searchCount > 1 {
				return "", false
			}
			toolBase = b
			toolArgs = args
		}
	}
	if searchCount != 1 {
		return "", false
	}

	var positionals []string
	afterDoubleDash := false
	expectFlagVal := false
	hasExplicitPattern := false

	for _, arg := range toolArgs {
		if expectFlagVal {
			expectFlagVal = false
			continue
		}
		if afterDoubleDash {
			positionals = append(positionals, arg)
			continue
		}
		if arg == "--" {
			afterDoubleDash = true
			continue
		}
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				flagName := arg[:eq]
				if flagName == "--regexp" || flagName == "--file" {
					hasExplicitPattern = true
				}
				continue
			}
			if arg == "--regexp" || arg == "--file" {
				hasExplicitPattern = true
				expectFlagVal = true
				continue
			}
			if longFlagTakesArg(arg) {
				expectFlagVal = true
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for i := 1; i < len(arg); i++ {
				ch := arg[i]
				if ch == 'e' || ch == 'f' {
					hasExplicitPattern = true
				}
				if shortFlagTakesArg(toolBase, ch) {
					if i+1 == len(arg) {
						expectFlagVal = true
					}
					break
				}
			}
			continue
		}
		positionals = append(positionals, arg)
	}

	var pathOperands []string
	if hasExplicitPattern {
		pathOperands = positionals
	} else if len(positionals) >= 2 {
		pathOperands = positionals[1:]
	}
	if len(pathOperands) != 1 {
		return "", false
	}
	return pathOperands[0], true
}

func lineSearchArgs(base string, args []string) (string, []string, bool) {
	switch base {
	case "rg", "grep", "egrep", "fgrep":
		return base, args, true
	case "git":
		if len(args) > 0 && args[0] == "grep" {
			return "git", args[1:], true
		}
	case "rtk":
		if len(args) > 0 {
			switch args[0] {
			case "rg", "grep", "egrep", "fgrep":
				return args[0], args[1:], true
			}
		}
	}
	return "", nil, false
}

func shortFlagTakesArg(toolBase string, ch byte) bool {
	switch ch {
	case 'e', 'f', 'm', 'A', 'B', 'C', 'd':
		return true
	case 'g', 't', 'T', 'M', 'j', 'E', 'r':
		return toolBase == "rg"
	case 'D':
		return toolBase != "rg"
	case 'O':
		return toolBase == "git"
	default:
		return false
	}
}

func longFlagTakesArg(flag string) bool {
	switch flag {
	case "--glob", "--iglob", "--type", "--type-not", "--type-add", "--type-clear",
		"--max-count", "--after-context", "--before-context", "--context",
		"--max-columns", "--threads", "--encoding", "--engine", "--color", "--colour",
		"--colors", "--path-separator", "--pre", "--pre-glob", "--sort", "--sortr",
		"--hostname-bin", "--max-depth", "--max-filesize", "--replace",
		"--context-separator", "--field-context-separator", "--field-match-separator",
		"--directories", "--devices", "--exclude", "--exclude-from", "--exclude-dir",
		"--include", "--label", "--binary-files", "--open-files-in-pager", "--parent-basename":
		return true
	default:
		return false
	}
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
	if !isPositiveInt(rest[:j]) {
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
