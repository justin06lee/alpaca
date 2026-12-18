package models

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// SourceKind says where a model comes from.
type SourceKind string

const (
	// SourceOllama is a model in Ollama's naming: one already on this
	// machine in Ollama's store, or one in Ollama's public registry.
	SourceOllama SourceKind = "ollama"
	// SourceHF is a GGUF repository on Hugging Face.
	SourceHF SourceKind = "hf"
	// SourceURL is a GGUF file at a plain http(s) URL.
	SourceURL SourceKind = "url"
	// SourceFile is a GGUF file already on this machine.
	SourceFile SourceKind = "file"
)

// Ref is a parsed install reference.
type Ref struct {
	Kind SourceKind
	// Raw is the reference as given.
	Raw string

	// Ollama: registry host, namespace, model and tag.
	Host, Namespace, Model, Tag string

	// Hugging Face: owner/repo, and either a quantization to pick or an
	// exact file in the repository.
	Repo  string
	Quant string
	File  string

	// URL and file sources.
	URL  string
	Path string
}

const (
	ollamaRegistry = "registry.ollama.ai"
	ollamaLibrary  = "library"
	defaultTag     = "latest"
)

// ollamaNamePart is what Ollama accepts in one path segment of a model name.
var ollamaNamePart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// hfRepoPart is one half of a Hugging Face owner/repo pair.
var hfRepoPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ParseRef reads an install reference:
//
//	llama3.2  llama3.2:3b  nanbeige/Nanbeige4.3-3B:bf16  ollama:qwen3
//	hf:bartowski/Qwen3-8B-GGUF  hf.co/bartowski/Qwen3-8B-GGUF:Q4_K_M
//	https://huggingface.co/owner/repo/resolve/main/model.gguf
//	https://example.com/model.gguf  ./model.gguf  /models/model.gguf
func ParseRef(raw string) (Ref, error) {
	ref := strings.TrimSpace(raw)
	if ref == "" {
		return Ref{}, errors.New("no model named")
	}
	if strings.ContainsAny(ref, " \t\r\n") && !looksLikePath(ref) {
		return Ref{}, fmt.Errorf("%q is not a model reference", raw)
	}

	lower := strings.ToLower(ref)
	switch {
	case strings.HasPrefix(lower, "hf:"):
		return parseHF(raw, ref[len("hf:"):])
	case strings.HasPrefix(lower, "huggingface:"):
		return parseHF(raw, ref[len("huggingface:"):])
	case strings.HasPrefix(lower, "hf.co/"):
		return parseHF(raw, ref[len("hf.co/"):])
	case strings.HasPrefix(lower, "huggingface.co/"):
		return parseHF(raw, ref[len("huggingface.co/"):])
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return parseURL(raw, ref)
	case strings.HasPrefix(lower, "file:"):
		return parseFile(raw, strings.TrimPrefix(ref[len("file:"):], "//"))
	case strings.Contains(lower, "://"):
		return Ref{}, fmt.Errorf("%q: only http, https and file URLs can be installed from", raw)
	case strings.HasPrefix(lower, "ollama:"):
		return parseOllama(raw, ref[len("ollama:"):])
	case looksLikePath(ref):
		return parseFile(raw, ref)
	}
	return parseOllama(raw, ref)
}

