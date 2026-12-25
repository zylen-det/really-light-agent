package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"really-light-agent/internal/session"
	"strings"
)

func configOptions(s session.Snapshot) []map[string]any {
	return []map[string]any{{"configId": "model", "type": "select", "name": "Model", "currentValue": s.Model, "options": []map[string]any{{"value": s.Model, "name": s.Model}}}, {"configId": "reasoning", "type": "select", "name": "Reasoning", "currentValue": s.Reasoning, "options": []map[string]any{{"value": "", "name": "Default"}, {"value": "low", "name": "Low"}, {"value": "high", "name": "High"}}}}
}
func (h *EditorAdapter) availableConfigOptions(s session.Snapshot) []map[string]any {
	if h.ConfigOptions != nil {
		return h.ConfigOptions(s)
	}
	return configOptions(s)
}

// configOptionsFor serializes the internal v2-shaped catalog using the wire
// names expected by the negotiated protocol.  ACP v1 calls the stable option
// identifier `id`; ACP v2 calls it `configId`.
func (h *EditorAdapter) configOptionsFor(ctx context.Context, s session.Snapshot) []map[string]any {
	opts := h.availableConfigOptions(s)
	c := ConnFromContext(ctx)
	if c == nil || c.ProtocolVersion() >= 2 {
		return opts
	}
	out := make([]map[string]any, 0, len(opts))
	for _, option := range opts {
		id, _ := option["configId"].(string)
		name, _ := option["name"].(string)
		typ, _ := option["type"].(string)
		converted := map[string]any{"id": id, "name": name, "type": typ}
		if description, ok := option["description"]; ok {
			converted["description"] = description
		}
		switch typ {
		case "select":
			converted["currentValue"] = option["currentValue"]
			if values, ok := option["options"].([]map[string]any); ok {
				convertedValues := make([]map[string]any, 0, len(values))
				for _, value := range values {
					convertedValues = append(convertedValues, map[string]any{
						"value": value["value"],
						"name":  value["name"],
					})
				}
				converted["options"] = convertedValues
			} else {
				converted["options"] = []map[string]any{}
			}
		case "boolean":
			converted["currentValue"] = option["currentValue"]
		default:
			// Preserve unknown extension options while ensuring the required v1
			// identity fields are present.
			for key, value := range option {
				if key != "configId" && key != "name" {
					converted[key] = value
				}
			}
		}
		out = append(out, converted)
	}
	return out
}

// initialConfig validates and applies the optional setup-time configuration
// entries. Unknown or inapplicable entries are intentionally ignored by ACP;
// malformed entries and duplicate configIds are invalid params.
func (h *EditorAdapter) initialConfig(cwd, model, reasoning, permission string, entries []map[string]any) (string, string, string, error) {
	if entries == nil {
		return model, reasoning, permission, nil
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		id, ok := entry["configId"].(string)
		if !ok || id == "" {
			return "", "", "", &Error{Code: InvalidParams, Message: "configId is required"}
		}
		if seen[id] {
			return "", "", "", &Error{Code: InvalidParams, Message: "duplicate configId"}
		}
		seen[id] = true
		typ, ok := entry["type"].(string)
		if !ok || typ == "" {
			return "", "", "", &Error{Code: InvalidParams, Message: "config option type is required"}
		}
		value := entry["value"]
		if typ == "id" {
			if _, ok := value.(string); !ok {
				return "", "", "", &Error{Code: InvalidParams, Message: "id config value must be a string"}
			}
		} else if typ == "boolean" {
			if _, ok := value.(bool); !ok {
				return "", "", "", &Error{Code: InvalidParams, Message: "boolean config value must be a boolean"}
			}
		}
	}
	apply := func(options []map[string]any) {
		for _, entry := range entries {
			id, _ := entry["configId"].(string)
			typ, _ := entry["type"].(string)
			value := entry["value"]
			for _, option := range options {
				optionType, _ := option["type"].(string)
				// ACP calls string selectors `type: id` in setup/set
				// requests, while the advertised catalog uses `type: select`.
				if typ == "id" && optionType == "select" {
					// normalized below; this is the compatible selector form.
				} else if option["configId"] != id || optionType != typ {
					continue
				}
				if option["configId"] != id {
					continue
				}
				valid := false
				if typ == "boolean" {
					// Boolean options are represented by their current value;
					// this runtime currently exposes none, but keep the rule
					// complete for custom catalogs.
					_, valid = value.(bool)
				} else if typ == "id" {
					v, _ := value.(string)
					if xs, ok := option["options"].([]map[string]any); ok {
						for _, x := range xs {
							if x["value"] == v {
								valid = true
							}
						}
					}
				}
				if !valid {
					continue // inapplicable entries are ignored
				}
				switch id {
				case "model":
					if v, ok := value.(string); ok {
						model = v
					}
				case "reasoning":
					if v, ok := value.(string); ok {
						reasoning = v
					}
				case "permission":
					if v, ok := value.(string); ok {
						permission = v
					}
				}
			}
		}
	}
	apply(h.availableConfigOptions(session.Snapshot{CWD: cwd, Model: model, Reasoning: reasoning, PermissionMode: permission}))
	// Model-dependent reasoning options can change after selecting a model.
	apply(h.availableConfigOptions(session.Snapshot{CWD: cwd, Model: model, Reasoning: reasoning, PermissionMode: permission}))
	return model, reasoning, permission, nil
}

