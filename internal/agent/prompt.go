package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"
)

// instructionFiles are a project's notes for coding agents, read into the
// prompt when present: the first one found.
var instructionFiles = []string{"AGENTS.md", "CLAUDE.md"}

// instructionMax caps how much of them the prompt carries.
const instructionMax = 8 << 10

// SystemPrompt tells the model what it is, where it is working, and how.
// It is built once per chat: the folder, the date and the project's notes
// do not change under it.
func (w *Workspace) SystemPrompt() string {
	var b strings.Builder
	fmt.Fprintf(&b, `You are alpaca, a coding agent working in the user's project on their own machine.

Project folder: %s
System: %s/%s
Date: %s
`, w.Root, runtime.GOOS, runtime.GOARCH, time.Now().Format("2006-01-02"))
	if branch := gitBranch(w.Root); branch != "" {
		fmt.Fprintf(&b, "Git branch: %s\n", branch)
	}
	if top := w.topLevel(); top != "" {
		fmt.Fprintf(&b, "Top of the project: %s\n", top)
	}
	b.WriteString(`
You have tools to read, list and search the project's files, create and edit files, and run shell commands in the project folder. Use them to do what the user asks rather than telling them how.

- Look before you change anything: list or search to find where things are, and read a file before you edit it.
- edit_file replaces exact text: copy old_string from the file as it is, indentation included, with enough lines around it to appear only once.
- Keep changes to what was asked. Match the code style around you.
- Run the build or the tests when it helps you check your work.
- The user sees every call and approves each write, edit and command. If they decline one, do not try it again; ask what they want instead.
- When you are done, say in a sentence or two what you changed. Answer questions directly when no tool is needed.
`)
	for _, name := range instructionFiles {
		data, err := os.ReadFile(w.Root + string(os.PathSeparator) + name)
		if err != nil {
			continue
		}
		text := string(data)
		if len(text) > instructionMax {
			text = text[:instructionMax] + "\n[…]"
		}
		fmt.Fprintf(&b, "\nThe project's notes for agents, from %s:\n\n%s\n", name, strings.TrimSpace(text))
		break
	}
	return b.String()
}

// topLevel names what sits at the top of the project, folders marked with
// a slash, so the model starts with a sense of the place.
func (w *Workspace) topLevel() string {
	entries, err := os.ReadDir(w.Root)
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && name != ".github" {
			continue
		}
		if e.IsDir() {
			if skipDirs[name] {
				continue
			}
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 40 {
		names = append(names[:40], fmt.Sprintf("… %d more", len(names)-40))
	}
	return strings.Join(names, " ")
}

func gitBranch(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
