// Package gguf reads the metadata at the head of a GGUF weights file.
//
// GGUF is the single-file format llama.cpp loads, and the one Ollama stores
// its models in. alpaca reads the header to describe a model it installs —
// architecture, parameter count, quantization, context length, whether it is
// a chat or an embedding model — without loading any weights or depending on
// anything but the file itself.
//
// Only the header is read: the key/value metadata and the tensor directory
// after it. The tensor data, which is nearly all of a multi-gigabyte file, is
// never touched.
package gguf

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

// magic is "GGUF" read as a little-endian uint32.
const magic = 0x46554747

// Limits that keep a corrupt or hostile header from making the reader
// allocate without bound. Real files sit far below each of them: the longest
// strings are chat templates of a few tens of kilobytes, and the largest
// arrays are tokenizer vocabularies of a few hundred thousand entries.
const (
	maxStringLen  = 16 << 20
	maxArrayLen   = 1 << 26
	maxKVCount    = 1 << 20
	maxTensors    = 1 << 22
	maxDimensions = 8
)

// value types, as numbered by the GGUF specification.
const (
	typeUint8   = 0
	typeInt8    = 1
	typeUint16  = 2
	typeInt16   = 3
	typeUint32  = 4
	typeInt32   = 5
	typeFloat32 = 6
	typeBool    = 7
	typeString  = 8
	typeArray   = 9
	typeUint64  = 10
	typeInt64   = 11
	typeFloat64 = 12
)

// Info is what alpaca wants to know about a model file.
type Info struct {
	Version uint32
	// Architecture is general.architecture: "llama", "qwen3", "bert"...
	Architecture string
	// Type is general.type: "model" for ordinary weights, "mmproj" for a
	// vision projector, "adapter" for a LoRA. Empty in older files.
	Type     string
	Name     string
	Basename string
	// SizeLabel is the publisher's own size, like "8B", when present.
	SizeLabel string
	// FileType is general.file_type, the llama.cpp quantization enum.
	FileType int
	// ParameterCount is summed from the tensor directory, so it is present
	// even when the publisher wrote no size label.
	ParameterCount uint64
	ContextLength  int
	// ChatTemplate is the Jinja template the model was trained to read. An
	// empty template marks a model that is not meant for chat.
	ChatTemplate string
	// HasPooling reports a <arch>.pooling_type key, which embedding models
	// carry and chat models do not.
	HasPooling bool
	// SplitCount is split.count for a model sharded across several files.
	SplitCount int
	SplitIndex int

	// BlockCount is the model's number of layers, as its header says, and
	// BlocksPresent how many of them this file has tensors for.
	BlockCount    int
	BlocksPresent int

	// Sampling defaults the publisher recommends, when the file carries them.
	Temperature *float64
	TopK        *int
	TopP        *float64
}

// ReadFile reads the header of the file at path.
func ReadFile(path string) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	info, err := Read(f)
	if err != nil {
		return Info{}, fmt.Errorf("%s: %w", path, err)
	}
	return info, nil
}

// ErrNotGGUF is returned for a file that does not start with the GGUF magic.
var ErrNotGGUF = errors.New("not a GGUF file")

// Read parses a GGUF header from r.
func Read(r io.Reader) (Info, error) {
	info, _, err := read(r, false)
	return info, err
}

// Detail is everything in a header worth showing a person: every metadata
// value, and what the tensors are made of.
type Detail struct {
	// Metadata is every key, sorted, with its value as text. Arrays are
	// summarised by their length and element type; the chat template is
	// left out, being Info.ChatTemplate.
	Metadata []KV
	// Tensors counts the tensors and parameters of each storage type.
	Tensors []TensorType
	// TensorCount is how many tensors there are in all.
	TensorCount int
	// Blocks is the number of repeating layers (blk.N).
	Blocks int
}

// KV is one metadata entry.
type KV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// TensorType is how much of a model is stored one way.
type TensorType struct {
	Type    string `json:"type"`
	Tensors int    `json:"tensors"`
	Params  uint64 `json:"params"`
}

