// Package session contains the durable, frontend-independent session runtime.
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrPermissionDenied is returned to the model when the user explicitly denies
// a tool permission request (e.g. ctrl+n in TUI, reject_once in ACP, Deny in Web UI).
var ErrPermissionDenied = errors.New("User denied permission for this tool call. Stop what you are doing and wait for the user's instructions; do not retry or work around this with another tool.")

// ErrorInfo is the structured, frontend-ready error payload carried in
// session error events and ACP error updates.
type ErrorInfo struct {
	Category   string `json:"category,omitempty"`
	Message    string `json:"message"`
	NextStep   string `json:"nextStep,omitempty"`
	StatusCode int    `json:"statusCode,omitempty"`
	Retryable  bool   `json:"retryable,omitempty"`
}

// CategorizedError pairs a human-readable ErrorInfo with an underlying error.
type CategorizedError struct {
	Info ErrorInfo
	Err  error
}

func (e *CategorizedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Info.NextStep != "" {
		return strings.TrimSpace(e.Info.Message) + " " + strings.TrimSpace(e.Info.NextStep)
	}
	return e.Info.Message
}

func (e *CategorizedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type Message struct {
	Role, Text                  string
	ToolID, ToolName, ToolInput string
	ToolError                   bool
	Seq                         uint64
	Summary                     bool
	Images                      []Image
}

type Image struct {
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
	Data      []byte `json:"data"`
}

type MessageStatus string

const (
	StatusStreaming MessageStatus = "streaming"
	StatusRetrying  MessageStatus = "retrying"
	StatusComplete  MessageStatus = "complete"
	StatusFailed    MessageStatus = "failed"
	StatusDiscarded MessageStatus = "discarded"
)

type Event struct {
	Seq       uint64          `json:"seq"`
	Type      string          `json:"type"`
	SessionID string          `json:"sessionId,omitempty"`
	TurnID    string          `json:"turnId,omitempty"`
	MessageID string          `json:"messageId,omitempty"`
	Attempt   int             `json:"attempt,omitempty"`
	Status    string          `json:"status,omitempty"`
	Text      string          `json:"text,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Role      string          `json:"role,omitempty"`
	Timestamp *time.Time      `json:"timestamp,omitempty"`
}

// PromptCache tracks only the model-facing view. A session runs one turn at
// a time. Neither these hints nor pruned results enter the JSONL history.
type PromptCache struct {
	Model          string
	LastRequest    time.Time
	LastCacheKnown bool
	LastCacheHit   bool
	Pruned         map[uint64]bool
	PrunedCalls    map[string]bool
}

// CheckpointCoverage identifies the summarized history prefix and any tool
// results generated since that snapshot (the engine has no sequence for them).
type CheckpointCoverage struct {
	CoveredSeq uint64          `json:"covered_seq"`
	Tools      map[string]bool `json:"covered_tools,omitempty"`
}

type Request struct {
	PromptCache                              *PromptCache
	SessionID, CWD, Model, Reasoning, Prompt string
	PromptSeq                                uint64
	Images                                   []Image
	History                                  []Message
	ForceCompact                             bool
	LastContextUsed                          int64
	DrainSteer                               func() []string
	Authorize                                func(context.Context, string, string) (bool, error)
	ReadRevision                             func(path, revision string, start, end int) bool
	StartBackground                          func(command string) (string, error)
	Warn                                     func(string)
}

type Runner interface {
	Run(context.Context, Request, func(Event)) error
}

type Snapshot struct {
	ID                string          `json:"id"`
	CWD               string          `json:"cwd"`
	Model             string          `json:"model"`
	Reasoning         string          `json:"reasoning"`
	PermissionMode    string          `json:"permissionMode"`
	Leaf              string          `json:"leaf"`
	TurnID            string          `json:"turnId,omitempty"`
	Text              string          `json:"text,omitempty"`
	Seq               uint64          `json:"seq"`
	Active            bool            `json:"active"`
	Queued            int             `json:"queued"`
	QueuedMessages    []string        `json:"queuedMessages,omitempty"`
	Pending           []Permission    `json:"pending,omitempty"`
	Backgrounds       []Background    `json:"backgrounds,omitempty"`
	Title             string          `json:"title,omitempty"`
	UpdatedAt         time.Time       `json:"updatedAt,omitempty"`
	CompactCount      int             `json:"compactCount"`
	ContextUsage      json.RawMessage `json:"contextUsage,omitempty"`
	ContextUsageKnown bool            `json:"contextUsageKnown"`
}

type Permission struct {
	ID          string `json:"id"`
	Tool        string `json:"tool,omitempty"`
	Description string `json:"description,omitempty"`
}

type sessionState struct {
	mu                                                   sync.Mutex
	id, cwd, model, reasoning, leaf, turnID, text, title string
	seq                                                  uint64
	// eventSeq is the frontend event cursor. Unlike seq (durable history
	// entries), it also advances for transient streaming deltas, so persisted
	// entries carry their event cursor explicitly for reconnect replay.
	eventSeq          uint64
	entries           []Entry
	file              *History
	historyPath       string
	busy              bool
	cancel            context.CancelFunc
	queue             []queued
	steers            []string
	promptCache       PromptCache
	forceCompact      bool
	compactCount      int
	compactCountKnown bool
	contextUsage      json.RawMessage
	contextUsageKnown bool
	activeStep        *activeStep
	committedTurnText string
	lastStepMessageID string
	lastStepAttempt   int
	nextStepIndex     int
	summarySeq        int
	steerSeq          int
	permissionMode    string
	bgs               map[string]*backgroundJob
	nextBg            int
	// turnStartedAt marks when the current turn began; finish reports the
	// total turn duration (LLM plus tool execution) to frontends.
	turnStartedAt time.Time
	// Accumulated prompt-token cache counters back the session-level cache
	// hit rate reported in the context usage snapshot.
	cacheInput, cacheRead, cacheWrite int64
	cacheKnown                        bool
	// toolStarts tracks in-flight tool call ids so tool durations can be
	// accumulated into turnToolMS while the turn is running.
	toolStarts map[string]time.Time
	turnToolMS int64
	subs       map[uint64]chan Event
	nextSub    uint64
	done       bool
	stopping   bool
	seen       map[string]string
	pending    map[string]*permissionWait
	runner     Runner
	mgr        *Manager
	resident   bool
	lastUsed   uint64
	wg         sync.WaitGroup
	writeErr   error
}
type queued struct {
	id, prompt string
	images     []Image
}
type activeStep struct {
	MessageID             string
	TurnID                string
	StepIndex             int
	Attempt               int
	Status                MessageStatus
	StartSeq              uint64
	ResetSeq              uint64
	LastReset             *Event
	text                  string
	items                 []stepItem
	liveEvents            []Event
	startedAt             time.Time
	providerExecutedTools []string
}
type stepItem struct {
	event *Event
	text  string
}
type permissionWait struct {
	p  Permission
	ch chan bool
}

// DefaultMaxResidentSessions bounds how many idle sessions keep open
// history FDs and per-session subsystem state in memory. 32 leaves comfortable
// headroom above typical ~20-window interactive use while preventing FD
// exhaustion (1024 ulimit) and linear RSS growth.
const DefaultMaxResidentSessions = 32

type Manager struct {
	mu          sync.Mutex
	root        string
	runner      Runner
	sessions    map[string]*sessionState
	maxResident int
	useSeq      uint64
	onEvict     []func(string)
	closed      bool
}

type sessionMeta struct {
	ID                string            `json:"id"`
	CWD               string            `json:"cwd"`
	Model             string            `json:"model"`
	Reasoning         string            `json:"reasoning"`
	PermissionMode    string            `json:"permissionMode,omitempty"`
	Title             string            `json:"title,omitempty"`
	Leaf              string            `json:"leaf"`
	Seq               uint64            `json:"seq"`
	EventSeq          uint64            `json:"eventSeq,omitempty"`
	Text              string            `json:"text,omitempty"`
	Seen              map[string]string `json:"seen,omitempty"`
	Queued            []queuedPersist   `json:"queued,omitempty"`
	Steers            []string          `json:"steers,omitempty"`
	Compact           bool              `json:"compact,omitempty"`
	CompactCount      *int              `json:"compactCount,omitempty"`
	ContextUsage      json.RawMessage   `json:"contextUsage,omitempty"`
	ContextUsageKnown bool              `json:"contextUsageKnown,omitempty"`
}
type queuedPersist struct {
	ID     string  `json:"id"`
	Prompt string  `json:"prompt"`
	Images []Image `json:"images,omitempty"`
}

func New(root string, runner Runner) (*Manager, error) {
	if root == "" {
		return nil, errors.New("session: empty root")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	m := &Manager{root: root, runner: runner, sessions: make(map[string]*sessionState), maxResident: DefaultMaxResidentSessions}
	ents, _ := os.ReadDir(root)
	for _, ent := range ents {
		if !ent.IsDir() {
			continue
		}
		id := ent.Name()
		hp := filepath.Join(root, id, "history.jsonl")
		s := &sessionState{id: id, historyPath: hp, subs: make(map[uint64]chan Event), seen: make(map[string]string), pending: make(map[string]*permissionWait), runner: m.runner, mgr: m}
		if b, er := os.ReadFile(filepath.Join(root, id, "session.json")); er == nil {
			var meta sessionMeta
			if json.Unmarshal(b, &meta) == nil {
				s.cwd, s.model, s.reasoning, s.title = meta.CWD, meta.Model, meta.Reasoning, meta.Title
				if meta.PermissionMode == "ask" || meta.PermissionMode == "yolo" {
					s.permissionMode = meta.PermissionMode
				}
				if s.cwd != "" && !filepath.IsAbs(s.cwd) {
					if absolute, err := filepath.Abs(s.cwd); err == nil {
						s.cwd = absolute
					}
				}
				s.leaf, s.seq, s.eventSeq, s.text = meta.Leaf, meta.Seq, meta.EventSeq, meta.Text
				if meta.Seen != nil {
					s.seen = meta.Seen
				}
				for _, q := range meta.Queued {
					s.queue = append(s.queue, queued{q.ID, q.Prompt, q.Images})
				}
				s.steers = append(s.steers, meta.Steers...)
				s.forceCompact = meta.Compact
				s.contextUsage, s.contextUsageKnown = meta.ContextUsage, meta.ContextUsageKnown
				if meta.CompactCount != nil {
					s.compactCount, s.compactCountKnown = *meta.CompactCount, true
				}
			}
		}
		m.sessions[id] = s
	}
	return m, nil
}

func (m *Manager) Create(cwd, model, reasoning string) (Snapshot, error) {
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return Snapshot{}, err
		}
	}
	var err error
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return Snapshot{}, err
	}
	id, err := newID()
	if err != nil {
		return Snapshot{}, err
	}
	dir := filepath.Join(m.root, id)
	s := &sessionState{id: id, cwd: cwd, model: model, reasoning: reasoning, historyPath: filepath.Join(dir, "history.jsonl"), subs: make(map[uint64]chan Event), seen: make(map[string]string), pending: make(map[string]*permissionWait), runner: m.runner, mgr: m, compactCountKnown: true, contextUsageKnown: true}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Snapshot{}, errors.New("session: manager closed")
	}
	m.sessions[id] = s
	snap := s.snapshot()
	m.mu.Unlock()
	m.touch(s)
	return snap, nil
}

func (m *Manager) state(id string) (*sessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil {
		return nil, os.ErrNotExist
	}
	return s, nil
}

// List returns sessions ordered by most recent metadata update.
func (m *Manager) List(offset, limit int) ([]Snapshot, error) {
	m.mu.Lock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.mu.Unlock()

	out := make([]Snapshot, 0, len(ids))
	for _, id := range ids {
		s, e := m.state(id)
		if e != nil {
			continue
		}
		s.mu.Lock()
		snap := s.snapshot()
		if info, err := os.Stat(filepath.Join(filepath.Dir(s.historyPath), "session.json")); err == nil {
			snap.UpdatedAt = info.ModTime()
		}
		snap.Title = s.effectiveTitle()
		out = append(out, snap)
		s.mu.Unlock()
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if offset < 0 {
		offset = 0
	}
	if offset > len(out) {
		offset = len(out)
	}
	end := len(out)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return out[offset:end], nil
}
func (m *Manager) ListSessions(offset, limit int) ([]Snapshot, error) { return m.List(offset, limit) }
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	s := m.sessions[id]
	if s == nil {
		m.mu.Unlock()
		return os.ErrNotExist
	}
	m.mu.Unlock()
	s.mu.Lock()
	s.stopping = true
	if s.cancel != nil {
		s.cancel()
	}
	s.stopBackgroundsLocked()
	s.mu.Unlock()
	// Let the cancelled runner publish its terminal turn_end while subscribers
	// are still attached.  Closing them immediately loses the required idle
	// cancellation update and leaves clients waiting forever.
	s.wg.Wait()
	m.mu.Lock()
	hooks := append(([]func(string))(nil), m.onEvict...)
	m.mu.Unlock()
	s.mu.Lock()
	for n, ch := range s.subs {
		delete(s.subs, n)
		close(ch)
	}
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	s.entries = nil
	s.promptCache = PromptCache{}
	for _, fn := range hooks {
		fn(id)
	}
	path := filepath.Dir(s.historyPath)
	s.mu.Unlock()
	m.mu.Lock()
	s.resident = false
	delete(m.sessions, id)
	m.mu.Unlock()
	return os.RemoveAll(path)
}
func (m *Manager) Get(id string) (Snapshot, error) {
	s, e := m.state(id)
	if e != nil {
		return Snapshot{}, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.snapshot()
	if info, err := os.Stat(filepath.Join(filepath.Dir(s.historyPath), "session.json")); err == nil {
		snapshot.UpdatedAt = info.ModTime()
	}
	snapshot.Title = s.effectiveTitle()
	return snapshot, nil
}

func (s *sessionState) effectiveTitle() string {
	if s.title != "" {
		return s.title
	}
	return strings.Join(strings.Fields(firstPrompt(s.historyPath)), " ")
}

func (s *sessionState) snapshot() Snapshot {
	hadEntries := s.entries != nil
	usageKnown := s.contextUsageKnown
	s.ensureCompactCountLocked()
	if !usageKnown {
		if usage, err := latestContextUsage(s.historyPath, s.leaf, s.model); err == nil {
			s.contextUsage, s.contextUsageKnown = usage, true
		}
	}
	// Lazy reconstruction is a read operation. Persisting it here would update
	// session.json's modification time, changing session ordering and the
	// default model simply by listing sessions. The next normal metadata save
	// persists the reconstructed values without altering activity semantics.
	if !hadEntries && !s.busy {
		s.releaseLocked()
	}
	p := make([]Permission, 0, len(s.pending))
	for _, w := range s.pending {
		p = append(p, w.p)
	}
	mode := s.permissionMode
	if mode == "" {
		mode = "yolo"
	}
	return Snapshot{ID: s.id, CWD: s.cwd, Model: s.model, Reasoning: s.reasoning, PermissionMode: mode, Leaf: s.leaf, TurnID: s.turnID, Text: s.text, Seq: s.eventSeq, Active: s.busy, Queued: len(s.queue), QueuedMessages: s.queuedPromptsLocked(), Pending: p, Backgrounds: s.backgroundsLocked(), CompactCount: s.compactCount, ContextUsage: append(json.RawMessage(nil), s.contextUsage...), ContextUsageKnown: s.contextUsageKnown}
}

func (s *sessionState) queuedPromptsLocked() []string {
	if len(s.queue) == 0 {
		return nil
	}
	out := make([]string, len(s.queue))
	for i, q := range s.queue {
		out[i] = q.prompt
	}
	return out
}

func (s *sessionState) publishQueueLocked() {
	b, _ := json.Marshal(map[string]any{"messages": s.queuedPromptsLocked()})
	s.publishLocked(Event{Type: "queue", SessionID: s.id, Data: b})
}

func (s *sessionState) ensureCompactCountLocked() {
	if s.compactCountKnown {
		return
	}
	if err := s.loadLocked(); err != nil {
		return
	}
	s.recountCompactionsLocked()
}

func (s *sessionState) recountCompactionsLocked() {
	s.compactCount = 0
	chain := s.activeChain()
	failedTurns := failedTurnsFromChain(chain)
	for _, entry := range chain {
		ev := entry.Event()
		if ev.TurnID != "" && failedTurns[ev.TurnID] {
			continue
		}
		if ev.Status == string(StatusFailed) || ev.Status == string(StatusDiscarded) {
			continue
		}
		if entry.Type == "summary" {
			s.compactCount++
		}
	}
	s.compactCountKnown = true
}
func (s *sessionState) loadLocked() error {
	if s.entries != nil {
		return nil
	}
	x, e := ReadHistory(s.historyPath)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	s.entries = x
	if s.eventSeq < s.seq {
		s.eventSeq = s.seq
	}
	for _, entry := range s.entries {
		if seq := entryEventSeq(entry); seq > s.eventSeq {
			s.eventSeq = seq
		}
	}
	return nil
}

// releaseLocked drops the transient history slice once no turn needs it. The
// durable JSONL file remains authoritative and is re-scanned on demand.
func (s *sessionState) releaseLocked() {
	if !s.busy {
		s.entries = nil
	}
}
func (s *sessionState) saveMeta() error {
	if _, err := os.Stat(filepath.Dir(s.historyPath)); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	qp := make([]queuedPersist, 0, len(s.queue))
	for _, q := range s.queue {
		qp = append(qp, queuedPersist{q.id, q.prompt, q.images})
	}
	s.ensureCompactCountLocked()
	var compactCount *int
	if s.compactCountKnown {
		compactCount = &s.compactCount
	}
	b, _ := json.Marshal(sessionMeta{ID: s.id, CWD: s.cwd, Model: s.model, Reasoning: s.reasoning, PermissionMode: s.permissionMode, Title: s.title, Leaf: s.leaf, Seq: s.seq, EventSeq: s.eventSeq, Text: s.text, Seen: s.seen, Queued: qp, Steers: s.steers, Compact: s.forceCompact, CompactCount: compactCount, ContextUsage: s.contextUsage, ContextUsageKnown: s.contextUsageKnown})
	p := filepath.Join(filepath.Dir(s.historyPath), "session.json")
	tmp := p + ".tmp"
	if e := os.WriteFile(tmp, append(b, '\n'), 0600); e != nil {
		return e
	}
	return os.Rename(tmp, p)
}

func (m *Manager) Subscribe(id string, after uint64) (Snapshot, <-chan Event, func(), error) {
	return m.subscribe(id, after, 0)
}

// SubscribeRecent bounds initial replay while keeping snapshot and live
// subscription atomic; reconnects use the normal event cursor.
func (m *Manager) SubscribeRecent(id string, limit int) (Snapshot, <-chan Event, func(), error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	return m.subscribe(id, 0, limit)
}

// SubscribeWindow captures a small recent viewport and installs the live
// subscriber while holding the same session lock, so no event is lost at
// the boundary between the snapshot and subsequent notifications.
func (m *Manager) SubscribeWindow(id string, width, height int) (Snapshot, []Event, <-chan Event, func(), error) {
	s, err := m.state(id)
	if err != nil {
		return Snapshot{}, nil, nil, nil, err
	}
	s.mu.Lock()
	events, err := recentWindowForLeaf(s.historyPath, s.leaf, s.seq > 0, width, height)
	if err != nil {
		s.mu.Unlock()
		return Snapshot{}, nil, nil, nil, err
	}
	events = append(events, s.activeStepEventsAfterLocked(0)...)
	ch := make(chan Event, 512)
	s.nextSub++
	n := s.nextSub
	s.subs[n] = ch
	snapshot := s.snapshot()
	snapshot.Title = s.effectiveTitle()
	s.mu.Unlock()
	m.touch(s)
	return snapshot, events, ch, func() {
		s.mu.Lock()
		if current := s.subs[n]; current != nil {
			delete(s.subs, n)
			close(current)
		}
		idle := s.eligibleForEvictionLocked()
		s.mu.Unlock()
		if idle {
			m.evictIfNeeded()
		}
	}, nil
}

func (m *Manager) subscribe(id string, after uint64, recent int) (Snapshot, <-chan Event, func(), error) {
	s, e := m.state(id)
	if e != nil {
		return Snapshot{}, nil, nil, e
	}
	s.mu.Lock()
	if e := s.loadLocked(); e != nil {
		s.mu.Unlock()
		return Snapshot{}, nil, nil, e
	}
	entries := s.activeEntries()
	if recent > 0 && len(entries) > recent {
		start := len(entries) - recent
		// Keep a turn together when the tail boundary falls in the middle of
		// its tools or a pending permission. The active turn can legitimately
		// be larger than the normal tail limit.
		turn := entries[start].Event().TurnID
		if turn != "" {
			for start > 0 && entries[start-1].Event().TurnID == turn {
				start--
			}
		}
		if s.busy && s.turnID != "" {
			for start > 0 && entries[start-1].Event().TurnID == s.turnID {
				start--
			}
		}
		seq := entryEventSeq(entries[start])
		if seq > 0 {
			after = seq - 1
		}
	}
	replay := eventsAfterEntries(entries, after)
	replay = append(replay, s.activeStepEventsAfterLocked(after)...)
	c := make(chan Event, len(replay)+64)
	for _, x := range replay {
		select {
		case c <- x:
		default:
		}
	}
	if !s.busy {
		s.releaseLocked()
	}
	s.nextSub++
	n := s.nextSub
	s.subs[n] = c
	snap := s.snapshot()
	s.mu.Unlock()
	m.touch(s)
	return snap, c, func() {
		s.mu.Lock()
		if ch := s.subs[n]; ch != nil {
			delete(s.subs, n)
			close(ch)
		}
		idle := s.eligibleForEvictionLocked()
		s.mu.Unlock()
		if idle {
			m.evictIfNeeded()
		}
	}, nil
}
func (s *sessionState) eventsAfter(after uint64) []Event {
	return eventsAfterEntries(s.entries, after)
}

func eventsAfterEntries(entries []Entry, after uint64) []Event {
	out := make([]Event, 0)
	for _, e := range entries {
		if seq := entryEventSeq(e); seq > after {
			ev := e.Event()
			if ev.Seq == 0 {
				ev.Seq = seq
			}
			out = append(out, ev)
		}
	}
	return out
}

func entryEventSeq(e Entry) uint64 {
	if e.EventData != nil && e.EventData.Seq != 0 {
		return e.EventData.Seq
	}
	return e.Seq
}

func (m *Manager) Submit(id, requestID, prompt, mode string) (string, error) {
	return m.SubmitImages(id, requestID, prompt, mode, nil)
}

func (m *Manager) SubmitImages(id, requestID, prompt, mode string, images []Image) (string, error) {
	var size int
	for _, image := range images {
		size += len(image.Data)
		if len(image.Data) == 0 || (image.MediaType != "image/png" && image.MediaType != "image/jpeg" && image.MediaType != "image/gif" && image.MediaType != "image/webp") || http.DetectContentType(image.Data) != image.MediaType {
			return "", errors.New("unsupported or empty image")
		}
	}
	if size > 4*1024*1024 {
		return "", errors.New("images exceed 4 MB total")
	}
	if len(images) > 0 && strings.EqualFold(mode, "steer") {
		return "", errors.New("images cannot be used in steer messages")
	}
	s, e := m.state(id)
	if e != nil {
		return "", e
	}
	s.mu.Lock()
	if e := s.ensureWritableLocked(); e != nil {
		s.mu.Unlock()
		return "", e
	}
	// A manager reconstructed from disk has no in-memory entries yet. Load the
	// durable branch before appending the new prompt, otherwise a compacted
	// turn after restart would receive only the new prompt as its history.
	if e := s.loadLocked(); e != nil {
		s.mu.Unlock()
		return "", e
	}
	if requestID != "" {
		if old := s.seen[requestID]; old != "" {
			s.mu.Unlock()
			m.touch(s)
			return old, nil
		}
	}
	tid, err := newID()
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	if requestID != "" {
		s.seen[requestID] = tid
		if e := s.saveMeta(); e != nil {
			delete(s.seen, requestID)
			s.mu.Unlock()
			return "", e
		}
	}
	if s.busy {
		oldQueue, oldSteers := len(s.queue), len(s.steers)
		if strings.EqualFold(mode, "steer") {
			s.steers = append(s.steers, prompt)
		} else {
			s.queue = append(s.queue, queued{tid, prompt, images})
		}
		if e := s.saveMeta(); e != nil {
			s.queue, s.steers = s.queue[:oldQueue], s.steers[:oldSteers]
			s.mu.Unlock()
			return "", e
		}
		if len(s.queue) != oldQueue {
			s.publishQueueLocked()
		} else if strings.EqualFold(mode, "steer") {
			s.publishLocked(Event{Type: "steer_queued", SessionID: s.id, TurnID: s.turnID, Text: prompt})
		}
		s.mu.Unlock()
		m.touch(s)
		return tid, nil
	}
	s.startLocked(tid, prompt, images)
	s.mu.Unlock()
	m.touch(s)
	return tid, nil
}

// ClearQueue removes all pending queued follow-up messages for the session.
func (m *Manager) ClearQueue(id string) error {
	s, err := m.state(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if err := s.ensureWritableLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	if len(s.queue) == 0 {
		s.mu.Unlock()
		m.touch(s)
		return nil
	}
	old := s.queue
	s.queue = nil
	if err := s.saveMeta(); err != nil {
		s.queue = old
		s.mu.Unlock()
		return err
	}
	s.publishQueueLocked()
	s.mu.Unlock()
	m.touch(s)
	return nil
}

// Compact toggles manual compaction for the next turn and returns the new state.
func (m *Manager) Compact(id string) (bool, error) {
	s, err := m.state(id)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	if err := s.ensureWritableLocked(); err != nil {
		s.mu.Unlock()
		return false, err
	}
	s.forceCompact = !s.forceCompact
	if err := s.saveMeta(); err != nil {
		s.forceCompact = !s.forceCompact
		s.mu.Unlock()
		return false, err
	}
	fc := s.forceCompact
	s.mu.Unlock()
	m.touch(s)
	return fc, nil
}

func (s *sessionState) ensureWritableLocked() error {
	if s.writeErr != nil {
		return s.writeErr
	}
	if s.file == nil {
		if e := os.MkdirAll(filepath.Dir(s.historyPath), 0700); e != nil {
			s.writeErr = e
			return e
		}
		h, e := OpenHistory(s.historyPath)
		if e != nil {
			s.writeErr = e
			return e
		}
		s.file = h
	}
	return nil
}

func (s *sessionState) startLocked(tid, prompt string, images []Image) {
	s.busy = true
	s.turnID = tid
	s.text = ""
	s.activeStep = nil
	s.committedTurnText = ""
	s.lastStepMessageID = ""
	s.lastStepAttempt = 0
	s.nextStepIndex = 0
	s.summarySeq = 0
	s.steerSeq = 0
	s.turnStartedAt = time.Now().UTC()
	s.toolStarts = make(map[string]time.Time)
	s.turnToolMS = 0
	var data json.RawMessage
	if len(images) > 0 {
		data, _ = json.Marshal(struct {
			Images []Image `json:"images"`
		}{images})
	}
	entry := Entry{ID: tid, ParentID: s.leaf, Role: "user", Text: prompt, Type: "message", Data: data, MessageID: tid + ":user", Status: string(StatusComplete)}
	if len(images) > 0 {
		entry.EventData = &Event{Type: "message", Role: "user", Text: prompt, MessageID: tid + ":user", Status: string(StatusComplete)}
	}
	s.appendLocked(entry)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.wg.Add(1)
	go s.run(ctx, tid, prompt, images)
}
func (s *sessionState) run(ctx context.Context, tid, prompt string, images []Image) {
	defer s.wg.Done()
	s.mu.Lock()
	r := s.runner
	cwd, model, reasoning := s.cwd, s.model, s.reasoning
	hist := s.messages()
	forceCompact := s.forceCompact
	s.forceCompact = false
	_ = s.saveMeta()
	s.mu.Unlock()
	if r == nil {
		s.finish(tid, nil)
		return
	}
	var promptSeq uint64
	if len(hist) > 0 && hist[len(hist)-1].Role == "user" && hist[len(hist)-1].Text == prompt {
		promptSeq = hist[len(hist)-1].Seq
		hist = hist[:len(hist)-1]
	}
	var lastContextUsed int64
	if s.contextUsageKnown && len(s.contextUsage) > 0 {
		var u struct {
			ContextUsed int64  `json:"context_used"`
			UsageModel  string `json:"usage_model"`
		}
		if json.Unmarshal(s.contextUsage, &u) == nil && u.ContextUsed > 0 && (u.UsageModel == "" || u.UsageModel == model) {
			lastContextUsed = u.ContextUsed
		}
	}
	req := Request{PromptCache: &s.promptCache, SessionID: s.id, CWD: cwd, Model: model, Reasoning: reasoning, Prompt: prompt, Images: images, PromptSeq: promptSeq, History: hist, ForceCompact: forceCompact, LastContextUsed: lastContextUsed, DrainSteer: func() []string {
		s.mu.Lock()
		defer s.mu.Unlock()
		x := append([]string(nil), s.steers...)
		s.steers = nil
		return x
	}, Authorize: func(c context.Context, tool, description string) (bool, error) {
		return s.authorize(c, tool, description)
	}, StartBackground: func(command string) (string, error) {
		bg, e := s.startBackground(command)
		if e != nil {
			return "", e
		}
		return bg.ID, nil
	}}
	compacted := false
	err := r.Run(ctx, req, func(e Event) {
		s.mu.Lock()
		defer s.mu.Unlock()
		e.SessionID = s.id
		e.TurnID = tid
		switch e.Type {
		case "message_start":
			if s.activeStep != nil {
				s.commitActiveStepLocked(StatusComplete)
			}
			stepIdx := s.nextStepIndex
			var meta struct {
				StepIndex *int `json:"stepIndex"`
			}
			if len(e.Data) > 0 && json.Unmarshal(e.Data, &meta) == nil && meta.StepIndex != nil {
				stepIdx = *meta.StepIndex
			}
			s.nextStepIndex = stepIdx + 1
			attempt := e.Attempt
			if attempt <= 0 {
				attempt = 1
			}
			msgID := fmt.Sprintf("%s:s%d", tid, stepIdx)
			s.activeStep = &activeStep{
				MessageID: msgID,
				TurnID:    tid,
				StepIndex: stepIdx,
				Attempt:   attempt,
				Status:    StatusStreaming,
				startedAt: time.Now().UTC(),
			}
			s.lastStepMessageID = msgID
			s.lastStepAttempt = attempt
			e.MessageID = msgID
			e.Attempt = attempt
			e.Status = string(StatusStreaming)
			published := s.publishLocked(e)
			s.activeStep.StartSeq = published.Seq
			s.text = s.currentSnapshotTextLocked()
			return

		case "message_reset":
			if s.activeStep == nil {
				s.ensureActiveStepLocked(tid)
			}
			step := s.activeStep
			step.text = ""
			step.items = nil
			step.liveEvents = nil
			step.providerExecutedTools = nil
			step.startedAt = time.Now().UTC()
			if e.Attempt > step.Attempt {
				step.Attempt = e.Attempt
			} else {
				step.Attempt++
			}
			step.Status = StatusRetrying
			s.lastStepAttempt = step.Attempt
			e.MessageID = step.MessageID
			e.Attempt = step.Attempt
			e.Status = string(StatusRetrying)
			published := s.publishLocked(e)
			step.ResetSeq = published.Seq
			step.LastReset = &published
			s.text = s.currentSnapshotTextLocked()
			return

		case "message_end":
			if s.activeStep == nil {
				return
			}
			status := MessageStatus(e.Status)
			if status == "" {
				status = StatusComplete
			}
			msgID := s.activeStep.MessageID
			attempt := s.activeStep.Attempt
			s.commitActiveStepLocked(status)
			e.MessageID = msgID
			e.Attempt = attempt
			e.Status = string(status)
			s.publishLocked(e)
			s.text = s.currentSnapshotTextLocked()
			_ = s.saveMeta()
			return

		case "status":
			if s.activeStep != nil {
				if e.MessageID == "" {
					e.MessageID = s.activeStep.MessageID
				}
				if e.Attempt == 0 {
					e.Attempt = s.activeStep.Attempt
				}
			}
			s.publishLocked(e)
			return

		case "summary":
			compacted = true
			if s.activeStep != nil {
				msgID := s.activeStep.MessageID
				attempt := s.activeStep.Attempt
				s.commitActiveStepLocked(StatusComplete)
				s.publishLocked(Event{Type: "message_end", SessionID: s.id, TurnID: tid, MessageID: msgID, Attempt: attempt, Status: string(StatusComplete)})
			}
			s.summarySeq++
			e.MessageID = fmt.Sprintf("%s:summary:%d", tid, s.summarySeq)
			e.Status = string(StatusComplete)
			if e.Role == "" {
				e.Role = "user"
			}
			s.appendLocked(Entry{ID: fmt.Sprintf("%d", s.seq+1), ParentID: s.leaf, Role: e.Role, Text: e.Text, Type: e.Type, Data: e.Data, MessageID: e.MessageID, Status: e.Status, EventData: &e})
			return

		case "steer":
			if s.activeStep != nil {
				msgID := s.activeStep.MessageID
				attempt := s.activeStep.Attempt
				s.commitActiveStepLocked(StatusComplete)
				s.publishLocked(Event{Type: "message_end", SessionID: s.id, TurnID: tid, MessageID: msgID, Attempt: attempt, Status: string(StatusComplete)})
			}
			s.steerSeq++
			e.MessageID = fmt.Sprintf("%s:steer:%d", tid, s.steerSeq)
			e.Status = string(StatusComplete)
			if e.Role == "" {
				e.Role = "user"
			}
			s.appendLocked(Entry{ID: fmt.Sprintf("%d", s.seq+1), ParentID: s.leaf, Role: e.Role, Text: e.Text, Type: e.Type, Data: e.Data, MessageID: e.MessageID, Status: e.Status, EventData: &e})
			return

		case "tool_end":
			if (e.Type == "tool_end") && e.Timestamp == nil {
				now := time.Now().UTC()
				e.Timestamp = &now
			}
			if isProviderExecutedToolResult(e.Data) && s.activeStep != nil {
				step := s.activeStep
				step.Status = StatusStreaming
				e.MessageID = step.MessageID
				e.Attempt = step.Attempt
				s.trackToolTimingLocked(e)
				step.flushTextLocked()
				published := s.publishLocked(e)
				step.liveEvents = append(step.liveEvents, published)
				step.items = append(step.items, stepItem{event: &published})
				if id := toolResultCallID(e.Data); id != "" {
					step.providerExecutedTools = append(step.providerExecutedTools, id)
				}
				s.text = s.currentSnapshotTextLocked()
				return
			}
			if s.activeStep != nil {
				msgID := s.activeStep.MessageID
				attempt := s.activeStep.Attempt
				s.commitActiveStepLocked(StatusComplete)
				s.publishLocked(Event{Type: "message_end", SessionID: s.id, TurnID: tid, MessageID: msgID, Attempt: attempt, Status: string(StatusComplete)})
			}
			if s.lastStepMessageID != "" {
				e.MessageID = s.lastStepMessageID
				e.Attempt = s.lastStepAttempt
			}
			e.Status = string(StatusComplete)
			s.trackToolTimingLocked(e)
			s.appendLocked(Entry{ID: fmt.Sprintf("%d", s.seq+1), ParentID: s.leaf, Role: "assistant", Text: e.Text, Type: e.Type, Data: e.Data, MessageID: e.MessageID, Attempt: e.Attempt, Status: e.Status, EventData: &e})
			return

		case "text", "delta", "token", "reasoning_start", "reasoning_delta", "reasoning_end", "reasoning_usage", "tool_start", "tool_input", "usage", "tool":
			if s.activeStep == nil {
				s.ensureActiveStepLocked(tid)
			}
			step := s.activeStep
			step.Status = StatusStreaming
			e.MessageID = step.MessageID
			e.Attempt = step.Attempt
			if e.Type == "usage" {
				var data map[string]any
				if json.Unmarshal(e.Data, &data) == nil && data != nil {
					data["usage_model"] = model
					e.Data, _ = json.Marshal(data)
				}
			}
			if (e.Type == "tool_start" || e.Type == "tool") && e.Timestamp == nil {
				now := time.Now().UTC()
				e.Timestamp = &now
			}
			s.trackToolTimingLocked(e)
			switch e.Type {
			case "text", "delta", "token":
				step.text += e.Text
				published := s.publishLocked(e)
				step.liveEvents = append(step.liveEvents, published)
				s.text = s.currentSnapshotTextLocked()
			case "reasoning_start", "reasoning_delta":
				if e.Type == "reasoning_start" {
					step.flushTextLocked()
				}
				published := s.publishLocked(e)
				step.liveEvents = append(step.liveEvents, published)
			default:
				if e.Type == "tool_start" || e.Type == "tool_input" || e.Type == "tool" {
					step.flushTextLocked()
				}
				published := s.publishLocked(e)
				step.liveEvents = append(step.liveEvents, published)
				step.items = append(step.items, stepItem{event: &published})
				s.text = s.currentSnapshotTextLocked()
			}
			return

		default:
			if s.activeStep != nil {
				msgID := s.activeStep.MessageID
				attempt := s.activeStep.Attempt
				s.commitActiveStepLocked(StatusComplete)
				s.publishLocked(Event{Type: "message_end", SessionID: s.id, TurnID: tid, MessageID: msgID, Attempt: attempt, Status: string(StatusComplete)})
			}
			if e.MessageID == "" && s.lastStepMessageID != "" {
				e.MessageID = s.lastStepMessageID
				e.Attempt = s.lastStepAttempt
			}
			role := e.Role
			if role == "" {
				role = "assistant"
			}
			s.appendLocked(Entry{ID: fmt.Sprintf("%d", s.seq+1), ParentID: s.leaf, Role: role, Text: e.Text, Type: e.Type, Data: e.Data, MessageID: e.MessageID, Attempt: e.Attempt, Status: e.Status, EventData: &e})
			return
		}
	})
	if forceCompact && !compacted && err != nil {
		err = fmt.Errorf("%w (scheduled compaction did not run; use /compact to reschedule)", err)
	}
	s.finish(tid, err)
}

func (step *activeStep) flushTextLocked() {
	if step == nil || step.text == "" {
		return
	}
	step.items = append(step.items, stepItem{text: step.text})
	step.text = ""
}

func (s *sessionState) ensureActiveStepLocked(tid string) {
	if s.activeStep != nil {
		return
	}
	stepIdx := s.nextStepIndex
	s.nextStepIndex = stepIdx + 1
	msgID := fmt.Sprintf("%s:s%d", tid, stepIdx)
	s.activeStep = &activeStep{
		MessageID: msgID,
		TurnID:    tid,
		StepIndex: stepIdx,
		Attempt:   1,
		Status:    StatusStreaming,
		startedAt: time.Now().UTC(),
	}
	s.lastStepMessageID = msgID
	s.lastStepAttempt = 1
	published := s.publishLocked(Event{
		Type:      "message_start",
		SessionID: s.id,
		TurnID:    tid,
		MessageID: msgID,
		Attempt:   1,
		Status:    string(StatusStreaming),
		Data:      json.RawMessage(fmt.Sprintf(`{"stepIndex":%d}`, stepIdx)),
	})
	s.activeStep.StartSeq = published.Seq
}

func (s *sessionState) currentSnapshotTextLocked() string {
	if s.activeStep == nil {
		return s.committedTurnText
	}
	var b strings.Builder
	b.WriteString(s.committedTurnText)
	for _, item := range s.activeStep.items {
		if item.event == nil && item.text != "" {
			b.WriteString(item.text)
		}
	}
	b.WriteString(s.activeStep.text)
	return b.String()
}

func (s *sessionState) activeStepEventsAfterLocked(after uint64) []Event {
	step := s.activeStep
	if step == nil {
		return nil
	}
	var out []Event
	startEv := Event{
		Seq:       step.StartSeq,
		Type:      "message_start",
		SessionID: s.id,
		TurnID:    step.TurnID,
		MessageID: step.MessageID,
		Attempt:   step.Attempt,
		Status:    string(step.Status),
		Data:      json.RawMessage(fmt.Sprintf(`{"stepIndex":%d}`, step.StepIndex)),
	}
	if after > 0 {
		if step.ResetSeq > after && step.LastReset != nil {
			out = append(out, *step.LastReset)
			out = append(out, step.liveEvents...)
			return out
		}
		if step.StartSeq > after {
			out = append(out, startEv)
		}
		for _, ev := range step.liveEvents {
			if ev.Seq > after {
				out = append(out, ev)
			}
		}
		return out
	}
	if step.StartSeq > 0 {
		out = append(out, startEv)
	}
	if step.Status == StatusRetrying && step.LastReset != nil && len(step.liveEvents) == 0 {
		out = append(out, *step.LastReset)
		return out
	}
	out = append(out, coalesceLiveEvents(step.liveEvents)...)
	return out
}

func coalesceLiveEvents(events []Event) []Event {
	if len(events) == 0 {
		return nil
	}
	out := make([]Event, 0, len(events))
	for _, ev := range events {
		if n := len(out); n > 0 {
			prev := &out[n-1]
			if isTextEventType(ev.Type) && isTextEventType(prev.Type) && prev.MessageID == ev.MessageID && prev.Attempt == ev.Attempt {
				prev.Text += ev.Text
				prev.Seq = ev.Seq
				continue
			}
			if ev.Type == "reasoning_delta" && prev.Type == "reasoning_delta" && prev.MessageID == ev.MessageID && prev.Attempt == ev.Attempt && reasoningID(prev.Data) == reasoningID(ev.Data) {
				prev.Text += ev.Text
				prev.Seq = ev.Seq
				continue
			}
		}
		out = append(out, ev)
	}
	return out
}

func isTextEventType(t string) bool {
	return t == "delta" || t == "text" || t == "token"
}

func reasoningID(raw json.RawMessage) string {
	var d struct {
		ID string `json:"id"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &d) == nil {
		return d.ID
	}
	return ""
}

