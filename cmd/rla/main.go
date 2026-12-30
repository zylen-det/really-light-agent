package main

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	_ "golang.org/x/crypto/x509roots/fallback"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
	"really-light-agent/internal/tui"
	"really-light-agent/internal/version"
	rtmetrics "runtime/metrics"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func daemonURLDefault() string {
	if x := os.Getenv("RLA_URL"); x != "" {
		return x
	}
	return defaultDaemonURL
}

func stateRoot() string {
	if x := os.Getenv("RLA_STATE"); x != "" {
		return x
	}
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, "rla")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "state", "rla")
}

func serveNotice(endpoint, root string, idle time.Duration, authenticated bool) {
	fmt.Fprintf(os.Stderr, "rla ACP daemon listening on %s\n", endpoint)
	fmt.Fprintf(os.Stderr, "state: %s\n", root)
	if idle > 0 {
		fmt.Fprintf(os.Stderr, "idle shutdown: %s\n", idle)
	}
	if authenticated {
		fmt.Fprintln(os.Stderr, "authentication: bearer token enabled")
	}
	fmt.Fprintln(os.Stderr, "waiting for ACP clients (Ctrl-C to stop)")
}

func runtime(root string, ecoPath string) (*session.Manager, *tools.Set, error) {
	ts := tools.New(root)
	if ecoPath != "" {
		var cfg struct {
			Skills []string              `json:"skills"`
			MCP    []ecosystem.MCPServer `json:"mcp"`
			Hooks  *tools.HooksConfig    `json:"hooks,omitempty"`
		}
		b, e := os.ReadFile(ecoPath)
		if e != nil {
			_ = ts.Close()
			return nil, nil, e
		}
		if e = json.Unmarshal(b, &cfg); e != nil {
			_ = ts.Close()
			return nil, nil, e
		}
		ts.Configure(cfg.Skills, cfg.MCP)
		if cfg.Hooks != nil {
			if e = ts.ConfigureHooks(*cfg.Hooks); e != nil {
				_ = ts.Close()
				return nil, nil, e
			}
		}
	}
	var turnHooks []engine.TurnEndHook
	for _, fn := range ts.TurnEndHooks() {
		turnHooks = append(turnHooks, fn)
	}
	r := engine.New(root, engine.Config{Tools: ts.Tools, SkillLookup: ts.SkillContent, TurnEndHooks: turnHooks})
	m, e := session.New(filepath.Join(root, "sessions"), r)
	if e != nil {
		_ = ts.Close()
		return nil, nil, e
	}
	if raw := strings.TrimSpace(os.Getenv("RLA_MAX_RESIDENT_SESSIONS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			m.SetMaxResident(n)
		}
	}
	m.OnEvict(ts.EvictSession)
	return m, ts, nil
}
func main() {
	fs := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	printUsage := func(w io.Writer) {
		fmt.Fprintf(w, "Usage: %s [options] [prompt]\n\n", fs.Name())
		fmt.Fprintln(w, "Without a prompt, start the interactive TUI. With a prompt, run non-interactively and print the response.")
		fmt.Fprintln(w, "Place options before the prompt. Non-interactive runs allow tools unless the session is in explicit ask mode.")
		fmt.Fprintf(w, "\nSubcommands:\n  %s provider <list|add|remove|refresh> [--offline]\n  %s version\n", fs.Name(), fs.Name())
		fmt.Fprintf(w, "\nExamples:\n  %s \"Summarize this project\"\n  %s --json \"Summarize this project\"\n  %s --url ws://127.0.0.1:9999\n  %s provider list\n  %s version\n\nOptions:\n", fs.Name(), fs.Name(), fs.Name(), fs.Name(), fs.Name())
		saved := fs.Output()
		fs.SetOutput(w)
		fs.PrintDefaults()
		fs.SetOutput(saved)
		fmt.Fprintln(w, "\nURL precedence:")
		fmt.Fprintln(w, "  Shared URL: --url > $RLA_URL > "+defaultDaemonURL)
		fmt.Fprintln(w, "  Explicit --connect overrides --url/$RLA_URL for the client; explicit --serve <host:port> overrides --url/$RLA_URL for the daemon.")
	}
	fs.Usage = func() {}
	versionFlag := fs.Bool("version", false, "print version and exit")
	root := fs.String("state", stateRoot(), "state directory")
	resume := fs.String("resume", "", "session id")
	model := fs.String("model", "", "provider/model (defaults to the most recently used model)")
	reasoning := fs.String("reasoning", "", "reasoning mode")
	jsonOut := fs.Bool("json", false, "emit JSONL")
	fps := fs.Int("fps", 20, "TUI streaming refresh rate (1-120)")
	urlFlag := fs.String("url", daemonURLDefault(), "shared ACP WebSocket URL for daemon and client (env: RLA_URL)")
	connect := fs.String("connect", "", "ACP WebSocket URL (use an existing daemon; overrides --url for client)")
	ecoConfig := fs.String("ecosystem-config", "", "explicit trusted skills/MCP JSON")
	token := fs.String("token", "", "ACP bearer token")
	tokenFile := fs.String("token-file", "", "read daemon token from mode-0600 file")
	urlFile := fs.String("url-file", "", "write effective daemon URL to file")
	tlsCert := fs.String("tls-cert", "", "TLS certificate for remote ACP")
	tlsKey := fs.String("tls-key", "", "TLS private key for remote ACP")
	idleTimeout := fs.Duration("idle-timeout", 0, "shutdown daemon after idle duration (zero persists)")
	stdio := fs.Bool("stdio", false, "serve ACP over stdio")
	// --serve is a string flag, not a bool: its value is the listen address,
	// so `--serve 0.0.0.0:8888` (or --serve=...) starts the daemon on that
	// address. A bare --serve uses the shared --url / $RLA_URL / default address.
	serve := fs.String("serve", "", "serve ACP over WebSocket at [host:port] (bare --serve uses --url; explicit address overrides --url)")
	// --listen is a deprecated alias kept for internal callers and scripts.
	listenAddr := fs.String("listen", "", "deprecated alias for --serve [host:port]")
	// The standard flag package requires a value for string flags, so rewrite
	// a bare --serve (or -serve) to a sentinel before parsing, then resolve it
	// from --url / $RLA_URL / defaultDaemonURL.
	const bareServeSentinel = "__rla_bare_serve__"
	args := append([]string(nil), os.Args[1:]...)
	for i, a := range args {
		if a != "--serve" && a != "-serve" {
			continue
		}
		if i == len(args)-1 || strings.HasPrefix(args[i+1], "-") {
			args[i] = "--serve=" + bareServeSentinel
		}
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(os.Stdout)
			return
		}
		printUsage(os.Stderr)
		os.Exit(2)
	}
	if *versionFlag {
		fmt.Printf("rla %s\n", version.Get())
		return
	}
	daemonMode := *serve != "" || *listenAddr != ""
	addr := *serve
	if addr == bareServeSentinel {
		target, err := parseDaemonURL(*urlFlag)
		if err != nil {
			fatal(err)
		}
		if target.Scheme == "wss" && (*tlsCert == "" || *tlsKey == "") {
			fatal(fmt.Errorf("wss:// URL requires --tls-cert and --tls-key when serving"))
		}
		addr = target.Addr
	}
	if addr == "" {
		addr = *listenAddr
	}
	if daemonMode && addr == "" {
		addr = defaultDaemonAddr
	}
	if p := os.Getenv("RLA_METRICS_FILE"); p != "" {
		defer writeMetrics(p)
	}
	if *tokenFile != "" {
		b, e := os.ReadFile(*tokenFile)
		if e != nil {
			fatal(fmt.Errorf("read token file: %w", e))
		}
		*token = strings.TrimSpace(string(b))
		if *token == "" {
			fatal(fmt.Errorf("token file is empty"))
		}
	}
	if *token == "" {
		*token = os.Getenv("RLA_TOKEN")
	}
	if a := fs.Args(); len(a) > 0 && a[0] == "version" {
		fmt.Printf("rla %s\n", version.Get())
		return
	}
	if a := fs.Args(); len(a) > 0 && a[0] == "provider" {
		providerCLI(*root, *urlFlag, *token, a[1:])
		return
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if *connect != "" && !daemonMode && !*stdio {
		if prompt == "" {
			x, e := newRPCClient(context.Background(), *connect, *token)
			if e != nil {
				fatal(e)
			}
			id, notice := resolveInteractiveSession(context.Background(), x, *resume, *model, *reasoning)
			m := tui.New(tui.Options{Client: x, SessionID: id, Model: *model, FPS: *fps, InitialNotice: notice})
			defer m.CloseHerdr()
			if _, e := tea.NewProgram(m).Run(); e != nil {
				fatal(e)
			}
			if msg := m.ExitMessage(); msg != "" {
				fmt.Fprintln(os.Stderr, msg)
			}
			return
		}
		runRemote(*connect, *token, *resume, *model, *reasoning, prompt, *jsonOut)
		return
	}
	if !daemonMode && !*stdio && prompt != "" {
		u, t, e := ensureDaemon(*root, *ecoConfig, *urlFlag, *token)
		if e != nil {
			fatal(e)
		}
		runRemote(u, t, *resume, *model, *reasoning, prompt, *jsonOut)
		return
	}
	if !daemonMode && !*stdio && prompt == "" {
		u, t, e := ensureDaemon(*root, *ecoConfig, *urlFlag, *token)
		if e != nil {
			fatal(e)
		}
		x, e := newRPCClient(context.Background(), u, t)
		if e != nil {
			fatal(e)
		}
		id, notice := resolveInteractiveSession(context.Background(), x, *resume, *model, *reasoning)
		m := tui.New(tui.Options{Client: x, SessionID: id, Model: *model, FPS: *fps, InitialNotice: notice})
		defer m.CloseHerdr()
		if _, e := tea.NewProgram(m).Run(); e != nil {
			fatal(e)
		}
		if msg := m.ExitMessage(); msg != "" {
			fmt.Fprintln(os.Stderr, msg)
		}
		return
	}
	m, ts, e := runtime(*root, *ecoConfig)
	if e != nil {
		fatal(e)
	}
	defer ts.Close()
	defer m.Close()
	cat, e := engine.OpenCatalog(*root)
	if e != nil {
		fatal(e)
	}
	creds, e := engine.OpenCredentials(*root)
	if e != nil {
		fatal(e)
	}
	// Any client that can reach the daemon is trusted with provider and
	// ecosystem mutations; there is no separate authorization gate.
	p := &providerExtension{catalog: cat, creds: creds, root: *root, manager: m, toolset: ts}
	h := acp.NewHandler(m, p)
	rh := h.(*acp.RuntimeHandler)
	defer rh.Close()
	rh.DefaultModel = p.defaultModel
	rh.Editor.ConfigOptions = catalogConfigOptions(p)
	rh.Editor.DefaultModel = p.defaultModel
	if *stdio {
		if e := acp.ServeStdio(context.Background(), os.Stdin, os.Stdout, h); e != nil {
			fatal(e)
		}
		return
	}
	if daemonMode {
		serveCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		auth := acp.Auth{Token: *token, Remote: *token != ""}
		onReady := func(scheme, boundAddr string) {
			u := scheme + "://" + boundAddr
			if *urlFile != "" {
				_ = os.WriteFile(*urlFile, []byte(u), 0600)
			}
			serveNotice(u, *root, *idleTimeout, auth.Token != "")
		}
		var e error
		if *tlsCert != "" || *tlsKey != "" {
			if *tlsCert == "" || *tlsKey == "" {
				fatal(fmt.Errorf("--tls-cert and --tls-key must be used together"))
			}
			e = acp.ListenAndServeTLS(serveCtx, addr, *tlsCert, *tlsKey, h, auth, func(boundAddr string) {
				onReady("wss", boundAddr)
			})
		} else if *idleTimeout > 0 {
			e = acp.ListenAndServeIdleReady(serveCtx, addr, h, auth, *idleTimeout, m.Busy, func(boundAddr string) {
				onReady("ws", boundAddr)
			})
		} else {
			e = acp.ListenAndServeReady(serveCtx, addr, h, auth, func(boundAddr string) {
				onReady("ws", boundAddr)
			})
		}
		if e != nil && e.Error() != "http: Server closed" {
			if *urlFile != "" {
				_ = os.Remove(*urlFile)
			}
			fatal(e)
		}
		if *urlFile != "" {
			_ = os.Remove(*urlFile)
		}
		return
	}
}

