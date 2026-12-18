package main

import "testing"

func TestParamsFor(t *testing.T) {
	for name, want := range map[string]string{
		"qwen4-35b-a3b":  "35B · 3B active",
		"qwen3.5-9b":     "9B",
		"qwen3.5-0.8b":   "0.8B",
		"gemma-3-1b-it":  "1B",
		"gemma-4-e4b-it": "7.5B",
		"gpt-oss-20b":    "20B",
		"lfm2.5-24b-a2b": "24B · 2B active",
		"smollm2-360m":   "360M",
		"bge-m3":         "7.5B",
	} {
		if got := paramsFor(name, 7_500_000_000); got != want {
			t.Errorf("paramsFor(%q) = %q, want %q", name, got, want)
		}
	}
	if got := paramLabel(1_000_000_000); got != "1.0B" {
		t.Errorf("paramLabel(1e9) = %q", got)
	}
}

func TestNameFor(t *testing.T) {
	m := hfModel{ID: "unsloth/Qwen3-8B-GGUF"}
	if got := nameFor(m); got != "qwen3-8b" {
		t.Errorf("from the repo: %q", got)
	}
	m.CardData.BaseModel = []any{"Qwen/Qwen3.5-9B"}
	if got := nameFor(m); got != "qwen3.5-9b" {
		t.Errorf("from the base: %q", got)
	}
	if got := familyOf("qwen4-35b-a3b"); got != "qwen4" {
		t.Errorf("family %q", got)
	}
}

func TestNameParams(t *testing.T) {
	for name, want := range map[string]int64{
		"nvidia-nemotron-3.5-super-vl-120b-a12b-bf16": 120_000_000_000,
		"qwen3.5-0.8b": 800_000_000,
		"smollm2-360m": 360_000_000,
		"bge-m3":       0,
	} {
		if got := nameParams(name); got != want {
			t.Errorf("nameParams(%q) = %d, want %d", name, got, want)
		}
	}
}