func isProviderExecutedToolResult(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var p struct {
		ProviderExecuted bool `json:"provider_executed"`
	}
	return json.Unmarshal(raw, &p) == nil && p.ProviderExecuted
}

func toolResultCallID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var p struct {
		ToolCallID string `json:"tool_call_id"`
	}
	if json.Unmarshal(raw, &p) == nil {
		return p.ToolCallID
	}
	return ""
}

func (s *sessionState) commitActiveStepLocked(status MessageStatus) {
	step := s.activeStep
	if step == nil {
		return
	}
	if status == "" {
		status = StatusComplete
	}
	step.flushTextLocked()
	s.activeStep = nil
	s.lastStepMessageID = step.MessageID
	s.lastStepAttempt = step.Attempt

	for _, item := range step.items {
		if item.event != nil {
			ev := *item.event
			ev.MessageID = step.MessageID
			ev.Attempt = step.Attempt
			ev.Status = string(status)
			role := ev.Role
			if role == "" {
				role = "assistant"
			}
			s.appendPersistedOnlyLocked(Entry{
				ID:        fmt.Sprintf("%d", s.seq+1),
				ParentID:  s.leaf,
				Role:      role,
				Text:      ev.Text,
				Type:      ev.Type,
				Data:      ev.Data,
				MessageID: step.MessageID,
				Attempt:   step.Attempt,
				Status:    string(status),
				EventData: &ev,
			})
			continue
		}
		if item.text != "" {
			if status == StatusComplete {
				s.committedTurnText += item.text
			}
			ev := Event{
				Type:      "message",
				SessionID: s.id,
				TurnID:    step.TurnID,
				MessageID: step.MessageID,
				Attempt:   step.Attempt,
				Status:    string(status),
				Role:      "assistant",
				Text:      item.text,
				Data:      json.RawMessage(`{"segment":true}`),
			}
			s.appendPersistedOnlyLocked(Entry{
				Role:      "assistant",
				Text:      item.text,
				Type:      "message",
				Data:      json.RawMessage(`{"segment":true}`),
				MessageID: step.MessageID,
				Attempt:   step.Attempt,
				Status:    string(status),
				EventData: &ev,
			})
		}
	}
	_ = s.saveMeta()
}