func writeMetrics(path string) {
	samples := []rtmetrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/allocs:bytes"}, {Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/total:bytes"}}
	rtmetrics.Read(samples)
	out := map[string]any{}
	for _, s := range samples {
		switch s.Value.Kind() {
		case rtmetrics.KindUint64:
			out[s.Name] = s.Value.Uint64()
		case rtmetrics.KindFloat64:
			out[s.Name] = s.Value.Float64()
		}
	}
	b, _ := json.Marshal(out)
	_ = os.WriteFile(path, b, 0600)
}
func fatal(e error) { fmt.Fprintln(os.Stderr, "rla:", e); os.Exit(1) }

func resolveInteractiveSession(ctx context.Context, x *rpcClient, resumeID, model, reasoning string) (string, string) {
	if resumeID != "" {
		validateResumeSession(x, resumeID)
		return resumeID, ""
	}
	if model == "" && reasoning == "" {
		if cwd, err := filepath.Abs("."); err == nil {
			if items, err := x.ListSessions(ctx); err == nil {
				cleanCWD := filepath.Clean(cwd)
				for _, item := range items {
					if filepath.Clean(item.CWD) != cleanCWD {
						continue
					}
					if _, err := x.Get(ctx, item.ID); err == nil {
						title := strings.TrimSpace(item.Title)
						if r := []rune(title); len(r) > 40 {
							title = string(r[:40]) + "..."
						}
						if title != "" {
							return item.ID, fmt.Sprintf("Resumed last session for %s (%s). Use /new for a fresh session.", filepath.Base(cleanCWD), title)
						}
						return item.ID, fmt.Sprintf("Resumed last session for %s. Use /new for a fresh session.", filepath.Base(cleanCWD))
					}
				}
			}
		}
	}
	s, e := x.Create(ctx, "", model, reasoning)
	if e != nil {
		fatal(e)
	}
	return s.ID, ""
}

