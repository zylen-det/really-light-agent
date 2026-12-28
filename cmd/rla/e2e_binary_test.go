package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func buildRLABinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "rla")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build rla failed: %v\n%s", err, out)
	}
	return bin
}

func startMockOpenAIServer(t *testing.T) (*httptest.Server, *[][]byte) {
	t.Helper()
	var mu sync.Mutex
	var requests [][]byte
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			requests = append(requests, body)
			step++
			curStep := step
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			if curStep == 1 {
				fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"write\",\"arguments\":\"{\\\"path\\\":\\\"hello.txt\\\",\\\"content\\\":\\\"from-e2e\\\"}\"}}]},\"finish_reason\":null}]}\n\n")
				fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			reply := fmt.Sprintf("step-%d-ok", curStep)
			fmt.Fprintf(w, "data: {\"id\":\"2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", reply)
			fmt.Fprint(w, "data: {\"id\":\"2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func TestBinaryServeConnectToolAndResumeE2E(t *testing.T) {
	bin := buildRLABinary(t)
	llm, requests := startMockOpenAIServer(t)

	stateDir := t.TempDir()
	workDir := t.TempDir()
	urlFile := filepath.Join(t.TempDir(), "daemon.url")
	token := "e2e-secret-token"

	// Seed a connected provider in stateDir using real catalog format.
	provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"test-model"}]}}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(stateDir, "providers.json"), []byte(provJSON), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	daemonCmd := exec.CommandContext(ctx, bin,
		"--state", stateDir,
		"--serve", "127.0.0.1:0",
		"--url-file", urlFile,
		"--token", token,
	)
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

	// 1. Run non-interactive prompt via real binary --connect, triggering write tool.
	run1 := exec.CommandContext(ctx, bin,
		"--connect", daemonURL,
		"--token", token,
		"--model", "local/test-model",
		"--json",
		"create hello.txt",
	)
	run1.Dir = workDir
	out1, err := run1.CombinedOutput()
	if err != nil {
		t.Fatalf("rla run1 failed: %v\n%s", err, out1)
	}
	if !strings.Contains(string(out1), "step-2-ok") {
		t.Fatalf("run1 output missing final response:\n%s", out1)
	}
	gotFile, err := os.ReadFile(filepath.Join(workDir, "hello.txt"))
	if err != nil || string(gotFile) != "from-e2e" {
		t.Fatalf("hello.txt = %q, err=%v", string(gotFile), err)
	}

	// Extract session ID from RPC list so we can test --resume and default model.
	rpc, err := newRPCClient(ctx, daemonURL, token)
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.Disconnect(ctx)
	sessions, err := rpc.ListSessions(ctx)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions=%+v err=%v", sessions, err)
	}
	sid := sessions[0].ID

	// Verify permission mode RPC works and rejects invalid mode.
	if err := rpc.call(ctx, "rla/session/set-permission-mode", map[string]string{"sessionId": sid, "mode": "ask"}, nil); err != nil {
		t.Fatalf("set-permission-mode(ask): %v", err)
	}
	if err := rpc.call(ctx, "rla/session/set-permission-mode", map[string]string{"sessionId": sid, "mode": "invalid-mode"}, nil); err == nil {
		t.Fatal("expected invalid permission mode to fail")
	}

	// 2. Resume the same session via real binary --resume.
	run2 := exec.CommandContext(ctx, bin,
		"--connect", daemonURL,
		"--token", token,
		"--resume", sid,
		"--json",
		"follow up",
	)
	run2.Dir = workDir
	out2, err := run2.CombinedOutput()
	if err != nil {
		t.Fatalf("rla run2 failed: %v\n%s", err, out2)
	}
	if !strings.Contains(string(out2), "step-3-ok") {
		t.Fatalf("run2 output missing resumed response:\n%s", out2)
	}
	if len(*requests) < 3 || !strings.Contains(string((*requests)[2]), "create hello.txt") {
		t.Fatalf("resumed request did not include prior conversation history")
	}

	// 3. New session without --model should reuse the last saved model.
	created, err := rpc.Create(ctx, workDir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if created.Model != "local/test-model" {
		t.Fatalf("default model = %q, want local/test-model", created.Model)
	}
}

