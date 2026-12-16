package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/client"
)

func workspace(t *testing.T, files map[string]string) *Workspace {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func call(name string, args map[string]any) client.ToolCall {
	raw, _ := json.Marshal(args)
	return client.ToolCall{ID: "c", Type: "function", Function: client.ToolCallFunction{Name: name, Arguments: string(raw)}}
}

func run(t *testing.T, w *Workspace, name string, args map[string]any) (Plan, Result) {
	t.Helper()
	p := w.Plan(call(name, args))
	return p, w.Run(context.Background(), p)
}

func TestReadNumbersLinesAndPages(t *testing.T) {
	var body strings.Builder
	for i := 1; i <= 1000; i++ {
		body.WriteString("line\n")
	}
	w := workspace(t, map[string]string{"a.txt": "one\ntwo\n", "big.txt": body.String()})
	p, r := run(t, w, ToolRead, map[string]any{"path": "a.txt"})
	if p.Ask || r.Failed || !strings.Contains(r.Output, "     1\tone\n     2\ttwo") || r.Summary != "2 lines" {
		t.Fatalf("read: ask %v, result %+v", p.Ask, r)
	}
	_, r = run(t, w, ToolRead, map[string]any{"path": "big.txt"})
	if !strings.Contains(r.Output, "offset 401") || r.Summary != "lines 1–400 of 1000" {
		t.Errorf("first page: %q / %q", r.Summary, r.Output[len(r.Output)-80:])
	}
	_, r = run(t, w, ToolRead, map[string]any{"path": "big.txt", "offset": 990})
	if !strings.HasPrefix(r.Output, "   990\t") || strings.Contains(r.Output, "offset") {
		t.Errorf("last page: %q", r.Output)
	}
	_, r = run(t, w, ToolRead, map[string]any{"path": "nope.txt"})
	if !r.Failed || !strings.Contains(r.Output, "does not exist") {
		t.Errorf("missing file: %+v", r)
	}
}

func TestReadingOutsideTheProjectAsks(t *testing.T) {
	w := workspace(t, nil)
	outside := filepath.Join(t.TempDir(), "x.txt")
	os.WriteFile(outside, []byte("x"), 0o644)
	if p := w.Plan(call(ToolRead, map[string]any{"path": outside})); !p.Ask {
		t.Error("reading outside the project did not ask")
	}
	if p := w.Plan(call(ToolRead, map[string]any{"path": "../x.txt"})); !p.Ask {
		t.Error("../ did not ask")
	}
	if runtime.GOOS != "windows" {
		os.Symlink(filepath.Dir(outside), filepath.Join(w.Root, "link"))
		if p := w.Plan(call(ToolRead, map[string]any{"path": "link/x.txt"})); !p.Ask {
			t.Error("a link leading out of the project did not ask")
		}
	}
}

func TestListAndSearch(t *testing.T) {
	w := workspace(t, map[string]string{
		"main.go":                 "package main\n\nfunc main() {}\n",
		"internal/x/x.go":         "package x\n\nfunc Hello() string { return \"hi\" }\n",
		"internal/x/x_test.go":    "package x\n",
		"node_modules/dep/dep.js": "function Hello() {}\n",
		"README.md":               "# Hello\n",
	})
	_, r := run(t, w, ToolList, map[string]any{})
	if strings.Contains(r.Output, "node_modules") || !strings.Contains(r.Output, "internal/x/x.go") || r.Summary != "4 files" {
		t.Errorf("list: %q (%s)", r.Output, r.Summary)
	}
	_, r = run(t, w, ToolList, map[string]any{"pattern": "*_test.go"})
	if strings.TrimSpace(r.Output) != "internal/x/x_test.go" {
		t.Errorf("glob on names: %q", r.Output)
	}
	_, r = run(t, w, ToolList, map[string]any{"pattern": "internal/**/*.go"})
	if r.Summary != "2 files" {
		t.Errorf("glob on paths: %q", r.Output)
	}
	_, r = run(t, w, ToolSearch, map[string]any{"pattern": `func \w+\(`})
	if !strings.Contains(r.Output, "internal/x/x.go:3: func Hello()") || !strings.Contains(r.Output, "main.go:3:") || strings.Contains(r.Output, "dep.js") {
		t.Errorf("search: %q", r.Output)
	}
	_, r = run(t, w, ToolSearch, map[string]any{"pattern": "Hello", "glob": "*.md"})
	if r.Summary != "1 match in 1 file" {
		t.Errorf("search with glob: %q (%s)", r.Output, r.Summary)
	}
	if p := w.Plan(call(ToolSearch, map[string]any{"pattern": "("})); p.Err == nil {
		t.Error("a bad regexp was not refused")
	}
}

func TestWriteCreatesAndAlwaysAsks(t *testing.T) {
	w := workspace(t, map[string]string{"a.txt": "one\ntwo\nthree\n"})
	p, r := run(t, w, ToolWrite, map[string]any{"path": "new/dir/b.txt", "content": "hello\n"})
	if !p.Ask || p.Title != "create new/dir/b.txt" || r.Failed {
		t.Fatalf("create: %+v %+v", p, r)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "new/dir/b.txt")); string(data) != "hello\n" {
		t.Errorf("created %q", data)
	}
	p, _ = run(t, w, ToolWrite, map[string]any{"path": "a.txt", "content": "one\n2\nthree\n"})
	if !strings.Contains(p.Preview, "-    2  two") || !strings.Contains(p.Preview, "+    2  2") {
		t.Errorf("overwrite preview:\n%s", p.Preview)
	}
}

