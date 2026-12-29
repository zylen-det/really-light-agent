package engine

import (
	"os"
	"path/filepath"
	"strings"

	"charm.land/fantasy"
)

// agentFilenames are the project context files checked in each directory,
// in priority order: AGENTS.md first, AGENT.md as fallback.
var agentFilenames = []string{"AGENTS.md", "AGENT.md"}

// GlobalSystemContextPath returns the path to the user-editable global system
// prompt file stored in the state root.
func GlobalSystemContextPath(root string) string {
	return filepath.Join(root, "system.md")
}

// ReadGlobalSystemContext reads the global system prompt file. Returns empty
// string if the file does not exist or is empty.
func ReadGlobalSystemContext(root string) string {
	return readFileTrimmed(GlobalSystemContextPath(root))
}

// WriteGlobalSystemContext persists the global system prompt. An empty string
// deletes the file.
func WriteGlobalSystemContext(root string, content string) error {
	p := GlobalSystemContextPath(root)
	content = strings.TrimSpace(content)
	if content == "" {
		err := os.Remove(p)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content+"\n"), 0600)
}

// DiscoverAgentMD walks upward from cwd looking for AGENTS.md, falling back
// to AGENT.md in each directory. It returns the first file found and its
// content. If none is found, it returns "".
func DiscoverAgentMD(cwd string) string {
	if cwd == "" {
		return ""
	}
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return ""
	}
	for {
		for _, name := range agentFilenames {
			if content := readFileTrimmed(filepath.Join(dir, name)); content != "" {
				return content
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

type builtinToolPromptEntry struct {
	name string
	desc string
}

var builtinToolPromptOrder = []builtinToolPromptEntry{
	{
		name: "read",
		desc: "Read file contents",
	},
	{
		name: "bash",
		desc: "Execute bash commands (ls, grep, find, etc.)",
	},
	{
		name: "edit",
		desc: "Make precise file edits with exact text replacement, including multiple disjoint edits in one call",
	},
	{
		name: "write",
		desc: "Create or overwrite files",
	},
	{
		name: "web_fetch",
		desc: "Fetch a public HTTP(S) page with bounded output.",
	},
	{
		name: "web_search",
		desc: "Search the web for current information.",
	},
	{
		name: "browser",
		desc: "Use a browser: open a URL, snapshot page text, screenshot to a PNG file, click or type. Open a page before other actions; screenshot returns a file path, not an image the model can see.",
	},
}

// buildBuiltinToolPrompt assembles the system prompt with only the tools
// actually enabled for the current run, following pi's structured layout.
func buildBuiltinToolPrompt(ts []fantasy.AgentTool, model, provider, cwd string) string {
	if len(ts) == 0 {
		return ""
	}
	present := make(map[string]fantasy.ToolInfo, len(ts))
	for _, t := range ts {
		info := t.Info()
		present[info.Name] = info
	}
	var lines []string
	emitted := make(map[string]bool, len(ts))
	for _, entry := range builtinToolPromptOrder {
		if _, ok := present[entry.name]; ok {
			lines = append(lines, "- "+entry.name+": "+entry.desc)
			emitted[entry.name] = true
		}
	}
	for _, t := range ts {
		info := t.Info()
		if emitted[info.Name] {
			continue
		}
		desc := strings.TrimSpace(info.Description)
		if desc != "" {
			lines = append(lines, "- "+info.Name+": "+desc)
		} else {
			lines = append(lines, "- "+info.Name)
		}
	}

	var rules []string
	if _, ok := present["bash"]; ok {
		rules = append(rules, "- Use bash for file operations like ls, rg, find")
	}
	if _, ok := present["read"]; ok {
		rules = append(rules, "- Use read to examine files instead of cat or sed.")
	}
	if _, ok := present["edit"]; ok {
		rules = append(rules,
			"- Use edit for targeted changes. Batch changes to one file in a single call.",
			"- Each edits[].oldText must exactly and uniquely match the original file. Keep matches short and non-overlapping; merge nearby changes without including large unchanged regions.",
		)
	}
	if _, ok := present["write"]; ok {
		rules = append(rules, "- Use write only for new files or complete rewrites.")
	}
	rules = append(rules,
		"- Be concise in your responses",
		"- Show file paths clearly when working with files",
	)

	var sections []string
	sections = append(sections, "You are a coding assistant running inside rla, a coding agent harness. Help users inspect files, run commands, and modify code.")
	sections = append(sections, "<tools>\n"+strings.Join(lines, "\n")+"\n\nAdditional tools may be available.\n</tools>")
	sections = append(sections, "<rules>\n"+strings.Join(rules, "\n")+"\n</rules>")
	if model != "" {
		sections = append(sections, "<model>\nYou are powered by the model "+model+" (id: "+model+", provider: "+provider+").\n</model>")
	}
	if cwd != "" {
		sections = append(sections, "<cwd>\n"+strings.ReplaceAll(cwd, "\\", "/")+"\n</cwd>")
	}
	return strings.Join(sections, "\n\n")
}

// systemContext combines global and project context into a single system
// prompt string. Returns empty if neither source has content.
func systemContext(root, cwd string) string {
	var parts []string
	if global := ReadGlobalSystemContext(root); global != "" {
		parts = append(parts, global)
	}
	if project := DiscoverAgentMD(cwd); project != "" {
		parts = append(parts, project)
	}
	return strings.Join(parts, "\n\n")
}

func readFileTrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}