func (h *EditorAdapter) setConfig(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Type      string `json:"type"`
		Value     any    `json:"value"`
	}
	if e := json.Unmarshal(raw, &p); e != nil {
		return nil, e
	}
	s, e := h.Manager.Get(p.SessionID)
	if e != nil {
		if errors.Is(e, os.ErrNotExist) {
			return nil, sessionError(e, p.SessionID)
		}
		return nil, e
	}
	// v1 omits type for string/select values; v2 uses type `id`.
	if p.Type != "" && p.Type != "id" || p.ConfigID != "model" && p.ConfigID != "reasoning" && p.ConfigID != "permission" {
		return nil, &Error{Code: InvalidParams, Message: "unsupported config option"}
	}
	v, ok := p.Value.(string)
	if !ok || v == "" && p.ConfigID == "model" {
		return nil, &Error{Code: InvalidParams, Message: "config value must be a string"}
	}
	model, reason := s.Model, s.Reasoning
	allowed := false
	opts := h.availableConfigOptions(s)
	for _, o := range opts {
		if o["configId"] == p.ConfigID {
			for _, x := range o["options"].([]map[string]any) {
				if x["value"] == v {
					allowed = true
				}
			}
		}
	}
	if !allowed && p.ConfigID == "model" {
		trimmed := strings.TrimSpace(v)
		slash := strings.IndexByte(trimmed, '/')
		if trimmed == v && slash > 0 && slash < len(trimmed)-1 && !strings.ContainsAny(trimmed, " \t\r\n") {
			allowed = true
		} else {
			return nil, &Error{Code: InvalidParams, Message: "invalid custom model ID: expected provider/model"}
		}
	}
	if !allowed {
		return nil, &Error{Code: InvalidParams, Message: "config value is not available"}
	}
	if p.ConfigID == "model" {
		if model != v {
			reason = ""
		}
		model = v
	} else if p.ConfigID == "reasoning" {
		reason = v
	} else {
		if e = h.Manager.SetPermissionMode(p.SessionID, v); e != nil {
			return nil, e
		}
	}
	if p.ConfigID != "permission" {
		if e = h.Manager.Configure(p.SessionID, model, reason); e != nil {
			return nil, e
		}
	}
	s, e = h.Manager.Get(p.SessionID)
	if e != nil {
		return nil, e
	}
	updated := h.configOptionsFor(ctx, s)
	// ACP v2 requires a changed configuration to be announced on the
	// requesting connection before (or together with) the response.  Keep the
	// notification scoped to this connection; other clients obtain the new
	// state when they resume/subscribe.
	if c := ConnFromContext(ctx); c != nil && c.ProtocolVersion() >= 2 {
		_ = c.Notify("session/update", map[string]any{"sessionId": p.SessionID, "update": map[string]any{
			"sessionUpdate": "config_option_update",
			"configOptions": updated,
		}})
	}
	return map[string]any{"configOptions": updated}, nil
}
