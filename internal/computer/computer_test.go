package computer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/bangboo/desks"
)

// fakeSession stands in for bangboo's session: it records each call and
// keeps a current desk the way the real one does.
type fakeSession struct {
	calls   []string
	current string
	fail    map[string]bool
}

func (s *fakeSession) Call(_ context.Context, name string, args json.RawMessage) desks.Result {
	s.calls = append(s.calls, name+" "+string(args))
	if s.fail[name] {
		return desks.Result{IsError: true, Content: []desks.Content{{Type: "text", Text: "could not " + name}}}
	}
	var a struct{ Name, Host, Desk string }
	_ = json.Unmarshal(args, &a)
	res := desks.Result{Content: []desks.Content{{Type: "text", Text: "did " + name}}}
	switch name {
	case "desk_new":
		s.current = "tenet/ab12cd"
		if a.Host == "local" {
			s.current = "local/desktop"
		}
		res.Content = append(res.Content, desks.Content{Type: "image", Data: "iVBORw0KGgo=", MIMEType: "image/png"})
	case "desk_close":
		if a.Desk == "" || a.Desk == s.current {
			s.current = ""
		}
	case "computer":
		res.Content = append(res.Content, desks.Content{Type: "image", Data: "iVBORw0KGgo=", MIMEType: "image/png"})
	}
	return res
}

func (s *fakeSession) Current() string { return s.current }