// InspectFile reads a header in full, for describing a model to a person.
func InspectFile(path string) (Info, *Detail, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, nil, err
	}
	defer f.Close()
	info, detail, err := read(f, true)
	if err != nil {
		return Info{}, nil, fmt.Errorf("%s: %w", path, err)
	}
	return info, detail, nil
}

func read(r io.Reader, full bool) (Info, *Detail, error) {
	rd := &reader{r: bufio.NewReaderSize(r, 1<<16)}

	if m := rd.u32(); rd.err != nil || m != magic {
		if rd.err != nil && !errors.Is(rd.err, io.EOF) && !errors.Is(rd.err, io.ErrUnexpectedEOF) {
			return Info{}, nil, rd.err
		}
		return Info{}, nil, ErrNotGGUF
	}
	var info Info
	info.Version = rd.u32()
	if rd.err == nil && (info.Version < 2 || info.Version > 3) {
		// Version 1 used 32-bit counts and has not been written since 2023.
		return Info{}, nil, fmt.Errorf("unsupported GGUF version %d", info.Version)
	}
	tensors := rd.u64()
	kvs := rd.u64()
	if rd.err != nil {
		return Info{}, nil, rd.fail()
	}
	if kvs > maxKVCount || tensors > maxTensors {
		return Info{}, nil, errors.New("GGUF header counts are implausibly large")
	}

	values := map[string]any{}
	for i := uint64(0); i < kvs; i++ {
		key := rd.str()
		typ := rd.u32()
		if rd.err != nil {
			return Info{}, nil, rd.fail()
		}
		v := rd.value(typ, full || interesting(key))
		if rd.err != nil {
			return Info{}, nil, rd.fail()
		}
		if v != nil {
			values[key] = v
		}
	}

	var (
		params uint64
		byType = map[uint32]*TensorType{}
		blocks = map[string]bool{}
	)
	for i := uint64(0); i < tensors; i++ {
		// Names are short; reading them tells which layers the file holds.
		if name := rd.str(); strings.HasPrefix(name, "blk.") {
			n, _, _ := strings.Cut(strings.TrimPrefix(name, "blk."), ".")
			blocks[n] = true
		}
		dims := rd.u32()
		if rd.err == nil && dims > maxDimensions {
			return Info{}, nil, fmt.Errorf("tensor with %d dimensions", dims)
		}
		count := uint64(1)
		for d := uint32(0); d < dims; d++ {
			n := rd.u64()
			if n != 0 && count > math.MaxUint64/n {
				return Info{}, nil, errors.New("tensor shape overflows")
			}
			count *= n
		}
		typ := rd.u32()
		rd.u64() // data offset
		if rd.err != nil {
			return Info{}, nil, rd.fail()
		}
		params += count
		if full {
			t := byType[typ]
			if t == nil {
				t = &TensorType{Type: TypeName(typ)}
				byType[typ] = t
			}
			t.Tensors++
			t.Params += count
		}
	}
	info.ParameterCount = params

	info.Architecture, _ = values["general.architecture"].(string)
	info.Type, _ = values["general.type"].(string)
	info.Name, _ = values["general.name"].(string)
	info.Basename, _ = values["general.basename"].(string)
	info.SizeLabel, _ = values["general.size_label"].(string)
	info.ChatTemplate, _ = values["tokenizer.chat_template"].(string)
	if n, ok := asInt(values["general.file_type"]); ok {
		info.FileType = n
	} else {
		info.FileType = -1
	}
	if n, ok := asInt(values["split.count"]); ok {
		info.SplitCount = n
	}
	if n, ok := asInt(values["split.no"]); ok {
		info.SplitIndex = n
	}
	if arch := info.Architecture; arch != "" {
		if n, ok := asInt(values[arch+".context_length"]); ok {
			info.ContextLength = n
		}
		_, info.HasPooling = values[arch+".pooling_type"]
		if n, ok := asInt(values[arch+".block_count"]); ok {
			info.BlockCount = n
		}
	}
	info.BlocksPresent = len(blocks)
	if f, ok := asFloat(values["general.sampling.temp"]); ok {
		info.Temperature = &f
	}
	if f, ok := asFloat(values["general.sampling.top_p"]); ok {
		info.TopP = &f
	}
	if n, ok := asInt(values["general.sampling.top_k"]); ok {
		info.TopK = &n
	}
	if !full {
		return info, nil, nil
	}
	detail := &Detail{TensorCount: int(tensors), Blocks: len(blocks)}
	for _, t := range byType {
		detail.Tensors = append(detail.Tensors, *t)
	}
	sort.Slice(detail.Tensors, func(i, j int) bool { return detail.Tensors[i].Params > detail.Tensors[j].Params })
	for k, v := range values {
		if k == "tokenizer.chat_template" {
			continue
		}
		detail.Metadata = append(detail.Metadata, KV{Key: k, Value: describe(v)})
	}
	sort.Slice(detail.Metadata, func(i, j int) bool { return detail.Metadata[i].Key < detail.Metadata[j].Key })
	return info, detail, nil
}

