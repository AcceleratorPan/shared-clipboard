package bundle

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"
	"math/rand"
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	for _, text := range []string{"", "Привіт", strings.Repeat("a", 999), strings.Repeat("a🙂", 800000)} {
		payload := EncodeText(text)
		got, err := DecodeText(payload, int64(len(text)))
		must(t, err)
		if got != text {
			t.Fatal("text differs")
		}
		if len(text) < 1000 && binary.BigEndian.Uint32(payload) != uint32(len(text)) {
			t.Fatal("short text was compressed")
		}
		if len(text) > 0 {
			if _, err := DecodeText(payload, int64(len(text)-1)); err != ErrTooLarge {
				t.Fatal(err)
			}
		}
	}
	if _, err := DecodeText(EncodeText("\xff"), 1); err != ErrFormat {
		t.Fatal(err)
	}
}

func TestTruncation(t *testing.T) {
	p := EncodeText(strings.Repeat("x", 1000))
	for i := range p {
		_, err := io.ReadAll(NewReader(bytes.NewReader(p[:i])))
		if err != io.ErrUnexpectedEOF {
			t.Fatalf("cut at %d: %v", i, err)
		}
	}
}

func TestMalformedBlocks(t *testing.T) {
	var b bytes.Buffer
	z, err := flate.NewWriter(&b, flate.BestSpeed)
	must(t, err)
	_, err = z.Write(make([]byte, blockSize+1))
	must(t, err)
	must(t, z.Close())
	header := func(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }
	for i, p := range [][]byte{
		header(blockSize + 1),
		header(compressed | (blockSize + 1)),
		header(compressed),
		append(header(compressed|1), 0xff),
		append(header(compressed|uint32(b.Len())), b.Bytes()...),
		append(EncodeText("ok"), 1),
	} {
		_, err := io.ReadAll(NewReader(bytes.NewReader(p)))
		if err != ErrFormat {
			t.Fatalf("case %d: %v", i, err)
		}
	}
}

func TestIncompressible(t *testing.T) {
	var b bytes.Buffer
	w := NewWriter(&b)
	block := make([]byte, blockSize)
	rng := rand.New(rand.NewSource(1))
	skips := []int{1, 0, 2, 1, 0, 4, 3, 2, 1, 0, 8, 7, 6, 5, 4, 3, 2, 1, 0, 8}
	for i, want := range skips {
		rng.Read(block)
		_, err := w.Write(block[:7])
		must(t, err)
		_, err = w.Write(block[7:])
		must(t, err)
		if w.skip != want {
			t.Fatalf("block %d: skipping %d, want %d", i, w.skip, want)
		}
	}
	must(t, w.Close())
	if b.Len()*100 >= blockSize*len(skips)*101 {
		t.Fatalf("incompressible payload grew to %d bytes", b.Len())
	}
}
