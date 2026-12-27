package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/mattn/go-runewidth"
)

type usageEventPayload struct {
	Model          string `json:"usage_model"`
	Used           *int64 `json:"context_used"`
	Max            int64  `json:"context_max"`
	Input          int64  `json:"input"`
	InputTotal     int64  `json:"input_total"`
	CacheRead      int64  `json:"cache_read"`
	CacheWrite     int64  `json:"cache_write"`
	Output         int64  `json:"output"`
	Reasoning      int64  `json:"reasoning"`
	Total          int64  `json:"total"`
	InputKnown     bool   `json:"input_known"`
	CacheKnown     bool   `json:"cache_known"`
	OutputKnown    bool   `json:"output_known"`
	ReasoningKnown bool   `json:"reasoning_known"`
	TotalKnown     bool   `json:"total_known"`
}

// usageAggregate accumulates session-level usage across steps/turns since the
// last compaction summary. Known flags use strict all-known propagation: if any
// usage event in the scope has a field unknown, the aggregate keeps it unknown
// rather than claiming full knowledge or fabricating zeros.
type usageAggregate struct {
	seen           bool
	used           int64
	max            int64
	input          int64
	inputTotal     int64
	cacheRead      int64
	cacheWrite     int64
	output         int64
	reasoning      int64
	total          int64
	inputKnown     bool
	cacheKnown     bool
	outputKnown    bool
	reasoningKnown bool
	totalKnown     bool
}

func (a *usageAggregate) reset() {
	*a = usageAggregate{}
}

func (a *usageAggregate) add(u usageEventPayload, updateContext bool) {
	if u.Used == nil || *u.Used <= 0 {
		return
	}
	if !a.seen {
		a.seen = true
		a.used = *u.Used
		a.max = u.Max
		a.inputKnown = u.InputKnown
		a.cacheKnown = u.CacheKnown
		a.outputKnown = u.OutputKnown
		a.reasoningKnown = u.ReasoningKnown
		a.totalKnown = u.TotalKnown
	} else {
		if updateContext {
			a.used = *u.Used
			a.max = u.Max
		}
		a.inputKnown = a.inputKnown && u.InputKnown
		a.cacheKnown = a.cacheKnown && u.CacheKnown
		a.outputKnown = a.outputKnown && u.OutputKnown
		a.reasoningKnown = a.reasoningKnown && u.ReasoningKnown
		a.totalKnown = a.totalKnown && u.TotalKnown
	}
	if u.CacheKnown {
		a.input += u.Input
		a.cacheRead += u.CacheRead
		a.cacheWrite += u.CacheWrite
	}
	if u.InputKnown {
		if u.InputTotal > 0 || (u.Input == 0 && u.CacheRead == 0 && u.CacheWrite == 0) {
			a.inputTotal += u.InputTotal
		} else {
			a.inputTotal += u.Input + u.CacheRead + u.CacheWrite
		}
		if !u.CacheKnown {
			a.input += u.Input
		}
	}
	if u.OutputKnown {
		a.output += u.Output
	}
	if u.ReasoningKnown {
		a.reasoning += u.Reasoning
	}
	if u.TotalKnown {
		a.total += u.Total
	}
}

func (a usageAggregate) encode() json.RawMessage {
	if !a.seen {
		return nil
	}
	data := map[string]any{"context_used": a.used}
	if a.max > 0 {
		data["context_max"] = a.max
	}
	if a.cacheKnown {
		data["cache_read"] = a.cacheRead
		data["cache_write"] = a.cacheWrite
		if a.input > 0 || a.inputKnown {
			data["input"] = a.input
		}
		data["cache_known"] = true
	}
	if a.inputKnown {
		data["input_total"] = a.inputTotal
		if !a.cacheKnown && a.input > 0 {
			data["input"] = a.input
		}
		data["input_known"] = true
	}
	if a.outputKnown {
		data["output"] = a.output
		data["output_known"] = true
	}
	if a.reasoningKnown {
		data["reasoning"] = a.reasoning
		data["reasoning_known"] = true
	}
	if a.totalKnown {
		data["total"] = a.total
		data["total_known"] = true
	}
	encoded, _ := json.Marshal(data)
	return encoded
}

