package session

import (
	"context"
	"testing"
	"time"
)

type interruptQueueRunner struct{ started chan string }

func (r *interruptQueueRunner) Run(ctx context.Context, req Request, _ func(Event)) error {
	r.started <- req.Prompt
	if req.Prompt == "first" {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func TestInterruptCancelsCurrentTurnAndLeavesQueue(t *testing.T) {
	r := &interruptQueueRunner{started: make(chan string, 2)}
	m, err := New(t.TempDir(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Submit(s.ID, "", "first", ""); err != nil {
		t.Fatal(err)
	}
	if got := <-r.started; got != "first" {
		t.Fatal(got)
	}
	if _, err = m.Submit(s.ID, "", "queued", "queue"); err != nil {
		t.Fatal(err)
	}
	if err = m.Cancel(s.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-r.started:
		if got != "queued" {
			t.Fatalf("next turn = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("queued turn did not start")
	}
	waitBusy(t, m, false)
	entries, err := m.History(s.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var canceled, completed bool
	for _, entry := range entries {
		if entry.Type == "turn_end" && entry.Text == "cancelled" {
			canceled = true
		}
		if entry.Type == "turn_end" && entry.Text == "completed" {
			completed = true
		}
	}
	if !canceled || !completed {
		t.Fatalf("canceled=%v completed=%v", canceled, completed)
	}
}
