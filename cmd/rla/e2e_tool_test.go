package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func (c sessionTUIClient) Subscribe(ctx context.Context, id string, after uint64) (<-chan session.Event, error) {
	_, ch, closeSub, err := c.mgr.Subscribe(id, after)
	if err != nil {
		return nil, err
	}
	go func() {
		<-ctx.Done()
		closeSub()
	}()
	return ch, nil
}

func (c sessionTUIClient) Prompt(_ context.Context, id, text string) error {
	_, err := c.mgr.Submit(id, "", text, "")
	return err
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