// latestContextUsage migrates older sessions without loading their full history.
// Only follow the tail when it is the active branch; switched branches are
// deliberately left unknown rather than using another branch's token count.
func latestContextUsage(path, leaf, model string) (json.RawMessage, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	remaining := info.Size()
	var carry []byte
	first := true
	var agg usageAggregate
	failedTurns := make(map[string]bool)
	for remaining > 0 {
		size := min(int64(64*1024), remaining)
		remaining -= size
		chunk := make([]byte, size)
		if _, err = f.ReadAt(chunk, remaining); err != nil && err != io.EOF {
			return nil, err
		}
		parts := bytes.Split(append(chunk, carry...), []byte{'\n'})
		start := 1
		if remaining == 0 {
			start = 0
		}
		for i := len(parts) - 1; i >= start; i-- {
			if len(bytes.TrimSpace(parts[i])) == 0 {
				continue
			}
			var entry Entry
			if json.Unmarshal(parts[i], &entry) != nil {
				continue
			}
			if first {
				first = false
				if leaf != "" && entry.ID != leaf {
					return nil, nil
				}
			}
			event := entry.Event()
			if event.Type == "turn_end" && event.Text == "error" && event.TurnID != "" {
				failedTurns[event.TurnID] = true
				continue
			}
			if event.TurnID != "" && failedTurns[event.TurnID] {
				continue
			}
			if event.Status == string(StatusFailed) || event.Status == string(StatusDiscarded) {
				continue
			}
			if event.Type == "summary" {
				// Counters accumulated since the last compaction stay unknown
				// across it; return whatever was accumulated after the summary.
				return agg.encode(), nil
			}
			if event.Type != "usage" {
				continue
			}
			var u usageEventPayload
			if json.Unmarshal(event.Data, &u) != nil {
				continue
			}
			if u.Model != "" && u.Model != model {
				return nil, nil
			}
			if u.Used == nil || *u.Used <= 0 {
				continue
			}
			// Remember the newest context usage; keep scanning toward the
			// start of history to accumulate session-level counters.
			agg.add(u, false)
		}
		if remaining > 0 {
			carry = append(carry[:0], parts[0]...)
			if len(carry) > 16*1024*1024 {
				return nil, fmt.Errorf("history entry exceeds 16 MiB")
			}
		}
	}
	return agg.encode(), nil
}

// recentWindow reads backward in fixed-sized chunks and stops once the
// estimated viewport is filled, without loading the entire history.
func recentWindow(path string, width, height int) ([]Event, error) {
	return recentWindowForLeaf(path, "", false, width, height)
}

func recentWindowForLeaf(path, leaf string, hasHistory bool, width, height int) ([]Event, error) {
	if hasHistory && leaf == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	remaining := info.Size()
	var carry []byte
	var newest []Event
	rows := 0
	budget := max(12, min(height, 200)+5)
	columns := max(16, width-12)
	const maxEntries = 500
	wantID := leaf
	consume := func(line []byte) bool {
		if len(bytes.TrimSpace(line)) == 0 {
			return false
		}
		var entry Entry
		if json.Unmarshal(line, &entry) != nil {
			return false
		}
		reachedRoot := false
		if wantID != "" {
			if entry.ID != wantID {
				return false
			}
			if entry.ParentID != "" {
				wantID = entry.ParentID
			} else if entry.Seq <= 1 {
				wantID = ""
				reachedRoot = true
			} else {
				wantID = ""
			}
		}
		ev := entry.Event()
		newest = append(newest, ev)
		switch ev.Type {
		case "message", "steer", "summary", "error":
			if ev.Type != "message" || ev.Role == "user" || ev.Role == "assistant" || ev.Role == "system" || ev.Role == "" {
				rows += 3 + runewidth.StringWidth(ev.Text)/columns + strings.Count(ev.Text, "\n")
			}
		case "tool_start", "reasoning_end":
			rows += 2
		}
		return reachedRoot || len(newest) >= maxEntries || (rows >= budget && ev.Type == "message" && ev.Role == "user")
	}
	for remaining > 0 {
		size := min(int64(64*1024), remaining)
		remaining -= size
		chunk := make([]byte, size)
		if _, err := f.ReadAt(chunk, remaining); err != nil && err != io.EOF {
			return nil, err
		}
		data := append(chunk, carry...)
		parts := bytes.Split(data, []byte{'\n'})
		first := 1
		if remaining == 0 {
			first = 0
		}
		for i := len(parts) - 1; i >= first; i-- {
			if consume(parts[i]) {
				remaining = 0
				break
			}
		}
		if remaining > 0 {
			carry = append(carry[:0], parts[0]...)
			if len(carry) > 16*1024*1024 {
				return nil, fmt.Errorf("history entry exceeds 16 MiB")
			}
		}
	}
	for i, j := 0, len(newest)-1; i < j; i, j = i+1, j-1 {
		newest[i], newest[j] = newest[j], newest[i]
	}
	return newest, nil
}

