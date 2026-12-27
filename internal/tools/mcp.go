package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"charm.land/fantasy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/session"
)

const (
	maxToolNameLen        = 64
	mcpWarnToolThreshold  = 50
	mcpWarnTokenThreshold = 10000
)

type mcpAgentTool struct {
	info            fantasy.ToolInfo
	providerOptions fantasy.ProviderOptions
	eco             *ecosystem.Manager
	req             session.Request
	server          string
	toolName        string
	readOnly        bool
	destructive     bool
}

func (t *mcpAgentTool) Info() fantasy.ToolInfo                   { return t.info }
func (t *mcpAgentTool) ProviderOptions() fantasy.ProviderOptions { return t.providerOptions }
func (t *mcpAgentTool) SetProviderOptions(opts fantasy.ProviderOptions) {
	t.providerOptions = opts
}

// MCPAnnotations reports whether this is an MCP tool along with its
// readOnlyHint and destructiveHint metadata.
func (t *mcpAgentTool) MCPAnnotations() (isMCP, readOnly, destructive bool) {
	return true, t.readOnly, t.destructive
}

func (t *mcpAgentTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	args := map[string]any{}
	if strings.TrimSpace(call.Input) != "" {
		if err := json.Unmarshal([]byte(call.Input), &args); err != nil {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("invalid parameters: %s", err)), nil
		}
	}
	res, err := t.eco.CallMCP(ctx, t.req, t.server, t.toolName, args)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	out := formatMCPResult(res)
	if res != nil && res.IsError {
		if out == "" {
			out = "MCP tool returned an error"
		}
		return fantasy.NewTextErrorResponse(out), nil
	}
	return fantasy.NewTextResponse(out), nil
}

func formatMCPResult(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			if v.Text != "" {
				parts = append(parts, v.Text)
			}
		case *mcp.ImageContent:
			parts = append(parts, fmt.Sprintf("[image: %s (%d bytes)]", nonEmpty(v.MIMEType, "application/octet-stream"), len(v.Data)))
		case *mcp.AudioContent:
			parts = append(parts, fmt.Sprintf("[audio: %s (%d bytes)]", nonEmpty(v.MIMEType, "application/octet-stream"), len(v.Data)))
		case *mcp.ResourceLink:
			parts = append(parts, fmt.Sprintf("[resource: %s (%s)]", v.URI, nonEmpty(v.Name, v.MIMEType)))
		case *mcp.EmbeddedResource:
			if v.Resource != nil {
				if v.Resource.Text != "" {
					parts = append(parts, fmt.Sprintf("[resource %s]\n%s", v.Resource.URI, v.Resource.Text))
				} else {
					parts = append(parts, fmt.Sprintf("[resource %s (%d bytes)]", v.Resource.URI, len(v.Resource.Blob)))
				}
			} else {
				parts = append(parts, "[embedded resource]")
			}
		default:
			if b, err := json.Marshal(c); err == nil && len(b) > 0 {
				parts = append(parts, string(b))
			} else {
				parts = append(parts, "[non-text content]")
			}
		}
	}
	text := strings.Join(parts, "\n")
	if res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			structured := string(b)
			if text == "" {
				text = structured
			} else if text != structured {
				text += "\nStructuredContent: " + structured
			}
		}
	}
	if text == "" && len(res.Content) > 0 {
		text = "[non-text content]"
	}
	return text
}

func nonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

