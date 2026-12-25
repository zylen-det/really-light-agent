package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestErrorPathsBinaryE2E(t *testing.T) {
	bin := buildRLABinary(t)

	// Mock OpenAI-compatible server:
	// - model "no-such-model" -> 404 model not found
	// - model "fail-once": first request -> 402 quota error, second request -> 200 OK
	var mu sync.Mutex
	var failOnceRequests []string
	failOnceCount := 0
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model == "no-such-model" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"The model 'no-such-model' does not exist","type":"invalid_request_error"}}`))
			return
		}
		if body.Model == "fail-once" {
			mu.Lock()
			failOnceCount++
			n := failOnceCount
			rawMsgs, _ := json.Marshal(body.Messages)
			failOnceRequests = append(failOnceRequests, string(rawMsgs))
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = w.Write([]byte(`{"error":{"message":"quota exceeded"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"recovered-ok\"},\"finish_reason\":null}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		http.NotFound(w, r)
	}))
	defer llm.Close()

	stateDir := t.TempDir()
	workDir := t.TempDir()
	urlFile := filepath.Join(t.TempDir(), "daemon.url")
	token := "e2e-error-token"

	provJSON := fmt.Sprintf(`{"local":{"id":"local","name":"local","protocol":"openai-compatible","base_url":%q,"connected":true,"models":[{"id":"fail-once"}]}}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(stateDir, "providers.json"), []byte(provJSON), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	daemonCmd := exec.CommandContext(ctx, bin,
		"--state", stateDir,
		"--serve", "127.0.0.1:0",
		"--token", token,
		"--url-file", urlFile,
	)
	daemonCmd.Dir = workDir
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() {
		_ = daemonCmd.Process.Kill()
		_ = daemonCmd.Wait()
	}()

	var wsURL string
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(urlFile); err == nil {
			wsURL = strings.TrimSpace(string(b))
			if wsURL != "" {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if wsURL == "" {
		t.Fatalf("daemon did not write url file")
	}

	// 1. CLI no-provider / no-model: non-json prints human error to stderr and exits 1.
	t.Run("CLI_NoModel_Stderr", func(t *testing.T) {
		noProvState := t.TempDir()
		noProvURLFile := filepath.Join(t.TempDir(), "no-prov.url")
		noProvDaemon := exec.CommandContext(ctx, bin,
			"--state", noProvState,
			"--serve", "127.0.0.1:0",
			"--token", token,
			"--url-file", noProvURLFile,
		)
		noProvDaemon.Dir = workDir
		noProvDaemon.Env = append(os.Environ(), "HOME="+noProvState, "RLA_MODEL=")
		if err := noProvDaemon.Start(); err != nil {
			t.Fatalf("start no-prov daemon: %v", err)
		}
		defer func() {
			_ = noProvDaemon.Process.Kill()
			_ = noProvDaemon.Wait()
		}()
		var noProvURL string
		for dl := time.Now().Add(8 * time.Second); time.Now().Before(dl); {
			if b, err := os.ReadFile(noProvURLFile); err == nil {
				if s := strings.TrimSpace(string(b)); s != "" {
					noProvURL = s
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		if noProvURL == "" {
			t.Fatal("no-prov daemon did not write url file")
		}
		cmd := exec.CommandContext(ctx, bin, "--state", noProvState, "--connect", noProvURL, "--token", token, "hello")
		cmd.Env = append(os.Environ(), "HOME="+noProvState, "RLA_MODEL=")
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			t.Fatalf("expected non-zero exit when no model selected; stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "no model selected") || !strings.Contains(stderr.String(), "/connect") {
			t.Fatalf("expected human no-model error with /connect in stderr, got: %q", stderr.String())
		}
	})

	// 2. Bad --resume: single human line to stderr, no -32603 flood.
	t.Run("CLI_BadResume_OneLine", func(t *testing.T) {
		cmd := exec.CommandContext(ctx, bin, "--state", stateDir, "--connect", wsURL, "--token", token, "--resume", "no-such-session", "hello")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			t.Fatalf("expected non-zero exit for bad --resume")
		}
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		if len(lines) != 1 {
			t.Fatalf("expected 1 line on stderr for bad --resume, got %d:\n%s", len(lines), stderr.String())
		}
		if !strings.Contains(lines[0], "not found") || strings.Contains(lines[0], "-32603") {
			t.Fatalf("unexpected bad --resume message: %q", lines[0])
		}
	})

	// 3. Provider subcommand: --help, bogus exit nonzero, list shows status.
	t.Run("CLI_Provider_Help_Bogus_List", func(t *testing.T) {
		helpCmd := exec.CommandContext(ctx, bin, "provider", "--help")
		out, err := helpCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("provider --help failed: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "usage: rla provider") {
			t.Fatalf("provider --help missing usage: %s", out)
		}

		bogusCmd := exec.CommandContext(ctx, bin, "provider", "bogus")
		out, err = bogusCmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected provider bogus to exit nonzero, got output: %s", out)
		}
		if !strings.Contains(string(out), "unknown provider subcommand") {
			t.Fatalf("expected unknown subcommand error, got: %s", out)
		}

		listCmd := exec.CommandContext(ctx, bin, "--state", stateDir, "provider", "list", "--offline")
		out, err = listCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("provider list --offline failed: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "connected") {
			t.Fatalf("expected connection status in provider list, got: %s", out)
		}
	})

	// 4. ACP v2: bogus model error visible + missing key human message + S11 failed turn isolation.
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.CloseNow()

	callAndCollect := func(id int, method string, params any) (map[string]any, []map[string]any) {
		req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
		b, _ := json.Marshal(req)
		if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatalf("ws write %s: %v", method, err)
		}
		var updates []map[string]any
		for {
			_, msg, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("ws read %s: %v", method, err)
			}
			var env map[string]any
			if err := json.Unmarshal(msg, &env); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if env["method"] == "session/update" {
				if p, ok := env["params"].(map[string]any); ok {
					if u, ok := p["update"].(map[string]any); ok {
						updates = append(updates, u)
					}
				}
				continue
			}
			if int(env["id"].(float64)) == id {
				if res, ok := env["result"].(map[string]any); ok {
					return res, updates
				}
				return env, updates
			}
		}
	}

	readUntilIdle := func() []map[string]any {
		var updates []map[string]any
		for {
			_, msg, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("ws read update: %v", err)
			}
			var env map[string]any
			if err := json.Unmarshal(msg, &env); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if env["method"] != "session/update" {
				continue
			}
			p, _ := env["params"].(map[string]any)
			u, _ := p["update"].(map[string]any)
			if u != nil {
				updates = append(updates, u)
				if u["sessionUpdate"] == "state_update" && u["state"] == "idle" {
					return updates
				}
			}
		}
	}

	callAndCollect(1, "initialize", map[string]any{"protocolVersion": 2})

	t.Run("ACP_BogusModel_ErrorVisible", func(t *testing.T) {
		res, _ := callAndCollect(2, "session/new", map[string]any{"cwd": workDir, "model": "local/no-such-model"})
		sid := res["sessionId"].(string)
		callAndCollect(3, "session/prompt", map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "hi"}}})
		updates := readUntilIdle()
		var gotError, gotIdleErr bool
		for _, u := range updates {
			if u["sessionUpdate"] == "_rla/error" {
				gotError = true
				meta, _ := u["_meta"].(map[string]any)
				rlaMeta, _ := meta["rla"].(map[string]any)
				txt, _ := rlaMeta["text"].(string)
				if !strings.Contains(txt, "/model") {
					t.Fatalf("expected /model guidance in bogus model error, got %q", txt)
				}
			}
			if u["sessionUpdate"] == "state_update" && u["state"] == "idle" && u["stopReason"] == "error" {
				gotIdleErr = true
			}
		}
		if !gotError || !gotIdleErr {
			t.Fatalf("expected error update and idle stopReason=error, got updates=%v", updates)
		}
	})

	t.Run("ACP_MissingKey_NoStructDump", func(t *testing.T) {
		res, _ := callAndCollect(4, "session/new", map[string]any{"cwd": workDir, "model": "google/gemini-2.5-flash"})
		sid := res["sessionId"].(string)
		callAndCollect(5, "session/prompt", map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "hi"}}})
		updates := readUntilIdle()
		var errText string
		for _, u := range updates {
			if u["sessionUpdate"] == "_rla/error" {
				meta, _ := u["_meta"].(map[string]any)
				rlaMeta, _ := meta["rla"].(map[string]any)
				errText, _ = rlaMeta["text"].(string)
			}
		}
		if !strings.Contains(errText, "missing API key") || !strings.Contains(errText, "/connect") {
			t.Fatalf("expected human missing API key + /connect guidance, got %q", errText)
		}
		if strings.Contains(errText, "ClientConfig") || strings.Contains(errText, "0x") {
			t.Fatalf("raw Go struct dump leaked into error: %q", errText)
		}
	})

	t.Run("ACP_FailedTurn_DoesNotPolluteNext", func(t *testing.T) {
		res, _ := callAndCollect(6, "session/new", map[string]any{"cwd": workDir, "model": "local/fail-once"})
		sid := res["sessionId"].(string)
		callAndCollect(7, "session/prompt", map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "OLD_FAILED_QUESTION"}}})
		updates1 := readUntilIdle()
		if len(updates1) == 0 {
			t.Fatal("expected updates for failed turn")
		}
		callAndCollect(8, "session/prompt", map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "NEW_CLEAN_QUESTION"}}})
		_ = readUntilIdle()

		mu.Lock()
		defer mu.Unlock()
		if len(failOnceRequests) != 2 {
			t.Fatalf("expected 2 LLM requests, got %d", len(failOnceRequests))
		}
		if strings.Contains(failOnceRequests[1], "OLD_FAILED_QUESTION") {
			t.Fatalf("failed turn user message leaked into second turn request: %s", failOnceRequests[1])
		}
		if !strings.Contains(failOnceRequests[1], "NEW_CLEAN_QUESTION") {
			t.Fatalf("second turn request missing new prompt: %s", failOnceRequests[1])
		}
	})

	_ = net.ErrClosed
}

func TestVersionAndHelpCLIE2E(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "rla")
	build := exec.Command("go", "build", "-ldflags", "-X really-light-agent/internal/version.Version=v9.8.7-test", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build rla: %v\n%s", err, out)
	}

	for _, args := range [][]string{{"--version"}, {"version"}} {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(bin, args...)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("rla %v failed: %v\nstderr=%s", args, err, stderr.String())
		}
		if got := strings.TrimSpace(stdout.String()); got != "rla v9.8.7-test" {
			t.Fatalf("rla %v stdout = %q, want %q", args, got, "rla v9.8.7-test")
		}
		if stderr.Len() != 0 {
			t.Fatalf("rla %v unexpected stderr: %q", args, stderr.String())
		}
	}

	var helpOut, helpErr bytes.Buffer
	helpCmd := exec.Command(bin, "--help")
	helpCmd.Stdout = &helpOut
	helpCmd.Stderr = &helpErr
	if err := helpCmd.Run(); err != nil {
		t.Fatalf("rla --help failed: %v\nstderr=%s", err, helpErr.String())
	}
	if !strings.Contains(helpOut.String(), "Usage:") || !strings.Contains(helpOut.String(), "-version") {
		t.Fatalf("rla --help stdout missing usage/version: %q", helpOut.String())
	}
	if helpErr.Len() != 0 {
		t.Fatalf("rla --help wrote to stderr: %q", helpErr.String())
	}

	// Verify ACP initialize reports the injected version, not hardcoded 0.1.0.
	stdioCmd := exec.Command(bin, "--state", t.TempDir(), "--stdio")
	stdin, err := stdioCmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := stdioCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := stdioCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = stdioCmd.Process.Kill()
		_ = stdioCmd.Wait()
	}()
	_, _ = stdin.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":2}}` + "\n"))
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read initialize response: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("unmarshal initialize: %v (%s)", err, line)
	}
	info := resp["result"].(map[string]any)["info"].(map[string]any)
	if info["version"] != "v9.8.7-test" {
		t.Fatalf("ACP initialize info.version = %v, want v9.8.7-test", info["version"])
	}
}
