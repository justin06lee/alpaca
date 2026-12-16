// Package engine runs models on this machine with llama.cpp's llama-server.
//
// alpaca does not link an inference library into itself. It runs
// llama-server, a separate program, once per loaded model: on loopback only,
// behind a key minted for that one process, with its web UI, its downloader
// and its agent tools all off. That keeps alpaca a single pure-Go binary that
// cross-compiles anywhere, while models get llama.cpp's Metal, CUDA and CPU
// kernels, its chat templates, and its tool-call parsing.
//
// The engine itself is a pinned llama.cpp release, downloaded on request by
// `alpaca install engine` and checked against a SHA-256 recorded here.
package engine

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/justin06lee/alpaca/internal/atomicfile"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/models"
)

// The pinned llama.cpp release: v1.1.1, whose binaries are nightly build
// b12977. Moving to a newer build means updating Build and every checksum
// below from the release's own asset digests.
const (
	Release = "v1.1.1"
	Build   = "b12977"
)

type asset struct {
	name   string
	size   int64
	sha256 string
}

// assets maps GOOS/GOARCH to the release archive for it. Linux and Windows
// get the CPU builds, which run everywhere; a machine with a GPU can point
// ALPACA_ENGINE at a CUDA, ROCm or Vulkan llama-server instead.
var assets = map[string]asset{
	"darwin/arm64":  {"llama-b12977-bin-macos-arm64.tar.gz", 17066377, "3eca6041c3a4e1a42c56136c34b88c55f5dc52028b8947f3e688548de1d7b1c9"},
	"darwin/amd64":  {"llama-b12977-bin-macos-x64.tar.gz", 12780508, "3c8fd1a9910907f13bb47481499222bad2ad47d23772347cb1c16663ace83a0f"},
	"linux/amd64":   {"llama-b12977-bin-ubuntu-x64.tar.gz", 23770604, "59087e9af2e630a53bc41949c297b69a34d8c2b5aa6b60e1aa1fe11804d0a76b"},
	"linux/arm64":   {"llama-b12977-bin-ubuntu-arm64.tar.gz", 19314037, "529eec8ca95e3efda5bfe0adc5d9b14ea034dfeb43d6916028f75e74aa071b8d"},
	"windows/amd64": {"llama-b12977-bin-win-cpu-x64.zip", 25598865, "1c61e1b217253870cd32b1f8b066c8d9873776b30a3f26720f33468361dd78f8"},
	"windows/arm64": {"llama-b12977-bin-win-cpu-arm64.zip", 13533655, "623c2062368a14660c16d837c6b9c71e36981f21ed0bb80e226ac631552f0782"},
}

// releaseBase is where the archives are downloaded from.
const releaseBase = "https://github.com/ggml-org/llama.cpp/releases/download/" + Build + "/"

// maxExtract bounds what an archive may unpack to, so a damaged one cannot
// fill the disk. The real archives unpack to well under 200 MB.
const maxExtract = 2 << 30

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "llama-server.exe"
	}
	return "llama-server"
}

// Dir is where installed engines live: "engine" in alpaca's config directory.
func Dir() (string, error) { return config.Subdir("engine") }

// ErrNotInstalled is returned when no llama-server can be found.
var ErrNotInstalled = errors.New("the local engine (llama.cpp) is not installed")

// NotInstalledError carries the guidance for installing one.
type NotInstalledError struct{}

func (NotInstalledError) Error() string {
	return "the local engine (llama.cpp) is not installed.\n" +
		"  Run `alpaca install engine` to download llama.cpp " + Release + " (" + Build + "),\n" +
		"  or point ALPACA_ENGINE at a llama-server you already have."
}

func (NotInstalledError) Unwrap() error { return ErrNotInstalled }

// Locate finds the llama-server to run: $ALPACA_ENGINE, then the one
// `alpaca install engine` put in alpaca's config directory, then one on PATH.
// It reports where it found it.
func Locate() (binary, source string, err error) {
	if custom := os.Getenv("ALPACA_ENGINE"); custom != "" {
		st, err := os.Stat(custom)
		if err != nil {
			return "", "", fmt.Errorf("ALPACA_ENGINE=%s: %w", custom, err)
		}
		if st.IsDir() {
			custom = filepath.Join(custom, binaryName())
			if _, err := os.Stat(custom); err != nil {
				return "", "", fmt.Errorf("ALPACA_ENGINE: %w", err)
			}
		}
		return custom, "ALPACA_ENGINE", nil
	}
	if dir, err := Dir(); err == nil {
		if p, ok := installedBinary(dir); ok {
			return p, "installed", nil
		}
	}
	if p, err := exec.LookPath(binaryName()); err == nil {
		return p, "PATH", nil
	}
	return "", "", NotInstalledError{}
}

