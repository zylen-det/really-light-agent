package main

import (
	"context"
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

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
	"really-light-agent/internal/tui"
)

type sessionTUIClient struct {
	mgr *session.Manager
}

func (c sessionTUIClient) Subscribe(_ context.Context, id string, after uint64) (<-chan session.Event, error) {
	_, ch, _, err := c.mgr.Subscribe(id, after)
	return ch, err
}

func (c sessionTUIClient) Prompt(_ context.Context, id, text string) error {
	_, err := c.mgr.Submit(id, "", text, "")
	return err
}

func (c sessionTUIClient) PromptWithMode(_ context.Context, id, text, mode string) error {
	_, err := c.mgr.Submit(id, "", text, mode)
	return err
}

func (c sessionTUIClient) Session(_ context.Context, id, method, arg string) (session.Snapshot, error) {
	switch method {
	case "fork":
		return c.mgr.Fork(id, arg)
	case "delete":
		return session.Snapshot{}, c.mgr.Delete(id)
	}
	return session.Snapshot{}, fmt.Errorf("unsupported method %q", method)
}

func (c sessionTUIClient) Cancel(_ context.Context, id string) error {
	return c.mgr.Cancel(id)
}

func (c sessionTUIClient) Permission(_ context.Context, id, permID string, allow bool) error {
	return c.mgr.ResolvePermission(id, permID, allow)
}

func TestGeminiWriteToolEndToEndWithSessionAndTUI(t *testing.T) {
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step++
		w.Header().Set("Content-Type", "text/event-stream")
		if step == 1 {
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"write\",\"args\":{\"path\":\"hello.txt\",\"content\":\"hi\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5,\"totalTokenCount\":15}}\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Created hello.txt.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":4,\"totalTokenCount\":24}}\n\n")
	}))
	defer srv.Close()

	root := t.TempDir()
	workDir := t.TempDir()
	blob, err := json.Marshal(map[string]engine.ProviderConfig{
		"gemini": {
			ID:        "gemini",
			Name:      "gemini",
			Protocol:  "completions",
			BaseURL:   srv.URL + "/v1beta",
			Connected: true,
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
	defer ts.Close()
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
	defer mgr.Close()

	snap, err := mgr.Create(workDir, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPermissionMode(snap.ID, "yolo"); err != nil {
		t.Fatal(err)
	}

	model := tui.New(tui.Options{SessionID: snap.ID, Client: sessionTUIClient{mgr: mgr}})
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	msgCh := make(chan tea.Msg, 32)
	var dispatch func(tea.Cmd)
	dispatch = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if msg == nil {
				return
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					dispatch(sub)
				}
				return
			}
			msgCh <- msg
		}()
	}
	dispatch(model.Init())

	if _, err := mgr.Submit(snap.ID, "req-1", "create hello.txt", ""); err != nil {
		t.Fatal(err)
	}

	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	done := false
	for !done {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
			view := model.View().Content
			if strings.Contains(view, "Created hello.txt.") && strings.Contains(view, "done") {
				done = true
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for TUI completion; view:\n%s", model.View().Content)
		}
	}

	got, err := os.ReadFile(filepath.Join(workDir, "hello.txt"))
	if err != nil {
		t.Fatalf("hello.txt not written: %v", err)
	}
	if string(got) != "hi" {
		t.Fatalf("hello.txt = %q, want %q", string(got), "hi")
	}
	view := model.View().Content
	if !strings.Contains(view, "write") || !strings.Contains(view, "done") || !strings.Contains(view, "Created hello.txt.") {
		t.Fatalf("unexpected TUI view:\n%s", view)
	}
}