func (s *Set) mcpTools(ctx context.Context, req session.Request, usedNames map[string]bool) []fantasy.AgentTool {
	if s == nil || s.eco == nil {
		return nil
	}
	servers, serverWarnings, err := s.eco.EnabledMCPTools(ctx, req.SessionID)
	if err != nil {
		s.emitSessionWarning(req, fmt.Sprintf("MCP discovery failed: %v", err))
		return nil
	}
	for _, w := range serverWarnings {
		s.emitSessionWarning(req, w)
	}

	provider := providerFromModel(req.Model)
	var out []fantasy.AgentTool
	totalTokens := 0

	for _, srv := range servers {
		for _, t := range srv.Tools {
			if t == nil {
				continue
			}
			params, required, err := sanitizeMCPSchema(provider, t.InputSchema)
			if err != nil {
				s.emitSessionWarning(req, fmt.Sprintf("Dropped MCP tool %s/%s: %v", srv.Server, t.Name, err))
				continue
			}
			name := mcpToolName(srv.Server, t.Name, usedNames)
			desc := t.Description
			if desc == "" {
				desc = fmt.Sprintf("MCP tool %s from server %s", t.Name, srv.Server)
			}
			var readOnly, destructive bool
			if t.Annotations != nil {
				readOnly = t.Annotations.ReadOnlyHint
				if t.Annotations.DestructiveHint != nil {
					destructive = *t.Annotations.DestructiveHint
				}
			}
			tool := &mcpAgentTool{
				info: fantasy.ToolInfo{
					Name:        name,
					Description: desc,
					Parameters:  params,
					Required:    required,
				},
				eco:         s.eco,
				req:         req,
				server:      srv.Server,
				toolName:    t.Name,
				readOnly:    readOnly,
				destructive: destructive,
			}
			out = append(out, tool)
			totalTokens += estimateToolTokens(tool.info)
		}
	}

	if len(out) > mcpWarnToolThreshold || totalTokens > mcpWarnTokenThreshold {
		s.emitSessionWarning(req, fmt.Sprintf(
			"MCP schema warning: %d enabled tools (~%d tokens) exceed threshold (%d tools / %d tokens); context usage may increase",
			len(out), totalTokens, mcpWarnToolThreshold, mcpWarnTokenThreshold,
		))
	}
	return out
}

func (s *Set) emitSessionWarning(req session.Request, msg string) {
	if req.Warn == nil || msg == "" {
		return
	}
	if req.SessionID != "" {
		s.mu.Lock()
		if s.warned == nil {
			s.warned = make(map[string]map[string]bool)
		}
		seen := s.warned[req.SessionID]
		if seen == nil {
			seen = make(map[string]bool)
			s.warned[req.SessionID] = seen
		}
		if seen[msg] {
			s.mu.Unlock()
			return
		}
		seen[msg] = true
		s.mu.Unlock()
	}
	req.Warn(msg)
}

func estimateToolTokens(info fantasy.ToolInfo) int {
	pb, _ := json.Marshal(info.Parameters)
	rb, _ := json.Marshal(info.Required)
	chars := len(info.Name) + len(info.Description) + len(pb) + len(rb)
	return (chars + 3) / 4
}

func providerFromModel(model string) string {
	p, _, ok := strings.Cut(model, "/")
	if !ok {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "gemini", "google":
		return "google"
	case "anthropic":
		return "anthropic"
	case "openai", "codex", "openaicompat", "openai-compatible", "llamacpp", "llama.cpp":
		return "openai"
	default:
		return strings.ToLower(strings.TrimSpace(p))
	}
}

func mcpToolName(server, tool string, used map[string]bool) string {
	base := "mcp__" + sanitizeToolPart(server) + "__" + sanitizeToolPart(tool)
	hash := shortHash(server + "\x00" + tool)
	name := base
	if len(name) > maxToolNameLen {
		name = truncateWithHash(base, hash)
	}
	if !used[name] {
		used[name] = true
		return name
	}
	candidate := truncateWithHash(base, hash)
	for i := 2; used[candidate]; i++ {
		suffix := fmt.Sprintf("_%s_%d", hash, i)
		prefixMax := max(1, maxToolNameLen-len(suffix))
		prefix := base
		if len(prefix) > prefixMax {
			prefix = prefix[:prefixMax]
		}
		candidate = prefix + suffix
	}
	used[candidate] = true
	return candidate
}

func sanitizeToolPart(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "tool"
	}
	return b.String()
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

func truncateWithHash(base, hash string) string {
	suffix := "_" + hash
	prefixMax := max(1, maxToolNameLen-len(suffix))
	if len(base) > prefixMax {
		base = base[:prefixMax]
	}
	return base + suffix
}

