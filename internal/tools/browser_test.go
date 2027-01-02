package tools

import (
	"context"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func findRef(t *testing.T, snapshot, substr string) string {
	t.Helper()
	re := regexp.MustCompile(`\[(e\d+)\] ` + regexp.QuoteMeta(substr))
	if m := re.FindStringSubmatch(snapshot); len(m) == 2 {
		return m[1]
	}
	t.Fatalf("could not find ref matching %q in snapshot:\n%s", substr, snapshot)
	return ""
}

func TestBrowserEndToEndWorkflows(t *testing.T) {
	if _, err := exec.LookPath("chromium"); err != nil {
		t.Skip("chromium unavailable")
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<!doctype html><html><head><title>Home App</title></head><body>
				<h1>Control Panel</h1>
				<form id="f" onsubmit="event.preventDefault(); document.getElementById('out').textContent='Submitted: ' + document.getElementById('name').value + ' / ' + document.getElementById('role').value + ' / ' + document.getElementById('agree').checked;">
					<label for="name">Name</label><input id="name" type="text" placeholder="Your name">
					<label for="role">Role</label>
					<select id="role">
						<option value="user">User</option>
						<option value="admin">Admin</option>
					</select>
					<label><input id="agree" type="checkbox"> Agree terms</label>
					<button type="submit">Save</button>
				</form>
				<div id="out"></div>
				<a href="/page2">Go Page 2</a>
				<button id="alertBtn" onclick="alert('Hello Alert')">Trigger Alert</button>
				<button id="promptBtn" onclick="document.getElementById('out').textContent='Prompt:' + prompt('Code?')">Trigger Prompt</button>
				<button id="popupBtn" onclick="window.open('/popup', '_blank')">Open Popup</button>
				<input id="fileIn" type="file" onchange="document.getElementById('out').textContent='File:' + this.files[0].name">
				<iframe src="/frame" style="width:400px;height:120px"></iframe>
			</body></html>`)
		case "/frame":
			fmt.Fprint(w, `<!doctype html><html><body><p>Inside Iframe</p><button onclick="this.textContent='Frame Clicked'">Click Frame</button></body></html>`)
		case "/page2":
			fmt.Fprint(w, `<!doctype html><html><head><title>Page Two</title></head><body><h1>Second Page</h1><a href="/">Back Home</a></body></html>`)
		case "/popup":
			fmt.Fprint(w, `<!doctype html><html><head><title>Popup Tab</title></head><body><p>Popup Content</p></body></html>`)
		case "/spa":
			fmt.Fprint(w, `<!doctype html><html><head><title>SPA</title></head><body><div id="app">Loading...</div><script>
				setTimeout(() => { document.getElementById('app').innerHTML = '<h2>Hydrated SPA</h2><p>Ready data 42</p>'; }, 350);
			</script></body></html>`)
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<!doctype html><html><head><title>Not Found</title></head><body>Missing page</body></html>`)
		case "/long":
			fmt.Fprint(w, `<!doctype html><html><head><title>Long UTF8</title></head><body>`)
			for i := 0; i < 600; i++ {
				fmt.Fprintf(w, `<p>段落編號 %04d 測試中文與🎉表情符號內容</p>`, i)
			}
			fmt.Fprint(w, `</body></html>`)
		}
	}))
	defer srv.Close()

	b := newBrowserState()
	defer b.close()
	outDir := t.TempDir()

	// 1. Open home page (canceling first call ctx must not kill browser).
	firstCtx, firstCancel := context.WithCancel(context.Background())
	snap, err := b.do(firstCtx, browserInput{Action: "open", URL: srv.URL + "/"}, outDir)
	firstCancel()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, want := range []string{"URL: " + srv.URL + "/", "Title: Home App", "Status: 200", "# Control Panel", "-> /page2", "Inside Iframe"} {
		if !strings.Contains(snap, want) {
			t.Fatalf("open snapshot missing %q:\n%s", want, snap)
		}
	}

	// 2. Form fill using refs: type (verify readback), select, checkbox click, submit click.
	nameRef := findRef(t, snap, `input "Name"`)
	roleRef := findRef(t, snap, `select "Role"`)
	agreeRef := findRef(t, snap, `checkbox "Agree terms"`)
	saveRef := findRef(t, snap, `button "Save"`)

	typed, err := b.do(context.Background(), browserInput{Action: "type", Ref: nameRef, Text: "Alice"}, outDir)
	if err != nil || !strings.Contains(typed, `"Alice"`) {
		t.Fatalf("type = %q, %v", typed, err)
	}
	if _, err := b.do(context.Background(), browserInput{Action: "select", Ref: roleRef, Text: "Admin"}, outDir); err != nil {
		t.Fatalf("select: %v", err)
	}
	if _, err := b.do(context.Background(), browserInput{Action: "click", Ref: agreeRef}, outDir); err != nil {
		t.Fatalf("click checkbox: %v", err)
	}
	afterSubmit, err := b.do(context.Background(), browserInput{Action: "click", Ref: saveRef}, outDir)
	if err != nil || !strings.Contains(afterSubmit, "Submitted: Alice / admin / true") {
		t.Fatalf("submit = %q, %v", afterSubmit, err)
	}
	// Verify snapshot reflects live input value and checked state.
	if !strings.Contains(afterSubmit, `value="Alice"`) || !strings.Contains(afterSubmit, "[checked]") {
		t.Fatalf("snapshot missing live form state:\n%s", afterSubmit)
	}

	// 3. Click inside same-origin iframe using its snapshot ref.
	frameBtn := findRef(t, afterSubmit, `button "Click Frame"`)
	afterFrame, err := b.do(context.Background(), browserInput{Action: "click", Ref: frameBtn}, outDir)
	if err != nil || !strings.Contains(afterFrame, "Frame Clicked") {
		t.Fatalf("iframe click = %q, %v", afterFrame, err)
	}

	// 4. Alert dialog does not deadlock; prompt dialog respects pre-armed answer.
	alertBtn := findRef(t, afterFrame, `button "Trigger Alert"`)
	afterAlert, err := b.do(context.Background(), browserInput{Action: "click", Ref: alertBtn}, outDir)
	if err != nil || !strings.Contains(afterAlert, "Hello Alert") {
		t.Fatalf("alert = %q, %v", afterAlert, err)
	}
	if _, err := b.do(context.Background(), browserInput{Action: "dialog", Text: "accept:XYZ-9"}, outDir); err != nil {
		t.Fatalf("dialog arm: %v", err)
	}
	promptBtn := findRef(t, afterAlert, `button "Trigger Prompt"`)
	afterPrompt, err := b.do(context.Background(), browserInput{Action: "click", Ref: promptBtn}, outDir)
	if err != nil || !strings.Contains(afterPrompt, "Prompt:XYZ-9") {
		t.Fatalf("prompt = %q, %v", afterPrompt, err)
	}

	// 5. File upload.
	uploadFile := filepath.Join(t.TempDir(), "sample.txt")
	if err := os.WriteFile(uploadFile, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	fileRef := findRef(t, afterPrompt, `file`)
	if _, err := b.do(context.Background(), browserInput{Action: "upload", Ref: fileRef, Text: uploadFile}, outDir); err != nil {
		t.Fatalf("upload: %v", err)
	}
	snapUpload, err := b.do(context.Background(), browserInput{Action: "snapshot"}, outDir)
	if err != nil || !strings.Contains(snapUpload, "File:sample.txt") {
		t.Fatalf("upload snapshot = %q, %v", snapUpload, err)
	}

	// 6. Popup tab listing, switching, and closing.
	popupBtn := findRef(t, snapUpload, `button "Open Popup"`)
	if _, err := b.do(context.Background(), browserInput{Action: "click", Ref: popupBtn}, outDir); err != nil {
		t.Fatalf("popup click: %v", err)
	}
	tabsList, err := b.do(context.Background(), browserInput{Action: "tabs"}, outDir)
	if err != nil || !strings.Contains(tabsList, "[1]") {
		t.Fatalf("tabs list = %q, %v", tabsList, err)
	}
	popupSnap, err := b.do(context.Background(), browserInput{Action: "tabs", Ref: "1"}, outDir)
	if err != nil || !strings.Contains(popupSnap, "Popup Content") {
		t.Fatalf("switch tab = %q, %v", popupSnap, err)
	}
	if _, err := b.do(context.Background(), browserInput{Action: "tabs", Ref: "close"}, outDir); err != nil {
		t.Fatalf("close tab: %v", err)
	}

	// 7. Navigation + back/forward + eval + failed open preserves existing page.
	page2Link := findRef(t, snapUpload, `link "Go Page 2"`)
	p2, err := b.do(context.Background(), browserInput{Action: "click", Ref: page2Link}, outDir)
	if err != nil || !strings.Contains(p2, "Second Page") {
		t.Fatalf("page2 = %q, %v", p2, err)
	}
	backSnap, err := b.do(context.Background(), browserInput{Action: "back"}, outDir)
	if err != nil || !strings.Contains(backSnap, "Control Panel") {
		t.Fatalf("back = %q, %v", backSnap, err)
	}
	evalRes, err := b.do(context.Background(), browserInput{Action: "eval", Text: "1 + 2"}, outDir)
	if err != nil || strings.TrimSpace(evalRes) != "3" {
		t.Fatalf("eval = %q, %v", evalRes, err)
	}
	if _, err := b.do(context.Background(), browserInput{Action: "open", URL: "http://127.0.0.1:1/unreachable"}, outDir); err == nil {
		t.Fatalf("expected error on unreachable URL")
	}
	stillAlive, err := b.do(context.Background(), browserInput{Action: "snapshot"}, outDir)
	if err != nil || !strings.Contains(stillAlive, "Control Panel") {
		t.Fatalf("previous page lost after failed open: %q, %v", stillAlive, err)
	}

	// 8. Instant error on unknown ref (never hangs 30s).
	if _, err := b.do(context.Background(), browserInput{Action: "click", Ref: "e9999"}, outDir); err == nil || !strings.Contains(err.Error(), "unknown element ref") {
		t.Fatalf("unknown ref err = %v", err)
	}

	// 9. SPA settle + 404 status reporting.
	spaSnap, err := b.do(context.Background(), browserInput{Action: "open", URL: srv.URL + "/spa"}, outDir)
	if err != nil || !strings.Contains(spaSnap, "Ready data 42") {
		t.Fatalf("spa did not settle:\n%s, err=%v", spaSnap, err)
	}
	missingSnap, err := b.do(context.Background(), browserInput{Action: "open", URL: srv.URL + "/missing"}, outDir)
	if err != nil || !strings.Contains(missingSnap, "Status: 404") {
		t.Fatalf("404 status missing:\n%s, err=%v", missingSnap, err)
	}

	// 10. Long UTF-8 page: bounded under 32KB, valid UTF-8, offset pagination works.
	longSnap, err := b.do(context.Background(), browserInput{Action: "open", URL: srv.URL + "/long"}, outDir)
	if err != nil {
		t.Fatalf("open long: %v", err)
	}
	if len(longSnap) > maxSnapshotBytes+256 || !utf8.ValidString(longSnap) || !strings.Contains(longSnap, "snapshot truncated") {
		t.Fatalf("long snapshot invalid: len=%d validUTF8=%v", len(longSnap), utf8.ValidString(longSnap))
	}
	page2Long, err := b.do(context.Background(), browserInput{Action: "snapshot", Offset: 400}, outDir)
	if err != nil || !strings.Contains(page2Long, "段落編號 0400") || !utf8.ValidString(page2Long) {
		t.Fatalf("paginated snapshot failed: %v", err)
	}

	// 11. Screenshot saves valid 1280x800 PNG and returns image bytes.
	shotRes, err := b.doResult(context.Background(), browserInput{Action: "screenshot"}, outDir)
	if err != nil || len(shotRes.image) == 0 || shotRes.mediaType != "image/png" {
		t.Fatalf("screenshot result invalid: text=%q len=%d type=%q err=%v", shotRes.text, len(shotRes.image), shotRes.mediaType, err)
	}
	path := strings.TrimPrefix(shotRes.text, "Screenshot saved to ")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := png.DecodeConfig(f)
	if err != nil {
		t.Fatalf("invalid screenshot: %v", err)
	}
	if cfg.Width != browserViewportW || cfg.Height != browserViewportH {
		t.Fatalf("viewport = %dx%d, want %dx%d", cfg.Width, cfg.Height, browserViewportW, browserViewportH)
	}
}

func TestBrowserRequiresOpenPage(t *testing.T) {
	b := newBrowserState()
	_, err := b.do(context.Background(), browserInput{Action: "screenshot"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "open a URL first") {
		t.Fatalf("error = %v", err)
	}
}