func TestGeminiWriteToolDenyEndToEndWithSessionAndTUI(t *testing.T) {
	step := 0
	var secondReqBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step++
		if step == 2 {
			b, _ := io.ReadAll(r.Body)
			secondReqBody = string(b)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if step == 1 {
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"write\",\"args\":{\"path\":\"hello.txt\",\"content\":\"hi\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5,\"totalTokenCount\":15}}\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Skipped hello.txt.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":4,\"totalTokenCount\":24}}\n\n")
	}))
	defer srv.Close()

	root := t.TempDir()
	workDir := t.TempDir()
	blob, err := json.Marshal(map[string]engine.ProviderConfig{
		"gemini": {
			ID:        "gemini",
			Name:      "gemini",
			Protocol:  "completions",
			BaseURL:   srv.URL + "/v1beta",
			Connected: true,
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
	defer ts.Close()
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
	defer mgr.Close()

	snap, err := mgr.Create(workDir, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPermissionMode(snap.ID, "ask"); err != nil {
		t.Fatal(err)
	}

	model := tui.New(tui.Options{SessionID: snap.ID, Client: sessionTUIClient{mgr: mgr}})
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	msgCh := make(chan tea.Msg, 32)
	var dispatch func(tea.Cmd)
	dispatch = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if msg == nil {
				return
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					dispatch(sub)
				}
				return
			}
			msgCh <- msg
		}()
	}
	dispatch(model.Init())

	if _, err := mgr.Submit(snap.ID, "req-1", "create hello.txt", ""); err != nil {
		t.Fatal(err)
	}

	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	denied := false
	done := false
	for !done {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
			view := model.View().Content
			if !denied && strings.Contains(view, "ctrl+n deny") {
				denied = true
				_, denyCmd := model.Update(tea.KeyPressMsg(tea.Key{Code: 'n', Mod: tea.ModCtrl}))
				dispatch(denyCmd)
			}
			if denied && strings.Contains(view, "Skipped hello.txt.") && (strings.Contains(view, "denied") || strings.Contains(view, "error")) && !strings.Contains(view, "done") {
				done = true
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for TUI deny completion (denied=%v); view:\n%s", denied, model.View().Content)
		}
	}

	if _, err := os.Stat(filepath.Join(workDir, "hello.txt")); !os.IsNotExist(err) {
		t.Fatalf("hello.txt should not exist after ctrl+n deny, stat err=%v", err)
	}
	if !strings.Contains(secondReqBody, session.ErrPermissionDenied.Error()) {
		t.Fatalf("expected deny wording in provider payload, got: %s", secondReqBody)
	}
}

func TestGeminiReasoningAndCancelEndToEnd(t *testing.T) {
	reqBodyCh := make(chan []byte, 1)
	streamStarted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case reqBodyCh <- body:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Thinking...\",\"thought\":true}]}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		close(streamStarted)
		<-r.Context().Done()
	}))
	defer srv.Close()

	root := t.TempDir()
	workDir := t.TempDir()
	blob, err := json.Marshal(map[string]engine.ProviderConfig{
		"gemini": {
			ID:        "gemini",
			Name:      "gemini",
			Protocol:  "google",
			BaseURL:   srv.URL + "/v1beta",
			Connected: true,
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

	r := engine.New(root, engine.Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     engine.DefaultFactory(creds, cat),
	})
	mgr, err := session.New(filepath.Join(root, "sessions"), r)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	snap, err := mgr.Create(workDir, "gemini/gemini-3.8-flash", "medium")
	if err != nil {
		t.Fatal(err)
	}

	model := tui.New(tui.Options{SessionID: snap.ID, Client: sessionTUIClient{mgr: mgr}})
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	msgCh := make(chan tea.Msg, 32)
	var dispatch func(tea.Cmd)
	dispatch = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if msg == nil {
				return
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					dispatch(sub)
				}
				return
			}
			msgCh <- msg
		}()
	}
	dispatch(model.Init())

	if _, err := mgr.Submit(snap.ID, "req-cancel", "think about something", ""); err != nil {
		t.Fatal(err)
	}

	select {
	case <-streamStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Gemini stream to start")
	}

	// Verify Gemini 3 thinkingConfig was sent on the wire.
	rawReq := <-reqBodyCh
	var parsed map[string]any
	if err := json.Unmarshal(rawReq, &parsed); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	genCfg, _ := parsed["generationConfig"].(map[string]any)
	thinkCfg, _ := genCfg["thinkingConfig"].(map[string]any)
	if thinkCfg["thinkingLevel"] != "MEDIUM" || thinkCfg["includeThoughts"] != true {
		t.Fatalf("unexpected thinkingConfig: %#v", thinkCfg)
	}

	if err := mgr.Cancel(snap.ID); err != nil {
		t.Fatal(err)
	}

	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
			view := model.View().Content
			if strings.Contains(view, "Interrupted") {
				if strings.Contains(view, "context canceled") || strings.Contains(view, "streamGenerateContent") {
					t.Fatalf("cancelled view leaked raw provider error:\n%s", view)
				}
				goto checkHistory
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for Interrupted in TUI; view:\n%s", model.View().Content)
		}
	}

