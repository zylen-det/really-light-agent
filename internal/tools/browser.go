package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/chromedp/chromedp/remote"
)

const (
	maxSnapshotBytes     = 32 * 1024
	browserActionTimeout = 30 * time.Second
	browserLookupTimeout = 5 * time.Second
	browserViewportW     = 1280
	browserViewportH     = 800
)

var refPattern = regexp.MustCompile(`^e[0-9]+$`)

type browserResult struct {
	text      string
	image     []byte
	mediaType string
}

type dialogPlan struct {
	accept     bool
	promptText string
}

type browserState struct {
	mu      sync.Mutex
	baseCtx context.Context
	ctx     context.Context
	cancel  context.CancelFunc
	tabCanc context.CancelFunc
	owned   bool
	attach  string
	headed  bool
	ready   bool
	hasPage bool
	dlDir   string

	lastStatus     int64
	lastStatusText string
	listeners      map[target.ID]bool
	ownedTabs      map[target.ID]bool
	tabOrder       []target.ID

	// evMu guards state updated by CDP event listeners (never acquire b.mu inside listeners).
	evMu         sync.Mutex
	inflight     map[network.RequestID]time.Time
	lastActivity time.Time
	lastDialog   string
	nextDialog   *dialogPlan
	downloads    map[string]string
	lastDownload string
}

func newBrowserState() *browserState {
	return &browserState{
		attach:    os.Getenv("RLA_BROWSER_ATTACH"),
		headed:    os.Getenv("RLA_BROWSER_HEADED") == "1",
		listeners: make(map[target.ID]bool),
		ownedTabs: make(map[target.ID]bool),
		inflight:  make(map[network.RequestID]time.Time),
		downloads: make(map[string]string),
	}
}

func (b *browserState) do(ctx context.Context, in browserInput, outputRoot string) (string, error) {
	res, err := b.doResult(ctx, in, outputRoot)
	return res.text, err
}

func (b *browserState) doResult(ctx context.Context, in browserInput, outputRoot string) (browserResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "open", "navigate":
		if strings.TrimSpace(in.URL) == "" {
			return browserResult{}, fmt.Errorf("url required")
		}
		if _, err := safeURL(in.URL); err != nil {
			return browserResult{}, err
		}
	case "snapshot", "screenshot", "click", "type", "select", "press", "scroll", "wait", "eval", "evaluate", "back", "forward", "reload", "upload":
		if !b.hasPage {
			return browserResult{}, fmt.Errorf("no browser page is open; open a URL first (pages are not retained after a backend restart)")
		}
	case "tabs", "tab":
		if !b.hasPage && !strings.EqualFold(strings.TrimSpace(in.Ref), "new") && !strings.EqualFold(strings.TrimSpace(in.Text), "new") {
			return browserResult{}, fmt.Errorf("no browser page is open; open a URL first")
		}
	case "dialog":
		// Allowed before or after opening a page so callers can pre-arm a confirm/prompt handler.
	default:
		return browserResult{}, fmt.Errorf("unknown browser action %q; use open, snapshot, click, type, select, press, scroll, wait, eval, screenshot, back, forward, reload, tabs, dialog, or upload", in.Action)
	}

	if action == "dialog" {
		return b.handleDialogAction(in.Text)
	}

	if err := b.start(ctx, outputRoot); err != nil {
		return browserResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return browserResult{}, err
	}

	callCtx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	actionCtx, actionCancel := context.WithTimeout(callCtx, browserActionTimeout)
	defer actionCancel()

	switch action {
	case "open", "navigate":
		return b.actionOpen(actionCtx, in.URL, in.Offset)
	case "snapshot":
		text, err := b.snapshotText(actionCtx, in.Offset, false)
		return browserResult{text: text}, err
	case "screenshot":
		return b.actionScreenshot(actionCtx, in.Text, outputRoot)
	case "click":
		return b.actionClick(actionCtx, in.Ref)
	case "type":
		return b.actionType(actionCtx, in.Ref, in.Text)
	case "select":
		return b.actionSelect(actionCtx, in.Ref, in.Text)
	case "press":
		return b.actionPress(actionCtx, in.Ref, in.Text)
	case "scroll":
		return b.actionScroll(actionCtx, in.Ref, in.Text)
	case "wait":
		return b.actionWait(actionCtx, in.Ref, in.Text)
	case "eval", "evaluate":
		return b.actionEval(actionCtx, in.Text)
	case "back":
		return b.actionHistory(actionCtx, -1)
	case "forward":
		return b.actionHistory(actionCtx, 1)
	case "reload":
		return b.actionReload(actionCtx)
	case "tabs", "tab":
		return b.actionTabs(actionCtx, in.Ref, in.Text, in.URL)
	case "upload":
		return b.actionUpload(actionCtx, in.Ref, in.Text)
	}
	return browserResult{}, fmt.Errorf("unknown browser action %q", in.Action)
}

func (b *browserState) handleDialogAction(spec string) (browserResult, error) {
	raw := strings.TrimSpace(spec)
	lower := strings.ToLower(raw)
	plan := &dialogPlan{accept: true}
	switch {
	case lower == "" || lower == "accept":
		plan.accept = true
	case lower == "dismiss" || lower == "cancel":
		plan.accept = false
	case strings.HasPrefix(lower, "accept:"):
		plan.accept = true
		plan.promptText = raw[len("accept:"):]
	default:
		return browserResult{}, fmt.Errorf("invalid dialog text %q; use \"accept\", \"dismiss\", or \"accept:<prompt text>\"", spec)
	}
	b.evMu.Lock()
	b.nextDialog = plan
	b.evMu.Unlock()
	if plan.accept && plan.promptText != "" {
		return browserResult{text: fmt.Sprintf("Next JS dialog will be accepted with prompt %q", plan.promptText)}, nil
	}
	if plan.accept {
		return browserResult{text: "Next JS dialog will be accepted"}, nil
	}
	return browserResult{text: "Next JS dialog will be dismissed"}, nil
}

func (b *browserState) actionOpen(ctx context.Context, rawURL string, offset int) (browserResult, error) {
	b.resetInflight()
	if b.hasPage {
		if curURL, err := chromedp.Run(ctx, chromedp.Location()); err == nil && isSameDocFragmentChange(curURL, rawURL) {
			res, err := chromedp.Call(ctx, page.Navigate, page.NavigateParams{URL: rawURL})
			if err != nil {
				return browserResult{}, err
			}
			if res.ErrorText != "" {
				return browserResult{}, fmt.Errorf("page load error %s", res.ErrorText)
			}
			b.settleAfterInteraction(ctx, curURL)
			text, err := b.snapshotText(ctx, offset, false)
			return browserResult{text: text}, err
		}
	}
	wasOpen := b.hasPage
	resp, err := chromedp.Run(ctx, chromedp.NavigateResponse(rawURL))
	if err != nil {
		// Preserve previous page on failed navigation; if Chrome committed an error
		// interstitial page, step back to the prior entry best-effort.
		if wasOpen {
			if loc, lerr := chromedp.Run(ctx, chromedp.Location()); lerr == nil && strings.HasPrefix(loc, "chrome-error://") {
				if hist, herr := chromedp.Run(ctx, chromedp.NavigationEntries()); herr == nil && hist.CurrentIndex > 0 {
					_, _ = chromedp.Call(ctx, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{
						EntryID: hist.Entries[hist.CurrentIndex-1].ID,
					})
					b.settlePage(ctx, 1000*time.Millisecond)
				}
			}
		}
		return browserResult{}, err
	}
	b.hasPage = true
	if resp != nil {
		b.lastStatus = resp.Status
		b.lastStatusText = resp.StatusText
	} else {
		b.lastStatus = 0
		b.lastStatusText = ""
	}
	b.settlePage(ctx, 1800*time.Millisecond)
	text, err := b.snapshotText(ctx, offset, true)
	return browserResult{text: text}, err
}

func isSameDocFragmentChange(curRaw, nextRaw string) bool {
	a, err1 := url.Parse(curRaw)
	b, err2 := url.Parse(nextRaw)
	if err1 != nil || err2 != nil {
		return false
	}
	aCopy, bCopy := *a, *b
	aCopy.Fragment, bCopy.Fragment = "", ""
	return aCopy.String() == bCopy.String() && a.Fragment != b.Fragment
}

func (b *browserState) actionScreenshot(ctx context.Context, mode, outputRoot string) (browserResult, error) {
	if outputRoot == "" {
		return browserResult{}, fmt.Errorf("screenshot output directory unavailable")
	}
	var png []byte
	var err error
	if strings.EqualFold(strings.TrimSpace(mode), "full") {
		captureBeyond := true
		res, callErr := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{
			Format:                page.CaptureScreenshotFormatPng,
			CaptureBeyondViewport: &captureBeyond,
		})
		if callErr != nil {
			return browserResult{}, callErr
		}
		png = res.Data
	} else {
		png, err = chromedp.Run(ctx, chromedp.CaptureScreenshot())
		if err != nil {
			return browserResult{}, err
		}
	}
	if err := os.MkdirAll(outputRoot, 0700); err != nil {
		return browserResult{}, err
	}
	f, err := os.CreateTemp(outputRoot, "screenshot-*.png")
	if err != nil {
		return browserResult{}, err
	}
	path := f.Name()
	_, err = f.Write(png)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return browserResult{}, err
	}
	return browserResult{
		text:      "Screenshot saved to " + path,
		image:     png,
		mediaType: "image/png",
	}, nil
}