// installedBinary reads the "current" marker an install leaves behind.
func installedBinary(dir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "current"))
	if err != nil {
		return "", false
	}
	build := strings.TrimSpace(string(data))
	if build == "" || strings.ContainsAny(build, `/\`) || build == "." || build == ".." {
		return "", false
	}
	p := filepath.Join(dir, build, binaryName())
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return p, true
}

// Installed reports whether the pinned build is already installed.
func Installed() bool {
	dir, err := Dir()
	if err != nil {
		return false
	}
	p, ok := installedBinary(dir)
	return ok && filepath.Base(filepath.Dir(p)) == Build
}

// Install downloads the pinned llama.cpp build for this platform, checks it,
// and unpacks it into the engine directory. It returns the llama-server path.
func Install(ctx context.Context, userAgent string, progress func(models.Progress)) (string, error) {
	key := runtime.GOOS + "/" + runtime.GOARCH
	a, ok := assets[key]
	if !ok {
		return "", fmt.Errorf("there is no prebuilt llama.cpp for %s; build llama-server yourself and set ALPACA_ENGINE to it", key)
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	if progress == nil {
		progress = func(models.Progress) {}
	}
	unlock, err := config.LockFile(filepath.Join(dir, ".install.lock"))
	if err != nil {
		return "", err
	}
	defer unlock()

	if Installed() {
		p, _ := installedBinary(dir)
		progress(models.Progress{Status: "up to date", File: "llama.cpp " + Build})
		return p, nil
	}

	incoming := filepath.Join(dir, ".incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		return "", err
	}
	archive := filepath.Join(incoming, a.name)
	if err := models.DownloadFile(ctx, releaseBase+a.name, archive, a.size, a.sha256, userAgent, progress); err != nil {
		return "", err
	}

	progress(models.Progress{Status: "unpacking", File: a.name})
	tmp := filepath.Join(incoming, Build+".tmp")
	os.RemoveAll(tmp)
	if strings.HasSuffix(a.name, ".zip") {
		err = unzip(archive, tmp)
	} else {
		err = untar(archive, tmp)
	}
	if err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("unpack %s: %w", a.name, err)
	}
	if _, err := os.Stat(filepath.Join(tmp, binaryName())); err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("%s has no %s in it", a.name, binaryName())
	}

	final := filepath.Join(dir, Build)
	os.RemoveAll(final)
	if err := os.Rename(tmp, final); err != nil {
		return "", err
	}
	if err := atomicfile.Write(filepath.Join(dir, "current"), []byte(Build+"\n"), 0o600); err != nil {
		return "", err
	}
	os.Remove(archive)
	progress(models.Progress{Status: "installed", File: "llama.cpp " + Build})
	return filepath.Join(final, binaryName()), nil
}

// stripTop removes a single top-level directory every entry shares, which
// is how the tarballs are packed and the zips are not.
func stripTop(names []string) string {
	top := ""
	nested := false
	for _, n := range names {
		n = strings.TrimPrefix(path.Clean("/"+n), "/")
		first, _, found := strings.Cut(n, "/")
		if !found {
			// A file at the root, unless it is the directory entry itself.
			if top == "" || top == first {
				top = first
				continue
			}
			return ""
		}
		nested = true
		if top == "" {
			top = first
		} else if top != first {
			return ""
		}
	}
	if !nested {
		// Every entry sits at the root: there is no directory to strip.
		return ""
	}
	return top
}

// entryPath turns an archive name into a path under dst, refusing anything
// that would land outside it.
func entryPath(dst, top, name string) (string, bool, error) {
	clean := path.Clean("/" + strings.ReplaceAll(name, `\`, "/"))
	rel := strings.TrimPrefix(clean, "/")
	if top != "" {
		if rel == top {
			return "", false, nil
		}
		rel = strings.TrimPrefix(rel, top+"/")
	}
	if rel == "" || rel == "." {
		return "", false, nil
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", false, fmt.Errorf("unsafe path %q", name)
		}
	}
	return filepath.Join(dst, filepath.FromSlash(rel)), true, nil
}

func untar(archive, dst string) error {
	names, err := tarNames(archive)
	if err != nil {
		return err
	}
	top := stripTop(names)

	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target, ok, err := entryPath(dst, top, h.Name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > maxExtract {
				return errors.New("archive unpacks to more than expected")
			}
			if err := writeEntry(target, tr, h.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// Shared-library version links, all within the same directory.
			if filepath.IsAbs(h.Linkname) || strings.Contains(h.Linkname, "..") || strings.ContainsAny(h.Linkname, `/\`) {
				return fmt.Errorf("unsafe link %s -> %s", h.Name, h.Linkname)
			}
			os.Remove(target)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		default:
			// Hard links, devices and the rest have no place in a release.
		}
	}
}

func tarNames(archive string) ([]string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return names, nil
		}
		if err != nil {
			return nil, err
		}
		names = append(names, h.Name)
	}
}

func unzip(archive, dst string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zr.Close()
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	top := stripTop(names)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	var total uint64
	for _, f := range zr.File {
		target, ok, err := entryPath(dst, top, f.Name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if !f.Mode().IsRegular() {
			continue
		}
		total += f.UncompressedSize64
		if total > maxExtract {
			return errors.New("archive unpacks to more than expected")
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeEntry(target, rc, 0o755)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func writeEntry(target string, r io.Reader, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	os.Remove(target)
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(r, maxExtract)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Unpack extracts a .tar.gz or .zip archive into dst, which must not exist
// yet, dropping the one top-level folder its entries share, if any.
func Unpack(archive, dst string) error {
	if strings.HasSuffix(archive, ".zip") {
		return unzip(archive, dst)
	}
	return untar(archive, dst)
}
