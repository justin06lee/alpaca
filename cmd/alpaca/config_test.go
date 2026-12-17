package main

import (
	"flag"
	"reflect"
	"strings"
	"testing"
)

func TestSeparateFlagsKeepsNegativeValues(t *testing.T) {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.String("model", "", "")
	fs.Bool("changed", false, "")
	flags, pos := separateFlags(fs, []string{"set", "seed", "-1", "--model", "qwen3:8b", "--changed", "cache-ram", "-1"})
	if !reflect.DeepEqual(flags, []string{"--model", "qwen3:8b", "--changed"}) {
		t.Errorf("flags = %q", flags)
	}
	if !reflect.DeepEqual(pos, []string{"set", "seed", "-1", "cache-ram", "-1"}) {
		t.Errorf("pos = %q", pos)
	}
}

func TestAssignments(t *testing.T) {
	got, err := assignments([]string{"temp", "0.6", "top_k=20", "ctx", "32768"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"temperature": "0.6", "top-k": "20", "ctx-size": "32768"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	for _, bad := range [][]string{{"temp"}, {"temp", "hot"}, {"warp=9"}} {
		if _, err := assignments(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSetFlag(t *testing.T) {
	s := setFlag{}
	if err := s.Set("ngl=all"); err != nil || s["n-gpu-layers"] != "all" {
		t.Errorf("set = %v, %v", s, err)
	}
	if err := s.Set("ngl"); err == nil || !strings.Contains(err.Error(), "key=value") {
		t.Errorf("missing value accepted: %v", err)
	}
}

func TestWrapCommandKeepsFlagsWithValues(t *testing.T) {
	lines := wrapCommand([]string{"llama-server", "--model", "/m/a b.gguf", "--cache-ram", "-1", "--jinja", "--ctx-size", "8192"})
	want := []string{"llama-server \\", "  --model '/m/a b.gguf' \\", "  --cache-ram -1 \\", "  --jinja \\", "  --ctx-size 8192"}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("lines =\n%s", strings.Join(lines, "\n"))
	}
}
