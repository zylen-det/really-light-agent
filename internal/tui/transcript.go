package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
)

type messageBlockKind uint8

const (
	blockUser messageBlockKind = iota
	blockAssistant
	blockTool
	blockReasoning
	blockSystem
	blockError
	blockHelp
)

type messageBlock struct {
	key       string
	kind      messageBlockKind
	turnID    string
	messageID string
	attempt   int
	text      string
	toolID    string
	toolName  string
	detail    string
	input     string
	toolState string
	streaming bool
	expanded  bool
	metrics   usage
	firstSeq  uint64
	startedAt time.Time
	endedAt   time.Time
	// durationMS is the authoritative whole-turn duration reported by the
	// session backend (LLM plus tool execution); toolsMS is the portion
	// spent inside tools.
	durationMS           int64
	toolsMS              int64
	reasoningTokens      int64
	reasoningTokensKnown bool
}

const maxTranscriptBlocks = 1000

func (m *Model) resetTranscript() {
	m.blocks = nil
	m.turnUsage = nil
	m.blockIndex = make(map[string]int)
	m.seenEventSeq = make(map[uint64]struct{})
	m.transcriptCache = nil
	m.windowOldest = 0
	m.transcriptWidth = 0
	m.transcriptRevision++
}

func (m *Model) applyEvent(e session.Event) {
	m.currentEventSeq = e.Seq
	if e.Seq > 0 {
		if m.seenEventSeq == nil {
			m.seenEventSeq = make(map[uint64]struct{})
		}
		if _, seen := m.seenEventSeq[e.Seq]; seen {
			return
		}
		m.seenEventSeq[e.Seq] = struct{}{}
	}
	switch e.Type {
	case "usage":
		var source struct {
			Model string `json:"usage_model"`
		}
		_ = json.Unmarshal(e.Data, &source)
		if source.Model == "" || m.model == "" || source.Model == m.model {
			m.metrics = mergeUsage(m.metrics, e.Data, m.contextMax)
		}
		if m.turnUsage == nil {
			m.turnUsage = make(map[string]usage)
		}
		m.turnUsage[e.TurnID] = mergeUsage(m.turnUsage[e.TurnID], e.Data, 0)
		m.attachTurnUsage(e.TurnID)
	case "delta", "text", "token":
		m.appendAssistantDelta(e)
	case "message_start":
		m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
	case "message_reset":
		m.dropMessage(e.MessageID)
	case "message_end":
		m.finishMessage(e.MessageID, e.Status)
	case "message":
		m.applyMessage(e)
	case "reasoning_start", "reasoning_delta", "reasoning_end":
		m.applyReasoningEvent(e)
	case "reasoning_usage":
		var data struct {
			ID     string `json:"id"`
			Tokens int64  `json:"tokens"`
		}
		if json.Unmarshal(e.Data, &data) == nil && data.ID != "" && data.Tokens > 0 {
			m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
			key := "reasoning:" + messageScopeID(e) + ":" + data.ID
			block := m.upsertEventBlock(key, blockReasoning, e)
			block.reasoningTokens, block.reasoningTokensKnown = data.Tokens, true
			m.markTranscriptDirty()
		}
	case "tool_start":
		m.applyToolStart(e)
	case "background":
		var bg session.Background
		if json.Unmarshal(e.Data, &bg) == nil {
			m.upsertBackground(bg)
			if m.psDialog.open {
				m.psDialog.items = append([]session.Background(nil), m.backgrounds...)
				m.psDialog.clamp()
			}
		}
	case "tool_input":
		m.applyToolInput(e)
	case "tool", "tool_end":
		m.applyToolEnd(e)
	case "permission":
		m.applyPermission(e)
	case "permission_mode":
		var data struct {
			Mode string `json:"mode"`
		}
		if json.Unmarshal(e.Data, &data) == nil && (data.Mode == "ask" || data.Mode == "yolo") {
			m.permissionMode = data.Mode
		}
	case "permission_result":
		var result struct {
			PermissionID string `json:"permissionId"`
		}
		if json.Unmarshal(e.Data, &result) == nil && result.PermissionID == m.pending {
			m.pending, m.pendingName = "", ""
		}
		for i := range m.blocks {
			if m.blocks[i].kind == blockTool && m.blocks[i].toolState == "ask" && (e.TurnID == "" || m.blocks[i].turnID == e.TurnID) {
				m.blocks[i].toolState = "running"
				m.markTranscriptDirty()
			}
		}
	case "error":
		m.appendSystemBlock(blockError, "error:"+eventIdentity(e), e.Text, e.TurnID)
	case "status":
		m.appendSystemBlock(blockSystem, "status:"+eventIdentity(e), e.Text, e.TurnID)
	case "summary":
		m.metrics.used, m.metrics.usedKnown = 0, false
		var data struct {
			CompactCount *int `json:"compactCount"`
		}
		if json.Unmarshal(e.Data, &data) == nil && data.CompactCount != nil {
			m.compactCount = *data.CompactCount
		} else {
			m.compactCount++
		}
		summaryText := summarizeCompactionEvent(e.Text)
		m.appendSystemBlock(blockSystem, "summary:"+eventIdentity(e), summaryText, e.TurnID)
	case "steer":
		m.upsertBlock("steer:"+eventIdentity(e), blockUser, e.TurnID).text = e.Text
		m.markTranscriptDirty()
	case "steer_queued":
		m.appendSystemBlock(blockSystem, "steer-queued:"+eventIdentity(e), "Steer queued for next step: "+e.Text, e.TurnID)
	case "queue":
		var data struct {
			Messages []string `json:"messages"`
		}
		if json.Unmarshal(e.Data, &data) == nil {
			m.queuedMessages = append([]string(nil), data.Messages...)
		}
	case "turn_end":
		var turnData struct {
			Status     string `json:"status"`
			DurationMS int64  `json:"duration_ms"`
			ToolsMS    int64  `json:"tools_ms"`
		}
		_ = json.Unmarshal(e.Data, &turnData)
		status := turnData.Status
		if status == "" {
			status = strings.TrimSpace(e.Text)
		}
		indices := m.assistantBlocks(e.TurnID)
		if len(indices) > 0 {
			b := &m.blocks[indices[len(indices)-1]]
			if turnData.DurationMS > 0 {
				// The backend reports the duration after the whole turn
				// ends, including intermediate tool execution time.
				b.durationMS, b.toolsMS = turnData.DurationMS, turnData.ToolsMS
				m.markTranscriptDirty()
			} else if e.Timestamp != nil && e.TurnID != "" {
				var start time.Time
				for _, blk := range m.blocks {
					if blk.kind == blockUser && blk.turnID == e.TurnID && !blk.startedAt.IsZero() {
						start = blk.startedAt
						break
					}
				}
				if !start.IsZero() && !e.Timestamp.Before(start) {
					b.startedAt, b.endedAt = start, *e.Timestamp
					m.markTranscriptDirty()
				}
			}
		}
		m.active = false
		m.activeStartedAt = time.Time{}
		m.interrupting = false
		m.pending, m.pendingName = "", ""
		if e.Text == "cancelled" {
			m.appendSystemBlock(blockSystem, "interrupted:"+eventIdentity(e), "Interrupted", e.TurnID)
		}
		m.attachTurnUsage(e.TurnID)
		delete(m.turnUsage, e.TurnID)
		m.finishTurn(e.TurnID, status)
	case "help":
		m.appendSystemBlock(blockHelp, e.Type+":"+eventIdentity(e), e.Text, e.TurnID)
	case "command", "context", "settings":
		// Local commands can return identical text on separate invocations.
		if e.Type == "command" && e.Seq == 0 {
			m.localCommandID++
			m.appendSystemBlock(blockSystem, "local-command:"+strconv.FormatUint(m.localCommandID, 10), e.Text, e.TurnID)
			return
		}
		m.appendSystemBlock(blockSystem, e.Type+":"+eventIdentity(e), e.Text, e.TurnID)
	}
}

