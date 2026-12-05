package engine

import (
	"context"
	"encoding/json"

	"charm.land/fantasy"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"really-light-agent/internal/session"
)

func TestCompatibleReasoningStreamsAndCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, delta := range []string{`{"reasoning_content":"first "}`, `{"reasoning_content":"second"}`, `{"content":"answer"}`} {
			fmt.Fprintf(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", delta)
		}
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":45,\"total_tokens\":55,\"completion_tokens_details\":{\"reasoning_tokens\":42}}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = cat.Add(OpenAICompatible("local", srv.URL, []ModelInfo{{ID: "model", ContextWindow: 8192}})); err != nil {
		t.Fatal(err)
	}
	runner := New(root, Config{Catalog: cat})
	var events []session.Event
	if err = runner.Run(context.Background(), session.Request{Model: "local/model", Prompt: "hello"}, func(e session.Event) { events = append(events, e) }); err != nil {
		t.Fatal(err)
	}
	var types []string
	var partial, completed, answer string
	var actual int64
	var completedData struct {
		StartedAt time.Time `json:"startedAt"`
		EndedAt   time.Time `json:"endedAt"`
	}
	for _, e := range events {
		types = append(types, e.Type)
		switch e.Type {
		case "reasoning_delta":
			partial += e.Text
		case "reasoning_end":
			completed = e.Text
			_ = json.Unmarshal(e.Data, &completedData)
		case "reasoning_usage":
			var data struct {
				Tokens int64 `json:"tokens"`
			}
			_ = json.Unmarshal(e.Data, &data)
			actual = data.Tokens
		case "delta":
			answer += e.Text
		}
	}
	if partial != "first second" || completed != partial || answer != "answer" || actual != 42 || completedData.StartedAt.IsZero() || completedData.EndedAt.Before(completedData.StartedAt) {
		t.Fatalf("reasoning=%q complete=%q answer=%q events=%s", partial, completed, answer, strings.Join(types, ","))
	}
}

type interruptedReasoningModel struct{ fantasy.LanguageModel }

func (interruptedReasoningModel) Stream(_ context.Context, _ fantasy.Call) (fantasy.StreamResponse, error) {
	return func(yield func(fantasy.StreamPart) bool) {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: "r"}) {
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: "r", Delta: "partial thought"}) {
			return
		}
		yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: context.Canceled})
	}, nil
}
func TestInterruptedReasoningIsCompletedForPersistence(t *testing.T) {
	r := New(t.TempDir(), Config{Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) {
		return interruptedReasoningModel{}, nil
	}})
	var events []session.Event
	err := r.Run(context.Background(), session.Request{Model: "local/model", Prompt: "hello"}, func(e session.Event) { events = append(events, e) })
	if err == nil {
		t.Fatal("expected interruption")
	}
	for _, e := range events {
		if e.Type == "reasoning_end" && e.Text == "partial thought" {
			return
		}
	}
	t.Fatalf("interrupted reasoning not finalized: %+v", events)
}