// looksLikePath reports a reference that can only be a file on disk.
func looksLikePath(ref string) bool {
	if strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../") ||
		strings.HasPrefix(ref, "~/") || strings.HasPrefix(ref, `.\`) || filepath.IsAbs(ref) {
		return true
	}
	if strings.HasSuffix(strings.ToLower(ref), ".gguf") {
		return true
	}
	return false
}

func parseOllama(raw, name string) (Ref, error) {
	r := Ref{Kind: SourceOllama, Raw: raw, Host: ollamaRegistry, Namespace: ollamaLibrary, Tag: defaultTag}
	if at := strings.LastIndex(name, ":"); at > strings.LastIndex(name, "/") {
		r.Tag = name[at+1:]
		name = name[:at]
	}
	parts := strings.Split(name, "/")
	switch len(parts) {
	case 1:
		r.Model = parts[0]
	case 2:
		r.Namespace, r.Model = parts[0], parts[1]
	case 3:
		r.Host, r.Namespace, r.Model = parts[0], parts[1], parts[2]
	default:
		return Ref{}, fmt.Errorf("%q is not a model name: expected [host/][namespace/]model[:tag]", raw)
	}
	if strings.EqualFold(r.Host, "hf.co") || strings.EqualFold(r.Host, "huggingface.co") {
		// Ollama's own spelling for a Hugging Face model.
		return parseHF(raw, r.Namespace+"/"+r.Model+tagSuffix(r.Tag))
	}
	if strings.EqualFold(r.Host, "ollama.com") {
		r.Host = ollamaRegistry
	}
	for _, p := range []string{r.Namespace, r.Model, r.Tag} {
		if !ollamaNamePart.MatchString(p) {
			return Ref{}, fmt.Errorf("%q is not a model name", raw)
		}
	}
	if !validHost(r.Host) {
		return Ref{}, fmt.Errorf("%q names an invalid registry host %q", raw, r.Host)
	}
	return r, nil
}

func tagSuffix(tag string) string {
	if tag == "" || tag == defaultTag {
		return ""
	}
	return ":" + tag
}

func validHost(host string) bool {
	u, err := url.Parse("https://" + host)
	return err == nil && u.Host == host && u.Path == "" && !strings.ContainsAny(host, "@?#")
}

func parseHF(raw, rest string) (Ref, error) {
	r := Ref{Kind: SourceHF, Raw: raw}
	rest = strings.Trim(rest, "/")
	if at := strings.LastIndex(rest, ":"); at > strings.LastIndex(rest, "/") {
		r.Quant = rest[at+1:]
		rest = rest[:at]
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || !hfRepoPart.MatchString(parts[0]) || !hfRepoPart.MatchString(parts[1]) {
		return Ref{}, fmt.Errorf("%q is not a Hugging Face model: expected hf:owner/repo[:quant]", raw)
	}
	r.Repo = parts[0] + "/" + parts[1]
	if len(parts) > 2 {
		file := strings.Join(parts[2:], "/")
		if err := safeRepoPath(file); err != nil {
			return Ref{}, fmt.Errorf("%q: %w", raw, err)
		}
		if !strings.HasSuffix(strings.ToLower(file), ".gguf") {
			return Ref{}, fmt.Errorf("%q: %s is not a .gguf file", raw, file)
		}
		r.File = file
	}
	if r.Quant != "" && !ollamaNamePart.MatchString(r.Quant) {
		return Ref{}, fmt.Errorf("%q: %q is not a quantization", raw, r.Quant)
	}
	return r, nil
}

// safeRepoPath refuses a path that could climb out of the directory it is
// joined onto.
func safeRepoPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return fmt.Errorf("invalid file path %q", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid file path %q", p)
		}
	}
	return nil
}

func parseURL(raw, ref string) (Ref, error) {
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Ref{}, fmt.Errorf("%q is not an http(s) URL", raw)
	}
	if u.User != nil {
		return Ref{}, fmt.Errorf("%q carries credentials in the URL; alpaca will not send them", raw)
	}
	host := strings.ToLower(u.Hostname())
	if host == "huggingface.co" || host == "hf.co" || host == "www.huggingface.co" {
		// A repository page, or a link to one file in it: both are better
		// served through the repository API, which knows sizes and checksums.
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		switch {
		case len(segs) == 2:
			return parseHF(raw, segs[0]+"/"+segs[1])
		case len(segs) >= 5 && (segs[2] == "resolve" || segs[2] == "blob") && segs[3] == "main":
			return parseHF(raw, segs[0]+"/"+segs[1]+"/"+strings.Join(segs[4:], "/"))
		}
	}
	name := path.Base(u.Path)
	if name == "" || name == "/" || name == "." {
		return Ref{}, fmt.Errorf("%q does not name a file", raw)
	}
	return Ref{Kind: SourceURL, Raw: raw, URL: u.String()}, nil
}

func parseFile(raw, p string) (Ref, error) {
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return Ref{}, err
		}
		p = filepath.Join(home, p[2:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return Ref{}, err
	}
	return Ref{Kind: SourceFile, Raw: raw, Path: abs}, nil
}

// OllamaName is the name Ollama itself shows for the reference: the
// registry and the "library" namespace are left implicit.
func (r Ref) OllamaName() string {
	name := r.Model + ":" + r.Tag
	if r.Namespace != ollamaLibrary || r.Host != ollamaRegistry {
		name = r.Namespace + "/" + name
	}
	if r.Host != ollamaRegistry {
		name = r.Host + "/" + name
	}
	return name
}

// splitPart matches the shard naming llama.cpp's gguf-split writes.
var splitPart = regexp.MustCompile(`^(.*)-(\d{5})-of-(\d{5})\.gguf$`)

// quantToken finds a quantization label inside a file name.
var quantToken = regexp.MustCompile(`(?i)(?:^|[-_.])((?:UD-)?(?:IQ\d_[A-Z0-9]+(?:_[A-Z]+)?|Q\d_K(?:_[A-Z]+)?|Q\d_\d|TQ\d_\d|BF16|F16|F32|MXFP4(?:_MOE)?))(?:[-_.]|$)`)

// QuantOf extracts the quantization label from a GGUF file name, upper-cased,
// or "" when it carries none.
func QuantOf(file string) string {
	base := strings.TrimSuffix(path.Base(file), path.Ext(file))
	if m := splitPart.FindStringSubmatch(path.Base(file)); m != nil {
		base = m[1]
	}
	// The last label wins, and labels can sit side by side — in
	// GLM-…-BF16-IQ1_M the model's own name ends in one — so each search
	// starts on the separator the previous label ended at, not after it.
	last := ""
	for i := 0; i < len(base); {
		loc := quantToken.FindStringSubmatchIndex(base[i:])
		if loc == nil {
			break
		}
		last = base[i+loc[2] : i+loc[3]]
		i += loc[3]
	}
	return strings.ToUpper(last)
}

// stemName turns a file name into a model name: no extension, no shard
// suffix, lower case.
func stemName(file string) string {
	base := path.Base(filepath.ToSlash(file))
	if m := splitPart.FindStringSubmatch(base); m != nil {
		base = m[1]
	} else {
		base = strings.TrimSuffix(base, path.Ext(base))
	}
	return strings.ToLower(base)
}
