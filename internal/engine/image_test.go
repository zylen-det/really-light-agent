package engine

import (
	"charm.land/fantasy"
	"really-light-agent/internal/session"
	"testing"
)

func TestHistoryImagesBecomeModelFileParts(t *testing.T) {
	image := session.Image{Name: "x.png", MediaType: "image/png", Data: []byte("image")}
	messages, _, _, _, _, _ := contextMessagesDetailed([]session.Message{{Role: "user", Text: "look", Images: []session.Image{image}}}, "next", 1, 100000, false)
	if len(messages) != 2 || len(messages[0].Content) != 2 {
		t.Fatalf("messages: %#v", messages)
	}
	part, ok := messages[0].Content[1].(fantasy.FilePart)
	if !ok || part.MediaType != image.MediaType || string(part.Data) != "image" {
		t.Fatalf("part: %#v", messages[0].Content[1])
	}
}
