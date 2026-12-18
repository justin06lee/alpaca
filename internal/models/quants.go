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

// bitsPerWeight is the fewest bits a weight takes at a quantization, by
// its label's family: llama.cpp keeps some tensors at higher precision, so
// real files only ever come out larger than this.
func bitsPerWeight(quant string) float64 {
	q := strings.TrimPrefix(strings.ToUpper(quant), "UD-")
	switch {
	case q == "F32":
		return 32
	case q == "BF16", q == "F16":
		return 16
	case strings.HasPrefix(q, "MXFP4"):
		return 4.25
	case strings.HasPrefix(q, "TQ1"):
		return 1.69
	case strings.HasPrefix(q, "TQ2"):
		return 2.06
	}
	digits := strings.TrimLeft(q, "IQ")
	if digits == "" || digits[0] < '1' || digits[0] > '8' {
		return 0
	}
	n := float64(digits[0] - '0')
	if strings.HasPrefix(q, "IQ") {
		return n + 0.06
	}
	return map[float64]float64{1: 1.5, 2: 2.6, 3: 3.4, 4: 4.5, 5: 5.5, 6: 6.56, 7: 7, 8: 8.5}[n]
}

// PlausibleSize reports whether a file of size bytes can hold a model of
// params weights at that quantization. A file less than half the size it
// should be is not the model: a draft head, a calibration file, a part.
// With either number unknown there is nothing to judge, and it passes.
func PlausibleSize(quant string, size, params int64) bool {
	bpw := bitsPerWeight(quant)
	if bpw == 0 || params <= 0 || size <= 0 {
		return true
	}
	return float64(size) >= 0.5*float64(params)*bpw/8
}
