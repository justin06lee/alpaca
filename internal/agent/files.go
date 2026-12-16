package agent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// readPage is how many lines one read returns by default. Local models
	// often run with a context of a few thousand tokens; a whole large file
	// in one go would push the conversation out of it.
	readPage = 400
	// readMaxBytes caps one read whatever the line count.
	readMaxBytes = 32 << 10
	// listMax and searchMax cap a listing and a search.
	listMax   = 400
	searchMax = 150
	// searchFileMax skips files too big to be source.
	searchFileMax = 2 << 20
	// lineMax shortens one very long line in a search result.
	lineMax = 240
)

// skipDirs are never walked when the project is not a git repository, where
// git would otherwise say what is ignored.
var skipDirs = map[string]bool{
	".git": true, "node_modules": true, ".venv": true, "venv": true, "__pycache__": true,
	".next": true, "dist": true, "build": true, "target": true, ".cache": true, ".idea": true,
	".ruri": true, ".gradle": true, "Pods": true, "DerivedData": true,
}

// --- read -----------------------------------------------------------------

func (w *Workspace) planRead(p *Plan) {
	inside := w.needPath(p)
	if p.Err != nil {
		return
	}
	p.Title = "read " + w.rel(p.path)
	// Reading inside the project is the job; reading elsewhere on the
	// machine is the user's call.
	p.Ask = !inside
	p.Preview = p.path
}

func (w *Workspace) runRead(p Plan) Result {
	data, err := os.ReadFile(p.path)
	if err != nil {
		return failure(readError(err, p.path))
	}
	if isBinary(data) {
		return failure(fmt.Errorf("%s is not a text file", w.rel(p.path)))
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(data) == 0 {
		return Result{Output: "(the file is empty)", Summary: "empty"}
	}
	offset := maxInt(1, p.num("offset", 1))
	limit := p.num("limit", readPage)
	if limit <= 0 {
		limit = readPage
	}
	if offset > len(lines) {
		return failure(fmt.Errorf("the file has %d lines; offset %d is past its end", len(lines), offset))
	}
	var b strings.Builder
	end := minInt(len(lines), offset-1+limit)
	shown := offset - 1
	for i := offset - 1; i < end; i++ {
		line := fmt.Sprintf("%6d\t%s\n", i+1, lines[i])
		if b.Len()+len(line) > readMaxBytes && i > offset-1 {
			break
		}
		b.WriteString(line)
		shown = i + 1
	}
	if shown < len(lines) {
		fmt.Fprintf(&b, "(lines %d–%d of %d; read again with offset %d for more)\n", offset, shown, len(lines), shown+1)
	}
	summary := plural(len(lines), "line")
	if offset > 1 || shown < len(lines) {
		summary = fmt.Sprintf("lines %d–%d of %d", offset, shown, len(lines))
	}
	return Result{Output: b.String(), Summary: summary}
}

func readError(err error, path string) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s does not exist", path)
	}
	var pe *fs.PathError
	if errors.As(err, &pe) && strings.Contains(pe.Err.Error(), "directory") {
		return fmt.Errorf("%s is a folder; use list_files", path)
	}
	return err
}

func isBinary(data []byte) bool {
	head := data
	if len(head) > 8000 {
		head = head[:8000]
	}
	return bytes.IndexByte(head, 0) >= 0
}

// --- list -----------------------------------------------------------------

func (w *Workspace) planList(p *Plan) {
	dir, _ := p.str("path")
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	var inside bool
	p.path, inside = w.resolve(dir)
	p.Ask = !inside
	pattern, _ := p.str("pattern")
	p.Title = "list files"
	if p.path != w.Root {
		p.Title += " in " + w.rel(p.path)
	}
	if pattern != "" {
		p.Title += " " + pattern
	}
	p.Preview = p.path
}

func (w *Workspace) runList(p Plan) Result {
	pattern, _ := p.str("pattern")
	files, err := w.files(context.Background(), p.path)
	if err != nil {
		return failure(err)
	}
	var match *regexp.Regexp
	if pattern != "" {
		if match, err = globRegexp(pattern); err != nil {
			return failure(err)
		}
	}
	var b strings.Builder
	n := 0
	for _, f := range files {
		if match != nil && !matchGlob(match, pattern, f) {
			continue
		}
		n++
		if n <= listMax {
			b.WriteString(f + "\n")
		}
	}
	if n == 0 {
		return Result{Output: "(no files)", Summary: "no files"}
	}
	if n > listMax {
		fmt.Fprintf(&b, "(%d more not shown; narrow it with path or pattern)\n", n-listMax)
	}
	return Result{Output: b.String(), Summary: plural(n, "file")}
}

