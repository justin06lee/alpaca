package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/justin06lee/alpaca/internal/client"
)

// The desk tools give the model a computer of its own: a desk, a small
// Linux VM with a screen, Chromium and a terminal, on a hollow host the user
// runs, reached through bangboo's desks library. They are bangboo's own tools under names
// that keep them apart from the project's (desk_shell, not run_command), with
// descriptions cut down for small local models, and they are sent only in a
// chat that has the computer switched on.
//
// The desk is not the user's machine, so under auto edits the model acts on
// it freely; under ask each action waits for a yes, which "always" turns
// into a yes for the rest of the chat. The user's own desktop, which bangboo
// reaches only while they share it, always asks short of yolo.
const (
	ToolDeskNew       = "desk_new"
	ToolDeskClose     = "desk_close"
	ToolDeskView      = "desk_view"
	ToolDeskScreen    = "desk_screen"
	ToolDeskOpen      = "desk_open"
	ToolDeskPage      = "desk_page"
	ToolDeskClick     = "desk_click"
	ToolDeskType      = "desk_type"
	ToolDeskShell     = "desk_shell"
	ToolDeskReadFile  = "desk_read_file"
	ToolDeskWriteFile = "desk_write_file"
)

// deskOutputMax caps what one desk call hands back to the model: a page can
// run long and a local model's context is small.
const deskOutputMax = 8000

// Desk is the computer the desk tools drive.
type Desk interface {
	// Call runs one of bangboo's tools.
	Call(ctx context.Context, tool string, args map[string]any) (DeskAnswer, error)
	// OnOwnDesktop reports that the current desk is the user's own
	// desktop rather than a VM.
	OnOwnDesktop() bool
}

// DeskAnswer is what a desk call came back with. Screens are the files its
// screenshots were saved to.
type DeskAnswer struct {
	Text    string
	Screens []string
	Failed  bool
}

// deskTool is one desk tool: what bangboo calls it, which of its arguments
// pass through, and whether it only looks.
type deskTool struct {
	name, bangboo string
	args          []string
	looks         bool
	desc          string
	params        map[string]any
}

