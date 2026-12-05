package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"really-light-agent/internal/acp"
	"really-light-agent/internal/session"
)

func TestHistoryPagingRPCAndRecentSubscription(t *testing.T) {
	m, err := session.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Submit(s.ID, "", "hello", ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		current, err := m.Get(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !current.Active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("turn did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	server := httptest.NewServer(acp.NewServer(acp.NewHandler(m, nil), acp.Auth{}))
	defer server.Close()
	x, err := newRPCClient(context.Background(), "ws"+strings.TrimPrefix(server.URL, "http"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer x.Disconnect(context.Background())
	before, err := x.HistoryBefore(context.Background(), s.ID, 2, 200)
	if err != nil || len(before) != 1 || before[0].Text != "hello" {
		t.Fatalf("before=%+v err=%v", before, err)
	}
	after, err := x.HistoryAfter(context.Background(), s.ID, 1, 200)
	if err != nil || len(after) != 1 || after[0].Type != "turn_end" {
		t.Fatalf("after=%+v err=%v", after, err)
	}
	for i := 2; i <= 110; i++ {
		if _, err = m.Submit(s.ID, "", fmt.Sprintf("message %d", i), ""); err != nil {
			t.Fatal(err)
		}
		for {
			current, e := m.Get(s.ID)
			if e != nil {
				t.Fatal(e)
			}
			if !current.Active {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	stream, err := x.SubscribeRecent(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	for want := uint64(21); want <= 220; want++ {
		select {
		case event, ok := <-stream:
			if !ok || event.Seq != want {
				t.Fatalf("replay want %d: %+v (open=%v)", want, event, ok)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing replay event %d", want)
		}
	}
}
