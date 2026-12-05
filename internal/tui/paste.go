package tui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"really-light-agent/internal/session"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
)

type pasteErrorMsg struct{ err error }
type imagePasteMsg struct{ image session.Image }

func loadImage(path string) (session.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return session.Image{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4*1024*1024+1))
	if err != nil {
		return session.Image{}, err
	}
	if len(data) > 4*1024*1024 {
		return session.Image{}, fmt.Errorf("image exceeds 4 MB")
	}
	media := http.DetectContentType(data)
	if media != "image/png" && media != "image/jpeg" && media != "image/gif" && media != "image/webp" {
		return session.Image{}, fmt.Errorf("unsupported image format")
	}
	return session.Image{Name: filepath.Base(path), MediaType: media, Data: data}, nil
}

func isPasteKey(k tea.Key) bool {
	return k.Mod&tea.ModCtrl != 0 && (k.Code == 'v' || k.Code == 'V')
}

func clipboardPasteCmd() tea.Cmd {
	return func() tea.Msg {
		content, err := clipboard.ReadAll()
		if err != nil {
			return pasteErrorMsg{err: err}
		}
		return tea.PasteMsg{Content: normalizePaste(content)}
	}
}

func clipboardImagePasteCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var command *exec.Cmd
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			command = exec.CommandContext(ctx, "wl-paste", "--no-newline", "--type", "image/png")
		} else if os.Getenv("DISPLAY") != "" {
			command = exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-t", "image/png", "-o")
		}
		if command != nil {
			pipe, err := command.StdoutPipe()
			if err == nil && command.Start() == nil {
				data, readErr := io.ReadAll(io.LimitReader(pipe, 4*1024*1024+1))
				if len(data) > 4*1024*1024 {
					_ = command.Process.Kill()
					_ = command.Wait()
					return pasteErrorMsg{err: fmt.Errorf("image exceeds 4 MB")}
				}
				if command.Wait() == nil && readErr == nil && http.DetectContentType(data) == "image/png" {
					return imagePasteMsg{image: session.Image{Name: "clipboard.png", MediaType: "image/png", Data: data}}
				}
			}
		}
		return clipboardPasteCmd()()
	}
}

func normalizePaste(content string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	return sanitize(content)
}