checkHistory:
	hist, err := mgr.History(snap.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sawCancelled bool
	for _, ev := range hist {
		if ev.Type == "error" {
			t.Fatalf("cancelled turn persisted error event: %q", ev.Text)
		}
		if ev.Type == "turn_end" && ev.Text == "cancelled" {
			sawCancelled = true
		}
	}
	if !sawCancelled {
		t.Fatal("cancelled turn did not persist turn_end=cancelled")
	}
}

type btwQueueRunner struct {
	gate    chan struct{}
	entered chan struct{}
	steers  chan []string
}

func (r *btwQueueRunner) Run(ctx context.Context, req session.Request, emit func(session.Event)) error {
	if strings.Contains(req.Prompt, "side question") {
		emit(session.Event{Type: "delta", Text: "side answer"})
		return nil
	}
	if req.Prompt == "first" {
		close(r.entered)
		select {
		case <-r.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
		r.steers <- req.DrainSteer()
		emit(session.Event{Type: "delta", Text: "first done"})
		return nil
	}
	emit(session.Event{Type: "delta", Text: "queued done:" + req.Prompt})
	return nil
}

func TestBTWAndSteerQueueEndToEndWithSessionAndTUI(t *testing.T) {
	r := &btwQueueRunner{gate: make(chan struct{}), entered: make(chan struct{}), steers: make(chan []string, 1)}
	mgr, err := session.New(t.TempDir(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	snap, err := mgr.Create(t.TempDir(), "m", "")
	if err != nil {
		t.Fatal(err)
	}
	model := tui.New(tui.Options{SessionID: snap.ID, Client: sessionTUIClient{mgr: mgr}})
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	msgCh := make(chan tea.Msg, 64)
	var dispatch func(tea.Cmd)
	dispatch = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if msg == nil {
				return
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					dispatch(sub)
				}
				return
			}
			msgCh <- msg
		}()
	}
	dispatch(model.Init())

	if _, err := mgr.Submit(snap.ID, "r1", "first", ""); err != nil {
		t.Fatal(err)
	}
	<-r.entered
	var gateOnce sync.Once
	closeGate := func() { gateOnce.Do(func() { close(r.gate) }) }
	defer closeGate()

	// Wait until the initial turn event is visible in the TUI before queueing.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(model.View().Content, "first") {
			break
		}
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Queue a follow-up and send a steer while first turn is running.
	model.Update(tea.PasteMsg{Content: "/queue follow up"})
	_, cmd := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("queue command returned nil cmd")
	}
	dispatch(cmd)

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
		case <-time.After(10 * time.Millisecond):
		}
		if strings.Contains(model.View().Content, "Queued (1):") && strings.Contains(model.View().Content, "1. follow up") {
			break
		}
	}
	if !strings.Contains(model.View().Content, "Queued (1):") {
		cur, _ := mgr.Get(snap.ID)
		t.Fatalf("queued message not shown in view (mgr.Queued=%d msgs=%v):\n%s", cur.Queued, cur.QueuedMessages, model.View().Content)
	}

	model.Update(tea.PasteMsg{Content: "/steer redirect"})
	_, cmd = model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	dispatch(cmd)

	// Also run /btw while main session is active; verify it answers in overlay and keeps main session.
	model.Update(tea.PasteMsg{Content: "/btw side question"})
	_, cmd = model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	dispatch(cmd)

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
		case <-time.After(10 * time.Millisecond):
		}
		if strings.Contains(model.View().Content, "side answer") {
			break
		}
	}
	if !strings.Contains(model.View().Content, "side answer") {
		t.Fatalf("btw answer not shown:\n%s", model.View().Content)
	}

	// Dismiss /btw, release first turn, verify steer arrived and queued turn ran.
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	closeGate()

	if steers := <-r.steers; len(steers) != 1 || steers[0] != "redirect" {
		t.Fatalf("steers=%v, want [redirect]", steers)
	}

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
		case <-time.After(10 * time.Millisecond):
		}
		view := model.View().Content
		if strings.Contains(view, "first done") && strings.Contains(view, "queued done:follow up") && !strings.Contains(view, "Queued (1)") {
			// Verify /btw did not leave fork-noise sessions behind.
			deadlineList := time.Now().Add(time.Second)
			for time.Now().Before(deadlineList) {
				if list, err := mgr.List(0, 50); err == nil && len(list) == 1 {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			list, _ := mgr.List(0, 50)
			t.Fatalf("expected 1 session after /btw cleanup, got %d (%+v)", len(list), list)
		}
	}
	t.Fatalf("queued follow-up or main reply missing; view:\n%s", model.View().Content)
}

