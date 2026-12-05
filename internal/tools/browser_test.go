package tools

import (
	"context"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestBrowserSessionSurvivesActionsAndScreenshots(t *testing.T) {
	if _, err := exec.LookPath("chromium"); err != nil {
		t.Skip("chromium unavailable")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body>browser session test</body></html>"))
	}))
	defer srv.Close()
	b := newBrowserState()
	defer b.close()
	ctx, cancel := context.WithCancel(context.Background())
	if err := b.start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel() // A completed operation must not terminate the session browser.
	if _, err := chromedp.Run(b.ctx, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatal(err)
	}
	b.hasPage = true
	for i := 0; i < 2; i++ {
		text, err := b.do(context.Background(), browserInput{Action: "snapshot"}, t.TempDir())
		if err != nil || !strings.Contains(text, "browser session test") {
			t.Fatalf("snapshot %d = %q, %v", i, text, err)
		}
	}
	result, err := b.do(context.Background(), browserInput{Action: "screenshot"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(result, "Screenshot saved to ")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = png.DecodeConfig(f); err != nil {
		t.Fatalf("invalid screenshot: %v", err)
	}
}

func TestBrowserRequiresOpenPage(t *testing.T) {
	b := newBrowserState()
	_, err := b.do(context.Background(), browserInput{Action: "screenshot"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "open a URL first") {
		t.Fatalf("error = %v", err)
	}
}
