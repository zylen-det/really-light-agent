package tui

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

type herdrReport struct {
	state     string
	message   string
	sessionID string
	seq       uint64
}

// herdrReporter asynchronously reports rla's lifecycle state to Herdr via
// `herdr pane report-agent` when running inside a Herdr-managed pane.
type herdrReporter struct {
	paneID string
	execFn func(ctx context.Context, args ...string) error

	mu      sync.Mutex
	seq     uint64
	pending *herdrReport
	hasWork bool
	closed  bool
	notify  chan struct{}
	done    chan struct{}
}

func newHerdrReporterFromEnv() *herdrReporter {
	if os.Getenv("HERDR_ENV") != "1" {
		return nil
	}
	paneID := os.Getenv("HERDR_PANE_ID")
	if paneID == "" {
		return nil
	}
	bin, err := exec.LookPath("herdr")
	if err != nil {
		return nil
	}
	return newHerdrReporter(paneID, func(ctx context.Context, args ...string) error {
		return exec.CommandContext(ctx, bin, args...).Run()
	})
}

func newHerdrReporter(paneID string, execFn func(ctx context.Context, args ...string) error) *herdrReporter {
	r := &herdrReporter{
		paneID: paneID,
		execFn: execFn,
		notify: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	go r.loop()
	return r
}

func (r *herdrReporter) loop() {
	defer close(r.done)
	for {
		<-r.notify
		for {
			r.mu.Lock()
			if r.closed {
				r.mu.Unlock()
				return
			}
			rep := r.pending
			r.pending = nil
			r.hasWork = false
			r.mu.Unlock()
			if rep == nil {
				break
			}
			args := []string{
				"pane", "report-agent",
				"--source", "rla",
				"--agent", "rla",
				"--state", rep.state,
				"--seq", strconv.FormatUint(rep.seq, 10),
			}
			if rep.message != "" {
				args = append(args, "--message", rep.message)
			}
			if rep.sessionID != "" {
				args = append(args, "--agent-session-id", rep.sessionID)
			}
			args = append(args, r.paneID)
			if rep.sessionID != "" {
				args = append(args, "--", "rla", "--resume", rep.sessionID)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = r.execFn(ctx, args...)
			cancel()
		}
	}
}

func (r *herdrReporter) report(state, message, sessionID string) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.seq++
	r.pending = &herdrReport{
		state:     state,
		message:   message,
		sessionID: sessionID,
		seq:       r.seq,
	}
	r.hasWork = true
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

func (r *herdrReporter) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.pending = nil
	r.seq++
	seq := r.seq
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
	<-r.done
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	_ = r.execFn(ctx, "pane", "release-agent", "--source", "rla", "--agent", "rla", "--seq", strconv.FormatUint(seq, 10), r.paneID)
}

func (m *Model) nextHerdrState() (state, message, sessionID string) {
	switch {
	case m.pending != "":
		return "blocked", m.pendingName, m.sessionID
	case m.active:
		return "working", "", m.sessionID
	default:
		return "idle", "", m.sessionID
	}
}

func (m *Model) syncHerdrStatus() {
	if m.herdr == nil {
		return
	}
	state, message, sessionID := m.nextHerdrState()
	key := state + "\x00" + message + "\x00" + sessionID
	if key == m.herdrKey {
		return
	}
	m.herdrKey = key
	m.herdr.report(state, message, sessionID)
}

// CloseHerdr releases Herdr pane agent authority when the TUI exits.
func (m *Model) CloseHerdr() {
	if m.herdr != nil {
		m.herdr.close()
	}
}
