package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"really-light-agent/internal/tui"
)

func TestForkNoticeTitleAndResumeDistinctionE2E(t *testing.T) {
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

	workDir := t.TempDir()
	snap, err := client.Create(ctx, workDir, "local/test-model", "")
	if err != nil {
		t.Fatal(err)
	}

	model := tui.New(tui.Options{Client: client, SessionID: snap.ID, Model: "local/test-model"})
	h := newTUIHarness(t, model)

	// 1. Run a turn so the source session has a title ("hello one").
	h.submit("hello one")
	if view, ok := h.waitFor(5*time.Second, func(v string) bool {
		return strings.Contains(v, "answer-1") && strings.Contains(v, "TPS")
	}); !ok {
		t.Fatalf("did not receive answer-1:\n%s", view)
	}

	// 2. Fork via /fork and verify transcript notice + updated title.
	h.submit("/fork")
	expectedNotice := fmt.Sprintf("forked from 'hello one' (%s)", snap.ID)
	view, ok := h.waitFor(5*time.Second, func(v string) bool {
		return strings.Contains(v, expectedNotice) && strings.Contains(v, "hello one - fork")
	})
	if !ok {
		t.Fatalf("missing fork notice %q or fork title in view:\n%s", expectedNotice, view)
	}

	// 3. Verify /resume lists original and fork as distinguishable rows.
	h.submit("/resume")
	view, ok = h.waitFor(3*time.Second, func(v string) bool {
		return strings.Contains(v, "Select session") &&
			strings.Contains(v, "hello one - fork") &&
			strings.Contains(v, "hello one")
	})
	if !ok {
		t.Fatalf("/resume did not show distinguishable original and fork rows:\n%s", view)
	}

	list, err := client.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var sawOrig, sawFork bool
	for _, s := range list {
		if s.ID == snap.ID && s.Title == "hello one" {
			sawOrig = true
		}
		if s.ID != snap.ID && s.Title == "hello one - fork" {
			sawFork = true
		}
	}
	if !sawOrig || !sawFork {
		t.Fatalf("session list did not distinguish original and fork: %+v", list)
	}

	// 4. Untitled session fork gets "(New conversation) - fork".
	emptySnap, err := client.Create(ctx, workDir, "local/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	emptyFork, err := client.Session(ctx, emptySnap.ID, "fork", "")
	if err != nil {
		t.Fatal(err)
	}
	if emptyFork.Title != "(New conversation) - fork" {
		t.Fatalf("untitled fork title = %q, want %q", emptyFork.Title, "(New conversation) - fork")
	}
}
