package archive

import (
	"bytes"
	"compress/flate"
	"io"
	"testing"
)

func benchInput(b *testing.B) ([]byte, int) {
	in := deflateInputs()["mixed"]
	var plain []byte
	for len(plain) < 16<<20 {
		plain = append(plain, in...)
		plain = append(plain, deflateInputs()["text"]...)
	}
	return deflateOf(b, plain, flate.DefaultCompression), len(plain)
}

func BenchmarkInflateOwn(b *testing.B) {
	z, n := benchInput(b)
	b.SetBytes(int64(n))
	b.ResetTimer()
	for range b.N {
		f, _ := newInflater(bytes.NewReader(z), 0, nil, 0)
		f.onBlock = func(int64, int64, []byte) {}
		_, _ = io.Copy(io.Discard, f)
	}
}

func BenchmarkInflateStd(b *testing.B) {
	z, n := benchInput(b)
	b.SetBytes(int64(n))
	b.ResetTimer()
	for range b.N {
		_, _ = io.Copy(io.Discard, flate.NewReader(bytes.NewReader(z)))
	}
}