// interesting reports whether a key's value is worth keeping. Everything else
// is skipped without being decoded, which is what keeps a 150,000-entry
// vocabulary from being turned into 150,000 Go strings.
func interesting(key string) bool {
	switch {
	case strings.HasPrefix(key, "general."),
		strings.HasPrefix(key, "split."),
		key == "tokenizer.chat_template",
		strings.HasSuffix(key, ".context_length"),
		strings.HasSuffix(key, ".block_count"),
		strings.HasSuffix(key, ".pooling_type"):
		return true
	}
	return false
}

// embeddingArchitectures are encoder families llama.cpp runs only for
// embeddings. A file of one of these is an embedding model whatever else it
// says about itself.
var embeddingArchitectures = map[string]bool{
	"bert":            true,
	"nomic-bert":      true,
	"nomic-bert-moe":  true,
	"jina-bert-v2":    true,
	"jina-bert-v3":    true,
	"modern-bert":     true,
	"neo-bert":        true,
	"t5encoder":       true,
	"gemma-embedding": true,
}

// IsEmbedding reports whether the model produces embeddings rather than chat.
func (i Info) IsEmbedding() bool {
	if embeddingArchitectures[i.Architecture] {
		return true
	}
	// A decoder converted for embeddings (Qwen3-Embedding, for one) keeps a
	// decoder architecture but gains a pooling type and loses its chat
	// template.
	return i.HasPooling && i.ChatTemplate == ""
}

// IsPartial reports a file holding only a few of its model's layers: a
// speculative-decoding sidecar (a multi-token-prediction head, a draft)
// that names the whole model in its header. llama.cpp cannot run one on
// its own. The first shard of a split model holds no layers either, so a
// split file never counts.
func (i Info) IsPartial() bool {
	return i.SplitCount <= 1 && i.BlockCount >= 4 && i.BlocksPresent*2 < i.BlockCount
}

// IsProjector reports a multimodal projector: the vision half of a model,
// loaded beside the language weights rather than on its own.
func (i Info) IsProjector() bool {
	return i.Type == "mmproj" || i.Architecture == "clip"
}

// SupportsTools reports whether the chat template renders tool declarations.
// That is how llama.cpp decides too: a template that never mentions tools has
// nowhere to put them, and the model was not trained to call any.
func (i Info) SupportsTools() bool {
	return strings.Contains(i.ChatTemplate, "tools")
}

// Quantization names the file type the way llama.cpp and Ollama print it.
func (i Info) Quantization() string {
	if name, ok := fileTypes[i.FileType]; ok {
		return name
	}
	if i.FileType < 0 {
		return ""
	}
	return fmt.Sprintf("type %d", i.FileType)
}

// ParameterSize renders the parameter count as "8.0B" or "567M", falling back
// to the publisher's label when the tensor directory was empty.
func (i Info) ParameterSize() string {
	n := float64(i.ParameterCount)
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1fB", n/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.0fM", n/1e6)
	case n > 0:
		return fmt.Sprintf("%.0fK", n/1e3)
	}
	return i.SizeLabel
}

