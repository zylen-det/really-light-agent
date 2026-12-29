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
		desc: "Read the contents of a file instead of cat or sed. Output is truncated to 2000 lines or 50KB (whichever is hit first). Use start/end for large files, byte_offset/byte_limit to continue.",
	},
	{
		name: "command",
		desc: "Execute a shell command in the current working directory, e.g. ls, grep, find. Returns stdout and stderr. Output is truncated to 50KB. If truncated, full output is saved to a log file. background=true runs it in the background and returns a /ps ID.",
	},
	{
		name: "edit",
		desc: "Edit a single file using exact text replacement via edits:[{oldText,newText}] (length-1 array for one change). Batch all changes to a file in one call. Every oldText must match a unique, non-overlapping region of the original file (add context if duplicate; insert via surrounding lines; \"\" deletes). Merge nearby changes; do not include large unchanged regions.",
	},
	{
		name: "write",
		desc: "Create or overwrite a file. Use only for new files or complete rewrites.",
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
// actually enabled for the current run.
func buildBuiltinToolPrompt(ts []fantasy.AgentTool) string {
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
	return "You are an assistant running inside rla, a lightweight agent harness. Complete the user's task, verify the result as appropriate, then finish. You have the following tools:\n\n<tools>\n" +
		strings.Join(lines, "\n") +
		"\n</tools>\n\nBatch independent tool calls in one step to run in parallel; sequence only dependent calls."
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