// files lists the files under dir, relative to the workspace, the way git
// sees them when the project is a repository: tracked and untracked, but
// not ignored.
func (w *Workspace) files(ctx context.Context, dir string) ([]string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, readError(err, dir)
	}
	if !info.IsDir() {
		return []string{w.rel(dir)}, nil
	}
	if out, ok := gitFiles(ctx, dir); ok {
		var files []string
		for _, f := range strings.Split(out, "\x00") {
			if f == "" {
				continue
			}
			abs := filepath.Join(dir, filepath.FromSlash(f))
			if st, err := os.Lstat(abs); err != nil || st.IsDir() {
				continue // deleted but still in the index, or a submodule
			}
			files = append(files, w.rel(abs))
		}
		sort.Strings(files)
		return files, nil
	}
	var files []string
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable corners are skipped, not fatal
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if path != dir && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		files = append(files, w.rel(path))
		if len(files) > 50000 {
			return errors.New("stop")
		}
		return nil
	})
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	sort.Strings(files)
	return files, nil
}

func gitFiles(ctx context.Context, dir string) (string, bool) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return string(out), true
}

// globRegexp compiles a glob: * within a path segment, ** across them, ?
// for one character.
func globRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
			i++
			if i+1 < len(glob) && glob[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("bad pattern %q: %v", glob, err)
	}
	return re, nil
}

// matchGlob matches a glob without a slash against the file's name, and
// one with a slash against its whole path.
func matchGlob(re *regexp.Regexp, glob, file string) bool {
	if !strings.Contains(glob, "/") {
		return re.MatchString(filepath.Base(file))
	}
	return re.MatchString(file)
}

// --- search ---------------------------------------------------------------

func (w *Workspace) planSearch(p *Plan) {
	pattern, ok := p.str("pattern")
	if !ok || pattern == "" {
		p.Err = errors.New("`pattern` is required")
		return
	}
	if _, err := regexp.Compile(pattern); err != nil {
		p.Err = fmt.Errorf("bad regular expression: %v", err)
		return
	}
	dir, _ := p.str("path")
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	var inside bool
	p.path, inside = w.resolve(dir)
	p.Ask = !inside
	p.Title = "search " + pattern
	if dir != "." {
		p.Title += " in " + w.rel(p.path)
	}
	p.Preview = p.path
}

func (w *Workspace) runSearch(ctx context.Context, p Plan) Result {
	pattern, _ := p.str("pattern")
	re, _ := regexp.Compile(pattern)
	glob, _ := p.str("glob")
	var only *regexp.Regexp
	if glob != "" {
		var err error
		if only, err = globRegexp(glob); err != nil {
			return failure(err)
		}
	}
	files, err := w.files(ctx, p.path)
	if err != nil {
		return failure(err)
	}
	var b strings.Builder
	n, inFiles := 0, 0
	for _, f := range files {
		if ctx.Err() != nil {
			break
		}
		if only != nil && !matchGlob(only, glob, f) {
			continue
		}
		abs := f
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(w.Root, filepath.FromSlash(f))
		}
		if st, err := os.Stat(abs); err != nil || st.Size() > searchFileMax {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil || isBinary(data) {
			continue
		}
		hit := false
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for line := 1; sc.Scan(); line++ {
			if !re.Match(sc.Bytes()) {
				continue
			}
			n++
			hit = true
			if n <= searchMax {
				text := strings.TrimSpace(sc.Text())
				if len(text) > lineMax {
					text = text[:lineMax] + "…"
				}
				fmt.Fprintf(&b, "%s:%d: %s\n", f, line, text)
			}
		}
		if hit {
			inFiles++
		}
	}
	if n == 0 {
		return Result{Output: "(no matches)", Summary: "no matches"}
	}
	if n > searchMax {
		fmt.Fprintf(&b, "(%d more matches not shown; narrow the pattern, path or glob)\n", n-searchMax)
	}
	return Result{Output: b.String(), Summary: fmt.Sprintf("%s in %s", plural(n, "match"), plural(inFiles, "file"))}
}

// --- write and edit -------------------------------------------------------

