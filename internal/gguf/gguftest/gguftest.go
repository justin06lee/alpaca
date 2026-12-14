// Package gguftest writes minimal GGUF headers for tests, so code that reads
// model files can be exercised without shipping gigabytes of weights.
package gguftest

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"testing"
)

// GGUF value types used here, as numbered by the specification.
const (
	typeUint32  = 4
	typeFloat32 = 6
	typeString  = 8
	typeArray   = 9
)

// Builder accumulates metadata and tensor entries for one header.
type Builder struct {
	kvs     bytes.Buffer
	nkv     uint64
	tensors bytes.Buffer
	ntensor uint64
}

// New starts an empty header.
func New() *Builder { return &Builder{} }

func writeString(w *bytes.Buffer, s string) {
	binary.Write(w, binary.LittleEndian, uint64(len(s)))
	w.WriteString(s)
}

func (b *Builder) key(k string, typ uint32) {
	b.nkv++
	writeString(&b.kvs, k)
	binary.Write(&b.kvs, binary.LittleEndian, typ)
}

// String adds a string value.
func (b *Builder) String(k, v string) *Builder {
	b.key(k, typeString)
	writeString(&b.kvs, v)
	return b
}

// U32 adds a uint32 value.
func (b *Builder) U32(k string, v uint32) *Builder {
	b.key(k, typeUint32)
	binary.Write(&b.kvs, binary.LittleEndian, v)
	return b
}

// F32 adds a float32 value.
func (b *Builder) F32(k string, v float32) *Builder {
	b.key(k, typeFloat32)
	binary.Write(&b.kvs, binary.LittleEndian, math.Float32bits(v))
	return b
}

// StringArray adds an array of n short strings, standing in for a vocabulary.
func (b *Builder) StringArray(k string, n int) *Builder {
	b.key(k, typeArray)
	binary.Write(&b.kvs, binary.LittleEndian, uint32(typeString))
	binary.Write(&b.kvs, binary.LittleEndian, uint64(n))
	for i := 0; i < n; i++ {
		writeString(&b.kvs, "tok")
	}
	return b
}

// F32Array adds an array of n zero floats.
func (b *Builder) F32Array(k string, n int) *Builder {
	b.key(k, typeArray)
	binary.Write(&b.kvs, binary.LittleEndian, uint32(typeFloat32))
	binary.Write(&b.kvs, binary.LittleEndian, uint64(n))
	b.kvs.Write(make([]byte, 4*n))
	return b
}

// Tensor adds a tensor directory entry with the given shape.
func (b *Builder) Tensor(name string, dims ...uint64) *Builder {
	b.ntensor++
	writeString(&b.tensors, name)
	binary.Write(&b.tensors, binary.LittleEndian, uint32(len(dims)))
	for _, d := range dims {
		binary.Write(&b.tensors, binary.LittleEndian, d)
	}
	binary.Write(&b.tensors, binary.LittleEndian, uint32(0))
	binary.Write(&b.tensors, binary.LittleEndian, uint64(0))
	return b
}

// Bytes renders the file: header, metadata, tensor directory, and a little
// stand-in tensor data.
func (b *Builder) Bytes() []byte {
	var out bytes.Buffer
	out.WriteString("GGUF")
	binary.Write(&out, binary.LittleEndian, uint32(3))
	binary.Write(&out, binary.LittleEndian, b.ntensor)
	binary.Write(&out, binary.LittleEndian, b.nkv)
	out.Write(b.kvs.Bytes())
	out.Write(b.tensors.Bytes())
	out.Write(make([]byte, 64))
	return out.Bytes()
}

// Chat returns a small chat model with a tool-aware template.
func Chat(arch string) []byte {
	return New().
		String("general.architecture", arch).
		String("general.type", "model").
		String("general.name", "Test "+arch).
		U32("general.file_type", 15).
		U32(arch+".context_length", 32768).
		String("tokenizer.chat_template", "{% if tools %}{{ tools }}{% endif %}{{ messages }}").
		Tensor("token_embd.weight", 1000, 1000).
		Bytes()
}

// Embedding returns a small BERT-style embedding model.
func Embedding() []byte {
	return New().
		String("general.architecture", "bert").
		U32("general.file_type", 1).
		U32("bert.context_length", 8192).
		U32("bert.pooling_type", 2).
		Tensor("token_embd.weight", 100, 100).
		Bytes()
}

// WriteFile writes data to path, failing the test on error.
func WriteFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
