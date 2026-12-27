// Package tui provides the lightweight fullscreen Bubble Tea frontend.
package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
)

// ErrSubscriptionSuperseded indicates that a subscribe RPC was superseded by a
// newer subscription for the same session.
var ErrSubscriptionSuperseded = errors.New("subscription superseded")

func isSupersededError(err error) bool {
	return err != nil && (errors.Is(err, ErrSubscriptionSuperseded) || strings.Contains(err.Error(), "subscription superseded"))
}

// Client is the deliberately small adapter needed by the frontend. Transport
// implementations can map these calls to ACP without making the TUI ACP-aware.
type Client interface {
	Subscribe(context.Context, string, uint64) (<-chan session.Event, error)
	Prompt(context.Context, string, string) error
	Cancel(context.Context, string) error
	Permission(context.Context, string, string, bool) error
}
type ImagePromptClient interface {
	PromptImages(context.Context, string, string, []session.Image) error
}
type PromptModeClient interface {
	PromptWithMode(context.Context, string, string, string) error
}
type Controls interface {
	Command(context.Context, string, string, string) error
}
type HistoryControls interface {
	History(context.Context, string, int, int) ([]session.Entry, error)
}
type HistoryBeforeControls interface {
	HistoryBefore(context.Context, string, uint64, int) ([]session.Entry, error)
	HistoryAfter(context.Context, string, uint64, int) ([]session.Entry, error)
}
type HistorySearchControls interface {
	SearchHistory(context.Context, string, string, uint64, bool) (uint64, bool, error)
}
type RecentSubscriptionControls interface {
	SubscribeRecent(context.Context, string) (<-chan session.Event, error)
}
type WindowSubscriptionControls interface {
	SubscribeWindow(context.Context, string, int, int) (session.Snapshot, []session.Event, <-chan session.Event, error)
}
type SessionControls interface {
	Session(context.Context, string, string, string) (session.Snapshot, error)
}
type SessionInfoControls interface {
	Get(context.Context, string) (session.Snapshot, error)
}
type ModelContextControls interface {
	ModelContextWindow(context.Context, string) (int64, error)
}
type SessionListControls interface {
	ListSessions(context.Context) ([]SessionItem, error)
}
type SessionItem struct {
	ID, CWD, Model, Title string
	UpdatedAt             time.Time
}

type SlashControls interface {
	Slash(context.Context, string, string, string) (string, error)
}
type ConnectionControls interface {
	Connect(context.Context, string, string) (Client, error)
	Disconnect(context.Context) error
}
type ReconnectControls interface {
	Reconnect(context.Context) (Client, error)
}

// ProviderConfig is the non-secret provider metadata submitted by the TUI.
// APIKey is sent only to the authenticated provider-management endpoint; it is
// never rendered into session events or ordinary TUI output.
type ProviderConfig struct {
	ID       string
	Protocol string
	BaseURL  string
	APIKey   string
}

type ProviderTemplate struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Protocol  string `json:"protocol"`
	BaseURL   string `json:"base_url"`
	Connected bool   `json:"connected,omitempty"`
}

// ProviderControls is optional so lightweight clients can keep using the TUI
// without implementing provider provisioning. The built-in RPC client exposes
// the existing _rla/provider/add extension through this interface.
type ProviderControls interface {
	ProviderConnect(context.Context, ProviderConfig) ([]string, error)
}

type ProviderTemplateControls interface {
	ProviderTemplates(context.Context) ([]ProviderTemplate, error)
}

// SystemContextControls allows the TUI to read/write the global system context.
type SystemContextControls interface {
	GetSystemContext(context.Context) (string, error)
	SetSystemContext(context.Context, string) error
}