type Entry struct {
	Seq       uint64          `json:"seq"`
	ID        string          `json:"id"`
	ParentID  string          `json:"parentId,omitempty"`
	Role      string          `json:"role,omitempty"`
	Type      string          `json:"type,omitempty"`
	Text      string          `json:"text,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	MessageID string          `json:"messageId,omitempty"`
	Attempt   int             `json:"attempt,omitempty"`
	Status    string          `json:"status,omitempty"`
	EventData *Event          `json:"event,omitempty"`
}

func (e Entry) Event() Event {
	var x Event
	if e.EventData != nil {
		x = *e.EventData
		if x.Seq == 0 {
			x.Seq = e.Seq
		}
		if x.Type == "" {
			x.Type = e.Type
		}
		if x.Text == "" {
			x.Text = e.Text
		}
		if x.Data == nil {
			x.Data = e.Data
		}
		if x.Role == "" {
			x.Role = e.Role
		}
		if x.MessageID == "" {
			x.MessageID = e.MessageID
		}
		if x.Attempt == 0 {
			x.Attempt = e.Attempt
		}
		if x.Status == "" {
			x.Status = e.Status
		}
	} else {
		x = Event{
			Seq:       e.Seq,
			Type:      e.Type,
			Text:      e.Text,
			Data:      e.Data,
			Role:      e.Role,
			MessageID: e.MessageID,
			Attempt:   e.Attempt,
			Status:    e.Status,
		}
	}
	if x.Type == "permission_result" && len(x.Data) == 0 {
		x.Data, _ = json.Marshal(map[string]string{"permissionId": e.ID})
	}
	if x.MessageID == "" {
		x.MessageID = legacyFallbackMessageID(x, e.ID)
	}
	return x
}

func legacyFallbackMessageID(ev Event, entryID string) string {
	switch ev.Type {
	case "message", "":
		if ev.Role == "user" {
			if ev.TurnID != "" {
				return ev.TurnID + ":user"
			}
			return ""
		}
		if ev.Role == "system" {
			return ""
		}
	case "reasoning_end", "tool_start", "tool_input", "tool_end", "tool", "usage", "reasoning_usage", "summary":
	default:
		return ""
	}
	if ev.TurnID != "" {
		return fmt.Sprintf("%s:s%d", ev.TurnID, ev.Seq)
	}
	if ev.Seq > 0 {
		return fmt.Sprintf("history-%d:s%d", ev.Seq, ev.Seq)
	}
	if entryID != "" {
		return fmt.Sprintf("history-%s:s0", entryID)
	}
	return ""
}

type History struct {
	mu sync.Mutex
	f  *os.File
}

func OpenHistory(path string) (*History, error) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if e != nil {
		return nil, e
	}
	return &History{f: f}, nil
}
func (h *History) Append(e Entry) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = h.f.Write(b)
	if err == nil {
		err = h.f.Sync()
	}
	return err
}
func (h *History) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.f == nil {
		return nil
	}
	e := h.f.Close()
	h.f = nil
	return e
}
func ReadHistory(path string) ([]Entry, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var out []Entry
	for sc.Scan() {
		var x Entry
		if json.Unmarshal(sc.Bytes(), &x) == nil {
			out = append(out, x)
		}
	}
	if e = sc.Err(); e != nil {
		return nil, e
	}
	return out, nil
}

// HistoryBefore returns the most recent persisted entries before an event
// cursor. The ring bounds memory even for large transcripts.
func (m *Manager) HistoryBefore(id string, before uint64, limit int) ([]Entry, error) {
	s, err := m.state(id)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	s.mu.Lock()
	path := s.historyPath
	s.mu.Unlock()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return []Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	ring := make([]Entry, limit)
	count := 0
	for scanner.Scan() {
		var entry Entry
		if json.Unmarshal(scanner.Bytes(), &entry) != nil {
			continue
		}
		seq := entryEventSeq(entry)
		if before != 0 && seq >= before {
			break
		}
		ring[count%limit] = entry
		count++
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	n := min(count, limit)
	out := make([]Entry, n)
	for i := 0; i < n; i++ {
		out[i] = ring[(count-n+i)%limit]
	}
	return out, nil
}

func (m *Manager) HistoryAfter(id string, after uint64, limit int) ([]Entry, error) {
	s, err := m.state(id)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	s.mu.Lock()
	path := s.historyPath
	s.mu.Unlock()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return []Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	out := make([]Entry, 0, limit)
	for scanner.Scan() {
		var entry Entry
		if json.Unmarshal(scanner.Bytes(), &entry) != nil || entryEventSeq(entry) <= after {
			continue
		}
		out = append(out, entry)
		if len(out) == limit {
			break
		}
	}
	return out, scanner.Err()
}

// SearchHistory searches displayed message text in durable chronological
// history. It wraps once, like Vim, and retains no history-wide index.
func (m *Manager) SearchHistory(id, query string, from uint64, backward bool) (uint64, bool, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return 0, false, nil
	}
	s, err := m.state(id)
	if err != nil {
		return 0, false, err
	}
	s.mu.Lock()
	path := s.historyPath
	s.mu.Unlock()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var first, last, next, previous uint64
	for scanner.Scan() {
		var entry Entry
		if json.Unmarshal(scanner.Bytes(), &entry) != nil {
			continue
		}
		ev := entry.Event()
		switch ev.Type {
		case "message", "steer", "summary", "error":
		default:
			continue
		}
		if !strings.Contains(strings.ToLower(ev.Text), query) {
			continue
		}
		seq := entryEventSeq(entry)
		if first == 0 {
			first = seq
		}
		last = seq
		if seq > from && next == 0 {
			next = seq
		}
		if seq < from {
			previous = seq
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, false, err
	}
	if backward {
		if previous != 0 {
			return previous, false, nil
		}
		return last, last != 0, nil
	}
	if next != 0 {
		return next, false, nil
	}
	return first, first != 0, nil
}

func firstPrompt(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var entry Entry
		if json.Unmarshal(sc.Bytes(), &entry) == nil && entry.Role == "user" && entry.Type == "message" && entry.Text != "" {
			return entry.Text
		}
	}
	return ""
}
func (m *Manager) History(id string, offset, limit int) ([]Entry, error) {
	s, e := m.state(id)
	if e != nil {
		return nil, e
	}
	s.mu.Lock()
	if s.entries == nil && !s.busy {
		path := s.historyPath
		s.mu.Unlock()
		return readHistoryPage(path, offset, limit)
	}
	if e := s.loadLocked(); e != nil {
		s.mu.Unlock()
		return nil, e
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(s.entries) {
		offset = len(s.entries)
	}
	end := len(s.entries)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	out := append([]Entry(nil), s.entries[offset:end]...)
	s.releaseLocked()
	s.mu.Unlock()
	return out, nil
}

func readHistoryPage(path string, offset, limit int) ([]Entry, error) {
	if offset < 0 {
		offset = 0
	}
	f, e := os.Open(path)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	out := make([]Entry, 0)
	i := 0
	for sc.Scan() {
		if i < offset {
			i++
			continue
		}
		if limit > 0 && len(out) >= limit {
			break
		}
		var x Entry
		if json.Unmarshal(sc.Bytes(), &x) == nil {
			out = append(out, x)
		}
		i++
	}
	return out, sc.Err()
}
