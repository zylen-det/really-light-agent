package tools

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
)

// missingSearchToolHint returns an additive hint when either the executed or
// pre-rewrite command invokes rg and/or fd in command position and that binary
// is missing in the environment.
func missingSearchToolHint(command, origCommand, output string, runErr error) string {
	usedRG, usedFD := invokedSearchTools(command)
	if origCommand != "" {
		origRG, origFD := invokedSearchTools(origCommand)
		usedRG = usedRG || origRG
		usedFD = usedFD || origFD
	}
	if !usedRG && !usedFD {
		return ""
	}
	exitCode := commandExitCode(runErr)
	missingRG := usedRG && isSearchToolMissing("rg", output, exitCode)
	missingFD := usedFD && isSearchToolMissing("fd", output, exitCode)

	switch {
	case missingRG && missingFD:
		return "[hint: rg and fd are not installed in this environment. Use bounded fallbacks instead: grep -RIn --exclude-dir=.git PATTERN . | head -n 200 (content search) and find . -path ./.git -prune -o -name PATTERN -print | head -n 200 (find files).]"
	case missingRG:
		return "[hint: rg is not installed in this environment. Use a bounded fallback instead: grep -RIn --exclude-dir=.git PATTERN . | head -n 200]"
	case missingFD:
		return "[hint: fd is not installed in this environment. Use a bounded fallback instead: find . -path ./.git -prune -o -name PATTERN -print | head -n 200]"
	default:
		return ""
	}
}

func commandExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func isSearchToolMissing(name, output string, exitCode int) bool {
	if outputHasNotFound(output, name) {
		return true
	}
	if exitCode == 0 {
		return false
	}
	_, err := exec.LookPath(name)
	return err != nil
}

func outputHasNotFound(output, name string) bool {
	cmdNotFound := ": " + name + ": command not found"
	notFound := ": " + name + ": not found"
	bareCmdNotFound := name + ": command not found"
	bareNotFound := name + ": not found"
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasSuffix(line, cmdNotFound) ||
			strings.HasSuffix(line, notFound) ||
			line == bareCmdNotFound ||
			line == bareNotFound {
			return true
		}
	}
	return false
}

// invokedSearchTools scans a POSIX shell command string and reports whether
// bare "rg" or "fd" appears in command position (including pipelines, compound
// lists, and $(...)/`...` substitutions), ignoring quoted arguments, redirect
// targets, and explicit paths like ./rg.
func invokedSearchTools(command string) (hasRG, hasFD bool) {
	scanShellWords(command, func(w string, isCmdPos bool, _ string) {
		if !isCmdPos {
			return
		}
		switch w {
		case "rg":
			hasRG = true
		case "fd":
			hasFD = true
		}
	})
	return hasRG, hasFD
}

// invokesLineSearchTool reports whether command invokes rg, grep/egrep/fgrep,
// or git grep in command position.
func invokesLineSearchTool(command string) bool {
	found := false
	scanShellWords(command, func(w string, isCmdPos bool, cmdName string) {
		if found {
			return
		}
		base := filepath.Base(w)
		if isCmdPos {
			switch base {
			case "rg", "grep", "egrep", "fgrep":
				found = true
			}
			return
		}
		if filepath.Base(cmdName) == "git" && w == "grep" {
			found = true
		}
		if filepath.Base(cmdName) == "rtk" {
			switch w {
			case "rg", "grep", "egrep", "fgrep":
				found = true
			}
		}
	})
	return found
}

func scanShellWords(command string, visit func(word string, isCmdPos bool, cmdName string)) {
	atCmdStart := true
	expectRedirect := false
	inSingle := false
	inDouble := false
	var parenDoubleStack []bool
	var word strings.Builder
	var wordQuoted bool
	hasWord := false
	currentCmd := ""

	flushWord := func() {
		if !hasWord {
			return
		}
		w := word.String()
		quoted := wordQuoted
		word.Reset()
		wordQuoted = false
		hasWord = false

		if expectRedirect {
			expectRedirect = false
			return
		}
		if !atCmdStart {
			visit(w, false, currentCmd)
			return
		}
		if !quoted && isEnvAssignment(w) {
			return
		}
		if !quoted && isShellPrefixKeyword(w) {
			return
		}
		currentCmd = w
		visit(w, true, currentCmd)
		atCmdStart = false
	}

	for i := 0; i < len(command); i++ {
		c := command[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				word.WriteByte(c)
			}
			continue
		}
		if inDouble {
			switch c {
			case '"':
				inDouble = false
			case '\\':
				if i+1 < len(command) {
					next := command[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
						i++
						if next != '\n' {
							word.WriteByte(next)
						}
						continue
					}
				}
				word.WriteByte(c)
			case '$':
				if i+1 < len(command) && command[i+1] == '(' {
					flushWord()
					parenDoubleStack = append(parenDoubleStack, true)
					inDouble = false
					atCmdStart = true
					i++
					continue
				}
				word.WriteByte(c)
			case '`':
				flushWord()
				atCmdStart = true
			default:
				word.WriteByte(c)
			}
			continue
		}

		// Unquoted context.
		switch c {
		case ' ', '\t', '\r':
			flushWord()
		case '\n', ';', '|', '&', '{', '`':
			flushWord()
			expectRedirect = false
			atCmdStart = true
			currentCmd = ""
		case '(':
			flushWord()
			parenDoubleStack = append(parenDoubleStack, false)
			expectRedirect = false
			atCmdStart = true
			currentCmd = ""
		case ')':
			flushWord()
			expectRedirect = false
			atCmdStart = false
			currentCmd = ""
			if n := len(parenDoubleStack); n > 0 {
				inDouble = parenDoubleStack[n-1]
				parenDoubleStack = parenDoubleStack[:n-1]
			}
		case '<', '>':
			flushWord()
			expectRedirect = true
		case '#':
			if !hasWord {
				for i+1 < len(command) && command[i+1] != '\n' {
					i++
				}
			} else {
				word.WriteByte(c)
			}
		case '\'':
			inSingle = true
			wordQuoted = true
			hasWord = true
		case '"':
			inDouble = true
			wordQuoted = true
			hasWord = true
		case '\\':
			hasWord = true
			wordQuoted = true
			if i+1 < len(command) {
				i++
				if command[i] != '\n' {
					word.WriteByte(command[i])
				}
			}
		case '$':
			if i+1 < len(command) && command[i+1] == '(' {
				flushWord()
				parenDoubleStack = append(parenDoubleStack, false)
				atCmdStart = true
				currentCmd = ""
				i++
				continue
			}
			hasWord = true
			word.WriteByte(c)
		default:
			hasWord = true
			word.WriteByte(c)
		}
	}
	flushWord()
}

func isEnvAssignment(w string) bool {
	eq := strings.IndexByte(w, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := w[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

func isShellPrefixKeyword(w string) bool {
	switch w {
	case "if", "then", "elif", "else", "do", "while", "until", "!", "{", "time", "nohup", "exec":
		return true
	default:
		return false
	}
}
