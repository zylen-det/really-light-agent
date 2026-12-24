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
	"sync"
	"testing"
	"time"

	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
)

type geminiPayload struct {
	SystemInstruction *struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"systemInstruction"`
	Contents []struct {
		Role  string `json:"role"`
		Parts []struct {
			Text             string         `json:"text"`
			FunctionCall     map[string]any `json:"functionCall"`
			FunctionResponse map[string]any `json:"functionResponse"`
		} `json:"parts"`
	} `json:"contents"`
}

func assertValidGeminiAdjacency(t *testing.T, p geminiPayload) {
	t.Helper()
	if len(p.Contents) == 0 {
		t.Fatal("empty Gemini contents")
	}
	for i, c := range p.Contents {
		for _, part := range c.Parts {
			if part.FunctionCall != nil {
				if c.Role != "model" {
					t.Fatalf("contents[%d] has functionCall with role=%q", i, c.Role)
				}
				if i == 0 {
					t.Fatalf("contents[0] is model functionCall (violates Gemini adjacency rule)")
				}
				prev := p.Contents[i-1]
				hasFuncResp := false
				for _, pp := range prev.Parts {
					if pp.FunctionResponse != nil {
						hasFuncResp = true
					}
				}
				if prev.Role != "user" && !hasFuncResp {
					t.Fatalf("contents[%d] functionCall preceded by role=%q without functionResponse", i, prev.Role)
				}
			}
			if part.FunctionResponse != nil {
				if i == 0 || p.Contents[i-1].Role != "model" {
					t.Fatalf("contents[%d] functionResponse not preceded by model turn", i)
				}
			}
		}
	}
}

func newCompactTestEnv(t *testing.T, baseURL string, ctxWindow int64) (*session.Manager, string, string) {
	t.Helper()
	root := t.TempDir()
	workDir := t.TempDir()
	blob, err := json.Marshal(map[string]engine.ProviderConfig{
		"gemini": {
			ID:        "gemini",
			Name:      "gemini",
			Protocol:  "completions",
			BaseURL:   baseURL + "/v1beta",
			Connected: true,
			Models:    []engine.ModelInfo{{ID: "gemini-2.5-flash", ContextWindow: ctxWindow}},
		},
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
	t.Cleanup(func() { ts.Close() })
	r := engine.New(root, engine.Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     engine.DefaultFactory(creds, cat),
		Tools:       ts.Tools,
		SkillLookup: ts.SkillContent,
	})
	mgr, err := session.New(filepath.Join(root, "sessions"), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mgr.Close() })
	return mgr, root, workDir
}

func waitTurnDone(t *testing.T, mgr *session.Manager, id string) session.Snapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := mgr.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if !snap.Active {
			return snap
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for session %s turn to finish", id)
	return session.Snapshot{}
}

func TestGeminiManualCompactPayloadAndRecallEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var payloads []geminiPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p geminiPayload
		if err := json.Unmarshal(body, &p); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		mu.Lock()
		payloads = append(payloads, p)
		callNum := len(payloads)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch callNum {
		case 1:
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Noted codename COBALT-FALCON-99.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":8,\"totalTokenCount\":28}}\n\n")
		case 2:
			// Summarization call (Generate, not Stream, or Stream depending on provider; check payload).
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, "{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"## Current State\\nCodename is COBALT-FALCON-99.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":50,\"candidatesTokenCount\":12,\"totalTokenCount\":62}}")
		default:
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"The codename is COBALT-FALCON-99.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":30,\"candidatesTokenCount\":9,\"totalTokenCount\":39}}\n\n")
		}
	}))
	defer srv.Close()

	mgr, _, workDir := newCompactTestEnv(t, srv.URL, 128000)
	// Add AGENTS.md so systemInstruction is populated (proving summary is not dropped as a 2nd system message).
	if err := os.WriteFile(filepath.Join(workDir, "AGENTS.md"), []byte("Project instructions."), 0600); err != nil {
		t.Fatal(err)
	}
	snap, err := mgr.Create(workDir, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(snap.ID, "r1", "Remember codename COBALT-FALCON-99.", ""); err != nil {
		t.Fatal(err)
	}
	waitTurnDone(t, mgr, snap.ID)

	on, err := mgr.Compact(snap.ID)
	if err != nil || !on {
		t.Fatalf("Compact()=%v err=%v", on, err)
	}
	if _, err := mgr.Submit(snap.ID, "r2", "What is the codename?", ""); err != nil {
		t.Fatal(err)
	}
	snap = waitTurnDone(t, mgr, snap.ID)
	if snap.CompactCount != 1 {
		t.Fatalf("CompactCount=%d, want 1", snap.CompactCount)
	}
	if !strings.Contains(snap.Text, "COBALT-FALCON-99") {
		t.Fatalf("expected recalled codename in reply, got %q", snap.Text)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(payloads) != 3 {
		t.Fatalf("expected 3 Gemini calls, got %d", len(payloads))
	}
	turn2 := payloads[2]
	assertValidGeminiAdjacency(t, turn2)
	if turn2.SystemInstruction == nil || len(turn2.SystemInstruction.Parts) == 0 || !strings.Contains(turn2.SystemInstruction.Parts[0].Text, "Project instructions.") {
		t.Fatalf("missing systemInstruction in turn 2: %+v", turn2.SystemInstruction)
	}
	if turn2.Contents[0].Role != "user" || !strings.Contains(turn2.Contents[0].Parts[0].Text, "<summary>") || !strings.Contains(turn2.Contents[0].Parts[0].Text, "COBALT-FALCON-99") {
		t.Fatalf("summary missing from contents[0] user message: %+v", turn2.Contents[0])
	}
}

func TestGeminiAutoCompactionMidToolTurnAdjacencyEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var payloads []geminiPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p geminiPayload
		if err := json.Unmarshal(body, &p); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		mu.Lock()
		payloads = append(payloads, p)
		callNum := len(payloads)
		mu.Unlock()

		switch callNum {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			// Return a tool call with high promptTokenCount to trigger auto-compaction before step 2.
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"path\":\"note.txt\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":29000,\"candidatesTokenCount\":10,\"totalTokenCount\":29010}}\n\n")
		case 2:
			// Summarizer call.
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, "{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"## Current State\\nReading note.txt.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":40,\"candidatesTokenCount\":10,\"totalTokenCount\":50}}")
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Done reading note.txt.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":100,\"candidatesTokenCount\":8,\"totalTokenCount\":108}}\n\n")
		}
	}))
	defer srv.Close()

	mgr, _, workDir := newCompactTestEnv(t, srv.URL, 32768)
	if err := os.WriteFile(filepath.Join(workDir, "note.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	snap, err := mgr.Create(workDir, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(snap.ID, "r1", "Read note.txt and finish.", ""); err != nil {
		t.Fatal(err)
	}
	snap = waitTurnDone(t, mgr, snap.ID)
	if !strings.Contains(snap.Text, "Done reading note.txt.") {
		t.Fatalf("unexpected reply: %q", snap.Text)
	}
	if snap.CompactCount != 1 {
		t.Fatalf("CompactCount=%d, want 1", snap.CompactCount)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(payloads) != 3 {
		t.Fatalf("expected 3 calls, got %d", len(payloads))
	}
	step2 := payloads[2]
	assertValidGeminiAdjacency(t, step2)
	if step2.Contents[0].Role != "user" || !strings.Contains(step2.Contents[0].Parts[0].Text, "<summary>") {
		t.Fatalf("step 2 contents[0] should be user summary, got %+v", step2.Contents[0])
	}
}

func TestCompactionFailureDoesNotBrickSessionEndToEnd(t *testing.T) {
	var mu sync.Mutex
	callNum := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callNum++
		n := callNum
		mu.Unlock()
		if n == 2 {
			// Summarizer fails with 500.
			http.Error(w, "summarizer unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"reply-%d\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5,\"totalTokenCount\":15}}\n\n", n)
	}))
	defer srv.Close()

	mgr, _, workDir := newCompactTestEnv(t, srv.URL, 128000)
	snap, err := mgr.Create(workDir, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(snap.ID, "r1", "first message", ""); err != nil {
		t.Fatal(err)
	}
	waitTurnDone(t, mgr, snap.ID)

	if _, err := mgr.Compact(snap.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(snap.ID, "r2", "second message", ""); err != nil {
		t.Fatal(err)
	}
	snap = waitTurnDone(t, mgr, snap.ID)
	if snap.CompactCount != 0 {
		t.Fatalf("failed compaction must not persist summary, got CompactCount=%d", snap.CompactCount)
	}

	// Next turn must still succeed normally.
	if _, err := mgr.Submit(snap.ID, "r3", "third message", ""); err != nil {
		t.Fatal(err)
	}
	snap = waitTurnDone(t, mgr, snap.ID)
	if !strings.Contains(snap.Text, "reply-3") {
		t.Fatalf("expected normal recovery on next turn, got %q", snap.Text)
	}
}

func TestBrickedLegacySessionRepairedOnLoadEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var payloads []geminiPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p geminiPayload
		if err := json.Unmarshal(body, &p); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		mu.Lock()
		payloads = append(payloads, p)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"recovered\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":15,\"candidatesTokenCount\":3,\"totalTokenCount\":18}}\n\n")
	}))
	defer srv.Close()

	mgr, root, workDir := newCompactTestEnv(t, srv.URL, 128000)
	snap, err := mgr.Create(workDir, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a bricked legacy history.jsonl where a bad summary checkpoint
	// (role=assistant, covered_seq=1) left an assistant tool_input + tool_end
	// without a preceding user turn.
	histPath := filepath.Join(root, "sessions", snap.ID, "history.jsonl")
	if err := os.MkdirAll(filepath.Dir(histPath), 0700); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"seq":1,"id":"e1","type":"message","role":"user","text":"old"}`,
		`{"seq":2,"id":"e2","parentId":"e1","type":"summary","role":"assistant","text":"[context-summary digest=legacy] Prior summary.","data":{"covered_seq":1}}`,
		`{"seq":3,"id":"e3","parentId":"e2","type":"tool_input","data":{"id":"c1","name":"read","input":"{\"path\":\"a\"}"}}`,
		`{"seq":4,"id":"e4","parentId":"e3","type":"tool_end","data":{"data":{"tool_call_id":"c1","result":{"type":"text","data":{"text":"ok"}}}}}`,
	}
	if err := os.WriteFile(histPath, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(root, "sessions", snap.ID, "session.json")
	metaJSON := fmt.Sprintf(`{"id":%q,"cwd":%q,"model":"gemini/gemini-2.5-flash","leaf":"e4","seq":4}`, snap.ID, workDir)
	if err := os.WriteFile(metaPath, []byte(metaJSON), 0600); err != nil {
		t.Fatal(err)
	}
	// Reopen manager to reload the bricked session from disk.
	mgr.Close()
	ts := tools.New(root)
	defer ts.Close()
	cat, _ := engine.OpenCatalog(root)
	creds, _ := engine.OpenCredentials(root)
	r := engine.New(root, engine.Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     engine.DefaultFactory(creds, cat),
		Tools:       ts.Tools,
		SkillLookup: ts.SkillContent,
	})
	mgr2, err := session.New(filepath.Join(root, "sessions"), r)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()

	if _, err := mgr2.Submit(snap.ID, "r1", "continue", ""); err != nil {
		t.Fatal(err)
	}
	snap = waitTurnDone(t, mgr2, snap.ID)
	if !strings.Contains(snap.Text, "recovered") {
		t.Fatalf("unexpected reply: %q", snap.Text)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(payloads) != 1 {
		t.Fatalf("expected 1 call, got %d", len(payloads))
	}
	assertValidGeminiAdjacency(t, payloads[0])
	if payloads[0].Contents[0].Role != "user" || !strings.Contains(payloads[0].Contents[0].Parts[0].Text, "Prior summary.") {
		t.Fatalf("expected repaired summary user message at contents[0], got %+v", payloads[0].Contents[0])
	}
}