var deskTools = func() []deskTool {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	num := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	boolean := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	point := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "number"}, "minItems": 2, "maxItems": 2, "description": desc}
	}
	obj := func(props map[string]any, required ...string) map[string]any {
		o := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			o["required"] = required
		}
		return o
	}
	return []deskTool{
		{name: ToolDeskNew, bangboo: "desk_new", args: []string{"name", "host", "mem_mb"},
			desc: "Start your desk — a Linux VM with a screen, Chromium, a terminal, python3 and git — or reattach to it if it is running. Takes about 20 seconds. Call it before the other desk tools.",
			params: obj(map[string]any{
				"name":   str("A name to find it by later. Leave out for this chat's desk."),
				"mem_mb": num("Memory in MB (default 768; 1536 for heavy web apps)."),
			})},
		{name: ToolDeskOpen, bangboo: "browser_open", args: []string{"url", "new_tab"},
			desc: "Open a URL in the desk's browser and return the page as text, with its links, buttons and fields numbered.",
			params: obj(map[string]any{
				"url":     str(`The address; "example.com" means https://example.com.`),
				"new_tab": boolean("Open it in a new tab."),
			}, "url")},
		{name: ToolDeskPage, bangboo: "browser_read", args: []string{"offset", "max_chars"}, looks: true,
			desc: "Read the page now in the desk's browser as text with numbered elements. Long pages come in parts: pass the offset the answer gives.",
			params: obj(map[string]any{
				"offset":    num("Start this many characters in (default 0)."),
				"max_chars": num("How much text (default 6000)."),
			})},
		{name: ToolDeskClick, bangboo: "browser_click", args: []string{"index"},
			desc:   "Click a numbered element from the last desk_open or desk_page. Answers with the page afterwards, renumbered.",
			params: obj(map[string]any{"index": num("The element's number.")}, "index")},
		{name: ToolDeskType, bangboo: "browser_type", args: []string{"index", "text", "submit", "clear"},
			desc: "Type into a numbered field from the last read, replacing what is there. {{name}}, {{name.username}} and {{name.totp}} type the user's stored login called name without you seeing it.",
			params: obj(map[string]any{
				"index":  num("The field's number."),
				"text":   str("What to type."),
				"submit": boolean("Press Enter afterwards, to search or log in."),
			}, "index", "text")},
		{name: ToolDeskScreen, bangboo: "computer", args: []string{"action", "coordinate", "start_coordinate", "text", "scroll_direction", "scroll_amount", "duration", "region"},
			desc: "Use the desk's screen with the mouse and keyboard, for what is not a web page. Each action answers with a screenshot. Coordinates are pixels in the screenshots (1280x800).",
			params: obj(map[string]any{
				"action": map[string]any{"type": "string", "description": "What to do.", "enum": []string{
					"screenshot", "left_click", "double_click", "right_click", "mouse_move", "left_click_drag",
					"scroll", "type", "key", "wait", "zoom", "cursor_position"}},
				"coordinate":       point("[x, y] to click, move to or scroll at."),
				"start_coordinate": point("[x, y] where a drag starts."),
				"text":             str("For type, the text. For key, key names such as Return, Tab, ctrl+l."),
				"scroll_direction": map[string]any{"type": "string", "enum": []string{"up", "down", "left", "right"}},
				"scroll_amount":    num("Wheel notches to scroll (default 3)."),
				"duration":         map[string]any{"type": "number", "description": "Seconds, for wait."},
			}, "action")},
		{name: ToolDeskShell, bangboo: "shell", args: []string{"command", "background", "timeout_s", "cwd"},
			desc: "Run a shell command on the desk (Alpine Linux, user bot, passwordless sudo, apk for packages) and return its output. Start GUI programs and servers with background.",
			params: obj(map[string]any{
				"command":    str("The command line, for /bin/sh."),
				"background": boolean("Start it and return at once."),
				"timeout_s":  num("Give up after this many seconds (default 60, at most 600)."),
			}, "command")},
		{name: ToolDeskReadFile, bangboo: "file_read", args: []string{"path", "offset", "limit"}, looks: true,
			desc: "Read a text file on the desk. Relative paths are under /home/bot.",
			params: obj(map[string]any{
				"path":   str("The file on the desk."),
				"offset": num("First line, from 0."),
			}, "path")},
		{name: ToolDeskWriteFile, bangboo: "file_write", args: []string{"path", "content"},
			desc: "Write a text file on the desk, replacing it if it exists. Relative paths are under /home/bot.",
			params: obj(map[string]any{
				"path":    str("The file on the desk."),
				"content": str("Its whole new content."),
			}, "path", "content")},
		{name: ToolDeskView, bangboo: "desk_view", looks: true,
			desc:   "A link for the user to watch the desk live and take it over, for a step that needs a person (a CAPTCHA, a code, a payment). While they have it your actions wait.",
			params: obj(map[string]any{})},
		{name: ToolDeskClose, bangboo: "desk_close", args: []string{"desk"},
			desc:   "Stop the desk and delete everything on it, when the user asks. It closes by itself when the chat ends.",
			params: obj(map[string]any{"desk": str("Which desk, by name. Leave out for the current one.")})},
	}
}()

func findDeskTool(name string) (deskTool, bool) {
	for _, t := range deskTools {
		if t.name == name {
			return t, true
		}
	}
	return deskTool{}, false
}

// IsDeskTool reports one of the desk tools.
func IsDeskTool(name string) bool {
	_, ok := findDeskTool(name)
	return ok
}

// DeskTools are the declarations sent while the computer is on.
func DeskTools() []client.Tool {
	out := make([]client.Tool, 0, len(deskTools))
	for _, t := range deskTools {
		out = append(out, client.Tool{Type: "function", Function: client.ToolFunction{Name: t.name, Description: t.desc, Parameters: t.params}})
	}
	return out
}

// DeskPrompt is what the system prompt adds while the computer is on. host
// is the machine the desk runs on, as the user knows it, or "" when the
// host is left to whichever has room.
func DeskPrompt(host string) string {
	where, names := "a machine the user runs", `"the computer", "your computer" or "the desk"`
	if host != "" {
		where = "the user's machine called " + host
		names = `"the computer", "your computer", "the desk" or "` + host + `"`
	}
	return `
You also have a computer of your own: a desk, a small Linux VM with a screen, Chromium and a terminal, running on ` + where + `. It is not the project folder; the desk_ tools act on it, the other tools on the project.
- When the user says ` + names + `, they mean this desk. Use the desk_ tools for it; do not look for those words in the project's files.
- desk_new first (about 20 seconds); after that every desk_ tool works on it.
- To show the user the desk's screen, call desk_screen with action "screenshot": the picture is saved on their machine and you are given its path to tell them. desk_view gives them a link to watch the desk live.
- For web pages use desk_open, desk_page, desk_click and desk_type: pages come back as text with numbered elements. Use desk_screen only for what is not a web page.
- desk_shell runs commands on the desk; use it to install things, fetch files and run programs there.
- To log in, never ask for a password: type {{name.username}} and {{name}} for a login the user stored, and ask them for its name if you do not know it.
- The desk stays up for the whole chat and closes when the chat ends; there is no need to close it yourself.
`
}