func TestBinaryStdioACPE2E(t *testing.T) {
	bin := buildRLABinary(t)
	stateDir := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "--state", stateDir, "--stdio")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	send := func(id int, method string, params any) {
		msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			msg["params"] = params
		}
		b, _ := json.Marshal(msg)
		_, _ = stdin.Write(append(b, '\n'))
	}

	scanner := bufio.NewScanner(stdout)
	readResp := func(wantID int) map[string]any {
		for scanner.Scan() {
			var msg map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
				t.Fatalf("invalid jsonrpc line: %v (%s)", err, scanner.Text())
			}
			if id, ok := msg["id"].(float64); ok && int(id) == wantID {
				if msg["error"] != nil {
					t.Fatalf("rpc error for id=%d: %v", wantID, msg["error"])
				}
				return msg
			}
		}
		t.Fatalf("eof waiting for response id=%d (err=%v)", wantID, scanner.Err())
		return nil
	}

	send(1, "initialize", map[string]any{"protocolVersion": 2})
	readResp(1)

	send(2, "session/new", map[string]any{"cwd": t.TempDir()})
	r2 := readResp(2)
	res2 := r2["result"].(map[string]any)
	sid, _ := res2["sessionId"].(string)
	if sid == "" {
		t.Fatalf("missing sessionId in %v", res2)
	}

	send(3, "session/list", map[string]any{})
	r3 := readResp(3)
	sessions := r3["result"].(map[string]any)["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %v", sessions)
	}
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func cleanupSpawnedDaemon(t *testing.T, stateDir string) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		return
	}
	t.Cleanup(func() {
		_ = exec.Command("pkill", "-TERM", "-f", stateDir).Run()
	})
}