type Options struct {
	Client        Client
	SessionID     string
	Model         string
	ContextMax    int64
	FPS           int
	Herdr         *herdrReporter
	InitialNotice string
}
type Model struct {
	client                Client
	sessionID             string
	sessionTitle          string
	sessionFullTitle      string
	sessionCWD            string
	sessionLeaf           string
	pendingForkNotice     string
	initialNotice         string
	exitMessage           string
	hasUnreadOutput       bool
	activeStartedAt       time.Time
	events                []session.Event
	input                 string
	longEditor            *longTextEditor
	pastes                map[string]string
	pasteCounter          uint64
	images                map[string]session.Image
	imageCounter          uint64
	inputCursor           int
	permissionBusy        bool
	scrolled              bool
	promptHistory         []string
	historyIndex          int
	historyBefore         uint64
	historyExhausted      bool
	historyLoading        bool
	historyGeneration     uint64
	cursor, width, height int
	after                 uint64
	active                bool
	scheduled             bool
	toolTimer             bool
	animationFrame        int
	timerSecond           int64
	initialSizePending    bool
	mu                    sync.Mutex
	metrics               usage
	turnUsage             map[string]usage
	err                   error
	errorSequence         uint64
	networkErrorRecorded  bool
	disconnected          bool
	contextMax            int64
	compactCount          int
	modelContextSeq       uint64
	pending, pendingName  string
	viewOffset            int
	lastPageHeight        int
	blocks                []messageBlock
	blockIndex            map[string]int
	toolGroupsExpanded    map[string]bool
	queuedMessages        []string
	btw                   btwState
	seenEventSeq          map[uint64]struct{}
	localCommandID        uint64
	transcriptCache       []string
	transcriptWidth       int
	transcriptRevision    uint64
	toolClickRows         map[int]string
	toolClickPast         map[int]bool
	displayToolRows       map[int]toolDisplayRow
	toolRowOffsets        map[int]string
	messageRowOffsets     map[int]uint64
	currentEventSeq       uint64
	windowOldest          uint64
	past                  *Model
	pastEvents            []session.Event
	pastConnectLive       bool
	pastOldest            uint64
	pastNewest            uint64
	pastSeq               uint64
	pastLoading           bool
	pastExhausted         bool
	pastError             string
	sub                   <-chan session.Event
	epoch                 uint64
	listening             bool
	listenGen             uint64
	frame                 time.Duration
	connectSeq            uint64
	palette               paletteState
	connectDialog         connectDialog
	providerDialog        providerDialog
	modelDialog           modelDialog
	reasoningDialog       reasoningDialog
	permissionDialog      reasoningDialog
	psDialog              psDialog
	backgrounds           []session.Background
	backgroundTail        map[string]string
	bgTailLoading         bool
	settingsParent        bool
	ecoPending            ecosystemPending
	ecoForm               ecosystemForm
	resumeDialog          resumeDialog
	jumptoDialog          jumptoDialog
	systemContextEditor   *longTextEditor
	model                 string
	reasoning             string
	permissionMode        string
	browsing              bool
	vimG                  bool
	switchingTree         bool
	searchEditing         bool
	searchInput           string
	searchQuery           string
	searchPos             uint64
	searchNotice          string
	interrupting          bool
	herdrKey              string
	herdr                 *herdrReporter
}
type usage struct {
	seen      bool
	tps       float64
	ttft      int64
	used, max int64
	usedKnown bool
	maxKnown  bool
	// Cumulative prompt-token counts for the cache hit rate: input counts
	// non-cached prompt tokens, so the rate is cacheRead/(input+cacheRead+cacheWrite).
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
type eventsMsg struct {
	events    []session.Event
	err       error
	epoch     uint64
	listenGen uint64
	replace   bool
	snapshot  *session.Snapshot
}
type frameMsg struct {
	epoch     uint64
	listenGen uint64
}
type toolTickMsg struct{ epoch uint64 }
type historyPageMsg struct {
	entries   []session.Entry
	before    uint64
	epoch     uint64
	seq       uint64
	direction int
	err       error
	anchor    uint64
	query     string
}
type historySearchMsg struct {
	entries    []session.Entry
	match      uint64
	wrapped    bool
	query      string
	epoch, seq uint64
	err        error
}
type interruptMsg struct {
	epoch uint64
	err   error
}
type promptResultMsg struct {
	err    error
	prompt string
	epoch  uint64
	images map[string]session.Image
}
type permissionResultMsg struct {
	err   error
	id    string
	epoch uint64
}
type retryListenMsg struct {
	epoch     uint64
	listenGen uint64
}
type listenErrorMsg struct {
	err       error
	epoch     uint64
	listenGen uint64
}
type reconnectMsg struct {
	client Client
	err    error
	epoch  uint64
}
type sessionMsg struct {
	snapshot        session.Snapshot
	err             error
	epoch           uint64
	forkedFromID    string
	forkedFromTitle string
}
type sessionInfoMsg struct {
	snapshot session.Snapshot
	err      error
	epoch    uint64
}
type modelContextMsg struct {
	model      string
	max        int64
	err        error
	epoch, seq uint64
}
type reasoningMsg struct {
	value string
	err   error
	epoch uint64
	seq   uint64
}
type permissionModeMsg struct {
	value      string
	err        error
	epoch, seq uint64
}
type connectionMsg struct {
	client     Client
	err        error
	connectSeq uint64
	popup      bool
}

type systemContextSavedMsg struct {
	err   error
	epoch uint64
}

type systemContextLoadedMsg struct {
	content string
	err     error
	epoch   uint64
}

func New(o Options) *Model {
	fps := o.FPS
	if fps <= 0 {
		fps = 20
	}
	if fps > 120 {
		fps = 120
	}
	// Epoch zero is reserved for messages created synchronously by Update (for
	// example help/context output).  Async commands carry the current epoch so
	// a result from a connection/session that was replaced cannot be applied.
	herdr := o.Herdr
	if herdr == nil {
		herdr = newHerdrReporterFromEnv()
	}
	m := &Model{client: o.Client, sessionID: o.SessionID, model: strings.TrimSpace(o.Model), permissionMode: "yolo", contextMax: o.ContextMax, width: 80, height: 24, epoch: 1, frame: time.Second / time.Duration(fps), historyIndex: -1, inputCursor: -1, initialNotice: o.InitialNotice, connectDialog: newConnectDialog(), providerDialog: newProviderDialog(), modelDialog: newModelDialog(), resumeDialog: newResumeDialog(), jumptoDialog: newJumptoDialog(), ecoForm: newEcosystemForm(), herdr: herdr}
	if o.ContextMax > 0 {
		m.metrics.max, m.metrics.maxKnown = o.ContextMax, true
	}
	m.resetTranscript()
	return m
}
func (m *Model) Init() tea.Cmd {
	m.syncHerdrStatus()
	m.mu.Lock()
	hasClient := m.client != nil
	m.mu.Unlock()
	if !hasClient {
		return nil
	}
	if _, ok := m.client.(WindowSubscriptionControls); ok {
		m.initialSizePending = true
		return tea.Batch(tea.RequestWindowSize, m.loadSessionInfo())
	}
	return tea.Batch(m.listen(), m.loadSessionInfo())
}
func (m *Model) loadSessionInfo() tea.Cmd {
	client, id, epoch := m.current()
	c, ok := client.(SessionInfoControls)
	if !ok || id == "" {
		return nil
	}
	return func() tea.Msg {
		snapshot, err := c.Get(context.Background(), id)
		return sessionInfoMsg{snapshot: snapshot, err: err, epoch: epoch}
	}
}
func (m *Model) loadModelContext() tea.Cmd {
	c, ok := m.client.(ModelContextControls)
	if !ok || m.model == "" {
		return nil
	}
	m.modelContextSeq++
	model, epoch, seq := m.model, m.epoch, m.modelContextSeq
	return func() tea.Msg {
		max, err := c.ModelContextWindow(context.Background(), model)
		return modelContextMsg{model: model, max: max, err: err, epoch: epoch, seq: seq}
	}
}
func (m *Model) listen() tea.Cmd {
	return m.startListen()
}

func (m *Model) startListen() tea.Cmd {
	m.mu.Lock()
	if m.listening {
		m.mu.Unlock()
		return nil
	}
	m.listening = true
	m.listenGen++
	gen := m.listenGen
	m.mu.Unlock()
	return m.listenWithGen(gen)
}

func (m *Model) listenWithGen(gen uint64) tea.Cmd {
	return func() tea.Msg {
		m.mu.Lock()
		epoch, after := m.epoch, m.after
		width, height := m.width, m.height
		ch, client := m.sub, m.client
		sessionID := m.sessionID
		m.mu.Unlock()
		if client == nil {
			return eventsMsg{err: fmt.Errorf("no connected backend"), epoch: epoch, listenGen: gen}
		}
		if ch == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var e error
			var snapshot session.Snapshot
			var initial []session.Event
			if window, ok := client.(WindowSubscriptionControls); ok && after == 0 {
				snapshot, initial, ch, e = window.SubscribeWindow(ctx, sessionID, width, height)
			} else if recent, ok := client.(RecentSubscriptionControls); ok && after == 0 {
				ch, e = recent.SubscribeRecent(ctx, sessionID)
			} else {
				ch, e = client.Subscribe(ctx, sessionID, after)
			}
			if e != nil {
				return listenErrorMsg{err: e, epoch: epoch, listenGen: gen}
			}
			m.mu.Lock()
			// A connect/session command may have replaced the state while the
			// subscribe RPC was in flight. Do not install this stale channel:
			// doing so can strand the current listener on an old connection.
			if epoch != m.epoch {
				m.mu.Unlock()
				return eventsMsg{epoch: epoch, listenGen: gen}
			}
			if m.sub == nil {
				m.sub = ch
			} else {
				ch = m.sub
			}
			m.mu.Unlock()
			if snapshot.ID != "" {
				return eventsMsg{events: initial, epoch: epoch, listenGen: gen, snapshot: &snapshot}
			}
		}
		if ch == nil {
			return listenErrorMsg{err: fmt.Errorf("backend returned a nil event stream"), epoch: epoch, listenGen: gen}
		}
		var out []session.Event
		ev, ok := <-ch
		if ok {
			out = append(out, ev)
			// Coalesce queued events in the same frame, including a burst that
			// arrived while the initial history window was being rendered.
		drain:
			for len(out) < 256 {
				select {
				case ev, ok = <-ch:
					if !ok {
						break drain
					}
					out = append(out, ev)
				default:
					break drain
				}
			}
		}
		if !ok {
			m.mu.Lock()
			if epoch == m.epoch && m.sub == ch {
				m.sub = nil
			}
			m.mu.Unlock()
		}
		return eventsMsg{events: out, epoch: epoch, listenGen: gen}
	}
}
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	m.syncHerdrStatus()
	return next, cmd
}
func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case sessionInfoMsg:
		if v.epoch == m.epoch && v.err == nil && v.snapshot.ID == m.sessionID {
			if v.snapshot.Seq >= m.after {
				m.compactCount = v.snapshot.CompactCount
				m.applySnapshotContext(v.snapshot)
			}
			m.sessionCWD = v.snapshot.CWD
			m.sessionLeaf = v.snapshot.Leaf
			m.model = v.snapshot.Model
			m.reasoning = v.snapshot.Reasoning
			m.permissionMode = normalizePermissionMode(v.snapshot.PermissionMode)
			m.backgrounds = append([]session.Background(nil), v.snapshot.Backgrounds...)
			if v.snapshot.Title != "" {
				m.sessionFullTitle = v.snapshot.Title
				m.sessionTitle = clipText(v.snapshot.Title, 30)
			}
			return m, m.loadModelContext()
		}
		return m, nil
	case modelContextMsg:
		if v.epoch == m.epoch && v.seq == m.modelContextSeq && v.model == m.model && v.err == nil && v.max > 0 {
			m.contextMax = v.max
			m.metrics.max, m.metrics.maxKnown = v.max, true
		}
		return m, nil
	case permissionModeMsg:
		if v.epoch != m.epoch || (v.seq != 0 && (!m.permissionDialog.open || v.seq != m.permissionDialog.seq)) {
			return m, nil
		}
		if v.err != nil {
			if v.seq != 0 {
				m.permissionDialog.loading = false
				m.permissionDialog.err = v.err.Error()
			} else {
				m.recordError(v.err)
			}
		} else {
			m.permissionMode = v.value
			if v.seq != 0 {
				m.permissionDialog.close()
				if m.settingsParent {
					return m, m.returnToSettings()
				}
			}
		}
		return m, nil
	case systemContextLoadedMsg:
		if v.epoch != m.epoch {
			return m, nil
		}
		if v.err != nil {
			m.recordError(v.err)
			return m, nil
		}
		m.systemContextEditor = newLongTextEditor(v.content, len([]rune(v.content)), m.width, m.height)
		m.systemContextEditor.title = "Edit system context"
		return m, nil
	case settingsReasoningMsg:
		d := &m.jumptoDialog
		if v.epoch != m.epoch || !d.open || !d.settings || v.seq != d.seq {
			return m, nil
		}
		if v.err == nil && len(v.options) == 0 && strings.TrimSpace(m.reasoning) == "" {
			for i := range d.items {
				if d.items[i].id == "reasoning" {
					d.items[i].text = "not supported by model"
				}
			}
		}
		return m, nil
	case systemContextSavedMsg:
		if v.epoch != m.epoch {
			return m, nil
		}
		if v.err != nil {
			m.recordError(v.err)
		}
		if m.settingsParent {
			return m, m.returnToSettings()
		}
		return m, nil
	case composerHistoryMsg:
		if v.epoch != m.epoch || v.generation != m.historyGeneration {
			return m, nil
		}
		m.historyLoading = false
		if v.err != nil {
			m.recordError(v.err)
			return m, nil
		}
		m.historyBefore = v.before
		m.historyExhausted = len(v.entries) < 200 || v.before <= 1
		var older []string
		for _, entry := range v.entries {
			ev := entry.Event()
			if ev.Type == "message" && ev.Role == "user" && strings.TrimSpace(ev.Text) != "" {
				if len(older) == 0 || older[len(older)-1] != ev.Text {
					older = append(older, ev.Text)
				}
			}
		}
		if len(older) > 0 && len(m.promptHistory) > 0 && older[len(older)-1] == m.promptHistory[0] {
			older = older[:len(older)-1]
		}
		oldIndex := m.historyIndex
		m.promptHistory = append(older, m.promptHistory...)
		if oldIndex >= 0 {
			m.historyIndex = oldIndex + len(older)
		}
		if len(m.promptHistory) > maxPromptHistory {
			m.promptHistory = m.promptHistory[len(m.promptHistory)-maxPromptHistory:]
			m.historyExhausted = true
		}
		if m.input == "" || (oldIndex >= 0 && len(older) > 0 && m.canNavigatePromptHistory()) {
			m.historyMove(-1)
		}
		if len(older) == 0 && !m.historyExhausted && m.input == "" {
			return m, m.loadComposerHistory()
		}
		return m, nil
	case historyPageMsg:
		if v.epoch != m.epoch || v.seq != m.pastSeq {
			return m, nil
		}
		m.pastLoading = false
		if v.err != nil {
			m.pastError = "history: " + v.err.Error()
			return m, nil
		}
		return m, m.installHistoryPage(v)
	case historySearchMsg:
		if v.epoch != m.epoch || v.seq != m.pastSeq {
			return m, nil
		}
		m.pastLoading = false
		if v.err != nil {
			m.searchNotice = "search: " + v.err.Error()
			return m, nil
		}
		if v.match == 0 {
			m.searchNotice = "no matches: " + v.query
			return m, nil
		}
		m.searchPos = v.match
		m.searchNotice = "/" + v.query
		if v.wrapped {
			m.searchNotice += " · wrapped"
		}
		return m.Update(historyPageMsg{entries: v.entries, epoch: v.epoch, seq: v.seq, anchor: v.match, query: v.query})
	case interruptMsg:
		if v.epoch != m.epoch {
			return m, nil
		}
		if v.err != nil {
			m.interrupting = false
			m.recordError(v.err)
		}
		return m, nil
	case reasoningMsg:
		if v.epoch != m.epoch {
			return m, nil
		}
		if v.seq != 0 && (!m.reasoningDialog.open || v.seq != m.reasoningDialog.seq) {
			return m, nil
		}
		if v.err != nil {
			if v.seq != 0 {
				m.reasoningDialog.loading = false
				m.reasoningDialog.err = humanError(v.err)
			} else {
				m.recordError(v.err)
			}
		} else {
			m.reasoning = v.value
			m.err = nil
			if v.seq != 0 {
				m.reasoningDialog.close()
				if m.settingsParent {
					return m, m.returnToSettings()
				}
			}
		}
		return m, nil
	case reasoningOptionsMsg:
		d := &m.reasoningDialog
		if v.epoch != m.epoch || !d.open || v.seq != d.seq {
			return m, nil
		}
		if v.model != m.model {
			return m, m.openReasoningDialog()
		}
		d.loading = false
		if v.err != nil {
			if d.auto {
				d.close()
				return m, nil
			}
			d.err = humanError(v.err)
			return m, nil
		}
		if len(v.options) == 0 && d.auto {
			d.close()
			return m, nil
		}
		if len(v.options) > 0 {
			d.options = []string{""}
			seen := map[string]bool{"": true}
			for _, option := range v.options {
				if option != "" && !seen[option] {
					d.options = append(d.options, option)
					seen[option] = true
				}
			}
			for i, option := range d.options {
				if option == m.reasoning {
					d.selected = i
					break
				}
			}
		}
		return m, nil
	case listenErrorMsg:
		if v.epoch != m.epoch || (v.listenGen != 0 && v.listenGen != m.listenGen) {
			return m, nil
		}
		m.mu.Lock()
		m.listening = false
		m.mu.Unlock()
		if isSupersededError(v.err) {
			return m, m.startListen()
		}
		m.disconnected = true
		if !m.networkErrorRecorded {
			m.recordError(formatConnectionError(v.err))
			m.networkErrorRecorded = true
		}
		return m, tea.Tick(time.Second*2, func(time.Time) tea.Msg { return retryListenMsg{epoch: v.epoch, listenGen: m.listenGen} })
	case retryListenMsg:
		if v.epoch == m.epoch && (v.listenGen == 0 || v.listenGen == m.listenGen) {
			client, _, epoch := m.current()
			if c, ok := client.(ReconnectControls); ok {
				return m, func() tea.Msg {
					c, err := c.Reconnect(context.Background())
					return reconnectMsg{client: c, err: err, epoch: epoch}
				}
			}
			return m, m.startListen()
		}
		return m, nil
	case reconnectMsg:
		if v.epoch != m.epoch {
			if c, ok := v.client.(ConnectionControls); ok {
				_ = c.Disconnect(context.Background())
			}
			return m, nil
		}
		if v.err != nil {
			m.disconnected = true
			if !m.networkErrorRecorded {
				m.recordError(formatConnectionError(v.err))
				m.networkErrorRecorded = true
			}
			return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return retryListenMsg{epoch: v.epoch, listenGen: m.listenGen} })
		}
		old := m.client
		m.promptHistory = nil
		m.historyIndex = -1
		m.historyBefore, m.historyExhausted, m.historyLoading = 0, false, false
		m.historyGeneration++
		m.client = v.client
		m.sub = nil
		m.listening = false
		m.scheduled = false
		m.listenGen++
		m.err = nil
		m.networkErrorRecorded = false
		m.disconnected = false
		if c, ok := old.(ConnectionControls); ok {
			_ = c.Disconnect(context.Background())
		}
		return m, m.startListen()
	case promptResultMsg:
		if v.epoch != m.epoch {
			return m, nil
		}
		if v.err != nil {
			m.recordError(v.err)
			if m.images == nil {
				m.images = make(map[string]session.Image)
			}
			for key, image := range v.images {
				m.images[key] = image
			}
			if m.input == "" {
				m.input = v.prompt
				m.inputCursor = len([]rune(m.input))
			}
		} else {
			m.err = nil
		}
		return m, nil
	case permissionResultMsg:
		if v.epoch != m.epoch {
			return m, nil
		}
		m.permissionBusy = false
		if v.err != nil {
			m.recordError(v.err)
		} else {
			if m.pending == v.id {
				m.pending = ""
				m.pendingName = ""
			}
			m.err = nil
		}
		return m, nil
	case tea.MouseWheelMsg:
		delta := 0
		if v.Button == tea.MouseWheelUp {
			delta = -1
		}
		if v.Button == tea.MouseWheelDown {
			delta = 1
		}
		if delta == 0 {
			return m, nil
		}
		if m.permissionDialog.open {
			d := &m.permissionDialog
			if next := d.selected + delta; !d.loading && next >= 0 && next < len(d.options) {
				d.selected = next
			}
		} else if m.reasoningDialog.open {
			d := &m.reasoningDialog
			if next := d.selected + delta; !d.loading && next >= 0 && next < len(d.options) {
				d.selected = next
			}
		} else if m.psDialog.open {
			d := &m.psDialog
			if d.viewingLog {
				if d.logScroll+delta >= 0 {
					d.logScroll += delta
				}
			} else if next := d.selected + delta; !d.loading && next >= 0 && next < len(d.items) {
				d.selected = next
			}
		} else if m.resumeDialog.open {
			d := &m.resumeDialog
			if next := d.selected + delta; next >= 0 && next < len(d.matches()) {
				d.selected = next
			}
		} else if m.jumptoDialog.open {
			d := &m.jumptoDialog
			if next := d.selected + delta; next >= 0 && next < len(d.matches()) {
				d.selected = next
			}
		} else if !m.providerDialog.open && !m.modelDialog.open && !m.connectDialog.open && !m.palette.open {
			return m, m.scroll(delta * 3)
		}
		return m, nil
	case tea.MouseClickMsg:
		if d := &m.permissionDialog; d.open {
			if v.Button == tea.MouseLeft && v.X > 0 && v.X < selectorBoxWidth(m.width)-1 && v.Y >= d.row && v.Y < d.row+d.visible {
				index := d.first + v.Y - d.row
				if value, err := d.selectOption(index); err == nil {
					d.selected = index
					return m, m.applyPermissionMode(value, d.seq)
				}
			}
			return m, nil
		}
		if d := &m.reasoningDialog; d.open {
			if v.Button == tea.MouseLeft && v.X > 0 && v.X < selectorBoxWidth(m.width)-1 {
				index := d.first + v.Y - d.row
				if v.Y >= d.row && v.Y < d.row+d.visible {
					if value, err := d.selectOption(index); err == nil {
						d.selected = index
						return m, m.applyReasoning(value)
					}
				}
			}
			return m, nil
		}
		d := &m.resumeDialog
		if d.open && !d.loading && d.err == "" && v.Button == tea.MouseLeft && v.X > 0 && v.X < selectorBoxWidth(m.width)-1 {
			row := v.Y - d.row
			if row >= 0 && row < d.visible && d.first+row < len(d.matches()) {
				d.selected = d.first + row
				return m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			}
		}
		if d := &m.jumptoDialog; d.open && !d.loading && d.err == "" && v.Button == tea.MouseLeft && v.X > 0 && v.X < selectorBoxWidth(m.width)-1 {
			row := v.Y - d.row
			if row >= 0 && row < d.visible && d.first+row < len(d.matches()) {
				d.selected = d.first + row
				return m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			}
		}
		if v.Button == tea.MouseLeft && v.X >= 0 && v.X < m.width && !d.open && !m.jumptoDialog.open && !m.providerDialog.open && !m.modelDialog.open && !m.connectDialog.open && !m.palette.open {
			if key, ok := m.toolClickRows[v.Y]; ok {
				target := m
				if m.toolClickPast[v.Y] && m.past != nil {
					target = m.past
				}
				if strings.HasPrefix(key, "group:") {
					if target.toolGroupsExpanded == nil {
						target.toolGroupsExpanded = make(map[string]bool)
					}
					target.toolGroupsExpanded[key] = !target.toolGroupsExpanded[key]
					target.markTranscriptDirty()
				} else if idx, ok := target.blockIndex[key]; ok && idx >= 0 && idx < len(target.blocks) && (target.blocks[idx].kind == blockTool || target.blocks[idx].kind == blockReasoning) {
					target.blocks[idx].expanded = !target.blocks[idx].expanded
					target.markTranscriptDirty()
				}
			}
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = v.Width, v.Height
		if m.longEditor != nil {
			m.longEditor.resize(m.width, m.height)
		}
		if m.systemContextEditor != nil {
			m.systemContextEditor.resize(m.width, m.height)
		}
		if m.initialSizePending && v.Width > 0 && v.Height > 0 {
			m.initialSizePending = false
			return m, m.listen()
		}
		return m, nil
	case btwMsg:
		if v.seq != m.btw.seq {
			if v.forkedID != "" {
				cleanupBTWSession(m.client, v.forkedID)
			}
			return m, nil
		}
		if v.forkedID != "" {
			m.btw.forkedID = v.forkedID
		}
		if v.err != nil {
			m.btw.err = v.err.Error()
			m.btw.active = false
			if m.btw.cancel != nil {
				m.btw.cancel()
				m.btw.cancel = nil
			}
			cleanupBTWSession(m.client, m.btw.forkedID)
			m.btw.forkedID = ""
			return m, nil
		}
		for _, ev := range v.events {
			switch ev.Type {
			case "delta", "text", "token":
				m.btw.answer += ev.Text
			case "message":
				if ev.Role == "assistant" && ev.Text != "" && m.btw.answer == "" {
					m.btw.answer = ev.Text
				}
			case "error":
				m.btw.err = ev.Text
			case "turn_end":
				m.btw.active = false
				if m.btw.cancel != nil {
					m.btw.cancel()
					m.btw.cancel = nil
				}
			}
		}
		if m.btw.active && v.ch != nil {
			return m, listenBTWCmd(v.seq, v.ch)
		}
		if m.btw.active {
			m.btw.active = false
			if m.btw.answer == "" && m.btw.err == "" {
				m.btw.err = "stream ended without response"
			}
			if m.btw.cancel != nil {
				m.btw.cancel()
				m.btw.cancel = nil
			}
		}
		if m.btw.forkedID != "" {
			cleanupBTWSession(m.client, m.btw.forkedID)
			m.btw.forkedID = ""
		}
		return m, nil
	case eventsMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		m.switchingTree = false
		if v.listenGen != 0 && v.listenGen != m.listenGen {
			return m, nil
		}
		if v.listenGen != 0 {
			m.mu.Lock()
			m.listening = false
			m.mu.Unlock()
		}
		if v.err != nil {
			m.switchingTree = false
			if !isSupersededError(v.err) {
				m.recordError(v.err)
			}
			if v.listenGen != 0 && m.client != nil {
				return m, m.startListen()
			}
			return m, nil
		}
		if len(v.events) > 0 {
			m.err = nil
			m.networkErrorRecorded = false
			m.disconnected = false
		}
		m.mu.Lock()
		if v.replace {
			m.events = append([]session.Event(nil), v.events...)
			m.viewOffset = 0
			m.resetTranscript()
			m.resetPast()
		} else {
			m.events = append(m.events, v.events...)
		}
		trimmed := len(m.events) > 2000
		if trimmed {
			m.events = append([]session.Event(nil), m.events[len(m.events)-2000:]...)
		}
		for _, e := range v.events {
			if e.Seq > m.after {
				m.after = e.Seq
			}
			if !v.replace && m.scrolled && (e.Type == "delta" || e.Type == "text" || e.Type == "message" || e.Type == "tool_start" || e.Type == "error") {
				m.hasUnreadOutput = true
			}
			m.applyEvent(e)
		}
		if v.replace && m.pendingForkNotice != "" {
			m.appendSystemBlock(blockSystem, "fork-notice", m.pendingForkNotice, "")
			m.pendingForkNotice = ""
		}
		if v.replace && m.initialNotice != "" {
			m.appendSystemBlock(blockSystem, "resume-notice", m.initialNotice, "")
			m.initialNotice = ""
		}
		if snapshot := v.snapshot; snapshot != nil {
			m.compactCount = snapshot.CompactCount
			m.applySnapshotContext(*snapshot)
			m.sessionCWD, m.model, m.reasoning, m.permissionMode = snapshot.CWD, snapshot.Model, snapshot.Reasoning, normalizePermissionMode(snapshot.PermissionMode)
			if snapshot.Title != "" {
				m.sessionFullTitle = snapshot.Title
				m.sessionTitle = clipText(snapshot.Title, 30)
			}
			if snapshot.Seq > m.after {
				m.after = snapshot.Seq
			}
			m.active = snapshot.Active
			if m.active && m.activeStartedAt.IsZero() {
				m.activeStartedAt = time.Now()
			} else if !m.active {
				m.activeStartedAt = time.Time{}
			}
			if len(v.events) > 0 {
				m.windowOldest = v.events[0].Seq
			}
			m.pending, m.pendingName = "", ""
			m.queuedMessages = append([]string(nil), snapshot.QueuedMessages...)
			m.backgrounds = append([]session.Background(nil), snapshot.Backgrounds...)
			if len(snapshot.Pending) > 0 {
				p := snapshot.Pending[0]
				m.pending, m.pendingName = p.ID, p.Description
				if m.pendingName == "" {
					m.pendingName = p.Tool
				}
			}
		}
		if trimmed {
			m.seenEventSeq = make(map[uint64]struct{}, len(m.events))
			for _, event := range m.events {
				if event.Seq > 0 {
					m.seenEventSeq[event.Seq] = struct{}{}
				}
			}
		}
		burst := v.listenGen != 0 && len(v.events) > 0 && !m.scheduled
		if burst {
			m.scheduled = true
		}
		var timer tea.Cmd
		if !m.toolTimer && (m.active || m.hasRunningToolTimer() || m.hasRunningBackground()) {
			m.toolTimer = true
			m.timerSecond = time.Now().Unix()
			timer = toolTimerCmd(m.epoch, m.active)
		}
		epoch, gen := m.epoch, m.listenGen
		m.mu.Unlock()
		if v.listenGen == 0 {
			return m, timer
		}
		if burst {
			return m, tea.Batch(timer, tea.Tick(m.frame, func(time.Time) tea.Msg { return frameMsg{epoch: epoch, listenGen: gen} }))
		}
		return m, tea.Batch(timer, m.startListen())
	case resumeListMsg:
		if v.epoch != m.epoch || !m.resumeDialog.open || v.seq != m.resumeDialog.seq {
			return m, nil
		}
		m.resumeDialog.loading = false
		m.resumeDialog.items = v.items
		sort.SliceStable(m.resumeDialog.items, func(i, j int) bool { return m.resumeDialog.items[i].UpdatedAt.After(m.resumeDialog.items[j].UpdatedAt) })
		if v.err != nil {
			m.resumeDialog.err = v.err.Error()
		}
		return m, nil
	case ecosystemMsg:
		d := &m.jumptoDialog
		if v.epoch != m.epoch || !d.open || v.seq != d.seq {
			return m, nil
		}
		d.loading = false
		if v.err != nil {
			d.err = humanError(v.err)
			return m, nil
		}
		d.ecosystem = v.kind
		d.err = ""
		d.items = nil
		d.selected = 0
		for _, item := range v.items {
			state := "off"
			if item.Enabled {
				state = "on"
			}
			role := "[" + state + "]"
			desc := item.Description
			if item.Health != "" {
				switch item.Health {
				case "error":
					role = "[err]"
					if item.Error != "" {
						desc = item.Error
					}
				case "healthy":
					role = fmt.Sprintf("[on·%d]", item.ToolCount)
				}
			}
			text := strings.TrimSpace(item.Name + " " + desc)
			d.items = append(d.items, jumptoMessage{id: item.Name, parent: state, role: role, text: text, description: desc})
		}
		return m, nil
	case jumptoListMsg:
		if v.epoch != m.epoch || !m.jumptoDialog.open || v.seq != m.jumptoDialog.seq {
			return m, nil
		}
		m.jumptoDialog.loading = false
		if m.jumptoDialog.tree {
			m.jumptoDialog.treeHasMore = len(v.entries) == 200
			m.jumptoDialog.items = treeMessages(v.entries, m.sessionLeaf)
		} else {
			m.jumptoDialog.items = jumptoMessages(v.entries)
		}
		if v.err != nil {
			m.jumptoDialog.err = v.err.Error()
		} else if len(m.jumptoDialog.items) == 0 {
			m.jumptoDialog.err = "no messages in this session yet"
		}
		m.jumptoDialog.selected = 0
		if m.jumptoDialog.tree {
			for i, item := range m.jumptoDialog.items {
				if item.active {
					m.jumptoDialog.selected = i
					break
				}
			}
		}
		return m, nil
	case sessionMsg:
		m.switchingTree = false
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if v.err != nil {
			m.recordError(v.err)
			return m, nil
		}
		m.mu.Lock()
		m.promptHistory = nil
		m.historyIndex = -1
		m.historyBefore, m.historyExhausted, m.historyLoading = 0, false, false
		m.historyGeneration++
		m.sessionID = v.snapshot.ID
		m.networkErrorRecorded = false
		m.pendingForkNotice = ""
		m.sessionFullTitle = v.snapshot.Title
		m.sessionTitle = clipText(v.snapshot.Title, 30)
		m.sessionCWD = v.snapshot.CWD
		m.sessionLeaf = v.snapshot.Leaf
		m.model = v.snapshot.Model
		m.reasoning = v.snapshot.Reasoning
		m.permissionMode = normalizePermissionMode(v.snapshot.PermissionMode)
		m.compactCount = v.snapshot.CompactCount
		m.backgrounds = append([]session.Background(nil), v.snapshot.Backgrounds...)
		m.backgroundTail = nil
		m.bgTailLoading = false
		m.psDialog.close()
		m.metrics = usage{max: m.contextMax, maxKnown: m.contextMax > 0}
		m.applySnapshotContext(v.snapshot)
		m.epoch++
		m.sub = nil
		m.listening = false
		m.scheduled = false
		m.listenGen++
		m.after = 0
		m.events = nil
		m.resetTranscript()
		m.resetPast()
		if v.forkedFromID != "" {
			sourceName := v.forkedFromTitle
			if sourceName == "" {
				sourceName = "(New conversation)"
			}
			notice := fmt.Sprintf("forked from '%s' (%s)", sourceName, v.forkedFromID)
			m.pendingForkNotice = notice
			m.appendSystemBlock(blockSystem, "fork-notice", notice, "")
		}
		m.toolTimer = false
		m.viewOffset = 0
		m.scrolled = false
		m.pending = ""
		m.pendingName = ""
		m.permissionBusy = false
		m.active, m.interrupting = v.snapshot.Active, false
		m.browsing, m.vimG, m.searchEditing = false, false, false
		m.searchQuery, m.searchInput, m.searchNotice, m.searchPos = "", "", "", 0
		m.ecoForm.close()
		m.providerDialog.close()
		m.modelDialog.close()
		m.reasoningDialog.close()
		m.permissionDialog.close()
		m.psDialog.close()
		m.backgrounds = nil
		m.backgroundTail = nil
		m.bgTailLoading = false
		m.resumeDialog.close()
		m.jumptoDialog.close()
		m.settingsParent = false
		var timer tea.Cmd
		if m.active {
			m.toolTimer = true
			m.animationFrame = 0
			m.timerSecond = time.Now().Unix()
			timer = toolTimerCmd(m.epoch, true)
		}
		m.mu.Unlock()
		return m, tea.Batch(m.listen(), m.loadSessionInfo(), timer)
	case connectionMsg:
		if v.connectSeq != 0 && v.connectSeq != m.connectSeq {
			// A slower, superseded connect attempt must not leak its socket.
			if v.client != nil {
				if cc, ok := v.client.(ConnectionControls); ok {
					_ = cc.Disconnect(context.Background())
				}
			}
			return m, nil
		}
		if v.err != nil {
			if v.popup {
				m.connectDialog.connecting = false
				m.connectDialog.err = humanError(v.err)
				m.connectDialog.open = true
			} else {
				m.recordError(v.err)
			}
			return m, nil
		}
		if v.client == nil {
			if v.popup {
				m.connectDialog.connecting = false
				m.connectDialog.err = "connection returned no client"
				m.connectDialog.open = true
			} else {
				m.recordError(fmt.Errorf("connection returned no client"))
			}
			return m, nil
		}
		m.connectDialog.close()
		m.mu.Lock()
		old := m.client
		m.promptHistory = nil
		m.historyIndex = -1
		m.historyBefore, m.historyExhausted, m.historyLoading = 0, false, false
		m.historyGeneration++
		m.client = v.client
		m.networkErrorRecorded = false
		m.epoch++
		m.sub = nil
		m.listening = false
		m.scheduled = false
		m.listenGen++
		m.after = 0
		m.events = nil
		m.sessionTitle = ""
		m.sessionFullTitle = ""
		m.sessionCWD = ""
		m.model = ""
		m.reasoning = ""
		m.permissionMode = "yolo"
		m.compactCount = 0
		m.metrics = usage{max: m.contextMax, maxKnown: m.contextMax > 0}
		m.resetTranscript()
		m.resetPast()
		m.viewOffset = 0
		m.toolTimer = false
		m.scrolled = false
		m.pending = ""
		m.pendingName = ""
		m.permissionBusy = false
		m.active, m.interrupting = false, false
		m.browsing, m.vimG, m.searchEditing = false, false, false
		m.searchQuery, m.searchInput, m.searchNotice, m.searchPos = "", "", "", 0
		m.ecoForm.close()
		m.providerDialog.close()
		m.modelDialog.close()
		m.reasoningDialog.close()
		m.permissionDialog.close()
		m.psDialog.close()
		m.backgrounds = nil
		m.backgroundTail = nil
		m.bgTailLoading = false
		m.resumeDialog.close()
		m.jumptoDialog.close()
		m.err = nil
		m.herdrKey = ""
		m.pendingForkNotice = ""
		m.mu.Unlock()
		if oldConn, ok := old.(ConnectionControls); ok {
			_ = oldConn.Disconnect(context.Background())
		}
		return m, tea.Batch(m.listen(), m.loadSessionInfo())
	case providerTemplatesMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if !m.providerDialog.open || v.seq != 0 && v.seq != m.providerDialog.seq {
			return m, nil
		}
		if v.err != nil {
			m.providerDialog.templatesLoading = false
			m.providerDialog.templateErr = humanError(v.err)
			return m, nil
		}
		m.providerDialog.setTemplates(v.templates)
		return m, nil
	case providerApplyMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if !m.providerDialog.open || v.seq != 0 && v.seq != m.providerDialog.seq {
			return m, nil
		}
		if v.err != nil {
			m.providerDialog.connecting = false
			m.providerDialog.err = humanError(v.err)
			return m, nil
		}
		m.providerDialog.connecting = false
		m.providerDialog.success = true
		m.providerDialog.modelCount = len(v.models)
		return m, tea.Tick(time.Second, func(time.Time) tea.Msg { return providerCloseMsg{seq: v.seq} })
	case providerCloseMsg:
		if m.providerDialog.open && m.providerDialog.success && v.seq == m.providerDialog.seq {
			count := m.providerDialog.modelCount
			m.providerDialog.close()
			if m.model != "" {
				return m, m.openReasoningDialogAuto()
			}
			if count > 0 {
				return m, m.openModelDialog("")
			}
		}
		return m, nil
	case modelOptionsMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if !m.modelDialog.open || v.seq != 0 && v.seq != m.modelDialog.seq {
			return m, nil
		}
		if v.err != nil {
			m.modelDialog.loading = false
			m.modelDialog.err = v.err.Error()
			return m, nil
		}
		m.modelDialog.loading = false
		m.modelDialog.items = normalizeModelOptions(m.modelDialog.current, v.items)
		m.modelDialog.selectCurrent()
		return m, nil
	case modelApplyMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if !m.modelDialog.open || v.seq != 0 && v.seq != m.modelDialog.seq {
			return m, nil
		}
		if v.err != nil {
			m.modelDialog.loading = false
			m.modelDialog.err = v.err.Error()
			return m, nil
		}
		if m.model != v.model {
			m.reasoning = ""
			m.contextMax = 0
			m.metrics.seen = false
			m.metrics.used, m.metrics.usedKnown = 0, false
			m.metrics.max, m.metrics.maxKnown = 0, false
			m.metrics.input, m.metrics.inputTotal, m.metrics.cacheRead, m.metrics.cacheWrite = 0, 0, 0, 0
			m.metrics.output, m.metrics.reasoning, m.metrics.total = 0, 0, 0
			m.metrics.inputKnown, m.metrics.cacheKnown, m.metrics.outputKnown, m.metrics.reasoningKnown, m.metrics.totalKnown = false, false, false, false, false
		}
		m.model = v.model
		m.modelDialog.close()
		cmds := []tea.Cmd{
			m.loadModelContext(),
			func() tea.Msg {
				return eventsMsg{events: []session.Event{{Type: "command", Text: "Model: " + v.model}}, epoch: v.epoch}
			},
		}
		if m.settingsParent {
			m.returnToSettings()
		} else if cmd := m.openReasoningDialogAuto(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)
	case imagePasteMsg:
		m.attachImage(v.image)
		return m, nil
	case tea.PasteMsg:
		content := normalizePaste(v.Content)
		if m.longEditor != nil {
			var cmd tea.Cmd
			m.longEditor.textarea, cmd = m.longEditor.textarea.Update(tea.PasteMsg{Content: content})
			return m, cmd
		}
		if m.searchEditing {
			m.searchInput += strings.ReplaceAll(content, "\n", " ")
			return m, nil
		}
		if m.ecoForm.open {
			return m, m.ecoForm.paste(content)
		}
		if m.reasoningDialog.open || m.permissionDialog.open || m.psDialog.open {
			return m, nil
		}
		if m.resumeDialog.open {
			updated, cmd := m.resumeDialog.query.Update(tea.PasteMsg{Content: content})
			m.resumeDialog.query = updated
			m.resumeDialog.selected = 0
			return m, cmd
		}
		if m.jumptoDialog.open {
			updated, cmd := m.jumptoDialog.query.Update(tea.PasteMsg{Content: content})
			m.jumptoDialog.query = updated
			m.jumptoDialog.selected = 0
			return m, cmd
		}
		if m.providerDialog.open {
			return m, m.providerDialog.paste(content)
		}
		if m.modelDialog.open {
			return m, m.modelDialog.paste(content)
		}
		if m.connectDialog.open {
			return m, m.connectDialog.paste(content)
		}
		if m.palette.open {
			m.palette.query += strings.ReplaceAll(content, "\n", " ")
			m.paletteClamp()
			return m, nil
		}
		if m.browsing {
			return m, nil
		}
		m.insertPaste(content)
		m.historyIndex = -1
		return m, nil
	case pasteErrorMsg:
		message := "paste failed: " + v.err.Error()
		if m.providerDialog.open {
			m.providerDialog.connecting = false
			m.providerDialog.err = message
			return m, nil
		}
		if m.modelDialog.open {
			m.modelDialog.loading = false
			m.modelDialog.err = message
			return m, nil
		}
		if m.connectDialog.open {
			m.connectDialog.connecting = false
			m.connectDialog.err = message
			return m, nil
		}
		m.recordError(fmt.Errorf("%s", message))
		return m, nil
	case frameMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if v.listenGen != 0 && v.listenGen != m.listenGen {
			return m, nil
		}
		m.mu.Lock()
		m.scheduled = false
		m.mu.Unlock()
		return m, m.startListen()
	case psListMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if !m.psDialog.open || (v.seq != 0 && v.seq != m.psDialog.seq) {
			return m, nil
		}
		m.psDialog.loading = false
		if v.err != nil {
			m.psDialog.err = v.err.Error()
			return m, nil
		}
		m.psDialog.items = append([]session.Background(nil), v.items...)
		m.backgrounds = append([]session.Background(nil), v.items...)
		m.psDialog.clamp()
		return m, nil
	case psLogMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if !m.psDialog.open || (v.seq != 0 && v.seq != m.psDialog.seq) {
			return m, nil
		}
		m.psDialog.loading = false
		if v.err != nil {
			m.psDialog.err = v.err.Error()
			return m, nil
		}
		m.psDialog.logID = v.id
		m.psDialog.logText = v.text
		return m, nil
	case psKillMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		if !m.psDialog.open || (v.seq != 0 && v.seq != m.psDialog.seq) {
			return m, nil
		}
		if v.err != nil {
			m.psDialog.loading = false
			m.psDialog.err = v.err.Error()
			return m, nil
		}
		return m, m.refreshPSDialog()
	case bgTailsMsg:
		if v.epoch != 0 && v.epoch != m.epoch {
			return m, nil
		}
		m.mu.Lock()
		m.bgTailLoading = false
		if m.backgroundTail == nil {
			m.backgroundTail = make(map[string]string, len(v.tails))
		}
		for id, line := range v.tails {
			m.backgroundTail[id] = line
		}
		m.mu.Unlock()
		return m, nil
	case toolTickMsg:
		if v.epoch != m.epoch {
			return m, nil
		}
		m.toolTimer = false
		now := time.Now().Unix()
		secondChanged := now != m.timerSecond
		if secondChanged && m.hasRunningToolTimer() {
			m.markTranscriptDirty()
		}
		m.timerSecond = now
		if m.active {
			m.animationFrame = (m.animationFrame + 1) % len(turbineFrames)
		}
		if m.btw.active {
			m.btw.frame = (m.btw.frame + 1) % len(turbineFrames)
		}
		var cmds []tea.Cmd
		if secondChanged && m.hasRunningBackground() {
			if cmd := m.fetchBackgroundTailsCmd(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if m.active || m.hasRunningToolTimer() || m.hasRunningBackground() || m.btw.active {
			m.toolTimer = true
			cmds = append(cmds, toolTimerCmd(m.epoch, m.active || m.btw.active))
		}
		if len(cmds) > 0 {
			return m, tea.Batch(cmds...)
		}
		return m, nil
	case tea.KeyPressMsg:
		k := v.Key()
		if m.longEditor != nil {
			if k.Mod&tea.ModCtrl != 0 && (k.Code == 's' || k.Code == 'S') {
				m.input = m.longEditor.textarea.Value()
				m.inputCursor = m.longEditor.cursorPos()
				m.historyIndex = -1
				m.longEditor = nil
				return m, nil
			}
			if k.Code == tea.KeyEscape {
				m.longEditor = nil
				return m, nil
			}
			if isPasteKey(k) {
				return m, clipboardPasteCmd()
			}
			var cmd tea.Cmd
			m.longEditor.textarea, cmd = m.longEditor.textarea.Update(v)
			return m, cmd
		}
		if m.systemContextEditor != nil {
			if k.Mod&tea.ModCtrl != 0 && (k.Code == 's' || k.Code == 'S') {
				content := m.systemContextEditor.textarea.Value()
				m.systemContextEditor = nil
				client, _, epoch := m.current()
				if sc, ok := client.(SystemContextControls); ok && client != nil {
					return m, func() tea.Msg {
						return systemContextSavedMsg{err: sc.SetSystemContext(context.Background(), content), epoch: epoch}
					}
				}
				return m, nil
			}
			if k.Code == tea.KeyEscape {
				m.systemContextEditor = nil
				if m.settingsParent {
					return m, m.returnToSettings()
				}
				return m, nil
			}
			if isPasteKey(k) {
				return m, clipboardPasteCmd()
			}
			var cmd tea.Cmd
			m.systemContextEditor.textarea, cmd = m.systemContextEditor.textarea.Update(v)
			return m, cmd
		}
		if isInterruptKey(k) {
			return m, func() tea.Msg { return tea.Quit() }
		}
		if k.Mod&tea.ModCtrl != 0 && (k.Code == 'y' || k.Code == 'n') && m.pending != "" && !m.permissionBusy {
			id := m.pending
			client, sessionID, epoch := m.current()
			if client != nil {
				m.permissionBusy = true
				allow := k.Code == 'y'
				return m, func() tea.Msg {
					return permissionResultMsg{err: client.Permission(context.Background(), sessionID, id, allow), id: id, epoch: epoch}
				}
			}
		}
		if m.ecoForm.open {
			cmd, submit := m.ecoForm.update(v)
			if submit {
				p, err := m.ecoForm.pending()
				if err != nil {
					m.ecoForm.err = err.Error()
					return m, nil
				}
				m.ecoForm.close()
				return m, m.confirmEcosystem(p)
			}
			return m, cmd
		}
		if cmd, handled := m.handlePSKey(k); handled {
			return m, cmd
		}
		if d := &m.permissionDialog; d.open {
			switch k.Code {
			case tea.KeyEscape:
				d.close()
				if m.settingsParent {
					return m, m.returnToSettings()
				}
			case tea.KeyUp:
				if !d.loading && d.selected > 0 {
					d.selected--
				}
			case tea.KeyDown:
				if !d.loading && d.selected+1 < len(d.options) {
					d.selected++
				}
			case tea.KeyEnter:
				if value, err := d.selectOption(d.selected); err == nil {
					return m, m.applyPermissionMode(value, d.seq)
				}
			}
			return m, nil
		}
		if d := &m.reasoningDialog; d.open {
			switch k.Code {
			case tea.KeyEscape:
				d.close()
				if m.settingsParent {
					return m, m.returnToSettings()
				}
			case tea.KeyUp:
				if !d.loading && d.selected > 0 {
					d.selected--
				}
			case tea.KeyDown:
				if !d.loading && d.selected+1 < len(d.options) {
					d.selected++
				}
			case tea.KeyEnter:
				if value, err := d.selectOption(d.selected); err == nil {
					return m, m.applyReasoning(value)
				} else if !d.loading && len(d.options) == 0 && d.err == "" {
					d.err = "Reasoning effort is not supported by this model; use /model to switch"
				}
			}
			return m, nil
		}
		// Bubble Tea's textinput Paste command emits an unexported message, so
		// route Ctrl+V through the exported tea.PasteMsg path instead. Bracketed
		// terminal paste already arrives as tea.PasteMsg and is handled above.
		if isPasteKey(k) {
			if !m.searchEditing && !m.reasoningDialog.open && !m.permissionDialog.open && !m.psDialog.open && !m.resumeDialog.open && !m.jumptoDialog.open && !m.providerDialog.open && !m.modelDialog.open && !m.connectDialog.open && !m.palette.open && !m.browsing {
				return m, clipboardImagePasteCmd()
			}
			return m, clipboardPasteCmd()
		}
		if m.btw.open && k.Mod&tea.ModCtrl != 0 && (k.Code == 'o' || k.Code == 'O') {
			m.btw.expanded = !m.btw.expanded
			return m, nil
		}
		if m.btw.open && k.Code == tea.KeyEscape {
			m.btw.open = false
			m.btw.active = false
			if m.btw.cancel != nil {
				m.btw.cancel()
				m.btw.cancel = nil
			}
			if m.btw.forkedID != "" {
				cleanupBTWSession(m.client, m.btw.forkedID)
				m.btw.forkedID = ""
			}
			return m, nil
		}
		if m.resumeDialog.open {
			d := &m.resumeDialog
			switch k.Code {
			case tea.KeyEscape:
				d.close()
			case tea.KeyTab:
				var prevID string
				if matches := d.matches(); d.selected >= 0 && d.selected < len(matches) {
					prevID = matches[d.selected].ID
				}
				d.cwdOnly = !d.cwdOnly
				d.selected = 0
				if prevID != "" {
					for i, item := range d.matches() {
						if item.ID == prevID {
							d.selected = i
							break
						}
					}
				}
			case tea.KeyUp:
				if d.selected > 0 {
					d.selected--
				}
			case tea.KeyDown:
				if d.selected+1 < len(d.matches()) {
					d.selected++
				}
			case tea.KeyEnter:
				if !d.loading && len(d.matches()) > 0 {
					id := d.matches()[d.selected].ID
					client, current, epoch := m.current()
					if sc, ok := client.(SessionControls); ok {
						d.close()
						return m, func() tea.Msg {
							s, err := sc.Session(context.Background(), current, "resume", id)
							return sessionMsg{snapshot: s, err: err, epoch: epoch}
						}
					}
				}
			default:
				updated, cmd := d.query.Update(v)
				d.query = updated
				d.selected = 0
				return m, cmd
			}
			return m, nil
		}
		if m.jumptoDialog.open {
			d := &m.jumptoDialog
			switch k.Code {
			case tea.KeyEscape:
				wasSkillPick := d.skillpick
				d.close()
				if wasSkillPick {
					runes := []rune(m.input)
					pos := m.cursorPos()
					if pos > 0 && runes[pos-1] == '@' {
						m.input = string(append(append([]rune(nil), runes[:pos-1]...), runes[pos:]...))
						m.inputCursor = pos - 1
					} else {
						m.input = strings.TrimSuffix(m.input, "@")
					}
				}
			case tea.KeyUp:
				if d.selected > 0 {
					d.selected--
				}
			case tea.KeyDown:
				if d.selected+1 < len(d.matches()) {
					d.selected++
				}
			case tea.KeyPgUp:
				if d.tree && d.offset > 0 {
					return m, m.loadTreePage(d.offset - 200)
				}
			case tea.KeyPgDown:
				if d.tree && d.treeHasMore {
					return m, m.loadTreePage(d.offset + 200)
				}
			case tea.KeyEnter:
				if d.err != "" {
					if d.ecosystem == "confirm" {
						d.err = ""
						return m, m.ecosystemList(m.ecoPending.kind)
					}
					d.err = ""
					return m, nil
				}
				if !d.loading && len(d.matches()) > 0 {
					item := d.matches()[d.selected]
					if d.tree {
						return m, m.switchTree(item.id)
					}
					if d.settings {
						return m, m.editSetting(item.id)
					}
					if d.theme {
						return m, m.selectTheme(item.id)
					}
					if d.ecosystem == "confirm" {
						return m, m.ecosystemConfirm(item)
					}
					if d.skillpick {
						return m, m.skillPick(item)
					}
					if d.ecosystem != "" {
						return m, m.ecosystemToggle(item)
					}
					return m, m.applyJumptoMessage(item)
				}
			default:
				updated, cmd := d.query.Update(v)
				d.query = updated
				d.selected = 0
				return m, cmd
			}
			return m, nil
		}
		if m.providerDialog.open {
			cmd, consumed, submit, _, cfg := m.providerDialog.update(v)
			if submit {
				return m, m.applyProvider(cfg)
			}
			if consumed {
				return m, cmd
			}
		}
		if m.modelDialog.open {
			if k.Code == tea.KeyEscape && m.settingsParent {
				m.modelDialog.close()
				return m, m.returnToSettings()
			}
			cmd, consumed, selected, value := m.modelDialog.update(v)
			if selected {
				return m, m.applyModel(value)
			}
			if consumed {
				return m, cmd
			}
		}
		if m.connectDialog.open {
			wasConnecting := m.connectDialog.connecting
			cmd, consumed, submit, cancel := m.connectDialog.update(v)
			if cancel && wasConnecting {
				m.mu.Lock()
				m.connectSeq++
				m.mu.Unlock()
			}
			if submit {
				rawURL, token := m.connectDialog.values()
				return m, m.startConnect(rawURL, token, true)
			}
			if consumed {
				return m, cmd
			}
		}
		if m.searchEditing {
			return m, m.searchKey(k)
		}
		if k.Mod&tea.ModCtrl != 0 && (k.Code == 'k' || k.Code == 'K') && !m.palette.open {
			m.openPalette()
			return m, nil
		}
		if k.Mod&tea.ModCtrl != 0 && (k.Code == 't' || k.Code == 'T') && strings.TrimSpace(m.input) == "" {
			if m.toggleLastTool() {
				return m, nil
			}
		}
		if cmd, consumed := m.paletteKey(k); consumed {
			return m, cmd
		}
		if k.Mod&tea.ModCtrl != 0 && (k.Code == 'b' || k.Code == 'B') {
			m.browsing = !m.browsing
			m.vimG = false
			return m, nil
		}
		if m.browsing {
			if k.Code == tea.KeyEscape && m.active {
				if !m.interrupting {
					client, id, epoch := m.current()
					if client != nil {
						m.interrupting = true
						return m, func() tea.Msg { return interruptMsg{epoch: epoch, err: client.Cancel(context.Background(), id)} }
					}
				}
				return m, nil
			}
			return m, m.browseKey(k)
		}
		if k.Mod&tea.ModCtrl != 0 && (k.Code == 'e' || k.Code == 'E') {
			cursor := len([]rune(m.expandPastes(string([]rune(m.input)[:m.cursorPos()]))))
			m.longEditor = newLongTextEditor(m.expandPastes(m.input), cursor, m.width, m.height)
			return m, nil
		}
		if k.Code == tea.KeyEnter && k.Mod&(tea.ModShift|tea.ModAlt) != 0 {
			m.insertInput("\n")
			return m, nil
		}
		switch k.Code {
		case tea.KeyEscape:
			if m.active {
				if !m.interrupting {
					client, id, epoch := m.current()
					if client != nil {
						m.interrupting = true
						return m, func() tea.Msg { return interruptMsg{epoch: epoch, err: client.Cancel(context.Background(), id)} }
					}
				}
				return m, nil
			}
			if m.historyIndex >= 0 && m.historyIndex < len(m.promptHistory) && m.input == m.promptHistory[m.historyIndex] {
				m.input = ""
				m.inputCursor = -1
				m.historyIndex = -1
				return m, nil
			}
			return m, nil
		case tea.KeyEnter:
			if m.switchingTree {
				m.recordError(fmt.Errorf("switching branch, please wait"))
				return m, nil
			}
			draft := m.input
			p := strings.TrimSpace(m.expandPastes(m.input))
			if strings.HasPrefix(p, "/") {
				m.input = ""
				m.inputCursor = -1
				return m, m.runSlashCommand(p)
			}
			m.input = ""
			m.inputCursor = -1
			m.historyIndex = -1
			client, sessionID, epoch := m.current()
			if p != "" && client == nil {
				m.input = draft
				m.recordError(fmt.Errorf("no connected backend"))
				return m, nil
			}
			if p != "" && client != nil {
				attached := make(map[string]session.Image)
				var images []session.Image
				for i := uint64(1); i <= m.imageCounter; i++ {
					marker := fmt.Sprintf("[Image #%d]", i)
					if image, ok := m.images[marker]; ok && strings.Contains(p, marker) {
						attached[marker] = image
						images = append(images, image)
					}
				}
				if len(images) > 0 {
					if _, ok := client.(ImagePromptClient); !ok {
						m.input = draft
						m.recordError(fmt.Errorf("backend does not support images"))
						return m, nil
					}
				}
				m.images = nil
				m.addPromptHistory(p)
				m.mu.Lock()
				m.resetPast()
				m.scrolled = false
				m.hasUnreadOutput = false
				m.mu.Unlock()
				return m, func() tea.Msg {
					var e error
					if len(images) > 0 {
						e = client.(ImagePromptClient).PromptImages(context.Background(), sessionID, p, images)
					} else {
						e = client.Prompt(context.Background(), sessionID, p)
					}
					return promptResultMsg{err: e, prompt: draft, epoch: epoch, images: attached}
				}
			}
		case tea.KeyBackspace, tea.KeyDelete, tea.KeyLeft, tea.KeyRight, tea.KeyHome, tea.KeyEnd:
			if k.Mod == 0 && m.pasteKey(k) {
				return m, nil
			}
			return m, m.editComposer(v)
		case tea.KeyUp:
			if m.historyIndex == 0 && m.canNavigatePromptHistory() && !m.historyExhausted && m.historyBefore != 0 {
				return m, m.loadComposerHistory()
			}
			if m.input == "" && len(m.promptHistory) == 0 && !m.historyExhausted {
				return m, m.loadComposerHistory()
			}
			if m.canNavigatePromptHistory() {
				m.historyMove(-1)
			} else {
				return m, m.editComposer(v)
			}
		case tea.KeyDown:
			if m.canNavigatePromptHistory() && m.historyIndex >= 0 {
				m.historyMove(1)
			} else {
				return m, m.editComposer(v)
			}
		case tea.KeyPgUp:
			return m, m.scroll(-(m.height - 4))
		case tea.KeyPgDown:
			return m, m.scroll(m.height - 4)
		default:
			if k.Mod&tea.ModCtrl != 0 && (k.Code == 'u' || k.Code == 'U') {
				if m.input != "" {
					m.addPromptHistory(m.input)
				}
				m.input, m.inputCursor = "", -1
				return m, nil
			}
			if k.Text == "/" && strings.TrimSpace(m.input) == "" {
				m.openPalette()
				return m, nil
			}
			if k.Text == "@" {
				runes := []rune(m.input)
				pos := m.cursorPos()
				if pos == 0 || unicode.IsSpace(runes[pos-1]) {
					// "@" opens the skill picker; choosing a skill replaces the
					// "@" with an @name reference the engine expands at turn time.
					m.insertInput("@")
					return m, m.skillPicker()
				}
			}
			m.historyIndex = -1
			return m, m.editComposer(v)
		}
		return m, nil
	}
	return m, nil
}
func (m *Model) attachImage(image session.Image) {
	if m.images == nil {
		m.images = make(map[string]session.Image)
	}
	m.imageCounter++
	marker := fmt.Sprintf("[Image #%d]", m.imageCounter)
	m.images[marker] = image
	m.insertInput(marker + " ")
}

func (m *Model) commandInput() tea.Cmd {
	p := strings.TrimSpace(m.expandPastes(m.input))
	if !strings.HasPrefix(p, "/") {
		return nil
	}
	m.input = ""
	m.inputCursor = -1
	return m.runSlashCommand(p)
}

func (m *Model) runSlashCommand(p string) tea.Cmd {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "/") {
		return nil
	}
	if strings.HasPrefix(p, "/image ") {
		path := strings.Trim(strings.TrimSpace(strings.TrimPrefix(p, "/image ")), "\"'")
		image, err := loadImage(path)
		if err != nil {
			m.recordError(fmt.Errorf("image: %w", err))
			return nil
		}
		m.attachImage(image)
		return nil
	}
	client, sessionID, epoch := m.current()
	parts := strings.Fields(p)
	if len(parts) > 0 && strings.TrimPrefix(parts[0], "/") == "jumpto" {
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		if n, e := strconv.Atoi(arg); e == nil {
			// Direct jump by history offset keeps its original behavior.
			if hc, ok := client.(HistoryControls); ok {
				m.pastSeq++
				seq := m.pastSeq
				m.pastLoading = true
				return func() tea.Msg {
					entries, e := hc.History(context.Background(), sessionID, n, 200)
					return historyPageMsg{entries: entries, epoch: epoch, seq: seq, err: e}
				}
			}
			m.mu.Lock()
			m.viewOffset = n
			if m.viewOffset < 0 {
				m.viewOffset = 0
			}
			if rows := len(m.transcriptWithPermission()); m.viewOffset > rows {
				m.viewOffset = rows
			}
			m.mu.Unlock()
			return nil
		}
		// Bare `/jumpto` (or a non-numeric argument) opens the message
		// selector so the user can pick the destination message.
		return m.openJumptoDialog(arg)
	}
	if len(parts) > 0 {
		method := strings.TrimPrefix(parts[0], "/")
		switch method {
		case "exit":
			return func() tea.Msg { return tea.Quit() }
		case "help":
			return func() tea.Msg {
				return eventsMsg{events: []session.Event{{Type: "help", Text: helpText()}}}
			}
		case "settings":
			return m.openSettingsDialog()
		case "ps":
			return m.openPSDialog()
		case "skill", "skills", "mcp", "extension", "extensions":
			if _, ok := client.(EcosystemControls); !ok && method != "skill" {
				break
			}
			kind := method
			if kind == "skills" {
				kind = "skill"
			} else if kind == "extensions" {
				kind = "extension"
			}
			arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
			return m.ecosystemCommand(kind, arg)
		}
	}
	method := strings.TrimPrefix(parts[0], "/")
	switch method {
	case "permission":
		arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(p, parts[0])))
		if arg == "" {
			m.openPermissionDialog()
			return nil
		}
		if arg != "ask" && arg != "yolo" {
			m.recordError(fmt.Errorf("permission mode must be ask or yolo"))
			return nil
		}
		return m.applyPermissionMode(arg, 0)
	case "reasoning":
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		if arg == "" {
			return m.openReasoningDialog()
		}
		if arg == "default" {
			arg = ""
		}
		c, ok := client.(Controls)
		if !ok {
			m.recordError(fmt.Errorf("reasoning is unavailable for this backend"))
			return nil
		}
		return func() tea.Msg {
			return reasoningMsg{value: arg, err: c.Command(context.Background(), sessionID, "reasoning", arg), epoch: epoch}
		}
	case "resume":
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		if arg == "" {
			return m.openResumeDialog()
		}
	case "model":
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		return m.openModelDialog(arg)
	case "btw":
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		if arg == "" {
			m.recordError(fmt.Errorf("usage: /btw <question>"))
			return nil
		}
		return m.startBTW(arg)
	case "steer", "queue":
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		if method == "queue" && (arg == "clear" || arg == "cancel") {
			c, ok := client.(Controls)
			if !ok {
				m.recordError(fmt.Errorf("/queue clear requires a connected backend"))
				return nil
			}
			return func() tea.Msg {
				if e := c.Command(context.Background(), sessionID, "queue-clear", ""); e != nil {
					return eventsMsg{err: e, epoch: epoch}
				}
				return eventsMsg{events: []session.Event{{Type: "command", Text: "Cleared queued messages"}}, epoch: epoch}
			}
		}
		if arg == "" {
			m.recordError(fmt.Errorf("usage: /%s <message>", method))
			return nil
		}
		if !m.active {
			m.recordError(fmt.Errorf("/%s requires an active turn", method))
			return nil
		}
		pm, ok := client.(PromptModeClient)
		if !ok {
			m.recordError(fmt.Errorf("/%s requires a connected backend", method))
			return nil
		}
		return func() tea.Msg {
			if e := pm.PromptWithMode(context.Background(), sessionID, arg, method); e != nil {
				return eventsMsg{err: e, epoch: epoch}
			}
			return nil
		}
	case "theme":
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		return m.themeCommand(arg, epoch)
	case "compact", "mcp", "skills":
		if sc, ok := client.(SlashControls); ok {
			arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
			return func() tea.Msg {
				text, e := sc.Slash(context.Background(), sessionID, method, arg)
				if e != nil {
					return eventsMsg{err: e, epoch: epoch}
				}
				return eventsMsg{events: []session.Event{{Type: "command", Text: text}}, epoch: epoch}
			}
		}
		return func() tea.Msg {
			return eventsMsg{err: fmt.Errorf("/%s requires a connected backend", method)}
		}
	case "disconnect":
		m.exitMessage = fmt.Sprintf("Detached from session %s (daemon keeps running). Reattach with: rla --resume %s", m.sessionID, m.sessionID)
		m.appendSystemBlock(blockSystem, "disconnect-notice", "Detached from daemon (session keeps running).", "")
		if cc, ok := client.(ConnectionControls); ok {
			// Invalidate any backend connection command that is still dialing. If it
			// completes after disconnect, connectionMsg will close that client
			// instead of installing it into a TUI that is quitting.
			m.mu.Lock()
			m.connectSeq++
			m.mu.Unlock()
			return func() tea.Msg {
				if e := cc.Disconnect(context.Background()); e != nil {
					return eventsMsg{err: e}
				}
				return tea.Quit()
			}
		}
		return func() tea.Msg { return tea.Quit() }
	case "connect":
		arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
		// Keep the old direct form working while /connect itself becomes the
		// provider/model BYOK form.
		if isWebSocketURL(arg) {
			return m.startBackendConnectArgs(arg)
		}
		return m.openProviderDialog(arg)
	case "backend", "connect-backend":
		return m.backendConnectCommand(p, parts)
	}
	c, ok := client.(Controls)
	if !ok {
		switch method {
		case "new", "jumpto", "tree", "resume", "fork", "model", "reasoning":
			m.recordError(fmt.Errorf("/%s requires a connected backend", method))
		default:
			m.recordError(unknownSlashError(method))
		}
		return nil
	}
	parts = strings.Fields(p)
	if len(parts) == 0 {
		return nil
	}
	method = strings.TrimPrefix(parts[0], "/")
	arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
	switch method {
	case "new", "jumpto", "tree", "resume", "fork", "model", "reasoning":
	default:
		m.recordError(unknownSlashError(method))
		return nil
	}
	if method == "tree" {
		m.settingsParent = false
		m.jumptoDialog.ecosystem = ""
		m.jumptoDialog.tree = true
		m.jumptoDialog.settings = false
		m.jumptoDialog.theme = false
		m.jumptoDialog.open = true
		m.jumptoDialog.query.SetValue("")
		_ = m.jumptoDialog.query.Focus()
		return m.loadTreePage(0)
	}
	if method == "new" || method == "resume" || method == "fork" {
		if sc, ok := client.(SessionControls); ok {
			var sourceTitle, forkedFromID string
			if method == "fork" && sessionID != "" {
				forkedFromID = sessionID
				m.mu.Lock()
				sourceTitle = m.sessionFullTitle
				if sourceTitle == "" {
					sourceTitle = m.sessionTitle
				}
				m.mu.Unlock()
			}
			prevMode := m.permissionMode
			return func() tea.Msg {
				s, e := sc.Session(context.Background(), sessionID, method, arg)
				if e == nil && method == "new" && prevMode == "ask" && normalizePermissionMode(s.PermissionMode) != "ask" {
					if c, ok := client.(Controls); ok {
						if err := c.Command(context.Background(), s.ID, "permission", "ask"); err == nil {
							s.PermissionMode = "ask"
						}
					}
				}
				return sessionMsg{
					snapshot:        s,
					err:             e,
					epoch:           epoch,
					forkedFromID:    forkedFromID,
					forkedFromTitle: sourceTitle,
				}
			}
		}
	}
	if method == "jumpto" {
		if n, e := strconv.Atoi(strings.TrimSpace(arg)); e == nil {
			m.mu.Lock()
			m.viewOffset = n
			if m.viewOffset < 0 {
				m.viewOffset = 0
			}
			if rows := len(m.transcriptWithPermission()); m.viewOffset > rows {
				m.viewOffset = rows
			}
			m.mu.Unlock()
			return nil
		}
	}
	return func() tea.Msg {
		return eventsMsg{err: c.Command(context.Background(), sessionID, method, arg), epoch: epoch}
	}
}
func (m *Model) current() (Client, string, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.client, m.sessionID, m.epoch
}