func validateResumeSession(x *rpcClient, id string) session.Snapshot {
	s, e := x.Get(context.Background(), id)
	if e != nil {
		var rpcErr *acp.Error
		if (errors.As(e, &rpcErr) && rpcErr.Code == -32002) || strings.Contains(e.Error(), "session not found") {
			fatal(fmt.Errorf("session %q not found; run `rla` and use /resume to list available sessions", id))
		}
		fatal(e)
	}
	return s
}

type cliStreamPrinter struct {
	jsonOut     bool
	buffers     map[string]*strings.Builder
	order       []string
	printedText bool
	turnErr     string
}

func newCLIStreamPrinter(jsonOut bool) *cliStreamPrinter {
	return &cliStreamPrinter{
		jsonOut: jsonOut,
		buffers: make(map[string]*strings.Builder),
	}
}

func (p *cliStreamPrinter) key(ev session.Event) string {
	if ev.MessageID != "" {
		return ev.MessageID
	}
	if ev.TurnID != "" {
		return ev.TurnID
	}
	return "_default"
}

func (p *cliStreamPrinter) appendText(id, text string) {
	if text == "" {
		return
	}
	buf := p.buffers[id]
	if buf == nil {
		buf = &strings.Builder{}
		p.buffers[id] = buf
		p.order = append(p.order, id)
	}
	buf.WriteString(text)
}

