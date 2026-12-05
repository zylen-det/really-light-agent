package main

import (
	"context"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"time"
)

func catalogConfigOptions(c *engine.Catalog) func(session.Snapshot) []map[string]any {
	return func(s session.Snapshot) []map[string]any {
		models := []map[string]any{}
		for _, p := range c.List() {
			for _, m := range p.Models {
				id := p.ID + "/" + m.ID
				models = append(models, map[string]any{"value": id, "name": id})
			}
		}
		if len(models) == 0 {
			models = append(models, map[string]any{"value": s.Model, "name": s.Model})
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		reason, _ := engine.ReasoningOptions(ctx, c, s.Model)
		cancel()
		out := []map[string]any{{"configId": "model", "type": "select", "name": "Model", "currentValue": s.Model, "options": models}}
		if len(reason) == 0 {
			return out
		}
		ro := []map[string]any{}
		ro = append(ro, map[string]any{"value": "", "name": "Default"})
		for _, v := range reason {
			if v != "" {
				ro = append(ro, map[string]any{"value": v, "name": v})
			}
		}
		return append(out, map[string]any{"configId": "reasoning", "type": "select", "name": "Reasoning", "currentValue": s.Reasoning, "options": ro})
	}
}
