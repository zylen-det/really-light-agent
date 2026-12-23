package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"really-light-agent/internal/acp"
	"really-light-agent/internal/process"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultDaemonAddr is the fixed loopback address used for opencode-style
	// shared daemon discovery (avoiding 4096 and common dev server ports).
	defaultDaemonAddr = "127.0.0.1:8788"
	defaultDaemonURL  = "ws://" + defaultDaemonAddr
)

type daemonTarget struct {
	URL    string
	Scheme string
	Addr   string
}

func parseDaemonURL(raw string) (daemonTarget, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return daemonTarget{}, fmt.Errorf("invalid daemon URL %q: empty URL", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return daemonTarget{}, fmt.Errorf("invalid daemon URL %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "ws" && scheme != "wss" {
		return daemonTarget{}, fmt.Errorf("invalid daemon URL %q: scheme must be ws or wss", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return daemonTarget{}, fmt.Errorf("invalid daemon URL %q: unexpected userinfo, path, query, or fragment", raw)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil || host == "" {
		return daemonTarget{}, fmt.Errorf("invalid daemon URL %q: host and port required (e.g. ws://127.0.0.1:8788)", raw)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return daemonTarget{}, fmt.Errorf("invalid daemon URL %q: invalid port %q", raw, portStr)
	}
	return daemonTarget{
		URL:    scheme + "://" + u.Host,
		Scheme: scheme,
		Addr:   u.Host,
	}, nil
}

type probeStatus int

const (
	probeFree probeStatus = iota
	probeReady
	probeAuthFailed
	probeCollision
)

func probeDaemon(ctx context.Context, target daemonTarget, token string) (probeStatus, error) {
	d := net.Dialer{Timeout: 150 * time.Millisecond}
	conn, err := d.DialContext(ctx, "tcp", target.Addr)
	if err != nil {
		return probeFree, nil
	}
	_ = conn.Close()

	x, err := newRPCClient(ctx, target.URL, token)
	if err != nil {
		if errors.Is(err, acp.ErrUnauthorized) {
			return probeAuthFailed, err
		}
		return probeCollision, err
	}
	defer x.c.Close()

	var initRes struct {
		Info struct {
			Name string `json:"name"`
		} `json:"info"`
	}
	if err := x.call(ctx, "initialize", map[string]any{"protocolVersion": 2}, &initRes); err != nil {
		return probeCollision, err
	}
	if initRes.Info.Name != "really-light-agent" {
		return probeCollision, fmt.Errorf("unexpected server %q", initRes.Info.Name)
	}
	return probeReady, nil
}

func readTokenFile(tokFile string) string {
	b, err := os.ReadFile(tokFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func probeError(target daemonTarget, tokFile string, status probeStatus, err error) error {
	switch status {
	case probeAuthFailed:
		return fmt.Errorf("daemon at %s rejected authentication (check %s or stop the existing daemon)", target.URL, tokFile)
	case probeCollision:
		return fmt.Errorf("port %s is already in use by a non-rla process (%v); stop it or use --url / --connect / --serve <host:port>", target.Addr, err)
	default:
		return err
	}
}

func ensureDaemon(root, ecoConfig, rawURL string) (string, string, error) {
	if rawURL == "" {
		rawURL = defaultDaemonURL
	}
	target, err := parseDaemonURL(rawURL)
	if err != nil {
		return "", "", err
	}
	tokFile := filepath.Join(root, "daemon.token")
	tok := readTokenFile(tokFile)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	status, err := probeDaemon(ctx, target, tok)
	cancel()
	switch status {
	case probeReady:
		return target.URL, tok, nil
	case probeAuthFailed, probeCollision:
		return "", "", probeError(target, tokFile, status, err)
	}

	if e := os.MkdirAll(root, 0700); e != nil {
		return "", "", e
	}
	lock := filepath.Join(root, "daemon.lock")
	f, e := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		for i := 0; i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
			tok = readTokenFile(tokFile)
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			status, err = probeDaemon(ctx, target, tok)
			cancel()
			switch status {
			case probeReady:
				return target.URL, tok, nil
			case probeAuthFailed, probeCollision:
				return "", "", probeError(target, tokFile, status, err)
			}
		}
		return "", "", fmt.Errorf("daemon startup lock busy")
	}
	f.Close()
	defer os.Remove(lock)

	// Re-probe after acquiring the lock in case a concurrent starter finished.
	tok = readTokenFile(tokFile)
	ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
	status, err = probeDaemon(ctx, target, tok)
	cancel()
	switch status {
	case probeReady:
		return target.URL, tok, nil
	case probeAuthFailed, probeCollision:
		return "", "", probeError(target, tokFile, status, err)
	}

	if target.Scheme == "wss" {
		return "", "", fmt.Errorf("no daemon running at %s; cannot auto-spawn wss:// daemon without TLS certificates (start one with --serve %s --tls-cert ... --tls-key ...)", target.URL, target.Addr)
	}

	var b [24]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", "", e
	}
	tok = hex.EncodeToString(b[:])
	if e := os.WriteFile(tokFile, []byte(tok), 0600); e != nil {
		return "", "", e
	}

	exe, e := os.Executable()
	if e != nil {
		return "", "", e
	}
	cmd := []string{"--serve=" + target.Addr, "--state", root, "--token-file", tokFile}
	if ecoConfig != "" {
		cmd = append(cmd, "--ecosystem-config", ecoConfig)
	}
	p, e := os.StartProcess(exe, append([]string{exe}, cmd...), &os.ProcAttr{Files: []*os.File{nil, nil, nil}, Sys: process.DaemonAttr()})
	if e != nil {
		return "", "", e
	}
	_ = p
	for i := 0; i < 100; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		status, err = probeDaemon(ctx, target, tok)
		cancel()
		switch status {
		case probeReady:
			return target.URL, tok, nil
		case probeAuthFailed, probeCollision:
			return "", "", probeError(target, tokFile, status, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", "", fmt.Errorf("daemon did not become ready on %s", target.URL)
}
