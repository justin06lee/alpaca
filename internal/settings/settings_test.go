package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for _, tc := range []struct {
		key, in, want string
		bad           bool
	}{
		{key: "temperature", in: "0.70", want: "0.7"},
		{key: "temperature", in: "9", bad: true},
		{key: "temperature", in: "warm", bad: true},
		{key: "ctx-size", in: "32768", want: "32768"},
		{key: "ctx-size", in: "1.5", bad: true},
		{key: "kv-offload", in: "false", want: "off"},
		{key: "kv-offload", in: "maybe", bad: true},
		{key: "flash-attn", in: "ON", want: "on"},
		{key: "cache-type-k", in: "q4_k", bad: true},
		{key: "n-gpu-layers", in: "all", want: "all"},
		{key: "n-gpu-layers", in: "99", want: "99"},
		{key: "n-gpu-layers", in: "99; rm -rf", bad: true},
		{key: "tensor-split", in: "3,1", want: "3,1"},
		{key: "chat-template-kwargs", in: `{ "enable_thinking": false }`, want: `{"enable_thinking":false}`},
		{key: "chat-template-kwargs", in: `[1]`, bad: true},
		{key: "keep-alive", in: "30m", want: "30m"},
		{key: "keep-alive", in: "Forever", want: "forever"},
		{key: "keep-alive", in: "soon", bad: true},
		{key: "samplers", in: "top_k;temperature", want: "top_k;temperature"},
		{key: "draft-model", in: "qwen3:0.6b", want: "qwen3:0.6b"},
		{key: "draft-model", in: "../etc/passwd", bad: true},
	} {
		d, ok := Lookup(tc.key)
		if !ok {
			t.Fatalf("no setting %s", tc.key)
		}
		got, err := d.Normalize(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("%s=%q accepted as %q", tc.key, tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s=%q: got %q, %v; want %q", tc.key, tc.in, got, err, tc.want)
		}
	}
}

func TestLookupUnderstandsShortAndLlamaNames(t *testing.T) {
	for in, want := range map[string]string{
		"ctx": "ctx-size", "temp": "temperature", "ngl": "n-gpu-layers",
		"top_p": "top-p", "repeat_penalty": "repeat-penalty", "--min-p": "min-p",
		"mirostat_tau": "mirostat-ent",
	} {
		d, ok := Lookup(in)
		if !ok || d.Key != want {
			t.Errorf("Lookup(%q) = %v, want %s", in, d, want)
		}
	}
	if err := UnknownError("temprature"); !strings.Contains(err.Error(), "temperature") {
		t.Errorf("no suggestion: %v", err)
	}
}

func TestEveryDefIsComplete(t *testing.T) {
	groups := map[string]bool{}
	for _, g := range Groups {
		groups[g.Key] = true
	}
	seen := map[string]bool{}
	for _, d := range Defs {
		if seen[d.Key] {
			t.Errorf("%s twice", d.Key)
		}
		seen[d.Key] = true
		if !groups[d.Group] || d.Help == "" || d.Default == "" {
			t.Errorf("%s is missing a group, help or default", d.Key)
		}
		switch {
		case d.Scope == Load && !d.Engine && d.Flag == "":
			t.Errorf("load setting %s has no flag", d.Key)
		case d.Scope == Request && d.Param == "":
			t.Errorf("request setting %s has no field", d.Key)
		case d.Kind == Enum && len(d.Choices) == 0:
			t.Errorf("%s has no choices", d.Key)
		}
	}
}

func TestResolvePrecedence(t *testing.T) {
	f := &File{}
	mustSet(t, f, "", "temperature", "0.5")
	mustSet(t, f, "", "top-k", "20")
	mustSet(t, f, "qwen", "temperature", "0.3")
	vals := Resolve(f, "qwen", map[string]string{"top-k": "5"}, map[string]string{"top-p": "0.8", "temperature": "0.9"})
	want := map[string]struct {
		v string
		s Source
	}{
		"temperature": {"0.3", FromModel},
		"top-k":       {"5", FromSession},
		"top-p":       {"0.8", FromModelFile},
		"min-p":       {"", FromDefault},
	}
	for key, w := range want {
		v, _ := Get(vals, key)
		if v.Value != w.v || v.Source != w.s {
			t.Errorf("%s = %q from %s, want %q from %s", key, v.Value, v.Source, w.v, w.s)
		}
	}
	other := Resolve(f, "llama", nil, nil)
	if v, _ := Get(other, "temperature"); v.Value != "0.5" || v.Source != FromGlobal {
		t.Errorf("another model got %q from %s", v.Value, v.Source)
	}
}