// trackToolTimingLocked records the wall time of each tool call so the turn
// total can report how much of it was spent executing tools.
func (s *sessionState) trackToolTimingLocked(e Event) {
	if s.toolStarts == nil {
		return
	}
	var data map[string]any
	if len(e.Data) > 0 && json.Unmarshal(e.Data, &data) != nil {
		return
	}
	switch e.Type {
	case "tool_start", "tool_input":
		id, _ := data["id"].(string)
		if id == "" {
			id, _ = data["tool_call_id"].(string)
		}
		if id != "" {
			if _, ok := s.toolStarts[id]; !ok {
				s.toolStarts[id] = time.Now().UTC()
			}
		}
	case "tool_end":
		id, _ := data["tool_call_id"].(string)
		if id == "" {
			id, _ = data["id"].(string)
		}
		if start, ok := s.toolStarts[id]; ok {
			s.turnToolMS += max(0, time.Since(start).Milliseconds())
			delete(s.toolStarts, id)
		}
	}
}

func (s *sessionState) finish(tid string, err error) {
	s.mu.Lock()
	if s.turnID != tid {
		s.mu.Unlock()
		return
	}
	status := "completed"
	if errors.Is(err, context.Canceled) {
		status = "cancelled"
	} else if err != nil {
		status = "error"
	}
	if s.activeStep != nil {
		stepStatus := StatusComplete
		if status != "completed" {
			stepStatus = StatusFailed
		}
		msgID := s.activeStep.MessageID
		attempt := s.activeStep.Attempt
		hasContent := len(s.activeStep.items) > 0 || s.activeStep.text != ""
		if hasContent || stepStatus == StatusComplete {
			s.commitActiveStepLocked(stepStatus)
		} else {
			s.activeStep = nil
		}
		s.publishLocked(Event{
			Type:      "message_end",
			SessionID: s.id,
			TurnID:    tid,
			MessageID: msgID,
			Attempt:   attempt,
			Status:    string(stepStatus),
		})
	}
	s.text = s.committedTurnText
	s.committedTurnText = ""
	if status == "error" {
		var ce *CategorizedError
		var info ErrorInfo
		if errors.As(err, &ce) && ce != nil {
			info = ce.Info
		} else {
			info = ErrorInfo{Category: "internal", Message: err.Error()}
		}
		errData, _ := json.Marshal(info)
		s.appendLocked(Entry{Role: "system", Text: err.Error(), Type: "error", Data: errData})
	}
	// Report the total turn duration (LLM plus tool execution) so frontends
	// can render it after the whole turn ends, plus the portion spent in
	// tools.
	turnFields := map[string]any{"status": status}
	if !s.turnStartedAt.IsZero() {
		turnFields["duration_ms"] = max(0, time.Since(s.turnStartedAt).Milliseconds())
	}
	if s.turnToolMS > 0 {
		turnFields["tools_ms"] = s.turnToolMS
	}
	turnData, _ := json.Marshal(turnFields)
	s.appendLocked(Entry{Type: "turn_end", Text: status, Data: turnData})
	if status == "error" {
		s.recountCompactionsLocked()
		s.recomputeContextUsageLocked()
	}
	s.busy = false
	s.cancel = nil
	s.turnID = ""
	if len(s.queue) > 0 && !s.stopping {
		q := s.queue[0]
		s.queue = s.queue[1:]
		s.publishQueueLocked()
		s.startLocked(q.id, q.prompt, q.images)
	} else {
		s.releaseLocked()
	}
	_ = s.saveMeta()
	idle := s.eligibleForEvictionLocked()
	mgr := s.mgr
	s.mu.Unlock()
	if idle && mgr != nil {
		mgr.evictIfNeeded()
	}
}
func (s *sessionState) activeChain() []Entry {
	byID := make(map[string][]int, len(s.entries))
	for i, e := range s.entries {
		byID[e.ID] = append(byID[e.ID], i)
	}
	var chain []Entry
	// Resolve each parent to the nearest earlier occurrence. Older permission
	// results reused the request ID, so looking up the last occurrence globally
	// creates a self-loop and prevents the next turn from ever starting.
	for id, before := s.leaf, len(s.entries); id != ""; {
		positions := byID[id]
		i := sort.SearchInts(positions, before) - 1
		if i < 0 {
			break
		}
		before = positions[i]
		e := s.entries[before]
		chain = append(chain, e)
		id = e.ParentID
	}
	return chain
}