// jumpToMessageSeq scrolls the viewport so the message with the given
// sequence is at the top. It reuses the paged-history window when the message
// is already loaded and otherwise fetches the page containing it from the
// backend, mirroring the numeric `/jumpto N` path.
func (m *Model) jumpToMessageSeq(seq uint64) tea.Cmd {
	if seq == 0 {
		return nil
	}
	m.mu.Lock()
	if m.past != nil && seq >= m.pastOldest && seq <= m.pastNewest {
		m.viewOffset = m.past.searchRow(seq, "", m.contentWidth())
		m.scrolled = true
		m.mu.Unlock()
		return nil
	}
	if m.past == nil {
		if m.jumpToMessageRow(seq) {
			m.mu.Unlock()
			return nil
		}
	}
	m.mu.Unlock()
	if cmd := m.loadHistoryMessage(seq); cmd != nil {
		return cmd
	}
	m.recordError(fmt.Errorf("cannot jump to message #%d on this backend", seq))
	return nil
}

func (m *Model) loadHistoryMessage(seq uint64) tea.Cmd {
	client, ok := m.client.(HistoryBeforeControls)
	if !ok || seq == 0 {
		return nil
	}
	id, epoch := m.sessionID, m.epoch
	m.pastSeq++
	m.pastLoading = true
	m.pastError = ""
	pastSeq := m.pastSeq
	return func() tea.Msg {
		entries, err := client.HistoryBefore(context.Background(), id, seq+1, 200)
		return historyPageMsg{entries: entries, epoch: epoch, seq: pastSeq, anchor: seq, err: err}
	}
}

