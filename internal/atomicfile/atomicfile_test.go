package atomicfile

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// tempLitter lists any temp files Write left behind in dir.
func tempLitter(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	var litter []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			litter = append(litter, e.Name())
		}
	}
	return litter
}

func TestWriteCreatesAndReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	for _, want := range []string{"first", "second, and longer", ""} {
		if err := Write(path, []byte(want), 0o600); err != nil {
			t.Fatalf("Write(%q): %v", want, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if string(got) != want {
			t.Errorf("content = %q, want %q", got, want)
		}
		if litter := tempLitter(t, dir); len(litter) != 0 {
			t.Errorf("leftover temp files %v after a successful write", litter)
		}
	}
}

// The mode must come from the caller, not from whatever was there before:
// os.WriteFile only applies its mode when it creates the file, which is how a
// key left readable would stay readable across a rewrite.
func TestWriteTightensLooserPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows has no unix permission bits to assert on")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "server.key")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// Chmod explicitly so the seed's mode does not depend on the umask.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod seed: %v", err)
	}

	if err := Write(path, []byte("new"), 0o600); err != nil {
		t.Fatalf("Write: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("permissions = %o, want 600 — replacing a file must not inherit its mode", perm)
	}
}

// A destination that cannot be replaced — here, a non-empty directory squatting
// on the name — must fail without leaving the temp file behind.
func TestWriteCleansUpWhenRenameFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, "occupant"), []byte("x"), 0o600); err != nil {
		t.Fatalf("seed occupant: %v", err)
	}

	err := Write(path, []byte("data"), 0o600)
	if err == nil {
		t.Fatal("Write replaced a non-empty directory")
	}
	if !strings.Contains(err.Error(), "state.json") {
		t.Errorf("error = %v, want it to name the file that could not be installed", err)
	}
	if litter := tempLitter(t, dir); len(litter) != 0 {
		t.Errorf("leftover temp files %v after a failed rename", litter)
	}
	if _, statErr := os.Stat(filepath.Join(path, "occupant")); statErr != nil {
		t.Errorf("the destination was disturbed by a failed write: %v", statErr)
	}
}

// The whole point of the package: a write that fails must leave the previous
// contents exactly as they were.
func TestWriteLeavesExistingFileIntactOnFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permission bits do not block file creation on windows")
	}
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("precious"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// A read-only directory refuses the temp file, so the write fails before
	// it can touch anything.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) }) // let TempDir remove it

	if err := Write(path, []byte("replacement"), 0o600); err == nil {
		t.Fatal("Write succeeded in a read-only directory")
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(got) != "precious" {
		t.Errorf("content = %q after a failed write, want the original untouched", got)
	}
	if litter := tempLitter(t, dir); len(litter) != 0 {
		t.Errorf("leftover temp files %v after a failed write", litter)
	}
}

// Write does not create directories; a missing parent is the caller's bug and
// must surface as an error rather than a file somewhere unexpected.
func TestWriteRequiresExistingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "state.json")
	if err := Write(path, []byte("data"), 0o600); err == nil {
		t.Fatal("Write succeeded into a directory that does not exist")
	}
}