func TestGeminiTurnQueueBTWSteerNoPrematureCompactionE2E(t *testing.T) {
	var stepMu sync.Mutex
	step := 0
	gate := make(chan struct{})
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		textBody := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(textBody, "side question") {
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"btw answer\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":100,\"candidatesTokenCount\":5,\"totalTokenCount\":105}}\n\n")
			return
		}
		stepMu.Lock()
		step++
		cur := step
		stepMu.Unlock()
		if cur == 1 {
			close(entered)
			<-gate
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"main final reply\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":8600,\"candidatesTokenCount\":20,\"totalTokenCount\":8620}}\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"queued reply\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":8700,\"candidatesTokenCount\":10,\"totalTokenCount\":8710}}\n\n")
	}))
	defer srv.Close()

	root := t.TempDir()
	cat, err := engine.OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	// ContextWindow: 0 simulates a catalog entry without explicit window metadata;
	// engine must fall back to embedded Gemini metadata and not compact at 8.6k.
	if err := cat.Add(engine.ProviderConfig{
		ID:       "gemini",
		Name:     "gemini",
		Protocol: "google",
		BaseURL:  srv.URL,
		Models:   []engine.ModelInfo{{ID: "gemini-2.5-flash", ContextWindow: 0}},
	}); err != nil {
		t.Fatal(err)
	}
	creds, err := engine.OpenCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	_ = creds.Set("gemini", "test-key")
	ts := tools.New(root)
	defer ts.Close()
	r := engine.New(root, engine.Config{Catalog: cat, Credentials: creds, Tools: ts.Tools})
	mgr, err := session.New(root, r)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	snap, err := mgr.Create(t.TempDir(), "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	model := tui.New(tui.Options{SessionID: snap.ID, Client: sessionTUIClient{mgr: mgr}})
	model.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	msgCh := make(chan tea.Msg, 64)
	var dispatch func(tea.Cmd)
	dispatch = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if msg == nil {
				return
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					dispatch(sub)
				}
				return
			}
			msgCh <- msg
		}()
	}
	dispatch(model.Init())

	// Submit ~8.6k-equivalent prompt.
	longContext := strings.Repeat("context ", 1000)
	if _, err := mgr.Submit(snap.ID, "r1", longContext+"main question", ""); err != nil {
		t.Fatal(err)
	}
	<-entered
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(model.View().Content, "main question") {
			break
		}
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
		case <-time.After(10 * time.Millisecond):
		}
	}

	model.Update(tea.PasteMsg{Content: "/queue follow up"})
	_, cmd := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	dispatch(cmd)
	model.Update(tea.PasteMsg{Content: "/steer redirect"})
	_, cmd = model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	dispatch(cmd)
	model.Update(tea.PasteMsg{Content: "/btw side question"})
	_, cmd = model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	dispatch(cmd)

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
		case <-time.After(10 * time.Millisecond):
		}
		if strings.Contains(model.View().Content, "btw answer") {
			break
		}
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	close(gate)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg := <-msgCh:
			_, next := model.Update(msg)
			dispatch(next)
		case <-time.After(10 * time.Millisecond):
		}
		view := model.View().Content
		if strings.Contains(view, "main final reply") && strings.Contains(view, "queued reply") {
			cur, _ := mgr.Get(snap.ID)
			if cur.CompactCount != 0 {
				t.Fatalf("premature compaction at ~8.6k: CompactCount=%d", cur.CompactCount)
			}
			return
		}
	}
	t.Fatalf("expected main final reply and queued reply in view:\n%s", model.View().Content)
}

