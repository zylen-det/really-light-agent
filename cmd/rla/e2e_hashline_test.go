package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
)

func extractHashlineToolResult(body, marker string) string {
	var req struct {
		Contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				FunctionResponse map[string]any `json:"functionResponse"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if json.Unmarshal([]byte(body), &req) == nil {
		for i := len(req.Contents) - 1; i >= 0; i-- {
			for _, p := range req.Contents[i].Parts {
				if fr := p.FunctionResponse; fr != nil {
					resp, _ := fr["response"].(map[string]any)
					if s, ok := resp["result"].(string); ok && (marker == "" || strings.Contains(s, marker)) {
						return s
					}
					if s, ok := resp["output"].(string); ok && (marker == "" || strings.Contains(s, marker)) {
						return s
					}
					raw, _ := json.Marshal(fr)
					if marker == "" || strings.Contains(string(raw), marker) {
						return string(raw)
					}
				}
			}
		}
	}
	return body
}

func runHashlineGeminiE2E(t *testing.T, workDir string, handler func(step int, body string, w http.ResponseWriter)) []string {
	t.Helper()
	step := 0
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reqs = append(reqs, string(body))
		step++
		w.Header().Set("Content-Type", "text/event-stream")
		handler(step, string(body), w)
	}))
	defer srv.Close()

	root := t.TempDir()
	blob, err := json.Marshal(map[string]engine.ProviderConfig{
		"gemini": {ID: "gemini", Name: "gemini", Protocol: "completions", BaseURL: srv.URL + "/v1beta", Connected: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "providers.json"), blob, 0600); err != nil {
		t.Fatal(err)
	}
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := engine.OpenCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLA_API_KEY_GEMINI", "test-key")

	ts := tools.New(root)
	defer ts.Close()
	r := engine.New(root, engine.Config{
		Catalog: cat, Credentials: creds, Factory: engine.DefaultFactory(creds, cat),
		Tools: ts.Tools, SkillLookup: ts.SkillContent,
	})
	mgr, err := session.New(filepath.Join(root, "sessions"), r)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	snap, err := mgr.Create(workDir, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPermissionMode(snap.ID, "yolo"); err != nil {
		t.Fatal(err)
	}
	_, events, cancelSub, err := mgr.Subscribe(snap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelSub()

	if _, err := mgr.Submit(snap.ID, "req-e2e", "execute e2e steps", ""); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(8 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-events:
			if ev.Type == "error" {
				t.Fatalf("unexpected error event: %s", ev.Text)
			}
			if ev.Type == "turn_end" {
				done = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for turn_end")
		}
	}
	return reqs
}

func TestHashlineStaleRecoveryAndUnknownRevisionE2E(t *testing.T) {
	workDir := t.TempDir()
	orig := strings.Join([]string{
		"package main",
		"func a() int { return 1 }",
		"func b() int { return 2 }",
		"func c() int { return 3 }",
		"func d() int { return 4 }",
		"func e() int { return 5 }",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(workDir, "app.go"), []byte(orig), 0600); err != nil {
		t.Fatal(err)
	}

	var rev1, rev3 string
	reqs := runHashlineGeminiE2E(t, workDir, func(step int, body string, w http.ResponseWriter) {
		switch step {
		case 1:
			// 1) Read app.go -> gets rev1.
			fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read","args":{"path":"app.go"}}}]},"finishReason":"STOP"}]}`+"\n\n")
		case 2:
			out := extractHashlineToolResult(body, "[app.go#")
			idx := strings.Index(out, "[app.go#")
			rest := out[idx+len("[app.go#"):]
			rev1 = rest[:strings.IndexByte(rest, ']')]
			// 2) Edit line 2 expanding 1 line into 3 lines (shifting lines 3..6 down by +2).
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"app.go","revision":%q,"edits":[{"start":2,"content":"func a() int {\n\treturn 10\n}"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", rev1)
		case 3:
			out := extractHashlineToolResult(body, "edited (start line 2")
			if !strings.Contains(out, "edited (start line 2") {
				t.Fatalf("step 2 edit failed: %q", out)
			}
			// 3) Stale edit using OLD rev1 + OLD line 5 ("func d()") -> unchanged line shifts to 7, must remap & succeed with warning.
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"app.go","revision":%q,"edits":[{"start":5,"content":"func d() int { return 40 }"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", rev1)
		case 4:
			out := extractHashlineToolResult(body, "remapped")
			if !strings.Contains(out, "edited (start line 7, revision ") || !strings.Contains(out, "[warning:") || !strings.Contains(out, "remapped") {
				t.Fatalf("expected stale remap success with warning at shifted line 7, got: %q", out)
			}
			const marker = ", revision "
			p := strings.Index(out, marker) + len(marker)
			rev3 = out[p : p+strings.IndexByte(out[p:], ')')]
			// 4) Stale edit using OLD rev1 targeting CHANGED line 2 -> must reject with rev3 + current lines.
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"app.go","revision":%q,"edits":[{"start":2,"content":"BAD"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", rev1)
		case 5:
			out := extractHashlineToolResult(body, "stale file revision")
			if !strings.Contains(out, "stale file revision") || !strings.Contains(out, "[app.go#"+rev3+"]") || !strings.Contains(out, "2:func a() int {") {
				t.Fatalf("expected stale rejection with current rev %s and target lines, got: %q", rev3, out)
			}
			// Verify file was NOT touched by rejected edit.
			cur, _ := os.ReadFile(filepath.Join(workDir, "app.go"))
			if strings.Contains(string(cur), "BAD") {
				t.Fatalf("rejected stale edit mutated file:\n%s", string(cur))
			}
			// 5) Retry in one step using rev3 from rejection (no separate read) -> succeeds.
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"app.go","revision":%q,"edits":[{"start":3,"content":"\treturn 100"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", rev3)
		case 6:
			out := extractHashlineToolResult(body, "edited (start line 3")
			if !strings.Contains(out, "edited (start line 3") {
				t.Fatalf("one-step retry after stale rejection failed: %q", out)
			}
			// 6) Unknown revision -> must reject saying unknown + current rev + target lines.
			fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"app.go","revision":"deadbeef00000000","edits":[{"start":8,"content":"NOPE"}]}}}]},"finishReason":"STOP"}]}`+"\n\n")
		case 7:
			out := extractHashlineToolResult(body, "unknown revision")
			if !strings.Contains(out, "unknown revision") || !strings.Contains(out, "[app.go#") || !strings.Contains(out, "8:func e() int { return 5 }") {
				t.Fatalf("expected unknown revision rejection with current lines, got: %q", out)
			}
			fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Verified stale recovery."}]},"finishReason":"STOP"}]}`+"\n\n")
		}
	})

	finalBytes, err := os.ReadFile(filepath.Join(workDir, "app.go"))
	if err != nil {
		t.Fatal(err)
	}
	wantFinal := strings.Join([]string{
		"package main",
		"func a() int {",
		"\treturn 100",
		"}",
		"func b() int { return 2 }",
		"func c() int { return 3 }",
		"func d() int { return 40 }",
		"func e() int { return 5 }",
	}, "\n") + "\n"
	if string(finalBytes) != wantFinal {
		t.Fatalf("final app.go =\n%s\nwant:\n%s", string(finalBytes), wantFinal)
	}

	// Verify system prompt and edit tool description follow re-ground rules with no worked examples.
	if !strings.Contains(reqs[0], "take next line numbers and revision from the edit response, not an earlier read") {
		t.Fatalf("system prompt missing re-ground rule in reqs[0]")
	}
	if !strings.Contains(reqs[0], "block=true") {
		t.Fatalf("edit tool schema missing block option in reqs[0]")
	}
}

