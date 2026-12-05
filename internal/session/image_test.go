package session

import (
	"bytes"
	"testing"
	"time"
)

func TestImageSurvivesHistoryReload(t *testing.T) {
	root := t.TempDir()
	r := &requestRunner{requests: make(chan Request, 2)}
	m, err := New(root, r)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	image := Image{Name: "clipboard.png", MediaType: "image/png", Data: []byte("\x89PNG\r\n\x1a\nexample")}
	if _, err := m.SubmitImages(s.ID, "", "describe [Image #1]", "", []Image{image}); err != nil {
		t.Fatal(err)
	}
	req := <-r.requests
	if len(req.Images) != 1 || !bytes.Equal(req.Images[0].Data, image.Data) {
		t.Fatalf("initial request: %#v", req.Images)
	}
	deadline := time.Now().Add(time.Second)
	for m.Busy() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = New(root, r)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.Submit(s.ID, "", "follow up", ""); err != nil {
		t.Fatal(err)
	}
	req = <-r.requests
	if len(req.History) == 0 || len(req.History[0].Images) != 1 || !bytes.Equal(req.History[0].Images[0].Data, image.Data) {
		t.Fatalf("history: %#v", req.History)
	}
}