func (p *cliStreamPrinter) discard(id string) {
	delete(p.buffers, id)
	for i, candidate := range p.order {
		if candidate == id {
			p.order = append(p.order[:i], p.order[i+1:]...)
			break
		}
	}
}

func (p *cliStreamPrinter) flush(id string) {
	buf := p.buffers[id]
	if buf != nil && buf.Len() > 0 {
		fmt.Print(buf.String())
		p.printedText = true
	}
	p.discard(id)
}

func (p *cliStreamPrinter) flushAll() {
	for _, id := range append([]string(nil), p.order...) {
		p.flush(id)
	}
}

func (p *cliStreamPrinter) discardAll() {
	p.buffers = make(map[string]*strings.Builder)
	p.order = nil
}

func (p *cliStreamPrinter) handle(ev session.Event, tid string) (string, bool) {
	if p.jsonOut {
		b, _ := json.Marshal(ev)
		fmt.Println(string(b))
		if ev.Type == "turn_end" && (tid == "" || ev.TurnID == tid) {
			var status struct {
				Status string `json:"status"`
			}
			_ = json.Unmarshal(ev.Data, &status)
			return status.Status, true
		}
		return "", false
	}
	switch ev.Type {
	case "status":
		if ev.Text != "" {
			fmt.Fprintln(os.Stderr, "rla:", ev.Text)
		}
	case "error":
		if ev.Text != "" {
			fmt.Fprintln(os.Stderr, "rla:", ev.Text)
			p.turnErr = ev.Text
		}
	case "message_reset":
		p.discard(p.key(ev))
	case "delta", "text", "token":
		p.appendText(p.key(ev), ev.Text)
	case "message":
		if ev.Role != "user" && ev.Role != "system" && ev.Status != string(session.StatusFailed) && ev.Status != string(session.StatusDiscarded) {
			id := p.key(ev)
			if p.buffers[id] == nil {
				p.appendText(id, ev.Text)
			}
		}
	case "message_end":
		if ev.Status == string(session.StatusFailed) || ev.Status == string(session.StatusDiscarded) {
			p.discard(p.key(ev))
		} else {
			p.flush(p.key(ev))
		}
	case "turn_end":
		if tid == "" || ev.TurnID == tid {
			var status struct {
				Status string `json:"status"`
			}
			_ = json.Unmarshal(ev.Data, &status)
			if status.Status != "" && status.Status != "completed" {
				p.discardAll()
			} else {
				p.flushAll()
			}
			if p.printedText {
				fmt.Println()
			}
			return status.Status, true
		}
	}
	return "", false
}

