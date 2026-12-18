package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
)

// DefaultHFBase is Hugging Face's address.
const DefaultHFBase = "https://huggingface.co"

// hfEntry is one file in a repository listing.
type hfEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		Oid  string `json:"oid"`
		Size int64  `json:"size"`
	} `json:"lfs"`
}

// preferredQuants is the order a quantization is picked in when the
// reference names none: the usual sweet spot of size against quality first.
var preferredQuants = []string{
	"Q4_K_M", "UD-Q4_K_XL", "Q4_K_S", "Q4_K", "IQ4_XS", "UD-IQ4_XS", "IQ4_NL",
	"UD-IQ4_NL", "Q4_0", "Q4_1", "Q5_K_M", "Q5_K_S",
	"Q6_K", "Q8_0", "MXFP4", "MXFP4_MOE", "BF16", "F16",
}

// hfGroup is one model in a repository: a single file, or the shards of one.
type hfGroup struct {
	files []hfEntry
	quant string
}

func (g hfGroup) first() string { return g.files[0].Path }

func (g hfGroup) size() int64 {
	var n int64
	for _, f := range g.files {
		n += f.entrySize()
	}
	return n
}

func (e hfEntry) entrySize() int64 {
	if e.LFS != nil && e.LFS.Size > 0 {
		return e.LFS.Size
	}
	return e.Size
}

func (in *installer) hfBase() string {
	if in.opts.HFBase != "" {
		return strings.TrimRight(in.opts.HFBase, "/")
	}
	return DefaultHFBase
}

// hfList fetches every file in the repository at its main revision,
// following the API's pagination.
func (in *installer) hfList(ctx context.Context, repo string) ([]hfEntry, error) {
	next := in.hfBase() + "/api/models/" + repo + "/tree/main?recursive=true"
	var all []hfEntry
	for pages := 0; next != "" && pages < 50; pages++ {
		data, header, err := in.fetch.getSmall(ctx, next, "application/json", 32<<20)
		if err != nil {
			var he *HTTPError
			if errors.As(err, &he) {
				switch he.Status {
				case 401, 403:
					return nil, fmt.Errorf("hf.co/%s is private or gated: accept its terms on huggingface.co, then set HF_TOKEN to an access token", repo)
				case 404:
					return nil, fmt.Errorf("hf.co/%s was not found on Hugging Face", repo)
				}
			}
			return nil, err
		}
		var page []hfEntry
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, fmt.Errorf("unreadable file list for hf.co/%s: %w", repo, err)
		}
		all = append(all, page...)
		next = nextLink(header.Get("Link"))
		if next != "" {
			// Only ever follow pagination on the same host.
			u, err := url.Parse(next)
			base, _ := url.Parse(in.hfBase())
			if err != nil || base == nil || u.Host != base.Host {
				break
			}
		}
	}
	return all, nil
}

// nextLink extracts rel="next" from an RFC 8288 Link header.
func nextLink(header string) string {
	for _, part := range strings.Split(header, ",") {
		segs := strings.Split(part, ";")
		if len(segs) < 2 {
			continue
		}
		target := strings.Trim(strings.TrimSpace(segs[0]), "<>")
		for _, s := range segs[1:] {
			if strings.ReplaceAll(strings.TrimSpace(s), " ", "") == `rel="next"` {
				return target
			}
		}
	}
	return ""
}

// sidecarWord names the extra weights repositories ship beside a model for
// speculative decoding — multi-token-prediction heads, DFlash, DSpark and
// EAGLE drafts. They are GGUF files with the model's own name in them, but
// only a layer or two of it: loaded on their own, llama.cpp crashes.
var sidecarWord = regexp.MustCompile(`(?i)^(mtp|dflash\d*|dspark\d*|eagle\d*|draft|nextn)([-_.]|$)`)

// IsSidecarFile reports a file that is not the model itself: a
// speculative-decoding sidecar, by its name or the folder it is in, or an
// importance matrix, which is calibration data for quantizing.
func IsSidecarFile(name string) bool {
	if strings.Contains(strings.ToLower(path.Base(name)), "imatrix") {
		return true
	}
	for _, part := range strings.Split(name, "/") {
		if sidecarWord.MatchString(part) {
			return true
		}
	}
	return false
}

// sidecarRepo matches a repository that holds only a draft model, like
// …-DFlash or …-EAGLE3: a helper for another model, not one to chat with.
var sidecarRepo = regexp.MustCompile(`(?i)(^|[-_.])(mtp|dflash\d*|dspark\d*|eagle\d*|draft)([-_.]|$)`)

// IsSidecarRepo reports a repository name that is a draft-model helper.
func IsSidecarRepo(name string) bool { return sidecarRepo.MatchString(path.Base(name)) }

