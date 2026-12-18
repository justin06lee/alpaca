package computer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestHollowFilesAreCheckedBeforeTheyAreUsed(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	files := t.TempDir()
	t.Setenv("ALPACA_HOLLOW_FILES", files)
	os.WriteFile(filepath.Join(files, "hollow-linux-amd64"), []byte("not hollow"), 0o755)
	_, err := hollowBinary(context.Background(), "linux/amd64", func(Step) {})
	if err == nil || !strings.Contains(err.Error(), "is not hollow "+HollowVersion) {
		t.Errorf("a file with the wrong digest: %v", err)
	}
	if _, err := hollowBinary(context.Background(), "windows/amd64", func(Step) {}); err == nil || !strings.Contains(err.Error(), "no host for windows/amd64") {
		t.Errorf("a platform hollow has no host for: %v", err)
	}
	for platform, a := range hollowAssets {
		if len(a.sha256) != 64 || a.size == 0 || !strings.HasPrefix(a.name, "hollow-") {
			t.Errorf("%s: asset %+v", platform, a)
		}
	}
}

// fakeHost answers as a hollow whose image builds over a few polls.
type fakeHost struct {
	mu     sync.Mutex
	state  string
	polls  int
	pulls  int
	failAt int
}

func (f *fakeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/v1/hello" {
		json.NewEncoder(w).Encode(map[string]string{"hollow": "v0.4.0", "name": "box"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer t" {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "bad token"})
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/status":
		json.NewEncoder(w).Encode(map[string]any{"name": "box", "version": "v0.4.0"})
	case "POST /v1/images/linux/pull":
		f.pulls++
		f.state = "pulling"
		w.WriteHeader(http.StatusAccepted)
	case "GET /v1/images/linux":
		img := image{State: f.state}
		if f.state == "pulling" {
			f.polls++
			img.Percent, img.Progress = float64(f.polls*40), "first boot: installing packages"
			if f.polls >= 2 {
				f.state = "ready"
				if f.failAt > 0 {
					f.state = "failed"
				}
			}
		}
		if f.state == "failed" {
			img.Error = "the first boot timed out"
		}
		json.NewEncoder(w).Encode(img)
	}
}

func hostedAt(t *testing.T, url string) *Computer {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())
	dir, _ := Dir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "hosts.json"),
		[]byte(`{"hosts":[{"name":"box","urls":["`+url+`"],"token":"t","added":"2026-12-18T00:00:00Z"}]}`), 0o600)
	c, err := New("alpaca-proj")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBuildImageAsksOnceAndWaits(t *testing.T) {
	host := &fakeHost{state: "missing"}
	srv := httptest.NewServer(host)
	defer srv.Close()
	c := hostedAt(t, srv.URL)
	var steps []Step
	if err := c.buildImage(context.Background(), "box", func(s Step) { steps = append(steps, s) }); err != nil {
		t.Fatal(err)
	}
	if host.pulls != 1 {
		t.Errorf("asked for %d builds", host.pulls)
	}
	if len(steps) < 2 || steps[0].Frac != -1 || steps[1].Frac != 0.4 || !strings.Contains(steps[1].Text, "building the desk image on box · first boot") {
		t.Errorf("steps %+v", steps)
	}
	// An image that is there is left alone.
	if err := c.buildImage(context.Background(), "box", func(Step) {}); err != nil || host.pulls != 1 {
		t.Errorf("a ready image: %v, %d builds", err, host.pulls)
	}
	if err := c.buildImage(context.Background(), "nobody", func(Step) {}); err == nil {
		t.Error("built an image on a host alpaca does not have")
	}
}

func TestBuildImageRetriesAnOldFailureAndReportsANewOne(t *testing.T) {
	host := &fakeHost{state: "failed", failAt: 1}
	srv := httptest.NewServer(host)
	defer srv.Close()
	c := hostedAt(t, srv.URL)
	err := c.buildImage(context.Background(), "box", func(Step) {})
	if err == nil || !strings.Contains(err.Error(), "the first boot timed out") || host.pulls != 1 {
		t.Errorf("err %v, %d builds", err, host.pulls)
	}
}

func TestSetUpNoteSaysWhatWillHappen(t *testing.T) {
	if note, ok := SetUpNote(Device{Name: "midna", OS: "linux", Online: true}); !ok || !strings.Contains(note, "as root over ssh") {
		t.Errorf("linux: %q %v", note, ok)
	}
	if note, ok := SetUpNote(Device{Name: "laptop", OS: "macOS", Online: true}); ok || !strings.Contains(note, "hollow serve") {
		t.Errorf("another Mac: %q %v", note, ok)
	}
	if note, ok := SetUpNote(Device{Name: "attic", OS: "linux"}); ok || !strings.Contains(note, "offline") {
		t.Errorf("offline: %q %v", note, ok)
	}
}

