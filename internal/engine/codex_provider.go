package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
	codexauth "github.com/joeychilson/openresponses/codex"
)

const codexResponsesURL = "https://chatgpt.com/backend-api/codex/"

// codexHTTP adapts Fantasy's OpenAI Responses requests to the Codex backend.
// Codex CLI remains responsible for refreshing and persisting its login.
type codexHTTP struct {
	client      *http.Client
	credentials func(context.Context, bool) (codexauth.Credentials, error)
	sessionID   string
}

var codexRefreshMu sync.Mutex

func codexCredentials(ctx context.Context, force bool) (codexauth.Credentials, error) {
	codexRefreshMu.Lock()
	defer codexRefreshMu.Unlock()
	creds, err := codexauth.LoadCredentials("")
	if err != nil {
		return codexauth.Credentials{}, fmt.Errorf("Codex file credentials unavailable; configure file-backed Codex login and run codex login: %w", err)
	}
	if creds.AccessToken == "" {
		return codexauth.Credentials{}, errors.New("Codex ChatGPT login is required; run codex login")
	}
	if !force && !creds.IsExpired(2*time.Minute) {
		return *creds, nil
	}
	c, err := startCodex(ctx)
	if err != nil {
		return codexauth.Credentials{}, fmt.Errorf("refresh Codex login: %w", err)
	}
	defer c.close()
	if err = c.call("account/read", map[string]any{"refreshToken": true}, nil); err != nil {
		return codexauth.Credentials{}, fmt.Errorf("refresh Codex login: %w", err)
	}
	creds, err = codexauth.LoadCredentials("")
	if err != nil || creds.AccessToken == "" || creds.IsExpired(0) {
		return codexauth.Credentials{}, errors.New("Codex login refresh did not produce a valid file-backed token; run codex login")
	}
	return *creds, nil
}

func codexBody(raw []byte) ([]byte, bool, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false, errors.New("invalid Codex Responses request")
	}
	// Codex uses a stateless, streaming Responses endpoint and does not support
	// the output cap sent by the standard OpenAI provider.
	obj["store"] = json.RawMessage("false")
	delete(obj, "max_output_tokens")
	var streaming bool
	_ = json.Unmarshal(obj["stream"], &streaming)
	obj["stream"] = json.RawMessage("true")
	var instructions string
	_ = json.Unmarshal(obj["instructions"], &instructions)
	var input []json.RawMessage
	if err := json.Unmarshal(obj["input"], &input); err != nil {
		return nil, false, errors.New("Codex Responses input must be an array")
	}
	kept := make([]json.RawMessage, 0, len(input))
	for _, item := range input {
		var msg struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(item, &msg) == nil && msg.Role == "system" {
			var text string
			if json.Unmarshal(msg.Content, &text) != nil {
				var parts []struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(msg.Content, &parts)
				for _, part := range parts {
					text += part.Text
				}
			}
			if text != "" {
				if instructions != "" {
					instructions += "\n\n"
				}
				instructions += text
			}
			continue
		}
		kept = append(kept, item)
	}
	if instructions == "" {
		instructions = "You are a helpful assistant."
	}
	obj["instructions"], _ = json.Marshal(instructions)
	obj["input"], _ = json.Marshal(kept)
	var include []string
	_ = json.Unmarshal(obj["include"], &include)
	found := false
	for _, v := range include {
		if v == "reasoning.encrypted_content" {
			found = true
		}
	}
	if !found {
		include = append(include, "reasoning.encrypted_content")
	}
	obj["include"], _ = json.Marshal(include)
	b, err := json.Marshal(obj)
	return b, streaming, err
}

// The Codex endpoint streams exclusively. For Fantasy Generate calls, collect
// the final Responses object so its regular non-streaming decoder can use it.
func codexBufferedResponse(resp *http.Response) (*http.Response, error) {
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var data []string
	parse := func() (json.RawMessage, error) {
		if len(data) == 0 {
			return nil, nil
		}
		var event struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
			Error    *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &event); err != nil {
			return nil, err
		}
		if event.Error != nil {
			return nil, errors.New(event.Error.Message)
		}
		if event.Type == "response.completed" {
			return event.Response, nil
		}
		if event.Type == "response.failed" || event.Type == "response.incomplete" {
			return nil, fmt.Errorf("Codex %s", event.Type)
		}
		return nil, nil
	}
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			continue
		}
		if line != "" {
			continue
		}
		result, err := parse()
		if err != nil {
			return nil, err
		}
		data = nil
		if len(result) > 0 {
			resp.Body = io.NopCloser(bytes.NewReader(result))
			resp.ContentLength = int64(len(result))
			resp.Header = resp.Header.Clone()
			resp.Header.Set("Content-Type", "application/json")
			return resp, nil
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("Codex stream ended before completion")
}
func (c *codexHTTP) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "chatgpt.com" || req.URL.Path != "/backend-api/codex/responses" {
		return nil, errors.New("invalid Codex endpoint")
	}
	if req.Body == nil {
		return nil, errors.New("empty Codex request")
	}
	raw, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	body, streaming, err := codexBody(raw)
	if err != nil {
		return nil, err
	}
	send := func(force bool) (*http.Response, error) {
		creds, e := c.credentials(req.Context(), force)
		if e != nil {
			return nil, e
		}
		copyReq := req.Clone(req.Context())
		copyReq.Header = req.Header.Clone()
		copyReq.Header.Set("Authorization", "Bearer "+creds.AccessToken)
		if id := creds.ChatGPTAccountID(); id != "" {
			copyReq.Header.Set("ChatGPT-Account-ID", id)
		}
		copyReq.Header.Set("Originator", "rla")
		copyReq.Header.Set("OpenAI-Beta", "responses=experimental")
		if c.sessionID != "" {
			copyReq.Header.Set("session-id", c.sessionID)
		}
		copyReq.Body = io.NopCloser(bytes.NewReader(body))
		copyReq.ContentLength = int64(len(body))
		copyReq.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		return c.client.Do(copyReq)
	}
	resp, err := send(false)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		resp, err = send(true)
		if err != nil {
			return nil, err
		}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && !streaming {
		return codexBufferedResponse(resp)
	}
	return resp, nil
}
func newCodexModel(ctx context.Context, model, sessionID string) (fantasy.LanguageModel, error) {
	if model == "default" {
		var err error
		model, err = codexDefaultModel(ctx)
		if err != nil {
			return nil, err
		}
	}
	p, err := openai.New(openai.WithAPIKey("codex-oauth"), openai.WithBaseURL(codexResponsesURL), openai.WithHTTPClient(&codexHTTP{client: sharedHTTPClient(), credentials: codexCredentials, sessionID: sessionID}), openai.WithUseResponsesAPI(), openai.WithResponsesAPIFunc(func(string) bool { return true }))
	if err != nil {
		return nil, err
	}
	return p.LanguageModel(ctx, model)
}
func codexDefaultModel(ctx context.Context) (string, error) {
	c, err := startCodex(ctx)
	if err != nil {
		return "", err
	}
	defer c.close()
	var result struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model string `json:"model"`
	}
	if err = c.call("thread/start", map[string]any{"ephemeral": true, "sandbox": "read-only", "approvalPolicy": "never"}, &result); err != nil {
		return "", err
	}
	if result.Model == "" {
		return "", errors.New("Codex did not provide a default model")
	}
	return result.Model, nil
}