func (m *Model) applyJumptoMessage(item jumptoMessage) tea.Cmd {
	m.jumptoDialog.close()
	m.browsing = false
	m.searchNotice = ""
	if m.pastLoading {
		m.pastSeq++
		m.pastLoading = false
	}
	return m.jumpToMessageSeq(item.seq)
}

// jumpToMessageRow scrolls the live transcript so the transcript row of the
// message with the given sequence sits at the top of the viewport.
func (m *Model) jumpToMessageRow(seq uint64) bool {
	_ = m.transcriptRows(m.contentWidth())
	for row, messageSeq := range m.messageRowOffsets {
		if messageSeq == seq {
			m.viewOffset = row
			m.scrolled = true
			return true
		}
	}
	return false
}
func (m *Model) scroll(delta int) tea.Cmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := m.transcriptWithPermission()
	page := m.lastPageHeight
	if page <= 0 {
		page = m.height - len(composerLines(m.input, m.width)) - 1
		topPadding, gapPadding, bottomPadding := composerPadding(m.height, false)
		page -= topPadding + gapPadding + bottomPadding
		if m.active && m.height >= 6 {
			page--
		}
		if page < 1 {
			page = 1
		}
	}
	if delta < 0 && m.scrolled && m.viewOffset == 0 && !m.pastLoading && !m.pastExhausted {
		before := m.oldestVisibleEvent()
		if before > 1 {
			return m.loadHistoryBefore(before, -1)
		}
	}
	if delta > 0 && m.past != nil && m.scrolled && m.viewOffset >= maxInt(0, len(rows)-page) && !m.pastLoading {
		if m.pastConnectLive {
			m.resetPast()
			m.scrolled = false
			m.hasUnreadOutput = false
			return nil
		}
		return m.loadHistoryBefore(m.pastNewest, 1)
	}
	if delta < 0 && !m.scrolled {
		m.viewOffset = len(rows) - page
		if m.viewOffset < 0 {
			m.viewOffset = 0
		}
	}
	if delta < 0 {
		m.scrolled = true
	}
	m.viewOffset += delta
	if m.viewOffset < 0 {
		m.viewOffset = 0
	}
	max := len(rows) - page
	if max < 0 {
		max = 0
	}
	if m.viewOffset > max {
		m.viewOffset = max
	}
	if delta > 0 && m.viewOffset >= max {
		if m.past == nil {
			m.scrolled = false
			m.hasUnreadOutput = false
		}
	}
	return nil
}

