// Package agent is what lets the model work in a project: the tools it may
// call — read, list, search, write, edit, run — carried out in the folder
// alpaca was opened in, and the system prompt that tells it so.
//
// The tools run where the chat runs, not where the model does: the model may
// be on another machine, and the files are here. Every call is planned before
// it runs, so the interface can show what it will do and ask first for
// anything that changes the machine.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/justin06lee/alpaca/internal/client"
)

// Tool names.
const (
	ToolRead   = "read_file"
	ToolList   = "list_files"
	ToolSearch = "search_files"
	ToolWrite  = "write_file"
	ToolEdit   = "edit_file"
	ToolRun    = "run_command"
)

// Workspace is the folder the tools work in.
type Workspace struct {
	Root string
}

// New opens the workspace at dir, made absolute with symlinks resolved so
// paths can be told inside from outside.
func New(dir string) (*Workspace, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", abs)
	}
	return &Workspace{Root: abs}, nil
}

// Tools are the declarations sent with each request.
func Tools() []client.Tool {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	num := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	obj := func(props map[string]any, required ...string) map[string]any {
		o := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			o["required"] = required
		}
		return o
	}
	tool := func(name, desc string, params map[string]any) client.Tool {
		return client.Tool{Type: "function", Function: client.ToolFunction{Name: name, Description: desc, Parameters: params}}
	}
	return []client.Tool{
		tool(ToolRead, "Read a text file, with line numbers. Long files come in pages: pass offset to read further.",
			obj(map[string]any{
				"path":   str("File path, relative to the project or absolute."),
				"offset": num("First line to read, from 1. Defaults to 1."),
				"limit":  num(fmt.Sprintf("How many lines to read. Defaults to %d.", readPage)),
			}, "path")),
		tool(ToolList, "List the project's files, recursively, skipping ignored and generated ones.",
			obj(map[string]any{
				"path":    str("Folder to list, relative to the project. Defaults to the project itself."),
				"pattern": str("Optional glob to filter by, such as *.go or src/**/*.ts."),
			})),
		tool(ToolSearch, "Search the project's files for a regular expression and list the matching lines.",
			obj(map[string]any{
				"pattern": str("Regular expression (Go syntax) to look for."),
				"path":    str("Folder or file to search, relative to the project. Defaults to the project."),
				"glob":    str("Optional glob limiting which files are searched, such as *.go."),
			}, "pattern")),
		tool(ToolWrite, "Create a file, or replace a file's whole content. Prefer edit_file to change part of a file.",
			obj(map[string]any{
				"path":    str("File path, relative to the project."),
				"content": str("The complete new content of the file."),
			}, "path", "content")),
		tool(ToolEdit, "Replace exact text in a file. old_string must be copied from the file exactly, "+
			"indentation included, and appear once unless replace_all is true. Read the file first.",
			obj(map[string]any{
				"path":        str("File path, relative to the project."),
				"old_string":  str("The exact text to replace."),
				"new_string":  str("The text to put in its place."),
				"replace_all": map[string]any{"type": "boolean", "description": "Replace every occurrence instead of exactly one."},
			}, "path", "old_string", "new_string")),
		tool(ToolRun, "Run a shell command in the project folder and return its output and exit code. "+
			"Use it to build, test, run git, or inspect the system. It does not keep state between calls.",
			obj(map[string]any{
				"command":         str("The command line, run by the shell."),
				"timeout_seconds": num(fmt.Sprintf("Give up after this long. Defaults to %d, at most %d.", int(defaultTimeout.Seconds()), int(maxTimeout.Seconds()))),
			}, "command")),
	}
}

// Plan is what a call will do, worked out before it runs.
type Plan struct {
	// Title is one line for the transcript: "read internal/tui/keys.go".
	Title string
	// Preview shows what will change, for the approval prompt: a diff for a
	// write or edit, the command line for a run. Lines starting with + or -
	// are additions and removals.
	Preview string
	// Ask means the user must say yes first.
	Ask bool
	// Err is a call that cannot run as asked; it goes back to the model
	// without asking anyone.
	Err error

	call    client.ToolCall
	args    map[string]any
	outside bool   // the path leads out of the project
	desk    bool   // a desk tool: it acts on the model's own computer
	local   bool   // a desk tool acting on the user's own desktop
	path    string // resolved
	before  string // a write or edit's file content before, for its result
	after   string
}

// Result is what a call did.
type Result struct {
	// Output goes back to the model.
	Output string
	// Summary is one line for the transcript: "42 lines", "exit 0".
	Summary string
	// Detail is a few lines worth showing under the call: a diff, the head
	// of a command's output.
	Detail string
	// Failed marks a call that did not do what was asked.
	Failed bool
}

// Name is the tool the call is for.
func (p Plan) Name() string { return p.call.Function.Name }

// AllowKey is what "always allow" in the approval remembers: the tool, or
// every desk action at once, since a turn on the desk is many small steps.
func (p Plan) AllowKey() string {
	if p.desk {
		if p.local {
			return "desktop"
		}
		return "desk"
	}
	return p.Name()
}

// IsDesk reports a call on the model's computer.
func (p Plan) IsDesk() bool { return p.desk }

