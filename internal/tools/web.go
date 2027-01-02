package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/html"
	"really-light-agent/internal/session"
)

const maxWebBytes = 512 * 1024

type fetchInput struct {
	URL string `json:"url" description:"Target URL"`
}
type searchInput struct {
	Query      string `json:"query" description:"Search query"`
	NumResults int    `json:"num_results,omitempty" description:"Number of results"`
}
type browserInput struct {
	Action string `json:"action" description:"open|snapshot|click|type|select|press|scroll|wait|eval|screenshot|back|forward|reload|tabs|dialog|upload"`
	URL    string `json:"url,omitempty" description:"URL for open"`
	Ref    string `json:"ref,omitempty" description:"Element ref (e.g. e1) or CSS selector; tab index for tabs"`
	Text   string `json:"text,omitempty" description:"Text for type/select/press/scroll/wait/eval/dialog/upload"`
	Offset int    `json:"offset,omitempty" description:"1-indexed line offset for snapshot"`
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
			return session.ErrPermissionDenied
		}
		return nil
	}
	fetch := fantasy.NewAgentTool("web_fetch", "Fetch a static HTTP(S) page and return bounded text. Use browser for JS-rendered or interactive pages.", func(ctx context.Context, in fetchInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		if e := authorize(ctx, "Fetch external URL "+in.URL); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		b, e := fetchURL(ctx, in.URL)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		return fantasy.NewTextResponse(b), nil
	})
	search := fantasy.NewAgentTool("web_search", "Search the web for current information and return bounded results.", func(ctx context.Context, in searchInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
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
		if len(b) > maxSearchBytes {
			b = strings.ToValidUTF8(b[:maxSearchBytes], "?") + "\n[search output truncated]"
		}
		return fantasy.NewTextResponse(b), nil
	})
	btool := fantasy.NewAgentTool("browser", "Control a headless browser session. Actions return URL, title, and page text with interactive element refs ([e1], [e2], ...) for click/type/select/upload. Use for JS-rendered or interactive pages.", func(ctx context.Context, in browserInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		what := joinNonEmpty("Browser", in.Action, in.URL, in.Ref)
		if e := authorize(ctx, what); e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		res, e := browser.doResult(ctx, in, outputRoot)
		if e != nil {
			return fantasy.NewTextErrorResponse(e.Error()), nil
		}
		if len(res.image) > 0 {
			resp := fantasy.NewImageResponse(res.image, res.mediaType)
			resp.Content = res.text
			return resp, nil
		}
		return fantasy.NewTextResponse(res.text), nil
	})
	return []fantasy.AgentTool{fetch, search, btool}
}

func joinNonEmpty(items ...string) string {
	var out []string
	for _, s := range items {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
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
		b = []byte(truncateUTF8(string(b), maxWebBytes, "\n[truncated]"))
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
	return truncateUTF8(out.String(), maxWebBytes, "\n[truncated]")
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
		if e != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return "", fmt.Errorf("custom search URL must use http or https")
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
	// Local and private destinations are allowed: the agent is trusted to
	// reach whatever its operator can reach.
	if e != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return "", fmt.Errorf("only http(s) URLs are allowed")
	}
	return u.String(), nil
}
