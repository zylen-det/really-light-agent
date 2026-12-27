package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"really-light-agent/internal/process"
)

// Background is the frontend-ready description of a shell command that the
// session runs in the background. It is the payload of "background" events
// and part of the session snapshot, so any attached frontend can render and
// manage background commands without owning the process.
type Background struct {
	ID          string    `json:"id"`
	Command     string    `json:"command"`
	PID         int       `json:"pid,omitempty"`
	StartedAt   time.Time `json:"startedAt"`
	FinishedAt  time.Time `json:"finishedAt,omitempty"`
	Running     bool      `json:"running"`
	ExitCode    int       `json:"exitCode,omitempty"`
	LogPath     string    `json:"logPath,omitempty"`
	Truncated   bool      `json:"truncated,omitempty"`
	OutputBytes int64     `json:"outputBytes,omitempty"`
}

type backgroundJob struct {
	index int
	bg    Background
	cmd   *exec.Cmd
	log   *rotatingLogWriter
}

// StartBackground launches a shell command owned by the session. It returns
// the background ID immediately; the process keeps running after the caller
// returns, and "background" events announce state changes.
func (m *Manager) StartBackground(id, command string) (Background, error) {
	s, err := m.state(id)
	if err != nil {
		return Background{}, err
	}
	bg, err := s.startBackground(command)
	if err == nil {
		m.touch(s)
	}
	return bg, err
}

// Backgrounds returns the session's background commands, oldest first.
func (m *Manager) Backgrounds(id string) ([]Background, error) {
	s, err := m.state(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backgroundsLocked(), nil
}

// KillBackground terminates a running background command.
func (m *Manager) KillBackground(id, bgID string) error {
	s, err := m.state(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.killBackgroundLocked(bgID)
}

// BackgroundLog returns up to limit trailing lines of a background command's
// combined output.
func (m *Manager) BackgroundLog(id, bgID string, limit int) (string, error) {
	s, err := m.state(id)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	job := s.bgs[bgID]
	var path string
	var truncated bool
	var totalBytes int64
	if job != nil {
		path = job.bg.LogPath
		truncated = job.bg.Truncated
		totalBytes = job.bg.OutputBytes
		if job.log != nil {
			t, b := job.log.stats()
			if t {
				truncated = true
			}
			if b > totalBytes {
				totalBytes = b
			}
		}
	}
	s.mu.Unlock()
	if job == nil {
		return "", os.ErrNotExist
	}
	text, err := readLogTail(path, limit)
	if err != nil {
		return "", err
	}
	if truncated {
		if limit <= 0 {
			limit = 40
		}
		header := fmt.Sprintf("[output truncated at %d-byte cap; saw %d bytes; showing latest %d lines]\n", maxBackgroundLogBytes, totalBytes, limit)
		if text == "" {
			return strings.TrimSuffix(header, "\n"), nil
		}
		return header + text, nil
	}
	return text, nil
}

func (s *sessionState) startBackground(command string) (Background, error) {
	if command == "" {
		return Background{}, errors.New("empty background command")
	}
	baseDir := s.cwd
	if baseDir == "" {
		baseDir = filepath.Dir(s.historyPath)
	}
	logDir := filepath.Join(baseDir, ".rla-outputs", "background")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return Background{}, err
	}
	cmd := process.Shell(context.Background(), command)
	cmd.Dir = s.cwd
	process.Configure(cmd)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return Background{}, errors.New("session is closing")
	}
	if s.bgs == nil {
		s.bgs = make(map[string]*backgroundJob)
	}
	s.nextBg++
	id := "bg" + strconv.Itoa(s.nextBg)
	logPath := filepath.Join(logDir, id+".log")
	logWriter, err := newRotatingLogWriter(logPath)
	if err != nil {
		return Background{}, err
	}
	cmd.Stdout = logWriter
	cmd.Stderr = logWriter
	if err := cmd.Start(); err != nil {
		_ = logWriter.Close()
		return Background{}, err
	}
	bg := Background{ID: id, Command: command, PID: cmd.Process.Pid, StartedAt: time.Now(), Running: true, LogPath: logPath}
	s.bgs[id] = &backgroundJob{index: s.nextBg, bg: bg, cmd: cmd, log: logWriter}
	s.publishLocked(Event{Type: "background", SessionID: s.id, Data: mustJSON(bg)})
	go s.waitForBackground(id, cmd, logWriter)
	return bg, nil
}

