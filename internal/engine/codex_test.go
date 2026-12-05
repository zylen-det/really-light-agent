package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
	codexauth "github.com/joeychilson/openresponses/codex"
	"really-light-agent/internal/session"
)

type codexRoundTripFunc func(*http.Request) (*http.Response, error)

func (f codexRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCodexRefreshHelper(t *testing.T) {
	if os.Getenv("RLA_TEST_CODEX_REFRESH_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(sc.Bytes(), &m)
		switch m.Method {
		case "initialize":
			fmt.Printf(`{"id":%s,"result":{}}`+"\n", m.ID)
		case "account/read":
			if !bytes.Contains(m.Params, []byte(`"refreshToken":true`)) {
				os.Exit(4)
			}
			if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json"), []byte(`{"tokens":{"access_token":"fake-fresh","account_id":"fake-account"}}`), 0600); err != nil {
				os.Exit(5)
			}
			fmt.Printf(`{"id":%s,"result":{}}`+"\n", m.ID)
		}
	}
	os.Exit(0)
}

func TestCodexRefreshUsesCLI(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=TestCodexRefreshHelper\n", exe)
	if err = os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	expired := "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1}`)) + ".signature"
	b, _ := json.Marshal(map[string]any{"tokens": map[string]string{"access_token": expired, "account_id": "fake-account"}})
	if err = os.WriteFile(filepath.Join(dir, "auth.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("RLA_TEST_CODEX_REFRESH_HELPER", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	creds, err := codexCredentials(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if creds.AccessToken != "fake-fresh" {
		t.Fatal("CLI refresh result not used")
	}
}
func TestCodexHTTPRewritesAndRetries(t *testing.T) {
	var count, refresh int
	h := &codexHTTP{client: &http.Client{Transport: codexRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		count++
		if r.Header.Get("Authorization") != "Bearer fake-token" || r.Header.Get("ChatGPT-Account-ID") != "fake-account" {
			t.Fatal("incorrect auth headers")
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err = json.Unmarshal(b, &body); err != nil {
			t.Fatal(err)
		}
		if body["store"] != false || body["stream"] != true || body["instructions"] != "system context" {
			t.Fatalf("unexpected request: %s", b)
		}
		if _, ok := body["max_output_tokens"]; ok {
			t.Fatal("unsupported output cap sent")
		}
		if len(body["input"].([]any)) != 1 {
			t.Fatal("system message not moved")
		}
		status := 200
		if count == 1 {
			status = 401
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
	})}, credentials: func(_ context.Context, force bool) (codexauth.Credentials, error) {
		if force {
			refresh++
		}
		return codexauth.Credentials{AccessToken: "fake-token", AccountID: "fake-account"}, nil
	}}
	body := `{"stream":true,"store":true,"max_output_tokens":42,"input":[{"role":"system","content":"system context"},{"role":"user","content":"hello"}]}`
	req, err := http.NewRequest("POST", codexResponsesURL+"responses", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if count != 2 || refresh != 1 {
		t.Fatalf("requests=%d refresh=%d", count, refresh)
	}
}
func TestCodexHTTPRejectsOtherHostsAndInvalidInput(t *testing.T) {
	h := &codexHTTP{client: http.DefaultClient, credentials: func(context.Context, bool) (codexauth.Credentials, error) {
		t.Fatal("credentials requested")
		return codexauth.Credentials{}, nil
	}}
	req, _ := http.NewRequest("POST", "https://example.com/backend-api/codex/responses", strings.NewReader(`{}`))
	if _, err := h.Do(req); err == nil {
		t.Fatal("foreign host accepted")
	}
	if _, _, err := codexBody([]byte(`{"input":"not an array"}`)); err == nil {
		t.Fatal("invalid input accepted")
	}
}

func TestCodexBuffersFinalResponseForGenerate(t *testing.T) {
	body, streaming, err := codexBody([]byte(`{"input":[],"stream":false}`))
	if err != nil || streaming || !bytes.Contains(body, []byte(`"stream":true`)) {
		t.Fatalf("body=%s streaming=%v err=%v", body, streaming, err)
	}
	resp := &http.Response{Header: make(http.Header), Body: io.NopCloser(strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"response-id\"}}\n\n"))}
	resp, err = codexBufferedResponse(resp)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != `{"id":"response-id"}` {
		t.Fatalf("response=%s", got)
	}
}
func TestCodexModelUsesFantasyToolLoop(t *testing.T) {
	var calls int
	mock := &codexHTTP{credentials: func(context.Context, bool) (codexauth.Credentials, error) {
		return codexauth.Credentials{AccessToken: "fake"}, nil
	}, client: &http.Client{Transport: codexRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		data, _ := io.ReadAll(r.Body)
		if calls == 2 && !bytes.Contains(data, []byte("function_call_output")) {
			t.Errorf("second request lacks tool result: %s", data)
		}
		events := []string{}
		if calls <= 33 {
			events = []string{
				`event: response.output_item.added\ndata: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","status":"in_progress","arguments":""}}\n\n`,
				`event: response.function_call_arguments.delta\ndata: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{}"}\n\n`,
				`event: response.output_item.done\ndata: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","status":"completed","arguments":"{}"}}\n\n`,
			}
		} else {
			events = []string{
				`event: response.output_item.added\ndata: {"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]}}\n\n`,
				`event: response.output_text.delta\ndata: {"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_1","delta":"done"}\n\n`,
				`event: response.output_item.done\ndata: {"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done","annotations":[]}]}}\n\n`,
			}
		}
		events = append(events, `event: response.completed\ndata: {"type":"response.completed","response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-5","output":[],"usage":{"input_tokens":10,"output_tokens":3,"total_tokens":13,"input_tokens_details":{"cached_tokens":8},"output_tokens_details":{"reasoning_tokens":0}}}}\n\n`)
		body := strings.ReplaceAll(strings.Join(events, ""), `\n`, "\n")
		body = strings.ReplaceAll(body, "call_1", fmt.Sprintf("call_%d", calls))
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}}
	p, err := openai.New(openai.WithAPIKey("unused"), openai.WithBaseURL(codexResponsesURL), openai.WithHTTPClient(mock), openai.WithUseResponsesAPI(), openai.WithResponsesAPIFunc(func(string) bool { return true }))
	if err != nil {
		t.Fatal(err)
	}
	lm, err := p.LanguageModel(context.Background(), "gpt-5")
	if err != nil {
		t.Fatal(err)
	}
	toolCalled := false
	tool := fantasy.NewAgentTool("lookup", "lookup data", func(_ context.Context, _ struct{}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		toolCalled = true
		return fantasy.NewTextResponse("found"), nil
	})
	runner := New(t.TempDir(), Config{Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) { return lm, nil }, Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
		return []fantasy.AgentTool{tool}, nil
	}})
	var text strings.Builder
	var usage Usage
	err = runner.Run(context.Background(), session.Request{Model: "codex/gpt-5", Prompt: "go"}, func(e session.Event) {
		if e.Type == "delta" {
			text.WriteString(e.Text)
		}
		if e.Type == "usage" {
			_ = json.Unmarshal(e.Data, &usage)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !toolCalled || text.String() != "done" || calls != 34 || usage.ContextUsed != 10 {
		t.Fatalf("tool=%v text=%q calls=%d", toolCalled, text.String(), calls)
	}
}
func TestCodexLive(t *testing.T) {
	if os.Getenv("RLA_TEST_CODEX_LIVE") != "1" {
		t.Skip("set RLA_TEST_CODEX_LIVE=1 for an authenticated live check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if len(CodexModels(ctx)) < 2 {
		t.Fatal("Codex models unavailable")
	}
	runner := New(t.TempDir(), Config{})
	var output strings.Builder
	err := runner.Run(ctx, session.Request{CWD: t.TempDir(), Model: "codex/default", Prompt: "Reply with exactly OK."}, func(e session.Event) {
		if e.Type == "delta" {
			output.WriteString(e.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToUpper(output.String()), "OK") {
		t.Fatal(fmt.Errorf("unexpected response %q", output.String()))
	}
}

func TestCodexLiveToolLoop(t *testing.T) {
	if os.Getenv("RLA_TEST_CODEX_LIVE") != "1" {
		t.Skip("set RLA_TEST_CODEX_LIVE=1 for an authenticated live check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	approved, called, sawInput := false, false, false
	runner := New(t.TempDir(), Config{Tools: func(_ context.Context, req session.Request) ([]fantasy.AgentTool, error) {
		tool := fantasy.NewAgentTool("lookup", "Look up the verification word", func(ctx context.Context, _ struct{}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			ok, err := req.Authorize(ctx, "lookup", "look up verification word")
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			if !ok {
				return fantasy.ToolResponse{}, errors.New("denied")
			}
			called = true
			return fantasy.NewTextResponse("quartz"), nil
		})
		return []fantasy.AgentTool{tool}, nil
	}})
	var output strings.Builder
	err := runner.Run(ctx, session.Request{CWD: t.TempDir(), Model: "codex/default", Reasoning: "low", History: []session.Message{{Role: "user", Text: "My preferred language is English."}, {Role: "assistant", Text: "Understood."}}, Prompt: "Call the lookup tool and then reply with exactly its result.", Authorize: func(context.Context, string, string) (bool, error) { approved = true; return true, nil }}, func(e session.Event) {
		if e.Type == "delta" {
			output.WriteString(e.Text)
		}
		if e.Type == "tool_input" && strings.Contains(string(e.Data), `"name":"lookup"`) {
			sawInput = true
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !approved || !called || !sawInput || !strings.Contains(strings.ToLower(output.String()), "quartz") {
		t.Fatalf("approved=%v called=%v sawInput=%v output=%q", approved, called, sawInput, output.String())
	}
}

func TestCodexLiveGenerate(t *testing.T) {
	if os.Getenv("RLA_TEST_CODEX_LIVE") != "1" {
		t.Skip("set RLA_TEST_CODEX_LIVE=1 for an authenticated live check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	lm, err := newCodexModel(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	result, err := fantasy.NewAgent(lm).Generate(ctx, fantasy.AgentCall{Prompt: "Reply with exactly OK."})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToUpper(result.Response.Content.Text()), "OK") {
		t.Fatalf("unexpected output %q", result.Response.Content.Text())
	}
}

func TestCodexLiveReasoningOptions(t *testing.T) {
	if os.Getenv("RLA_TEST_CODEX_LIVE") != "1" {
		t.Skip("set RLA_TEST_CODEX_LIVE=1 for an authenticated live check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	values, err := CodexReasoningOptions(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(values) == 0 {
		t.Fatal("default Codex model did not advertise any effort options")
	}
}