type resolvedElem struct {
	OK        bool    `json:"ok"`
	Err       string  `json:"err"`
	ErrKind   string  `json:"errKind"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	Tag       string  `json:"tag"`
	InputType string  `json:"inputType"`
	Label     string  `json:"label"`
	Editable  bool    `json:"editable"`
	Focusable bool    `json:"focusable"`
	Value     string  `json:"value"`
}

func normalizeRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if len(ref) >= 3 && ref[0] == '[' && ref[len(ref)-1] == ']' {
		inner := strings.TrimSpace(ref[1 : len(ref)-1])
		if refPattern.MatchString(inner) {
			return inner
		}
	}
	return ref
}

func (b *browserState) resolveElement(ctx context.Context, rawRef string, scrollIntoView bool) (resolvedElem, error) {
	ref := normalizeRef(rawRef)
	if ref == "" {
		return resolvedElem{}, fmt.Errorf("ref required")
	}
	isRef := refPattern.MatchString(ref)
	deadline := time.Now().Add(browserLookupTimeout)
	for {
		var out resolvedElem
		expr := fmt.Sprintf(resolveElementJS, jsQuote(ref), isRef, scrollIntoView)
		err := chromedp.Do(ctx, chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
			res, e := chromedp.Run(c, chromedp.Evaluate[resolvedElem](expr, chromedp.EvalAwaitPromise))
			if e != nil {
				return e
			}
			out = res
			return nil
		}))
		if err != nil {
			return resolvedElem{}, err
		}
		if out.OK {
			return out, nil
		}
		// Instant errors: unknown ref, stale ref, invalid selector syntax, non-retryable.
		if isRef || out.ErrKind == "syntax" {
			return resolvedElem{}, errors.New(out.Err)
		}
		if time.Now().After(deadline) {
			return resolvedElem{}, fmt.Errorf("%s (timed out after %s); run snapshot to see available refs", out.Err, browserLookupTimeout)
		}
		select {
		case <-ctx.Done():
			return resolvedElem{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (b *browserState) actionClick(ctx context.Context, rawRef string) (browserResult, error) {
	el, err := b.resolveElement(ctx, rawRef, true)
	if err != nil {
		return browserResult{}, err
	}
	if el.W <= 0 || el.H <= 0 {
		return browserResult{}, fmt.Errorf("element %q (%s) is not visible (zero size)", rawRef, el.Label)
	}
	if el.Tag == "option" {
		return browserResult{}, fmt.Errorf("cannot click <option> directly; use action=\"select\" on its parent <select> ref")
	}
	prevURL, _ := chromedp.Run(ctx, chromedp.Location())
	prevTabs := b.listPageTargets(ctx)
	b.resetInflight()

	if err := b.dispatchClick(ctx, el.X, el.Y); err != nil {
		return browserResult{}, err
	}
	// Give JS handlers / navigation / new tabs / dialogs a brief settle window.
	b.settleAfterInteraction(ctx, prevURL)

	var prefix strings.Builder
	fmt.Fprintf(&prefix, "Clicked %s", describeElem(normalizeRef(rawRef), el))
	curURL, _ := chromedp.Run(ctx, chromedp.Location())
	if curURL != "" && curURL != prevURL {
		b.lastStatus = 0
		b.lastStatusText = ""
	}
	newTabs := b.listPageTargets(ctx)
	if len(newTabs) > len(prevTabs) {
		fmt.Fprintf(&prefix, " [opened new tab #%d; use action=\"tabs\" ref=\"%d\" to switch]", len(newTabs)-1, len(newTabs)-1)
	}
	snap, err := b.snapshotText(ctx, 1, false)
	if err != nil {
		return browserResult{text: prefix.String()}, nil
	}
	return browserResult{text: prefix.String() + "\n\n" + snap}, nil
}

func (b *browserState) dispatchClick(ctx context.Context, x, y float64) error {
	if _, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type: input.DispatchMouseEventTypeMouseMoved,
		X:    x,
		Y:    y,
	}); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type:       input.DispatchMouseEventTypeMousePressed,
		X:          x,
		Y:          y,
		Button:     input.MouseButtonLeft,
		Buttons:    1,
		ClickCount: 1,
	}); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type:       input.DispatchMouseEventTypeMouseReleased,
		X:          x,
		Y:          y,
		Button:     input.MouseButtonLeft,
		Buttons:    0,
		ClickCount: 1,
	}); err != nil {
		return err
	}
	return nil
}

func (b *browserState) actionType(ctx context.Context, rawRef, text string) (browserResult, error) {
	el, err := b.resolveElement(ctx, rawRef, true)
	if err != nil {
		return browserResult{}, err
	}
	if !el.Editable && !el.Focusable {
		return browserResult{}, fmt.Errorf("element %q (%s) is not focusable or editable", rawRef, el.Label)
	}
	prevURL, _ := chromedp.Run(ctx, chromedp.Location())
	b.resetInflight()

	// Special input types (date, time, month, week, color, range) do not accept
	// arbitrary InsertText reliably; set their value via the native prototype setter.
	switch el.InputType {
	case "date", "time", "datetime-local", "month", "week", "color", "range":
		expr := fmt.Sprintf(setNativeValueJS, jsQuote(normalizeRef(rawRef)), refPattern.MatchString(normalizeRef(rawRef)), jsQuote(text))
		if _, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expr)); err != nil {
			return browserResult{}, err
		}
		return browserResult{text: fmt.Sprintf("Typed into %s: value=%q", describeElem(normalizeRef(rawRef), el), text)}, nil
	}

	// Focus the target element (click if visible, else JS focus).
	if el.W > 0 && el.H > 0 {
		if err := b.dispatchClick(ctx, el.X, el.Y); err != nil {
			return browserResult{}, err
		}
	}
	focusExpr := fmt.Sprintf(focusAndSelectAllJS, jsQuote(normalizeRef(rawRef)), refPattern.MatchString(normalizeRef(rawRef)))
	_, _ = chromedp.Run(ctx, chromedp.Evaluate[bool](focusExpr))

	// Clear selected text via Backspace so frameworks (React/Vue/Svelte) receive real input events.
	if el.Value != "" {
		if err := b.dispatchNamedKey(ctx, "Backspace"); err != nil {
			return browserResult{}, err
		}
	}

	// Insert text chunks, converting \r / \n into real Enter key presses.
	submitted := false
	parts := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, part := range parts {
		subparts := strings.Split(part, "\r")
		for j, chunk := range subparts {
			if chunk != "" {
				if _, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: chunk}); err != nil {
					return browserResult{}, err
				}
			}
			if j < len(subparts)-1 {
				submitted = true
				if err := b.dispatchNamedKey(ctx, "Enter"); err != nil {
					return browserResult{}, err
				}
			}
		}
		if i < len(parts)-1 {
			if el.Tag == "textarea" {
				if _, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: "\n"}); err != nil {
					return browserResult{}, err
				}
			} else {
				submitted = true
				if err := b.dispatchNamedKey(ctx, "Enter"); err != nil {
					return browserResult{}, err
				}
			}
		}
	}

	if submitted {
		b.settleAfterInteraction(ctx, prevURL)
		snap, err := b.snapshotText(ctx, 1, false)
		if err == nil {
			return browserResult{text: fmt.Sprintf("Typed and submitted %s\n\n%s", describeElem(normalizeRef(rawRef), el), snap)}, nil
		}
	}

	// Read back current value so the model can verify what was entered.
	valExpr := fmt.Sprintf(readElemValueJS, jsQuote(normalizeRef(rawRef)), refPattern.MatchString(normalizeRef(rawRef)))
	val, _ := chromedp.Run(ctx, chromedp.Evaluate[string](valExpr))
	displayVal := formatDisplayValue(el.InputType, val)
	return browserResult{text: fmt.Sprintf("Typed into %s: value=%s", describeElem(normalizeRef(rawRef), el), displayVal)}, nil
}

type selectResult struct {
	OK      bool     `json:"ok"`
	Err     string   `json:"err"`
	Label   string   `json:"label"`
	Chosen  string   `json:"chosen"`
	Options []string `json:"options"`
}

func (b *browserState) actionSelect(ctx context.Context, rawRef, choice string) (browserResult, error) {
	ref := normalizeRef(rawRef)
	if ref == "" {
		return browserResult{}, fmt.Errorf("ref required")
	}
	if strings.TrimSpace(choice) == "" {
		return browserResult{}, fmt.Errorf("text required (option label or value to select)")
	}
	prevURL, _ := chromedp.Run(ctx, chromedp.Location())
	beforeText, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body ? document.body.innerText : ""`))
	b.resetInflight()

	expr := fmt.Sprintf(selectOptionJS, jsQuote(ref), refPattern.MatchString(ref), jsQuote(choice))
	res, err := chromedp.Run(ctx, chromedp.Evaluate[selectResult](expr))
	if err != nil {
		return browserResult{}, err
	}
	if !res.OK {
		return browserResult{}, errors.New(res.Err)
	}
	b.settleAfterInteraction(ctx, prevURL)
	curURL, _ := chromedp.Run(ctx, chromedp.Location())
	afterText, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body ? document.body.innerText : ""`))
	msg := fmt.Sprintf("Selected %q in %s", res.Chosen, ref)
	if res.Label != "" {
		msg = fmt.Sprintf("Selected %q in %s (%s)", res.Chosen, ref, res.Label)
	}
	// If selecting triggered navigation or a reactive DOM update (e.g. sorting/filtering), include updated snapshot.
	if curURL != prevURL || afterText != beforeText || b.peekDialog() != "" {
		snap, snapErr := b.snapshotText(ctx, 1, false)
		if snapErr == nil {
			return browserResult{text: msg + "\n\n" + snap}, nil
		}
	}
	return browserResult{text: msg}, nil
}

func (b *browserState) actionPress(ctx context.Context, rawRef, keySpec string) (browserResult, error) {
	keySpec = strings.TrimSpace(keySpec)
	if keySpec == "" {
		return browserResult{}, fmt.Errorf("text required (key name such as Enter, Escape, Tab, ArrowDown, PageDown, Control+a)")
	}
	if strings.TrimSpace(rawRef) != "" {
		el, err := b.resolveElement(ctx, rawRef, true)
		if err != nil {
			return browserResult{}, err
		}
		if el.W > 0 && el.H > 0 {
			_ = b.dispatchClick(ctx, el.X, el.Y)
		}
	}
	prevURL, _ := chromedp.Run(ctx, chromedp.Location())
	b.resetInflight()
	if err := b.dispatchNamedKey(ctx, keySpec); err != nil {
		return browserResult{}, err
	}
	b.settleAfterInteraction(ctx, prevURL)
	snap, err := b.snapshotText(ctx, 1, false)
	if err != nil {
		return browserResult{text: "Pressed " + keySpec}, nil
	}
	return browserResult{text: "Pressed " + keySpec + "\n\n" + snap}, nil
}

func (b *browserState) actionScroll(ctx context.Context, rawRef, dir string) (browserResult, error) {
	dir = strings.ToLower(strings.TrimSpace(dir))
	if dir == "" {
		if strings.TrimSpace(rawRef) != "" {
			if _, err := b.resolveElement(ctx, rawRef, true); err != nil {
				return browserResult{}, err
			}
			time.Sleep(150 * time.Millisecond)
			snap, err := b.snapshotText(ctx, 1, false)
			if err != nil {
				return browserResult{text: "Scrolled to " + rawRef}, nil
			}
			return browserResult{text: "Scrolled to " + rawRef + "\n\n" + snap}, nil
		}
		dir = "down"
	}
	ref := normalizeRef(rawRef)
	isRef := refPattern.MatchString(ref)
	expr := fmt.Sprintf(scrollJS, jsQuote(ref), isRef, jsQuote(dir))
	status, err := chromedp.Run(ctx, chromedp.Evaluate[string](expr))
	if err != nil {
		return browserResult{}, err
	}
	if strings.HasPrefix(status, "ERR:") {
		return browserResult{}, errors.New(strings.TrimPrefix(status, "ERR:"))
	}
	b.settlePage(ctx, 600*time.Millisecond)
	snap, err := b.snapshotText(ctx, 1, false)
	if err != nil {
		return browserResult{text: status}, nil
	}
	return browserResult{text: status + "\n\n" + snap}, nil
}

func (b *browserState) actionWait(ctx context.Context, rawRef, cond string) (browserResult, error) {
	ref := strings.TrimSpace(rawRef)
	cond = strings.TrimSpace(cond)
	if ref != "" {
		waitSec := 10 * time.Second
		if cond != "" {
			if d, ok := parseDurationBound(cond, 10*time.Second); ok {
				waitSec = d
			}
		}
		deadline := time.Now().Add(waitSec)
		for {
			norm := normalizeRef(ref)
			expr := fmt.Sprintf(resolveElementJS, jsQuote(norm), refPattern.MatchString(norm), false)
			el, err := chromedp.Run(ctx, chromedp.Evaluate[resolvedElem](expr, chromedp.EvalAwaitPromise))
			if err == nil && el.OK && el.W > 0 && el.H > 0 {
				break
			}
			if time.Now().After(deadline) {
				return browserResult{}, fmt.Errorf("timed out waiting for %q to become visible", ref)
			}
			select {
			case <-ctx.Done():
				return browserResult{}, ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
		snap, err := b.snapshotText(ctx, 1, false)
		return browserResult{text: snap}, err
	}
	if cond == "" {
		b.settlePage(ctx, 3*time.Second)
		snap, err := b.snapshotText(ctx, 1, false)
		return browserResult{text: snap}, err
	}
	if d, ok := parseDurationBound(cond, 10*time.Second); ok {
		select {
		case <-ctx.Done():
			return browserResult{}, ctx.Err()
		case <-time.After(d):
		}
		snap, err := b.snapshotText(ctx, 1, false)
		if err != nil {
			return browserResult{}, err
		}
		return browserResult{text: fmt.Sprintf("Waited %s\n\n%s", d, snap)}, nil
	}
	// Wait for substring text to appear on the page.
	deadline := time.Now().Add(10 * time.Second)
	for {
		found, err := chromedp.Run(ctx, chromedp.Evaluate[bool](fmt.Sprintf(waitTextJS, jsQuote(cond))))
		if err == nil && found {
			break
		}
		if time.Now().After(deadline) {
			return browserResult{}, fmt.Errorf("timed out waiting for text %q on page", cond)
		}
		select {
		case <-ctx.Done():
			return browserResult{}, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	snap, err := b.snapshotText(ctx, 1, false)
	return browserResult{text: snap}, err
}

func (b *browserState) actionEval(ctx context.Context, code string) (browserResult, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return browserResult{}, fmt.Errorf("text required (JavaScript expression to evaluate)")
	}
	wrapped := fmt.Sprintf(`(async () => {
		const __v = await (async () => {
			try { return (%s); } catch (e) {
				if (e instanceof SyntaxError) { return (async () => { %s })(); }
				throw e;
			}
		})();
		if (__v === undefined) return "undefined";
		if (typeof __v === "string") return __v;
		try { return JSON.stringify(__v, null, 2); } catch (_) { return String(__v); }
	})()`, code, code)
	// Above try/catch cannot catch compile-time SyntaxError inside the same script;
	// instead evaluate directly first and fall back to function-body wrapper on syntax error.
	_ = wrapped
	direct := fmt.Sprintf(`(async () => {
		const __v = await (%s);
		if (__v === undefined) return "undefined";
		if (typeof __v === "string") return __v;
		try { return JSON.stringify(__v, null, 2); } catch (_) { return String(__v); }
	})()`, code)
	out, err := chromedp.Run(ctx, chromedp.Evaluate[string](direct, chromedp.EvalAwaitPromise))
	if err != nil && strings.Contains(err.Error(), "SyntaxError") {
		fnBody := fmt.Sprintf(`(async () => {
			const __v = await (async () => { %s })();
			if (__v === undefined) return "undefined";
			if (typeof __v === "string") return __v;
			try { return JSON.stringify(__v, null, 2); } catch (_) { return String(__v); }
		})()`, code)
		out, err = chromedp.Run(ctx, chromedp.Evaluate[string](fnBody, chromedp.EvalAwaitPromise))
	}
	if err != nil {
		return browserResult{}, err
	}
	return browserResult{text: truncateUTF8(out, maxSnapshotBytes, "\n[eval output truncated]")}, nil
}

func (b *browserState) actionHistory(ctx context.Context, delta int) (browserResult, error) {
	hist, err := chromedp.Run(ctx, chromedp.NavigationEntries())
	if err != nil {
		return browserResult{}, err
	}
	next := int(hist.CurrentIndex) + delta
	if next < 0 || next >= len(hist.Entries) {
		if delta < 0 {
			return browserResult{}, fmt.Errorf("no previous page in history")
		}
		return browserResult{}, fmt.Errorf("no forward page in history")
	}
	prevURL, _ := chromedp.Run(ctx, chromedp.Location())
	b.resetInflight()
	if _, err := chromedp.Call(ctx, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: hist.Entries[next].ID}); err != nil {
		return browserResult{}, err
	}
	b.lastStatus = 0
	b.lastStatusText = ""
	b.settleAfterInteraction(ctx, prevURL)
	snap, err := b.snapshotText(ctx, 1, false)
	return browserResult{text: snap}, err
}

func (b *browserState) actionReload(ctx context.Context) (browserResult, error) {
	b.resetInflight()
	if _, err := chromedp.Run(ctx, chromedp.Reload()); err != nil {
		return browserResult{}, err
	}
	b.lastStatus = 0
	b.lastStatusText = ""
	b.settlePage(ctx, 1800*time.Millisecond)
	snap, err := b.snapshotText(ctx, 1, false)
	return browserResult{text: snap}, err
}

func (b *browserState) actionTabs(ctx context.Context, ref, text, openURL string) (browserResult, error) {
	cmd := strings.ToLower(strings.TrimSpace(ref))
	if cmd == "" {
		cmd = strings.ToLower(strings.TrimSpace(text))
	}
	targets := b.listPageTargets(ctx)
	curID := currentTargetID(b.ctx)

	switch {
	case cmd == "" || cmd == "list":
		var out strings.Builder
		out.WriteString("Tabs:\n")
		for i, t := range targets {
			mark := "  "
			if t.TargetID == curID {
				mark = "* "
			}
			fmt.Fprintf(&out, "%s[%d] %s — %s\n", mark, i, strings.TrimSpace(t.Title), t.URL)
		}
		return browserResult{text: strings.TrimRight(out.String(), "\n")}, nil

	case cmd == "new":
		if openURL != "" {
			if _, err := safeURL(openURL); err != nil {
				return browserResult{}, err
			}
		}
		newCtx, tabCancel := chromedp.NewContext(b.baseCtx)
		if err := chromedp.Do(newCtx); err != nil {
			tabCancel()
			return browserResult{}, err
		}
		b.switchToContext(newCtx, tabCancel, true)
		if openURL != "" {
			newActionCtx, cancel := context.WithTimeout(newCtx, browserActionTimeout)
			defer cancel()
			return b.actionOpen(newActionCtx, openURL, 1)
		}
		b.hasPage = true
		return browserResult{text: "Opened new tab"}, nil

	case cmd == "close":
		if len(targets) <= 1 {
			return browserResult{}, fmt.Errorf("cannot close the only open tab")
		}
		if b.attach != "" && !b.ownedTabs[curID] {
			return browserResult{}, fmt.Errorf("refusing to close unowned tab in attached browser")
		}
		if _, err := chromedp.CallBrowser(b.ctx, target.CloseTarget, target.CloseTargetParams{TargetID: curID}); err != nil {
			return browserResult{}, err
		}
		delete(b.ownedTabs, curID)
		delete(b.listeners, curID)
		// Switch to first remaining tab.
		for _, t := range targets {
			if t.TargetID != curID {
				nextCtx, tabCancel := chromedp.NewContext(b.baseCtx, chromedp.WithTargetID(t.TargetID))
				if err := chromedp.Do(nextCtx); err != nil {
					tabCancel()
					return browserResult{}, err
				}
				_, _ = chromedp.CallBrowser(nextCtx, target.ActivateTarget, target.ActivateTargetParams{TargetID: t.TargetID})
				b.switchToContext(nextCtx, tabCancel, false)
				snapCtx, cancel := context.WithTimeout(nextCtx, browserActionTimeout)
				defer cancel()
				snap, err := b.snapshotText(snapCtx, 1, false)
				if err != nil {
					return browserResult{text: "Closed tab"}, nil
				}
				return browserResult{text: "Closed tab\n\n" + snap}, nil
			}
		}
		return browserResult{text: "Closed tab"}, nil

	default:
		idx, err := strconv.Atoi(cmd)
		if err != nil || idx < 0 || idx >= len(targets) {
			return browserResult{}, fmt.Errorf("invalid tab %q; use empty to list, 0..%d to switch, \"new\", or \"close\"", cmd, max(0, len(targets)-1))
		}
		chosen := targets[idx]
		if chosen.TargetID != curID {
			nextCtx, tabCancel := chromedp.NewContext(b.baseCtx, chromedp.WithTargetID(chosen.TargetID))
			if err := chromedp.Do(nextCtx); err != nil {
				tabCancel()
				return browserResult{}, err
			}
			_, _ = chromedp.CallBrowser(nextCtx, target.ActivateTarget, target.ActivateTargetParams{TargetID: chosen.TargetID})
			b.switchToContext(nextCtx, tabCancel, false)
		}
		b.hasPage = true
		snapCtx, cancel := context.WithTimeout(b.ctx, browserActionTimeout)
		defer cancel()
		snap, err := b.snapshotText(snapCtx, 1, false)
		if err != nil {
			return browserResult{text: fmt.Sprintf("Switched to tab [%d] %s", idx, chosen.URL)}, nil
		}
		return browserResult{text: fmt.Sprintf("Switched to tab [%d]\n\n%s", idx, snap)}, nil
	}
}

func (b *browserState) actionUpload(ctx context.Context, rawRef, rawFiles string) (browserResult, error) {
	ref := normalizeRef(rawRef)
	if ref == "" {
		return browserResult{}, fmt.Errorf("ref required")
	}
	var files []string
	for _, part := range strings.FieldsFunc(rawFiles, func(r rune) bool { return r == '\n' || r == ',' }) {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return browserResult{}, err
		}
		if _, err := os.Stat(abs); err != nil {
			return browserResult{}, fmt.Errorf("upload file %q: %w", p, err)
		}
		files = append(files, abs)
	}
	if len(files) == 0 {
		return browserResult{}, fmt.Errorf("text required (file path to upload)")
	}
	// Resolve the <input type="file"> RemoteObjectID so DOM.setFileInputFiles works for refs, Shadow DOM, and iframes.
	expr := fmt.Sprintf(findElementObjectJS, jsQuote(ref), refPattern.MatchString(ref))
	evalRes, err := chromedp.Call(ctx, runtime.Evaluate, runtime.EvaluateParams{Expression: expr})
	if err != nil {
		return browserResult{}, err
	}
	if evalRes.ExceptionDetails != nil {
		return browserResult{}, fmt.Errorf("upload element %q: %s", ref, evalRes.ExceptionDetails.Text)
	}
	if evalRes.Result == nil || evalRes.Result.ObjectID == "" {
		return browserResult{}, fmt.Errorf("element %q not found; run snapshot to see available refs", ref)
	}
	if _, err := chromedp.Call(ctx, dom.SetFileInputFiles, dom.SetFileInputFilesParams{
		Files:    files,
		ObjectID: evalRes.Result.ObjectID,
	}); err != nil {
		return browserResult{}, err
	}
	return browserResult{text: fmt.Sprintf("Uploaded %d file(s) to %s: %s", len(files), ref, strings.Join(files, ", "))}, nil
}

// snapshotPayload is returned by the in-page DOM/ARIA snapshot walker.
type snapshotPayload struct {
	URL       string   `json:"url"`
	Title     string   `json:"title"`
	ScrollY   int      `json:"scrollY"`
	ScrollMax int      `json:"scrollMax"`
	ViewW     int      `json:"viewW"`
	ViewH     int      `json:"viewH"`
	Lines     []string `json:"lines"`
}

func (b *browserState) snapshotText(ctx context.Context, offset int, includeStatus bool) (string, error) {
	payload, err := chromedp.Run(ctx, chromedp.Evaluate[snapshotPayload](snapshotJS))
	if err != nil {
		return "", err
	}
	var hdr strings.Builder
	fmt.Fprintf(&hdr, "URL: %s\n", payload.URL)
	if t := strings.TrimSpace(payload.Title); t != "" {
		fmt.Fprintf(&hdr, "Title: %s\n", t)
	}
	if b.lastStatus != 0 && (includeStatus || b.lastStatus >= 400) {
		if b.lastStatusText != "" {
			fmt.Fprintf(&hdr, "Status: %d %s\n", b.lastStatus, b.lastStatusText)
		} else {
			fmt.Fprintf(&hdr, "Status: %d\n", b.lastStatus)
		}
	}
	if payload.ScrollMax > 0 {
		fmt.Fprintf(&hdr, "Scroll: %d/%dpx (viewport %dx%d)\n", payload.ScrollY, payload.ScrollMax, payload.ViewW, payload.ViewH)
	}
	if tabs := b.listPageTargets(ctx); len(tabs) > 1 {
		curID := currentTargetID(b.ctx)
		activeIdx := 0
		for i, t := range tabs {
			if t.TargetID == curID {
				activeIdx = i
				break
			}
		}
		fmt.Fprintf(&hdr, "Tabs: %d open (active: %d)\n", len(tabs), activeIdx)
	}
	if dlg := b.consumeDialog(); dlg != "" {
		fmt.Fprintf(&hdr, "Dialog: %s\n", dlg)
	}
	if dl := b.consumeDownload(); dl != "" {
		fmt.Fprintf(&hdr, "Download: %s\n", dl)
	}
	hdr.WriteByte('\n')

	return formatSnapshotLines(hdr.String(), payload.Lines, offset, maxSnapshotBytes), nil
}

func formatSnapshotLines(header string, lines []string, offset, byteCap int) string {
	total := len(lines)
	if total == 0 {
		return header + "(empty page)"
	}
	start := offset
	if start < 1 {
		start = 1
	}
	if start > total {
		return fmt.Sprintf("%s[offset %d is beyond end of snapshot (%d lines total)]", header, start, total)
	}
	var out strings.Builder
	out.WriteString(header)
	footerReserve := 140
	shownEnd := start - 1
	truncated := false
	for i := start; i <= total; i++ {
		line := strings.ToValidUTF8(lines[i-1], "?")
		if out.Len()+len(line)+1+footerReserve > byteCap {
			if i == start {
				avail := max(0, byteCap-out.Len()-footerReserve-1)
				out.WriteString(truncateUTF8(line, avail, ""))
				out.WriteByte('\n')
				shownEnd = i
			}
			truncated = true
			break
		}
		out.WriteString(line)
		out.WriteByte('\n')
		shownEnd = i
	}
	if truncated || shownEnd < total {
		fmt.Fprintf(&out, "[snapshot truncated: showing lines %d-%d of %d (%dKB limit); call browser snapshot with offset=%d or scroll to see more]",
			start, shownEnd, total, byteCap/1024, shownEnd+1)
	}
	return strings.TrimRight(out.String(), "\n")
}

// start binds Chromium to the session context, not a per-action timeout.
// Canceling the first Run's context otherwise also kills the browser.
func (b *browserState) start(ctx context.Context, outputRoot string) error {
	if b.ctx == nil {
		if b.attach != "" {
			u, e := url.Parse(b.attach)
			if e != nil || u.Scheme != "ws" || !isLoopback(u.Hostname()) || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/devtools/browser/") {
				return fmt.Errorf("RLA_BROWSER_ATTACH must be a direct ws://loopback/devtools/browser endpoint without credentials or query")
			}
			allocCtx, allocCancel := remote.NewAllocator(context.Background(), b.attach)
			c, tabCancel := chromedp.NewContext(allocCtx)
			b.baseCtx = c
			b.ctx = c
			b.cancel = func() { tabCancel(); allocCancel() }
			b.owned = true
		} else {
			opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
			opts = append(opts, chromedp.WindowSize(browserViewportW, browserViewportH))
			if b.headed {
				opts = append(opts, chromedp.Flag("headless", false))
			}
			allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
			c, tabCancel := chromedp.NewContext(allocCtx)
			b.baseCtx = c
			b.ctx = c
			b.cancel = func() { tabCancel(); allocCancel() }
			b.owned = true
		}
	}
	if b.ready {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, b.cancel)
	timer := time.AfterFunc(30*time.Second, b.cancel)
	err := chromedp.Do(b.ctx)
	stopped := stop()
	timerStopped := timer.Stop()
	if err != nil || !stopped || !timerStopped {
		b.cancel()
		b.baseCtx, b.ctx, b.cancel = nil, nil, nil
		if err != nil {
			return fmt.Errorf("start browser: %w", err)
		}
		return fmt.Errorf("start browser: canceled or timed out")
	}
	if b.attach == "" {
		_, _ = chromedp.Run(b.ctx, chromedp.EmulateViewport(browserViewportW, browserViewportH))
		if outputRoot != "" {
			dlDir := filepath.Join(outputRoot, "downloads")
			if os.MkdirAll(dlDir, 0700) == nil {
				b.dlDir = dlDir
				eventsEnabled := true
				_, _ = chromedp.CallBrowser(b.ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{
					Behavior:      browser.SetDownloadBehaviorBehaviorAllow,
					DownloadPath:  dlDir,
					EventsEnabled: &eventsEnabled,
				})
				b.attachBrowserListener(b.ctx)
			}
		}
	}
	if tid := currentTargetID(b.ctx); tid != "" {
		b.ownedTabs[tid] = true
	}
	b.attachTabListener(b.ctx)
	b.ready = true
	return nil
}

func (b *browserState) switchToContext(newCtx context.Context, tabCancel context.CancelFunc, isNew bool) {
	b.ctx = newCtx
	b.tabCanc = tabCancel
	if isNew {
		if tid := currentTargetID(newCtx); tid != "" {
			b.ownedTabs[tid] = true
		}
		if b.attach == "" {
			_, _ = chromedp.Run(newCtx, chromedp.EmulateViewport(browserViewportW, browserViewportH))
		}
	}
	b.attachTabListener(newCtx)
}

func (b *browserState) attachBrowserListener(c context.Context) {
	_ = chromedp.ListenBrowser(c, func(ev any) {
		switch e := ev.(type) {
		case *browser.EventDownloadWillBegin:
			b.evMu.Lock()
			b.downloads[e.GUID] = e.SuggestedFilename
			b.evMu.Unlock()
		case *browser.EventDownloadProgress:
			if e.State == browser.DownloadProgressStateCompleted {
				b.evMu.Lock()
				name := b.downloads[e.GUID]
				path := e.FilePath
				if path == "" && b.dlDir != "" && name != "" {
					path = filepath.Join(b.dlDir, name)
				}
				if name != "" && path != "" {
					b.lastDownload = fmt.Sprintf("%s -> %s", name, path)
				} else if path != "" {
					b.lastDownload = path
				}
				delete(b.downloads, e.GUID)
				b.evMu.Unlock()
			}
		}
	})
}

func (b *browserState) attachTabListener(tabCtx context.Context) {
	tid := currentTargetID(tabCtx)
	if tid != "" && b.listeners[tid] {
		return
	}
	if tid != "" {
		b.listeners[tid] = true
	}
	_ = chromedp.Listen(tabCtx, func(ev any) {
		switch e := ev.(type) {
		case *page.EventJavascriptDialogOpening:
			// Must handle dialog asynchronously so the tab message loop never deadlocks.
			b.evMu.Lock()
			plan := b.nextDialog
			b.nextDialog = nil
			accept := e.Type == page.DialogTypeAlert
			promptText := ""
			if plan != nil {
				accept = plan.accept
				promptText = plan.promptText
			}
			actionWord := "dismissed"
			if accept {
				actionWord = "accepted"
			}
			hint := ""
			if plan == nil && !accept {
				if e.Type == page.DialogTypePrompt {
					hint = `; call action="dialog" text="accept:<value>" before triggering to respond`
				} else if e.Type == page.DialogTypeConfirm {
					hint = `; call action="dialog" text="accept" before triggering to accept`
				}
			}
			if promptText != "" {
				b.lastDialog = fmt.Sprintf("%s(%q) [%s, prompt=%q]", e.Type, e.Message, actionWord, promptText)
			} else {
				b.lastDialog = fmt.Sprintf("%s(%q) [%s%s]", e.Type, e.Message, actionWord, hint)
			}
			b.evMu.Unlock()
			go func() {
				dctx, cancel := context.WithTimeout(tabCtx, 5*time.Second)
				defer cancel()
				_, _ = chromedp.Call(dctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{
					Accept:     accept,
					PromptText: promptText,
				})
			}()

		case *network.EventRequestWillBeSent:
			if isSettleResourceType(e.Type) {
				b.evMu.Lock()
				b.inflight[e.RequestID] = time.Now()
				b.lastActivity = time.Now()
				b.evMu.Unlock()
			}
		case *network.EventLoadingFinished:
			b.evMu.Lock()
			delete(b.inflight, e.RequestID)
			b.lastActivity = time.Now()
			b.evMu.Unlock()
		case *network.EventLoadingFailed:
			b.evMu.Lock()
			delete(b.inflight, e.RequestID)
			b.lastActivity = time.Now()
			b.evMu.Unlock()
		}
	})
}

func isSettleResourceType(t network.ResourceType) bool {
	switch t {
	case network.ResourceTypeDocument, network.ResourceTypeXHR, network.ResourceTypeFetch, network.ResourceTypeScript:
		return true
	}
	return false
}

func (b *browserState) resetInflight() {
	b.evMu.Lock()
	clear(b.inflight)
	b.lastActivity = time.Now()
	b.evMu.Unlock()
}

func (b *browserState) inflightCount() (int, time.Time) {
	b.evMu.Lock()
	defer b.evMu.Unlock()
	now := time.Now()
	for id, ts := range b.inflight {
		if now.Sub(ts) > 5*time.Second {
			delete(b.inflight, id)
		}
	}
	return len(b.inflight), b.lastActivity
}

func (b *browserState) consumeDialog() string {
	b.evMu.Lock()
	defer b.evMu.Unlock()
	s := b.lastDialog
	b.lastDialog = ""
	return s
}

func (b *browserState) peekDialog() string {
	b.evMu.Lock()
	defer b.evMu.Unlock()
	return b.lastDialog
}

func (b *browserState) consumeDownload() string {
	b.evMu.Lock()
	defer b.evMu.Unlock()
	s := b.lastDownload
	b.lastDownload = ""
	return s
}

func (b *browserState) settlePage(ctx context.Context, maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	// Wait briefly for document.readyState === 'complete' and <body> presence.
	for time.Now().Before(deadline) {
		state, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.readyState`))
		if err == nil && state == "complete" {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	// Wait for inflight XHR/fetch/script requests to go quiet, and if the page looks
	// like a loading shell (very short text or explicit "loading"), give SPAs extra time to hydrate.
	initialText, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body ? document.body.innerText.trim() : ""`))
	looksLikeShell := isLikelyLoadingShell(initialText)
	quietFor := 180 * time.Millisecond
	for time.Now().Before(deadline) {
		n, last := b.inflightCount()
		if n == 0 && time.Since(last) >= quietFor {
			if !looksLikeShell {
				return
			}
			curText, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body ? document.body.innerText.trim() : ""`))
			if curText != initialText && !isLikelyLoadingShell(curText) {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func isLikelyLoadingShell(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return true
	}
	if len(trimmed) < 60 {
		low := strings.ToLower(trimmed)
		if strings.Contains(low, "loading") || strings.Contains(low, "please wait") || strings.Contains(low, "initializing") {
			return true
		}
	}
	return false
}

