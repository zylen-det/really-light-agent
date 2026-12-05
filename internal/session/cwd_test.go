package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSessionCWDIsAbsoluteIncludingLegacy(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(".", "model", "")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if s.CWD != want {
		t.Fatalf("created cwd %q, want %q", s.CWD, want)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "legacy")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]string{"cwd": ".", "model": "model"})
	if err = os.WriteFile(filepath.Join(dir, "session.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err = m.Get("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if s.CWD != want {
		t.Fatalf("legacy cwd %q, want %q", s.CWD, want)
	}
}