func runRemote(url, token, resume, model, reasoning, prompt string, jsonOut bool) {
	x, e := newRPCClient(context.Background(), url, token)
	if e != nil {
		fatal(e)
	}
	var id string
	var beforeSeq uint64
	if resume != "" {
		before := validateResumeSession(x, resume)
		id = resume
		beforeSeq = before.Seq
	} else {
		s, e := x.Create(context.Background(), "", model, reasoning)
		if e != nil {
			fatal(e)
		}
		id = s.ID
	}
	if !jsonOut {
		fmt.Fprintln(os.Stderr, "session:", id)
	}
	ch, e := x.Subscribe(context.Background(), id, beforeSeq)
	if e != nil {
		fatal(e)
	}
	tid, e := x.PromptID(context.Background(), id, prompt)
	if e != nil {
		fatal(e)
	}
	started := false
	completed := false
	printer := newCLIStreamPrinter(jsonOut)
	for ev := range ch {
		if ev.Type == "permission" {
			// Non-interactive remote runs have no UI to ask, so honor the
			// session's permission mode: anything other than an explicit
			// "ask" allows.
			var p struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(ev.Data, &p)
			if p.ID == "" {
				p.ID = ev.Text
			}
			allow := false
			if snap, e := x.Get(context.Background(), id); e == nil && snap.PermissionMode != "ask" {
				allow = true
			}
			_ = x.Permission(context.Background(), id, p.ID, allow)
			continue
		}
		if ev.TurnID == tid {
			started = true
		} else if !(started && ev.Type == "turn_end") {
			continue
		}
		if status, done := printer.handle(ev, tid); done {
			if status != "" && status != "completed" {
				if !jsonOut && printer.turnErr == "" {
					fmt.Fprintf(os.Stderr, "rla: turn %s\n", status)
				}
				os.Exit(1)
			}
			completed = true
			return
		}
	}
	if !completed {
		fatal(fmt.Errorf("session stream ended before turn completed"))
	}
}

