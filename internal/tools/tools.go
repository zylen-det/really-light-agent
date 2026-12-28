package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	snapshots     map[string]*snapshotRegistry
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

func (s *Set) snapshotRegistryFor(id string) *snapshotRegistry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshots == nil {
		s.snapshots = make(map[string]*snapshotRegistry)
	}
	reg := s.snapshots[id]
	if reg == nil {
		reg = newSnapshotRegistry(maxSessionSnapshotEntries, maxSessionSnapshotBytes)
		s.snapshots[id] = reg
	}
	return reg
}

// EvictSession closes and removes per-session browser, snapshot, and warning state,
// and forwards the eviction to the underlying ecosystem manager.
func (s *Set) EvictSession(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	b := s.browsers[sessionID]
	delete(s.browsers, sessionID)
	if s.snapshots != nil {
		delete(s.snapshots, sessionID)
	}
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
	s.snapshots = make(map[string]*snapshotRegistry)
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

type pathInput struct {
	Path       string `json:"path"`
	Revision   string `json:"revision,omitempty"`
	Start      int    `json:"start,omitempty"`
	End        int    `json:"end,omitempty"`
	ByteOffset *int64 `json:"byte_offset,omitempty"`
	ByteLimit  int    `json:"byte_limit,omitempty"`
}
type writeInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}
type commandInput struct {
	Command    string `json:"command"`
	Background bool   `json:"background,omitempty"`
	Parallel   bool   `json:"parallel,omitempty"`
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
	snapshots := s.snapshotRegistryFor(req.SessionID)
	read := fantasy.NewAgentTool("read", "Read a UTF-8 file (up to 2000 lines or 50KB); returns [path#revision] and numbered lines. Use start/end or byte_offset/byte_limit to continue.", func(ctx context.Context, in pathInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		p, e := work.path(in.Path)
		if e != nil && e.Error() != "exit status 1" {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		tag := revision(b)
		snapshots.put(p, tag, string(b))
		if in.ByteOffset != nil {
			if *in.ByteOffset < 0 || *in.ByteOffset > int64(len(b)) {
				return fantasy.NewTextErrorResponse("byte_offset is outside the file"), nil
			}
			limit := in.ByteLimit
			if limit <= 0 || limit > maxReadBytes {
				limit = maxReadBytes
			}
			end := min(int64(len(b)), *in.ByteOffset+int64(limit))
			for end < int64(len(b)) && end > *in.ByteOffset && !utf8.RuneStart(b[end]) {
				end--
			}
			if end == *in.ByteOffset && end < int64(len(b)) {
				end = min(int64(len(b)), *in.ByteOffset+int64(limit))
			}
			body := strings.ToValidUTF8(string(b[*in.ByteOffset:end]), "?")
			out := fmt.Sprintf("[%s#%s] bytes %d-%d of %d\n%s", in.Path, tag, *in.ByteOffset, end, len(b), body)
			if end < int64(len(b)) {
				out += fmt.Sprintf("\n[output truncated; continue with byte_offset=%d]", end)
			}
			return fantasy.NewTextResponse(out), nil
		}
		lines := splitFileLines(b)
		start, end := in.Start, in.End
		if start < 1 {
			start = 1
		}
		if len(lines) == 0 && in.Start > 1 {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("start line %d is beyond end of file (0 lines total)", in.Start)), nil
		}
		if len(lines) > 0 && start > len(lines) {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("start line %d is beyond end of file (%d lines total)", start, len(lines))), nil
		}
		if end > 0 && end < start {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("invalid line range %d-%d (end < start)", start, end)), nil
		}
		if end <= 0 || end > len(lines) {
			end = len(lines)
		}
		if len(lines) > 0 && in.Revision != "" && in.Revision == tag && req.ReadRevision != nil && req.ReadRevision(in.Path, tag, start, end) {
			return fantasy.NewTextResponse("unchanged"), nil
		}
		return fantasy.NewTextResponse(formatReadRange(lines, in.Path, tag, start, end)), nil
	})
	write := fantasy.NewAgentTool("write", "Write a UTF-8 file inside the session workspace", func(ctx context.Context, in writeInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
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
		out, smallestStart, warning, diff, errMsg := applyEditsWithSnapshots(b, in, p, snapshots)
		if errMsg != "" {
			return fantasy.NewTextErrorResponse(errMsg), nil
		}
		if e = os.WriteFile(p, out, 0600); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		newRev := revision(out)
		snapshots.put(p, newRev, string(out))
		resp := fmt.Sprintf("edited (start line %d, revision %s)", smallestStart, newRev)
		if warning != "" {
			resp += "\n" + warning
		}
		if diff != "" {
			resp += "\n" + diff
		}
		return fantasy.NewTextResponse(resp), nil
	})
	command := fantasy.NewAgentTool("command", "Run shell command in workspace. background=true returns /ps ID. parallel=true only for read-only queries (rg/fd/ls); omit if mutating/unsure.", func(ctx context.Context, in commandInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		description := "Run command in " + work.root + ": " + in.Command
		if note := permissionNote(ctx); note != "" {
			description += "\n" + note
		}
		if e := guard(ctx, description); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		if in.Background {
			if req.StartBackground == nil {
				return fantasy.NewTextErrorResponse("background commands are unavailable in this runtime"), nil
			}
			id, e := req.StartBackground(in.Command)
			if e != nil {
				return fantasy.NewTextErrorResponse("cannot start background command: " + e.Error()), nil
			}
			return fantasy.NewTextResponse("background command started: " + id + "\nmanage with /ps; output log: .rla-outputs/background/" + id + ".log"), nil
		}
		cmdCtx, cancelCmd := context.WithCancel(ctx)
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
		artifact, err := os.CreateTemp(outDir, "command-*.log")
		if err != nil {
			return fantasy.NewTextErrorResponse("cannot create command output file: " + err.Error()), nil
		}
		defer artifact.Close()
		var b bytes.Buffer
		preview := &limitedWriter{w: &b, n: commandInlineBytes}
		// Kill the producer process group when disk output exceeds maxCommandLogBytes so
		// runaway commands (e.g. recursive grep) cannot fill disk or waste CPU draining pipes.
		diskLog := &limitedWriter{
			w:          artifact,
			n:          maxCommandLogBytes,
			onLimit:    cancelCmd,
			errOnLimit: errCommandOutputLimit,
		}
		writer := io.MultiWriter(preview, diskLog)
		cmd.Stdout, cmd.Stderr = writer, writer
		runErr := cmd.Run()
		info, statErr := artifact.Stat()
		if statErr != nil {
			return fantasy.NewTextErrorResponse("cannot inspect command output: " + statErr.Error()), nil
		}
		out := strings.ToValidUTF8(b.String(), "?")
		truncatedOutput := diskLog.truncated || info.Size() > commandInlineBytes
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
					maxCommandLogBytes, diskLog.seen, path, info.Size(), artifactPreview(artifact, b.Bytes()),
				)
				return fantasy.NewTextErrorResponse(msg), nil
			}
			out = fmt.Sprintf("output truncated; file=%s size=%d bytes\n%s", path, info.Size(), artifactPreview(artifact, b.Bytes()))
		} else {
			_ = os.Remove(artifact.Name())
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
		if !truncatedOutput {
			out = augmentSearchOutput(work, snapshots, in.Command, origCmd, out)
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
	extra := webTools(req, s.browserFor(req.SessionID), s.searchAdapter, filepath.Join(s.root, "screenshots"))
	for _, x := range extra {
		if x.Info().Name == "web_fetch" || x.Info().Name == "web_search" {
			parallel(x)
		}
	}
	all := append([]fantasy.AgentTool{read, write, edit, command}, extra...)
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
	commandInlineBytes  = 8 * 1024
	commandPreviewBytes = 4 * 1024
	maxCommandLogBytes  = 1 << 20
	maxReadBytes        = 50 * 1024
	maxReadLines        = 2000
	maxSearchBytes      = 16 * 1024
)

var errCommandOutputLimit = errors.New("command output cap exceeded")

func artifactPreview(f *os.File, head []byte) string {
	if len(head) > commandPreviewBytes {
		head = head[:commandPreviewBytes]
	}
	info, err := f.Stat()
	if err != nil {
		return "head:\n" + strings.ToValidUTF8(string(head), "?")
	}
	start := max(int64(0), info.Size()-commandPreviewBytes)
	tail := make([]byte, info.Size()-start)
	n, _ := f.ReadAt(tail, start)
	return fmt.Sprintf("head:\n%s\ntail:\n%s", strings.ToValidUTF8(string(head), "?"), strings.ToValidUTF8(string(tail[:n]), "?"))
}
func revision(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:8]) }
func splitFileLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func formatReadRange(lines []string, path, tag string, start, end int) string {
	var out strings.Builder
	fmt.Fprintf(&out, "[%s#%s]\n", path, tag)
	total := len(lines)
	if total == 0 {
		return out.String()
	}
	if start < 1 {
		start = 1
	}
	if end > total {
		end = total
	}
	offset := 0
	for i := 0; i < start-1 && i < total; i++ {
		offset += len(lines[i]) + 1
	}
	for i := start; i <= end; i++ {
		if i-start >= maxReadLines {
			fmt.Fprintf(&out, "[output truncated; showing lines %d-%d of %d (%d-line limit); continue with start=%d]\n", start, i-1, total, maxReadLines, i)
			break
		}
		prefix := fmt.Sprintf("%d:", i)
		line := lines[i-1]
		if out.Len()+len(prefix)+len(line)+1 > maxReadBytes {
			if i == start {
				count := max(0, maxReadBytes-out.Len()-len(prefix)-1)
				if count > len(line) {
					count = len(line)
				}
				for count > 0 && count < len(line) && !utf8.RuneStart(line[count]) {
					count--
				}
				fmt.Fprintf(&out, "%s%s\n[output truncated; showing line %d of %d (50KB limit); continue with byte_offset=%d]\n", prefix, strings.ToValidUTF8(line[:count], "?"), i, total, offset+count)
			} else {
				fmt.Fprintf(&out, "[output truncated; showing lines %d-%d of %d (50KB limit); continue with start=%d]\n", start, i-1, total, i)
			}
			break
		}
		fmt.Fprintf(&out, "%s%s\n", prefix, strings.ToValidUTF8(line, "?"))
		offset += len(line) + 1
	}
	return out.String()
}
func (s *Set) path(p string) (string, error) {
	if p == "" || filepath.IsAbs(p) {
		return "", fmt.Errorf("path must be relative")
	}
	base, e := filepath.Abs(s.root)
	if e != nil {
		return "", e
	}
	full, e := filepath.Abs(filepath.Join(base, p))
	if e != nil {
		return "", e
	}
	rel, e := filepath.Rel(base, full)
	if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes workspace")
	}
	check := full
	if _, e := os.Lstat(check); e != nil {
		check = filepath.Dir(check)
	}
	realBase, e := filepath.EvalSymlinks(base)
	if e != nil {
		return "", e
	}
	realCheck, e := filepath.EvalSymlinks(check)
	if e != nil {
		return "", e
	}
	rel, e = filepath.Rel(realBase, realCheck)
	if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes workspace")
	}
	return full, nil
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