func (s *sessionState) activeEntries() []Entry {
	chain := s.activeChain()
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

func failedTurnsFromChain(chain []Entry) map[string]bool {
	failedTurns := make(map[string]bool)
	for _, e := range chain {
		if e.Type == "turn_end" && e.Text == "error" {
			if tid := e.Event().TurnID; tid != "" {
				failedTurns[tid] = true
			}
		}
	}
	return failedTurns
}

func (s *sessionState) messages() []Message {
	chain := s.activeChain()
	failedTurns := failedTurnsFromChain(chain)
	failedMsgs := make(map[string]bool)
	for _, e := range chain {
		ev := e.Event()
		if (ev.Status == string(StatusFailed) || ev.Status == string(StatusDiscarded)) && ev.MessageID != "" {
			failedMsgs[ev.MessageID] = true
		}
	}
	out := make([]Message, 0, len(chain))
	type toolCall struct{ Name, Input string }
	calls := make(map[string]toolCall)
	for i := len(chain) - 1; i >= 0; i-- {
		e := chain[i]
		ev := e.Event()
		if tid := ev.TurnID; tid != "" && failedTurns[tid] {
			continue
		}
		if ev.Status == string(StatusFailed) || ev.Status == string(StatusDiscarded) || (ev.MessageID != "" && failedMsgs[ev.MessageID]) {
			continue
		}
		switch e.Type {
		case "tool_input":
			var call struct{ ID, Name, Input string }
			if json.Unmarshal(e.Event().Data, &call) == nil && call.ID != "" && call.Name != "" && json.Valid([]byte(call.Input)) {
				calls[call.ID] = toolCall{Name: call.Name, Input: call.Input}
			}
		case "tool_end", "tool":
			var result struct {
				Data struct {
					ID     string `json:"tool_call_id"`
					Result struct {
						Type string `json:"type"`
						Data struct {
							Text  string `json:"text"`
							Error string `json:"error"`
						} `json:"data"`
					} `json:"result"`
				} `json:"data"`
			}
			if json.Unmarshal(e.Event().Data, &result) == nil {
				if call, ok := calls[result.Data.ID]; ok && (result.Data.Result.Type == "text" || result.Data.Result.Type == "error") {
					content := result.Data.Result.Data.Text
					failed := result.Data.Result.Type == "error"
					if failed {
						content = result.Data.Result.Data.Error
					}
					out = append(out, Message{Role: "tool", Text: content, ToolID: result.Data.ID, ToolName: call.Name, ToolInput: call.Input, ToolError: failed, Seq: e.Seq})
					delete(calls, result.Data.ID)
				}
			}
		case "message", "":
			if e.Role == "" {
				continue
			}
			var attachments struct {
				Images []Image `json:"images"`
			}
			if e.Role == "user" {
				_ = json.Unmarshal(e.Data, &attachments)
			}
			out = append(out, Message{Role: e.Role, Text: e.Text, Seq: e.Seq, Images: attachments.Images})
		case "summary":
			if e.Text != "" {
				var data CheckpointCoverage
				_ = json.Unmarshal(e.Event().Data, &data)
				filtered := make([]Message, 0, len(out)+1)
				for _, msg := range out {
					if msg.Summary || (msg.Role == "tool" && data.Tools[msg.ToolID]) || (data.CoveredSeq > 0 && msg.Seq > 0 && msg.Seq <= data.CoveredSeq) {
						continue
					}
					filtered = append(filtered, msg)
				}
				out = append([]Message{{Role: "user", Text: e.Text, Seq: data.CoveredSeq, Summary: true}}, filtered...)
			}
		case "steer":
			if e.Text != "" {
				out = append(out, Message{Role: "user", Text: e.Text, Seq: e.Seq})
			}
		}
	}
	return out
}

func (s *sessionState) publishLocked(e Event) Event {
	s.eventSeq++
	e.Seq = s.eventSeq
	for _, ch := range s.subs {
		select {
		case ch <- e:
		default:
			for n, candidate := range s.subs {
				if candidate == ch {
					delete(s.subs, n)
					close(ch)
					break
				}
			}
		}
	}
	return e
}

// authorize blocks until another frontend answers via ResolvePermission or
// the session turn's context is cancelled (explicit session/cancel or daemon
// shutdown). There is no arbitrary short timeout, and disconnecting a single
// frontend does not resolve or deny the request.
func (s *sessionState) authorize(ctx context.Context, tool, description string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	id, err := newID()
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	// Unconfigured sessions are fully open: only an explicit "ask" mode
	// pauses for approval. An unset mode behaves like "yolo".
	if s.permissionMode != "ask" {
		s.mu.Unlock()
		return true, nil
	}
	w := &permissionWait{p: Permission{ID: id, Tool: tool, Description: description}, ch: make(chan bool, 1)}
	s.pending[id] = w
	b, _ := json.Marshal(w.p)
	s.appendLocked(Entry{ID: id, Type: "permission", Text: description, Data: b})
	s.mu.Unlock()
	select {
	case ok := <-w.ch:
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return ok, nil
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return false, ctx.Err()
	}
}

// SetPermissionMode persists the session setting, including YOLO across restarts.
// Existing pending requests still require an explicit response.
func (m *Manager) SetPermissionMode(id, mode string) error {
	if mode != "ask" && mode != "yolo" {
		return errors.New("permission mode must be ask or yolo")
	}
	s, err := m.state(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	previous := s.permissionMode
	if err := os.MkdirAll(filepath.Dir(s.historyPath), 0700); err != nil {
		s.mu.Unlock()
		return err
	}
	s.permissionMode = mode
	if err := s.saveMeta(); err != nil {
		s.permissionMode = previous
		s.mu.Unlock()
		return err
	}
	data, _ := json.Marshal(map[string]string{"mode": mode})
	s.publishLocked(Event{Type: "permission_mode", SessionID: id, Data: data})
	s.mu.Unlock()
	m.touch(s)
	return nil
}

func (s *sessionState) appendPersistedOnlyLocked(e Entry) (Event, bool) {
	if s.file == nil {
		if err := s.ensureWritableLocked(); err != nil {
			return Event{}, false
		}
	}
	if e.Type == "summary" {
		s.contextUsage, s.contextUsageKnown = nil, true
		s.cacheInput, s.cacheRead, s.cacheWrite, s.cacheKnown = 0, 0, 0, false
		s.ensureCompactCountLocked()
		s.compactCount++
		var data map[string]json.RawMessage
		_ = json.Unmarshal(e.Data, &data)
		if data == nil {
			data = make(map[string]json.RawMessage)
		}
		data["compactCount"], _ = json.Marshal(s.compactCount)
		e.Data, _ = json.Marshal(data)
		if e.EventData != nil {
			e.EventData.Data = e.Data
		}
	}
	if e.Type == "usage" {
		var u struct {
			Model      string `json:"usage_model"`
			Used       *int64 `json:"context_used"`
			Max        int64  `json:"context_max"`
			Input      int64  `json:"input"`
			CacheRead  int64  `json:"cache_read"`
			CacheWrite int64  `json:"cache_write"`
			CacheKnown bool   `json:"cache_known"`
		}
		if json.Unmarshal(e.Data, &u) == nil && u.Used != nil && *u.Used > 0 && (u.Model == "" || u.Model == s.model) {
			if u.CacheKnown {
				// The cache hit rate is session-level, so cache counters
				// accumulate across the whole session, not just the latest
				// usage event.
				s.cacheInput += u.Input
				s.cacheRead += u.CacheRead
				s.cacheWrite += u.CacheWrite
				s.cacheKnown = true
				s.contextUsage = encodeContextUsage(*u.Used, u.Max, s.cacheInput, s.cacheRead, s.cacheWrite, s.cacheKnown)
			} else {
				s.contextUsage = encodeContextUsage(*u.Used, u.Max, 0, 0, 0, false)
			}
			s.contextUsageKnown = true
		}
	}
	s.seq++
	e.Seq = s.seq
	if e.ID == "" {
		e.ID = fmt.Sprintf("%d", e.Seq)
	}
	if e.ParentID == "" {
		e.ParentID = s.leaf
	}
	s.leaf = e.ID
	s.eventSeq++
	if e.EventData == nil {
		e.EventData = &Event{Type: e.Type, SessionID: s.id, TurnID: s.turnID, MessageID: e.MessageID, Attempt: e.Attempt, Status: e.Status, Text: e.Text, Data: e.Data, Role: e.Role}
	} else {
		e.EventData.SessionID = s.id
		if e.EventData.TurnID == "" {
			e.EventData.TurnID = s.turnID
		}
		if e.EventData.MessageID == "" {
			e.EventData.MessageID = e.MessageID
		}
		if e.EventData.Attempt == 0 {
			e.EventData.Attempt = e.Attempt
		}
		if e.EventData.Status == "" {
			e.EventData.Status = e.Status
		}
	}
	if e.MessageID == "" && e.EventData.MessageID != "" {
		e.MessageID = e.EventData.MessageID
	}
	if e.Attempt == 0 && e.EventData.Attempt != 0 {
		e.Attempt = e.EventData.Attempt
	}
	if e.Status == "" && e.EventData.Status != "" {
		e.Status = e.EventData.Status
	}
	if e.EventData.Timestamp == nil && (e.Type == "message" || e.Type == "turn_end") {
		now := time.Now().UTC()
		e.EventData.Timestamp = &now
	}
	e.EventData.Seq = s.eventSeq
	if s.file == nil {
		if s.writeErr == nil {
			s.writeErr = errors.New("session: cannot open history")
		}
	} else if err := s.file.Append(e); err != nil && s.writeErr == nil {
		s.writeErr = err
	}
	s.entries = append(s.entries, e)
	ev := e.Event()
	ev.SessionID = s.id
	if ev.TurnID == "" {
		ev.TurnID = s.turnID
	}
	return ev, true
}

func (s *sessionState) appendLocked(e Entry) {
	ev, ok := s.appendPersistedOnlyLocked(e)
	if !ok {
		return
	}
	_ = s.saveMeta()
	for _, ch := range s.subs {
		select {
		case ch <- ev:
		default:
			for n, candidate := range s.subs {
				if candidate == ch {
					delete(s.subs, n)
					close(ch)
					break
				}
			}
		}
	}
}

func (m *Manager) Cancel(id string) error {
	s, e := m.state(id)
	if e != nil {
		return e
	}
	s.mu.Lock()
	if e := s.loadLocked(); e != nil {
		s.mu.Unlock()
		return e
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.releaseLocked()
	s.mu.Unlock()
	m.touch(s)
	return nil
}
func (m *Manager) Configure(id, model, reasoning string) error {
	s, e := m.state(id)
	if e != nil {
		return e
	}
	s.mu.Lock()
	if s.model != model {
		s.contextUsage, s.contextUsageKnown = nil, true
	}
	s.model = model
	s.reasoning = reasoning
	_ = s.saveMeta()
	s.mu.Unlock()
	m.touch(s)
	return nil
}

// SetReasoning applies a validated selection only to the model it was checked against.
func (m *Manager) SetReasoning(id, model, reasoning string) error {
	s, err := m.state(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.model != model {
		s.mu.Unlock()
		return errors.New("session model changed; select reasoning again")
	}
	old := s.reasoning
	s.reasoning = reasoning
	if err := s.saveMeta(); err != nil {
		s.reasoning = old
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	m.touch(s)
	return nil
}
func (m *Manager) Switch(id, leaf string) error {
	s, e := m.state(id)
	if e != nil {
		return e
	}
	s.mu.Lock()
	if e := s.loadLocked(); e != nil {
		s.mu.Unlock()
		return e
	}
	if s.busy {
		s.mu.Unlock()
		return errors.New("session: cannot switch active branch while turn is running")
	}
	if leaf != "" {
		found := false
		for _, x := range s.entries {
			if x.ID == leaf {
				found = true
				break
			}
		}
		if !found {
			s.releaseLocked()
			s.mu.Unlock()
			return os.ErrNotExist
		}
	}
	s.leaf = leaf
	s.recountCompactionsLocked()
	s.recomputeContextUsageLocked()
	_ = s.saveMeta()
	s.releaseLocked()
	s.mu.Unlock()
	m.touch(s)
	return nil
}

func (s *sessionState) recomputeContextUsageLocked() {
	s.contextUsage, s.contextUsageKnown = nil, true
	s.cacheInput, s.cacheRead, s.cacheWrite, s.cacheKnown = 0, 0, 0, false
	chain := s.activeChain()
	failedTurns := failedTurnsFromChain(chain)
	var (
		usageSeen           bool
		usageUsed, usageMax int64
	)
	for i := len(chain) - 1; i >= 0; i-- {
		ev := chain[i].Event()
		if ev.TurnID != "" && failedTurns[ev.TurnID] {
			continue
		}
		if ev.Status == string(StatusFailed) || ev.Status == string(StatusDiscarded) {
			continue
		}
		if ev.Type == "summary" {
			usageSeen = false
			usageUsed, usageMax = 0, 0
			s.cacheInput, s.cacheRead, s.cacheWrite, s.cacheKnown = 0, 0, 0, false
			continue
		}
		if ev.Type != "usage" {
			continue
		}
		var u struct {
			Model      string `json:"usage_model"`
			Used       *int64 `json:"context_used"`
			Max        int64  `json:"context_max"`
			Input      int64  `json:"input"`
			CacheRead  int64  `json:"cache_read"`
			CacheWrite int64  `json:"cache_write"`
			CacheKnown bool   `json:"cache_known"`
		}
		if json.Unmarshal(ev.Data, &u) != nil || u.Used == nil || *u.Used <= 0 {
			continue
		}
		if u.Model != "" && s.model != "" && u.Model != s.model {
			continue
		}
		usageUsed, usageMax, usageSeen = *u.Used, u.Max, true
		if u.CacheKnown {
			s.cacheInput += u.Input
			s.cacheRead += u.CacheRead
			s.cacheWrite += u.CacheWrite
			s.cacheKnown = true
		}
	}
	if usageSeen {
		s.contextUsage = encodeContextUsage(usageUsed, usageMax, s.cacheInput, s.cacheRead, s.cacheWrite, s.cacheKnown)
	}
}
func (m *Manager) Fork(id, leaf string) (Snapshot, error) {
	return m.ForkAt(id, leaf, "")
}

// ForkAt creates an independent session from the source's active history
// branch.  The source remains untouched; cwd is replaced only when the caller
// supplies a non-empty value (ACP session/fork requires an absolute cwd).
func (m *Manager) ForkAt(id, leaf, cwd string) (Snapshot, error) {
	src, e := m.state(id)
	if e != nil {
		return Snapshot{}, e
	}
	src.mu.Lock()
	if e := src.loadLocked(); e != nil {
		src.mu.Unlock()
		return Snapshot{}, e
	}
	sourceCWD, model, reasoning, sourceTitle := src.cwd, src.model, src.reasoning, src.effectiveTitle()
	if sourceTitle == "" {
		sourceTitle = "(New conversation)"
	}
	forkTitle := "fork - " + sourceTitle
	if leaf == "" {
		leaf = src.leaf
	}
	// Resolve the chosen branch while holding the same lock as the snapshot.
	// activeChain handles older histories containing repeated IDs.
	originalLeaf := src.leaf
	src.leaf = leaf
	chain := src.activeChain()
	src.leaf = originalLeaf
	if leaf != "" && len(chain) == 0 {
		src.releaseLocked()
		src.mu.Unlock()
		return Snapshot{}, os.ErrNotExist
	}
	maxSeq := src.seq
	src.releaseLocked()
	src.mu.Unlock()
	if cwd == "" {
		cwd = sourceCWD
	}
	n, e := m.Create(cwd, model, reasoning)
	if e != nil {
		return Snapshot{}, e
	}
	dst, e := m.state(n.ID)
	if e != nil {
		return Snapshot{}, e
	}
	dst.mu.Lock()
	dst.title = forkTitle
	// Copied IDs are retained. Keep new generated IDs above the source's
	// sequence so a branch with gaps cannot later create duplicate IDs.
	dst.seq = maxSeq
	for i := len(chain) - 1; i >= 0; i-- {
		dst.appendLocked(chain[i])
		if dst.writeErr != nil {
			e = dst.writeErr
			break
		}
	}
	if e == nil && len(chain) == 0 {
		if err := dst.ensureWritableLocked(); err != nil {
			e = err
		} else {
			e = dst.saveMeta()
		}
	}
	dst.mu.Unlock()
	if e != nil {
		_ = m.Delete(n.ID)
		return Snapshot{}, e
	}
	return m.Get(n.ID)
}
func (m *Manager) PendingPermissions(id string) []Permission {
	s, e := m.state(id)
	if e != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	out := make([]Permission, 0, len(s.pending))
	for _, w := range s.pending {
		out = append(out, w.p)
	}
	return out
}

func (m *Manager) ResolvePermission(id, permissionID string, allow bool) error {
	s, e := m.state(id)
	if e != nil {
		return e
	}
	s.mu.Lock()
	w := s.pending[permissionID]
	if w == nil {
		s.mu.Unlock()
		return os.ErrNotExist
	}
	delete(s.pending, permissionID)
	w.ch <- allow
	data, _ := json.Marshal(map[string]string{"permissionId": permissionID})
	s.appendLocked(Entry{Type: "permission_result", Text: fmt.Sprintf("%t", allow), Data: data})
	s.mu.Unlock()
	m.touch(s)
	return nil
}
func (m *Manager) Busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		s.mu.Lock()
		b := s.busy || len(s.queue) > 0
		s.mu.Unlock()
		if b {
			return true
		}
	}
	return false
}
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	xs := make([]*sessionState, 0, len(m.sessions))
	for _, s := range m.sessions {
		xs = append(xs, s)
	}
	m.mu.Unlock()
	for _, s := range xs {
		s.mu.Lock()
		s.stopping = true
		if s.cancel != nil {
			s.cancel()
		}
		s.stopBackgroundsLocked()
		s.done = true
		for _, w := range s.pending {
			select {
			case w.ch <- false:
			default:
			}
		}
		s.mu.Unlock()
		s.wg.Wait()
		s.mu.Lock()
		for n, ch := range s.subs {
			delete(s.subs, n)
			close(ch)
		}
		var err error
		if s.file != nil {
			err = s.file.Close()
		}
		if err == nil {
			err = s.writeErr
		}
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return hex.EncodeToString(b), nil
}

// OnEvict registers a callback invoked when a session is evicted from memory
// or deleted so external subsystems can release per-session resources.
func (m *Manager) OnEvict(fn func(sessionID string)) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	m.onEvict = append(m.onEvict, fn)
	m.mu.Unlock()
}

// SetMaxResident sets the maximum number of idle resident sessions kept in
// memory (n <= 0 disables eviction) and evicts excess idle sessions.
func (m *Manager) SetMaxResident(n int) {
	m.mu.Lock()
	m.maxResident = n
	m.mu.Unlock()
	m.evictIfNeeded()
}

// ResidentCount returns the number of sessions currently resident in memory.
func (m *Manager) ResidentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, s := range m.sessions {
		if s.resident {
			count++
		}
	}
	return count
}

func (m *Manager) touch(s *sessionState) {
	if s == nil {
		return
	}
	m.mu.Lock()
	if m.closed || m.sessions[s.id] != s {
		m.mu.Unlock()
		return
	}
	m.useSeq++
	s.resident = true
	s.lastUsed = m.useSeq
	m.mu.Unlock()
	m.evictIfNeeded()
}

func (m *Manager) evictIfNeeded() {
	type evictCand struct {
		s       *sessionState
		seenSeq uint64
	}
	m.mu.Lock()
	if m.closed || m.maxResident <= 0 {
		m.mu.Unlock()
		return
	}
	var resident int
	var cands []evictCand
	for _, s := range m.sessions {
		if s.resident {
			resident++
			cands = append(cands, evictCand{s: s, seenSeq: s.lastUsed})
		}
	}
	need := resident - m.maxResident
	if need <= 0 {
		m.mu.Unlock()
		return
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].seenSeq < cands[j].seenSeq
	})
	hooks := append(([]func(string))(nil), m.onEvict...)
	m.mu.Unlock()

	evicted := 0
	for _, c := range cands {
		if evicted >= need {
			break
		}
		if m.evictCandidate(c.s, c.seenSeq, hooks) {
			evicted++
		}
	}
}

func (m *Manager) evictCandidate(cand *sessionState, seenSeq uint64, hooks []func(string)) bool {
	cand.mu.Lock()
	if !cand.eligibleForEvictionLocked() {
		cand.mu.Unlock()
		return false
	}
	if cand.file != nil {
		_ = cand.file.Close()
		cand.file = nil
	}
	cand.entries = nil
	cand.promptCache = PromptCache{}
	cand.toolStarts = nil
	for _, fn := range hooks {
		fn(cand.id)
	}
	cand.mu.Unlock()

	m.mu.Lock()
	if cand.lastUsed == seenSeq {
		cand.resident = false
	}
	m.mu.Unlock()
	return true
}

func (s *sessionState) hasRunningBackgroundLocked() bool {
	for _, job := range s.bgs {
		if job.bg.Running {
			return true
		}
	}
	return false
}

func (s *sessionState) eligibleForEvictionLocked() bool {
	return !s.stopping && !s.done && !s.busy &&
		len(s.queue) == 0 && len(s.steers) == 0 &&
		len(s.pending) == 0 && len(s.subs) == 0 &&
		!s.hasRunningBackgroundLocked()
}