func (b *browserState) settleAfterInteraction(ctx context.Context, prevURL string) {
	// Wait a short beat for click/key handlers to kick off navigation or fetch.
	select {
	case <-ctx.Done():
		return
	case <-time.After(120 * time.Millisecond):
	}
	curURL, _ := chromedp.Run(ctx, chromedp.Location())
	n, _ := b.inflightCount()
	if curURL != prevURL || n > 0 {
		b.settlePage(ctx, 2000*time.Millisecond)
	}
}

func (b *browserState) listPageTargets(ctx context.Context) []*target.Info {
	targets, err := chromedp.Targets(ctx)
	if err != nil {
		return nil
	}
	byID := make(map[target.ID]*target.Info)
	for _, t := range targets {
		if t.Type != "page" {
			continue
		}
		if b.attach != "" && !b.ownedTabs[t.TargetID] && !b.ownedTabs[t.OpenerID] {
			continue
		}
		byID[t.TargetID] = t
	}
	// Preserve stable tab order: keep still-open tabs in prior order, append newly opened ones.
	kept := b.tabOrder[:0]
	seen := make(map[target.ID]bool, len(byID))
	for _, id := range b.tabOrder {
		if _, ok := byID[id]; ok && !seen[id] {
			kept = append(kept, id)
			seen[id] = true
		}
	}
	// Ensure current active tab is registered first if tabOrder was empty.
	if cur := currentTargetID(b.ctx); cur != "" && byID[cur] != nil && !seen[cur] {
		kept = append(kept, cur)
		seen[cur] = true
	}
	for _, t := range targets {
		if _, ok := byID[t.TargetID]; ok && !seen[t.TargetID] {
			kept = append(kept, t.TargetID)
			seen[t.TargetID] = true
		}
	}
	b.tabOrder = kept
	pages := make([]*target.Info, 0, len(kept))
	for _, id := range kept {
		pages = append(pages, byID[id])
	}
	return pages
}

