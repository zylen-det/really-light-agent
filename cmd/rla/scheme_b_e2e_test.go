package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/session"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRLAProtocolVersionMismatchAndModeIsolationE2E(t *testing.T) {
	mgr, err := session.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	h := acp.NewHandler(mgr, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	addrCh := make(chan string, 1)
	go func() {
		_ = acp.ListenAndServeReady(ctx, "127.0.0.1:0", h, acp.Auth{}, func(addr string) {
			addrCh <- addr
		})
	}()
	wsURL := "ws://" + <-addrCh

	// 1. Unsupported protocolVersion -> clear -32022 error with supported versions.
	for _, badParams := range []any{
		map[string]any{"protocolVersion": 99},
		map[string]any{"protocolVersion": 0},
		map[string]any{},
	} {
		c, err := acp.DialWebSocket(ctx, wsURL, "")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = c.Serve(ctx) }()
		_, err = c.Call(ctx, "rla/initialize", badParams)
		_ = c.Close()
		var rpcErr *acp.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32022 || !strings.Contains(rpcErr.Message, "unsupported rla protocol version") {
			t.Fatalf("expected -32022 unsupported rla protocol version for %#v, got %v", badParams, err)
		}
	}

	// 2. Uninitialized session call -> clear InvalidRequest error.
	cUninit, err := acp.DialWebSocket(ctx, wsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = cUninit.Serve(ctx) }()
	_, err = cUninit.Call(ctx, "rla/session/list", map[string]any{})
	_ = cUninit.Close()
	var rpcErr *acp.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != acp.InvalidRequest {
		t.Fatalf("expected InvalidRequest before initialize, got %v", err)
	}

	// 3. Cross-mode isolation: rla/initialize rejects subsequent ACP initialize and vice versa.
	cRLA, err := acp.DialWebSocket(ctx, wsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = cRLA.Serve(ctx) }()
	if _, err := cRLA.Call(ctx, "rla/initialize", map[string]any{"protocolVersion": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cRLA.Call(ctx, "initialize", map[string]any{"protocolVersion": 2}); !errors.As(err, &rpcErr) || rpcErr.Code != acp.InvalidRequest {
		t.Fatalf("expected InvalidRequest for ACP initialize on RLA conn, got %v", err)
	}
	_ = cRLA.Close()
}

func TestConcurrentTUIWebUICLISameSessionConvergeE2E(t *testing.T) {
	// Mock OpenAI-compatible SSE server returning a deterministic reply.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"hello "},"finish_reason":null}]}`,
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"scheme-b"},"finish_reason":null}]}`,
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "%s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	bin := buildRLABinary(t)
	stateDir := t.TempDir()
	workDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Configure mock provider via isolated offline CLI before starting the daemon.
	addCmd := exec.CommandContext(ctx, bin, "--state", stateDir, "provider", "add", "--offline",
		"--id", "mockb", "--protocol", "openai-compatible", "--base-url", srv.URL, "--key-stdin", "--model", "mock-model")
	addCmd.Stdin = strings.NewReader("sk-mockb\n")
	if out, err := addCmd.CombinedOutput(); err != nil {
		t.Fatalf("provider add failed: %v\n%s", err, out)
	}

	// Start isolated daemon.
	urlFile := filepath.Join(t.TempDir(), "daemon.url")
	daemonCmd := exec.CommandContext(ctx, bin, "--serve", "127.0.0.1:0", "--state", stateDir, "--url-file", urlFile)
	if err := daemonCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = daemonCmd.Process.Kill()
		_ = daemonCmd.Wait()
	}()
	var wsURL string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(urlFile); err == nil {
			if u := strings.TrimSpace(string(b)); strings.HasPrefix(u, "ws://") {
				wsURL = u
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if wsURL == "" {
		t.Fatal("timed out waiting for isolated daemon url-file")
	}

	// Client 1: TUI rpcClient creating and subscribing to the session.
	tuiClient, err := newRPCClient(ctx, wsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tuiClient.Disconnect(ctx)

	snap, err := tuiClient.Create(ctx, workDir, "mockb/mock-model", "")
	if err != nil {
		t.Fatal(err)
	}
	_, _, tuiCh, err := tuiClient.SubscribeWindow(ctx, snap.ID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}

	// Client 2: WebUI-protocol raw WS client subscribing via rla/initialize + rla/session/subscribe.
	wsConn, err := acp.DialWebSocket(ctx, wsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer wsConn.Close()
	var webMu sync.Mutex
	var webEvents []session.Event
	webDone := make(chan struct{}, 1)
	wsConn.SetHandler(acp.HandlerFunc(func(_ context.Context, r acp.Request) (any, error) {
		if r.Method == "rla/session/event" {
			var ev session.Event
			if json.Unmarshal(r.Params, &ev) == nil && ev.SessionID == snap.ID {
				webMu.Lock()
				webEvents = append(webEvents, ev)
				webMu.Unlock()
				if ev.Type == "turn_end" {
					select {
					case webDone <- struct{}{}:
					default:
					}
				}
			}
		}
		return nil, nil
	}))
	go func() { _ = wsConn.Serve(ctx) }()
	if _, err := wsConn.Call(ctx, "rla/initialize", map[string]any{"protocolVersion": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := wsConn.Call(ctx, "rla/session/subscribe", map[string]any{"sessionId": snap.ID, "limit": 80}); err != nil {
		t.Fatal(err)
	}

	// Client 3: CLI --json running on the same session.
	cliCmd := exec.CommandContext(ctx, bin, "--state", stateDir, "--connect", wsURL, "--resume", snap.ID, "--json", "say hi")
	cliOut, err := cliCmd.Output()
	if err != nil {
		t.Fatalf("cli --json failed: %v", err)
	}
	var cliText strings.Builder
	scanner := bufio.NewScanner(strings.NewReader(string(cliOut)))
	for scanner.Scan() {
		var ev session.Event
		if json.Unmarshal(scanner.Bytes(), &ev) == nil && ev.Type == "delta" {
			cliText.WriteString(ev.Text)
		}
	}

	// Wait for TUI and WebUI streams to observe turn_end and converge.
	var tuiText strings.Builder
	tuiTimer := time.NewTimer(5 * time.Second)
	defer tuiTimer.Stop()
tuiLoop:
	for {
		select {
		case ev, ok := <-tuiCh:
			if !ok {
				break tuiLoop
			}
			if ev.Type == "delta" {
				tuiText.WriteString(ev.Text)
			}
			if ev.Type == "turn_end" {
				break tuiLoop
			}
		case <-tuiTimer.C:
			t.Fatal("timed out waiting for TUI turn_end")
		}
	}

	select {
	case <-webDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WebUI turn_end")
	}

	webMu.Lock()
	var webText strings.Builder
	for _, ev := range webEvents {
		if ev.Type == "delta" {
			webText.WriteString(ev.Text)
		}
	}
	webMu.Unlock()

	const want = "hello scheme-b"
	if cliText.String() != want || tuiText.String() != want || webText.String() != want {
		t.Fatalf("divergence across frontends: cli=%q tui=%q web=%q want=%q",
			cliText.String(), tuiText.String(), webText.String(), want)
	}
}
