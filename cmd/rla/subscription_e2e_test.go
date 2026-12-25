package main

import (
	"context"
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
	"really-light-agent/internal/acp"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tui"
)

type viewQueryMsg struct{ reply chan string }

type tuiHarness struct {
	t      *testing.T
	model  *tui.Model
	msgCh  chan tea.Msg
	done   chan struct{}
	mu     sync.Mutex
	closed bool
}

func newTUIHarness(t *testing.T, model *tui.Model) *tuiHarness {
	t.Helper()
	h := &tuiHarness{
		t:     t,
		model: model,
		msgCh: make(chan tea.Msg, 256),
		done:  make(chan struct{}),
	}
	h.dispatch(model.Init())
	go h.loop()
	h.send(tea.WindowSizeMsg{Width: 100, Height: 30})
	t.Cleanup(h.close)
	return h
}

func (h *tuiHarness) close() {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		close(h.done)
	}
	h.mu.Unlock()
}

func (h *tuiHarness) send(msg tea.Msg) {
	select {
	case <-h.done:
	case h.msgCh <- msg:
	}
}

func (h *tuiHarness) dispatch(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		msg := cmd()
		if msg == nil {
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				h.dispatch(sub)
			}
			return
		}
		h.send(msg)
	}()
}

func (h *tuiHarness) loop() {
	for {
		select {
		case <-h.done:
			return
		case msg := <-h.msgCh:
			if q, ok := msg.(viewQueryMsg); ok {
				q.reply <- h.model.View().Content
				continue
			}
			_, cmd := h.model.Update(msg)
			h.dispatch(cmd)
		}
	}
}

func (h *tuiHarness) submit(text string) {
	h.send(tea.PasteMsg{Content: text})
	h.send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
}

func (h *tuiHarness) view() string {
	reply := make(chan string, 1)
	h.send(viewQueryMsg{reply: reply})
	select {
	case v := <-reply:
		return v
	case <-h.done:
		return ""
	case <-time.After(time.Second):
		return ""
	}
}

func (h *tuiHarness) waitFor(timeout time.Duration, pred func(view string) bool) (string, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		view := h.view()
		if pred(view) {
			return view, true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return h.view(), false
}

func startSlowOrFastLLM(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
		case "/v1/chat/completions":
			_, _ = io.ReadAll(r.Body)
			if delay > 0 {
				time.Sleep(delay)
			}
			mu.Lock()
			step++
			cur := step
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			reply := fmt.Sprintf("answer-%d", cur)
			fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", reply)
			fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func startDaemonWithLLM(t *testing.T, llmURL string) string {
	t.Helper()
	root := t.TempDir()
	provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"test-model"}]}}`, llmURL+"/v1")
	if err := os.WriteFile(filepath.Join(root, "providers.json"), []byte(provJSON), 0600); err != nil {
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
	r := engine.New(root, engine.Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     engine.DefaultFactory(creds, cat),
	})
	m, err := session.New(filepath.Join(root, "sessions"), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	ready := make(chan string, 1)
	go func() {
		_ = acp.ListenAndServeReady(ctx, "127.0.0.1:0", acp.NewHandler(m, nil), acp.Auth{}, func(addr string) {
			ready <- addr
		})
	}()
	return <-ready
}

func TestSubscriptionBackendReconnectAndTreeRewindE2E(t *testing.T) {
	llm := startSlowOrFastLLM(t, 0)
	addr := startDaemonWithLLM(t, llm.URL)
	wsURL := "ws://" + addr

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client, err := newRPCClient(ctx, wsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()

	snap, err := client.Create(ctx, t.TempDir(), "local/test-model", "")
	if err != nil {
		t.Fatal(err)
	}

	model := tui.New(tui.Options{Client: client, SessionID: snap.ID, Model: "local/test-model"})
	h := newTUIHarness(t, model)

	// 1. Send first prompt and wait for answer-1 and turn_end (TPS line).
	h.submit("hello one")
	if view, ok := h.waitFor(5*time.Second, func(v string) bool {
		return strings.Contains(v, "answer-1") && strings.Contains(v, "TPS")
	}); !ok {
		t.Fatalf("did not receive answer-1:\n%s", view)
	}

	// 2. /backend <wsURL> reconnect.
	h.submit("/backend " + wsURL)
	// Wait for session replay after reconnect.
	view, ok := h.waitFor(5*time.Second, func(v string) bool {
		return strings.Contains(v, "answer-1")
	})
	if !ok {
		t.Fatalf("did not replay answer-1 after /backend reconnect:\n%s", view)
	}
	// Give any racing subscribe/error a brief moment to appear.
	time.Sleep(300 * time.Millisecond)
	view = h.view()
	if strings.Contains(view, "subscription superseded") || strings.Contains(view, "error ") {
		t.Fatalf("unexpected error after /backend reconnect:\n%s", view)
	}

	// 3. /tree rewind to user node ("hello one"), then branch turn.
	h.submit("/tree")
	if view, ok := h.waitFor(3*time.Second, func(v string) bool {
		return strings.Contains(v, "Session tree") && strings.Contains(v, "user: hello one")
	}); !ok {
		t.Fatalf("/tree dialog did not open:\n%s", view)
	}
	// /tree opens on the current leaf ("answer-1"); press Up to select user "hello one", then Enter to rewind.
	h.send(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	h.send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

	if view, ok := h.waitFor(3*time.Second, func(v string) bool {
		return !strings.Contains(v, "Session tree") && strings.Contains(v, "hello one") && !strings.Contains(v, "answer-1")
	}); !ok {
		t.Fatalf("did not switch to user node:\n%s", view)
	}

	h.submit("17*6")
	view, ok = h.waitFor(5*time.Second, func(v string) bool {
		return strings.Contains(v, "answer-2") && strings.Contains(v, "TPS")
	})
	if !ok {
		t.Fatalf("branch turn did not complete:\n%s", view)
	}
	time.Sleep(300 * time.Millisecond)
	view = h.view()
	if strings.Contains(view, "subscription superseded") || strings.Contains(view, "EOF") || strings.Contains(view, "error ") {
		t.Fatalf("unexpected error after /tree rewind + branch turn:\n%s", view)
	}
}
