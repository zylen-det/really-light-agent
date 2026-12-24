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
		return strings.Contains(v, expectedNotice) && strings.Contains(v, "fork - hello one")
	})
	if !ok {
		t.Fatalf("missing fork notice %q or fork title in view:\n%s", expectedNotice, view)
	}

	// 3. Verify /resume lists original and fork as distinguishable rows.
	h.submit("/resume")
	view, ok = h.waitFor(3*time.Second, func(v string) bool {
		return strings.Contains(v, "Select session") &&
			strings.Contains(v, "fork - hello one") &&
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
	var forkID string
	for _, s := range list {
		if s.ID == snap.ID && s.Title == "hello one" {
			sawOrig = true
		}
		if s.ID != snap.ID && s.Title == "fork - hello one" {
			sawFork = true
			forkID = s.ID
		}
	}
	if !sawOrig || !sawFork {
		t.Fatalf("session list did not distinguish original and fork: %+v", list)
	}

	// 4. Forking a fork applies the same prefix rule ("fork - fork - <title>").
	forkOfFork, err := client.Session(ctx, forkID, "fork", "")
	if err != nil {
		t.Fatal(err)
	}
	if forkOfFork.Title != "fork - fork - hello one" {
		t.Fatalf("fork-of-fork title = %q, want %q", forkOfFork.Title, "fork - fork - hello one")
	}

	// 5. Untitled session fork gets "fork - (New conversation)".
	emptySnap, err := client.Create(ctx, workDir, "local/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	emptyFork, err := client.Session(ctx, emptySnap.ID, "fork", "")
	if err != nil {
		t.Fatal(err)
	}
	if emptyFork.Title != "fork - (New conversation)" {
		t.Fatalf("untitled fork title = %q, want %q", emptyFork.Title, "fork - (New conversation)")
	}
}

func TestForkLongTitlePrefixVisibleUnderTruncationE2E(t *testing.T) {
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

	longPrompt := "long source title " + strings.Repeat("x", 110) + " TAIL_MARKER"
	h.submit(longPrompt)
	if view, ok := h.waitFor(5*time.Second, func(v string) bool {
		return strings.Contains(v, "answer-1") && strings.Contains(v, "TPS")
	}); !ok {
		t.Fatalf("did not receive answer-1:\n%s", view)
	}

	h.submit("/fork")
	view, ok := h.waitFor(5*time.Second, func(v string) bool {
		return strings.Contains(v, "forked from '") && strings.Contains(v, "fork - long source title")
	})
	if !ok {
		t.Fatalf("fork prefix hidden in status bar / view under long title:\n%s", view)
	}

	// In /resume at 100-col width, the long title is truncated with "…" while "fork - " remains visible.
	h.submit("/resume")
	view, ok = h.waitFor(3*time.Second, func(v string) bool {
		return strings.Contains(v, "Select session") &&
			strings.Contains(v, "fork - long source title x") &&
			strings.Contains(v, "…")
	})
	if !ok {
		t.Fatalf("/resume did not keep fork prefix visible under truncation:\n%s", view)
	}

	list, err := client.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var sawFork bool
	for _, s := range list {
		if s.ID != snap.ID && strings.HasPrefix(s.Title, "fork - long source title ") {
			sawFork = true
		}
	}
	if !sawFork {
		t.Fatalf("expected persisted long fork title starting with %q, got: %+v", "fork - long source title ", list)
	}
}