// PlanDesk works out a desk call. Calls that only look never ask short of
// ask all; the rest ask under ask, and on the user's own desktop under
// auto edits too.
func PlanDesk(call client.ToolCall, d Desk) Plan {
	p := Plan{call: call, Title: call.Function.Name, desk: true}
	if err := json.Unmarshal([]byte(argsText(call.Function.Arguments)), &p.args); err != nil {
		p.Err = fmt.Errorf("the arguments are not a JSON object: %v", err)
		return p
	}
	t, ok := findDeskTool(call.Function.Name)
	if !ok {
		p.Err = fmt.Errorf("there is no desk tool named %q", call.Function.Name)
		return p
	}
	if d == nil {
		p.Err = fmt.Errorf("the computer is not set up here: tell the user to add a hollow host with /computer add <connect code>")
		return p
	}
	for _, need := range requiredArgs(t) {
		if v, present := p.args[need]; !present || v == "" {
			p.Err = fmt.Errorf("`%s` is required", need)
			return p
		}
	}
	host, _ := p.str("host")
	p.local = d.OnOwnDesktop() || strings.EqualFold(strings.TrimSpace(host), "local")
	p.Title = describeDesk(t.name, p.args)
	p.Preview = deskPreview(t.name, p.args)
	p.Ask = !t.looks || p.local
	return p
}

// RunDesk carries out a planned desk call.
func RunDesk(ctx context.Context, p Plan, d Desk) Result {
	if p.Err != nil {
		return Result{Output: "Error: " + p.Err.Error(), Summary: p.Err.Error(), Failed: true}
	}
	t, _ := findDeskTool(p.Name())
	args := map[string]any{}
	for _, k := range t.args {
		if v, ok := p.args[k]; ok {
			args[k] = v
		}
	}
	ans, err := d.Call(ctx, t.bangboo, args)
	if ctx.Err() != nil {
		return Result{Output: "Error: stopped by the user.", Summary: "stopped", Failed: true}
	}
	if err != nil {
		return Result{Output: "Error: " + err.Error(), Summary: firstLine(err.Error()), Failed: true}
	}
	text := deskWords.Replace(strings.TrimSpace(ans.Text))
	out := text
	if len(out) > deskOutputMax {
		cut := deskOutputMax
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut] + "\n[… cut here; ask for less, or read on with an offset]"
	}
	for _, path := range ans.Screens {
		out += "\n[A screenshot of the desk was saved on the user's machine at " + path + " — tell them that path if they asked to see the screen. You cannot see images yourself: read web pages with desk_page, and check other results with desk_shell.]"
	}
	if ans.Failed {
		out = "Error: " + out
	}
	r := Result{Output: strings.TrimSpace(out), Failed: ans.Failed}
	r.Summary = deskSummary(t.name, text, ans)
	switch {
	case ans.Failed:
		r.Detail = headLines(text, 6)
	case t.name == ToolDeskShell:
		// bangboo leads with the exit status, which is the summary.
		_, rest, _ := strings.Cut(text, "\n")
		r.Detail = headLines(rest, 6)
	case t.name == ToolDeskReadFile:
		_, rest, _ := strings.Cut(text, "\n")
		r.Detail = headLines(rest, 6)
	case t.name == ToolDeskView:
		// The link is for the user: it goes where they can see it.
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "http") {
				r.Detail = strings.TrimSpace(line)
			}
		}
	}
	if len(ans.Screens) > 0 {
		r.Detail = strings.TrimSpace(r.Detail + "\n" + "screenshot: " + ans.Screens[len(ans.Screens)-1])
	}
	return r
}

func requiredArgs(t deskTool) []string {
	req, _ := t.params["required"].([]string)
	return req
}

