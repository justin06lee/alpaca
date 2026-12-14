package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Media types of the layers in an Ollama model manifest.
const (
	mediaModel     = "application/vnd.ollama.image.model"
	mediaProjector = "application/vnd.ollama.image.projector"
	mediaParams    = "application/vnd.ollama.image.params"
	mediaSystem    = "application/vnd.ollama.image.system"
	mediaAdapter   = "application/vnd.ollama.image.adapter"
	manifestAccept = "application/vnd.docker.distribution.manifest.v2+json"
)

// manifest is the Docker v2 manifest Ollama stores and serves for a model.
type manifest struct {
	SchemaVersion int     `json:"schemaVersion"`
	Layers        []layer `json:"layers"`
}

type layer struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

func (m manifest) find(mediaType string) *layer {
	for i := range m.Layers {
		if m.Layers[i].MediaType == mediaType {
			return &m.Layers[i]
		}
	}
	return nil
}

// digestHex validates a "sha256:<hex>" digest and returns the hex.
func digestHex(d string) (string, error) {
	hexPart, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(hexPart) != 64 {
		return "", fmt.Errorf("unsupported digest %q", d)
	}
	for _, c := range hexPart {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", fmt.Errorf("unsupported digest %q", d)
		}
	}
	return hexPart, nil
}

// OllamaDir is where Ollama keeps its models: $OLLAMA_MODELS, which Ollama
// itself honours, or ~/.ollama/models.
func OllamaDir() string {
	if dir := os.Getenv("OLLAMA_MODELS"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ollama", "models")
}

// OllamaModel is a model found in Ollama's store on this machine.
type OllamaModel struct {
	Name string
	Ref  Ref
	Size int64
	// Supported is false for something alpaca cannot run, with Reason saying
	// why.
	Supported bool
	Reason    string
}

// manifestPaths lists where Ollama may have written a manifest for ref, in
// the layouts its versions have used: manifests/<host>/... and, since 0.40,
// manifests-v2/ with ollama.com standing for the default registry.
func manifestPaths(dir string, r Ref) []string {
	hosts := []string{r.Host}
	if r.Host == ollamaRegistry {
		hosts = append(hosts, "ollama.com")
	}
	var out []string
	for _, root := range []string{"manifests", "manifests-v2"} {
		for _, h := range hosts {
			out = append(out, filepath.Join(dir, root, h, r.Namespace, r.Model, r.Tag))
		}
	}
	return out
}

// readLocalManifest loads the manifest for ref from Ollama's store, or
// reports fs.ErrNotExist when the model is not there.
func readLocalManifest(dir string, r Ref) (manifest, error) {
	for _, p := range manifestPaths(dir, r) {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m manifest
		if err := json.Unmarshal(data, &m); err != nil {
			return manifest{}, fmt.Errorf("ollama manifest %s: %w", p, err)
		}
		return m, nil
	}
	return manifest{}, fs.ErrNotExist
}

// blobPath is where Ollama keeps the blob with the given digest.
func blobPath(dir, digest string) (string, error) {
	h, err := digestHex(digest)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "blobs", "sha256-"+h), nil
}

