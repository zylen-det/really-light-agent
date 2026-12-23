package main

import (
	"context"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/session"
	"testing"
	"time"
)

func startTestRLADaemon(t *testing.T, auth acp.Auth) string {
	t.Helper()
	m, err := session.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	ready := make(chan string, 1)
	go func() {
		_ = acp.ListenAndServeReady(ctx, "127.0.0.1:0", acp.NewHandler(m, nil), auth, func(addr string) {
			ready <- addr
		})
	}()
	return <-ready
}

func TestParseDaemonURL(t *testing.T) {
	valid := []struct {
		in     string
		scheme string
		addr   string
		url    string
	}{
		{"ws://127.0.0.1:8788", "ws", "127.0.0.1:8788", "ws://127.0.0.1:8788"},
		{"WSS://127.0.0.1:9999/", "wss", "127.0.0.1:9999", "wss://127.0.0.1:9999"},
		{"ws://[::1]:9999", "ws", "[::1]:9999", "ws://[::1]:9999"},
	}
	for _, tc := range valid {
		got, err := parseDaemonURL(tc.in)
		if err != nil {
			t.Fatalf("parseDaemonURL(%q) unexpected err: %v", tc.in, err)
		}
		if got.Scheme != tc.scheme || got.Addr != tc.addr || got.URL != tc.url {
			t.Fatalf("parseDaemonURL(%q) = %+v, want scheme=%q addr=%q url=%q", tc.in, got, tc.scheme, tc.addr, tc.url)
		}
	}

	invalid := []string{
		"",
		"http://127.0.0.1:8788",
		"127.0.0.1:8788",
		"ws://127.0.0.1",
		"ws://:8788",
		"ws://127.0.0.1:0",
		"ws://127.0.0.1:99999",
		"ws://127.0.0.1:8788/extra",
		"ws://127.0.0.1:8788?q=1",
		"ws://user@127.0.0.1:8788",
	}
	for _, in := range invalid {
		if got, err := parseDaemonURL(in); err == nil {
			t.Fatalf("parseDaemonURL(%q) = %+v, want error", in, got)
		}
	}
}

func TestEnsureDaemonReusesLiveRLADaemonWithoutToken(t *testing.T) {
	addr := startTestRLADaemon(t, acp.Auth{})

	u, gotTok, err := ensureDaemon(t.TempDir(), "", "ws://"+addr, "")
	if err != nil {
		t.Fatalf("ensureDaemon: %v", err)
	}
	if u != "ws://"+addr || gotTok != "" {
		t.Fatalf("got (%q, %q), want (%q, %q)", u, gotTok, "ws://"+addr, "")
	}
}

func TestEnsureDaemonRejectsNonRLAACPServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := acp.HandlerFunc(func(_ context.Context, r acp.Request) (any, error) {
		if r.Method == "initialize" {
			return map[string]any{
				"protocolVersion": 2,
				"info":            map[string]any{"name": "other-agent", "version": "1.0.0"},
			}, nil
		}
		return nil, nil
	})
	ready := make(chan string, 1)
	go func() {
		_ = acp.ListenAndServeReady(ctx, "127.0.0.1:0", h, acp.Auth{}, func(addr string) {
			ready <- addr
		})
	}()
	addr := <-ready

	probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Second)
	defer probeCancel()
	status, err := probeDaemon(probeCtx, daemonTarget{URL: "ws://" + addr, Scheme: "ws", Addr: addr}, "")
	if status != probeCollision || err == nil {
		t.Fatalf("got (%v, %v), want (probeCollision, non-nil err)", status, err)
	}
}