func currentTargetID(ctx context.Context) target.ID {
	c := chromedp.FromContext(ctx)
	if c == nil || c.Target == nil {
		return ""
	}
	return c.Target.TargetID
}

func (b *browserState) dispatchNamedKey(ctx context.Context, spec string) error {
	var mods int64
	parts := strings.Split(spec, "+")
	keyName := strings.TrimSpace(parts[len(parts)-1])
	for _, m := range parts[:len(parts)-1] {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "alt":
			mods |= 1
		case "ctrl", "control":
			mods |= 2
		case "meta", "cmd", "command":
			mods |= 4
		case "shift":
			mods |= 8
		}
	}

	if r, ok := namedKeyRune(keyName); ok {
		events := kb.Encode(r)
		for _, ev := range events {
			ev.Modifiers |= mods
			if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, *ev); err != nil {
				return err
			}
		}
		return nil
	}
	if utf8.RuneCountInString(keyName) == 1 {
		r, _ := utf8.DecodeRuneInString(keyName)
		events := kb.Encode(r)
		for _, ev := range events {
			ev.Modifiers |= mods
			if mods != 0 && (mods&^8) != 0 {
				// With Ctrl/Alt/Meta, send rawKeyDown/keyUp without inserting literal text.
				ev.Text = ""
				ev.UnmodifiedText = ""
			}
			if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, *ev); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("unknown key %q; examples: Enter, Escape, Tab, Backspace, Delete, Space, ArrowUp, ArrowDown, ArrowLeft, ArrowRight, Home, End, PageUp, PageDown, Control+a", spec)
}

