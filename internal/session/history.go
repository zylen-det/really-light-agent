package session

import (
	"bufio"
	"encoding/json"
	"os"
	"sync"
)

type Entry struct {
	Seq       uint64          `json:"seq"`
	ID        string          `json:"id"`
	ParentID  string          `json:"parentId,omitempty"`
	Role      string          `json:"role,omitempty"`
	Type      string          `json:"type,omitempty"`
	Text      string          `json:"text,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	EventData *Event          `json:"event,omitempty"`
}

func (e Entry) Event() Event {
	if e.EventData != nil {
		x := *e.EventData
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
		if x.Type == "permission_result" && len(x.Data) == 0 {
			x.Data, _ = json.Marshal(map[string]string{"permissionId": e.ID})
		}
		if x.Role == "" {
			x.Role = e.Role
		}
		return x
	}
	data := e.Data
	if e.Type == "permission_result" && len(data) == 0 {
		data, _ = json.Marshal(map[string]string{"permissionId": e.ID})
	}
	return Event{Seq: e.Seq, Type: e.Type, Text: e.Text, Data: data, Role: e.Role}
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