func mustSet(t *testing.T, f *File, model, key, value string) {
	t.Helper()
	if _, err := f.Set(model, key, value); err != nil {
		t.Fatal(err)
	}
}

func TestLoadArgsAndRequestParams(t *testing.T) {
	f := &File{}
	mustSet(t, f, "", "kv-offload", "off")
	mustSet(t, f, "", "cpu-moe", "on")
	mustSet(t, f, "", "swa-full", "off")
	mustSet(t, f, "", "cache-type-k", "q8_0")
	mustSet(t, f, "", "ctx", "4096")
	mustSet(t, f, "", "samplers", "top_k;temperature")
	mustSet(t, f, "", "min-p", "0.1")
	mustSet(t, f, "", "seed", "42")
	mustSet(t, f, "", "ignore-eos", "on")
	vals := Resolve(f, "m", nil, nil)

	args := strings.Join(LoadArgs(vals), " ")
	if args != "--cache-type-k q8_0 --no-kv-offload --cpu-moe" {
		t.Errorf("args = %q", args)
	}
	params := RequestParams(vals)
	want := map[string]any{
		"samplers": []string{"top_k", "temperature"}, "min_p": 0.1, "seed": int64(42), "ignore_eos": true,
	}
	if !reflect.DeepEqual(params, want) {
		t.Errorf("params = %#v", params)
	}
}

func TestExtraArgs(t *testing.T) {
	args, err := ExtraArgs(`--override-kv 'tokenizer.ggml.add_bos_token=bool:false' -v`)
	if err != nil || len(args) != 3 || args[1] != "tokenizer.ggml.add_bos_token=bool:false" {
		t.Errorf("args = %q, %v", args, err)
	}
	for _, bad := range []string{"--host 0.0.0.0", "--tools all", "-hf x/y", "--api-key=k", "--webui", "--agent", "-m /etc/x.gguf", `--lora "x`} {
		if _, err := ExtraArgs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestStoreRoundTripAndDropsBadValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	s := Open(path)
	if f, err := s.Load(); err != nil || len(f.Global) != 0 {
		t.Fatalf("missing file: %v, %v", f, err)
	}
	if _, err := s.Update(func(f *File) error {
		mustSet(t, f, "", "temp", "0.6")
		mustSet(t, f, "qwen", "ctx", "16384")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f, err := s.Load()
	if err != nil || f.Global["temperature"] != "0.6" || f.Models["qwen"]["ctx-size"] != "16384" {
		t.Fatalf("round trip: %+v, %v", f, err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode().Perm())
	}

	// A hand edit with a stray key or a value that would slip a flag in.
	os.WriteFile(path, []byte(`{"global":{"temperature":"0.6","bogus":"1","n-gpu-layers":"1 --host 0.0.0.0"}}`), 0o600)
	f, err = s.Load()
	if err != nil || len(f.Global) != 1 || f.Global["temperature"] != "0.6" {
		t.Errorf("bad values kept: %+v, %v", f.Global, err)
	}

	os.WriteFile(path, []byte(`{nope`), 0o600)
	if _, err := s.Load(); err == nil {
		t.Error("broken file read without complaint")
	}

	// Unset clears the layer, and an empty model entry goes with it.
	os.Remove(path)
	s.Update(func(f *File) error { mustSet(t, f, "qwen", "ctx", "1024"); return nil })
	f, _ = s.Update(func(f *File) error { _, err := f.Unset("qwen", "ctx-size"); return err })
	if len(f.Models) != 0 {
		t.Errorf("empty model entry left behind: %+v", f.Models)
	}
}
