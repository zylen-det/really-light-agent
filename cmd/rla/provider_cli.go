package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"really-light-agent/internal/engine"
	"strings"
)

func providerCLI(root, rawURL, token string, args []string) {
	for i, a := range args {
		if a == "--offline" {
			clean := append([]string{}, args[:i]...)
			clean = append(clean, args[i+1:]...)
			providerCommand(root, clean)
			return
		}
	}
	u, t, e := ensureDaemon(root, "", rawURL, token)
	if e != nil {
		fatal(e)
	}
	x, e := newRPCClient(context.Background(), u, t)
	if e != nil {
		fatal(e)
	}
	if len(args) == 0 || args[0] == "list" {
		var out any
		if e = x.call(context.Background(), "_rla/provider/list", nil, &out); e != nil {
			fatal(e)
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return
	}
	if args[0] == "refresh" {
		var out any
		if e = x.call(context.Background(), "_rla/provider/refresh", nil, &out); e != nil {
			fatal(e)
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return
	}
	switch args[0] {
	case "remove":
		f := flag.NewFlagSet("provider remove", flag.ExitOnError)
		id := f.String("id", "", "provider id")
		_ = f.Parse(args[1:])
		if *id == "" && f.NArg() > 0 {
			*id = f.Arg(0)
		}
		if e = x.call(context.Background(), "_rla/provider/remove", map[string]string{"id": *id}, nil); e != nil {
			fatal(e)
		}
	case "add":
		f := flag.NewFlagSet("provider add", flag.ExitOnError)
		id := f.String("id", "", "provider id")
		proto := f.String("protocol", "openai-compatible", "")
		base := f.String("base-url", "", "")
		model := f.String("model", "default", "")
		stdin := f.Bool("key-stdin", false, "")
		_ = f.Parse(args[1:])
		key := os.Getenv("RLA_API_KEY")
		if *stdin {
			b, _ := io.ReadAll(os.Stdin)
			key = strings.TrimSpace(string(b))
		}
		p := map[string]any{"id": *id, "protocol": *proto, "baseURL": *base, "models": []engine.ModelInfo{{ID: *model}}}
		if key != "" {
			p["apiKey"] = key
		}
		if e = x.call(context.Background(), "_rla/provider/add", p, nil); e != nil {
			fatal(e)
		}
	}
}