// describeDesk is a desk call's one line for the transcript.
func describeDesk(name string, args map[string]any) string {
	arg := func(k string) string {
		switch v := args[k].(type) {
		case string:
			return v
		case float64:
			return fmt.Sprint(int(v))
		case nil:
			return ""
		default:
			return fmt.Sprint(v)
		}
	}
	title := ""
	switch name {
	case ToolDeskNew:
		title = "start the desk"
		if strings.EqualFold(arg("host"), "local") {
			return "desk: use your own desktop"
		}
		if n := arg("name"); n != "" {
			title += " " + n
		}
	case ToolDeskClose:
		title = "close the desk"
		if n := arg("desk"); n != "" {
			title += " " + n
		}
	case ToolDeskView:
		title = "live view link"
	case ToolDeskOpen:
		title = "open " + arg("url")
	case ToolDeskPage:
		title = "read the page"
	case ToolDeskClick:
		title = "click element " + arg("index")
	case ToolDeskType:
		title = fmt.Sprintf("type %q into element %s", clip(arg("text"), 40), arg("index"))
	case ToolDeskScreen:
		title = describeScreen(arg)
	case ToolDeskShell:
		title = "run " + firstLine(arg("command"))
	case ToolDeskReadFile:
		title = "read " + arg("path")
	case ToolDeskWriteFile:
		title = "write " + arg("path")
	default:
		title = name
	}
	return "desk: " + title
}

func describeScreen(arg func(string) string) string {
	action := arg("action")
	at := func() string {
		if c, ok := pointText(arg("coordinate")); ok {
			return " at " + c
		}
		return ""
	}
	switch action {
	case "left_click":
		return "click" + at()
	case "double_click":
		return "double-click" + at()
	case "right_click":
		return "right-click" + at()
	case "mouse_move":
		return "move the pointer" + at()
	case "left_click_drag":
		return "drag" + at()
	case "type":
		return fmt.Sprintf("type %q", clip(arg("text"), 40))
	case "key":
		return "press " + arg("text")
	case "scroll":
		dir := arg("scroll_direction")
		if dir == "" {
			dir = "down"
		}
		return "scroll " + dir + at()
	case "wait":
		return "wait"
	case "zoom":
		return "zoom in"
	case "cursor_position":
		return "where is the pointer"
	case "", "screenshot":
		return "screenshot"
	}
	return action
}

// pointText reads "[640 400]" as fmt prints a coordinate list.
func pointText(s string) (string, bool) {
	s = strings.Trim(s, "[]")
	f := strings.Fields(strings.ReplaceAll(s, ",", " "))
	if len(f) != 2 {
		return "", false
	}
	return f[0] + "," + f[1], true
}

// deskPreview is what the approval shows beyond the title.
func deskPreview(name string, args map[string]any) string {
	s := func(k string) string { v, _ := args[k].(string); return v }
	switch name {
	case ToolDeskShell:
		return s("command")
	case ToolDeskType:
		return s("text")
	case ToolDeskWriteFile:
		return headLines(s("content"), 12)
	case ToolDeskScreen:
		if s("action") == "type" {
			return s("text")
		}
	}
	return ""
}

// deskWords puts bangboo's names for its tools, as its answers use them,
// into the names the model knows them by.
var deskWords = strings.NewReplacer(
	"browser_open", ToolDeskOpen, "browser_read", ToolDeskPage,
	"browser_click", ToolDeskClick, "browser_type", ToolDeskType,
	"file_read", ToolDeskReadFile, "file_write", ToolDeskWriteFile,
	"the computer tool", ToolDeskScreen,
	"bangboo host add", "alpaca computer add", "bangboo knows", "alpaca knows",
	" — or let phaethon do both: `phaethon host add <machine>`", "",
)

// deskSummary is the muted few words after a desk call's title.
func deskSummary(name, text string, ans DeskAnswer) string {
	head, _, _ := strings.Cut(text, "\n")
	if ans.Failed {
		return clip(head, 80)
	}
	switch name {
	case ToolDeskOpen, ToolDeskPage, ToolDeskClick, ToolDeskType, ToolDeskShell, ToolDeskReadFile, ToolDeskWriteFile:
		// The page's title, the exit status, the lines read or written.
		if head != "" {
			return clip(head, 60)
		}
	case ToolDeskClose:
		return "closed"
	case ToolDeskNew:
		return "ready"
	case ToolDeskView:
		return "a link for you to watch"
	}
	if len(ans.Screens) > 0 {
		return "screenshot"
	}
	return "done"
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func headLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = append(lines[:n], fmt.Sprintf("… %d more lines", len(lines)-n))
	}
	return strings.Join(lines, "\n")
}