func (m *Model) contentWidth() int {
	width := m.width
	if width < 16 {
		width = 16
	}
	return width
}

func (m *Model) transcriptWithPermission() []string {
	var rows []string
	m.displayToolRows = make(map[int]toolDisplayRow)
	appendSource := func(source *Model, past bool) {
		part := source.transcriptRows(m.contentWidth())
		if len(rows) > 0 && len(part) > 0 {
			rows = append(rows, "")
		}
		offset := len(rows)
		for row, key := range source.toolRowOffsets {
			m.displayToolRows[offset+row] = toolDisplayRow{key: key, past: past}
		}
		rows = append(rows, part...)
	}
	if m.past != nil {
		appendSource(m.past, true)
	}
	if m.past == nil || m.pastConnectLive {
		appendSource(m, false)
	}
	if len(rows) == 0 && m.pending == "" && m.past == nil && !m.pastLoading {
		width := maxInt(16, m.contentWidth())
		var hints []string
		if strings.TrimSpace(m.model) == "" {
			hints = append(hints, "No model configured · run /connect to add a provider (or codex login for codex/default)")
		} else if strings.HasPrefix(m.model, "codex/") {
			hints = append(hints, fmt.Sprintf("Model: %s · uses your local Codex CLI login quota", m.model))
		} else {
			hints = append(hints, fmt.Sprintf("Model: %s", m.model))
		}
		if normalizePermissionMode(m.permissionMode) == "ask" {
			hints = append(hints, "Permission: ASK · tool calls pause for approval (/permission or /settings)")
		} else {
			hints = append(hints, "Permission: YOLO · tool calls auto-approve without asking (/permission or /settings)")
		}
		hints = append(hints, "Next: type a prompt, /help for commands, or /connect to add a provider")
		for _, h := range hints {
			for _, part := range wrapCodeLine(h, width) {
				rows = append(rows, mutedStyle.Render(part))
			}
		}
	}
	if m.pending == "" {
		return rows
	}
	width := maxInt(10, m.width)
	description := "Permission required  " + strings.ReplaceAll(sanitize(m.pendingName), "\t", "    ")
	for _, line := range strings.Split(description, "\n") {
		for _, part := range wrapCodeLine(line, width) {
			rows = append(rows, permissionStyle.Render(part))
		}
	}
	for _, part := range wrapCodeLine("ctrl+y approve · ctrl+n deny", width) {
		rows = append(rows, permissionStyle.Render(part))
	}
	return rows
}