func seedLocalProvider(t *testing.T, stateDir, baseURL string) {
	t.Helper()
	provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"test-model"}]}}`, baseURL)
	if err := os.WriteFile(filepath.Join(stateDir, "providers.json"), []byte(provJSON), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBinaryURLFlagE2E(t *testing.T) {
	bin := buildRLABinary(t)
	llm, _ := startMockOpenAIServer(t)

	state1 := t.TempDir()
	work1 := t.TempDir()
	cleanupSpawnedDaemon(t, state1)
	seedLocalProvider(t, state1, llm.URL+"/v1")

	url1 := "ws://" + freeLocalAddr(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Custom --url auto-spawns daemon on that exact port and client works.
	cmd1 := exec.CommandContext(ctx, bin,
		"--state", state1,
		"--url", url1,
		"--model", "local/test-model",
		"--json",
		"create hello.txt",
	)
	cmd1.Dir = work1
	if out, err := cmd1.CombinedOutput(); err != nil {
		t.Fatalf("first --url run failed: %v\n%s", err, out)
	}
	gotFile, err := os.ReadFile(filepath.Join(work1, "hello.txt"))
	if err != nil || string(gotFile) != "from-e2e" {
		t.Fatalf("hello.txt = %q, err=%v", string(gotFile), err)
	}
	if _, err := os.Stat(filepath.Join(state1, "daemon.token")); !os.IsNotExist(err) {
		t.Fatalf("expected no daemon.token without --token, got err=%v", err)
	}

	// 2. Second invocation with RLA_URL reuses the same daemon.
	cmd2 := exec.CommandContext(ctx, bin,
		"--state", state1,
		"--model", "local/test-model",
		"--json",
		"second run",
	)
	cmd2.Dir = work1
	cmd2.Env = append(os.Environ(), "RLA_URL="+url1)
	if out, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("second RLA_URL run failed: %v\n%s", err, out)
	}
	rpc1, err := newRPCClient(ctx, url1, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rpc1.Disconnect(ctx)
	sessions1, err := rpc1.ListSessions(ctx)
	if err != nil || len(sessions1) != 2 {
		t.Fatalf("expected 2 sessions on reused daemon, got %+v (err=%v)", sessions1, err)
	}

	// 3. Precedence: --url beats RLA_URL; --connect beats --url.
	cmdFlagWins := exec.CommandContext(ctx, bin,
		"--state", state1,
		"--url", url1,
		"--model", "local/test-model",
		"--json",
		"flag wins",
	)
	cmdFlagWins.Dir = work1
	cmdFlagWins.Env = append(os.Environ(), "RLA_URL=http://127.0.0.1:1")
	if out, err := cmdFlagWins.CombinedOutput(); err != nil {
		t.Fatalf("--url should override RLA_URL: %v\n%s", err, out)
	}

	cmdConnectWins := exec.CommandContext(ctx, bin,
		"--url", "http://127.0.0.1:1",
		"--connect", url1,
		"--model", "local/test-model",
		"--json",
		"connect wins",
	)
	cmdConnectWins.Dir = work1
	if out, err := cmdConnectWins.CombinedOutput(); err != nil {
		t.Fatalf("--connect should override --url: %v\n%s", err, out)
	}

	// 4. Multiple --state dirs with different --url run separate daemons.
	state2 := t.TempDir()
	work2 := t.TempDir()
	cleanupSpawnedDaemon(t, state2)
	seedLocalProvider(t, state2, llm.URL+"/v1")
	url2 := "ws://" + freeLocalAddr(t)

	cmdState2 := exec.CommandContext(ctx, bin,
		"--state", state2,
		"--url", url2,
		"--model", "local/test-model",
		"--json",
		"separate daemon",
	)
	cmdState2.Dir = work2
	if out, err := cmdState2.CombinedOutput(); err != nil {
		t.Fatalf("second state/url run failed: %v\n%s", err, out)
	}
	rpc2, err := newRPCClient(ctx, url2, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rpc2.Disconnect(ctx)
	sessions2, err := rpc2.ListSessions(ctx)
	if err != nil || len(sessions2) != 1 {
		t.Fatalf("expected 1 session on second daemon, got %+v (err=%v)", sessions2, err)
	}

	// 5. Bare --serve uses --url.
	serveURL := "ws://" + freeLocalAddr(t)
	urlFile := filepath.Join(t.TempDir(), "serve.url")
	serveCmd := exec.CommandContext(ctx, bin, "--state", t.TempDir(), "--url", serveURL, "--url-file", urlFile, "--serve")
	if err := serveCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = serveCmd.Process.Kill()
		_ = serveCmd.Wait()
	}()
	var boundURL string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(urlFile); err == nil && strings.TrimSpace(string(b)) != "" {
			boundURL = strings.TrimSpace(string(b))
			break
		}
	}
	if boundURL != serveURL {
		t.Fatalf("bare --serve bound to %q, want %q", boundURL, serveURL)
	}

	// 6. Clear errors on auth mismatch, non-rla collision, and invalid URL.
	authURL := "ws://" + freeLocalAddr(t)
	authServeCmd := exec.CommandContext(ctx, bin, "--state", t.TempDir(), "--url", authURL, "--token", "secret", "--serve")
	if err := authServeCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = authServeCmd.Process.Kill()
		_ = authServeCmd.Wait()
	}()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if c, err := net.DialTimeout("tcp", strings.TrimPrefix(authURL, "ws://"), 50*time.Millisecond); err == nil {
			_ = c.Close()
			break
		}
	}
	authErrCmd := exec.CommandContext(ctx, bin, "--state", state2, "--url", authURL, "hi")
	if out, err := authErrCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "rejected authentication") {
		t.Fatalf("expected auth error, got err=%v\n%s", err, out)
	}

	nonRLASrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer nonRLASrv.Close()
	collisionURL := "ws://" + strings.TrimPrefix(nonRLASrv.URL, "http://")
	colErrCmd := exec.CommandContext(ctx, bin, "--state", t.TempDir(), "--url", collisionURL, "hi")
	if out, err := colErrCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "non-rla process") {
		t.Fatalf("expected collision error, got err=%v\n%s", err, out)
	}

	badURLCmd := exec.CommandContext(ctx, bin, "--state", t.TempDir(), "--url", "http://127.0.0.1:9999", "hi")
	if out, err := badURLCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "invalid daemon URL") {
		t.Fatalf("expected invalid URL error, got err=%v\n%s", err, out)
	}
}

func TestBinaryAutoSpawnWebUISharingE2E(t *testing.T) {
	bin := buildRLABinary(t)
	llm, _ := startMockOpenAIServer(t)

	state := t.TempDir()
	work := t.TempDir()
	cleanupSpawnedDaemon(t, state)
	seedLocalProvider(t, state, llm.URL+"/v1")

	daemonURL := "ws://" + freeLocalAddr(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Auto-spawn daemon via normal rla invocation without --token.
	cmd := exec.CommandContext(ctx, bin,
		"--state", state,
		"--url", daemonURL,
		"--model", "local/test-model",
		"--json",
		"create hello.txt",
	)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("auto-spawn run failed: %v\n%s", err, out)
	}

	// Simulate a browser Web UI client: no Authorization header, separate Origin.
	ws, resp, err := websocket.Dial(ctx, daemonURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://127.0.0.1:5173"}},
	})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("Web UI websocket dial failed (status=%d): %v", status, err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	call := func(id int, method string, params any) map[string]any {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		})
		if err := ws.Write(ctx, websocket.MessageText, payload); err != nil {
			t.Fatalf("write %s: %v", method, err)
		}
		for {
			_, msg, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("read %s: %v", method, err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(msg, &decoded); err != nil {
				t.Fatalf("unmarshal %s: %v", method, err)
			}
			if intFromAny(decoded["id"]) != id {
				continue
			}
			if decoded["error"] != nil {
				t.Fatalf("%s returned error: %v", method, decoded["error"])
			}
			res, _ := decoded["result"].(map[string]any)
			return res
		}
	}

	initRes := call(1, "initialize", map[string]any{
		"protocolVersion": 2,
		"info":            map[string]any{"name": "rla-webui", "version": "0.1.0"},
	})
	if intFromAny(initRes["protocolVersion"]) != 2 {
		t.Fatalf("unexpected initialize result: %+v", initRes)
	}

	listRes := call(2, "session/list", map[string]any{})
	sessions, _ := listRes["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 shared session from auto-spawned daemon, got %+v", listRes)
	}
	first, _ := sessions[0].(map[string]any)
	sid, _ := first["sessionId"].(string)
	cwd, _ := first["cwd"].(string)
	if sid == "" || cwd == "" {
		t.Fatalf("missing sessionId/cwd in %+v", first)
	}

	_ = call(3, "session/load", map[string]any{
		"sessionId":  sid,
		"cwd":        cwd,
		"replayFrom": map[string]any{"type": "start"},
	})
}

func intFromAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func TestBinaryCommandOutputCapE2E(t *testing.T) {
	bin := buildRLABinary(t)

	var mu sync.Mutex
	var requests [][]byte
	step := 0
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			requests = append(requests, body)
			step++
			curStep := step
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			if curStep == 1 {
				fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_cmd\",\"type\":\"function\",\"function\":{\"name\":\"command\",\"arguments\":\"{\\\"command\\\":\\\"awk '{print FILENAME \\\\\\\":\\\\\\\" NR \\\\\\\":\\\\\\\" $0}' corpus/*.txt\\\"}\"}}]},\"finish_reason\":null}]}\n\n")
				fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			fmt.Fprint(w, "data: {\"id\":\"2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"capped-ok\"},\"finish_reason\":null}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer llm.Close()

	stateDir := t.TempDir()
	workDir := t.TempDir()
	urlFile := filepath.Join(t.TempDir(), "daemon.url")
	token := "e2e-cap-token"

	corpus := filepath.Join(workDir, "corpus")
	if err := os.MkdirAll(corpus, 0700); err != nil {
		t.Fatal(err)
	}
	line := "MATCH_TOKEN_" + strings.Repeat("x", 90) + "\n"
	chunk := strings.Repeat(line, 1000)
	for i := range 30 {
		if err := os.WriteFile(filepath.Join(corpus, fmt.Sprintf("f%02d.txt", i)), []byte(chunk), 0600); err != nil {
			t.Fatal(err)
		}
	}

	provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"test-model"}]}}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(stateDir, "providers.json"), []byte(provJSON), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	daemonCmd := exec.CommandContext(ctx, bin,
		"--state", stateDir,
		"--serve", "127.0.0.1:0",
		"--url-file", urlFile,
		"--token", token,
	)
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

	run := exec.CommandContext(ctx, bin,
		"--connect", daemonURL,
		"--token", token,
		"--model", "local/test-model",
		"--json",
		"search corpus",
	)
	run.Dir = workDir
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("rla run failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "capped-ok") {
		t.Fatalf("output missing final response:\n%s", out)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("expected >= 2 LLM requests, got %d", len(requests))
	}
	secondReq := string(requests[1])
	if !strings.Contains(secondReq, "output exceeded 1048576-byte cap") || !strings.Contains(secondReq, "Narrow the command") {
		t.Fatalf("second LLM request missing truncation notice: %.500s", secondReq)
	}

	logs, err := filepath.Glob(filepath.Join(workDir, ".rla-outputs", "command-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 command log file, got %v", logs)
	}
	info, err := os.Stat(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > 1<<20 {
		t.Fatalf("command log size=%d exceeds 1 MiB cap", info.Size())
	}
}

func TestBinaryCommandMissingSearchToolHintE2E(t *testing.T) {
	bin := buildRLABinary(t)

	runCase := func(t *testing.T, customPath string, cmdArg string) string {
		t.Helper()
		var mu sync.Mutex
		var requests [][]byte
		step := 0
		llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"test-model"}]}`))
			case "/v1/chat/completions":
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				requests = append(requests, body)
				step++
				curStep := step
				mu.Unlock()

				w.Header().Set("Content-Type", "text/event-stream")
				if curStep == 1 {
					toolInput, _ := json.Marshal(map[string]any{"command": cmdArg})
					fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"command\",\"arguments\":%q}}]},\"finish_reason\":null}]}\n\n", string(toolInput))
					fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
					fmt.Fprint(w, "data: [DONE]\n\n")
					return
				}
				fmt.Fprint(w, "data: {\"id\":\"2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done-ok\"},\"finish_reason\":null}]}\n\n")
				fmt.Fprint(w, "data: {\"id\":\"2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			default:
				http.NotFound(w, r)
			}
		}))
		defer llm.Close()

		stateDir := t.TempDir()
		workDir := t.TempDir()
		urlFile := filepath.Join(t.TempDir(), "daemon.url")
		token := "e2e-hint-token"
		provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"test-model"}]}}`, llm.URL+"/v1")
		if err := os.WriteFile(filepath.Join(stateDir, "providers.json"), []byte(provJSON), 0600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		daemonCmd := exec.CommandContext(ctx, bin,
			"--state", stateDir,
			"--serve", "127.0.0.1:0",
			"--url-file", urlFile,
			"--token", token,
		)
		if customPath != "" {
			var env []string
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "PATH=") {
					env = append(env, kv)
				}
			}
			daemonCmd.Env = append(env, "PATH="+customPath)
		}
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

		run := exec.CommandContext(ctx, bin,
			"--connect", daemonURL,
			"--token", token,
			"--model", "local/test-model",
			"--json",
			"run search",
		)
		run.Dir = workDir
		out, err := run.CombinedOutput()
		if err != nil {
			t.Fatalf("rla run failed: %v\n%s", err, out)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(requests) < 2 {
			t.Fatalf("expected >= 2 LLM requests, got %d", len(requests))
		}
		return string(requests[1])
	}

	t.Run("missing_rg_and_fd_emits_hint", func(t *testing.T) {
		restricted := t.TempDir()
		for _, name := range []string{"sh", "head", "echo", "grep"} {
			src, err := exec.LookPath(name)
			if err != nil {
				t.Fatalf("LookPath(%q): %v", name, err)
			}
			if err := os.Symlink(src, filepath.Join(restricted, name)); err != nil {
				t.Fatal(err)
			}
		}
		secondReq := runCase(t, restricted, "rg hello .; fd bar")
		if !strings.Contains(secondReq, "grep -RIn --exclude-dir=.git") ||
			!strings.Contains(secondReq, "find . -path ./.git -prune -o -name") {
			t.Fatalf("expected fallback hint in tool result sent to model, got: %.600s", secondReq)
		}
	})

	t.Run("present_rg_no_hint", func(t *testing.T) {
		if _, err := exec.LookPath("rg"); err != nil {
			t.Skip("rg not installed in PATH")
		}
		secondReq := runCase(t, "", "rg definitely_missing_pattern_xyz .")
		if strings.Contains(secondReq, "[hint:") {
			t.Fatalf("unexpected fallback hint when rg is present: %.600s", secondReq)
		}
	})
}
