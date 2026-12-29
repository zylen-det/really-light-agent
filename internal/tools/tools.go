package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/process"
	"really-light-agent/internal/session"
)

type Set struct {
	root          string
	mu            sync.Mutex
	browsers      map[string]*browserState
	warned        map[string]map[string]bool
	eco           *ecosystem.Manager
	searchAdapter SearchAdapter
	preHooks      []PreToolHook
	postHooks     []PostToolHook
	turnEndHooks  []func(context.Context, session.Request, error)
	extensions    []extensionInfo
}
type SearchAdapter func(context.Context, string, int) (string, error)

// Configure adds explicitly trusted ecosystem descriptors. Project files are
// never loaded implicitly; callers must opt in through the operator config.
func (s *Set) Configure(skills []string, mcp []ecosystem.MCPServer) {
	for _, p := range skills {
		s.eco.AddSkillPath(p)
	}
	for _, m := range mcp {
		if m.Trusted {
			s.eco.AddMCP(m)
		}
	}
}

// SkillContent exposes the enabled skill's SKILL.md content by canonical name
// for prompt-time @skill expansion. Disabled or unknown skills report false.
func (s *Set) SkillContent(name string) (string, bool) {
	if s.eco == nil {
		return "", false
	}
	return s.eco.SkillContent(name)
}
func New(root string) *Set {
	s := &Set{
		root:     root,
		browsers: make(map[string]*browserState),
		eco:      ecosystem.New(root),
	}
	if endpoint := os.Getenv("RLA_SEARCH_URL"); endpoint != "" {
		s.searchAdapter = customSearchAdapter(endpoint, os.Getenv("RLA_SEARCH_API_KEY"))
	}
	s.registerBuiltinRTKHook()
	if root != "" {
		if cfg, err := LoadHooksFile(filepath.Join(root, "hooks.json")); err == nil {
			_ = s.ConfigureHooks(cfg)
		}
	}
	return s
}

func (s *Set) TurnEndHooks() []func(context.Context, session.Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(([]func(context.Context, session.Request, error))(nil), s.turnEndHooks...)
}

func (s *Set) AddPreToolHook(h PreToolHook) {
	if h == nil {
		return
	}
	s.mu.Lock()
	s.preHooks = append(s.preHooks, h)
	s.mu.Unlock()
}

func (s *Set) AddPostToolHook(h PostToolHook) {
	if h == nil {
		return
	}
	s.mu.Lock()
	s.postHooks = append(s.postHooks, h)
	s.mu.Unlock()
}

func (s *Set) browserFor(id string) *browserState {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.browsers[id]
	if b == nil {
		b = newBrowserState()
		s.browsers[id] = b
	}
	return b
}

// EvictSession closes and removes per-session browser and warning state,
// and forwards the eviction to the underlying ecosystem manager.
func (s *Set) EvictSession(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	b := s.browsers[sessionID]
	delete(s.browsers, sessionID)
	if s.warned != nil {
		delete(s.warned, sessionID)
	}
	s.mu.Unlock()
	if b != nil {
		b.close()
	}
	if s.eco != nil {
		s.eco.EvictSession(sessionID)
	}
}

func (s *Set) Close() error {
	s.mu.Lock()
	bs := make([]*browserState, 0, len(s.browsers))
	for _, b := range s.browsers {
		bs = append(bs, b)
	}
	s.browsers = make(map[string]*browserState)
	s.mu.Unlock()
	for _, b := range bs {
		b.close()
	}
	return s.eco.Close()
}
func (s *Set) ConfigureSearch(adapter SearchAdapter) { s.searchAdapter = adapter }