func (m *Model) View() tea.View {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.width < 10 {
		m.width = 10
	}
	if m.height < 3 {
		m.height = 3
	}
	if m.longEditor != nil {
		return m.longEditor.view(m.width)
	}
	if m.systemContextEditor != nil {
		return m.systemContextEditor.view(m.width)
	}
	allInputLines := composerAllLines(m.input, m.width)
	maxInput := m.height - 6
	topPadding, gapPadding, bottomPadding := composerPadding(m.height, false)
	maxInput -= topPadding + gapPadding + bottomPadding
	if maxInput < 1 {
		maxInput = 1
	}
	maxInput = min(maxInput, maxComposerLines)
	_, cursorRow := composerCursor(string([]rune(m.input)[:m.cursorPos()]), m.width)
	inputStart := maxInt(0, cursorRow-maxInput+1)
	if inputStart > len(allInputLines)-maxInput {
		inputStart = maxInt(0, len(allInputLines)-maxInput)
	}
	inputEnd := min(len(allInputLines), inputStart+maxInput)
	inputLines := append([]string(nil), allInputLines[inputStart:inputEnd]...)
	if m.browsing && len(inputLines) > 0 {
		inputLines[0] = "  [i] " + inputLines[0][6:]
	}
	contextStatus := formatContext(m.metrics)
	if m.compactCount > 0 {
		contextStatus += fmt.Sprintf(" (compact %dx)", m.compactCount)
	}
	// The cache hit rate is a session-level number: it accumulates over
	// every LLM call in the session, not just the current turn.
	if rate := formatCacheRate(m.metrics); rate != "" {
		contextStatus += " · " + rate
	}
	if m.metrics.reasoningKnown && m.metrics.reasoning > 0 {
		contextStatus += " · Reason " + formatCount(m.metrics.reasoning)
	}
	status := contextStatus
	if m.permissionMode == "ask" {
		status = "ASK · " + contextStatus
	} else {
		status = "YOLO · " + contextStatus
	}
	if m.pastLoading {
		status = "loading history… · " + status
	} else if m.pastError != "" {
		status = m.pastError
	}
	if m.browsing {
		status = "NORMAL (i/Ctrl+B · j/k · /) · " + status
	} else if m.model != "" {
		model := strings.Join(strings.Fields(sanitize(m.model)), " ")
		if reasoning := strings.Join(strings.Fields(sanitize(m.reasoning)), " "); reasoning != "" {
			model += " " + reasoning
		}
		status = model + " · " + status
	}
	if m.searchNotice != "" && m.browsing {
		status = m.searchNotice + " · n/N next/previous"
	}
	if m.searchEditing {
		status = "/" + m.searchInput
	}
	if m.interrupting {
		status = "Interrupting…"
	}
	if m.scrolled && (m.hasUnreadOutput || m.active) {
		status = "↓ new output (G to bottom) · " + status
	}
	if m.disconnected {
		status = "DISCONNECTED (reconnecting…) · " + status
	}
	statusLines := statusBarLines(status, sessionLabel(m.sessionTitle, m.sessionCWD), m.width)
	footer := make([]string, 0, len(inputLines)+2+len(statusLines)+len(m.queuedMessages))
	activityRows := 0
	if len(m.queuedMessages) > 0 && m.height >= 6 {
		qLines := m.queuedLines(m.width)
		footer = append(footer, qLines...)
		activityRows += len(qLines)
	}
	if len(m.images) > 0 && m.height >= 6 {
		for i := uint64(1); i <= m.imageCounter; i++ {
			marker := fmt.Sprintf("[Image #%d]", i)
			if img, ok := m.images[marker]; ok && strings.Contains(m.input, marker) {
				name := img.Name
				if name == "" {
					name = "image"
				}
				info := fmt.Sprintf("  %s %s (%s)", marker, name, formatByteSize(len(img.Data)))
				footer = append(footer, mutedStyle.Render(clipText(info, m.width)))
				activityRows++
			}
		}
	}
	if m.active && m.height >= 6 {
		spinner := turbineFrames[m.animationFrame]
		if !m.activeStartedAt.IsZero() {
			if sec := int(time.Since(m.activeStartedAt).Seconds()); sec >= 1 {
				spinner += fmt.Sprintf(" %ds", sec)
			}
		}
		footer = append(footer, mutedStyle.Render(clipText(spinner, m.width)))
		activityRows++
	}
	if m.height >= 6 && m.hasRunningBackground() {
		bgLines := m.backgroundLines(m.width, time.Now())
		footer = append(footer, bgLines...)
		activityRows += len(bgLines)
	}
	if topPadding > 0 {
		rule := mutedStyle.Render(strings.Repeat("─", maxInt(0, m.width)))
		for i := 0; i < topPadding; i++ {
			footer = append(footer, rule)
		}
	}
	for _, line := range inputLines {
		footer = append(footer, line+strings.Repeat(" ", maxInt(0, m.width-runewidth.StringWidth(line))))
	}
	if bottomPadding > 0 {
		rule := mutedStyle.Render(strings.Repeat("─", maxInt(0, m.width)))
		for i := 0; i < bottomPadding; i++ {
			footer = append(footer, rule)
		}
	}
	footer = append(footer, statusLines...)
	if m.providerDialog.open || (m.resumeDialog.open || m.jumptoDialog.open || m.modelDialog.open || m.reasoningDialog.open || m.permissionDialog.open || m.psDialog.open || m.connectDialog.open) && m.height < 16 {
		footer = nil
	}

	lines := make([]string, 0, m.height)
	transcript := m.transcriptWithPermission()
	palette := m.paletteLines()
	resumeHeight := m.height - len(footer)
	// The selector reserves two rows for its border; pass its actual available
	// height so its list fits without clipping the bottom edge.
	resumeHeight += 8
	popup := m.ecoForm.lines(m.width)
	if len(popup) == 0 {
		popup = m.resumeDialog.lines(m.width, resumeHeight)
	}
	if len(popup) == 0 {
		popup = m.jumptoDialog.lines(m.width, resumeHeight)
	}
	if len(popup) == 0 {
		popup = m.providerDialog.lines(m.width, m.height)
	}
	if len(popup) == 0 {
		popup = m.permissionDialog.lines(m.width)
	}
	if len(popup) == 0 {
		popup = m.psDialog.lines(m.width, m.height)
	}
	if len(popup) == 0 {
		popup = m.reasoningDialog.lines(m.width)
	}
	if len(popup) == 0 {
		popup = m.modelDialog.lines(m.width)
	}
	if len(popup) == 0 {
		popup = m.connectDialog.lines(m.width)
	}
	if len(popup) > 0 {
		palette = nil
	}
	var btw []string
	if len(popup) == 0 && len(palette) == 0 {
		btw = m.btwLines(m.width)
	}
	for i, line := range palette {
		palette[i] = clipText(sanitize(line), m.width)
	}
	bodyTarget := m.height - len(footer)
	if bodyTarget < 1 {
		bodyTarget = 1
	}
	m.lastPageHeight = bodyTarget
	overlay := palette
	overlayStart := 0
	if len(popup) > 0 {
		overlay = popup
	} else if len(btw) > 0 {
		overlay = btw
	}
	overlayCapacity := bodyTarget
	if len(overlay) > overlayCapacity {
		if overlayCapacity < 1 {
			overlay = nil
		} else {
			start := 0
			if m.providerDialog.open && m.providerDialog.focus > 0 {
				focusRow := len(overlay) - 6 + m.providerDialog.focus - 1
				start = focusRow - overlayCapacity/2
			}
			if m.connectDialog.open {
				start = 1 + m.connectDialog.focus - overlayCapacity/2
			}
			if m.modelDialog.open && !m.modelDialog.loading && m.modelDialog.err == "" {
				first := m.modelDialog.selected - 7
				if first < 0 {
					first = 0
				}
				if n := len(m.modelDialog.displayOptions()); n > 8 && first+8 > n {
					first = n - 8
				}
				start = 2 + m.modelDialog.selected - first - overlayCapacity/2
			}
			if m.reasoningDialog.open && !m.reasoningDialog.loading && m.reasoningDialog.err == "" {
				start = 1 + m.reasoningDialog.selected - overlayCapacity/2
			}
			if start < 0 {
				start = 0
			}
			if start+overlayCapacity > len(overlay) {
				start = len(overlay) - overlayCapacity
			}
			overlayStart = start
			overlay = overlay[start : start+overlayCapacity]
		}
	}
	transcriptTarget := bodyTarget - len(overlay)
	if transcriptTarget < 0 {
		transcriptTarget = 0
	}
	start := m.viewOffset
	if !m.scrolled {
		start = len(transcript) - transcriptTarget
	}
	if start < 0 {
		start = 0
	}
	if start > len(transcript) {
		start = len(transcript)
	}
	end := start + transcriptTarget
	if end > len(transcript) {
		end = len(transcript)
		start = end - transcriptTarget
		if start < 0 {
			start = 0
		}
	}
	lines = append(lines, transcript[start:end]...)
	m.toolClickRows = make(map[int]string)
	m.toolClickPast = make(map[int]bool)
	for row, ref := range m.displayToolRows {
		if row >= start && row < end {
			y := row - start
			m.toolClickRows[y] = ref.key
			m.toolClickPast[y] = ref.past
		}
	}
	m.resumeDialog.visible = 0
	m.reasoningDialog.visible = 0
	m.permissionDialog.visible = 0
	if d := &m.permissionDialog; d.open && !d.loading && len(d.options) > 0 {
		first := maxInt(1, overlayStart)
		last := min(overlayStart+len(overlay), len(d.options)+1)
		if first < last {
			d.row = len(lines) + first - overlayStart
			d.first = first - 1
			d.visible = last - first
		}
	}
	if d := &m.reasoningDialog; d.open && !d.loading && len(d.options) > 0 {
		first := maxInt(1, overlayStart)
		last := overlayStart + len(overlay)
		if last > len(d.options)+1 {
			last = len(d.options) + 1
		}
		if first < last {
			d.row = len(lines) + first - overlayStart
			d.first = first - 1
			d.visible = last - first
		}
	}
	if m.resumeDialog.open && len(overlay) >= 5 && !m.resumeDialog.loading && m.resumeDialog.err == "" && len(m.resumeDialog.matches()) > 0 {
		m.resumeDialog.row = len(lines) + 2
		m.resumeDialog.first = m.resumeDialog.firstVisible(resumeHeight)
		m.resumeDialog.visible = len(overlay) - 4
	}
	m.jumptoDialog.visible = 0
	if m.jumptoDialog.open && len(overlay) >= 5 && !m.jumptoDialog.loading && m.jumptoDialog.err == "" && len(m.jumptoDialog.matches()) > 0 {
		m.jumptoDialog.row = len(lines) + 2
		m.jumptoDialog.first = m.jumptoDialog.firstVisible(resumeHeight)
		m.jumptoDialog.visible = len(overlay) - 4
	}
	for i, line := range overlay {
		if len(popup) > 0 || len(btw) > 0 {
			lines = append(lines, ansi.Truncate(line, m.width, ""))
		} else {
			lines = append(lines, stylePaletteLine(line, i, len(overlay)))
		}
	}
	for len(lines) < bodyTarget {
		lines = append(lines, "")
	}
	lines = append(lines, footer...)
	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = true
	view.MouseMode = tea.MouseModeCellMotion
	// Keep the terminal cursor in the multiline composer. Modal text inputs own
	// their cursor while open; the main prompt cursor is placed relative to the
	// stable footer after the viewport and status rows.
	if len(popup) == 0 && !m.palette.open && !m.browsing {
		before := string([]rune(m.input)[:m.cursorPos()])
		x, row := composerCursor(before, m.width)
		row -= inputStart
		if row < 0 {
			row = 0
		}
		y := bodyTarget + row
		y += topPadding + activityRows
		if x < 0 {
			x = 0
		}
		if x >= m.width {
			x = m.width - 1
		}
		if y < 0 {
			y = 0
		}
		if y >= m.height {
			y = m.height - 1
		}
		view.Cursor = tea.NewCursor(x, y)
	}
	if m.searchEditing && !m.interrupting && len(popup) == 0 {
		x := min(m.width-1, runewidth.StringWidth("/"+m.searchInput))
		view.Cursor = tea.NewCursor(maxInt(0, x), m.height-1)
	}
	view.WindowTitle = "rla"
	return view
}
func formatTPS(v float64) string {
	if v <= 0 {
		return "TPS —"
	}
	return fmt.Sprintf("TPS %.1f", v)
}
func formatContext(v usage) string {
	max := "—"
	if v.maxKnown && v.max > 0 {
		max = formatCount(v.max)
	}
	used := "—"
	if v.usedKnown {
		used = formatCount(v.used)
	}
	return "ctx " + used + "/" + max
}

