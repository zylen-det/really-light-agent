package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"really-light-agent/internal/session"
)

func procFDCount(t *testing.T, pid int) int {
	t.Helper()
	ents, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Fatalf("read /proc/%d/fd: %v", pid, err)
	}
	return len(ents)
}

func procRSSKB(t *testing.T, pid int) int {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatalf("read /proc/%d/status: %v", pid, err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				n, err := strconv.Atoi(fields[1])
				if err == nil {
					return n
				}
			}
		}
	}
	t.Fatalf("VmRSS not found in /proc/%d/status", pid)
	return 0
}

func startEchoOpenAIServer(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	count := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
		case "/v1/chat/completions":
			_, _ = io.ReadAll(r.Body)
			mu.Lock()
			count++
			n := count
			mu.Unlock()
			reply := fmt.Sprintf("reply-%d", n)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", reply)
			fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBinarySessionEvictionPlateauAndReloadE2E(t *testing.T) {
	bin := buildRLABinary(t)
	llm := startEchoOpenAIServer(t)

	stateDir := t.TempDir()
	homeDir := t.TempDir()
	workDir := t.TempDir()
	urlFile := filepath.Join(t.TempDir(), "daemon.url")
	token := "evict-e2e-token"

	provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"test-model"}]}}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(stateDir, "providers.json"), []byte(provJSON), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	daemonCmd := exec.CommandContext(ctx, bin,
		"--state", stateDir,
		"--serve", "127.0.0.1:0",
		"--url-file", urlFile,
		"--token", token,
	)
	daemonCmd.Env = append(os.Environ(), "HOME="+homeDir)
	daemonOut, err := daemonCmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := daemonCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = daemonCmd.Process.Kill()
		_ = daemonCmd.Wait()
	}()
	go func() { _, _ = io.Copy(io.Discard, daemonOut) }()

	var daemonURL string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(urlFile); err == nil && strings.TrimSpace(string(b)) != "" {
			daemonURL = strings.TrimSpace(string(b))
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if daemonURL == "" {
		t.Fatal("daemon did not write url-file in time")
	}

	pid := daemonCmd.Process.Pid
	baseFDs := procFDCount(t, pid)
	baseRSS := procRSSKB(t, pid)

	// Keep one subscribed active session across the entire eviction wave.
	activeClient, err := newRPCClient(ctx, daemonURL, token)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = activeClient.Disconnect(context.Background()) }()
	activeSnap, err := activeClient.Create(ctx, workDir, "local/test-model", "")
	if err != nil {
		t.Fatal(err)
	}
	activeEvents, err := activeClient.Subscribe(ctx, activeSnap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := activeClient.Prompt(ctx, activeSnap.ID, "active-init"); err != nil {
		t.Fatal(err)
	}
	waitEventType(t, activeEvents, "turn_end")

	// Create and prompt 100 sessions (>3x default bound 32), including 10 forks.
	// Use a short-lived client per session so its subscription closes when the
	// turn finishes, making the session eligible for LRU eviction.
	var sessionIDs []string
	var fdAt32, fdAt64, fdAt100 int
	var rssAt32, rssAt64, rssAt100 int

	for i := 0; i < 100; i++ {
		c, err := newRPCClient(ctx, daemonURL, token)
		if err != nil {
			t.Fatalf("newRPCClient(%d): %v", i, err)
		}
		var id string
		if i > 0 && i%10 == 0 {
			forked, err := c.Session(ctx, sessionIDs[i-1], "fork", "")
			if err != nil {
				_ = c.Disconnect(context.Background())
				t.Fatalf("Fork(%d): %v", i, err)
			}
			id = forked.ID
		} else {
			created, err := c.Create(ctx, workDir, "local/test-model", "")
			if err != nil {
				_ = c.Disconnect(context.Background())
				t.Fatalf("Create(%d): %v", i, err)
			}
			id = created.ID
		}
		evCh, err := c.Subscribe(ctx, id, 0)
		if err != nil {
			_ = c.Disconnect(context.Background())
			t.Fatalf("Subscribe(%d): %v", i, err)
		}
		if err := c.Prompt(ctx, id, fmt.Sprintf("prompt-%d", i)); err != nil {
			_ = c.Disconnect(context.Background())
			t.Fatalf("Prompt(%d): %v", i, err)
		}
		waitEventType(t, evCh, "turn_end")
		_ = c.Disconnect(context.Background())
		sessionIDs = append(sessionIDs, id)

		// Give the daemon's disconnect handler a moment to run unsubscribe+eviction
		// before sampling FD/RSS at checkpoints.
		switch i + 1 {
		case 32:
			time.Sleep(50 * time.Millisecond)
			fdAt32 = procFDCount(t, pid)
			rssAt32 = procRSSKB(t, pid)
		case 64:
			time.Sleep(50 * time.Millisecond)
			fdAt64 = procFDCount(t, pid)
			rssAt64 = procRSSKB(t, pid)
		case 100:
			time.Sleep(50 * time.Millisecond)
			fdAt100 = procFDCount(t, pid)
			rssAt100 = procRSSKB(t, pid)
		}
	}

	t.Logf("FD plateau: base=%d @32=%d @64=%d @100=%d", baseFDs, fdAt32, fdAt64, fdAt100)
	t.Logf("RSS plateau (KB): base=%d @32=%d @64=%d @100=%d", baseRSS, rssAt32, rssAt64, rssAt100)

	// FD count must plateau near base + ~32 (definitely well below 100).
	if fdAt100 > fdAt32+15 {
		t.Fatalf("FDs grew linearly instead of plateauing: @32=%d @64=%d @100=%d", fdAt32, fdAt64, fdAt100)
	}
	if fdAt100 > baseFDs+45 {
		t.Fatalf("FDs at 100 sessions (%d) exceeded expected bound from base (%d)", fdAt100, baseFDs)
	}

	client, err := newRPCClient(ctx, daemonURL, token)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()

	// All 101 sessions (1 active + 100 created/forked) remain listable.
	listed, err := client.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 101 {
		t.Fatalf("ListSessions len = %d, want 101", len(listed))
	}

	// Reopen and prompt an evicted session (sessionIDs[0]); history intact + answer returned.
	ev0, err := client.Subscribe(ctx, sessionIDs[0], 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Prompt(ctx, sessionIDs[0], "after-evict"); err != nil {
		t.Fatal(err)
	}
	waitEventType(t, ev0, "turn_end")
	hist0, err := client.HistoryBefore(ctx, sessionIDs[0], 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawInitial, sawAfter bool
	for _, ent := range hist0 {
		if ent.Text == "prompt-0" {
			sawInitial = true
		}
		if ent.Text == "after-evict" {
			sawAfter = true
		}
	}
	if !sawInitial || !sawAfter {
		t.Fatalf("evicted session %s history incomplete: sawInitial=%v sawAfter=%v", sessionIDs[0], sawInitial, sawAfter)
	}

	// Fork from an evicted session (sessionIDs[1]) works and preserves source history.
	forkedEvicted, err := client.Session(ctx, sessionIDs[1], "fork", "")
	if err != nil {
		t.Fatalf("Fork from evicted session failed: %v", err)
	}
	histFork, err := client.HistoryBefore(ctx, forkedEvicted.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawSrcPrompt bool
	for _, ent := range histFork {
		if ent.Text == "prompt-1" {
			sawSrcPrompt = true
		}
	}
	if !sawSrcPrompt {
		t.Fatalf("fork from evicted session missing source prompt-1")
	}

	// Active subscribed session was unaffected and can still run turns.
	if err := activeClient.Prompt(ctx, activeSnap.ID, "active-after-wave"); err != nil {
		t.Fatalf("active session prompt failed: %v", err)
	}
	waitEventType(t, activeEvents, "turn_end")
}

func waitEventType(t *testing.T, ch <-chan session.Event, want string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("event channel closed before %q", want)
			}
			if ev.Type == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for event %q", want)
		}
	}
}