func (m *Model) applyReasoningEvent(e session.Event) {
	m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
	var data struct {
		ID        string    `json:"id"`
		StartedAt time.Time `json:"startedAt"`
		EndedAt   time.Time `json:"endedAt"`
	}
	_ = json.Unmarshal(e.Data, &data)
	if data.ID == "" {
		data.ID = "default"
	}
	key := "reasoning:" + messageScopeID(e) + ":" + data.ID
	if e.Type == "reasoning_start" {
		for _, idx := range m.assistantBlocksFor(e) {
			m.blocks[idx].streaming = false
		}
	}
	b := m.upsertEventBlock(key, blockReasoning, e)
	switch e.Type {
	case "reasoning_start":
		b.streaming = true
		b.toolState = "running"
		if e.Timestamp != nil {
			b.startedAt = *e.Timestamp
		} else {
			b.startedAt = time.Now()
		}
	case "reasoning_delta":
		b.text += e.Text
		b.streaming = true
		b.toolState = "running"
	case "reasoning_end":
		b.text = e.Text
		b.streaming = false
		b.toolState = "done"
		if !data.StartedAt.IsZero() {
			b.startedAt = data.StartedAt
		}
		if !data.EndedAt.IsZero() {
			b.endedAt = data.EndedAt
		} else if e.Timestamp != nil {
			b.endedAt = *e.Timestamp
		} else if !b.startedAt.IsZero() {
			b.endedAt = time.Now()
		}
	}
	m.markTranscriptDirty()
}

func (m *Model) applyToolInput(e session.Event) {
	m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
	var payload struct{ ID, Name, Input string }
	if json.Unmarshal(e.Data, &payload) != nil {
		return
	}
	key := "tool:" + messageScopeID(e) + ":" + payload.ID
	b := m.upsertEventBlock(key, blockTool, e)
	b.toolID = payload.ID
	if payload.Name != "" {
		b.toolName = payload.Name
	}
	if b.toolState == "" {
		b.toolState = "running"
		b.streaming = true
	}
	b.input = payload.Input
	m.markTranscriptDirty()
}

func (m *Model) applyMessage(e session.Event) {
	role := strings.ToLower(strings.TrimSpace(e.Role))
	switch role {
	case "user":
		m.active = true
		if m.activeStartedAt.IsZero() {
			m.activeStartedAt = time.Now()
		}
		if m.sessionTitle == "" {
			full := strings.Join(strings.Fields(e.Text), " ")
			m.sessionFullTitle = full
			m.sessionTitle = clipText(full, 30)
		}
		b := m.upsertEventBlock(messageIdentity(e, "user"), blockUser, e)
		if e.Timestamp != nil {
			b.startedAt = *e.Timestamp
		}
		b.text = e.Text
		b.streaming = false
		m.markTranscriptDirty()
	case "assistant", "":
		defer m.attachTurnUsage(e.TurnID)
		m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
		var metadata struct {
			Segment bool `json:"segment"`
		}
		if json.Unmarshal(e.Data, &metadata) == nil && metadata.Segment {
			b := m.streamingAssistantFor(e)
			if b == nil && e.MessageID != "" {
				indices := m.assistantBlocksByMessageID(e.MessageID)
				if len(indices) > 0 && m.blocks[indices[len(indices)-1]].text == e.Text {
					for _, idx := range indices {
						m.blocks[idx].streaming = false
					}
					m.markTranscriptDirty()
					return
				}
			}
			if b == nil {
				b = m.upsertEventBlock("assistant:segment:"+messageScopeID(e)+":"+eventIdentity(e), blockAssistant, e)
			}
			b.text, b.streaming = e.Text, false
			m.markTranscriptDirty()
			return
		}
		if e.MessageID != "" || e.TurnID != "" {
			assistantBlocks := m.assistantBlocksFor(e)
			if len(assistantBlocks) > 0 {
				combined := strings.Builder{}
				for _, idx := range assistantBlocks {
					combined.WriteString(m.blocks[idx].text)
				}
				if combined.String() == e.Text {
					for _, idx := range assistantBlocks {
						m.blocks[idx].streaming = false
					}
					m.markTranscriptDirty()
					return
				}
				// A reconnect may have missed one or more deltas or a reset.
				// Replace the partial sequence with the durable canonical
				// message instead of rendering both copies.
				first := assistantBlocks[0]
				m.blocks[first].text = e.Text
				m.blocks[first].streaming = false
				for i := len(assistantBlocks) - 1; i > 0; i-- {
					m.removeBlockAt(assistantBlocks[i])
				}
				m.markTranscriptDirty()
				return
			}
		}
		b := m.streamingAssistantFor(e)
		if b == nil {
			b = m.upsertEventBlock(messageIdentity(e, "assistant"), blockAssistant, e)
		}
		// The durable message emitted at turn completion is canonical. Replacing
		// the streamed buffer here prevents the old delta + full-message duplicate.
		b.text = e.Text
		b.streaming = false
		m.markTranscriptDirty()
	case "system":
		m.appendSystemBlock(blockSystem, messageIdentity(e, "system"), e.Text, e.TurnID)
	}
}