func (m *Model) applySnapshotContext(snapshot session.Snapshot) {
	if !snapshot.ContextUsageKnown {
		return
	}
	m.metrics.seen = false
	m.metrics.used, m.metrics.usedKnown = 0, false
	m.metrics.input, m.metrics.inputTotal, m.metrics.cacheRead, m.metrics.cacheWrite = 0, 0, 0, 0
	m.metrics.output, m.metrics.reasoning, m.metrics.total = 0, 0, 0
	m.metrics.inputKnown, m.metrics.cacheKnown, m.metrics.outputKnown, m.metrics.reasoningKnown, m.metrics.totalKnown = false, false, false, false, false
	if len(snapshot.ContextUsage) > 0 {
		m.metrics = mergeUsage(m.metrics, snapshot.ContextUsage, m.contextMax)
	}
}
func formatCount(v int64) string {
	if v >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(v)/1000000)
	}
	if v >= 1000 {
		return fmt.Sprintf("%.1fk", float64(v)/1000)
	}
	return strconv.FormatInt(v, 10)
}
func formatTTFT(v int64) string {
	if v <= 0 {
		return "TTFT —"
	}
	return fmt.Sprintf("TTFT %dms", v)
}
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func wrap(s string, width int) []string {
	if width < 10 {
		width = 10
	}
	out := []string{}
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			// A word that cannot fit on any line (a long URL or an
			// unspaceable CJK run) must be split; otherwise clipText
			// downstream would silently truncate it.
			if runewidth.StringWidth(word) > width {
				if line != "" {
					out = append(out, line)
					line = ""
				}
				parts := wrapCodeLine(word, width)
				out = append(out, parts[:len(parts)-1]...)
				line = parts[len(parts)-1]
				continue
			}
			if line != "" && runewidth.StringWidth(line)+1+runewidth.StringWidth(word) > width {
				out = append(out, line)
				line = word
			} else if line == "" {
				line = word
			} else {
				line += " " + word
			}
		}
		if line != "" {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}