func namedKeyRune(name string) (rune, bool) {
	switch strings.ToLower(name) {
	case "enter", "return":
		return '\r', true
	case "tab":
		return '\t', true
	case "backspace":
		return '\b', true
	case "escape", "esc":
		return '\x1b', true
	case "space", " ":
		return ' ', true
	case "delete", "del":
		r, _ := utf8.DecodeRuneInString(kb.Delete)
		return r, true
	case "arrowup", "up":
		r, _ := utf8.DecodeRuneInString(kb.ArrowUp)
		return r, true
	case "arrowdown", "down":
		r, _ := utf8.DecodeRuneInString(kb.ArrowDown)
		return r, true
	case "arrowleft", "left":
		r, _ := utf8.DecodeRuneInString(kb.ArrowLeft)
		return r, true
	case "arrowright", "right":
		r, _ := utf8.DecodeRuneInString(kb.ArrowRight)
		return r, true
	case "home":
		r, _ := utf8.DecodeRuneInString(kb.Home)
		return r, true
	case "end":
		r, _ := utf8.DecodeRuneInString(kb.End)
		return r, true
	case "pageup":
		r, _ := utf8.DecodeRuneInString(kb.PageUp)
		return r, true
	case "pagedown":
		r, _ := utf8.DecodeRuneInString(kb.PageDown)
		return r, true
	}
	return 0, false
}

