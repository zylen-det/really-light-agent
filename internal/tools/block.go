package tools

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type blockSyntax uint8

const (
	blockSyntaxUnknown blockSyntax = iota
	blockSyntaxBrace
	blockSyntaxPython
)

const (
	maxBraceHeaderLookahead  = 20
	maxPythonHeaderLookahead = 50
)

func classifyBlockSyntax(filePath string) (syntax blockSyntax, singleQuoteStrings bool, isGoBacktick bool) {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".py", ".pyw", ".pyi":
		return blockSyntaxPython, false, false
	case ".go":
		return blockSyntaxBrace, false, true
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts":
		return blockSyntaxBrace, true, false
	case ".php", ".css", ".scss", ".less":
		return blockSyntaxBrace, true, false
	case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".rs", ".java", ".kt", ".kts", ".swift", ".cs", ".scala", ".zig", ".dart", ".groovy":
		return blockSyntaxBrace, false, false
	default:
		return blockSyntaxUnknown, false, false
	}
}

// detectBlockEnd determines the 1-based inclusive end line of a syntactic block
// starting at 1-based start line. It fails safely with guidance rather than guessing.
func detectBlockEnd(lines []string, hasTrailingNL bool, start int, filePath string) (int, string) {
	realCount := len(lines)
	if hasTrailingNL && realCount > 0 && lines[realCount-1] == "" {
		realCount--
	}
	if start < 1 || start > realCount {
		return 0, fmt.Sprintf("block start line %d out of bounds (1-%d)", start, realCount)
	}
	syntax, singleQuoteStrings, isGoBacktick := classifyBlockSyntax(filePath)
	switch syntax {
	case blockSyntaxPython:
		return detectPythonBlockEnd(lines[:realCount], start)
	case blockSyntaxBrace:
		return detectBraceBlockEnd(lines[:realCount], start, singleQuoteStrings, isGoBacktick)
	default:
		if hasTopLevelBrace(lines[start-1], false) {
			return detectBraceBlockEnd(lines[:realCount], start, false, false)
		}
		return 0, fmt.Sprintf("cannot determine block syntax for %q; specify explicit end line", filePath)
	}
}

func hasTopLevelBrace(line string, singleQuoteStrings bool) bool {
	return strings.ContainsRune(stripLineStringsAndComments(line, singleQuoteStrings), '{')
}