// ListOllama finds every model in Ollama's store on this machine. It reads
// files only; the daemon need not be running, or even installed.
func ListOllama(dir string) ([]OllamaModel, error) {
	if dir == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []OllamaModel
	for _, root := range []string{"manifests", "manifests-v2"} {
		base := filepath.Join(dir, root)
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == base && isNotExist(err) {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			rel, err := filepath.Rel(base, p)
			if err != nil {
				return nil
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) != 4 {
				return nil
			}
			host := parts[0]
			if host == "ollama.com" {
				host = ollamaRegistry
			}
			r := Ref{Kind: SourceOllama, Host: host, Namespace: parts[1], Model: parts[2], Tag: parts[3]}
			name := r.OllamaName()
			if seen[name] {
				return nil
			}
			seen[name] = true
			r.Raw = name
			om := OllamaModel{Name: name, Ref: r}
			m, err := readLocalManifest(dir, r)
			switch {
			case err != nil:
				om.Reason = err.Error()
			case m.find(mediaAdapter) != nil:
				om.Reason = "uses a LoRA adapter, which alpaca does not load"
			case m.find(mediaModel) == nil:
				om.Reason = "has no weights layer"
			default:
				om.Supported = true
				om.Size = m.find(mediaModel).Size
				if p := m.find(mediaProjector); p != nil {
					om.Size += p.Size
				}
			}
			out = append(out, om)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ollamaPlan resolves an Ollama reference: from the store on this machine
// when the model is there, and from the registry otherwise.
func (in *installer) ollamaPlan(ctx context.Context, r Ref) (*plan, error) {
	p := &plan{name: r.OllamaName(), source: "ollama:" + r.OllamaName()}

	m, err := readLocalManifest(in.opts.OllamaDir, r)
	local := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if !local {
		if in.opts.Offline {
			return nil, fmt.Errorf("%s is not in Ollama's store on this machine (%s)", p.name, in.opts.OllamaDir)
		}
		in.report(Progress{Status: "resolving", File: p.name})
		m, err = in.registryManifest(ctx, r)
		if err != nil {
			return nil, err
		}
	}

	if m.find(mediaAdapter) != nil {
		return nil, fmt.Errorf("%s uses a LoRA adapter, which alpaca does not load", p.name)
	}
	weights := m.find(mediaModel)
	if weights == nil {
		return nil, fmt.Errorf("%s has no weights layer", p.name)
	}
	p.digest = weights.Digest

	add := func(l *layer, role string) error {
		h, err := digestHex(l.Digest)
		if err != nil {
			return err
		}
		f := fileSpec{name: role + ".gguf", size: l.Size, sha256: h}
		if local {
			if f.linkFrom, err = blobPath(in.opts.OllamaDir, l.Digest); err != nil {
				return err
			}
		} else {
			f.url = in.registryURL(r, "blobs/"+l.Digest)
		}
		if role == "model" {
			p.files = append(p.files, f)
		} else {
			p.projector = &f
		}
		return nil
	}
	if err := add(weights, "model"); err != nil {
		return nil, err
	}
	if proj := m.find(mediaProjector); proj != nil {
		if err := add(proj, "projector"); err != nil {
			return nil, err
		}
	}
	p.linked = local

	// The small layers: sampling defaults and a shipped system prompt.
	if l := m.find(mediaParams); l != nil && l.Size < 1<<20 {
		if data, err := in.smallBlob(ctx, r, *l, local); err == nil {
			p.params = parseOllamaParams(data)
		}
	}
	if l := m.find(mediaSystem); l != nil && l.Size < 1<<20 {
		if data, err := in.smallBlob(ctx, r, *l, local); err == nil {
			p.params.System = string(data)
		}
	}
	return p, nil
}

// smallBlob reads a small layer from the local store or the registry.
func (in *installer) smallBlob(ctx context.Context, r Ref, l layer, local bool) ([]byte, error) {
	if local {
		path, err := blobPath(in.opts.OllamaDir, l.Digest)
		if err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	}
	data, _, err := in.fetch.getSmall(ctx, in.registryURL(r, "blobs/"+l.Digest), "", 1<<20)
	return data, err
}

func (in *installer) registryURL(r Ref, suffix string) string {
	base := in.opts.OllamaRegistry
	if base == "" || r.Host != ollamaRegistry {
		base = "https://" + r.Host
	}
	return strings.TrimRight(base, "/") + "/v2/" + r.Namespace + "/" + r.Model + "/" + suffix
}

func (in *installer) registryManifest(ctx context.Context, r Ref) (manifest, error) {
	data, _, err := in.fetch.getSmall(ctx, in.registryURL(r, "manifests/"+r.Tag), manifestAccept, 4<<20)
	if err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Status == 404 {
			return manifest{}, fmt.Errorf("%s was not found in Ollama's registry, or in Ollama's store on this machine", r.OllamaName())
		}
		return manifest{}, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return manifest{}, fmt.Errorf("unreadable manifest for %s: %w", r.OllamaName(), err)
	}
	return m, nil
}

// parseOllamaParams keeps the generation defaults alpaca can apply.
func parseOllamaParams(data []byte) Params {
	var raw struct {
		Temperature *float64 `json:"temperature"`
		TopK        *int     `json:"top_k"`
		TopP        *float64 `json:"top_p"`
		Stop        []string `json:"stop"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return Params{}
	}
	return Params{Temperature: raw.Temperature, TopK: raw.TopK, TopP: raw.TopP, Stop: raw.Stop}
}
