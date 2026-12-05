package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/html"
	"really-light-agent/internal/session"
)

const maxWebBytes = 512 * 1024

type fetchInput struct {
	URL string `json:"url"`
}
type searchInput struct {
	Query      string `json:"query"`
	NumResults int    `json:"num_results,omitempty"`
}
type browserInput struct {
	Action string `json:"action"`
	URL    string `json:"url,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Text   string `json:"text,omitempty"`
}

func webTools(req session.Request, browser *browserState, adapter SearchAdapter, outputRoot string) []fantasy.AgentTool {
	authorize := func(ctx context.Context, what string) error {
		if req.Authorize == nil {
			return fmt.Errorf("authorization required")
		}
		ok, e := req.Authorize(ctx, "web", what)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("permission denied")
		}
		return nil
	}
	fetch := fantasy.NewAgentTool("web_fetch", "Fetch a public HTTP(S) page with bounded output", func(ctx context.Context, in fetchInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		if e := authorize(ctx, "Fetch external URL "+in.URL); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		b, e := fetchURL(ctx, in.URL)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		return fantasy.NewTextResponse(b), nil
	})
	search := fantasy.NewAgentTool("web_search", "Search the web for current information", func(ctx context.Context, in searchInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		if e := authorize(ctx, "Search the web for "+in.Query); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		var b string
		var e error
		if adapter != nil {
			b, e = adapter(ctx, in.Query, in.NumResults)
		} else {
			b, e = searchWeb(ctx, in)
		}
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		if len(b) > maxReadBytes {
			b = strings.ToValidUTF8(b[:maxReadBytes], "?") + "\n[search output truncated]"
		}
		return fantasy.NewTextResponse(b), nil
	})
	btool := fantasy.NewAgentTool("browser", "Use a browser: open a URL, snapshot page text, screenshot to a PNG file, click or type. Open a page before other actions; screenshot returns a file path, not an image the model can see.", func(ctx context.Context, in browserInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		if e := authorize(ctx, "Browser "+in.Action+" "+in.URL+" "+in.Ref); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		out, e := browser.do(ctx, in, outputRoot)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		return fantasy.NewTextResponse(out), nil
	})
	return []fantasy.AgentTool{fetch, search, btool}
}

func fetchURL(ctx context.Context, raw string) (string, error) {
	u, e := safeURL(raw)
	if e != nil {
		return "", e
	}
	c := &http.Client{Timeout: 20 * time.Second}
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > 8 {
			return fmt.Errorf("too many redirects")
		}
		if _, e := safeURL(r.URL.String()); e != nil {
			return e
		}
		r.Header.Del("Authorization")
		r.Header.Del("Cookie")
		r.Header.Del("Proxy-Authorization")
		return nil
	}
	r, e := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if e != nil {
		return "", e
	}
	r.Header.Set("User-Agent", "really-light-agent/1")
	resp, e := c.Do(r)
	if e != nil {
		return "", e
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("http status %s", resp.Status)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, maxWebBytes+1))
	if e != nil {
		return "", e
	}
	if len(b) > maxWebBytes {
		b = b[:maxWebBytes]
		b = append(b, '\n')
		b = append(b, []byte("[truncated]")...)
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return readableHTML(b), nil
	}
	return string(b), nil
}

func readableHTML(b []byte) string {
	doc, e := html.Parse(bytes.NewReader(b))
	if e != nil {
		return string(b)
	}
	var out strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style" || n.Data == "noscript") {
			return
		}
		if n.Type == html.TextNode {
			v := strings.TrimSpace(n.Data)
			if v != "" {
				if out.Len() > 0 {
					out.WriteByte(' ')
				}
				out.WriteString(v)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	s := out.String()
	if len(s) > maxWebBytes {
		return s[:maxWebBytes] + "\n[truncated]"
	}
	return s
}

func searchWeb(ctx context.Context, in searchInput) (string, error) {
	if in.Query == "" {
		return "", fmt.Errorf("empty query")
	}
	n := in.NumResults
	if n <= 0 || n > 20 {
		n = 8
	}
	if key := os.Getenv("EXA_API_KEY"); key != "" {
		body, _ := json.Marshal(map[string]any{"query": in.Query, "numResults": n})
		r, e := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.exa.ai/search", bytes.NewReader(body))
		if e != nil {
			return "", e
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("x-api-key", key)
		resp, e := apiClient("https://api.exa.ai").Do(r)
		if e != nil {
			return "", e
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebBytes))
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("exa status %s", resp.Status)
		}
		return string(b), nil
	}
	if key := os.Getenv("TINYFISH_API_KEY"); key != "" {
		u := "https://api.search.tinyfish.ai"
		q := url.Values{"query": {in.Query}}
		r, e := http.NewRequestWithContext(ctx, http.MethodGet, u+"?"+q.Encode(), nil)
		if e != nil {
			return "", e
		}
		r.Header.Set("X-Api-Key", key)
		resp, e := apiClient("https://api.search.tinyfish.ai").Do(r)
		if e != nil {
			return "", e
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebBytes))
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("tinyfish status %s", resp.Status)
		}
		return string(b), nil
	}
	return searchExaMCP(ctx, "https://mcp.exa.ai/mcp", in.Query, n)
}

// searchExaMCP uses the same public Exa MCP tool as OpenCode, without
// retaining a network connection when the search is finished.
func searchExaMCP(ctx context.Context, endpoint, query string, count int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	transport := &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: apiClient(endpoint), DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: maxWebBytes}
	client := mcp.NewClient(&mcp.Implementation{Name: "really-light-agent", Version: "0.1"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return "", fmt.Errorf("Exa search connection: %w", err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "web_search_exa", Arguments: map[string]any{"query": query, "numResults": count}})
	if err != nil {
		return "", fmt.Errorf("Exa search: %w", err)
	}
	var output strings.Builder
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			if output.Len() > 0 {
				output.WriteByte('\n')
			}
			output.WriteString(text.Text)
		}
	}
	text := strings.TrimSpace(output.String())
	if result.IsError {
		if len(text) > 512 {
			text = text[:512]
		}
		return "", fmt.Errorf("Exa search failed: %s", text)
	}
	if text == "" {
		return "", fmt.Errorf("Exa search returned no text results")
	}
	return text, nil
}

func customSearchAdapter(endpoint, key string) SearchAdapter {
	return func(ctx context.Context, q string, n int) (string, error) {
		u, e := url.Parse(endpoint)
		if e != nil || u.Hostname() == "" || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname()))) {
			return "", fmt.Errorf("custom search URL must use HTTPS or loopback HTTP")
		}
		if n <= 0 || n > 20 {
			n = 8
		}
		body, _ := json.Marshal(map[string]any{"query": q, "num_results": n})
		r, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if e != nil {
			return "", e
		}
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.Header.Set("X-Api-Key", key)
		}
		resp, e := apiClient(u.Scheme + "://" + u.Host).Do(r)
		if e != nil {
			return "", e
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("custom search status %s", resp.Status)
		}
		b, e := io.ReadAll(io.LimitReader(resp.Body, maxWebBytes))
		return string(b), e
	}
}

func apiClient(origin string) *http.Client {
	base, _ := url.Parse(origin)
	return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return fmt.Errorf("too many redirects")
		}
		if r.URL.Scheme != base.Scheme || r.URL.Host != base.Host {
			return fmt.Errorf("search redirect changed origin")
		}
		return nil
	}}
}

func safeURL(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return "", fmt.Errorf("only public http(s) URLs are allowed")
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return "", fmt.Errorf("private destination blocked")
	}
	ips, e := net.LookupIP(h)
	if e != nil {
		return "", fmt.Errorf("cannot resolve destination: %w", e)
	}
	for _, ip := range ips {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return "", fmt.Errorf("private destination blocked")
		}
	}
	return u.String(), nil
}

type browserState struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	owned   bool
	attach  string
	headed  bool
	ready   bool
	hasPage bool
}

func newBrowserState() *browserState {
	return &browserState{attach: os.Getenv("RLA_BROWSER_ATTACH"), headed: os.Getenv("RLA_BROWSER_HEADED") == "1"}
}
func (b *browserState) do(ctx context.Context, in browserInput, outputRoot string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	action := strings.ToLower(in.Action)
	switch action {
	case "open", "navigate":
		if in.URL == "" {
			return "", fmt.Errorf("url required")
		}
		if _, err := safeURL(in.URL); err != nil {
			return "", err
		}
	case "snapshot", "screenshot", "click", "type":
		if !b.hasPage {
			return "", fmt.Errorf("no browser page is open; open a URL first (pages are not retained after a backend restart)")
		}
	default:
		return "", fmt.Errorf("unknown browser action %q; use open, snapshot, screenshot, click, or type", in.Action)
	}
	if err := b.start(ctx); err != nil {
		return "", err
	}
	callCtx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	actionCtx, actionCancel := context.WithTimeout(callCtx, 30*time.Second)
	defer actionCancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch action {
	case "open", "navigate":
		b.hasPage = false
		if _, e := chromedp.Run(actionCtx, chromedp.Navigate(in.URL)); e != nil {
			return "", e
		}
		if _, e := chromedp.Run(actionCtx, chromedp.WaitReady("body")); e != nil {
			return "", e
		}
		b.hasPage = true
		text, e := chromedp.Run(actionCtx, chromedp.Text("body"))
		return trimBrowser(text), e
	case "snapshot":
		text, e := chromedp.Run(actionCtx, chromedp.Text("body"))
		return trimBrowser(text), e
	case "screenshot":
		if outputRoot == "" {
			return "", fmt.Errorf("screenshot output directory unavailable")
		}
		png, e := chromedp.Run(actionCtx, chromedp.CaptureScreenshot())
		if e != nil {
			return "", e
		}
		if e = os.MkdirAll(outputRoot, 0700); e != nil {
			return "", e
		}
		f, e := os.CreateTemp(outputRoot, "screenshot-*.png")
		if e != nil {
			return "", e
		}
		path := f.Name()
		_, e = f.Write(png)
		if closeErr := f.Close(); e == nil {
			e = closeErr
		}
		if e != nil {
			_ = os.Remove(path)
			return "", e
		}
		return "Screenshot saved to " + path, nil
	case "click":
		if in.Ref == "" {
			return "", fmt.Errorf("ref required")
		}
		_, e := chromedp.Run(actionCtx, chromedp.Click(in.Ref))
		return "clicked", e
	case "type":
		if in.Ref == "" {
			return "", fmt.Errorf("ref required")
		}
		_, e := chromedp.Run(actionCtx, chromedp.SendKeys(in.Ref, in.Text))
		return "typed", e
	}
	return "", fmt.Errorf("unknown browser action")
}

// start binds Chromium to the session context, not a per-action timeout.
// Canceling the first Run's context otherwise also kills the browser.
func (b *browserState) start(ctx context.Context) error {
	if b.ctx == nil {
		if b.attach != "" {
			u, e := url.Parse(b.attach)
			if e != nil || u.Scheme != "ws" || !isLoopback(u.Hostname()) || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/devtools/browser/") {
				return fmt.Errorf("RLA_BROWSER_ATTACH must be a direct ws://loopback/devtools/browser endpoint without credentials or query")
			}
			allocCtx, allocCancel := remote.NewAllocator(context.Background(), b.attach)
			c, tabCancel := chromedp.NewContext(allocCtx)
			b.ctx = c
			b.cancel = func() { tabCancel(); allocCancel() }
			b.owned = true
		} else {
			parent := context.Background()
			var allocCancel context.CancelFunc
			if b.headed {
				parent, allocCancel = chromedp.NewExecAllocator(parent, chromedp.Flag("headless", false))
			} else {
				allocCancel = func() {}
			}
			c, tabCancel := chromedp.NewContext(parent)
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
		b.ctx, b.cancel = nil, nil
		if err != nil {
			return fmt.Errorf("start browser: %w", err)
		}
		return fmt.Errorf("start browser: canceled or timed out")
	}
	b.ready = true
	return nil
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
	b.ctx = nil
	b.cancel = nil
	b.ready = false
	b.hasPage = false
	b.mu.Unlock()
}
func trimBrowser(s string) string {
	if len(s) > maxWebBytes {
		return s[:maxWebBytes] + "\n[truncated]"
	}
	return s
}
