package gguf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/justin06lee/alpaca/internal/gguf/gguftest"
)

func TestReadChatModel(t *testing.T) {
	data := gguftest.New().
		String("general.architecture", "qwen3").
		String("general.type", "model").
		String("general.name", "Qwen3 4B").
		String("general.size_label", "4B").
		U32("general.file_type", 15).
		U32("qwen3.context_length", 40960).
		StringArray("tokenizer.ggml.tokens", 1000).
		F32Array("tokenizer.ggml.scores", 1000).
		String("tokenizer.chat_template", "{% if tools %}{{ tools }}{% endif %}").
		F32("general.sampling.temp", 0.6).
		U32("general.sampling.top_k", 20).
		Tensor("token_embd.weight", 2560, 151936).
		Tensor("output_norm.weight", 2560).
		Bytes()

	info, err := Read(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if info.Architecture != "qwen3" || info.Name != "Qwen3 4B" || info.ContextLength != 40960 {
		t.Fatalf("info = %+v", info)
	}
	if info.Quantization() != "Q4_K_M" {
		t.Errorf("quantization = %q", info.Quantization())
	}
	if want := uint64(2560*151936 + 2560); info.ParameterCount != want {
		t.Errorf("params = %d, want %d", info.ParameterCount, want)
	}
	if info.ParameterSize() != "389M" {
		t.Errorf("parameter size = %q", info.ParameterSize())
	}
	if info.IsEmbedding() || info.IsProjector() || !info.SupportsTools() {
		t.Errorf("kind misread: embedding=%v projector=%v tools=%v",
			info.IsEmbedding(), info.IsProjector(), info.SupportsTools())
	}
	if info.Temperature == nil || math.Abs(*info.Temperature-0.6) > 1e-6 || info.TopK == nil || *info.TopK != 20 {
		t.Errorf("sampling = %v %v", info.Temperature, info.TopK)
	}
	if info.TopP != nil {
		t.Errorf("top_p invented: %v", *info.TopP)
	}
}

func TestReadEmbeddingModel(t *testing.T) {
	data := gguftest.New().
		String("general.architecture", "bert").
		U32("bert.pooling_type", 2).
		Bytes()
	info, err := Read(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsEmbedding() {
		t.Fatal("bert not recognised as an embedding model")
	}
	if info.Quantization() != "" {
		t.Errorf("quantization without a file type = %q", info.Quantization())
	}

	// A decoder repurposed for embeddings: pooling, no template.
	data = gguftest.New().
		String("general.architecture", "qwen3").
		U32("qwen3.pooling_type", 3).
		Bytes()
	if info, _ := Read(bytes.NewReader(data)); !info.IsEmbedding() {
		t.Fatal("pooled decoder without a template not recognised as embedding")
	}
}

func TestReadProjector(t *testing.T) {
	data := gguftest.New().String("general.architecture", "clip").String("general.type", "mmproj").Bytes()
	info, err := Read(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsProjector() {
		t.Fatal("projector not recognised")
	}
}

func TestReadRejectsGarbage(t *testing.T) {
	cases := map[string][]byte{
		"empty":     nil,
		"short":     []byte("GG"),
		"not gguf":  []byte("PK\x03\x04 this is a zip file, not weights"),
		"html page": []byte("<!DOCTYPE html><html>Repository not found</html>"),
	}
	for name, data := range cases {
		if _, err := Read(bytes.NewReader(data)); !errors.Is(err, ErrNotGGUF) {
			t.Errorf("%s: err = %v, want ErrNotGGUF", name, err)
		}
	}
}

func TestReadTruncatedHeader(t *testing.T) {
	data := gguftest.New().String("general.architecture", "llama").Tensor("w", 4, 4).Bytes()
	// Cut inside the tensor directory.
	cut := data[:len(data)-64-10]
	if _, err := Read(bytes.NewReader(cut)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want unexpected EOF", err)
	}
}

func TestReadRefusesHugeCounts(t *testing.T) {
	var out bytes.Buffer
	binary.Write(&out, binary.LittleEndian, uint32(magic))
	binary.Write(&out, binary.LittleEndian, uint32(3))
	binary.Write(&out, binary.LittleEndian, uint64(0))
	binary.Write(&out, binary.LittleEndian, uint64(1))
	// One key whose string claims to be 1 TB long.
	binary.Write(&out, binary.LittleEndian, uint64(1<<40))
	if _, err := Read(bytes.NewReader(out.Bytes())); err == nil {
		t.Fatal("a terabyte-long key was accepted")
	}
}

func TestReadFileOnRealModels(t *testing.T) {
	// Opt-in: reads whatever GGUF blobs an Ollama install has left on disk.
	dir := os.Getenv("ALPACA_GGUF_DIR")
	if dir == "" {
		t.Skip("set ALPACA_GGUF_DIR to a directory of GGUF files")
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "sha256-*"))
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || st.Size() < 1<<20 {
			continue
		}
		info, err := ReadFile(p)
		if err != nil {
			t.Logf("%s: %v", filepath.Base(p), err)
			continue
		}
		t.Logf("%s: arch=%s name=%q params=%s quant=%s ctx=%d embed=%v tools=%v",
			filepath.Base(p)[:19], info.Architecture, info.Name, info.ParameterSize(),
			info.Quantization(), info.ContextLength, info.IsEmbedding(), info.SupportsTools())
	}
}

// A file with one of a model's 49 layers is a sidecar, not a model; a whole
// model, a model with no layer count, and the empty first shard of a split
// are not.
func TestIsPartial(t *testing.T) {
	sidecar := gguftest.New().
		String("general.architecture", "qwen4exp").String("general.type", "model").
		U32("qwen4exp.block_count", 49).U32("qwen4exp.nextn_predict_layers", 1).
		Tensor("blk.48.nextn.eh_proj.weight", 64, 64).Tensor("blk.48.attn_q.weight", 64, 64).
		Bytes()
	whole := gguftest.New().
		String("general.architecture", "llama").U32("llama.block_count", 4).
		Tensor("blk.0.attn_q.weight", 8, 8).Tensor("blk.1.attn_q.weight", 8, 8).
		Tensor("blk.2.attn_q.weight", 8, 8).Tensor("blk.3.attn_q.weight", 8, 8).
		Bytes()
	firstShard := gguftest.New().
		String("general.architecture", "llama").U32("llama.block_count", 40).
		U32("split.count", 2).U32("split.no", 0).
		Bytes()
	for name, c := range map[string]struct {
		data []byte
		want bool
	}{
		"sidecar":     {sidecar, true},
		"whole":       {whole, false},
		"first shard": {firstShard, false},
		"no layers":   {gguftest.Chat("llama"), false},
	} {
		info, err := Read(bytes.NewReader(c.data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := info.IsPartial(); got != c.want {
			t.Errorf("%s: IsPartial = %v (blocks %d of %d), want %v", name, got, info.BlocksPresent, info.BlockCount, c.want)
		}
	}
}