// fake is a computer over a fake session, with one host on file so it
// counts as ready.
func fake(t *testing.T) (*Computer, *fakeSession) {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())
	dir, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := `{"hosts":[{"name":"tenet","urls":["http://127.0.0.1:1"],"token":"t","added":"2026-12-18T00:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(dir, "hosts.json"), []byte(host), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New("alpaca-proj")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSession{fail: map[string]bool{}}
	c.sess = s
	return c, s
}

func TestTheBangbooCompiledInHasWhatStatusCalls(t *testing.T) {
	hosts, err := desks.OpenHosts(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range desks.NewSession(hosts).Tools() {
		have[tool.Name] = true
	}
	for _, own := range []string{"hosts", "desk_list"} {
		if !have[own] {
			t.Errorf("bangboo has no %s, which alpaca computer calls", own)
		}
	}
}

func TestNoHostsIsNotReady(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	c, err := New("alpaca-proj")
	if err != nil {
		t.Fatal(err)
	}
	if c.Ready() {
		t.Fatal("ready with no hosts")
	}
	if _, err := c.Call(context.Background(), "desk_new", nil); err != ErrNoHosts {
		t.Fatalf("call with no hosts: %v", err)
	}
	if _, err := c.AddHost("not a code"); err == nil {
		t.Error("a bad connect code was accepted")
	}
	// A host added from another terminal is picked up once the file is
	// looked at again.
	dir, _ := Dir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "hosts.json"),
		[]byte(`{"hosts":[{"name":"tenet","urls":["http://127.0.0.1:1"],"token":"t","added":"2026-12-18T00:00:00Z"}]}`), 0o600)
	if c.Ready() {
		t.Error("the hosts file was read again straight away, on what is every frame")
	}
	c.looked = time.Time{}
	if !c.Ready() {
		t.Error("a host added elsewhere was not picked up")
	}
}

func TestCallNamesTheChatsDeskAndSavesScreens(t *testing.T) {
	c, s := fake(t)
	ans, err := c.Call(context.Background(), "desk_new", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ans.Text, "did desk_new") || len(ans.Screens) != 1 {
		t.Fatalf("answer %+v", ans)
	}
	if data, err := os.ReadFile(ans.Screens[0]); err != nil || len(data) == 0 {
		t.Errorf("screenshot not saved: %v", err)
	}
	// A new desk gets its browser opened, and its answer shows that screen.
	if len(s.calls) != 3 || s.calls[0] != `desk_new {"name":"alpaca-proj"}` ||
		s.calls[1] != `browser_open {"url":"chrome://newtab"}` || s.calls[2] != `computer {"action":"screenshot"}` {
		t.Errorf("calls %q", s.calls)
	}
	if !strings.Contains(ans.Text, "Chromium is open") || len(ans.Screens) != 1 {
		t.Errorf("answer %+v", ans)
	}
	s.calls = s.calls[:1]
	if c.OnOwnDesktop() {
		t.Error("a VM desk counted as the user's desktop")
	}
	if _, err := c.Call(context.Background(), "desk_new", map[string]any{"host": "local"}); err != nil {
		t.Fatal(err)
	}
	if !c.OnOwnDesktop() {
		t.Error("host=local not tracked")
	}
	if s.calls[1] != `desk_new {"host":"local"}` {
		t.Errorf("the user's desktop got a name: %q", s.calls[1])
	}
}

func TestAFailedToolIsAFailedAnswer(t *testing.T) {
	c, s := fake(t)
	s.fail["browser_open"] = true
	ans, err := c.Call(context.Background(), "browser_open", map[string]any{"url": "x"})
	if err != nil || !ans.Failed || ans.Text != "could not browser_open" {
		t.Fatalf("answer %+v, %v", ans, err)
	}
}

func TestFinishClosesTheDeskTheChatStarted(t *testing.T) {
	c, s := fake(t)
	ctx := context.Background()
	if closed, err := c.Finish(ctx); closed != "" || err != nil {
		t.Fatalf("nothing started: %q %v", closed, err)
	}
	if _, err := c.Call(ctx, "desk_new", nil); err != nil {
		t.Fatal(err)
	}
	closed, err := c.Finish(ctx)
	if err != nil || closed != "tenet/ab12cd" {
		t.Fatalf("finish: %q %v", closed, err)
	}
	if last := s.calls[len(s.calls)-1]; last != `desk_close {"desk":"tenet/ab12cd"}` {
		t.Errorf("calls %q", s.calls)
	}
	if closed, _ := c.Finish(ctx); closed != "" {
		t.Error("closed twice")
	}

	// A desk the model closed itself is not closed again.
	c.Call(ctx, "desk_new", nil)
	c.Call(ctx, "desk_close", nil)
	if closed, _ := c.Finish(ctx); closed != "" {
		t.Error("finish closed a desk the model had closed")
	}

	// The user's own desktop is never closed for them.
	c.Call(ctx, "desk_new", map[string]any{"host": "local"})
	if closed, _ := c.Finish(ctx); closed != "" {
		t.Error("finish closed the user's desktop")
	}

	// A VM desk left running while the model moved to the user's desktop
	// is still closed.
	c.Call(ctx, "desk_close", nil)
	c.Call(ctx, "desk_new", nil)
	c.Call(ctx, "desk_new", map[string]any{"host": "local"})
	if closed, _ := c.Finish(ctx); closed != "tenet/ab12cd" {
		t.Errorf("the VM desk was left running: closed %q", closed)
	}
}

func TestDeskName(t *testing.T) {
	cases := map[string]string{
		"/Users/me/code/alpaca":                "alpaca-alpaca",
		"/tmp/My Project!":                     "alpaca-my-project",
		"/":                                    "alpaca",
		"":                                     "alpaca",
		"/x/éé":                                "alpaca",
		"/x/a-very-long-folder-name-that-goes": "alpaca-a-very-long-folder-name",
	}
	for dir, want := range cases {
		if got := DeskName(dir); got != want {
			t.Errorf("DeskName(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestPruneKeepsTheNewest(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 5; i++ {
		p := filepath.Join(dir, fmt.Sprintf("%d.png", i))
		os.WriteFile(p, []byte("x"), 0o600)
		mt := time.Unix(int64(1_700_000_000+i), 0)
		_ = os.Chtimes(p, mt, mt)
	}
	prune(dir, 2)
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, " ") != "3.png 4.png" {
		t.Errorf("left %v", names)
	}
}