// Discover lists trusted ecosystem metadata without starting MCP processes or
// reading full skill resources. It is used by the frontend command
// surface and keeps discovery behind the same runtime-owned registry.
func (s *Set) Discover(ctx context.Context, req session.Request) ([]ecosystem.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil || s.eco == nil {
		return []ecosystem.Item{}, nil
	}
	items, err := s.eco.Discover(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	managed := make(map[string]bool)
	for _, kind := range []string{"skill", "mcp"} {
		xs, e := s.eco.ManagedList(ctx, kind)
		if e != nil {
			return nil, e
		}
		for _, x := range xs {
			managed[kind+":"+x.Name] = x.Enabled
		}
	}
	out := items[:0]
	for _, item := range items {
		if enabled, ok := managed[item.Kind+":"+item.Name]; !ok || enabled {
			out = append(out, item)
		}
	}
	return out, nil
}

func (s *Set) ManagedList(ctx context.Context, kind string) ([]ecosystem.ManagedItem, error) {
	if kind == "extension" {
		return s.extensionList(), nil
	}
	return s.eco.ManagedList(ctx, kind)
}
func (s *Set) SetEcosystemEnabled(kind, name string, enabled bool) error {
	if kind == "extension" {
		if !s.hasExtension(name) {
			return os.ErrNotExist
		}
		// Persist extension enabled/disabled state via ecosystem.json using
		// SetDisabled directly since extensions are registered in tools.Set.
		return s.eco.SetExtensionEnabled(name, enabled)
	}
	if kind == "mcp" {
		s.mu.Lock()
		s.warned = nil
		s.mu.Unlock()
	}
	return s.eco.SetEnabled(kind, name, enabled)
}

// SetHome overrides the implicit ~/.agents/skills scan on the underlying
// ecosystem manager. An empty string disables the home scan.
func (s *Set) SetHome(home string) {
	if s != nil && s.eco != nil {
		s.eco.SetHome(home)
	}
}
func (s *Set) InstallSkill(source, name string) error       { return s.eco.InstallSkill(source, name) }
func (s *Set) RemoveSkill(name string) error                { return s.eco.RemoveSkill(name) }
func (s *Set) RegisterMCP(server ecosystem.MCPServer) error { return s.eco.RegisterMCP(server) }
func (s *Set) RemoveMCP(name string) error                  { return s.eco.RemoveMCP(name) }
func (s *Set) RefreshMCP(ctx context.Context, sessionID, name string) error {
	if s == nil || s.eco == nil {
		return nil
	}
	return s.eco.RefreshMCP(ctx, sessionID, name)
}

type readInput struct {
	Path   string `json:"path" description:"Path to the file to read (relative or absolute)"`
	Offset int    `json:"offset,omitempty" description:"Line number to start reading from (1-indexed)"`
	Limit  int    `json:"limit,omitempty" description:"Maximum number of lines to read"`
}
type writeInput struct {
	Path    string `json:"path" description:"Path to the file to write (relative or absolute)"`
	Content string `json:"content" description:"Content to write to the file"`
}
type bashInput struct {
	Command string  `json:"command" description:"Shell command to execute"`
	Timeout float64 `json:"timeout,omitempty" description:"Timeout in seconds (optional, no default timeout)"`
}

func (s *Set) Tools(ctx context.Context, req session.Request) ([]fantasy.AgentTool, error) {
	base := s.root
	if req.CWD != "" {
		base = req.CWD
	}
	work := &Set{root: base}
	if req.Authorize != nil {
		origAuth := req.Authorize
		authSem := make(chan struct{}, 1)
		req.Authorize = func(ctx context.Context, tool, description string) (bool, error) {
			select {
			case authSem <- struct{}{}:
				defer func() { <-authSem }()
			case <-ctx.Done():
				return false, ctx.Err()
			}
			return origAuth(ctx, tool, description)
		}
	}
	guard := func(ctx context.Context, action string) error {
		if req.Authorize == nil {
			return fmt.Errorf("authorization required for %s", action)
		}
		ok, e := req.Authorize(ctx, action, "Approve coding tool operation: "+action)
		if e != nil {
			return e
		}
		if !ok {
			return session.ErrPermissionDenied
		}
		return nil
	}
	read := fantasy.NewAgentTool("read", "Read the contents of a file. Supports text files and images (jpg, png, gif, webp, bmp). Images are sent as attachments. For text files, output is truncated to 2000 lines or 50KB (whichever is hit first). Use offset/limit for large files. When you need the full file, continue with offset until complete.", func(ctx context.Context, in readInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		p, e := work.path(in.Path)
		if e != nil && e.Error() != "exit status 1" {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		if mediaType := imageMediaType(p); mediaType != "" {
			resp := fantasy.NewImageResponse(b, mediaType)
			resp.Content = fmt.Sprintf("Read image file %s [%s]", in.Path, mediaType)
			return resp, nil
		}
		lines := splitFileLines(b)
		start := in.Offset
		if start < 1 {
			start = 1
		}
		if len(lines) == 0 && in.Offset > 1 {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("offset %d is beyond end of file (0 lines total)", in.Offset)), nil
		}
		if len(lines) > 0 && start > len(lines) {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("offset %d is beyond end of file (%d lines total)", start, len(lines))), nil
		}
		end := len(lines)
		if in.Limit > 0 && start+in.Limit-1 < end {
			end = start + in.Limit - 1
		}
		return fantasy.NewTextResponse(formatReadRange(lines, in.Path, start, end, maxReadLines, maxReadBytes)), nil
	})
	write := fantasy.NewAgentTool("write", "Write content to a file. Creates the file if it doesn't exist, overwrites if it does. Automatically creates parent directories.", func(ctx context.Context, in writeInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		if e := guard(ctx, "write "+in.Path); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		p, e := work.path(in.Path)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		if e = os.MkdirAll(filepath.Dir(p), 0700); e == nil {
			e = os.WriteFile(p, []byte(in.Content), 0600)
		}
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		return fantasy.NewTextResponse("written"), nil
	})
	edit := fantasy.NewAgentTool("edit", editToolDescription, func(ctx context.Context, in editInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		if e := guard(ctx, "edit "+in.Path); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		p, e := work.path(in.Path)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		out, errMsg := applyEdits(b, in)
		if errMsg != "" {
			return fantasy.NewTextErrorResponse(errMsg), nil
		}
		if e = os.WriteFile(p, out, 0600); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		return fantasy.NewTextResponse(fmt.Sprintf("Edited %s (%d replacements)", in.Path, len(in.Edits))), nil
	})
	bash := fantasy.NewAgentTool("bash", "Execute a bash command in the current working directory. Returns stdout and stderr. Output is truncated to last 2000 lines or 50KB (whichever is hit first). If truncated, full output is saved to a temp file. Optionally provide a timeout in seconds.", func(ctx context.Context, in bashInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		description := "Run command in " + work.root + ": " + in.Command
		if note := permissionNote(ctx); note != "" {
			description += "\n" + note
		}
		if e := guard(ctx, description); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		var (
			cmdCtx    context.Context
			cancelCmd context.CancelFunc
		)
		if in.Timeout > 0 {
			cmdCtx, cancelCmd = context.WithTimeout(ctx, time.Duration(in.Timeout*float64(time.Second)))
		} else {
			cmdCtx, cancelCmd = context.WithCancel(ctx)
		}
		defer cancelCmd()
		cmd := process.Shell(cmdCtx, in.Command)
		cmd.Dir = work.root
		cmd.Env = os.Environ()
		process.Configure(cmd)
		outDir := filepath.Join(work.root, ".rla-outputs")
		if err := os.MkdirAll(outDir, 0700); err != nil {
			return fantasy.NewTextErrorResponse("cannot create command output directory: " + err.Error()), nil
		}
		outDir, err := work.path(".rla-outputs")
		if err != nil {
			return fantasy.NewTextErrorResponse("invalid command output directory: " + err.Error()), nil
		}
		artifact, err := os.CreateTemp(outDir, "bash-*.log")
		if err != nil {
			return fantasy.NewTextErrorResponse("cannot create command output file: " + err.Error()), nil
		}
		defer artifact.Close()
		// Kill the producer process group when disk output exceeds maxCommandLogBytes so
		// runaway commands (e.g. recursive grep) cannot fill disk or waste CPU draining pipes.
		diskLog := &limitedWriter{
			w:          artifact,
			n:          maxCommandLogBytes,
			onLimit:    cancelCmd,
			errOnLimit: errCommandOutputLimit,
		}
		cmd.Stdout, cmd.Stderr = diskLog, diskLog
		runErr := cmd.Run()
		timedOut := in.Timeout > 0 && errors.Is(cmdCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		info, statErr := artifact.Stat()
		if statErr != nil {
			return fantasy.NewTextErrorResponse("cannot inspect command output: " + statErr.Error()), nil
		}
		tailOut, tailTruncated, readErr := readTailOutput(artifact, info.Size(), commandInlineBytes, maxBashLines)
		if readErr != nil {
			return fantasy.NewTextErrorResponse("cannot read command output: " + readErr.Error()), nil
		}
		out := tailOut
		truncatedOutput := diskLog.truncated || tailTruncated
		if truncatedOutput {
			root, err := filepath.Abs(work.root)
			if err != nil {
				return fantasy.NewTextErrorResponse("cannot resolve workspace: " + err.Error()), nil
			}
			path, err := filepath.Rel(root, artifact.Name())
			if err != nil {
				return fantasy.NewTextErrorResponse("cannot resolve command output path: " + err.Error()), nil
			}
			if diskLog.truncated {
				msg := fmt.Sprintf(
					"command terminated: output exceeded %d-byte cap (saw >=%d bytes; kept file=%s size=%d bytes). Narrow the command (e.g. add head, a more specific rg pattern, or --max-count).\n%s",
					maxCommandLogBytes, diskLog.seen, path, info.Size(), tailOut,
				)
				return fantasy.NewTextErrorResponse(msg), nil
			}
			out = fmt.Sprintf("output truncated; file=%s size=%d bytes\n%s", path, info.Size(), tailOut)
		} else {
			_ = os.Remove(artifact.Name())
		}
		if timedOut {
			msg := fmt.Sprintf("command timed out after %g seconds", in.Timeout)
			if out != "" {
				msg = out + "\n" + msg
			}
			return fantasy.NewTextErrorResponse(msg), nil
		}
		origCmd := originalCommand(ctx)
		hint := missingSearchToolHint(in.Command, origCmd, out, runErr)
		if runErr != nil {
			msg := out + "\n" + runErr.Error()
			if hint != "" {
				msg += "\n" + hint
			}
			return fantasy.NewTextErrorResponse(msg), nil
		}
		if hint != "" {
			if out != "" && !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			out += hint
		}
		return fantasy.NewTextResponse(out), nil
	})
	parallel(read)
	all := []fantasy.AgentTool{read, bash, edit, write}
	if os.Getenv("RLA_WEB_TOOLS") != "0" {
		extra := webTools(req, s.browserFor(req.SessionID), s.searchAdapter, filepath.Join(s.root, "screenshots"))
		for _, x := range extra {
			if x.Info().Name == "web_fetch" || x.Info().Name == "web_search" {
				parallel(x)
			}
		}
		all = append(all, extra...)
	}
	usedNames := make(map[string]bool, len(all))
	for _, t := range all {
		usedNames[t.Info().Name] = true
	}
	all = append(all, s.mcpTools(ctx, req, usedNames)...)
	s.mu.Lock()
	pre := append([]PreToolHook(nil), s.preHooks...)
	post := append([]PostToolHook(nil), s.postHooks...)
	s.mu.Unlock()
	if len(pre) > 0 || len(post) > 0 {
		for i, t := range all {
			all[i] = &hookedTool{inner: t, req: req, pre: pre, post: post}
		}
	}
	return all, nil
}

func parallel(t fantasy.AgentTool) {
	if x, ok := t.(interface{ SetParallel(bool) }); ok {
		x.SetParallel(true)
	}
}

const (
	commandInlineBytes = 50 * 1024
	maxCommandLogBytes = 1 << 20
	maxBashLines       = 2000
	maxReadBytes       = 50 * 1024
	maxReadLines       = 2000
	maxSearchBytes     = 16 * 1024
)

var errCommandOutputLimit = errors.New("command output cap exceeded")

func imageMediaType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	default:
		return ""
	}
}