func TestEditReplacesExactlyOnce(t *testing.T) {
	w := workspace(t, map[string]string{"a.go": "a := 1\nb := 1\nc := 2\n"})
	if p := w.Plan(call(ToolEdit, map[string]any{"path": "a.go", "old_string": ":= 1", "new_string": ":= 3"})); p.Err == nil || !strings.Contains(p.Err.Error(), "appears 2 times") {
		t.Errorf("ambiguous edit: %v", p.Err)
	}
	if p := w.Plan(call(ToolEdit, map[string]any{"path": "a.go", "old_string": "zzz", "new_string": "y"})); p.Err == nil {
		t.Error("missing old_string was not refused")
	}
	p, r := run(t, w, ToolEdit, map[string]any{"path": "a.go", "old_string": "b := 1", "new_string": "b := 5"})
	if !p.Ask || r.Failed || r.Summary != "+1 −1" || !strings.Contains(r.Output, "     2\tb := 5") {
		t.Fatalf("edit: %+v %+v", p, r)
	}
	_, r = run(t, w, ToolEdit, map[string]any{"path": "a.go", "old_string": "1", "new_string": "9", "replace_all": true})
	if data, _ := os.ReadFile(filepath.Join(w.Root, "a.go")); string(data) != "a := 9\nb := 5\nc := 2\n" || r.Failed {
		t.Errorf("replace_all: %q %+v", data, r)
	}
	// A file changed between the plan and the yes is not overwritten.
	p = w.Plan(call(ToolEdit, map[string]any{"path": "a.go", "old_string": "c := 2", "new_string": "c := 0"}))
	os.WriteFile(filepath.Join(w.Root, "a.go"), []byte("changed\n"), 0o644)
	if r := w.Run(context.Background(), p); !r.Failed {
		t.Error("an edit went ahead on a file that changed under it")
	}
}

func TestRunCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh")
	}
	w := workspace(t, map[string]string{"a.txt": "x"})
	p, r := run(t, w, ToolRun, map[string]any{"command": "ls; echo oops >&2; exit 3"})
	if !p.Ask || !strings.Contains(r.Output, "a.txt") || !strings.Contains(r.Output, "oops") ||
		!strings.Contains(r.Output, "[exit code 3]") || !r.Failed || !strings.HasPrefix(r.Summary, "exit 3") {
		t.Fatalf("run: %+v", r)
	}
	_, r = run(t, w, ToolRun, map[string]any{"command": "sleep 5", "timeout_seconds": 1})
	if !strings.HasPrefix(r.Summary, "timed out") {
		t.Errorf("timeout: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	start := time.Now()
	r = w.Run(ctx, w.Plan(call(ToolRun, map[string]any{"command": "sleep 5 & sleep 5; wait"})))
	if r.Summary != "stopped" || time.Since(start) > 4*time.Second {
		t.Errorf("stop: %+v after %s", r, time.Since(start))
	}
}

func TestBadCallsGoBackToTheModel(t *testing.T) {
	w := workspace(t, nil)
	for _, c := range []client.ToolCall{
		{Function: client.ToolCallFunction{Name: "rm_rf", Arguments: "{}"}},
		{Function: client.ToolCallFunction{Name: ToolRead, Arguments: "not json"}},
		call(ToolRead, map[string]any{}),
	} {
		p := w.Plan(c)
		if p.Err == nil || p.Ask {
			t.Errorf("%s %s: err %v ask %v", c.Function.Name, c.Function.Arguments, p.Err, p.Ask)
		}
		if r := w.Run(context.Background(), p); !r.Failed || !strings.HasPrefix(r.Output, "Error: ") {
			t.Errorf("result %+v", r)
		}
	}
}

func TestDiff(t *testing.T) {
	a := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"
	b := "1\n2\n3\nfour\n5\n6\n7\n8\n9\n10\neleven\n"
	got := diff(a, b)
	want := "     2  2\n     3  3\n-    4  4\n+    4  four\n     5  5\n     6  6\n      ⋯\n     9  9\n    10  10\n+   11  eleven"
	if got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
	if diff("x\n", "x\n") != "" {
		t.Error("equal texts gave a diff")
	}
}

func TestSystemPromptNamesTheProjectAndItsNotes(t *testing.T) {
	w := workspace(t, map[string]string{"AGENTS.md": "Use tabs.", "src/a.go": ""})
	got := w.SystemPrompt()
	for _, want := range []string{w.Root, "Use tabs.", "src/", runtime.GOOS} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if len(Tools()) != 6 {
		t.Errorf("%d tools", len(Tools()))
	}
}

func TestModesDecideWhatAsks(t *testing.T) {
	w := workspace(t, map[string]string{"a.txt": "x\n"})
	outside := filepath.Join(t.TempDir(), "b.txt")
	plans := map[string]Plan{
		"read":          w.Plan(call(ToolRead, map[string]any{"path": "a.txt"})),
		"read outside":  w.Plan(call(ToolRead, map[string]any{"path": outside})),
		"edit":          w.Plan(call(ToolEdit, map[string]any{"path": "a.txt", "old_string": "x", "new_string": "y"})),
		"write outside": w.Plan(call(ToolWrite, map[string]any{"path": outside, "content": "y"})),
		"run":           w.Plan(call(ToolRun, map[string]any{"command": "ls"})),
		"broken":        w.Plan(call(ToolRead, map[string]any{})),
	}
	want := map[Mode]map[string]bool{
		AskAll:   {"read": true, "read outside": true, "edit": true, "write outside": true, "run": true},
		Ask:      {"read outside": true, "edit": true, "write outside": true, "run": true},
		AutoEdit: {"read outside": true, "write outside": true, "run": true},
		Yolo:     {},
	}
	for mode, asks := range want {
		for name, p := range plans {
			if got := mode.Asks(p); got != asks[name] {
				t.Errorf("%s: %s asks = %v, want %v", mode, name, got, asks[name])
			}
		}
	}
	for in, m := range map[string]Mode{"yolo": Yolo, "auto edits": AutoEdit, "ask_all": AskAll, "": Ask, "bypass": Yolo} {
		if got, err := ParseMode(in); err != nil || got != m {
			t.Errorf("ParseMode(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := ParseMode("maybe"); err == nil {
		t.Error("an unknown mode was accepted")
	}
}