// groupGGUF sorts a listing into models and vision projectors, leaving out
// speculative-decoding sidecars, which are neither.
func groupGGUF(entries []hfEntry) (groups []hfGroup, projectors []hfEntry) {
	byPrefix := map[string]*hfGroup{}
	var order []string
	for _, e := range entries {
		if e.Type != "file" || !strings.HasSuffix(strings.ToLower(e.Path), ".gguf") {
			continue
		}
		if strings.Contains(strings.ToLower(path.Base(e.Path)), "mmproj") {
			projectors = append(projectors, e)
			continue
		}
		if IsSidecarFile(e.Path) {
			continue
		}
		key := e.Path
		if m := splitPart.FindStringSubmatch(path.Base(e.Path)); m != nil {
			key = path.Join(path.Dir(e.Path), m[1]) + "#split"
		}
		g, ok := byPrefix[key]
		if !ok {
			g = &hfGroup{quant: QuantOf(e.Path)}
			byPrefix[key] = g
			order = append(order, key)
		}
		g.files = append(g.files, e)
	}
	for _, k := range order {
		g := byPrefix[k]
		sort.Slice(g.files, func(i, j int) bool { return g.files[i].Path < g.files[j].Path })
		groups = append(groups, *g)
	}
	return groups, projectors
}

// pickGroup chooses the model a reference means.
func pickGroup(repo string, groups []hfGroup, quant, file string) (hfGroup, error) {
	if len(groups) == 0 {
		return hfGroup{}, fmt.Errorf("hf.co/%s has no GGUF files; alpaca runs GGUF weights only (look for a repository ending in -GGUF)", repo)
	}
	if file != "" {
		for _, g := range groups {
			for _, f := range g.files {
				if f.Path == file {
					return g, nil
				}
			}
		}
		return hfGroup{}, fmt.Errorf("hf.co/%s has no file %s", repo, file)
	}
	if quant != "" {
		var match []hfGroup
		for _, g := range groups {
			if strings.EqualFold(g.quant, quant) {
				match = append(match, g)
			}
		}
		if len(match) == 0 {
			return hfGroup{}, fmt.Errorf("hf.co/%s has no %s file; it has %s", repo, strings.ToUpper(quant), quantList(groups))
		}
		if len(match) > 1 {
			// The same quantization at several file names; the shortest
			// path is the plainest, without "-imatrix" and the like.
			sort.Slice(match, func(i, j int) bool { return len(match[i].first()) < len(match[j].first()) })
		}
		return match[0], nil
	}
	if len(groups) == 1 {
		return groups[0], nil
	}
	for _, want := range preferredQuants {
		for _, g := range groups {
			if strings.EqualFold(g.quant, want) {
				return g, nil
			}
		}
	}
	return hfGroup{}, fmt.Errorf("hf.co/%s has several files; pick one with hf:%s:<quant>, from %s", repo, repo, quantList(groups))
}

func quantList(groups []hfGroup) string {
	seen := map[string]bool{}
	var names []string
	for _, g := range groups {
		label := g.quant
		if label == "" {
			label = path.Base(g.first())
		}
		if !seen[label] {
			seen[label] = true
			names = append(names, label)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// pickProjector chooses a vision projector, preferring full precision: it is
// small, and quantizing it costs more quality than it saves.
func pickProjector(projectors []hfEntry) *hfEntry {
	if len(projectors) == 0 {
		return nil
	}
	sort.Slice(projectors, func(i, j int) bool {
		rank := func(e hfEntry) int {
			q := strings.ToUpper(path.Base(e.Path))
			switch {
			case strings.Contains(q, "F16") && !strings.Contains(q, "BF16"):
				return 0
			case strings.Contains(q, "BF16"):
				return 1
			case strings.Contains(q, "F32"):
				return 2
			}
			return 3
		}
		if ri, rj := rank(projectors[i]), rank(projectors[j]); ri != rj {
			return ri < rj
		}
		return projectors[i].Path < projectors[j].Path
	})
	return &projectors[0]
}

func (in *installer) hfFile(repo string, e hfEntry, role string) fileSpec {
	f := fileSpec{
		name: path.Base(e.Path),
		url:  in.hfBase() + "/" + repo + "/resolve/main/" + escapePath(e.Path),
		size: e.entrySize(),
	}
	if role == "projector" {
		f.name = "projector-" + f.name
	}
	if e.LFS != nil && len(e.LFS.Oid) == 64 {
		f.sha256 = e.LFS.Oid
	}
	return f
}

func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// hfPlan resolves a Hugging Face reference to the files to download.
func (in *installer) hfPlan(ctx context.Context, r Ref) (*plan, error) {
	if in.opts.Offline {
		return nil, errors.New("installing from Hugging Face needs the network")
	}
	in.report(Progress{Status: "resolving", File: "hf.co/" + r.Repo})
	entries, err := in.hfList(ctx, r.Repo)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Type == "file" && (safeRepoPath(e.Path) != nil) {
			return nil, fmt.Errorf("hf.co/%s lists an unsafe file path %q", r.Repo, e.Path)
		}
	}
	groups, projectors := groupGGUF(entries)
	g, err := pickGroup(r.Repo, groups, r.Quant, r.File)
	if err != nil {
		return nil, err
	}

	label := g.quant
	if label == "" {
		label = stemName(g.first())
	}
	p := &plan{
		name:   "hf.co/" + r.Repo + ":" + label,
		source: "hf:" + r.Repo + "/" + g.first(),
	}
	for _, e := range g.files {
		p.files = append(p.files, in.hfFile(r.Repo, e, "model"))
	}
	if p.files[0].sha256 != "" {
		p.digest = "sha256:" + p.files[0].sha256
	}
	if proj := pickProjector(projectors); proj != nil {
		f := in.hfFile(r.Repo, *proj, "projector")
		p.projector = &f
	}
	return p, nil
}