func parseDurationBound(raw string, maxD time.Duration) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if n, err := strconv.ParseFloat(raw, 64); err == nil && n >= 0 {
		// Bare numbers <= 60 are naturally seconds (e.g. "3", "5", "2.5");
		// larger numbers (e.g. "500", "3000") are milliseconds.
		var d time.Duration
		if n <= 60 {
			d = time.Duration(n * float64(time.Second))
		} else {
			d = time.Duration(n) * time.Millisecond
		}
		if d > maxD {
			d = maxD
		}
		return d, true
	}
	if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
		if d > maxD {
			d = maxD
		}
		return d, true
	}
	return 0, false
}

func describeElem(ref string, el resolvedElem) string {
	if el.Label != "" {
		return fmt.Sprintf("%s (%s %q)", ref, el.Tag, el.Label)
	}
	if el.Tag != "" {
		return fmt.Sprintf("%s (%s)", ref, el.Tag)
	}
	return ref
}

func formatDisplayValue(inputType, val string) string {
	if inputType == "password" && val != "" {
		return fmt.Sprintf("(filled, %d chars)", utf8.RuneCountInString(val))
	}
	if len(val) > 120 {
		val = truncateUTF8(val, 120, "…")
	}
	return strconv.Quote(val)
}

func jsQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (b *browserState) close() {
	b.mu.Lock()
	if b.owned && b.cancel != nil {
		b.cancel()
	}
	b.baseCtx = nil
	b.ctx = nil
	b.cancel = nil
	b.tabCanc = nil
	b.ready = false
	b.hasPage = false
	b.lastStatus = 0
	b.lastStatusText = ""
	b.listeners = make(map[target.ID]bool)
	b.ownedTabs = make(map[target.ID]bool)
	b.tabOrder = nil
	b.mu.Unlock()
}

// truncateUTF8 cuts s at or before maxBytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8(s string, maxBytes int, suffix string) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return suffix
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.ToValidUTF8(s[:n], "?") + suffix
}