func TestSetUpRemoteChecksTheMachineBeforeTouchingIt(t *testing.T) {
	c, _ := fake(t)
	old := run
	defer func() { run = old }()
	d := Device{Name: "midna", OS: "linux", Addr: "100.7.7.7", Online: true}
	probe := map[string]string{}
	var ran []string
	run = func(_ context.Context, stdin io.Reader, name string, args ...string) (string, string, error) {
		dest, script := args[len(args)-2], args[len(args)-1]
		switch {
		case strings.Contains(script, "uname -s"):
			if out, ok := probe[dest]; ok {
				return out, "", nil
			}
			return "", "Permission denied (publickey).", errors.New("exit status 255")
		default:
			ran = append(ran, dest+": "+script)
			return "", "should not have run", errors.New("exit status 1")
		}
	}
	cases := []struct {
		root, user, want string
	}{
		{"", "", "could not get into midna as root over ssh (Permission denied"},
		{"", "Linux\nx86_64\n1000\nkvm\nsystemd\nnosudo\n", "sudo there wants a password"},
		{"Linux\naarch64\n0\nkvm\nsystemd\nsudo\n", "", "needs x86_64"},
		{"Linux\nx86_64\n0\nnokvm\nsystemd\nsudo\n", "", "no /dev/kvm"},
		{"", "Linux\nx86_64\n1000\nkvm\nnosystemd\nsudo\n", "no systemd"},
	}
	for _, tc := range cases {
		probe = map[string]string{}
		if tc.root != "" {
			probe["root@100.7.7.7"] = tc.root
		}
		if tc.user != "" {
			probe["100.7.7.7"] = tc.user
		}
		_, err := c.SetUp(context.Background(), d, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
	if len(ran) != 0 {
		t.Errorf("a machine that failed its checks was touched: %q", ran)
	}
}

func TestSetUpRemoteSendsInstallsAndAddsTheHost(t *testing.T) {
	c, _ := fake(t)
	files := t.TempDir()
	t.Setenv("ALPACA_HOLLOW_FILES", files)
	// A stand-in for the release file, under the digest alpaca expects.
	oldAssets := hollowAssets
	defer func() { hollowAssets = oldAssets }()
	payload := []byte("#!/bin/sh\n")
	os.WriteFile(filepath.Join(files, "hollow-linux-amd64"), payload, 0o755)
	sum, _ := fileSHA256(filepath.Join(files, "hollow-linux-amd64"))
	hollowAssets = map[string]hollowAsset{"linux/amd64": {"hollow-linux-amd64", int64(len(payload)), sum}}

	old := run
	defer func() { run = old }()
	var order []string
	run = func(_ context.Context, stdin io.Reader, name string, args ...string) (string, string, error) {
		dest, script := args[len(args)-2], args[len(args)-1]
		switch {
		case strings.Contains(script, "uname -s"):
			if dest != "root@100.7.7.7" {
				return "", "denied", errors.New("exit status 255")
			}
			return "Linux\nx86_64\n0\nkvm\nsystemd\nsudo\n", "", nil
		case strings.HasPrefix(script, "sh -c 'cat > /tmp/hollow.alpaca"):
			sent, _ := io.ReadAll(stdin)
			order = append(order, "sent "+string(sent[:9]))
			return "", "", nil
		case strings.Contains(script, "service install --quiet --json"):
			order = append(order, "installed as "+dest)
			return `{"code": "made-up"}`, "", nil
		}
		return "", "unexpected: " + script, errors.New("exit status 1")
	}
	var steps []string
	_, err := c.SetUp(context.Background(), Device{Name: "midna", OS: "linux", Addr: "100.7.7.7", Online: true},
		func(s Step) { steps = append(steps, s.Text) })
	// Everything up to handing the code to the registry ran, in order; the
	// made-up code is where it stops.
	if err == nil || strings.Contains(err.Error(), "installing hollow") {
		t.Errorf("err = %v", err)
	}
	if strings.Join(order, "; ") != "sent #!/bin/sh; installed as root@100.7.7.7" {
		t.Errorf("order %q", order)
	}
	if got := strings.Join(steps, "; "); got != "looking at midna over ssh; sending hollow to midna; installing hollow on midna as a service" {
		t.Errorf("steps %q", got)
	}
}