// fileTypes is llama.cpp's llama_ftype enumeration. Gaps are values retired
// upstream.
var fileTypes = map[int]string{
	0: "F32", 1: "F16", 2: "Q4_0", 3: "Q4_1",
	7: "Q8_0", 8: "Q5_0", 9: "Q5_1",
	10: "Q2_K", 11: "Q3_K_S", 12: "Q3_K_M", 13: "Q3_K_L",
	14: "Q4_K_S", 15: "Q4_K_M", 16: "Q5_K_S", 17: "Q5_K_M", 18: "Q6_K",
	19: "IQ2_XXS", 20: "IQ2_XS", 21: "Q2_K_S", 22: "IQ3_XS", 23: "IQ3_XXS",
	24: "IQ1_S", 25: "IQ4_NL", 26: "IQ3_S", 27: "IQ3_M", 28: "IQ2_S",
	29: "IQ2_M", 30: "IQ4_XS", 31: "IQ1_M", 32: "BF16",
	36: "TQ1_0", 37: "TQ2_0", 38: "MXFP4",
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case uint8:
		return int(n), true
	case int8:
		return int(n), true
	case uint16:
		return int(n), true
	case int16:
		return int(n), true
	case uint32:
		return int(n), true
	case int32:
		return int(n), true
	case uint64:
		if n > math.MaxInt32 {
			return 0, false
		}
		return int(n), true
	case int64:
		if n > math.MaxInt32 || n < math.MinInt32 {
			return 0, false
		}
		return int(n), true
	}
	return 0, false
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float32:
		return float64(n), true
	case float64:
		return n, true
	}
	if i, ok := asInt(v); ok {
		return float64(i), true
	}
	return 0, false
}

// reader decodes little-endian GGUF primitives, remembering the first error
// so the parsing code can read a run of fields and check once.
type reader struct {
	r   *bufio.Reader
	err error
	buf [8]byte
}