func (s *sessionState) waitForBackground(id string, cmd *exec.Cmd, logWriter *rotatingLogWriter) {
	err := cmd.Wait()
	_ = logWriter.Close()
	truncated, totalBytes := logWriter.stats()
	s.mu.Lock()
	job := s.bgs[id]
	if job == nil {
		s.mu.Unlock()
		return
	}
	job.bg.Running = false
	job.bg.FinishedAt = time.Now()
	job.bg.Truncated = truncated
	job.bg.OutputBytes = totalBytes
	switch {
	case err == nil:
		job.bg.ExitCode = 0
	case cmd.ProcessState != nil:
		job.bg.ExitCode = cmd.ProcessState.ExitCode()
	default:
		job.bg.ExitCode = -1
	}
	b, _ := json.Marshal(job.bg)
	s.publishLocked(Event{Type: "background", SessionID: s.id, Data: b})
	idle := s.eligibleForEvictionLocked()
	mgr := s.mgr
	s.mu.Unlock()
	if idle && mgr != nil {
		mgr.evictIfNeeded()
	}
}

func (s *sessionState) killBackgroundLocked(id string) error {
	job := s.bgs[id]
	if job == nil {
		return os.ErrNotExist
	}
	if !job.bg.Running {
		return errors.New("background command already exited")
	}
	return process.Kill(job.cmd)
}

func (s *sessionState) backgroundsLocked() []Background {
	out := make([]Background, 0, len(s.bgs))
	for _, job := range s.bgs {
		bg := job.bg
		if job.log != nil {
			truncated, totalBytes := job.log.stats()
			if truncated {
				bg.Truncated = true
			}
			if totalBytes > bg.OutputBytes {
				bg.OutputBytes = totalBytes
			}
		}
		out = append(out, bg)
	}
	sort.Slice(out, func(i, j int) bool {
		return s.bgs[out[i].ID].index < s.bgs[out[j].ID].index
	})
	return out
}

// stopBackgroundsLocked terminates all background commands. Called when the
// session is deleted or the daemon shuts down.
func (s *sessionState) stopBackgroundsLocked() {
	for _, job := range s.bgs {
		if job.bg.Running {
			_ = process.Kill(job.cmd)
		}
		if job.log != nil {
			_ = job.log.Close()
		}
		job.bg.Running = false
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// readLogTail returns up to limit trailing lines of the rotated log files.
func readLogTail(path string, limit int) (string, error) {
	if limit <= 0 {
		limit = 40
	}
	var combined []byte
	if prev, err := os.ReadFile(path + ".1"); err == nil {
		combined = append(combined, prev...)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if len(combined) == 0 {
			return "", err
		}
	} else {
		combined = append(combined, data...)
	}
	if len(combined) == 0 {
		return "", nil
	}
	lines := strings.Split(strings.TrimSuffix(string(combined), "\n"), "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return strings.Join(lines, "\n"), nil
}

const (
	maxBackgroundLogBytes     = 1 << 20
	backgroundLogSegmentBytes = maxBackgroundLogBytes / 2
)

type rotatingLogWriter struct {
	mu         sync.Mutex
	path       string
	file       *os.File
	curSize    int64
	totalBytes int64
	truncated  bool
	closed     bool
}

func newRotatingLogWriter(path string) (*rotatingLogWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return nil, err
	}
	return &rotatingLogWriter{path: path, file: f}, nil
}

func (r *rotatingLogWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.file == nil {
		return len(p), nil
	}
	original := len(p)
	r.totalBytes += int64(original)
	if int64(len(p)) > backgroundLogSegmentBytes {
		if err := r.rotateLocked(); err != nil {
			return original, nil
		}
		p = p[len(p)-backgroundLogSegmentBytes:]
		r.truncated = true
	} else if r.curSize+int64(len(p)) > backgroundLogSegmentBytes {
		if err := r.rotateLocked(); err != nil {
			return original, nil
		}
		r.truncated = true
	}
	n, err := r.file.Write(p)
	r.curSize += int64(n)
	if err != nil {
		return original, nil
	}
	return original, nil
}

func (r *rotatingLogWriter) rotateLocked() error {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
	_ = os.Rename(r.path, r.path+".1")
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	r.file = f
	r.curSize = 0
	return nil
}

func (r *rotatingLogWriter) stats() (truncated bool, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.truncated, r.totalBytes
}

func (r *rotatingLogWriter) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if r.file != nil {
		err := r.file.Close()
		r.file = nil
		return err
	}
	return nil
}
