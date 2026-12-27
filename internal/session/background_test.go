package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackgroundCommandLogBoundedAndTruncated(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	m, err := New(stateDir, &testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(workDir, "test-model", "")
	if err != nil {
		t.Fatal(err)
	}

	// Produce ~2.4 MiB of output (60,000 lines * ~40 bytes) in a background command.
	bg, err := m.StartBackground(snap.ID, `awk 'BEGIN{for(i=1;i<=60000;i++) printf "bg-line-%06d-xxxxxxxxxxxxxxxxxxxxxxx\n", i}'`)
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	var done Background
	for time.Now().Before(deadline) {
		items, err := m.Backgrounds(snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && !items[0].Running {
			done = items[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if done.ID == "" || done.Running {
		t.Fatalf("background command did not finish in time: %+v", done)
	}
	if !done.Truncated {
		t.Fatalf("expected Truncated=true, got %+v", done)
	}
	if done.OutputBytes <= maxBackgroundLogBytes {
		t.Fatalf("expected OutputBytes > %d, got %d", maxBackgroundLogBytes, done.OutputBytes)
	}

	bgDir := filepath.Join(workDir, ".rla-outputs", "background")
	entries, err := os.ReadDir(bgDir)
	if err != nil {
		t.Fatal(err)
	}
	var totalDisk int64
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		totalDisk += info.Size()
	}
	if totalDisk > maxBackgroundLogBytes {
		t.Fatalf("background log disk usage=%d exceeds cap=%d", totalDisk, maxBackgroundLogBytes)
	}

	tail, err := m.BackgroundLog(snap.ID, bg.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tail, fmt.Sprintf("[output truncated at %d-byte cap", maxBackgroundLogBytes)) {
		t.Fatalf("expected truncation notice in BackgroundLog, got %q", tail)
	}
	if !strings.Contains(tail, "bg-line-060000") {
		t.Fatalf("expected latest line in BackgroundLog, got %q", tail)
	}
}