func (rd *reader) fail() error {
	if errors.Is(rd.err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return rd.err
}

func (rd *reader) read(n int) []byte {
	if rd.err != nil {
		return rd.buf[:n]
	}
	_, rd.err = io.ReadFull(rd.r, rd.buf[:n])
	return rd.buf[:n]
}

func (rd *reader) u32() uint32 { return binary.LittleEndian.Uint32(rd.read(4)) }
func (rd *reader) u64() uint64 { return binary.LittleEndian.Uint64(rd.read(8)) }

func (rd *reader) skip(n uint64) {
	if rd.err != nil {
		return
	}
	for n > 0 {
		step := n
		if step > 1<<30 {
			step = 1 << 30
		}
		got, err := rd.r.Discard(int(step))
		n -= uint64(got)
		if err != nil {
			rd.err = err
			return
		}
	}
}

func (rd *reader) str() string {
	n := rd.u64()
	if rd.err != nil {
		return ""
	}
	if n > maxStringLen {
		rd.err = fmt.Errorf("string of %d bytes exceeds the %d byte limit", n, maxStringLen)
		return ""
	}
	b := make([]byte, n)
	_, rd.err = io.ReadFull(rd.r, b)
	return string(b)
}

func (rd *reader) skipString() {
	n := rd.u64()
	if rd.err == nil && n > maxStringLen {
		rd.err = fmt.Errorf("string of %d bytes exceeds the %d byte limit", n, maxStringLen)
		return
	}
	rd.skip(n)
}

// scalarSize is the encoded width of a fixed-size type, or 0 for the others.
func scalarSize(typ uint32) uint64 {
	switch typ {
	case typeUint8, typeInt8, typeBool:
		return 1
	case typeUint16, typeInt16:
		return 2
	case typeUint32, typeInt32, typeFloat32:
		return 4
	case typeUint64, typeInt64, typeFloat64:
		return 8
	}
	return 0
}

// value reads one value of the given type. When keep is false the value is
// skipped and nil returned. Arrays are always skipped: nothing alpaca reads
// is one.
func (rd *reader) value(typ uint32, keep bool) any {
	if typ == typeArray {
		elem := rd.u32()
		count := rd.u64()
		if rd.err != nil {
			return nil
		}
		if count > maxArrayLen {
			rd.err = fmt.Errorf("array of %d elements exceeds the limit", count)
			return nil
		}
		if size := scalarSize(elem); size > 0 {
			rd.skip(size * count)
		} else {
			for j := uint64(0); j < count && rd.err == nil; j++ {
				rd.value(elem, false)
			}
		}
		if !keep || rd.err != nil {
			return nil
		}
		return arraySummary{elem: elem, count: count}
	}
	if typ == typeString {
		if !keep {
			rd.skipString()
			return nil
		}
		return rd.str()
	}
	size := scalarSize(typ)
	if size == 0 {
		rd.err = fmt.Errorf("unknown GGUF value type %d", typ)
		return nil
	}
	raw := rd.read(int(size))
	if rd.err != nil || !keep {
		return nil
	}
	switch typ {
	case typeUint8:
		return raw[0]
	case typeInt8:
		return int8(raw[0])
	case typeBool:
		return raw[0] != 0
	case typeUint16:
		return binary.LittleEndian.Uint16(raw)
	case typeInt16:
		return int16(binary.LittleEndian.Uint16(raw))
	case typeUint32:
		return binary.LittleEndian.Uint32(raw)
	case typeInt32:
		return int32(binary.LittleEndian.Uint32(raw))
	case typeFloat32:
		return math.Float32frombits(binary.LittleEndian.Uint32(raw))
	case typeUint64:
		return binary.LittleEndian.Uint64(raw)
	case typeInt64:
		return int64(binary.LittleEndian.Uint64(raw))
	case typeFloat64:
		return math.Float64frombits(binary.LittleEndian.Uint64(raw))
	}
	return nil
}

// arraySummary stands for an array that was skipped rather than decoded.
type arraySummary struct {
	elem  uint32
	count uint64
}

var valueTypeNames = map[uint32]string{
	typeUint8: "u8", typeInt8: "i8", typeUint16: "u16", typeInt16: "i16", typeUint32: "u32",
	typeInt32: "i32", typeFloat32: "f32", typeBool: "bool", typeString: "string",
	typeArray: "array", typeUint64: "u64", typeInt64: "i64", typeFloat64: "f64",
}

// describe renders a metadata value as text.
func describe(v any) string {
	switch x := v.(type) {
	case arraySummary:
		return "[" + strconv.FormatUint(x.count, 10) + " × " + valueTypeNames[x.elem] + "]"
	case string:
		x = strings.ReplaceAll(x, "\n", " ")
		if r := []rune(x); len(r) > 120 {
			return string(r[:119]) + "…"
		}
		return x
	case float32:
		return formatFloat(float64(x))
	case float64:
		return formatFloat(x)
	}
	return fmt.Sprint(v)
}

// tensorTypes are ggml's storage types, by number.
var tensorTypes = map[uint32]string{
	0: "F32", 1: "F16", 2: "Q4_0", 3: "Q4_1", 6: "Q5_0", 7: "Q5_1", 8: "Q8_0", 9: "Q8_1",
	10: "Q2_K", 11: "Q3_K", 12: "Q4_K", 13: "Q5_K", 14: "Q6_K", 15: "Q8_K",
	16: "IQ2_XXS", 17: "IQ2_XS", 18: "IQ3_XXS", 19: "IQ1_S", 20: "IQ4_NL", 21: "IQ3_S",
	22: "IQ2_S", 23: "IQ4_XS", 24: "I8", 25: "I16", 26: "I32", 27: "I64", 28: "F64",
	29: "IQ1_M", 30: "BF16", 34: "TQ1_0", 35: "TQ2_0", 39: "MXFP4",
}

// TypeName names a ggml tensor type.
func TypeName(t uint32) string {
	if name, ok := tensorTypes[t]; ok {
		return name
	}
	return "type " + strconv.FormatUint(uint64(t), 10)
}

// formatFloat writes whole numbers whole, and others to six figures.
func formatFloat(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatFloat(f, 'f', 0, 64)
	}
	return strconv.FormatFloat(f, 'g', 6, 64)
}
