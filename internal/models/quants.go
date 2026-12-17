package models

import (
	"sort"
	"strings"
)

// HFFile is one file in a Hugging Face repository listing.
type HFFile struct {
	Path string
	Size int64
}

// QuantGroup is one quantization a repository offers: its tag as an install
// names it, its size, and how many files it is split into.
type QuantGroup struct {
	Quant string `json:"tag"`
	Size  int64  `json:"size"`
	Files int    `json:"files"`
}

// GroupQuants sorts a repository's files into the quantizations an install
// can pick by tag, the way an install sees them, and reports whether it
// carries a vision projector. A tag found at several file names counts
// once, as the plainest one, which is the one an install would take.
func GroupQuants(files []HFFile) (groups []QuantGroup, vision bool) {
	entries := make([]hfEntry, len(files))
	for i, f := range files {
		entries[i] = hfEntry{Type: "file", Path: f.Path, Size: f.Size}
	}
	all, projectors := groupGGUF(entries)
	sort.SliceStable(all, func(i, j int) bool { return len(all[i].first()) < len(all[j].first()) })
	seen := map[string]bool{}
	for _, g := range all {
		key := strings.ToUpper(g.quant)
		if g.quant == "" || seen[key] {
			continue
		}
		seen[key] = true
		groups = append(groups, QuantGroup{Quant: g.quant, Size: g.size(), Files: len(g.files)})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Size < groups[j].Size })
	return groups, len(projectors) > 0
}

// PreferredQuant is the tag an install picks when none is named.
func PreferredQuant(groups []QuantGroup) string {
	if len(groups) == 1 {
		return groups[0].Quant
	}
	for _, want := range preferredQuants {
		for _, g := range groups {
			if strings.EqualFold(g.Quant, want) {
				return g.Quant
			}
		}
	}
	return ""
}
