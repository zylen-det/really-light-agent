package main

import (
	"context"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"time"
)

func catalogConfigOptions(p *providerExtension) func(session.Snapshot) []map[string]any {
	return func(s session.Snapshot) []map[string]any {
		models := []map[string]any{}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		hasCurrent := false
		for _, id := range p.availableModelIDs(ctx) {
			if id == s.Model {
				hasCurrent = true
			}
			models = append(models, map[string]any{"value": id, "name": id})
		}
		if s.Model != "" && !hasCurrent {
			models = append(models, map[string]any{"value": s.Model, "name": s.Model})
		}
		if len(models) == 0 {
			models = append(models, map[string]any{"value": s.Model, "name": s.Model})
		}
		reason, _ := engine.ReasoningOptionsFor(ctx, p.catalog, p.creds, s.Model)
		cancel()
		out := []map[string]any{{"configId": "model", "type": "select", "name": "Model", "currentValue": s.Model, "options": models}}
		if len(reason) > 0 {
			ro := []map[string]any{}
			ro = append(ro, map[string]any{"value": "", "name": "Default"})
			for _, v := range reason {
				if v != "" {
					ro = append(ro, map[string]any{"value": v, "name": v})
				}
			}
			out = append(out, map[string]any{"configId": "reasoning", "type": "select", "name": "Reasoning effort", "currentValue": s.Reasoning, "options": ro})
		} else {
			out = append(out, map[string]any{
				"configId":     "reasoning",
				"type":         "select",
				"name":         "Reasoning effort",
				"currentValue": "",
				"disabled":     true,
				"options":      []map[string]any{{"value": "", "name": "Not supported by model"}},
			})
		}
		permission := s.PermissionMode
		if permission != "ask" {
			permission = "yolo"
		}
		return append(out, map[string]any{
			"configId":     "permission",
			"type":         "select",
			"name":         "Permission",
			"currentValue": permission,
			"options": []map[string]any{
				{"value": "ask", "name": "Ask before tools", "description": "Approve tool calls one at a time"},
				{"value": "yolo", "name": "Allow automatically", "description": "Run tools without asking"},
			},
		})
	}
}
