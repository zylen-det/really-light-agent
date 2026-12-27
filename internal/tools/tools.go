package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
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
func (s *Set) RemoveSkill(name string) error               { return s.eco.RemoveSkill(name) }
func (s *Set) RegisterMCP(server ecosystem.MCPServer) error { return s.eco.RegisterMCP(server) }
func (s *Set) RemoveMCP(name string) error                 { return s.eco.RemoveMCP(name) }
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
type editInput struct {
	Path     string  `json:"path"`
	Revision string  `json:"revision,omitempty"`
	Start    int     `json:"start,omitempty"`
	End      int     `json:"end,omitempty"`
	Content  *string `json:"content,omitempty"`
	Old      string  `json:"old,omitempty"`
	New      string  `json:"new,omitempty"`
}
type grepInput struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"`
}
type globInput struct {
	Pattern string `json:"pattern"`
}
type commandInput struct {
	Command    string `json:"command"`
	Background bool   `json:"background,omitempty"`
}

func (s *Set) Tools(ctx context.Context, req session.Request) ([]fantasy.AgentTool, error) {
	base := s.root
	if req.CWD != "" {
		base = req.CWD
	}
	work := &Set{root: base}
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
	read := fantasy.NewAgentTool("read", "Read a UTF-8 file inside the session workspace; output starts with [path#revision] followed by numbered lines", func(ctx context.Context, in pathInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		p, e := work.path(in.Path)
		if e != nil && e.Error() != "exit status 1" {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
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
			out := fmt.Sprintf("[%s#%s] bytes %d-%d of %d\n%s", in.Path, revision(b), *in.ByteOffset, end, len(b), body)
			if end < int64(len(b)) {
				out += fmt.Sprintf("\n[output truncated; continue with byte_offset=%d]", end)
			}
			return fantasy.NewTextResponse(out), nil
		}
		start, end := in.Start, in.End
		if start < 1 {
			start = 1
		}
		lines := strings.Split(string(b), "\n")
		if end <= 0 || end > len(lines) {
			end = len(lines)
		}
		tag := revision(b)
		if in.Revision != "" && in.Revision == tag && req.ReadRevision != nil && req.ReadRevision(in.Path, tag, start, end) {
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
	edit := fantasy.NewAgentTool("edit", "Edit lines in a file using the file revision hash from [path#revision] and 1-based line numbers (revision, start, optional end, content). Omit end to replace one line; set content=\"\" to delete.", func(ctx context.Context, in editInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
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
		if in.Revision != "" && in.Revision != revision(b) {
			return fantasy.NewTextErrorResponse("stale file revision; reread before editing"), nil
		}
		if in.Start > 0 || in.Old == "" {
			if in.Start < 1 {
				return fantasy.NewTextErrorResponse("start line (>= 1) is required"), nil
			}
			if in.Revision == "" {
				return fantasy.NewTextErrorResponse("revision is required when editing by line number; pass the hash from [path#revision]"), nil
			}
			content := ""
			hasContent := in.Content != nil
			if hasContent {
				content = *in.Content
			} else if in.New != "" {
				content = in.New
				hasContent = true
			}
			if !hasContent {
				return fantasy.NewTextErrorResponse("content is required"), nil
			}
			endLine := in.End
			if endLine == 0 {
				endLine = in.Start
			}
			lines := strings.Split(string(b), "\n")
			if endLine < in.Start || endLine > len(lines) {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("line range %d-%d out of bounds (1-%d)", in.Start, endLine, len(lines))), nil
			}
			var repl []string
			if content != "" {
				repl = strings.Split(content, "\n")
			}
			updated := make([]string, 0, len(lines)-(endLine-in.Start+1)+len(repl))
			updated = append(updated, lines[:in.Start-1]...)
			updated = append(updated, repl...)
			updated = append(updated, lines[endLine:]...)
			out := []byte(strings.Join(updated, "\n"))
			if e = os.WriteFile(p, out, 0600); e != nil {
				return fantasy.NewTextErrorResponse(e.Error()), nil
			}
			return fantasy.NewTextResponse(fmt.Sprintf("edited (start line %d, revision %s)", in.Start, revision(out))), nil
		}
		if bytes.Count(b, []byte(in.Old)) != 1 {
			return fantasy.NewTextErrorResponse("old text must occur exactly once"), nil
		}
		startLine := 1 + bytes.Count(b[:bytes.Index(b, []byte(in.Old))], []byte("\n"))
		b = bytes.Replace(b, []byte(in.Old), []byte(in.New), 1)
		if e = os.WriteFile(p, b, 0600); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		return fantasy.NewTextResponse(fmt.Sprintf("edited (start line %d, revision %s)", startLine, revision(b))), nil
	})
	grep := fantasy.NewAgentTool("grep", "Search text recursively inside the session workspace", func(ctx context.Context, in grepInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		p := work.root
		if in.Path != "" {
			var e error
			p, e = work.path(in.Path)
			if e != nil {
				return fantasy.NewTextErrorResponse(e.Error()), nil
			}
		}
		args := []string{"--json", "--no-follow", "--color", "never", in.Pattern, p}
		cmd := exec.CommandContext(ctx, "rg", args...)
		cmd.Dir = work.root
		var b, stderr bytes.Buffer
		matches := &limitedWriter{w: &b, n: maxReadBytes}
		cmd.Stdout = matches
		cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
		e := cmd.Run()
		if e != nil && b.Len() == 0 && e.Error() != "exit status 1" {
			return fantasy.NewTextErrorResponse(strings.TrimSpace(stderr.String() + "\n" + e.Error())), nil
		}
		out := formatRGJSON(b.Bytes(), work.root)
		if matches.truncated {
			out += "[output truncated; narrow the search path or pattern]\n"
		}
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		return fantasy.NewTextResponse(out), nil
	})
	glob := fantasy.NewAgentTool("glob", "Find files by pattern inside the session workspace", func(ctx context.Context, in globInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		if filepath.IsAbs(in.Pattern) || strings.Contains(in.Pattern, "..") && strings.Contains(filepath.Clean(in.Pattern), "..") {
			return fantasy.NewTextErrorResponse("invalid pattern"), nil
		}
		ms, e := filepath.Glob(filepath.Join(work.root, in.Pattern))
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		for i := range ms {
			ms[i], _ = filepath.Rel(work.root, ms[i])
		}
		return fantasy.NewTextResponse(strings.Join(ms, "\n")), nil
	})
	command := fantasy.NewAgentTool("command", "Run a local shell command in the session workspace. Set background=true for long-running commands: it returns immediately with a background ID that the user manages via /ps", func(ctx context.Context, in commandInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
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
		cmd := process.Shell(ctx, in.Command)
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
		writer := io.MultiWriter(artifact, preview)
		cmd.Stdout, cmd.Stderr = writer, writer
		runErr := cmd.Run()
		info, statErr := artifact.Stat()
		if statErr != nil {
			return fantasy.NewTextErrorResponse("cannot inspect command output: " + statErr.Error()), nil
		}
		out := strings.ToValidUTF8(b.String(), "?")
		if info.Size() > commandInlineBytes {
			root, err := filepath.Abs(work.root)
			if err != nil {
				return fantasy.NewTextErrorResponse("cannot resolve workspace: " + err.Error()), nil
			}
			path, err := filepath.Rel(root, artifact.Name())
			if err != nil {
				return fantasy.NewTextErrorResponse("cannot resolve command output path: " + err.Error()), nil
			}
			out = fmt.Sprintf("output truncated; file=%s size=%d bytes\n%s", path, info.Size(), artifactPreview(artifact, b.Bytes()))
		} else {
			_ = os.Remove(artifact.Name())
		}
		if runErr != nil {
			return fantasy.NewTextErrorResponse(out + "\n" + runErr.Error()), nil
		}
		return fantasy.NewTextResponse(out), nil
	})
	parallel(read)
	parallel(grep)
	parallel(glob)
	parallel(command)
	extra := webTools(req, s.browserFor(req.SessionID), s.searchAdapter, filepath.Join(s.root, "screenshots"))
	for _, x := range extra {
		if x.Info().Name == "web_fetch" || x.Info().Name == "web_search" {
			parallel(x)
		}
	}
	all := append([]fantasy.AgentTool{read, write, edit, grep, glob, command}, extra...)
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
	maxReadBytes        = 16 * 1024
	maxReadLines        = 200
)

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
func formatReadRange(lines []string, path, tag string, start, end int) string {
	var out strings.Builder
	fmt.Fprintf(&out, "[%s#%s]\n", path, tag)
	if start < 1 {
		start = 1
	}
	if end > len(lines) {
		end = len(lines)
	}
	offset := 0
	for i := 0; i < start-1 && i < len(lines); i++ {
		offset += len(lines[i]) + 1
	}
	for i := start; i <= end; i++ {
		if i-start >= maxReadLines {
			fmt.Fprintf(&out, "[output truncated; continue with start=%d]\n", i)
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
				fmt.Fprintf(&out, "%s%s\n[output truncated; continue with byte_offset=%d]\n", prefix, strings.ToValidUTF8(line[:count], "?"), offset+count)
			} else {
				fmt.Fprintf(&out, "[output truncated; continue with start=%d]\n", i)
			}
			break
		}
		fmt.Fprintf(&out, "%s%s\n", prefix, strings.ToValidUTF8(line, "?"))
		offset += len(line) + 1
	}
	return out.String()
}
func formatRGJSON(raw []byte, root string) string {
	type matchGroup struct {
		path, tag string
		lines     []string
	}
	var groups []*matchGroup
	byPath := make(map[string]*matchGroup)
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var x struct {
			Type string `json:"type"`
			Data struct {
				Path struct {
					Text string `json:"text"`
				} `json:"path"`
				Lines struct {
					Text string `json:"text"`
				} `json:"lines"`
				Line int `json:"line_number"`
			} `json:"data"`
		}
		if json.Unmarshal(line, &x) != nil || x.Type != "match" {
			continue
		}
		p := x.Data.Path.Text
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		group := byPath[p]
		if group == nil {
			b, e := os.ReadFile(p)
			if e != nil {
				continue
			}
			display := p
			if rel, err := filepath.Rel(root, p); err == nil {
				display = rel
			}
			group = &matchGroup{path: display, tag: revision(b)}
			byPath[p] = group
			groups = append(groups, group)
		}
		group.lines = append(group.lines, fmt.Sprintf("%d:%s", x.Data.Line, strings.TrimSuffix(x.Data.Lines.Text, "\n")))
	}
	var out strings.Builder
	for _, group := range groups {
		fmt.Fprintf(&out, "[%s#%s]\n", group.path, group.tag)
		for _, line := range group.lines {
			out.WriteString(line)
			out.WriteByte('\n')
		}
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
	w         *bytes.Buffer
	n         int64
	truncated bool
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	original := len(p)
	if l.n <= 0 {
		if original > 0 {
			l.truncated = true
		}
		return original, nil
	}
	if int64(len(p)) > l.n {
		l.truncated = true
		p = p[:l.n]
	}
	n, e := l.w.Write(p)
	l.n -= int64(n)
	if e != nil {
		return n, e
	}
	return original, nil
}