// snapshotJS walks the live DOM (including Shadow DOM and same-origin iframes) inside
// Chromium, producing compact reading-order text with inline interactive refs [e1], [e2], ...
// and storing element handles in a non-enumerable Map on window for instant click/type/select.
const snapshotJS = `(() => {
	const refs = new Map();
	Object.defineProperty(window, "__rlaRefs", { value: refs, configurable: true, writable: true, enumerable: false });
	let nextRef = 1;
	const lines = [];
	const origin = location.origin;

	const clean = (s) => (s || "").replace(/\s+/g, " ").trim();
	const clip = (s, n) => s.length > n ? s.slice(0, n) + "…" : s;

	const isHiddenNode = (el, win) => {
		if (!el || el.nodeType !== 1) return false;
		const tag = el.tagName.toLowerCase();
		if (tag === "script" || tag === "style" || tag === "noscript" || tag === "template" || tag === "head") return true;
		if (el.hidden || el.getAttribute("aria-hidden") === "true") return true;
		const st = win.getComputedStyle(el);
		if (!st) return false;
		if (st.display === "none" || st.visibility === "hidden" || st.visibility === "collapse") return true;
		return false;
	};

	const hasBox = (el) => {
		const tag = el.tagName.toLowerCase();
		if (tag === "input" && (el.type || "").toLowerCase() === "file") return true;
		const r = el.getBoundingClientRect();
		return r.width > 0 && r.height > 0;
	};

	const accName = (el, doc) => {
		const labelledBy = el.getAttribute("aria-labelledby");
		if (labelledBy) {
			const parts = labelledBy.split(/\s+/).map(id => {
				const target = doc.getElementById(id);
				return target ? clean(target.innerText || target.textContent) : "";
			}).filter(Boolean);
			if (parts.length) return clip(parts.join(" "), 120);
		}
		const ariaLabel = clean(el.getAttribute("aria-label"));
		if (ariaLabel) return clip(ariaLabel, 120);

		const tag = el.tagName.toLowerCase();
		if (tag === "input" || tag === "textarea" || tag === "select") {
			if (tag === "input") {
				const t = (el.type || "text").toLowerCase();
				if (t === "submit" || t === "button" || t === "reset") {
					return clip(clean(el.value) || t, 120);
				}
				if (t === "image") {
					return clip(clean(el.alt) || clean(el.title) || "Submit", 120);
				}
			}
			if (el.labels && el.labels.length > 0) {
				const txt = Array.from(el.labels).map(l => {
					const clone = l.cloneNode(true);
					clone.querySelectorAll("select, textarea, input").forEach(x => x.remove());
					return clean(clone.textContent);
				}).filter(Boolean).join(" ");
				if (txt) return clip(txt, 120);
			}
			const ph = clean(el.getAttribute("placeholder"));
			if (ph) return clip(ph, 120);
			const title = clean(el.getAttribute("title"));
			if (title) return clip(title, 120);
			const name = clean(el.getAttribute("name"));
			if (name) return clip(name, 80);
			return "";
		}

		let txt = clean(el.innerText || el.textContent);
		if (!txt) {
			const img = el.querySelector("img[alt]");
			if (img) txt = clean(img.getAttribute("alt"));
		}
		if (!txt) txt = clean(el.getAttribute("title"));
		return clip(txt, 120);
	};

	const interactiveRole = (el, win) => {
		const tag = el.tagName.toLowerCase();
		if (tag === "a" && el.hasAttribute("href")) return "link";
		if (tag === "button") return "button";
		if (tag === "summary") return "button";
		if (tag === "textarea") return "textarea";
		if (tag === "select") return "select";
		if (tag === "input") {
			const t = (el.type || "text").toLowerCase();
			if (t === "hidden") return "";
			if (t === "checkbox") return "checkbox";
			if (t === "radio") return "radio";
			if (t === "submit" || t === "button" || t === "reset" || t === "image") return "button";
			if (t === "file") return "file";
			if (t === "range") return "slider";
			return t === "text" ? "input" : "input[" + t + "]";
		}
		if (el.isContentEditable) return "textbox";
		const role = (el.getAttribute("role") || "").toLowerCase();
		if (["button", "link", "textbox", "searchbox", "combobox", "listbox", "option", "checkbox", "radio", "switch", "tab", "menuitem", "menuitemcheckbox", "menuitemradio", "slider", "spinbutton", "treeitem"].includes(role)) {
			return role;
		}
		if (el.hasAttribute("onclick")) return "button";
		const ti = el.getAttribute("tabindex");
		if (ti !== null && parseInt(ti, 10) >= 0 && tag !== "body" && tag !== "iframe") {
			const st = win.getComputedStyle(el);
			if (st && st.cursor === "pointer") return "button";
		}
		return "";
	};

	const formatHref = (el) => {
		const raw = (el.getAttribute("href") || "").trim();
		if (!raw || raw === "#" || raw.toLowerCase().startsWith("javascript:")) return "";
		try {
			const u = new URL(raw, el.ownerDocument.baseURI);
			if (u.origin === origin) {
				return clip(u.pathname + u.search + u.hash, 140);
			}
			return clip(u.href, 160);
		} catch (_) {
			return clip(raw, 140);
		}
	};

	const formatInteractive = (el, role, doc, frames) => {
		const id = "e" + (nextRef++);
		refs.set(id, { el, frames });
		const name = accName(el, doc);
		const tag = el.tagName.toLowerCase();
		let out = "[" + id + "] " + role;
		if (name) out += " " + JSON.stringify(name);

		if (role === "link") {
			const href = formatHref(el);
			if (href) out += " -> " + href;
		} else if (role === "checkbox" || role === "radio" || role === "switch") {
			const checked = el.checked || el.getAttribute("aria-checked") === "true";
			out += checked ? " [checked]" : " [unchecked]";
		} else if (tag === "select") {
			const opts = Array.from(el.options || []);
			const sel = opts.find(o => o.selected);
			if (sel) out += " value=" + JSON.stringify(clean(sel.text || sel.value));
			if (opts.length > 0) {
				const preview = opts.slice(0, 12).map(o => clean(o.text || o.value));
				let optStr = preview.map(x => JSON.stringify(x)).join(", ");
				if (opts.length > 12) optStr += ", +" + (opts.length - 12) + " more";
				out += " options=[" + optStr + "]";
			}
		} else if (tag === "input" || tag === "textarea" || el.isContentEditable) {
			const t = (el.type || "").toLowerCase();
			if (t === "file") {
				if (el.files && el.files.length > 0) {
					out += " files=" + JSON.stringify(Array.from(el.files).map(f => f.name).join(", "));
				}
			} else {
				const val = el.isContentEditable ? clean(el.innerText) : (el.value || "");
				if (val) {
					if (t === "password") {
						out += " value=\"(filled, " + val.length + " chars)\"";
					} else {
						out += " value=" + JSON.stringify(clip(val, 120));
					}
				}
				const ph = clean(el.getAttribute("placeholder"));
				if (!val && ph && ph !== name) {
					out += " placeholder=" + JSON.stringify(clip(ph, 80));
				}
			}
		}

		if (el.disabled || el.getAttribute("aria-disabled") === "true") out += " [disabled]";
		if (el.required) out += " [required]";
		if (el.getAttribute("aria-selected") === "true") out += " [selected]";
		if (el.getAttribute("aria-pressed") === "true") out += " [pressed]";
		const exp = el.getAttribute("aria-expanded");
		if (exp === "true") out += " [expanded]";
		else if (exp === "false") out += " [collapsed]";
		else if (tag === "summary" && el.parentElement && el.parentElement.tagName.toLowerCase() === "details") {
			out += el.parentElement.open ? " [expanded]" : " [collapsed]";
		}
		return out;
	};

	const blockTags = new Set(["address","article","aside","blockquote","dd","details","dialog","div","dl","dt","fieldset","figcaption","figure","footer","form","h1","h2","h3","h4","h5","h6","header","hr","li","main","nav","ol","p","pre","section","table","tbody","thead","tfoot","tr","ul"]);
	let curLine = "";
	const flush = () => {
		const s = clean(curLine);
		if (s) lines.push(s);
		curLine = "";
	};
	const appendInline = (s) => {
		if (!s) return;
		if (curLine && !curLine.endsWith(" ")) curLine += " ";
		curLine += s;
	};

	const walkChildren = (parent, doc, win, frames, depth) => {
		const children = parent.childNodes || [];
		for (let i = 0; i < children.length; i++) {
			walk(children[i], doc, win, frames, depth);
		}
	};

	const walk = (node, doc, win, frames, depth) => {
		if (!node || depth > 40) return;
		if (node.nodeType === 3) {
			const txt = clean(node.nodeValue);
			if (txt) appendInline(txt);
			return;
		}
		if (node.nodeType !== 1) return;
		const el = node;
		if (isHiddenNode(el, win)) return;
		const tag = el.tagName.toLowerCase();

		if (tag === "br") { flush(); return; }
		if (tag === "hr") { flush(); lines.push("---"); return; }

		if (tag === "svg") {
			const lbl = clean(el.getAttribute("aria-label"));
			if (lbl) appendInline("[icon: " + clip(lbl, 60) + "]");
			return;
		}
		if (tag === "img") {
			const alt = clean(el.getAttribute("alt"));
			if (alt) appendInline("[img: " + clip(alt, 80) + "]");
			return;
		}

		if (tag === "iframe") {
			flush();
			if (frames.length < 3) {
				try {
					const idoc = el.contentDocument;
					const iwin = el.contentWindow;
					if (idoc && idoc.body && iwin) {
						lines.push("--- iframe ---");
						walkChildren(idoc.body, idoc, iwin, frames.concat(el), depth + 1);
						flush();
						lines.push("--- /iframe ---");
						return;
					}
				} catch (_) {}
			}
			const src = clean(el.getAttribute("src") || el.getAttribute("title"));
			lines.push("[iframe" + (src ? ": " + clip(src, 120) : "") + "]");
			return;
		}

		// Table row: render cells separated by " | " on a single compact line.
		if (tag === "tr") {
			flush();
			const cells = Array.from(el.children).filter(c => {
				const ct = c.tagName.toLowerCase();
				return (ct === "td" || ct === "th") && !isHiddenNode(c, win);
			});
			const cellTexts = [];
			for (const c of cells) {
				const saved = curLine;
				curLine = "";
				walkChildren(c, doc, win, frames, depth + 1);
				cellTexts.push(clean(curLine));
				curLine = saved;
			}
			const row = cellTexts.filter(Boolean).join(" | ");
			if (row) lines.push(row);
			return;
		}

		// Closed <details>: only emit its <summary>.
		if (tag === "details" && !el.open) {
			flush();
			const summary = Array.from(el.children).find(c => c.tagName.toLowerCase() === "summary");
			if (summary) walk(summary, doc, win, frames, depth + 1);
			flush();
			return;
		}

		const role = interactiveRole(el, win);
		if (role && hasBox(el)) {
			// Leaf interactive widgets: emit ref directly without duplicating inner text.
			const isLeaf = tag === "a" || tag === "button" || tag === "input" || tag === "textarea" || tag === "select" || tag === "summary" || el.isContentEditable || !el.querySelector("a[href], button, input, select, textarea");
			if (isLeaf) {
				appendInline(formatInteractive(el, role, doc, frames));
				return;
			}
			// Container with interactive children: emit container ref, then walk children.
			flush();
			lines.push(formatInteractive(el, role, doc, frames));
			walkChildren(el, doc, win, frames, depth + 1);
			flush();
			return;
		}

		// Wrapping <label> containing a single checkbox/radio: emit the control directly
		// so the label text is not repeated twice.
		if (tag === "label") {
			const ctl = el.control;
			if (ctl && el.contains(ctl)) {
				const ct = (ctl.type || "").toLowerCase();
				if (ct === "checkbox" || ct === "radio") {
					const r = interactiveRole(ctl, win);
					if (r && hasBox(ctl)) {
						appendInline(formatInteractive(ctl, r, doc, frames));
						return;
					}
				}
			}
		}

		const isBlock = blockTags.has(tag);
		if (isBlock) flush();

		if (/^h[1-6]$/.test(tag)) {
			const lvl = parseInt(tag[1], 10);
			curLine = "#".repeat(lvl) + " ";
		} else if (tag === "li") {
			curLine = "- ";
		}

		if (el.shadowRoot) {
			walkChildren(el.shadowRoot, doc, win, frames, depth + 1);
		}
		walkChildren(el, doc, win, frames, depth + 1);

		if (isBlock) flush();
	};

	if (document.body) {
		walkChildren(document.body, document, window, [], 0);
		flush();
	}

	const de = document.documentElement;
	const scrollH = Math.max(de ? de.scrollHeight : 0, document.body ? document.body.scrollHeight : 0);
	return {
		url: location.href,
		title: document.title || "",
		scrollY: Math.round(window.scrollY || 0),
		scrollMax: Math.max(0, Math.round(scrollH - window.innerHeight)),
		viewW: window.innerWidth,
		viewH: window.innerHeight,
		lines
	};
})()`