func TestHashlineBlockOpAndSearchTagE2E(t *testing.T) {
	workDir := t.TempDir()
	goSrc := strings.Join([]string{
		`package svc`,
		``,
		`func keepBefore() int { return 1 }`,
		``,
		`func targetGo(s string) string {`,
		`	// comment with } brace`,
		`	if s == "{" {`,
		`		return "}"`,
		`	}`,
		`	return s`,
		`}`,
		``,
		`func keepAfter() int { return 2 }`,
	}, "\n") + "\n"
	pySrc := strings.Join([]string{
		`def py_before():`,
		`    return 1`,
		``,
		`def target_py(x):`,
		`    """multi-line`,
		`doc at col 0`,
		`"""`,
		`    if x > 0:`,
		`        return x`,
		`    return 0`,
		``,
		`def py_after():`,
		`    return 2`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(workDir, "svc.go"), []byte(goSrc), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "calc.py"), []byte(pySrc), 0600); err != nil {
		t.Fatal(err)
	}

	var goRev, pyRev string
	extractRev := func(out, file string) string {
		prefix := "[" + file + "#"
		idx := strings.Index(out, prefix)
		if idx < 0 {
			t.Fatalf("missing tag %q in:\n%s", prefix, out)
		}
		rest := out[idx+len(prefix):]
		return rest[:strings.IndexByte(rest, ']')]
	}

	runHashlineGeminiE2E(t, workDir, func(step int, body string, w http.ResponseWriter) {
		switch step {
		case 1:
			// 1) Search via command (grep -RIn) -> returns path:line:content + [revisions].
			fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"command","args":{"command":"grep -RIn target ."}}}]},"finishReason":"STOP"}]}`+"\n\n")
		case 2:
			out := extractHashlineToolResult(body, "[revisions]")
			if !strings.Contains(out, "svc.go:5:func targetGo") || !strings.Contains(out, "calc.py:4:def target_py") {
				t.Fatalf("search output missing expected matches:\n%s", out)
			}
			goRev = extractRev(out, "svc.go")
			pyRev = extractRev(out, "calc.py")
			// 2) Edit BOTH files directly using revisions from search (no read!) and block=true.
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"svc.go","revision":%q,"edits":[{"start":5,"block":true,"content":"func targetGo(s string) string {\n\treturn \"replaced:\" + s\n}"}]}}},{"functionCall":{"name":"edit","args":{"path":"calc.py","revision":%q,"edits":[{"start":4,"block":true,"content":"def target_py(x):\n    return x * 2"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", goRev, pyRev)
		case 3:
			// 3) Ambiguous block start (comment line in svc.go) -> safely rejected.
			curGo, _ := os.ReadFile(filepath.Join(workDir, "svc.go"))
			if !strings.Contains(string(curGo), `"replaced:" + s`) {
				t.Fatalf("svc.go block edit not applied:\n%s", string(curGo))
			}
			// Re-fetch current goRev from tool result:
			out := extractHashlineToolResult(body, "svc.go")
			// Actually test ambiguous block op on comment line 1 with current revision from file? Get rev via read or fail safely:
			_ = out
			fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read","args":{"path":"svc.go"}}}]},"finishReason":"STOP"}]}`+"\n\n")
		case 4:
			out := extractHashlineToolResult(body, "[svc.go#")
			curGoRev := extractRev(out, "svc.go")
			// Line 1 is "package svc" (no '{' before blank line 2) -> block=true must safely reject.
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"svc.go","revision":%q,"edits":[{"start":1,"block":true,"content":"bad"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", curGoRev)
		case 5:
			out := extractHashlineToolResult(body, "no opening '{'")
			if !strings.Contains(out, "no opening '{'") {
				t.Fatalf("expected safe block rejection, got: %q", out)
			}
			// 4) Test block=true with stale remapping: read current svc.go, expand keepBefore() above targetGo,
			//    then edit targetGo using OLD rev + OLD start=5, block=true.
			fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read","args":{"path":"svc.go"}}}]},"finishReason":"STOP"}]}`+"\n\n")
		case 6:
			out := extractHashlineToolResult(body, "[svc.go#")
			oldGoRev := extractRev(out, "svc.go")
			// Expand keepBefore() (line 3) from 1 line to 3 lines, shifting targetGo from line 5 -> line 7.
			goRev = oldGoRev
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"svc.go","revision":%q,"edits":[{"start":3,"content":"func keepBefore() int {\n\treturn 1\n}"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", oldGoRev)
		case 7:
			// Now call block=true using OLD rev (goRev) and OLD start=5 -> must remap to line 7 and succeed with warning.
			fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"edit","args":{"path":"svc.go","revision":%q,"edits":[{"start":5,"block":true,"content":"func targetGo(s string) string {\n\treturn \"remapped:\" + s\n}"}]}}}]},"finishReason":"STOP"}]}`+"\n\n", goRev)
		case 8:
			out := extractHashlineToolResult(body, "remapped")
			if !strings.Contains(out, "edited (start line 7, revision ") || !strings.Contains(out, "remapped") {
				t.Fatalf("expected stale block remap at line 7 with warning, got: %q", out)
			}
			fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Verified block op and search revisions."}]},"finishReason":"STOP"}]}`+"\n\n")
		}
	})

	gotGo, _ := os.ReadFile(filepath.Join(workDir, "svc.go"))
	wantGo := strings.Join([]string{
		`package svc`,
		``,
		`func keepBefore() int {`,
		`	return 1`,
		`}`,
		``,
		`func targetGo(s string) string {`,
		`	return "remapped:" + s`,
		`}`,
		``,
		`func keepAfter() int { return 2 }`,
	}, "\n") + "\n"
	if string(gotGo) != wantGo {
		t.Fatalf("svc.go =\n%s\nwant:\n%s", string(gotGo), wantGo)
	}

	gotPy, _ := os.ReadFile(filepath.Join(workDir, "calc.py"))
	wantPy := strings.Join([]string{
		`def py_before():`,
		`    return 1`,
		``,
		`def target_py(x):`,
		`    return x * 2`,
		``,
		`def py_after():`,
		`    return 2`,
	}, "\n") + "\n"
	if string(gotPy) != wantPy {
		t.Fatalf("calc.py =\n%s\nwant:\n%s", string(gotPy), wantPy)
	}
}