func providerUsage(w *os.File) {
	fmt.Fprintln(w, "usage: rla provider <list|add|remove|refresh> [--offline]")
	fmt.Fprintln(w, "  list     list providers and connection status")
	fmt.Fprintln(w, "  add      add or update a provider (--id, --protocol, --base-url, --model, --key-stdin)")
	fmt.Fprintln(w, "  remove   remove a provider (--id)")
	fmt.Fprintln(w, "  refresh  restore embedded provider catalog")
}

func providerCommand(root string, args []string) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		providerUsage(os.Stdout)
		return
	}
	cat, e := engine.OpenCatalog(root)
	if e != nil {
		fatal(e)
	}
	creds, e := engine.OpenCredentials(root)
	if e != nil {
		fatal(e)
	}
	switch args[0] {
	case "refresh":
		added, err := cat.Refresh(context.Background())
		if err != nil {
			fatal(err)
		}
		fmt.Printf("restored %d embedded provider entries (offline)\n", added)
	case "list":
		for _, p := range cat.List() {
			status := "not configured"
			if p.Connected {
				status = "connected"
			} else if k, ok := creds.Secret(p.ID); ok && strings.TrimSpace(k) != "" {
				status = "connected"
			}
			fmt.Printf("%s\t%s\t%s\t%s\n", p.ID, p.Protocol, status, p.BaseURL)
		}
	case "remove":
		if len(args) < 2 {
			fatal(fmt.Errorf("provider remove requires id"))
		}
		if e = cat.Remove(args[1]); e == nil {
			e = creds.Delete(args[1])
		}
		if e != nil {
			fatal(e)
		}
	case "add":
		f := flag.NewFlagSet("provider add", flag.ExitOnError)
		id := f.String("id", "", "provider id")
		proto := f.String("protocol", "openai-compatible", "protocol")
		base := f.String("base-url", "", "base URL")
		model := f.String("model", "", "model id")
		keyStdin := f.Bool("key-stdin", false, "read API key from stdin")
		_ = f.Parse(args[1:])
		if *id == "" {
			fatal(fmt.Errorf("provider add requires --id"))
		}
		if *model == "" {
			*model = "default"
		}
		if e = cat.Add(engine.ProviderConfig{ID: *id, Name: *id, Protocol: *proto, BaseURL: *base, Models: []engine.ModelInfo{{ID: *model}}}); e == nil {
			if k := engine.NormalizeAPIKey(os.Getenv("RLA_API_KEY")); k != "" {
				if e = creds.Set(*id, k); e != nil {
					fatal(e)
				}
			}
			if *keyStdin {
				b, _ := io.ReadAll(os.Stdin)
				e = creds.Set(*id, strings.TrimSpace(string(b)))
			}
		}
		if e != nil {
			fatal(e)
		}
	default:
		fmt.Fprintf(os.Stderr, "rla: unknown provider subcommand %q\n", args[0])
		providerUsage(os.Stderr)
		os.Exit(1)
	}
}
