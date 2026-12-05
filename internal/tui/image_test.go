package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"errors"
	"really-light-agent/internal/session"
	"testing"
)

type imageClient struct {
	fakeClient
	images []session.Image
	err    error
}

func (c *imageClient) PromptImages(_ context.Context, _, _ string, images []session.Image) error {
	c.images = images
	return c.err
}

func TestImagePasteSubmitAndRetry(t *testing.T) {
	c := &imageClient{err: errors.New("offline")}
	m := New(Options{Client: c, SessionID: "s"})
	img := session.Image{Name: "clipboard.png", MediaType: "image/png", Data: []byte("image")}
	m.Update(imagePasteMsg{image: img})
	if m.input != "[Image #1]" {
		t.Fatalf("input: %q", m.input)
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("missing submit")
	}
	m.Update(cmd())
	if len(c.images) != 1 || m.input != "[Image #1]" || len(m.images) != 1 {
		t.Fatalf("retry lost image: %#v %q", m.images, m.input)
	}
	c.err = nil
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.Update(cmd())
	if len(c.images) != 1 || len(m.images) != 0 {
		t.Fatal("image was not submitted")
	}
}