func (m *Model) attachTurnUsage(turnID string) {
	metrics, ok := m.turnUsage[turnID]
	if !ok {
		return
	}
	indices := m.assistantBlocks(turnID)
	for _, i := range indices {
		m.blocks[i].metrics = usage{}
	}
	if len(indices) > 0 {
		m.blocks[indices[len(indices)-1]].metrics = metrics
		m.markTranscriptDirty()
	}
}

func (m *Model) appendAssistantDelta(e session.Event) {
	m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
	b := m.streamingAssistantFor(e)
	if b == nil {
		key := "assistant:" + messageScopeID(e)
		if e.MessageID == "" && e.TurnID == "" {
			key = "assistant:stream:" + idOrSeq("", e.Seq)
		} else if idx, ok := m.blockIndex[key]; ok && idx >= 0 && idx < len(m.blocks) && !m.blocks[idx].streaming {
			key += ":part:" + idOrSeq("", e.Seq)
		}
		b = m.upsertEventBlock(key, blockAssistant, e)
	}
	if !b.streaming && b.text != "" {
		return
	}
	b.text += e.Text
	b.streaming = true
	m.markTranscriptDirty()
}

func (m *Model) assistantBlocks(turnID string) []int {
	indices := make([]int, 0, 2)
	for i := range m.blocks {
		if m.blocks[i].kind == blockAssistant && m.blocks[i].turnID == turnID {
			indices = append(indices, i)
		}
	}
	return indices
}

func (m *Model) assistantBlocksByMessageID(messageID string) []int {
	indices := make([]int, 0, 2)
	for i := range m.blocks {
		if m.blocks[i].kind == blockAssistant && m.blocks[i].messageID == messageID {
			indices = append(indices, i)
		}
	}
	return indices
}

func (m *Model) assistantBlocksFor(e session.Event) []int {
	if e.MessageID != "" {
		return m.assistantBlocksByMessageID(e.MessageID)
	}
	return m.assistantBlocks(e.TurnID)
}

func (m *Model) removeBlockAt(index int) {
	if index < 0 || index >= len(m.blocks) {
		return
	}
	m.blocks = append(m.blocks[:index], m.blocks[index+1:]...)
	m.blockIndex = make(map[string]int, len(m.blocks))
	for i := range m.blocks {
		m.blockIndex[m.blocks[i].key] = i
	}
}

func (m *Model) dropMessage(messageID string) {
	if messageID == "" {
		return
	}
	removed := false
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].messageID == messageID {
			m.removeBlockAt(i)
			removed = true
		}
	}
	if removed {
		m.markTranscriptDirty()
	}
}

func (m *Model) dropOlderAttemptBlocks(messageID string, attempt int) {
	if messageID == "" || attempt <= 1 {
		return
	}
	removed := false
	for i := len(m.blocks) - 1; i >= 0; i-- {
		b := m.blocks[i]
		if b.messageID == messageID && b.attempt > 0 && b.attempt < attempt {
			m.removeBlockAt(i)
			removed = true
		}
	}
	if removed {
		m.markTranscriptDirty()
	}
}

func (m *Model) finishMessage(messageID, status string) {
	if messageID == "" {
		return
	}
	changed := false
	for i := range m.blocks {
		b := &m.blocks[i]
		if b.messageID != messageID {
			continue
		}
		if b.streaming {
			b.streaming = false
			changed = true
		}
		if b.toolState == "running" {
			switch b.kind {
			case blockTool:
				if status == string(session.StatusFailed) || status == string(session.StatusDiscarded) {
					b.toolState = "error"
					changed = true
				}
			case blockReasoning:
				b.toolState = "done"
				if !b.startedAt.IsZero() && b.endedAt.IsZero() {
					b.endedAt = time.Now()
				}
				changed = true
			}
		}
	}
	if changed {
		m.markTranscriptDirty()
	}
}

func (m *Model) streamingAssistantFor(e session.Event) *messageBlock {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		b := &m.blocks[i]
		if b.kind != blockAssistant || !b.streaming {
			continue
		}
		if e.MessageID != "" {
			if b.messageID == e.MessageID {
				return b
			}
			continue
		}
		if e.TurnID == "" || b.turnID == e.TurnID {
			return b
		}
	}
	return nil
}

func (m *Model) applyToolStart(e session.Event) {
	m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
	for _, idx := range m.assistantBlocksFor(e) {
		m.blocks[idx].streaming = false
	}
	id, name := toolIdentity(e)
	if name == "" {
		name = strings.TrimSpace(e.Text)
	}
	if name == "" {
		name = "tool"
	}
	key := "tool:" + messageScopeID(e) + ":" + id
	b := m.upsertEventBlock(key, blockTool, e)
	b.toolID, b.toolName, b.toolState = id, name, "running"
	b.detail = ""
	b.streaming = true
	if e.Timestamp != nil {
		b.startedAt = *e.Timestamp
	}
	m.markTranscriptDirty()
}

