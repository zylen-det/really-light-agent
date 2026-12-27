package tools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func toolByName(t *testing.T, set *Set, req session.Request, name string) fantasy.AgentTool {
	t.Helper()
	xs, e := set.Tools(context.Background(), req)
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range xs {
		if x.Info().Name == name {
			return x
		}
	}
	t.Fatalf("missing %s", name)
	return nil
}
func TestIndependentToolsMarkedParallel(t *testing.T) {
	s := New(t.TempDir())
	xs, e := s.Tools(context.Background(), session.Request{})
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range xs {
		if x.Info().Name == "read" || x.Info().Name == "grep" || x.Info().Name == "glob" || x.Info().Name == "command" || x.Info().Name == "web_fetch" || x.Info().Name == "web_search" {
			if !x.Info().Parallel {
				t.Errorf("%s not parallel", x.Info().Name)
			}
		}
	}
}

func TestEvictSessionClearsBrowserAndWarned(t *testing.T) {
	s := New(t.TempDir())
	defer s.Close()

	_ = s.browserFor("sess-a")
	_ = s.browserFor("sess-b")
	s.mu.Lock()
	s.warned = map[string]map[string]bool{
		"sess-a": {"srv": true},
		"sess-b": {"srv": true},
	}
	s.mu.Unlock()

	s.EvictSession("sess-a")

	s.mu.Lock()
	_, hasBrowserA := s.browsers["sess-a"]
	_, hasWarnedA := s.warned["sess-a"]
	_, hasBrowserB := s.browsers["sess-b"]
	_, hasWarnedB := s.warned["sess-b"]
	s.mu.Unlock()
	if hasBrowserA || hasWarnedA {
		t.Fatalf("sess-a state not cleared: browser=%v warned=%v", hasBrowserA, hasWarnedA)
	}
	if !hasBrowserB || !hasWarnedB {
		t.Fatalf("sess-b state unexpectedly cleared: browser=%v warned=%v", hasBrowserB, hasWarnedB)
	}
}
func TestEditRejectsStaleRevision(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a.txt")
	if e := os.WriteFile(p, []byte("one\n"), 0600); e != nil {
		t.Fatal(e)
	}
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	read := toolByName(t, s, req, "read")
	r, e := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt"}`})
	if e != nil {
		t.Fatal(e)
	}
	header := strings.SplitN(r.Content, "\n", 2)[0]
	rev := strings.TrimSuffix(strings.TrimPrefix(header, "[a.txt#"), "]")
	if rev != revision([]byte("one\n")) {
		t.Fatalf("read header = %q", header)
	}
	if e := os.WriteFile(p, []byte("changed\n"), 0600); e != nil {
		t.Fatal(e)
	}
	edit := toolByName(t, s, req, "edit")
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","old":"changed","new":"x","revision":"` + rev + `"}`})
	if e != nil {
		t.Fatal(e)
	}
	if !r.IsError || !strings.Contains(r.Content, "stale") {
		t.Fatalf("expected stale error: %+v", r)
	}
}
func TestPathRejectsSymlinkEscape(t *testing.T) {
	d := t.TempDir()
	outside := t.TempDir()
	if e := os.WriteFile(filepath.Join(outside, "x"), []byte("secret"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, filepath.Join(d, "link")); e != nil {
		t.Skip("symlink unavailable")
	}
	s := New(d)
	if _, e := s.path("link/x"); e == nil {
		t.Fatal("symlink escape accepted")
	}
}
func TestCommandConsentIncludesExactCommand(t *testing.T) {
	d := t.TempDir()
	s := New(d)
	var got string
	req := session.Request{CWD: d, Authorize: func(_ context.Context, _, desc string) (bool, error) { got = desc; return false, nil }}
	cmd := toolByName(t, s, req, "command")
	r, e := cmd.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf exact"}`})
	if e != nil {
		t.Fatal(e)
	}
	if !r.IsError || !strings.Contains(got, "printf exact") || !strings.Contains(got, d) {
		t.Fatalf("consent missing details: %q %+v", got, r)
	}
}

func TestGrepUsesRevisionAnchors(t *testing.T) {
	d := t.TempDir()
	if e := os.WriteFile(filepath.Join(d, "a.txt"), []byte("zero\nneedle\n"), 0600); e != nil {
		t.Fatal(e)
	}
	s := New(d)
	req := session.Request{CWD: d}
	g := toolByName(t, s, req, "grep")
	r, e := g.Run(context.Background(), fantasy.ToolCall{Input: `{"pattern":"needle"}`})
	if e != nil {
		t.Fatal(e)
	}
	if r.IsError || !strings.Contains(r.Content, "[a.txt#"+revision([]byte("zero\nneedle\n"))+"]\n2:needle") {
		t.Fatalf("grep=%+v", r)
	}
}

func TestReadAndGrepShowOneRevisionPerFile(t *testing.T) {
	d := t.TempDir()
	for path, body := range map[string]string{"a.txt": "match one\nmatch two\n", "b.txt": "match three\n"} {
		if err := os.WriteFile(filepath.Join(d, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s := New(d)
	req := session.Request{CWD: d}
	read := toolByName(t, s, req, "read")
	r, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","start":2,"end":2}`})
	if err != nil || r.IsError {
		t.Fatalf("read=%+v err=%v", r, err)
	}
	tag := revision([]byte("match one\nmatch two\n"))
	if want := "[a.txt#" + tag + "]\n2:match two\n"; r.Content != want {
		t.Fatalf("read = %q, want %q", r.Content, want)
	}
	grep := toolByName(t, s, req, "grep")
	r, err = grep.Run(context.Background(), fantasy.ToolCall{Input: `{"pattern":"match"}`})
	if err != nil || r.IsError {
		t.Fatalf("grep=%+v err=%v", r, err)
	}
	if strings.Count(r.Content, "[a.txt#"+tag+"]") != 1 || !strings.Contains(r.Content, "1:match one\n2:match two\n") || !strings.Contains(r.Content, "[b.txt#"+revision([]byte("match three\n"))+"]\n1:match three\n") {
		t.Fatalf("grep = %q", r.Content)
	}
}

func TestEditWithFileRevisionAndLineNumbers(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a.txt")
	if e := os.WriteFile(p, []byte("alpha\nbeta\ngamma\n"), 0600); e != nil {
		t.Fatal(e)
	}
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	read := toolByName(t, s, req, "read")
	edit := toolByName(t, s, req, "edit")

	r, e := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt"}`})
	if e != nil || r.IsError {
		t.Fatalf("read=%+v err=%v", r, e)
	}
	rev1 := revision([]byte("alpha\nbeta\ngamma\n"))
	if !strings.Contains(r.Content, "[a.txt#"+rev1+"]\n1:alpha\n2:beta\n3:gamma\n") {
		t.Fatalf("unexpected read output: %q", r.Content)
	}

	// Single-line edit using file revision + start line.
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","revision":"` + rev1 + `","start":2,"content":"BETA"}`})
	if e != nil || r.IsError || !strings.Contains(r.Content, "revision ") {
		t.Fatalf("edit=%+v err=%v", r, e)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("after single-line edit = %q", string(got))
	}

	// Reusing old revision must be rejected as stale.
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","revision":"` + rev1 + `","start":2,"content":"FAIL"}`})
	if e != nil || !r.IsError || !strings.Contains(r.Content, "stale file revision") {
		t.Fatalf("expected stale revision error, got %+v err=%v", r, e)
	}

	// Multi-line range delete using new revision.
	rev2 := revision(got)
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","revision":"` + rev2 + `","start":1,"end":2,"content":""}`})
	if e != nil || r.IsError {
		t.Fatalf("delete edit=%+v err=%v", r, e)
	}
	got, _ = os.ReadFile(p)
	if string(got) != "gamma\n" {
		t.Fatalf("after range delete = %q", string(got))
	}
}
func TestReadableHTMLBoundsAndSkipsScript(t *testing.T) {
	s := readableHTML([]byte(`<html><script>secret()</script><body><h1>Hello</h1><p>world</p></body></html>`))
	if s != "Hello world" {
		t.Fatalf("text=%q", s)
	}
}
func TestConfiguredSearchAdapter(t *testing.T) {
	s := New(t.TempDir())
	s.ConfigureSearch(func(context.Context, string, int) (string, error) { return "local-result", nil })
	req := session.Request{Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	tool := toolByName(t, s, req, "web_search")
	r, e := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"x"}`})
	if e != nil || r.Content != "local-result" {
		t.Fatalf("result=%+v err=%v", r, e)
	}
}

func TestDiscoverReturnsStableEmptyArrayAndHonorsCancellation(t *testing.T) {
	var nilSet *Set
	items, e := nilSet.Discover(context.Background(), session.Request{})
	if e != nil || items == nil {
		t.Fatalf("nil set discover=%#v err=%v", items, e)
	}
	if len(items) != 0 {
		t.Fatalf("nil set discover=%#v", items)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = New(t.TempDir()).Discover(ctx, session.Request{}); !errors.Is(e, context.Canceled) {
		t.Fatalf("canceled discover error=%v", e)
	}
}
func TestEnvConfiguredSearchAdapter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"results":["local"]}`))
	}))
	defer srv.Close()
	t.Setenv("RLA_SEARCH_URL", srv.URL)
	s := New(t.TempDir())
	req := session.Request{Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	tool := toolByName(t, s, req, "web_search")
	r, e := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"x"}`})
	if e != nil || !strings.Contains(r.Content, "local") {
		t.Fatalf("result=%+v err=%v", r, e)
	}
}