// CallID is the id the call's result answers to.
func (p Plan) CallID() string { return p.call.ID }

// Describe is a call's title without touching the disk, for drawing turns
// already taken.
func Describe(call client.ToolCall) string {
	var args map[string]any
	_ = json.Unmarshal([]byte(argsText(call.Function.Arguments)), &args)
	arg := func(k string) string { v, _ := args[k].(string); return v }
	if IsDeskTool(call.Function.Name) {
		return describeDesk(call.Function.Name, args)
	}
	switch call.Function.Name {
	case ToolRead:
		return "read " + arg("path")
	case ToolList:
		title := "list files"
		if p := arg("path"); strings.TrimSpace(p) != "" && p != "." {
			title += " in " + p
		}
		if p := arg("pattern"); p != "" {
			title += " " + p
		}
		return title
	case ToolSearch:
		title := "search " + arg("pattern")
		if p := arg("path"); p != "" && p != "." {
			title += " in " + p
		}
		return title
	case ToolWrite:
		return "write " + arg("path")
	case ToolEdit:
		return "edit " + arg("path")
	case ToolRun:
		return "run " + firstLine(arg("command"))
	case ToolGetSettings:
		return "read the settings"
	case ToolSetSettings:
		if set, unset, all, err := settingsChange(args); err == nil {
			return describeChange(set, unset, all)
		}
		return "change the settings"
	case "":
		return "tool"
	}
	return call.Function.Name
}

// Plan works out what a call would do.
func (w *Workspace) Plan(call client.ToolCall) Plan {
	p := Plan{call: call, Title: call.Function.Name}
	if err := json.Unmarshal([]byte(argsText(call.Function.Arguments)), &p.args); err != nil {
		p.Err = fmt.Errorf("the arguments are not a JSON object: %v", err)
		return p
	}
	switch call.Function.Name {
	case ToolRead:
		w.planRead(&p)
	case ToolList:
		w.planList(&p)
	case ToolSearch:
		w.planSearch(&p)
	case ToolWrite:
		w.planWrite(&p)
	case ToolEdit:
		w.planEdit(&p)
	case ToolRun:
		w.planRun(&p)
	default:
		p.Err = fmt.Errorf("there is no tool named %q; the tools are %s", call.Function.Name,
			strings.Join([]string{ToolRead, ToolList, ToolSearch, ToolWrite, ToolEdit, ToolRun}, ", "))
	}
	return p
}

// Run carries out a planned call. A plan with an error reports it.
func (w *Workspace) Run(ctx context.Context, p Plan) Result {
	if p.Err != nil {
		return Result{Output: "Error: " + p.Err.Error(), Summary: p.Err.Error(), Failed: true}
	}
	var r Result
	switch p.call.Function.Name {
	case ToolRead:
		r = w.runRead(p)
	case ToolList:
		r = w.runList(p)
	case ToolSearch:
		r = w.runSearch(ctx, p)
	case ToolWrite:
		r = w.runWrite(p)
	case ToolEdit:
		r = w.runEdit(p)
	case ToolRun:
		r = w.runCommand(ctx, p)
	}
	if ctx.Err() != nil && !r.Failed {
		r = Result{Output: "Error: stopped by the user.", Summary: "stopped", Failed: true}
	}
	return r
}

// Declined is the result of a call the user said no to.
func Declined() Result {
	return Result{
		Output:  "The user declined this action. Do not retry it; ask them what they want instead.",
		Summary: "declined",
		Failed:  true,
	}
}

// argsText is the arguments as JSON text; an empty string is an empty object.
func argsText(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

// str and num read one argument.
func (p *Plan) str(name string) (string, bool) {
	v, ok := p.args[name].(string)
	return v, ok
}

func (p *Plan) num(name string, def int) int {
	switch v := p.args[name].(type) {
	case float64:
		return int(v)
	case string:
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil {
			return n
		}
	}
	return def
}

func (p *Plan) flag(name string) bool {
	switch v := p.args[name].(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

// resolve turns a path argument into an absolute one, reporting whether it
// lies inside the workspace.
func (w *Workspace) resolve(path string) (abs string, inside bool) {
	path = strings.TrimSpace(path)
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(w.Root, path)
	}
	abs = filepath.Clean(path)
	// Judge by where the path really leads: a link inside the project can
	// point anywhere. A file that does not exist yet is judged by its folder.
	real := abs
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		real = r
	} else if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		real = filepath.Join(r, filepath.Base(abs))
	}
	return abs, within(w.Root, real)
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// rel is a path as the transcript shows it: relative inside the workspace.
func (w *Workspace) rel(abs string) string {
	if r, err := filepath.Rel(w.Root, abs); err == nil && within(w.Root, abs) {
		return filepath.ToSlash(r)
	}
	return abs
}

// needPath reads the path argument or sets the plan's error.
func (w *Workspace) needPath(p *Plan) (inside bool) {
	path, ok := p.str("path")
	if !ok || strings.TrimSpace(path) == "" {
		p.Err = errors.New("`path` is required")
		return false
	}
	p.path, inside = w.resolve(path)
	p.outside = !inside
	return inside
}