func stripLineStringsAndComments(line string, singleQuoteStrings bool) string {
	var b strings.Builder
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		if c == '"' {
			i = skipQuotedOnLine(line, i, '"')
			continue
		}
		if c == '\'' {
			if singleQuoteStrings {
				i = skipQuotedOnLine(line, i, '\'')
				continue
			}
			if end, ok := skipCharLiteral(line, i); ok {
				i = end
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

func skipQuotedOnLine(line string, start int, quote byte) int {
	for i := start + 1; i < len(line); i++ {
		if line[i] == '\\' {
			i++
			continue
		}
		if line[i] == quote {
			return i
		}
	}
	return len(line) - 1
}

// skipCharLiteral matches single-rune or escaped char literals ('x', '\n', '\x7b', '\u1234')
// so Rust lifetimes ('a, 'static) are not misread as multi-character strings.
func skipCharLiteral(line string, start int) (int, bool) {
	i := start + 1
	if i >= len(line) {
		return 0, false
	}
	if line[i] == '\\' {
		i++
		if i >= len(line) {
			return 0, false
		}
		switch line[i] {
		case 'x':
			i += 3
		case 'u':
			i += 5
		case 'U':
			i += 9
		case '0', '1', '2', '3', '4', '5', '6', '7':
			// octal up to 3 digits
			end := min(len(line), i+3)
			for i < end && line[i] >= '0' && line[i] <= '7' {
				i++
			}
		default:
			i++
		}
		if i < len(line) && line[i] == '\'' {
			return i, true
		}
		return 0, false
	}
	_, size := utf8.DecodeRuneInString(line[i:])
	if size == 0 || line[i] == '\'' {
		return 0, false
	}
	i += size
	if i < len(line) && line[i] == '\'' {
		return i, true
	}
	return 0, false
}

func detectBraceBlockEnd(lines []string, start int, singleQuoteStrings, isGoBacktick bool) (int, string) {
	first := strings.TrimSpace(lines[start-1])
	if first == "" || strings.HasPrefix(first, "//") || strings.HasPrefix(first, "/*") || strings.HasPrefix(first, "*") {
		return 0, fmt.Sprintf("block start line %d is blank or a comment; start on the block declaration line or specify explicit end", start)
	}

	var (
		braceDepth     int
		parenDepth     int
		foundOpen      bool
		inBlockComment bool
		inBacktick     bool
		templateDepths []int
	)

	for idx := start - 1; idx < len(lines); idx++ {
		line := lines[idx]
		if !foundOpen {
			if idx-(start-1) > maxBraceHeaderLookahead {
				return 0, fmt.Sprintf("no opening '{' found within %d lines of line %d; specify explicit end", maxBraceHeaderLookahead, start)
			}
			if idx > start-1 && parenDepth == 0 && strings.TrimSpace(line) == "" {
				return 0, fmt.Sprintf("no opening '{' found at line %d before blank line %d; specify explicit end", start, idx+1)
			}
		}

		for i := 0; i < len(line); i++ {
			c := line[i]
			if inBlockComment {
				if c == '*' && i+1 < len(line) && line[i+1] == '/' {
					inBlockComment = false
					i++
				}
				continue
			}
			if inBacktick {
				if !isGoBacktick && c == '\\' {
					i++
					continue
				}
				if !isGoBacktick && c == '$' && i+1 < len(line) && line[i+1] == '{' {
					templateDepths = append(templateDepths, braceDepth)
					braceDepth++
					inBacktick = false
					i++
					continue
				}
				if c == '`' {
					inBacktick = false
				}
				continue
			}

			if c == '/' && i+1 < len(line) {
				if line[i+1] == '/' {
					break
				}
				if line[i+1] == '*' {
					inBlockComment = true
					i++
					continue
				}
			}
			if c == '"' {
				i = skipQuotedOnLine(line, i, '"')
				continue
			}
			if c == '\'' {
				if singleQuoteStrings {
					i = skipQuotedOnLine(line, i, '\'')
					continue
				}
				if end, ok := skipCharLiteral(line, i); ok {
					i = end
					continue
				}
			}
			if c == '`' {
				inBacktick = true
				continue
			}

			switch c {
			case '(', '[':
				parenDepth++
			case ')', ']':
				if parenDepth > 0 {
					parenDepth--
				}
			case ';':
				if !foundOpen && parenDepth == 0 {
					return 0, fmt.Sprintf("statement at line %d ends with ';' before any '{'; specify explicit end", idx+1)
				}
			case '{':
				if foundOpen && braceDepth == 0 {
					return 0, fmt.Sprintf("ambiguous closing line %d opens another block; specify explicit end", idx+1)
				}
				foundOpen = true
				braceDepth++
			case '}':
				if !foundOpen {
					return 0, fmt.Sprintf("line %d closes a preceding block ('}') before opening '{'; specify explicit end", idx+1)
				}
				braceDepth--
				if n := len(templateDepths); n > 0 && braceDepth == templateDepths[n-1] {
					templateDepths = templateDepths[:n-1]
					inBacktick = true
					continue
				}
				if braceDepth < 0 {
					return 0, fmt.Sprintf("unmatched '}' at line %d; specify explicit end", idx+1)
				}
			}
		}

		if foundOpen && braceDepth == 0 && !inBlockComment && !inBacktick {
			return idx + 1, ""
		}
	}

	if !foundOpen {
		return 0, fmt.Sprintf("no opening '{' found starting at line %d; specify explicit end", start)
	}
	return 0, fmt.Sprintf("unclosed '{' or literal starting at line %d before EOF; specify explicit end", start)
}

func indentPrefix(line string) string {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[:i]
}

func indentCompatible(a, b string) bool {
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func detectPythonBlockEnd(lines []string, start int) (int, string) {
	startLine := lines[start-1]
	trimmed := strings.TrimSpace(startLine)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return 0, fmt.Sprintf("block start line %d is blank or a comment; start on the def/class/if header line or specify explicit end", start)
	}
	if strings.HasPrefix(trimmed, "@") {
		return 0, fmt.Sprintf("block start line %d is a decorator; start on the def/class line or specify explicit end", start)
	}
	baseIndent := indentPrefix(startLine)

	// 1. Scan compound header until top-level ':' at parenDepth == 0.
	parenDepth := 0
	tripleQuote := ""
	headerEndIdx := -1
	singleLineSuite := false

	for idx := start - 1; idx < len(lines); idx++ {
		if idx-(start-1) > maxPythonHeaderLookahead {
			return 0, fmt.Sprintf("Python block header starting at line %d exceeds %d lines; specify explicit end", start, maxPythonHeaderLookahead)
		}
		line := lines[idx]
		if idx > start-1 && parenDepth == 0 && tripleQuote == "" {
			if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
				if !indentCompatible(indentPrefix(line), baseIndent) {
					return 0, fmt.Sprintf("mixed tabs and spaces near line %d; specify explicit end", idx+1)
				}
			}
		}
		sawColonAtTop, hasCodeAfterColon, lineCont, errMsg := scanPythonHeaderLine(line, &parenDepth, &tripleQuote)
		if errMsg != "" {
			return 0, fmt.Sprintf("cannot parse Python block header at line %d (%s); specify explicit end", idx+1, errMsg)
		}
		if sawColonAtTop && parenDepth == 0 && tripleQuote == "" {
			headerEndIdx = idx
			singleLineSuite = hasCodeAfterColon
			break
		}
		if parenDepth == 0 && tripleQuote == "" && !lineCont {
			return 0, fmt.Sprintf("line %d does not open a Python block (expected ':'); specify explicit end", start)
		}
	}
	if headerEndIdx < 0 {
		return 0, fmt.Sprintf("incomplete Python block header starting at line %d; specify explicit end", start)
	}
	if singleLineSuite {
		return headerEndIdx + 1, ""
	}

	// 2. Scan indented body lines after headerEndIdx.
	lastBodyIdx := -1
	parenDepth = 0
	tripleQuote = ""

	for idx := headerEndIdx + 1; idx < len(lines); idx++ {
		line := lines[idx]
		if tripleQuote != "" || parenDepth > 0 {
			scanPythonBodyLine(line, &parenDepth, &tripleQuote)
			lastBodyIdx = idx
			continue
		}
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		ind := indentPrefix(line)
		if !indentCompatible(ind, baseIndent) {
			return 0, fmt.Sprintf("mixed tabs and spaces at line %d; specify explicit end", idx+1)
		}
		if strings.HasPrefix(t, "#") {
			if len(ind) > len(baseIndent) {
				lastBodyIdx = idx
			} else if lastBodyIdx >= 0 {
				break
			}
			continue
		}
		if len(ind) <= len(baseIndent) {
			break
		}
		scanPythonBodyLine(line, &parenDepth, &tripleQuote)
		lastBodyIdx = idx
	}

	if tripleQuote != "" || parenDepth > 0 {
		return 0, fmt.Sprintf("unclosed string or delimiter in Python block starting at line %d; specify explicit end", start)
	}
	if lastBodyIdx < 0 {
		return 0, fmt.Sprintf("Python block starting at line %d has no indented body; specify explicit end", start)
	}
	return lastBodyIdx + 1, ""
}

func scanPythonHeaderLine(line string, parenDepth *int, tripleQuote *string) (sawColon, hasAfterColon, lineCont bool, errMsg string) {
	n := len(line)
	for i := 0; i < n; i++ {
		if *tripleQuote != "" {
			if strings.HasPrefix(line[i:], *tripleQuote) {
				*tripleQuote = ""
				i += 2
			} else if line[i] == '\\' {
				i++
			}
			continue
		}
		c := line[i]
		if c == '#' {
			break
		}
		if c == '\\' && i == n-1 {
			lineCont = true
			break
		}
		if c == '"' || c == '\'' {
			tq := line[i : min(n, i+3)]
			if tq == `"""` || tq == `'''` {
				*tripleQuote = tq
				i += 2
				continue
			}
			i = skipQuotedOnLine(line, i, c)
			continue
		}
		switch c {
		case '(', '[', '{':
			*parenDepth++
		case ')', ']', '}':
			if *parenDepth == 0 {
				return false, false, false, "unmatched closing delimiter"
			}
			*parenDepth--
		case ':':
			if *parenDepth == 0 {
				sawColon = true
				rest := strings.TrimSpace(line[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					hasAfterColon = true
				}
				return sawColon, hasAfterColon, false, ""
			}
		}
	}
	return false, false, lineCont, ""
}

func scanPythonBodyLine(line string, parenDepth *int, tripleQuote *string) {
	n := len(line)
	for i := 0; i < n; i++ {
		if *tripleQuote != "" {
			if strings.HasPrefix(line[i:], *tripleQuote) {
				*tripleQuote = ""
				i += 2
			} else if line[i] == '\\' {
				i++
			}
			continue
		}
		c := line[i]
		if c == '#' {
			break
		}
		if c == '"' || c == '\'' {
			tq := line[i : min(n, i+3)]
			if tq == `"""` || tq == `'''` {
				*tripleQuote = tq
				i += 2
				continue
			}
			i = skipQuotedOnLine(line, i, c)
			continue
		}
		switch c {
		case '(', '[', '{':
			*parenDepth++
		case ')', ']', '}':
			if *parenDepth > 0 {
				*parenDepth--
			}
		}
	}
}