// readTailOutput reads the tail of f up to maxBytes or maxLines (whichever is hit first).
func readTailOutput(f *os.File, size int64, maxBytes, maxLines int) (string, bool, error) {
	if size <= 0 {
		return "", false, nil
	}
	truncated := false
	start := int64(0)
	if size > int64(maxBytes) {
		truncated = true
		start = size - int64(maxBytes)
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, err
	}
	buf = buf[:n]
	if start > 0 {
		for len(buf) > 0 && !utf8.RuneStart(buf[0]) {
			buf = buf[1:]
		}
		// Drop partial leading line unless the window starts right after a newline.
		var prev [1]byte
		if _, perr := f.ReadAt(prev[:], start-1); perr == nil && prev[0] != '\n' {
			if idx := strings.IndexByte(string(buf), '\n'); idx >= 0 && idx+1 < len(buf) {
				buf = buf[idx+1:]
			}
		}
	}
	text := strings.ToValidUTF8(string(buf), "?")
	if maxLines > 0 {
		trimmed := strings.TrimSuffix(text, "\n")
		lines := strings.Split(trimmed, "\n")
		if len(lines) > maxLines {
			truncated = true
			hasTrailingNL := strings.HasSuffix(text, "\n")
			text = strings.Join(lines[len(lines)-maxLines:], "\n")
			if hasTrailingNL {
				text += "\n"
			}
		}
	}
	return text, truncated, nil
}
func splitFileLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func formatReadRange(lines []string, path string, start, end, lineCap, byteCap int) string {
	total := len(lines)
	if total == 0 {
		return fmt.Sprintf("[%s: 0 lines]\n", path)
	}
	if start < 1 {
		start = 1
	}
	if end > total {
		end = total
	}
	var body strings.Builder
	var footer string
	shownEnd := start - 1
	headerReserve := len(path) + 64
	for i := start; i <= end; i++ {
		if i-start >= lineCap {
			footer = fmt.Sprintf("[output truncated; showing lines %d-%d of %d (%d-line limit); continue with offset=%d]\n", start, i-1, total, lineCap, i)
			break
		}
		line := strings.ToValidUTF8(lines[i-1], "?")
		if headerReserve+body.Len()+len(line)+1 > byteCap {
			if i == start {
				count := max(0, byteCap-headerReserve-1)
				if count > len(line) {
					count = len(line)
				}
				for count > 0 && count < len(line) && !utf8.RuneStart(line[count]) {
					count--
				}
				body.WriteString(line[:count])
				body.WriteByte('\n')
				shownEnd = i
				footer = fmt.Sprintf("[output truncated; line %d of %d exceeds %dKB limit]\n", i, total, byteCap/1024)
			} else {
				footer = fmt.Sprintf("[output truncated; showing lines %d-%d of %d (%dKB limit); continue with offset=%d]\n", start, i-1, total, byteCap/1024, i)
			}
			break
		}
		body.WriteString(line)
		body.WriteByte('\n')
		shownEnd = i
	}
	if footer == "" && shownEnd < total {
		footer = fmt.Sprintf("[%d more lines in file; continue with offset=%d]\n", total-shownEnd, shownEnd+1)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "[%s: lines %d-%d of %d]\n", path, start, shownEnd, total)
	out.WriteString(body.String())
	if footer != "" {
		out.WriteString(footer)
	}
	return out.String()
}
func (s *Set) path(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("path is required")
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	base, e := filepath.Abs(s.root)
	if e != nil {
		return "", e
	}
	return filepath.Abs(filepath.Join(base, p))
}

type limitedWriter struct {
	w          io.Writer
	n          int64
	seen       int64
	written    int64
	truncated  bool
	onLimit    func()
	errOnLimit error
	limited    bool
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	original := len(p)
	l.seen += int64(original)
	if l.n <= 0 {
		if original > 0 {
			l.truncated = true
			l.triggerLimit()
			if l.errOnLimit != nil {
				return 0, l.errOnLimit
			}
		}
		return original, nil
	}
	hitLimit := false
	if int64(len(p)) > l.n {
		l.truncated = true
		hitLimit = true
		p = p[:l.n]
	}
	n, e := l.w.Write(p)
	l.n -= int64(n)
	l.written += int64(n)
	if e != nil {
		return n, e
	}
	if hitLimit {
		l.triggerLimit()
		if l.errOnLimit != nil {
			return n, l.errOnLimit
		}
	}
	return original, nil
}

func (l *limitedWriter) triggerLimit() {
	if l.limited {
		return
	}
	l.limited = true
	if l.onLimit != nil {
		l.onLimit()
	}
}