func (m *Model) applyToolEnd(e session.Event) {
	m.dropOlderAttemptBlocks(e.MessageID, e.Attempt)
	id, _ := toolIdentity(e)
	idx := -1
	if id != "" {
		if found, ok := m.blockIndex["tool:"+messageScopeID(e)+":"+id]; ok {
			idx = found
		}
	}
	if idx < 0 && id != "" {
		for i := len(m.blocks) - 1; i >= 0; i-- {
			if m.blocks[i].kind == blockTool && m.blocks[i].toolID == id && (e.TurnID == "" || m.blocks[i].turnID == e.TurnID) {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		for i := len(m.blocks) - 1; i >= 0; i-- {
			if m.blocks[i].kind == blockTool && m.blocks[i].turnID == e.TurnID && m.blocks[i].toolState == "running" {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		id = idOrSeq(id, e.Seq)
		if found, ok := m.blockIndex["tool:"+messageScopeID(e)+":"+id]; ok {
			idx = found
		}
	}
	if idx < 0 {
		b := m.upsertEventBlock("tool:"+messageScopeID(e)+":"+idOrSeq(id, e.Seq), blockTool, e)
		b.toolName = strings.TrimSpace(e.Text)
		idx = len(m.blocks) - 1
	}
	b := &m.blocks[idx]
	b.toolState = toolEndState(e.Data)
	b.streaming = false
	if e.Timestamp != nil {
		b.endedAt = *e.Timestamp
	}
	if detail := toolDetail(e.Data); detail != "" {
		b.detail = detail
	}
	m.markTranscriptDirty()
}

func (m *Model) applyPermission(e session.Event) {
	var p struct {
		ID          string `json:"id"`
		Tool        string `json:"tool"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(e.Data, &p)
	// Older command calls did not save their arguments, but their permission
	// request contains the exact command. Recover it only when there is one
	// unambiguous running command in this turn.
	if strings.HasPrefix(p.Tool, "Run command in ") {
		if _, command, ok := strings.Cut(strings.TrimPrefix(p.Tool, "Run command in "), ": "); ok {
			index, matches := -1, 0
			for i := range m.blocks {
				b := &m.blocks[i]
				if b.kind == blockTool && b.turnID == e.TurnID && (b.toolName == "bash" || b.toolName == "command") && b.toolState == "running" {
					index, matches = i, matches+1
				}
			}
			if matches == 1 && m.blocks[index].input == "" {
				data, _ := json.Marshal(map[string]string{"command": command})
				m.blocks[index].input = string(data)
				m.markTranscriptDirty()
			}
		}
	}
	if p.ID == "" {
		p.ID = e.Text
	}
	m.pending = p.ID
	m.pendingName = p.Description
	if m.pendingName == "" {
		m.pendingName = p.Tool
	}
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].kind == blockTool && m.blocks[i].toolState == "running" && (e.TurnID == "" || m.blocks[i].turnID == e.TurnID) {
			m.blocks[i].toolState = "ask"
			m.markTranscriptDirty()
			break
		}
	}
}

func (m *Model) appendSystemBlock(kind messageBlockKind, key, text, turnID string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	b := m.upsertBlock(key, kind, turnID)
	b.text = text
	b.streaming = false
	m.markTranscriptDirty()
}

func (m *Model) recordError(err error) {
	if err == nil {
		return
	}
	m.err = err
	m.errorSequence++
	m.appendSystemBlock(blockError, fmt.Sprintf("local-error:%d", m.errorSequence), humanError(err), "")
}

func (m *Model) finishTurn(turnID, status string) {
	for i := range m.blocks {
		if turnID == "" || m.blocks[i].turnID == turnID {
			m.blocks[i].streaming = false
			if m.blocks[i].toolState == "running" {
				switch m.blocks[i].kind {
				case blockTool:
					// A tool still running when turn_end arrives never received tool_end.
					switch status {
					case "cancelled", "canceled":
						m.blocks[i].toolState = "cancelled"
					case "error":
						m.blocks[i].toolState = "error"
					default:
						m.blocks[i].toolState = "incomplete"
					}
				case blockReasoning:
					m.blocks[i].toolState = "done"
					if !m.blocks[i].startedAt.IsZero() && m.blocks[i].endedAt.IsZero() {
						m.blocks[i].endedAt = time.Now()
					}
				}
			}
		}
	}
	m.markTranscriptDirty()
}

func (m *Model) upsertEventBlock(key string, kind messageBlockKind, e session.Event) *messageBlock {
	b := m.upsertBlock(key, kind, e.TurnID)
	if e.MessageID != "" {
		b.messageID = e.MessageID
	}
	if e.Attempt > 0 {
		b.attempt = e.Attempt
	}
	return b
}

func (m *Model) upsertBlock(key string, kind messageBlockKind, turnID string) *messageBlock {
	if m.blockIndex == nil {
		m.blockIndex = make(map[string]int)
	}
	if idx, ok := m.blockIndex[key]; ok && idx >= 0 && idx < len(m.blocks) {
		return &m.blocks[idx]
	}
	m.blocks = append(m.blocks, messageBlock{key: key, kind: kind, turnID: turnID, firstSeq: m.currentEventSeq})
	if len(m.blocks) > maxTranscriptBlocks {
		if m.past != nil {
			m.pastConnectLive = false
		}
		m.blocks = append([]messageBlock(nil), m.blocks[len(m.blocks)-maxTranscriptBlocks:]...)
		if m.windowOldest != 0 {
			for _, block := range m.blocks {
				if block.firstSeq > 0 {
					m.windowOldest = block.firstSeq
					break
				}
			}
		}
		m.blockIndex = make(map[string]int, len(m.blocks))
		for i := range m.blocks {
			m.blockIndex[m.blocks[i].key] = i
		}
	} else {
		m.blockIndex[key] = len(m.blocks) - 1
	}
	return &m.blocks[m.blockIndex[key]]
}

func (m *Model) markTranscriptDirty() {
	m.transcriptRevision++
	m.transcriptCache = nil
}

func (m *Model) hasRunningToolTimer() bool {
	for _, b := range m.blocks {
		if (b.kind == blockTool || b.kind == blockReasoning) && b.toolState == "running" && !b.startedAt.IsZero() {
			return true
		}
	}
	return false
}

var turbineFrames = [...]string{
	"⠋⠸⠦", "⠙⠼⠧", "⠹⠴⠇", "⠸⠦⠏", "⠼⠧⠋",
	"⠴⠇⠙", "⠦⠏⠹", "⠧⠋⠸", "⠇⠙⠼", "⠏⠹⠴",
}

func toolTimerCmd(epoch uint64, active bool) tea.Cmd {
	interval := time.Second
	if active {
		interval = 45 * time.Millisecond
	}
	return tea.Tick(interval, func(time.Time) tea.Msg { return toolTickMsg{epoch: epoch} })
}

func eventIdentity(e session.Event) string {
	if e.Seq != 0 {
		return strconv.FormatUint(e.Seq, 10)
	}
	return e.Type + ":" + e.Text
}

func messageIdentity(e session.Event, role string) string {
	if e.MessageID != "" {
		return role + ":" + e.MessageID
	}
	if e.TurnID != "" {
		return "turn:" + e.TurnID + ":" + role
	}
	return role + ":" + eventIdentity(e)
}

func messageScopeID(e session.Event) string {
	if e.MessageID != "" {
		return e.MessageID
	}
	return turnIdentity(e)
}

func turnIdentity(e session.Event) string {
	if e.TurnID != "" {
		return e.TurnID
	}
	return "seq-" + strconv.FormatUint(e.Seq, 10)
}

func idOrSeq(id string, seq uint64) string {
	if id != "" {
		return id
	}
	return strconv.FormatUint(seq, 10)
}

func toolIdentity(e session.Event) (id, name string) {
	var payload struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		ToolCallID string `json:"toolCallId"`
		Tool       string `json:"tool"`
		Data       struct {
			ToolCallID string `json:"tool_call_id"`
			ToolName   string `json:"tool_name"`
		} `json:"data"`
	}
	_ = json.Unmarshal(e.Data, &payload)
	id = strings.TrimSpace(payload.ID)
	if id == "" {
		id = strings.TrimSpace(payload.ToolCallID)
	}
	if id == "" {
		id = payload.Data.ToolCallID
	}
	name = strings.TrimSpace(payload.Name)
	if name == "" {
		name = strings.TrimSpace(payload.Tool)
	}
	if name == "" {
		name = payload.Data.ToolName
	}
	return id, name
}

func summarizeCompactionEvent(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "Context compacted"
	}
	if strings.HasPrefix(trimmed, "[context-summary") {
		if idx := strings.Index(trimmed, "]"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[idx+1:])
		}
	}
	firstLine := trimmed
	if nl := strings.IndexByte(firstLine, '\n'); nl >= 0 {
		firstLine = firstLine[:nl]
	}
	firstLine = strings.TrimSpace(strings.TrimLeft(firstLine, "# "))
	if firstLine == "" || strings.EqualFold(firstLine, "Current State") {
		return "Context compacted"
	}
	return "Context compacted · " + clipText(firstLine, 60)
}

func toolEndState(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "done"
	}
	var envelope struct {
		Data struct {
			Result struct {
				Type string `json:"type"`
				Data struct {
					Error string `json:"error"`
				} `json:"data"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) == nil && envelope.Data.Result.Type == "error" {
		if strings.Contains(strings.ToLower(envelope.Data.Result.Data.Error), "permission denied") {
			return "denied"
		}
		return "error"
	}
	return "done"
}

func toolDetail(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		raw = []byte(text)
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") == nil {
		return sanitize(pretty.String())
	}
	return sanitize(string(raw))
}

func isCollapsibleActivity(b messageBlock) bool {
	return b.kind == blockTool || b.kind == blockReasoning
}

func formatActivityCount(label string, count int) string {
	if count == 1 {
		return fmt.Sprintf("1 %s", label)
	}
	return fmt.Sprintf("%d %ss", count, label)
}

func renderToolGroupHeader(blocks []messageBlock, expanded bool, width int) []string {
	type bucket struct {
		label string
		count int
	}
	var buckets []bucket
	idxByLabel := make(map[string]int)
	state := "done"
	for _, b := range blocks {
		label := "thought"
		if b.kind == blockTool {
			label = strings.TrimSpace(b.toolName)
			if label == "" {
				label = "tool"
			}
		}
		if i, ok := idxByLabel[label]; ok {
			buckets[i].count++
		} else {
			idxByLabel[label] = len(buckets)
			buckets = append(buckets, bucket{label: label, count: 1})
		}
		switch b.toolState {
		case "ask":
			state = "ask"
		case "running":
			if state != "ask" {
				state = "running"
			}
		case "denied", "error", "cancelled", "incomplete":
			if state != "running" && state != "ask" {
				state = b.toolState
			}
		}
	}
	var earliest, latest time.Time
	for _, b := range blocks {
		if !b.startedAt.IsZero() && (earliest.IsZero() || b.startedAt.Before(earliest)) {
			earliest = b.startedAt
		}
		if !b.endedAt.IsZero() && (latest.IsZero() || b.endedAt.After(latest)) {
			latest = b.endedAt
		}
	}
	right := state
	if !earliest.IsZero() {
		end := latest
		if state == "running" || state == "ask" {
			end = time.Now()
		}
		if !end.IsZero() && !end.Before(earliest) {
			right += " · " + formatMessageDuration(end.Sub(earliest))
		}
	}
	parts := make([]string, 0, len(buckets))
	for _, b := range buckets {
		parts = append(parts, formatActivityCount(b.label, b.count))
	}
	marker := "▸"
	if expanded {
		marker = "▾"
	}
	header := marker + " " + strings.Join(parts, ", ")
	if width < 16 {
		width = 16
	}
	headerWidth := width
	if runewidth.StringWidth(right)+1 < width {
		headerWidth -= runewidth.StringWidth(right) + 1
	}
	left := clipText(header, headerWidth)
	gap := maxInt(1, width-runewidth.StringWidth(left)-runewidth.StringWidth(right))
	line := mutedStyle.Render(left) + strings.Repeat(" ", gap) + mutedStyle.Render(right)
	return []string{line}
}

func (m *Model) toggleLastTool() bool {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].kind == blockTool {
			// If inside a collapsed group, expand the group first so the tool is visible.
			start := i
			for start > 0 && isCollapsibleActivity(m.blocks[start-1]) && m.blocks[start-1].turnID == m.blocks[i].turnID {
				start--
			}
			end := i
			for end+1 < len(m.blocks) && isCollapsibleActivity(m.blocks[end+1]) && m.blocks[end+1].turnID == m.blocks[i].turnID {
				end++
			}
			if end-start+1 >= 2 {
				groupKey := "group:" + m.blocks[start].key
				if !m.toolGroupsExpanded[groupKey] {
					if m.toolGroupsExpanded == nil {
						m.toolGroupsExpanded = make(map[string]bool)
					}
					m.toolGroupsExpanded[groupKey] = true
					m.markTranscriptDirty()
					return true
				}
			}
			m.blocks[i].expanded = !m.blocks[i].expanded
			m.markTranscriptDirty()
			return true
		}
	}
	return false
}

func (m *Model) transcriptRows(width int) []string {
	if width < 16 {
		width = 16
	}
	if m.transcriptCache != nil && m.transcriptWidth == width {
		return m.transcriptCache
	}
	rows := make([]string, 0, len(m.blocks)*2)
	m.toolRowOffsets = make(map[int]string)
	m.messageRowOffsets = make(map[int]uint64)
	for i := 0; i < len(m.blocks); {
		if i > 0 {
			rows = append(rows, "")
		}
		if isCollapsibleActivity(m.blocks[i]) {
			end := i + 1
			for end < len(m.blocks) && isCollapsibleActivity(m.blocks[end]) && m.blocks[end].turnID == m.blocks[i].turnID {
				end++
			}
			if end-i >= 2 {
				groupKey := "group:" + m.blocks[i].key
				expanded := m.toolGroupsExpanded[groupKey]
				headerRows := renderToolGroupHeader(m.blocks[i:end], expanded, width)
				for row := range headerRows {
					m.messageRowOffsets[len(rows)+row] = m.blocks[i].firstSeq
					m.toolRowOffsets[len(rows)+row] = groupKey
				}
				rows = append(rows, headerRows...)
				if expanded {
					for j := i; j < end; j++ {
						rows = append(rows, "")
						blockRows := renderMessageBlock(m.blocks[j], width)
						for row := range blockRows {
							m.messageRowOffsets[len(rows)+row] = m.blocks[j].firstSeq
							m.toolRowOffsets[len(rows)+row] = m.blocks[j].key
						}
						rows = append(rows, blockRows...)
					}
				}
				i = end
				continue
			}
		}
		blockRows := renderMessageBlock(m.blocks[i], width)
		for row := range blockRows {
			m.messageRowOffsets[len(rows)+row] = m.blocks[i].firstSeq
		}
		if isCollapsibleActivity(m.blocks[i]) {
			for row := range blockRows {
				m.toolRowOffsets[len(rows)+row] = m.blocks[i].key
			}
		}
		rows = append(rows, blockRows...)
		i++
	}
	m.transcriptCache = rows
	m.transcriptWidth = width
	return rows
}

func formatMessageDuration(d time.Duration) string {
	seconds := int64(d / time.Second)
	if seconds >= 3600 {
		return fmt.Sprintf("%dh %dm %ds", seconds/3600, seconds%3600/60, seconds%60)
	}
	if seconds >= 60 {
		return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%ds", seconds)
}

func renderMessageBlock(block messageBlock, width int) []string {
	switch block.kind {
	case blockUser:
		return renderUserBlock(block.text, width)
	case blockAssistant:
		out := renderAssistantBlock(block.text, width, block.streaming)
		var metadata []string
		if block.metrics.tps > 0 || block.metrics.ttft > 0 {
			metadata = append(metadata, formatTPS(block.metrics.tps), formatTTFT(block.metrics.ttft))
		}
		if rate := formatCacheRate(block.metrics); rate != "" {
			metadata = append(metadata, rate)
		}
		if block.metrics.reasoningKnown && block.metrics.reasoning > 0 {
			metadata = append(metadata, "reason "+formatCount(block.metrics.reasoning))
		}
		if block.durationMS > 0 {
			d := formatMessageDuration(time.Duration(block.durationMS) * time.Millisecond)
			if block.toolsMS > 0 {
				d += " (tools " + formatMessageDuration(time.Duration(block.toolsMS)*time.Millisecond) + ")"
			}
			metadata = append(metadata, d)
		} else if !block.startedAt.IsZero() && !block.endedAt.IsZero() && !block.endedAt.Before(block.startedAt) {
			metadata = append(metadata, formatMessageDuration(block.endedAt.Sub(block.startedAt)))
		}
		if len(metadata) > 0 {
			out[len(out)-1] = "  " + mutedStyle.Render(clipText(strings.Join(metadata, " · "), width-2))
		}
		return out
	case blockTool:
		return renderToolBlock(block, width)
	case blockReasoning:
		return renderReasoningBlock(block, width)
	case blockError:
		return renderSystemBlock("error", block.text, width, errorStyle)
	case blockHelp:
		var out []string
		for _, line := range strings.Split(sanitize(block.text), "\n") {
			for _, part := range wrapCodeLine(line, width-2) {
				out = append(out, mutedStyle.Render("  "+part))
			}
		}
		return out
	default:
		return renderSystemBlock("", block.text, width, mutedStyle)
	}
}

func renderReasoningBlock(block messageBlock, width int) []string {
	marker := "▸"
	if block.expanded {
		marker = "▾"
	}
	state := "done"
	if block.streaming {
		state = "thinking"
	}
	tokens := block.reasoningTokens
	approx := ""
	if !block.reasoningTokensKnown {
		tokens = estimateReasoningTokens(block.text)
		approx = "~"
	}
	right := approx + formatCount(tokens) + " tokens · " + state
	if elapsed := toolElapsed(block, time.Now()); elapsed != "" {
		right += " · " + elapsed
	}
	header := marker + " reasoning"
	if space := width - runewidth.StringWidth(header) - runewidth.StringWidth(right); space > 0 {
		header += strings.Repeat(" ", space) + right
	}
	out := []string{fillStyledLine(toolBlockStyle, clipText(header, width), width)}
	if block.expanded {
		for _, line := range strings.Split(sanitize(block.text), "\n") {
			for _, part := range wrapCodeLine(line, width-4) {
				out = append(out, fillStyledLine(toolBlockStyle, "  "+part, width))
			}
		}
	}
	return out
}

func estimateReasoningTokens(text string) int64 {
	var ascii, other int64
	for _, r := range text {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+3)/4 + (other*2+2)/3
}

func renderUserBlock(text string, width int) []string {
	lines := wrapMarkdownText(text, width-6)
	if len(lines) == 0 {
		lines = []string{""}
	}
	const maxUserDisplayLines = 12
	if len(lines) > maxUserDisplayLines {
		omitted := len(lines) - maxUserDisplayLines
		lines = append(append([]string(nil), lines[:maxUserDisplayLines]...), fmt.Sprintf("… (+%d more lines, %d chars total)", omitted, len([]rune(text))))
	}
	out := make([]string, 0, len(lines)+2)
	out = append(out, fillStyledLine(userBlockStyle, "", width))
	for i, line := range lines {
		prefix := "    "
		if i == 0 {
			prefix = "  › "
		}
		out = append(out, fillStyledLine(userBlockStyle, prefix+line, width))
	}
	out = append(out, fillStyledLine(userBlockStyle, "", width))
	return out
}

func renderAssistantBlock(text string, width int, streaming bool) []string {
	lines := renderMarkdownLines(text, width-4)
	if len(lines) == 0 {
		lines = []string{mutedStyle.Render("…")}
	}
	if streaming {
		lines[len(lines)-1] += accentStyle.Render("▍")
	}
	out := make([]string, 0, len(lines)+2)
	out = append(out, "")
	for _, line := range lines {
		out = append(out, "  "+line)
	}
	return append(out, "")
}

func renderToolBlock(block messageBlock, width int) []string {
	state := block.toolState
	if state == "" {
		state = "ready"
	}
	marker := "▸"
	if block.expanded {
		marker = "▾"
	}
	name := block.toolName
	if name == "" {
		name = "tool"
	}
	header := fmt.Sprintf("%s %s", marker, name)
	var diff []editDiffLine
	var hasDiff bool
	var added, removed int
	var specific string
	if name == "edit" {
		diff, added, removed, hasDiff = editDiff(block.input)
		if hasDiff {
			specific = editDiffLabel(added, removed)
		}
	}
	timing := toolElapsed(block, time.Now())
	right := state
	if specific != "" {
		right = specific + " · " + right
	}
	if timing != "" {
		right += " · " + timing
	}
	headerWidth := width
	if runewidth.StringWidth(right)+1 < width {
		headerWidth -= runewidth.StringWidth(right) + 1
	}
	if summary := toolInputSummary(block.input); summary != "" {
		available := headerWidth - runewidth.StringWidth(header) - 3
		if available > 0 {
			header += " · " + truncateToolText(summary, min(available, 64))
		}
	}
	header = clipText(header, headerWidth)
	var headerRow string
	if headerWidth < width {
		gap := strings.Repeat(" ", max(1, width-runewidth.StringWidth(header)-runewidth.StringWidth(right)))
		if hasDiff {
			suffix := state
			if timing != "" {
				suffix += " · " + timing
			}
			bg := toolBlockStyle.GetBackground()
			addSt := diffAddCountStyle.Background(bg)
			remSt := diffRemoveCountStyle.Background(bg)
			headerRow = toolBlockStyle.Render(header+gap+"(") +
				addSt.Render(fmt.Sprintf("+%d", added)) +
				toolBlockStyle.Render(" ") +
				remSt.Render(fmt.Sprintf("-%d", removed)) +
				toolBlockStyle.Render(") · "+suffix)
			if used := runewidth.StringWidth(stripANSI(headerRow)); used < width {
				headerRow += toolBlockStyle.Render(strings.Repeat(" ", width-used))
			}
		} else {
			headerRow = fillStyledLine(toolBlockStyle, header+gap+right, width)
		}
	} else {
		headerRow = fillStyledLine(toolBlockStyle, header, width)
	}
	out := []string{headerRow}
	if block.expanded {
		if hasDiff {
			start := editStartLine(block.detail)
			digits := 1
			if start > 0 {
				for _, change := range diff {
					digits = max(digits, len(strconv.Itoa(start-1+max(change.oldLine, change.newLine))))
				}
			} else {
				out = append(out, fillStyledLine(toolBlockStyle, "  file line numbers unavailable", width))
			}
			for _, change := range diff {
				style := toolBlockStyle
				if change.prefix == "+" {
					style = diffAddedStyle
				} else if change.prefix == "-" {
					style = diffRemovedStyle
				}
				oldNum, newNum := "", ""
				if start > 0 && change.oldLine > 0 {
					oldNum = strconv.Itoa(start + change.oldLine - 1)
				}
				if start > 0 && change.newLine > 0 {
					newNum = strconv.Itoa(start + change.newLine - 1)
				}
				prefix := fmt.Sprintf(" %*s %*s %s ", digits, oldNum, digits, newNum, change.prefix)
				for i, part := range wrapCodeLine(sanitize(change.text), max(1, width-runewidth.StringWidth(prefix))) {
					p := prefix
					if i > 0 {
						p = strings.Repeat(" ", runewidth.StringWidth(prefix))
					}
					out = append(out, fillStyledLine(style, p+part, width))
				}
			}
		} else if input := toolInputLines(block.input); len(input) > 0 {
			for i, line := range input {
				for j, part := range wrapCodeLine(line, width-4) {
					prefix := "    "
					if i == 0 && j == 0 {
						prefix = "  › "
					}
					out = append(out, fillStyledLine(toolBlockStyle, prefix+part, width))
				}
			}
		}
		if output := toolResultDetail(block.detail); output != "" {
			for _, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
				for _, part := range wrapCodeLine(line, width-4) {
					out = append(out, fillStyledLine(toolBlockStyle, "  "+part, width))
				}
			}
		}
	}
	return out
}

func toolElapsed(block messageBlock, now time.Time) string {
	if block.startedAt.IsZero() {
		return ""
	}
	end := block.endedAt
	if end.IsZero() {
		if block.toolState != "running" {
			return ""
		}
		end = now
	}
	seconds := int64(end.Sub(block.startedAt).Seconds())
	if seconds < 0 {
		seconds = 0
	}
	if seconds >= 60 {
		return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%ds", seconds)
}

func toolInputLines(input string) []string {
	if input == "" {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(input), &fields) != nil {
		return strings.Split(sanitize(input), "\n")
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if _, ok := fields["command"]; ok {
		keys = append([]string{"command"}, removeToolKey(keys, "command")...)
	}
	var out []string
	for _, key := range keys {
		var value any
		if json.Unmarshal(fields[key], &value) != nil {
			continue
		}
		prefix := key + ": "
		if key == "command" {
			prefix = ""
		}
		out = append(out, formatToolValue(prefix, value)...)
	}
	return out
}

func removeToolKey(keys []string, excluded string) []string {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if key != excluded {
			out = append(out, key)
		}
	}
	return out
}

func formatToolValue(prefix string, value any) []string {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out := []string{strings.TrimSuffix(prefix, ": ") + ":"}
		for _, key := range keys {
			for _, line := range formatToolValue(key+": ", v[key]) {
				out = append(out, "  "+line)
			}
		}
		return out
	case []any:
		out := []string{strings.TrimSuffix(prefix, ": ") + ":"}
		for _, item := range v {
			for _, line := range formatToolValue("- ", item) {
				out = append(out, "  "+line)
			}
		}
		return out
	default:
		return strings.Split(prefix+sanitize(fmt.Sprint(v)), "\n")
	}
}

func toolInputSummary(input string) string {
	var fields map[string]any
	if json.Unmarshal([]byte(input), &fields) == nil {
		for _, key := range []string{"command", "path", "query", "pattern", "action", "url"} {
			if value, ok := fields[key].(string); ok && value != "" {
				if key == "action" {
					if url, ok := fields["url"].(string); ok && url != "" {
						value += " " + url
					}
				}
				return strings.Join(strings.Fields(sanitize(value)), " ")
			}
		}
	}
	return strings.Join(strings.Fields(sanitize(input)), " ")
}

func truncateToolText(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if runewidth.StringWidth(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	return clipText(s, width-1) + "…"
}

func toolResultDetail(detail string) string {
	var envelope struct {
		Data struct {
			Result struct {
				Type string `json:"type"`
				Data struct {
					Text  string `json:"text"`
					Error string `json:"error"`
				} `json:"data"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(detail), &envelope) == nil {
		if envelope.Data.Result.Data.Text != "" {
			return sanitize(envelope.Data.Result.Data.Text)
		}
		if envelope.Data.Result.Data.Error != "" {
			return sanitize(envelope.Data.Result.Data.Error)
		}
	}
	return detail
}

func renderSystemBlock(label, text string, width int, style lipgloss.Style) []string {
	prefix := "  "
	if label != "" {
		prefix = "· " + label + "  "
	}
	wrapWidth := maxInt(8, width-lipgloss.Width(prefix))
	lines := wrapMarkdownText(text, wrapWidth)
	out := make([]string, 0, len(lines))
	indent := strings.Repeat(" ", lipgloss.Width(prefix))
	for i, line := range lines {
		p := indent
		if i == 0 {
			p = prefix
		}
		out = append(out, style.Render(p+line))
	}
	return out
}

func wrapMarkdownText(text string, width int) []string {
	if width < 8 {
		width = 8
	}
	var out []string
	for _, paragraph := range strings.Split(text, "\n") {
		if paragraph == "" {
			out = append(out, "")
			continue
		}
		out = append(out, wrap(paragraph, width)...)
	}
	return out
}

func wrapCodeLine(line string, width int) []string {
	if width < 8 {
		width = 8
	}
	if runewidth.StringWidth(line) <= width {
		return []string{line}
	}
	var out []string
	for len(line) > 0 {
		runes := []rune(line)
		end, used := 0, 0
		for end < len(runes) {
			w := runewidth.RuneWidth(runes[end])
			if used+w > width && end > 0 {
				break
			}
			used += w
			end++
		}
		out = append(out, string(runes[:end]))
		line = string(runes[end:])
	}
	return out
}

func fillStyledLine(style lipgloss.Style, text string, width int) string {
	text = clipText(sanitize(text), width)
	if n := runewidth.StringWidth(text); n < width {
		text += strings.Repeat(" ", width-n)
	}
	return style.Render(text)
}