func TestGeminiBatchEditToolEndToEnd(t *testing.T) {
	step := 0
	var editRespBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		step++
		w.Header().Set("Content-Type", "text/event-stream")
		switch step {
		case 1:
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"path\":\"notes.txt\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5,\"totalTokenCount\":15}}\n\n")
		case 2:
			s := string(body)
			if !strings.Contains(s, "[notes.txt: lines 1-8 of 8]") {
				t.Fatalf("step 2 request missing read header in %q", s)
			}
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"edit\",\"args\":{\"path\":\"notes.txt\",\"edits\":[{\"oldText\":\"seven\\n\",\"newText\":\"\"},{\"oldText\":\"one\",\"newText\":\"ONE\\nONE_B\"}]}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":10,\"totalTokenCount\":30}}\n\n")
		default:
			editRespBody = string(body)
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Edited notes.txt.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":30,\"candidatesTokenCount\":5,\"totalTokenCount\":35}}\n\n")
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	workDir := t.TempDir()
	notesPath := filepath.Join(workDir, "notes.txt")
	if err := os.WriteFile(notesPath, []byte("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"), 0600); err != nil {
		t.Fatal(err)
	}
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

	if _, err := mgr.Submit(snap.ID, "req-1", "read and batch edit notes.txt", ""); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(5 * time.Second)
	for turnDone := false; !turnDone; {
		select {
		case ev := <-events:
			if ev.Type == "error" {
				t.Fatalf("unexpected error event: %s", ev.Text)
			}
			if ev.Type == "turn_end" {
				turnDone = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for turn_end")
		}
	}

	got, err := os.ReadFile(notesPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "ONE\nONE_B\ntwo\nthree\nfour\nfive\nsix\neight\n"
	if string(got) != want {
		t.Fatalf("notes.txt = %q, want %q", string(got), want)
	}
	// Verify the model received the short edit confirmation without diff/revision.
	if !strings.Contains(editRespBody, "Edited notes.txt (2 replacements)") {
		t.Fatalf("step 3 request missing short edit confirmation in:\n%s", editRespBody)
	}
}

func TestReadLargeChunkTruncationAndContinuationE2E(t *testing.T) {
	var reqs []string
	var step int
	var nextWideStart int
	extractToolResult := func(body string, marker string) string {
		var payload map[string]any
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("unmarshal request: %v", err)
		}
		contents, _ := payload["contents"].([]any)
		for i := len(contents) - 1; i >= 0; i-- {
			c, _ := contents[i].(map[string]any)
			parts, _ := c["parts"].([]any)
			for _, p := range parts {
				pm, _ := p.(map[string]any)
				if fr, ok := pm["functionResponse"].(map[string]any); ok {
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
		return body
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reqs = append(reqs, string(body))
		step++
		w.Header().Set("Content-Type", "text/event-stream")
		switch step {
		case 1:
			// 1) Read small file in full.
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"path\":\"small.txt\"}}}]},\"finishReason\":\"STOP\"}]}\n\n")
		case 2:
			smallOut := extractToolResult(string(body), "[small.txt: lines 1-2 of 2]")
			if !strings.Contains(smallOut, "alpha\nbeta\n") || strings.Contains(smallOut, "[output truncated;") {
				t.Fatalf("small file unexpected output: %q", smallOut)
			}
			// 2) Default read of 2500-line file (2000-line cap).
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"path\":\"big.txt\"}}}]},\"finishReason\":\"STOP\"}]}\n\n")
		case 3:
			big1 := extractToolResult(string(body), "[big.txt: lines 1-2000 of 2500]")
			if !strings.Contains(big1, "line-2000\n[output truncated; showing lines 1-2000 of 2500 (2000-line limit); continue with offset=2001]") || strings.Contains(big1, "line-2001") {
				t.Fatalf("big.txt first chunk unexpected: tail=%q", big1[max(0, len(big1)-200):])
			}
			// 3) Follow continuation offset=2001.
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"path\":\"big.txt\",\"offset\":2001}}}]},\"finishReason\":\"STOP\"}]}\n\n")
		case 4:
			big2 := extractToolResult(string(body), "line-2001")
			if !strings.Contains(big2, "line-2500\n") || strings.Contains(big2, "[output truncated;") {
				t.Fatalf("big.txt second chunk unexpected: tail=%q", big2[max(0, len(big2)-200):])
			}
			// 4) Edit line 2499 using oldText/newText.
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"edit\",\"args\":{\"path\":\"big.txt\",\"edits\":[{\"oldText\":\"line-2499\",\"newText\":\"edited-2499\"}]}}}]},\"finishReason\":\"STOP\"}]}\n\n")
		case 5:
			editOut := extractToolResult(string(body), "Edited big.txt")
			if !strings.Contains(editOut, "Edited big.txt (1 replacements)") {
				t.Fatalf("edit after truncated read failed: %q", editOut)
			}
			// 5) Default read of wide.txt (>50KB in <2000 lines).
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"path\":\"wide.txt\"}}}]},\"finishReason\":\"STOP\"}]}\n\n")
		case 6:
			wide1 := extractToolResult(string(body), "[wide.txt: lines ")
			if !strings.Contains(wide1, "of 400 (50KB limit); continue with offset=") {
				t.Fatalf("wide.txt first chunk missing 50KB notice: tail=%q", wide1[max(0, len(wide1)-200):])
			}
			const marker = "continue with offset="
			pos := strings.LastIndex(wide1, marker)
			if pos < 0 {
				t.Fatalf("missing offset= in %q", wide1)
			}
			tail := wide1[pos+len(marker):]
			if end := strings.IndexByte(tail, ']'); end > 0 {
				tail = tail[:end]
			}
			if _, err := fmt.Sscanf(tail, "%d", &nextWideStart); err != nil || nextWideStart <= 1 || nextWideStart >= 400 {
				t.Fatalf("bad nextWideStart from %q: %v", tail, err)
			}
			fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"path\":\"wide.txt\",\"offset\":%d}}}]},\"finishReason\":\"STOP\"}]}\n\n", nextWideStart)
		default:
			wide2 := extractToolResult(string(body), fmt.Sprintf("[wide.txt: lines %d-400 of 400]", nextWideStart))
			if !strings.Contains(wide2, fmt.Sprintf("[wide.txt: lines %d-400 of 400]", nextWideStart)) || strings.Contains(wide2, "[output truncated;") {
				t.Fatalf("wide.txt continuation unexpected: tail=%q", wide2[max(0, len(wide2)-200):])
			}
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"All reads verified.\"}]},\"finishReason\":\"STOP\"}]}\n\n")
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "small.txt"), []byte("alpha\nbeta\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var bigBuf strings.Builder
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&bigBuf, "line-%d\n", i)
	}
	if err := os.WriteFile(filepath.Join(workDir, "big.txt"), []byte(bigBuf.String()), 0600); err != nil {
		t.Fatal(err)
	}
	wideLine := strings.Repeat("w", 140) + "\n"
	if err := os.WriteFile(filepath.Join(workDir, "wide.txt"), []byte(strings.Repeat(wideLine, 400)), 0600); err != nil {
		t.Fatal(err)
	}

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

	if _, err := mgr.Submit(snap.ID, "req-read-e2e", "verify read chunking", ""); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(5 * time.Second)
	for turnDone := false; !turnDone; {
		select {
		case ev := <-events:
			if ev.Type == "error" {
				t.Fatalf("unexpected error event: %s", ev.Text)
			}
			if ev.Type == "turn_end" {
				turnDone = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for turn_end")
		}
	}

	edited, err := os.ReadFile(filepath.Join(workDir, "big.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(edited), "line-2498\nedited-2499\nline-2500\n") {
		t.Fatalf("big.txt edit not applied properly")
	}

	// Verify model-visible tool list excludes grep/glob and system prompt includes rg/fd guidance.
	var firstReq struct {
		SystemInstruction struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"systemInstruction"`
		Tools []struct {
			FunctionDeclarations []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"functionDeclarations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(reqs[0]), &firstReq); err != nil {
		t.Fatalf("unmarshal reqs[0]: %v", err)
	}
	var sysText string
	for _, p := range firstReq.SystemInstruction.Parts {
		sysText += p.Text
	}
	if !strings.Contains(sysText, "<rules>") || !strings.Contains(sysText, "<model>") || !strings.Contains(sysText, "<cwd>") {
		t.Fatalf("systemInstruction missing pi-shape sections: %q", sysText)
	}
	var toolNames []string
	var bashDesc string
	for _, tg := range firstReq.Tools {
		for _, fn := range tg.FunctionDeclarations {
			toolNames = append(toolNames, fn.Name)
			if fn.Name == "bash" {
				bashDesc = fn.Description
			}
		}
	}
	if !strings.Contains(sysText, "ls, rg, find") {
		t.Fatalf("systemInstruction missing ls, rg, find guidance: %q", sysText)
	}
	wantBashDesc := "Execute a bash command in the current working directory. Returns stdout and stderr. Output is truncated to last 2000 lines or 50KB (whichever is hit first). If truncated, full output is saved to a temp file. Optionally provide a timeout in seconds."
	if bashDesc != wantBashDesc {
		t.Fatalf("bash tool description = %q, want %q", bashDesc, wantBashDesc)
	}
	toolSet := make(map[string]bool, len(toolNames))
	for _, n := range toolNames {
		toolSet[n] = true
	}
	for _, gone := range []string{"grep", "glob", "command"} {
		if toolSet[gone] {
			t.Fatalf("removed tool %q still exposed to model: %v", gone, toolNames)
		}
	}
	for _, want := range []string{"read", "bash", "edit", "write"} {
		if !toolSet[want] {
			t.Fatalf("expected tool %q missing from model tools: %v", want, toolNames)
		}
	}
}

func TestGeminiAbsolutePathReadAndEditEndToEnd(t *testing.T) {
	workDir := t.TempDir()
	notesPath := filepath.Join(workDir, "notes.txt")
	if err := os.WriteFile(notesPath, []byte("alpha\nbeta\ngamma\n"), 0600); err != nil {
		t.Fatal(err)
	}

	step := 0
	var editRespBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		step++
		w.Header().Set("Content-Type", "text/event-stream")
		switch step {
		case 1:
			callJSON, _ := json.Marshal(map[string]any{
				"candidates": []any{map[string]any{
					"content": map[string]any{
						"role": "model",
						"parts": []any{map[string]any{
							"functionCall": map[string]any{
								"name": "read",
								"args": map[string]any{"path": notesPath},
							},
						}},
					},
					"finishReason": "STOP",
				}},
			})
			fmt.Fprintf(w, "data: %s\n\n", callJSON)
		case 2:
			s := string(body)
			if !strings.Contains(s, "alpha\\nbeta\\ngamma") {
				t.Fatalf("step 2 request missing absolute read content in %q", s)
			}
			callJSON, _ := json.Marshal(map[string]any{
				"candidates": []any{map[string]any{
					"content": map[string]any{
						"role": "model",
						"parts": []any{map[string]any{
							"functionCall": map[string]any{
								"name": "edit",
								"args": map[string]any{
									"path": notesPath,
									"edits": []any{map[string]any{
										"oldText": "beta",
										"newText": "BETA",
									}},
								},
							},
						}},
					},
					"finishReason": "STOP",
				}},
			})
			fmt.Fprintf(w, "data: %s\n\n", callJSON)
		default:
			editRespBody = string(body)
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Done.\"}]},\"finishReason\":\"STOP\"}]}\n\n")
		}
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

	if _, err := mgr.Submit(snap.ID, "req-1", "read and edit via absolute path", ""); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(5 * time.Second)
	for turnDone := false; !turnDone; {
		select {
		case ev := <-events:
			if ev.Type == "error" {
				t.Fatalf("unexpected error event: %s", ev.Text)
			}
			if ev.Type == "turn_end" {
				turnDone = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for turn_end")
		}
	}

	if !strings.Contains(editRespBody, "1 replacements") {
		t.Fatalf("missing edit confirmation in model request: %q", editRespBody)
	}
	got, err := os.ReadFile(notesPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("edited file = %q, want %q", string(got), "alpha\\nBETA\\ngamma\\n")
	}
}