// resolveElementJS resolves an eN ref or CSS selector (piercing Shadow DOM and same-origin iframes),
// optionally scrolls it into view, waits one animation frame, and returns top-level viewport coordinates.
const resolveElementJS = `(async () => {
	const ref = %s;
	const isRef = %t;
	const doScroll = %t;
	const clean = (s) => (s || "").replace(/\s+/g, " ").trim().slice(0, 80);

	const queryDeep = (root, sel, frames) => {
		let found = root.querySelector(sel);
		if (found) return { el: found, frames };
		const all = root.querySelectorAll("*");
		for (const node of all) {
			if (node.shadowRoot) {
				const r = queryDeep(node.shadowRoot, sel, frames);
				if (r) return r;
			}
			if (node.tagName === "IFRAME" && frames.length < 3) {
				try {
					if (node.contentDocument) {
						const r = queryDeep(node.contentDocument, sel, frames.concat(node));
						if (r) return r;
					}
				} catch (_) {}
			}
		}
		return null;
	};

	let entry = null;
	if (isRef) {
		const map = window.__rlaRefs;
		if (!map || !map.has(ref)) {
			return { ok: false, errKind: "missing", err: "unknown element ref \"" + ref + "\"; run snapshot to see available refs" };
		}
		entry = map.get(ref);
		if (!entry.el || !entry.el.isConnected) {
			return { ok: false, errKind: "stale", err: "element ref \"" + ref + "\" is stale (removed from page); run snapshot again" };
		}
	} else {
		try {
			entry = queryDeep(document, ref, []);
		} catch (e) {
			return { ok: false, errKind: "syntax", err: "invalid CSS selector \"" + ref + "\": " + e.message };
		}
		if (!entry) {
			return { ok: false, errKind: "missing", err: "element not found for selector \"" + ref + "\"" };
		}
	}

	const el = entry.el;
	const frames = entry.frames || [];
	if (doScroll && el.scrollIntoView) {
		el.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
		await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
	}
	const rect = el.getBoundingClientRect();
	let ox = 0, oy = 0;
	for (const f of frames) {
		const fr = f.getBoundingClientRect();
		const st = f.ownerDocument.defaultView.getComputedStyle(f);
		ox += fr.left + (parseFloat(st.borderLeftWidth) || 0) + (parseFloat(st.paddingLeft) || 0);
		oy += fr.top + (parseFloat(st.borderTopWidth) || 0) + (parseFloat(st.paddingTop) || 0);
	}
	const tag = el.tagName.toLowerCase();
	const inputType = tag === "input" ? (el.type || "text").toLowerCase() : "";
	const editable = (tag === "input" && !["button","submit","reset","checkbox","radio","file","image"].includes(inputType)) || tag === "textarea" || !!el.isContentEditable;
	const focusable = editable || el.tabIndex >= 0 || ["a","button","select"].includes(tag);
	const label = clean(el.getAttribute("aria-label") || el.innerText || el.getAttribute("placeholder") || el.value || el.getAttribute("name"));
	const value = el.isContentEditable ? (el.innerText || "") : (typeof el.value === "string" ? el.value : "");
	return {
		ok: true,
		x: ox + rect.left + rect.width / 2,
		y: oy + rect.top + rect.height / 2,
		w: rect.width,
		h: rect.height,
		tag,
		inputType,
		label,
		editable,
		focusable,
		value
	};
})()`

const findElementHelperJS = `
const findEl = (ref, isRef) => {
	if (isRef) {
		const map = window.__rlaRefs;
		if (!map || !map.has(ref)) return null;
		const e = map.get(ref);
		return e && e.el && e.el.isConnected ? e.el : null;
	}
	const q = (root, depth) => {
		const f = root.querySelector(ref);
		if (f) return f;
		for (const n of root.querySelectorAll("*")) {
			if (n.shadowRoot) { const r = q(n.shadowRoot, depth); if (r) return r; }
			if (n.tagName === "IFRAME" && depth < 3) {
				try { if (n.contentDocument) { const r = q(n.contentDocument, depth + 1); if (r) return r; } } catch (_) {}
			}
		}
		return null;
	};
	return q(document, 0);
};`

const findElementObjectJS = `(() => {` + findElementHelperJS + `
	return findEl(%s, %t);
})()`

const focusAndSelectAllJS = `(() => {` + findElementHelperJS + `
	const el = findEl(%s, %t);
	if (!el) return false;
	if (el.focus) el.focus();
	if (typeof el.select === "function") {
		el.select();
	} else if (el.isContentEditable) {
		const doc = el.ownerDocument;
		const sel = doc.getSelection();
		const range = doc.createRange();
		range.selectNodeContents(el);
		sel.removeAllRanges();
		sel.addRange(range);
	}
	return true;
})()`

const setNativeValueJS = `(() => {` + findElementHelperJS + `
	const el = findEl(%s, %t);
	if (!el) return false;
	const val = %s;
	const proto = el.tagName === "TEXTAREA" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
	const desc = Object.getOwnPropertyDescriptor(proto, "value");
	if (desc && desc.set) desc.set.call(el, val);
	else el.value = val;
	el.dispatchEvent(new Event("input", { bubbles: true }));
	el.dispatchEvent(new Event("change", { bubbles: true }));
	return true;
})()`

const readElemValueJS = `(() => {` + findElementHelperJS + `
	const el = findEl(%s, %t);
	if (!el) return "";
	return el.isContentEditable ? (el.innerText || "") : (typeof el.value === "string" ? el.value : "");
})()`

const selectOptionJS = `(() => {` + findElementHelperJS + `
	const ref = %s;
	const isRef = %t;
	const choice = %s;
	const el = findEl(ref, isRef);
	if (!el) return { ok: false, err: "element \"" + ref + "\" not found; run snapshot to see available refs" };
	if (el.tagName.toLowerCase() !== "select") {
		return { ok: false, err: "element \"" + ref + "\" is <" + el.tagName.toLowerCase() + ">, not <select>" };
	}
	const opts = Array.from(el.options || []);
	const clean = (s) => (s || "").replace(/\s+/g, " ").trim();
	const want = clean(choice);
	const wantLow = want.toLowerCase();
	let match = opts.find(o => o.value === choice || clean(o.text) === want);
	if (!match) match = opts.find(o => o.value.toLowerCase() === wantLow || clean(o.text).toLowerCase() === wantLow);
	if (!match) {
		const avail = opts.slice(0, 20).map(o => clean(o.text) || o.value);
		return { ok: false, err: "option " + JSON.stringify(choice) + " not found in " + ref + "; available: " + JSON.stringify(avail) };
	}
	el.value = match.value;
	match.selected = true;
	el.dispatchEvent(new Event("input", { bubbles: true }));
	el.dispatchEvent(new Event("change", { bubbles: true }));
	const label = clean(el.getAttribute("aria-label") || (el.labels && el.labels[0] ? el.labels[0].textContent : "") || el.name);
	return { ok: true, label, chosen: clean(match.text) || match.value };
})()`

const scrollJS = `(() => {` + findElementHelperJS + `
	const ref = %s;
	const isRef = %t;
	const dir = %s;
	let target = null;
	if (ref) {
		target = findEl(ref, isRef);
		if (!target) return "ERR:element \"" + ref + "\" not found; run snapshot to see available refs";
	}
	const isWindow = !target;
	const vh = isWindow ? window.innerHeight : target.clientHeight;
	const step = Math.max(100, Math.round(vh * 0.8));
	const scrollToY = (y) => isWindow ? window.scrollTo(0, y) : (target.scrollTop = y);
	const scrollByY = (dy) => isWindow ? window.scrollBy(0, dy) : (target.scrollTop += dy);
	const maxY = () => isWindow ? Math.max(0, document.documentElement.scrollHeight - window.innerHeight) : Math.max(0, target.scrollHeight - target.clientHeight);
	const curY = () => Math.round(isWindow ? window.scrollY : target.scrollTop);

	if (dir === "down") scrollByY(step);
	else if (dir === "up") scrollByY(-step);
	else if (dir === "top") scrollToY(0);
	else if (dir === "bottom") scrollToY(maxY());
	else if (/^-?\d+$/.test(dir)) scrollByY(parseInt(dir, 10));
	else return "ERR:unknown scroll direction \"" + dir + "\"; use down, up, top, bottom, or pixel delta";
	return "Scrolled " + dir + " (position " + curY() + "/" + Math.round(maxY()) + "px)";
})()`

const waitTextJS = `(() => {
	const needle = %s.toLowerCase();
	const body = document.body ? document.body.innerText : "";
	return body.toLowerCase().includes(needle);
})()`
