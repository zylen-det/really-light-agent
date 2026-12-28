package engine

import (
	"os"
	"path/filepath"
	"strings"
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

// builtinToolPrompt directs content search and file discovery through command
// using rg and fd, and encourages batching independent tool calls and edits.
const builtinToolPrompt = "Search file contents and find files via command using rg and fd, batching multiple searches into one compound command. Batch independent tool calls in one step to run in parallel; only sequence calls that depend on earlier results. Batch all changes to a file in one edit call (edits array), merging nearby edits without spanning large unchanged regions. Every edit changes line numbers and revision; take next line numbers and revision from the edit response, not an earlier read."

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