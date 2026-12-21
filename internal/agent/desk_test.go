package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/bangboo/desks"
)

type fakeDesk struct {
	local  bool
	called string
	args   map[string]any
	answer DeskAnswer
	err    error
}

func (d *fakeDesk) Call(_ context.Context, tool string, args map[string]any) (DeskAnswer, error) {
	d.called, d.args = tool, args
	return d.answer, d.err
}

func (d *fakeDesk) OnOwnDesktop() bool { return d.local }

func deskCall(name, args string) client.ToolCall {
	c := client.ToolCall{ID: "c1", Type: "function"}
	c.Function.Name = name
	c.Function.Arguments = args
	return c
}

func TestDeskToolsAreDeclaredAndMapped(t *testing.T) {
	// Every desk tool calls a tool the bangboo compiled in really has.
	hosts, err := desks.OpenHosts(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range desks.NewSession(hosts).Tools() {
		have[tool.Name] = true
	}
	for _, tool := range deskTools {
		if !have[tool.bangboo] {
			t.Errorf("%s calls bangboo's %s, which this bangboo does not have", tool.name, tool.bangboo)
		}
	}
	tools := DeskTools()
	if len(tools) != len(deskTools) {
		t.Fatalf("%d declarations, %d tools", len(tools), len(deskTools))
	}
	for _, tool := range tools {
		name := tool.Function.Name
		if !strings.HasPrefix(name, "desk_") || !IsDeskTool(name) {
			t.Errorf("%s: not a desk tool name", name)
		}
		for _, own := range Tools() {
			if own.Function.Name == name {
				t.Errorf("%s clashes with a project tool", name)
			}
		}
	}
	if IsDeskTool(ToolRun) {
		t.Error("run_command counted as a desk tool")
	}
}

func TestDeskPlanAsksByMode(t *testing.T) {
	d := &fakeDesk{}
	open := PlanDesk(deskCall(ToolDeskOpen, `{"url":"example.com"}`), d)
	page := PlanDesk(deskCall(ToolDeskPage, `{}`), d)
	if open.Err != nil || page.Err != nil {
		t.Fatal(open.Err, page.Err)
	}
	cases := []struct {
		mode      Mode
		open, pag bool
	}{
		{AskAll, true, true},
		{Ask, true, false},
		{AutoEdit, false, false}, // the desk is the model's own machine
		{Yolo, false, false},
	}
	for _, c := range cases {
		if got := c.mode.Asks(open); got != c.open {
			t.Errorf("%s: open asks = %v", c.mode, got)
		}
		if got := c.mode.Asks(page); got != c.pag {
			t.Errorf("%s: page asks = %v", c.mode, got)
		}
	}
	if open.AllowKey() != "desk" || page.AllowKey() != "desk" {
		t.Errorf("allow keys %q %q", open.AllowKey(), page.AllowKey())
	}
}

func TestOwnDesktopAlwaysAsksShortOfYolo(t *testing.T) {
	local := PlanDesk(deskCall(ToolDeskNew, `{"host":"local"}`), &fakeDesk{})
	if local.Title != "desk: use your own desktop" {
		t.Errorf("title %q", local.Title)
	}
	if !AutoEdit.Asks(local) || Yolo.Asks(local) {
		t.Error("attaching the user's desktop must ask under auto edits, not under yolo")
	}
	look := PlanDesk(deskCall(ToolDeskPage, `{}`), &fakeDesk{local: true})
	if !Ask.Asks(look) || !AutoEdit.Asks(look) || look.AllowKey() != "desktop" {
		t.Error("on the user's desktop even a look asks")
	}
}

func TestDeskPlanErrors(t *testing.T) {
	if p := PlanDesk(deskCall(ToolDeskOpen, `{}`), &fakeDesk{}); p.Err == nil || !strings.Contains(p.Err.Error(), "url") {
		t.Errorf("missing url: %v", p.Err)
	}
	if p := PlanDesk(deskCall(ToolDeskOpen, `{"url":"x"}`), nil); p.Err == nil {
		t.Error("no desk: no error")
	}
	if p := PlanDesk(deskCall(ToolDeskOpen, `not json`), &fakeDesk{}); p.Err == nil {
		t.Error("bad json: no error")
	}
}

func TestRunDeskPassesOnlyKnownArgsAndTranslates(t *testing.T) {
	d := &fakeDesk{answer: DeskAnswer{
		Text:    "Example Domain\nhttps://example.com/\n\nElements — use the number with browser_click or browser_type:\n[0] link",
		Screens: []string{"/tmp/s.png"},
	}}
	p := PlanDesk(deskCall(ToolDeskOpen, `{"url":"example.com","desk":"other","host":"evil"}`), d)
	r := RunDesk(context.Background(), p, d)
	if d.called != "browser_open" {
		t.Errorf("called %q", d.called)
	}
	if _, ok := d.args["desk"]; ok {
		t.Error("an argument the tool does not take was passed on")
	}
	if d.args["url"] != "example.com" {
		t.Errorf("args %v", d.args)
	}
	if strings.Contains(r.Output, "browser_click") || !strings.Contains(r.Output, "desk_click or desk_type") {
		t.Errorf("tool names not translated: %s", r.Output)
	}
	if !strings.Contains(r.Output, "saved on the user's machine at /tmp/s.png") || r.Summary != "Example Domain" {
		t.Errorf("output %q summary %q", r.Output, r.Summary)
	}
}

func TestRunDeskFailuresAndCaps(t *testing.T) {
	d := &fakeDesk{answer: DeskAnswer{Text: "no desk selected: make one with desk_new", Failed: true}}
	r := RunDesk(context.Background(), PlanDesk(deskCall(ToolDeskPage, `{}`), d), d)
	if !r.Failed || !strings.HasPrefix(r.Output, "Error: no desk selected") {
		t.Errorf("failed answer: %+v", r)
	}
	d = &fakeDesk{err: errors.New("bangboo stopped")}
	r = RunDesk(context.Background(), PlanDesk(deskCall(ToolDeskPage, `{}`), d), d)
	if !r.Failed || !strings.Contains(r.Output, "bangboo stopped") {
		t.Errorf("call error: %+v", r)
	}
	d = &fakeDesk{answer: DeskAnswer{Text: strings.Repeat("é", deskOutputMax)}}
	r = RunDesk(context.Background(), PlanDesk(deskCall(ToolDeskPage, `{}`), d), d)
	if len(r.Output) > deskOutputMax+200 || !strings.Contains(r.Output, "[… cut here") {
		t.Errorf("not capped: %d bytes", len(r.Output))
	}
	if !strings.HasPrefix(r.Output, "é") || strings.ContainsRune(r.Output, '�') {
		t.Error("cut inside a character")
	}
}

func TestDescribeDeskCalls(t *testing.T) {
	cases := map[string]client.ToolCall{
		"desk: click at 640,400":            deskCall(ToolDeskScreen, `{"action":"left_click","coordinate":[640,400]}`),
		"desk: press ctrl+l":                deskCall(ToolDeskScreen, `{"action":"key","text":"ctrl+l"}`),
		"desk: screenshot":                  deskCall(ToolDeskScreen, `{"action":"screenshot"}`),
		"desk: open example.com":            deskCall(ToolDeskOpen, `{"url":"example.com"}`),
		"desk: click element 3":             deskCall(ToolDeskClick, `{"index":3}`),
		`desk: type "hi" into element 2`:    deskCall(ToolDeskType, `{"index":2,"text":"hi"}`),
		"desk: run ls -la":                  deskCall(ToolDeskShell, `{"command":"ls -la"}`),
		"desk: start the desk research":     deskCall(ToolDeskNew, `{"name":"research"}`),
		"desk: write /home/bot/a.txt":       deskCall(ToolDeskWriteFile, `{"path":"/home/bot/a.txt","content":"x"}`),
		"desk: scroll down at 10,20":        deskCall(ToolDeskScreen, `{"action":"scroll","coordinate":[10,20]}`),
		"desk: live view link":              deskCall(ToolDeskView, `{}`),
		"desk: close the desk":              deskCall(ToolDeskClose, `{}`),
		"desk: read the page":               deskCall(ToolDeskPage, `{}`),
		"desk: read notes.txt":              deskCall(ToolDeskReadFile, `{"path":"notes.txt"}`),
		"desk: use your own desktop":        deskCall(ToolDeskNew, `{"host":"local"}`),
		"desk: double-click at 1,2":         deskCall(ToolDeskScreen, `{"action":"double_click","coordinate":[1,2]}`),
		`desk: type "hello"`:                deskCall(ToolDeskScreen, `{"action":"type","text":"hello"}`),
		"desk: where is the pointer":        deskCall(ToolDeskScreen, `{"action":"cursor_position"}`),
		"desk: drag at 5,6":                 deskCall(ToolDeskScreen, `{"action":"left_click_drag","coordinate":[5,6]}`),
		"desk: zoom in":                     deskCall(ToolDeskScreen, `{"action":"zoom"}`),
		"desk: wait":                        deskCall(ToolDeskScreen, `{"action":"wait"}`),
		"desk: move the pointer at 3,4":     deskCall(ToolDeskScreen, `{"action":"mouse_move","coordinate":[3,4]}`),
		"desk: right-click at 7,8":          deskCall(ToolDeskScreen, `{"action":"right_click","coordinate":[7,8]}`),
		"desk: close the desk alpaca-thing": deskCall(ToolDeskClose, `{"desk":"alpaca-thing"}`),
	}
	for want, call := range cases {
		if got := Describe(call); got != want {
			t.Errorf("Describe = %q, want %q", got, want)
		}
	}
}

func TestDeskPromptNamesTheHost(t *testing.T) {
	p := DeskPrompt("tenet")
	for _, want := range []string{"the user's machine called tenet", `"the desk" or "tenet"`, `action "screenshot"`, "do not look for those words in the project"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if p := DeskPrompt(""); strings.Contains(p, `called `) || !strings.Contains(p, "a machine the user runs") {
		t.Errorf("with no host chosen: %s", p)
	}
}
