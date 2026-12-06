package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"really-light-agent/internal/process"
	"time"
)

func daemonFiles(root string) (string, string) {
	return filepath.Join(root, "daemon.url"), filepath.Join(root, "daemon.token")
}
func ensureDaemon(root, ecoConfig string) (string, string, error) {
	urlFile, tokFile := daemonFiles(root)
	if b, e := os.ReadFile(urlFile); e == nil {
		u := string(b)
		if t, e := os.ReadFile(tokFile); e == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			x, pe := newRPCClient(ctx, u, string(t))
			cancel()
			if pe == nil {
				_ = x.c.Close()
				return u, string(t), nil
			}
		}
		_ = os.Remove(urlFile)
		_ = os.Remove(tokFile)
	}
	if e := os.MkdirAll(root, 0700); e != nil {
		return "", "", e
	}
	var b [24]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", "", e
	}
	tok := hex.EncodeToString(b[:])
	lock := filepath.Join(root, "daemon.lock")
	f, e := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		for i := 0; i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
			if u, e2 := os.ReadFile(urlFile); e2 == nil {
				t, _ := os.ReadFile(tokFile)
				return string(u), string(t), nil
			}
		}
		return "", "", fmt.Errorf("daemon startup lock busy")
	}
	f.Close()
	defer os.Remove(lock)
	exe, e := os.Executable()
	if e != nil {
		return "", "", e
	}
	cmd := []string{"--serve", "--state", root, "--listen", "127.0.0.1:0", "--token-file", tokFile, "--url-file", urlFile}
	if ecoConfig != "" {
		cmd = append(cmd, "--ecosystem-config", ecoConfig)
	}
	_ = os.WriteFile(tokFile, []byte(tok), 0600)
	p, e := os.StartProcess(exe, append([]string{exe}, cmd...), &os.ProcAttr{Files: []*os.File{nil, nil, nil}, Sys: process.DaemonAttr()})
	if e != nil {
		return "", "", e
	}
	_ = p
	for i := 0; i < 100; i++ {
		ub, ue := os.ReadFile(urlFile)
		if ue != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		u := string(ub)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		x, e := newRPCClient(ctx, u, tok)
		cancel()
		if e == nil {
			_ = x.c.Close()
			return u, tok, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", "", fmt.Errorf("daemon did not become ready")
}