func sanitizeMCPSchema(provider string, raw any) (map[string]any, []string, error) {
	if raw == nil {
		return map[string]any{}, []string{}, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid inputSchema: %w", err)
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		var boolSchema bool
		if json.Unmarshal(b, &boolSchema) == nil && boolSchema {
			return map[string]any{}, []string{}, nil
		}
		return nil, nil, errors.New("inputSchema must be a JSON Schema object")
	}
	if root == nil {
		return map[string]any{}, []string{}, nil
	}

	defs := extractDefs(root)
	visited := make(map[string]bool)
	resolved, err := resolveRefs(root, defs, visited, 0)
	if err != nil {
		return nil, nil, err
	}

	if hasTopLevelCombinator(resolved) {
		if provider == "anthropic" {
			return nil, nil, errors.New("Anthropic does not support top-level oneOf/anyOf/allOf in tool inputSchema")
		}
		if err := flattenRootCombinators(resolved, defs, visited); err != nil {
			return nil, nil, err
		}
	}

	if typ, ok := normalizeType(resolved["type"]); ok && typ != "" && typ != "object" {
		return nil, nil, fmt.Errorf("root inputSchema type %q must be object", typ)
	}

	rawProps, _ := resolved["properties"].(map[string]any)
	props := make(map[string]any, len(rawProps))
	for k, v := range rawProps {
		node, ok := v.(map[string]any)
		if !ok {
			continue
		}
		sanitized, err := sanitizeSchemaNode(node, defs, provider, visited, 0)
		if err != nil {
			return nil, nil, fmt.Errorf("property %q: %w", k, err)
		}
		props[k] = sanitized
	}

	required := filterRequired(resolved["required"], props)
	return props, required, nil
}

func extractDefs(root map[string]any) map[string]map[string]any {
	defs := make(map[string]map[string]any)
	for _, key := range []string{"$defs", "definitions"} {
		if m, ok := root[key].(map[string]any); ok {
			for k, v := range m {
				if vm, ok := v.(map[string]any); ok {
					defs["#/"+key+"/"+k] = vm
				}
			}
		}
	}
	return defs
}

func resolveRefs(node map[string]any, defs map[string]map[string]any, visited map[string]bool, depth int) (map[string]any, error) {
	if depth > 32 {
		return nil, errors.New("schema nesting depth exceeded")
	}
	ref, hasRef := node["$ref"].(string)
	if !hasRef {
		return maps.Clone(node), nil
	}
	if visited[ref] {
		return nil, fmt.Errorf("cyclic $ref %q", ref)
	}
	target, ok := defs[ref]
	if !ok {
		return nil, fmt.Errorf("unresolved $ref %q", ref)
	}
	visited[ref] = true
	defer delete(visited, ref)
	resolved, err := resolveRefs(target, defs, visited, depth+1)
	if err != nil {
		return nil, err
	}
	// Preserve sibling description if the referrer had one.
	if desc, ok := node["description"].(string); ok && desc != "" {
		if _, has := resolved["description"]; !has {
			resolved["description"] = desc
		}
	}
	return resolved, nil
}

func hasTopLevelCombinator(root map[string]any) bool {
	for _, k := range []string{"oneOf", "anyOf", "allOf"} {
		if _, ok := root[k]; ok {
			return true
		}
	}
	return false
}

func flattenRootCombinators(root map[string]any, defs map[string]map[string]any, visited map[string]bool) error {
	props, _ := root["properties"].(map[string]any)
	if props == nil {
		props = make(map[string]any)
	}
	reqSet := make(map[string]bool)
	for _, r := range toStringSlice(root["required"]) {
		reqSet[r] = true
	}

	if allOf, ok := root["allOf"].([]any); ok {
		for _, item := range allOf {
			m, ok := item.(map[string]any)
			if !ok {
				return errors.New("allOf branch must be an object schema")
			}
			rm, err := resolveRefs(m, defs, visited, 1)
			if err != nil {
				return err
			}
			if typ, ok := normalizeType(rm["type"]); ok && typ != "" && typ != "object" {
				return fmt.Errorf("allOf branch type %q must be object", typ)
			}
			if bp, ok := rm["properties"].(map[string]any); ok {
				for k, v := range bp {
					props[k] = v
				}
			}
			for _, r := range toStringSlice(rm["required"]) {
				reqSet[r] = true
			}
		}
		delete(root, "allOf")
	}

	for _, comb := range []string{"oneOf", "anyOf"} {
		branches, ok := root[comb].([]any)
		if !ok {
			continue
		}
		mergedAny := false
		for _, item := range branches {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			rm, err := resolveRefs(m, defs, visited, 1)
			if err != nil {
				return err
			}
			if typ, ok := normalizeType(rm["type"]); ok && typ == "null" {
				continue
			}
			if bp, ok := rm["properties"].(map[string]any); ok {
				for k, v := range bp {
					if _, exists := props[k]; !exists {
						props[k] = v
					}
					mergedAny = true
				}
			}
		}
		if !mergedAny && len(props) == 0 {
			return fmt.Errorf("top-level %s has no object properties", comb)
		}
		delete(root, comb)
	}

	root["properties"] = props
	var req []string
	for k := range reqSet {
		req = append(req, k)
	}
	slices.Sort(req)
	root["required"] = req
	return nil
}