func (w *Workspace) planWrite(p *Plan) {
	w.needPath(p)
	if p.Err != nil {
		return
	}
	content, ok := p.str("content")
	if !ok {
		p.Err = errors.New("`content` is required")
		return
	}
	p.Ask = true
	p.after = content
	data, err := os.ReadFile(p.path)
	switch {
	case err == nil:
		p.before = string(data)
		p.Title = "write " + w.rel(p.path)
		p.Preview = diff(p.before, p.after)
		if p.Preview == "" {
			p.Preview = "(no change)"
		}
	case errors.Is(err, fs.ErrNotExist):
		p.Title = "create " + w.rel(p.path)
		p.Preview = diff("", p.after)
	default:
		p.Err = readError(err, p.path)
	}
}

func (w *Workspace) runWrite(p Plan) Result {
	if err := os.MkdirAll(filepath.Dir(p.path), 0o755); err != nil {
		return failure(err)
	}
	mode := fs.FileMode(0o644)
	if st, err := os.Stat(p.path); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(p.path, []byte(p.after), mode); err != nil {
		return failure(err)
	}
	added, removed := countChanges(p.Preview)
	summary := fmt.Sprintf("+%d −%d", added, removed)
	if p.before == "" && strings.HasPrefix(p.Title, "create") {
		summary = "created, " + plural(lineCount(p.after), "line")
	}
	return Result{
		Output:  fmt.Sprintf("Wrote %s (%s).", w.rel(p.path), plural(lineCount(p.after), "line")),
		Summary: summary,
		Detail:  p.Preview,
	}
}

func (w *Workspace) planEdit(p *Plan) {
	w.needPath(p)
	if p.Err != nil {
		return
	}
	old, ok := p.str("old_string")
	if !ok || old == "" {
		p.Err = errors.New("`old_string` is required and cannot be empty; use write_file to create a file")
		return
	}
	repl, ok := p.str("new_string")
	if !ok {
		p.Err = errors.New("`new_string` is required")
		return
	}
	if old == repl {
		p.Err = errors.New("old_string and new_string are the same; nothing would change")
		return
	}
	data, err := os.ReadFile(p.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			p.Err = fmt.Errorf("%s does not exist; use write_file to create it", w.rel(p.path))
			return
		}
		p.Err = readError(err, p.path)
		return
	}
	p.before = string(data)
	count := strings.Count(p.before, old)
	switch {
	case count == 0:
		p.Err = fmt.Errorf("old_string was not found in %s; read the file and copy the text exactly, indentation included", w.rel(p.path))
		return
	case count > 1 && !p.flag("replace_all"):
		p.Err = fmt.Errorf("old_string appears %d times in %s; include more of the surrounding lines so it appears once, or set replace_all", count, w.rel(p.path))
		return
	}
	if p.flag("replace_all") {
		p.after = strings.ReplaceAll(p.before, old, repl)
	} else {
		p.after = strings.Replace(p.before, old, repl, 1)
	}
	p.Ask = true
	p.Title = "edit " + w.rel(p.path)
	p.Preview = diff(p.before, p.after)
}

func (w *Workspace) runEdit(p Plan) Result {
	// The file may have changed while the user looked at the diff.
	data, err := os.ReadFile(p.path)
	if err != nil {
		return failure(readError(err, p.path))
	}
	if string(data) != p.before {
		return failure(fmt.Errorf("%s changed since the edit was planned; read it again", w.rel(p.path)))
	}
	if err := os.WriteFile(p.path, []byte(p.after), fileMode(p.path)); err != nil {
		return failure(err)
	}
	added, removed := countChanges(p.Preview)
	return Result{
		Output:  fmt.Sprintf("Edited %s.\n%s", w.rel(p.path), excerpt(p.before, p.after)),
		Summary: fmt.Sprintf("+%d −%d", added, removed),
		Detail:  p.Preview,
	}
}

func fileMode(path string) fs.FileMode {
	if st, err := os.Stat(path); err == nil {
		return st.Mode().Perm()
	}
	return 0o644
}

// excerpt is the edited region of the new file, numbered, so the model sees
// the result of its edit without reading the file again.
func excerpt(before, after string) string {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	from := maxInt(0, start-3)
	to := minInt(len(b), endB+3)
	if to-from > 40 {
		to = from + 40
	}
	var out strings.Builder
	for i := from; i < to; i++ {
		fmt.Fprintf(&out, "%6d\t%s\n", i+1, b[i])
	}
	return out.String()
}

// --- helpers --------------------------------------------------------------

func failure(err error) Result {
	return Result{Output: "Error: " + err.Error(), Summary: err.Error(), Failed: true}
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	switch {
	case strings.HasSuffix(word, "ch"):
		return fmt.Sprintf("%d %ses", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
