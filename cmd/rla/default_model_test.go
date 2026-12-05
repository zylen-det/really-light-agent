package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"really-light-agent/internal/acp"
	"really-light-agent/internal/session"
)

func TestNewSessionUsesLastSavedModel(t *testing.T) {
	root := t.TempDir()
	for i, model := range []string{"provider/old", "provider/recent"} {
		dir := filepath.Join(root, string(rune('a'+i)))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(map[string]string{"model": model})
		path := filepath.Join(dir, "session.json")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(int64(100+i), 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	mgr, err := session.New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	p := &providerExtension{manager: mgr}
	h := acp.NewHandler(mgr, nil).(*acp.RuntimeHandler)
	h.Standard.DefaultModel = p.defaultModel
	t.Setenv("RLA_MODEL", "")
	result, err := h.Handle(context.Background(), acp.Request{Method: "session/new", Params: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.(session.Snapshot).Model; got != "provider/recent" {
		t.Fatalf("model = %q", got)
	}
	result, err = h.Handle(context.Background(), acp.Request{Method: "session/new", Params: json.RawMessage(`{"model":"provider/explicit"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.(session.Snapshot).Model; got != "provider/explicit" {
		t.Fatalf("explicit model = %q", got)
	}
}