func decodeUsage(raw []byte, max int64) usage {
	var x struct {
		TPS            float64 `json:"tps"`
		TTFT           int64   `json:"ttft_ms"`
		Used           int64   `json:"context_used"`
		Max            int64   `json:"context_max"`
		Input          int64   `json:"input"`
		InputTotal     int64   `json:"input_total"`
		CacheRead      int64   `json:"cache_read"`
		CacheWrite     int64   `json:"cache_write"`
		Output         int64   `json:"output"`
		Reasoning      int64   `json:"reasoning"`
		Total          int64   `json:"total"`
		InputKnown     bool    `json:"input_known"`
		CacheKnown     bool    `json:"cache_known"`
		OutputKnown    bool    `json:"output_known"`
		ReasoningKnown bool    `json:"reasoning_known"`
		TotalKnown     bool    `json:"total_known"`
	}
	_ = json.Unmarshal(raw, &x)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	maxKnown := x.Max > 0
	if rawMax, ok := fields["context_max"]; ok && string(rawMax) != "null" {
		maxKnown = maxKnown || x.Max == 0
	}
	usedKnown := x.Used > 0
	if rawUsed, ok := fields["context_used"]; ok && string(rawUsed) != "null" {
		usedKnown = usedKnown || x.Used == 0
	}
	xmax := x.Max
	if max > 0 {
		// The model catalog/context option is authoritative when present. This
		// keeps a partial usage event from replacing a known capacity with a
		// provider-specific value.
		xmax = max
		maxKnown = true
	} else if xmax <= 0 {
		maxKnown = maxKnown || max > 0
	}
	return usage{
		seen:           len(fields) > 0,
		tps:            x.TPS,
		ttft:           x.TTFT,
		used:           x.Used,
		max:            xmax,
		usedKnown:      usedKnown,
		maxKnown:       maxKnown,
		input:          x.Input,
		inputTotal:     x.InputTotal,
		cacheRead:      x.CacheRead,
		cacheWrite:     x.CacheWrite,
		output:         x.Output,
		reasoning:      x.Reasoning,
		total:          x.Total,
		inputKnown:     x.InputKnown,
		cacheKnown:     x.CacheKnown,
		outputKnown:    x.OutputKnown,
		reasoningKnown: x.ReasoningKnown,
		totalKnown:     x.TotalKnown,
	}
}

func mergeUsage(previous usage, raw []byte, fallbackMax int64) usage {
	next := decodeUsage(raw, fallbackMax)
	if !previous.seen {
		return next
	}
	if !next.seen {
		return previous
	}
	if next.tps == 0 && previous.tps != 0 {
		next.tps = previous.tps
	}
	if next.ttft == 0 && previous.ttft != 0 {
		next.ttft = previous.ttft
	}
	if !next.usedKnown && previous.usedKnown {
		next.used, next.usedKnown = previous.used, true
	}
	if !next.maxKnown && previous.maxKnown {
		next.max, next.maxKnown = previous.max, true
	}
	// Accumulate counters across every LLM call in the scope; propagate
	// unknown strictly so an aggregate never claims full knowledge if any step
	// lacked a field.
	next.inputKnown = previous.inputKnown && next.inputKnown
	next.cacheKnown = previous.cacheKnown && next.cacheKnown
	next.outputKnown = previous.outputKnown && next.outputKnown
	next.reasoningKnown = previous.reasoningKnown && next.reasoningKnown
	next.totalKnown = previous.totalKnown && next.totalKnown
	next.input += previous.input
	next.inputTotal += previous.inputTotal
	next.cacheRead += previous.cacheRead
	next.cacheWrite += previous.cacheWrite
	next.output += previous.output
	next.reasoning += previous.reasoning
	next.total += previous.total
	return next
}

// formatCacheRate renders the cache hit rate (cache-read tokens over all
// prompt tokens) or "" when the provider did not report cache usage.
func formatCacheRate(v usage) string {
	if !v.cacheKnown {
		return ""
	}
	total := v.input + v.cacheRead + v.cacheWrite
	if total <= 0 {
		return ""
	}
	return fmt.Sprintf("Cache %.0f%%", float64(v.cacheRead)*100/float64(total))
}

type btwState struct {
	open     bool
	active   bool
	expanded bool
	frame    int
	question string
	answer   string
	err      string
	forkedID string
	seq      uint64
	cancel   context.CancelFunc
}

type btwMsg struct {
	seq      uint64
	forkedID string
	events   []session.Event
	ch       <-chan session.Event
	err      error
}

func cleanupBTWSession(client Client, forkedID string) {
	if client == nil || forkedID == "" {
		return
	}
	sc, ok := client.(SessionControls)
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = sc.Session(ctx, forkedID, "delete", "")
	}()
}

func (m *Model) startBTW(question string) tea.Cmd {
	client, sessionID, _ := m.current()
	sc, ok := client.(SessionControls)
	if !ok || client == nil {
		m.recordError(fmt.Errorf("/btw requires a connected backend"))
		return nil
	}
	if m.btw.cancel != nil {
		m.btw.cancel()
	}
	if m.btw.forkedID != "" {
		cleanupBTWSession(client, m.btw.forkedID)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.btw = btwState{
		open:     true,
		active:   true,
		question: question,
		seq:      m.btw.seq + 1,
		cancel:   cancel,
	}
	seq := m.btw.seq
	var timer tea.Cmd
	if !m.toolTimer {
		m.toolTimer = true
		m.timerSecond = time.Now().Unix()
		timer = toolTimerCmd(m.epoch, true)
	}
	forkCmd := func() tea.Msg {
		forked, err := sc.Session(ctx, sessionID, "fork", "")
		if err != nil {
			cancel()
			return btwMsg{seq: seq, err: err}
		}
		ch, err := client.Subscribe(ctx, forked.ID, forked.Seq)
		if err != nil {
			cancel()
			cleanupBTWSession(client, forked.ID)
			return btwMsg{seq: seq, err: err}
		}
		if err := client.Prompt(ctx, forked.ID, question); err != nil {
			cancel()
			cleanupBTWSession(client, forked.ID)
			return btwMsg{seq: seq, err: err}
		}
		msg := listenBTWCmd(seq, ch)()
		if bm, ok := msg.(btwMsg); ok {
			bm.forkedID = forked.ID
			return bm
		}
		return msg
	}
	if timer != nil {
		return tea.Batch(timer, forkCmd)
	}
	return forkCmd
}

func listenBTWCmd(seq uint64, ch <-chan session.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return btwMsg{seq: seq}
		}
		events := []session.Event{ev}
		for len(events) < 64 {
			select {
			case next, ok := <-ch:
				if !ok {
					return btwMsg{seq: seq, events: events}
				}
				events = append(events, next)
			default:
				return btwMsg{seq: seq, events: events, ch: ch}
			}
		}
		return btwMsg{seq: seq, events: events, ch: ch}
	}
}

const btwCollapsedLines = 6

func (m *Model) btwLines(width int) []string {
	if !m.btw.open || width < 16 {
		return nil
	}
	inner := maxInt(10, width-4)
	var body []string
	body = append(body, brandStyle.Render("btw: "+clipText(sanitize(m.btw.question), maxInt(4, inner-5))))
	collapsible := false
	switch {
	case m.btw.err != "":
		body = append(body, errorStyle.Render("error: "+sanitize(m.btw.err)))
	case m.btw.answer == "" && m.btw.active:
		body = append(body, accentStyle.Render(turbineFrames[m.btw.frame%len(turbineFrames)])+" "+mutedStyle.Render("thinking…"))
	default:
		var wrapped []string
		for _, line := range strings.Split(sanitize(m.btw.answer), "\n") {
			for _, w := range wrap(line, inner) {
				wrapped = append(wrapped, w)
			}
		}
		if len(wrapped) > btwCollapsedLines {
			collapsible = true
			if !m.btw.expanded {
				hidden := len(wrapped) - btwCollapsedLines
				body = append(body, wrapped[:btwCollapsedLines]...)
				body = append(body, mutedStyle.Render(fmt.Sprintf("… (%d more lines · ctrl+o expand)", hidden)))
			} else {
				body = append(body, wrapped...)
			}
		} else {
			body = append(body, wrapped...)
		}
	}
	hint := "esc dismiss"
	if collapsible {
		if m.btw.expanded {
			hint = "ctrl+o collapse · " + hint
		} else {
			hint = "ctrl+o expand · " + hint
		}
	}
	body = append(body, mutedStyle.Render(hint))
	out := make([]string, 0, len(body)+2)
	out = append(out, mutedStyle.Render("┌"+strings.Repeat("─", maxInt(0, width-2))+"┐"))
	for _, line := range body {
		trimmed := ansi.Truncate(line, inner, "")
		pad := maxInt(0, inner-ansi.StringWidth(trimmed))
		out = append(out, mutedStyle.Render("│ ")+trimmed+strings.Repeat(" ", pad)+mutedStyle.Render(" │"))
	}
	out = append(out, mutedStyle.Render("└"+strings.Repeat("─", maxInt(0, width-2))+"┘"))
	return out
}

func (m *Model) queuedLines(width int) []string {
	if len(m.queuedMessages) == 0 || width < 12 {
		return nil
	}
	out := make([]string, 0, min(len(m.queuedMessages), 3)+1)
	out = append(out, mutedStyle.Render(clipText(fmt.Sprintf("Queued (%d): (/queue clear to cancel)", len(m.queuedMessages)), width)))
	limit := min(len(m.queuedMessages), 3)
	for i := 0; i < limit; i++ {
		item := fmt.Sprintf("  %d. %s", i+1, strings.Join(strings.Fields(sanitize(m.queuedMessages[i])), " "))
		out = append(out, mutedStyle.Render(clipText(item, width)))
	}
	if len(m.queuedMessages) > limit {
		out = append(out, mutedStyle.Render(clipText(fmt.Sprintf("  +%d more", len(m.queuedMessages)-limit), width)))
	}
	return out
}

func humanError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	const prefix = "json-rpc error "
	if idx := strings.Index(msg, prefix); idx >= 0 {
		rest := msg[idx+len(prefix):]
		if colon := strings.Index(rest, ": "); colon >= 0 {
			return msg[:idx] + rest[colon+2:]
		}
	}
	return msg
}

func (m *Model) ExitMessage() string {
	return m.exitMessage
}

func formatByteSize(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatConnectionError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	if msg == "EOF" || strings.Contains(lower, "eof") || strings.Contains(lower, "closed network connection") || strings.Contains(lower, "connection reset") {
		return fmt.Errorf("backend connection lost (reconnecting…)")
	}
	return err
}

func unknownSlashError(method string) error {
	candidates := make([]string, 0, len(paletteItems)+2)
	for _, item := range paletteItems {
		candidates = append(candidates, item.name)
	}
	candidates = append(candidates, "backend", "connect-backend")
	best := ""
	bestDist := 3
	lower := strings.ToLower(method)
	for _, c := range candidates {
		if strings.HasPrefix(c, lower) && len(lower) >= 2 {
			best = c
			break
		}
		if d := levenshtein(lower, c); d < bestDist {
			bestDist = d
			best = c
		}
	}
	if best != "" {
		return fmt.Errorf("unknown command /%s — did you mean /%s? (try /help)", method, best)
	}
	return fmt.Errorf("unknown command /%s (try /help)", method)
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}
