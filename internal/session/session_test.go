package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type testRunner struct{ n int }

type gateRunner struct {
	started   chan struct{}
	release   chan struct{}
	steers    chan []string
	authorize chan struct{}
}
type queueRunner struct {
	first, entered chan struct{}
	calls          int
	mu             sync.Mutex
}

type requestRunner struct{ requests chan Request }

type deltaRunner struct{}

func (deltaRunner) Run(_ context.Context, _ Request, emit func(Event)) error {
	for _, text := range []string{"one", "two", "three"} {
		emit(Event{Type: "delta", Text: text})
	}
	return nil
}

func (r *requestRunner) Run(_ context.Context, req Request, emit func(Event)) error {
	r.requests <- req
	emit(Event{Type: "text", Text: "ok"})
	return nil
}

func (r *queueRunner) Run(ctx context.Context, req Request, emit func(Event)) error {
	r.mu.Lock()
	r.calls++
	n := r.calls
	r.mu.Unlock()
	if n == 1 {
		close(r.entered)
		select {
		case <-r.first:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	emit(Event{Type: "text", Text: req.Prompt})
	return nil
}

func (r *gateRunner) Run(ctx context.Context, req Request, emit func(Event)) error {
	select {
	case <-r.started:
	default:
		close(r.started)
	}
	if r.authorize != nil {
		go func() {
			ok, e := req.Authorize(ctx, "tool", "needs approval")
			if e == nil && ok {
				close(r.authorize)
			}
		}()
	}
	select {
	case <-r.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if r.steers != nil {
		r.steers <- req.DrainSteer()
	}
	emit(Event{Type: "text", Text: req.Prompt})
	return nil
}

func (r *testRunner) Run(_ context.Context, req Request, emit func(Event)) error {
	for i := 0; i < r.n; i++ {
		emit(Event{Type: "tool", Text: "event"})
	}
	emit(Event{Type: "text", Text: "done"})
	return nil
}

func TestDurableReplayAndConcurrentSessions(t *testing.T) {
	d := t.TempDir()
	m, e := New(d, &testRunner{n: 100})
	if e != nil {
		t.Fatal(e)
	}
	s, e := m.Create(d, "model", "")
	if e != nil {
		t.Fatal(e)
	}
	_, _, unsub, e := m.Subscribe(s.ID, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer unsub()
	if _, e = m.Submit(s.ID, "r1", "hello", ""); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.Busy() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if m.Busy() {
		t.Fatal("turn did not finish")
	}
	snap, ch, closeSub, e := m.Subscribe(s.ID, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer closeSub()
	if snap.Text != "done" {
		t.Fatalf("text=%q", snap.Text)
	}
	count := 0
	for {
		select {
		case <-ch:
			count++
		default:
			goto drained
		}
	}
drained:
	if count < 102 {
		t.Fatalf("replay count=%d", count)
	}
	if e = m.Close(); e != nil {
		t.Fatal(e)
	}
	m, e = New(d, nil)
	if e != nil {
		t.Fatal(e)
	}
	got, e := m.Get(s.ID)
	if e != nil {
		t.Fatal(e)
	}
	if got.Leaf == "" || got.Text != "done" {
		t.Fatalf("recovered snapshot: %+v", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x, e := m.Create(d, "", "")
			if e != nil {
				t.Error(e)
				return
			}
			if _, e = m.Submit(x.ID, "", "x", ""); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if e = m.Close(); e != nil {
		t.Fatal(e)
	}
	_ = os.ErrNotExist
}

func TestRetryDedupeAndSlowSubscriberResync(t *testing.T) {
	m, _ := New(t.TempDir(), &testRunner{n: 100})
	s, _ := m.Create(".", "", "")
	_, ch, _, _ := m.Subscribe(s.ID, 0)
	a, e := m.Submit(s.ID, "same", "x", "")
	if e != nil {
		t.Fatal(e)
	}
	b, e := m.Submit(s.ID, "same", "x", "")
	if e != nil || a != b {
		t.Fatalf("dedupe %q %q %v", a, b, e)
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.Busy() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	select {
	case _, ok := <-ch:
		if ok {
			for range ch {
			}
		}
	case <-time.After(time.Second):
		t.Fatal("slow subscriber was not closed for resync")
	}
	_ = m.Close()
}

func TestEventCursorReplaysFinalMessageAfterStreamingDelta(t *testing.T) {
	m, e := New(t.TempDir(), deltaRunner{})
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	s, e := m.Create(t.TempDir(), "model", "")
	if e != nil {
		t.Fatal(e)
	}
	_, ch, unsubscribe, e := m.Subscribe(s.ID, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer unsubscribe()
	if _, e = m.Submit(s.ID, "stream", "prompt", ""); e != nil {
		t.Fatal(e)
	}
	var deltaSeq uint64
	deadline := time.After(2 * time.Second)
	for deltaSeq == 0 {
		select {
		case event := <-ch:
			if event.Type == "delta" {
				deltaSeq = event.Seq
			}
		case <-deadline:
			t.Fatal("streaming delta was not published")
		}
	}
	waitBusy(t, m, false)
	_, replay, closeReplay, e := m.Subscribe(s.ID, deltaSeq)
	if e != nil {
		t.Fatal(e)
	}
	defer closeReplay()
	var sawAssistant, sawTurnEnd bool
	var assistantText string
	var lastSeq uint64
	for {
		select {
		case event, ok := <-replay:
			if !ok {
				t.Fatalf("replay closed assistant=%v turn_end=%v", sawAssistant, sawTurnEnd)
			}
			if event.Seq <= lastSeq {
				t.Fatalf("event cursor regressed: previous=%d current=%d", lastSeq, event.Seq)
			}
			lastSeq = event.Seq
			if event.Type == "message" && event.Role == "assistant" {
				sawAssistant = true
				assistantText = event.Text
			}
			if event.Type == "turn_end" {
				if !sawAssistant {
					t.Fatalf("turn_end arrived before canonical assistant message")
				}
				sawTurnEnd = true
			}
			if sawAssistant && sawTurnEnd {
				if assistantText != "onetwothree" {
					t.Fatalf("assistant text=%q", assistantText)
				}
				return
			}
		case <-time.After(time.Second):
			t.Fatalf("replay timed out assistant=%v turn_end=%v", sawAssistant, sawTurnEnd)
		}
	}
}

func TestHistoryEventPreservesRoleWithoutEmbeddedEvent(t *testing.T) {
	e := (Entry{Seq: 7, Role: "user", Type: "message", Text: "hello"}).Event()
	if e.Role != "user" || e.Seq != 7 {
		t.Fatalf("event=%+v", e)
	}
	e = (Entry{Seq: 8, Role: "user", Type: "message", Text: "embedded", EventData: &Event{Type: "message"}}).Event()
	if e.Role != "user" || e.Text != "embedded" || e.Seq != 8 {
		t.Fatalf("embedded event=%+v", e)
	}
}

func TestEventCursorSurvivesManagerReload(t *testing.T) {
	d := t.TempDir()
	m, e := New(d, deltaRunner{})
	if e != nil {
		t.Fatal(e)
	}
	s, e := m.Create(d, "model", "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Submit(s.ID, "reload", "prompt", ""); e != nil {
		t.Fatal(e)
	}
	waitBusy(t, m, false)
	before, e := m.Get(s.ID)
	if e != nil || before.Seq == 0 {
		t.Fatalf("before=%+v err=%v", before, e)
	}
	if e = m.Close(); e != nil {
		t.Fatal(e)
	}
	m, e = New(d, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	after, e := m.Get(s.ID)
	if e != nil {
		t.Fatal(e)
	}
	if after.Seq < before.Seq {
		t.Fatalf("event cursor regressed across reload: before=%d after=%d", before.Seq, after.Seq)
	}
}

func TestForkUsesActiveLeafAfterReload(t *testing.T) {
	d := t.TempDir()
	m, _ := New(d, nil)
	s, _ := m.Create(d, "m", "")
	_, _ = m.Submit(s.ID, "a", "one", "")
	for m.Busy() {
		time.Sleep(time.Millisecond)
	}
	cur, _ := m.Get(s.ID)
	m.Close()
	m, _ = New(d, nil)
	if e := m.Switch(s.ID, cur.Leaf); e != nil {
		t.Fatal(e)
	}
	f, e := m.Fork(s.ID, cur.Leaf)
	if e != nil {
		t.Fatal(e)
	}
	if f.Leaf == "" || f.CWD != d {
		t.Fatalf("fork=%+v", f)
	}
	m.Close()
}

func waitBusy(t *testing.T, m *Manager, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for m.Busy() != want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if m.Busy() != want {
		s := []Snapshot{}
		m.mu.Lock()
		for _, x := range m.sessions {
			x.mu.Lock()
			s = append(s, x.snapshot())
			x.mu.Unlock()
		}
		m.mu.Unlock()
		t.Fatalf("busy=%v want=%v snapshots=%+v", m.Busy(), want, s)
	}
}
func TestQueueAndSteerBoundaries(t *testing.T) {
	qr := &queueRunner{first: make(chan struct{}), entered: make(chan struct{})}
	r := &gateRunner{started: make(chan struct{}), release: make(chan struct{}), steers: make(chan []string, 1)}
	m, _ := New(t.TempDir(), qr)
	s, _ := m.Create(".", "", "")
	a, _ := m.Submit(s.ID, "a", "first", "")
	<-qr.entered
	q, _ := m.Submit(s.ID, "q", "queued", "queue")
	if q == a {
		t.Fatal("queue reused turn")
	}
	close(qr.first)
	waitBusy(t, m, false)
	if _, e := m.Get(s.ID); e != nil {
		t.Fatal(e)
	}
	r = &gateRunner{started: make(chan struct{}), release: make(chan struct{}), steers: make(chan []string, 1)}
	m.runner = r
	s2, _ := m.Create(".", "", "")
	_, _ = m.Submit(s2.ID, "s1", "run", "")
	<-r.started
	_, _ = m.Submit(s2.ID, "s2", "steer", "steer")
	close(r.release)
	select {
	case xs := <-r.steers:
		if len(xs) != 1 || xs[0] != "steer" {
			t.Fatalf("steers=%v", xs)
		}
	case <-time.After(time.Second):
		t.Fatal("steer not drained")
	}
	m.Close()
}

func TestManualCompactSurvivesRestartWithHistory(t *testing.T) {
	d := t.TempDir()
	r := &requestRunner{requests: make(chan Request, 2)}
	m, _ := New(d, r)
	s, _ := m.Create(d, "", "")
	if _, err := m.Compact(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Compact(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, e := m.Submit(s.ID, "first", "remember this", ""); e != nil {
		t.Fatal(e)
	}
	select {
	case req := <-r.requests:
		if req.ForceCompact {
			t.Fatal("ordinary turn unexpectedly requested compaction")
		}
	case <-time.After(time.Second):
		t.Fatal("initial turn did not start")
	}
	waitBusy(t, m, false)
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}

	// Compact is durable even if the process exits before the next turn.
	m, _ = New(d, nil)
	if _, e := m.Compact(s.ID); e != nil {
		t.Fatal(e)
	}
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}

	r = &requestRunner{requests: make(chan Request, 1)}
	m, _ = New(d, r)
	if _, e := m.Submit(s.ID, "second", "continue", ""); e != nil {
		t.Fatal(e)
	}
	select {
	case req := <-r.requests:
		if !req.ForceCompact {
			t.Fatal("durable compact request was not passed to runner")
		}
		if len(req.History) != 2 {
			t.Fatalf("history after restart = %+v, want prior user/assistant pair", req.History)
		}
	case <-time.After(time.Second):
		t.Fatal("restarted turn did not start")
	}
	waitBusy(t, m, false)
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
}

func TestPermissionReconnectAndCancel(t *testing.T) {
	r := &gateRunner{started: make(chan struct{}), release: make(chan struct{}), authorize: make(chan struct{})}
	m, _ := New(t.TempDir(), r)
	s, _ := m.Create(".", "", "")
	if s.PermissionMode != "yolo" {
		t.Fatalf("fresh session permissionMode=%q, want yolo", s.PermissionMode)
	}
	if err := m.SetPermissionMode(s.ID, "ask"); err != nil {
		t.Fatal(err)
	}
	if askSnap, err := m.Get(s.ID); err != nil || askSnap.PermissionMode != "ask" {
		t.Fatalf("ask snapshot=%+v err=%v", askSnap, err)
	}
	m.Submit(s.ID, "p", "ask", "")
	<-r.started
	deadline := time.Now().Add(time.Second)
	var snap Snapshot
	for time.Now().Before(deadline) {
		snap, _ = m.Get(s.ID)
		if len(snap.Pending) > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if len(snap.Pending) != 1 {
		t.Fatal("permission not pending")
	}
	_, _, unsub, _ := m.Subscribe(s.ID, snap.Seq)
	unsub()
	if e := m.ResolvePermission(s.ID, snap.Pending[0].ID, true); e != nil {
		t.Fatal(e)
	}
	close(r.release)
	waitBusy(t, m, false)
	r2 := &gateRunner{started: make(chan struct{}), release: make(chan struct{}), authorize: make(chan struct{})}
	m.runner = r2
	s, _ = m.Create(".", "", "")
	if err := m.SetPermissionMode(s.ID, "ask"); err != nil {
		t.Fatal(err)
	}
	m.Submit(s.ID, "c", "cancel", "")
	<-r2.started
	for {
		ss, _ := m.Get(s.ID)
		if len(ss.Pending) > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if e := m.Cancel(s.ID); e != nil {
		t.Fatal(e)
	}
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		ss, _ := m.Get(s.ID)
		if len(ss.Pending) == 0 && !ss.Active {
			break
		}
		time.Sleep(time.Millisecond)
	}
	ss, _ := m.Get(s.ID)
	if len(ss.Pending) != 0 {
		t.Fatal("pending permission survived cancel")
	}
	m.Close()
}
func TestPagedHistoryIgnoresDirtyTail(t *testing.T) {
	d := t.TempDir()
	m, _ := New(d, nil)
	s, _ := m.Create(d, "", "")
	for i := 0; i < 120; i++ {
		m.Submit(s.ID, "", fmt.Sprintf("p%d", i), "")
		for m.Busy() {
			time.Sleep(time.Microsecond)
		}
	}
	m.Close()
	f, e := os.OpenFile(filepath.Join(d, s.ID, "history.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	f.WriteString("{\"seq\":")
	f.Close()
	m, _ = New(d, nil)
	xs, e := m.History(s.ID, 100, 5)
	if e != nil || len(xs) > 5 {
		t.Fatalf("page=%d err=%v", len(xs), e)
	}
	m.Close()
}
func TestQueuedWorkSurvivesRestart(t *testing.T) {
	r := &gateRunner{started: make(chan struct{}), release: make(chan struct{})}
	d := t.TempDir()
	m, _ := New(d, r)
	s, _ := m.Create(d, "", "")
	m.Submit(s.ID, "a", "active", "")
	<-r.started
	m.Submit(s.ID, "q", "queued", "")
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
	m, _ = New(d, nil)
	got, e := m.Get(s.ID)
	if e != nil || got.Queued != 1 {
		t.Fatalf("snapshot=%+v err=%v", got, e)
	}
	m.Close()
}
func TestSubmitReportsHistoryOpenFailure(t *testing.T) {
	d := t.TempDir()
	m, _ := New(d, nil)
	s, _ := m.Create(d, "", "")
	if e := os.WriteFile(filepath.Dir(safeHistoryPath(m, s.ID)), []byte("block directory"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := m.Submit(s.ID, "bad", "should fail", ""); e == nil {
		t.Fatal("submit succeeded after history removal")
	}
	_ = m.Close()
}
func TestListStableAndDeleteConcurrent(t *testing.T) {
	d := t.TempDir()
	m, _ := New(d, nil)
	for i := 0; i < 20; i++ {
		m.Create(d, "m", "")
	}
	all, e := m.List(0, 0)
	if e != nil || len(all) != 20 {
		t.Fatalf("list=%d err=%v", len(all), e)
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].ID >= all[i].ID {
			t.Fatal("list not sorted")
		}
	}
	page, _ := m.List(5, 4)
	if len(page) != 4 || page[0].ID != all[5].ID {
		t.Fatal("pagination mismatch")
	}
	var wg sync.WaitGroup
	for _, x := range page {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if e := m.Delete(id); e != nil {
				t.Error(e)
			}
		}(x.ID)
	}
	wg.Wait()
	left, _ := m.List(0, 0)
	if len(left) != 16 {
		t.Fatalf("left=%d", len(left))
	}
	m.Close()
}
func safeHistoryPath(m *Manager, id string) string { return filepath.Join(m.root, id, "history.jsonl") }

func TestListOrdersByUpdatedAt(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := m.Create(root, "m", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Create(root, "m", "")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1_000, 0)
	newer := time.Unix(2_000, 0)
	for _, id := range []string{first.ID, second.ID} {
		dir := filepath.Join(root, id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(root, first.ID, "session.json"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, second.ID, "session.json"), newer, newer); err != nil {
		t.Fatal(err)
	}
	items, err := m.List(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != second.ID || items[1].ID != first.ID {
		t.Fatalf("sessions are not newest first: %+v", items)
	}
}

func TestListUsesFirstPromptForLegacySession(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, s.ID, "history.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "session.json"), []byte(`{"id":"`+s.ID+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"role\":\"user\",\"type\":\"message\",\"text\":\"first prompt\"}\n{\"role\":\"user\",\"type\":\"message\",\"text\":\"second\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_ = m.Close()
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	items, err := m.List(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Title != "first prompt" || items[0].UpdatedAt.IsZero() {
		t.Fatalf("items %+v", items)
	}
}

func TestEmptySessionIsNotPersisted(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(root, "model", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, s.ID)); !os.IsNotExist(err) {
		t.Fatalf("empty session persisted: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.Get(s.ID); !os.IsNotExist(err) {
		t.Fatalf("empty session survived restart: %v", err)
	}
}

func TestReasoningPersistsAndRejectsStaleModel(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(t.TempDir(), "one/model", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Submit(s.ID, "id", "hello", ""); err != nil {
		t.Fatal(err)
	}
	if err = m.SetReasoning(s.ID, "one/model", "high"); err != nil {
		t.Fatal(err)
	}
	if err = m.SetReasoning(s.ID, "other/model", "low"); err == nil {
		t.Fatal("stale model accepted")
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err = m.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.Reasoning != "high" {
		t.Fatalf("reasoning=%q", s.Reasoning)
	}
}

type reasoningStreamRunner struct{}

func (reasoningStreamRunner) Run(_ context.Context, _ Request, emit func(Event)) error {
	data := []byte(`{"id":"1"}`)
	emit(Event{Type: "reasoning_start", Data: data})
	emit(Event{Type: "reasoning_delta", Data: data, Text: "partial"})
	emit(Event{Type: "reasoning_end", Data: data, Text: "partial"})
	return nil
}
func TestReasoningStreamPersistsCompletedContent(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, reasoningStreamRunner{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, events, unsubscribe, err := m.Subscribe(s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if _, err = m.Submit(s.ID, "turn", "hello", ""); err != nil {
		t.Fatal(err)
	}
	var gotDelta, gotEnd bool
	for !gotEnd {
		select {
		case e := <-events:
			if e.Type == "reasoning_delta" && e.Text == "partial" {
				gotDelta = true
			}
			if e.Type == "reasoning_end" && e.Text == "partial" {
				gotEnd = true
			}
		case <-time.After(3 * time.Second):
			t.Fatal("reasoning events timed out")
		}
	}
	if !gotDelta {
		t.Fatal("missing live reasoning delta")
	}
	waitBusy(t, m, false)
	m.Close()
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	entries, err := m.History(s.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if e.Type == "reasoning_delta" || e.Type == "reasoning_start" {
			t.Fatal("transient reasoning persisted")
		}
		if e.Type == "reasoning_end" && e.Text == "partial" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("persisted reasoning count=%d", count)
	}
}

func TestForkCopiesOnlySelectedBranch(t *testing.T) {
	d := t.TempDir()
	m, err := New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err := m.Create(d, "m", "")
	if err != nil {
		t.Fatal(err)
	}
	src, _ := m.state(s.ID)
	src.mu.Lock()
	src.appendLocked(Entry{ID: "root", Type: "message", Text: "root"})
	src.appendLocked(Entry{ID: "old", Type: "message", Text: "old branch"})
	src.leaf = "root"
	src.appendLocked(Entry{ID: "new", Type: "message", Text: "new branch"})
	src.mu.Unlock()
	for _, tc := range []struct {
		leaf string
		want string
	}{{"", "new"}, {"old", "old"}} {
		f, err := m.Fork(s.ID, tc.leaf)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := m.History(f.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 || entries[0].ID != "root" || entries[1].ID != tc.want || entries[1].ParentID != "root" {
			t.Errorf("fork leaf %q: got %+v", tc.leaf, entries)
		}
	}
}

func TestForkNewEntryDoesNotReuseSourceID(t *testing.T) {
	d := t.TempDir()
	m, err := New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err := m.Create(d, "m", "")
	if err != nil {
		t.Fatal(err)
	}
	src, _ := m.state(s.ID)
	src.mu.Lock()
	src.appendLocked(Entry{Type: "message", Text: "root"})
	src.appendLocked(Entry{Type: "message", Text: "old"})
	src.leaf = "1"
	src.appendLocked(Entry{Type: "message", Text: "new"})
	src.mu.Unlock()
	fork, err := m.Fork(s.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	dst, _ := m.state(fork.ID)
	dst.mu.Lock()
	dst.appendLocked(Entry{Type: "message", Text: "next"})
	dst.mu.Unlock()
	entries, err := m.History(fork.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry.ID] {
			t.Fatalf("duplicate ID %q in %+v", entry.ID, entries)
		}
		seen[entry.ID] = true
	}
}

func TestForkRejectsUnknownLeafWithoutCreatingSession(t *testing.T) {
	d := t.TempDir()
	m, err := New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err := m.Create(d, "m", "")
	if err != nil {
		t.Fatal(err)
	}
	before, err := m.List(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Fork(s.ID, "missing"); !os.IsNotExist(err) {
		t.Fatalf("expected not-exist error, got %v", err)
	}
	after, err := m.List(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("created session on failure: before=%d after=%d", len(before), len(after))
	}
}

type toolTimingRunner struct{}

func (toolTimingRunner) Run(_ context.Context, _ Request, emit func(Event)) error {
	emit(Event{Type: "tool_start", Text: "sleep", Data: json.RawMessage(`{"id":"t1","name":"sleep"}`)})
	time.Sleep(30 * time.Millisecond)
	emit(Event{Type: "tool_end", Data: json.RawMessage(`{"tool_call_id":"t1","tool_name":"sleep"}`)})
	emit(Event{Type: "text", Text: "done"})
	return nil
}

func TestTurnEndReportsDurationAndToolTime(t *testing.T) {
	m, e := New(t.TempDir(), toolTimingRunner{})
	if e != nil {
		t.Fatal(e)
	}
	s, e := m.Create(t.TempDir(), "model", "")
	if e != nil {
		t.Fatal(e)
	}
	_, ch, closeSub, e := m.Subscribe(s.ID, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer closeSub()
	if _, e = m.Submit(s.ID, "r1", "hello", ""); e != nil {
		t.Fatal(e)
	}
	deadline := time.After(2 * time.Second)
	var turnEnd Event
	for turnEnd.Type != "turn_end" {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatal("subscription closed before turn_end")
			}
			turnEnd = ev
		case <-deadline:
			t.Fatal("timed out waiting for turn_end")
		}
	}
	var data struct {
		Status     string `json:"status"`
		DurationMS int64  `json:"duration_ms"`
		ToolsMS    int64  `json:"tools_ms"`
	}
	if e := json.Unmarshal(turnEnd.Data, &data); e != nil {
		t.Fatal(e)
	}
	if data.Status != "completed" {
		t.Fatalf("status=%q", data.Status)
	}
	if data.DurationMS <= 0 {
		t.Fatalf("duration_ms=%d", data.DurationMS)
	}
	if data.ToolsMS < 25 {
		t.Fatalf("tools_ms=%d, want >= 25 (tool ran ~30ms)", data.ToolsMS)
	}
}

func TestSessionCWDAndImageReload(t *testing.T) {
	root := t.TempDir()
	r := &requestRunner{requests: make(chan Request, 2)}
	m, err := New(root, r)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(".", "", "")
	if err != nil {
		t.Fatal(err)
	}
	wantCWD, err := os.Getwd()
	if err != nil || s.CWD != wantCWD {
		t.Fatalf("created cwd %q, want %q (%v)", s.CWD, wantCWD, err)
	}
	image := Image{Name: "clipboard.png", MediaType: "image/png", Data: []byte("\x89PNG\r\n\x1a\nexample")}
	if _, err := m.SubmitImages(s.ID, "", "describe [Image #1]", "", []Image{image}); err != nil {
		t.Fatal(err)
	}
	if req := <-r.requests; len(req.Images) != 1 || string(req.Images[0].Data) != string(image.Data) {
		t.Fatalf("initial request: %#v", req.Images)
	}
	waitBusy(t, m, false)
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = New(root, r)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.Submit(s.ID, "", "follow up", ""); err != nil {
		t.Fatal(err)
	}
	if req := <-r.requests; len(req.History) == 0 || len(req.History[0].Images) != 1 || string(req.History[0].Images[0].Data) != string(image.Data) {
		t.Fatalf("history: %#v", req.History)
	}
}

func TestHistorySearchAndToolPairs(t *testing.T) {
	m, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.state(snap.ID)
	s.mu.Lock()
	s.appendLocked(Entry{Type: "message", Role: "user", Text: "First Alpha"})
	s.appendLocked(Entry{Type: "usage", Role: "assistant", Text: "alpha hidden"})
	s.appendLocked(Entry{Type: "message", Role: "assistant", Text: "Second ALPHA"})
	s.mu.Unlock()
	for _, tc := range []struct {
		from     uint64
		backward bool
		want     uint64
		wrapped  bool
	}{
		{0, false, 1, false}, {1, false, 3, false}, {3, false, 1, true},
		{3, true, 1, false}, {1, true, 3, true},
	} {
		got, wrapped, err := m.SearchHistory(snap.ID, "alpha", tc.from, tc.backward)
		if err != nil || got != tc.want || wrapped != tc.wrapped {
			t.Fatalf("search %+v = %d %v %v", tc, got, wrapped, err)
		}
	}
	if got, _, err := m.SearchHistory(snap.ID, "not found", 0, false); err != nil || got != 0 {
		t.Fatalf("missing search = %d, %v", got, err)
	}
	st := sessionState{leaf: "6", entries: []Entry{
		{ID: "1", Type: "message", Role: "user", Text: "inspect"},
		{ID: "2", ParentID: "1", Type: "tool_input", Data: json.RawMessage(`{"id":"a","name":"read","input":"{\"path\":\"a.txt\"}"}`)},
		{ID: "3", ParentID: "2", Type: "usage", Role: "assistant"},
		{ID: "4", ParentID: "3", Type: "tool_end", Data: json.RawMessage(`{"type":"tool-result","data":{"tool_call_id":"a","result":{"type":"text","data":{"text":"file content"}}}}`)},
		{ID: "5", ParentID: "4", Type: "tool_input", Data: json.RawMessage(`{"id":"unfinished","name":"command","input":"{}"}`)},
		{ID: "6", ParentID: "5", Type: "message", Role: "assistant", Text: "done"},
	}}
	if got := st.messages(); len(got) != 3 || got[1].Role != "tool" || got[1].Text != "file content" || got[2].Text != "done" {
		t.Fatalf("messages = %#v", got)
	}
}

type segmentedRunner struct{ events []Event }

func (r segmentedRunner) Run(_ context.Context, _ Request, emit func(Event)) error {
	for _, ev := range r.events {
		emit(ev)
	}
	return nil
}

func TestAssistantSegmentsPersistAtTheirActualPositions(t *testing.T) {
	root := t.TempDir()
	r := segmentedRunner{events: []Event{
		{Type: "delta", Text: "I will inspect."},
		{Type: "reasoning_start", Data: json.RawMessage(`{"id":"1"}`)},
		{Type: "reasoning_end", Text: "think", Data: json.RawMessage(`{"id":"1"}`)},
		{Type: "tool_start", Text: "command", Data: json.RawMessage(`{"id":"call","name":"command"}`)},
		{Type: "tool_end", Data: json.RawMessage(`{"id":"call","output":"ok"}`)},
		{Type: "delta", Text: "All done."},
	}}
	m, err := New(root, r)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := m.Create(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Submit(snap.ID, "turn", "go", ""); err != nil {
		t.Fatal(err)
	}
	waitBusy(t, m, false)
	entries, err := m.History(snap.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, entry := range entries {
		if entry.Type == "message" && entry.Role == "assistant" {
			seq = append(seq, entry.Text)
		} else if entry.Type == "reasoning_end" || entry.Type == "tool_start" || entry.Type == "tool_end" {
			seq = append(seq, entry.Type)
		}
	}
	want := []string{"I will inspect.", "reasoning_end", "tool_start", "tool_end", "All done."}
	if len(seq) != len(want) {
		t.Fatalf("events=%v", seq)
	}
	for i := range want {
		if seq[i] != want[i] {
			t.Fatalf("events=%v, want %v", seq, want)
		}
	}
}