func sanitizeSchemaNode(node map[string]any, defs map[string]map[string]any, provider string, visited map[string]bool, depth int) (map[string]any, error) {
	resolved, err := resolveRefs(node, defs, visited, depth)
	if err != nil {
		return nil, err
	}

	desc, _ := resolved["description"].(string)

	// Unwrap property-level oneOf/anyOf (especially nullable patterns).
	for _, comb := range []string{"anyOf", "oneOf"} {
		if branches, ok := resolved[comb].([]any); ok {
			picked := pickNonNullBranch(branches)
			if picked != nil {
				sanitized, err := sanitizeSchemaNode(picked, defs, provider, visited, depth+1)
				if err != nil {
					return nil, err
				}
				if desc != "" {
					if _, has := sanitized["description"]; !has {
						sanitized["description"] = desc
					}
				}
				return sanitized, nil
			}
		}
	}

	if typ, ok := normalizeType(resolved["type"]); ok && typ != "" {
		resolved["type"] = typ
	}
	if c, hasConst := resolved["const"]; hasConst {
		resolved["enum"] = []any{c}
		delete(resolved, "const")
		if _, hasType := resolved["type"]; !hasType {
			resolved["type"] = inferJSONType(c)
		}
	}

	if provider == "google" {
		for _, k := range []string{
			"additionalProperties", "$schema", "$id", "$defs", "definitions",
			"default", "title", "examples", "exclusiveMinimum", "exclusiveMaximum",
			"patternProperties", "unevaluatedProperties",
		} {
			delete(resolved, k)
		}
		if f, ok := resolved["format"].(string); ok && f != "enum" && f != "date-time" {
			delete(resolved, "format")
		}
	} else {
		for _, k := range []string{"$schema", "$id", "$defs", "definitions"} {
			delete(resolved, k)
		}
	}

	typ, _ := resolved["type"].(string)
	if typ == "object" {
		if rawProps, ok := resolved["properties"].(map[string]any); ok {
			cleanProps := make(map[string]any, len(rawProps))
			for k, v := range rawProps {
				if child, ok := v.(map[string]any); ok {
					sc, err := sanitizeSchemaNode(child, defs, provider, visited, depth+1)
					if err != nil {
						return nil, err
					}
					cleanProps[k] = sc
				}
			}
			resolved["properties"] = cleanProps
			if req := filterRequired(resolved["required"], cleanProps); len(req) > 0 {
				resolved["required"] = req
			} else {
				delete(resolved, "required")
			}
		}
	} else if typ == "array" {
		switch items := resolved["items"].(type) {
		case map[string]any:
			si, err := sanitizeSchemaNode(items, defs, provider, visited, depth+1)
			if err != nil {
				return nil, err
			}
			resolved["items"] = si
		case []any:
			if len(items) > 0 {
				if first, ok := items[0].(map[string]any); ok {
					si, err := sanitizeSchemaNode(first, defs, provider, visited, depth+1)
					if err != nil {
						return nil, err
					}
					resolved["items"] = si
				} else {
					resolved["items"] = map[string]any{"type": "string"}
				}
			} else {
				resolved["items"] = map[string]any{"type": "string"}
			}
		default:
			resolved["items"] = map[string]any{"type": "string"}
		}
	}

	if _, hasType := resolved["type"]; !hasType {
		resolved["type"] = "string"
	}
	return resolved, nil
}

func pickNonNullBranch(branches []any) map[string]any {
	for _, b := range branches {
		m, ok := b.(map[string]any)
		if !ok {
			continue
		}
		if typ, ok := normalizeType(m["type"]); ok && typ == "null" {
			continue
		}
		return m
	}
	return nil
}

func normalizeType(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t), true
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s != "null" && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s), true
			}
		}
		return "", false
	default:
		return "", false
	}
}

func inferJSONType(v any) string {
	switch v.(type) {
	case bool:
		return "boolean"
	case float64, int, int64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "string"
	}
}

func filterRequired(raw any, props map[string]any) []string {
	var out []string
	for _, k := range toStringSlice(raw) {
		if _, exists := props[k]; exists {
			out = append(out, k)
		}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func toStringSlice(v any) []string {
	switch xs := v.(type) {
	case []string:
		return xs
	case []any:
		out := make([]string, 0, len(xs))
		for _, x := range xs {
			if s, ok := x.(string); ok && !isBlank(s) {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func isBlank(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return !unicode.IsSpace(r) }) < 0
}
