package bundle

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	blockSize  = 262144
	compressed = 1 << 31
)

var ErrFormat = errors.New("invalid clipboard payload")

type encoder struct {
	raw [blockSize]byte
	buf bytes.Buffer
	z   *flate.Writer
}

var encoders = sync.Pool{New: func() any { return new(encoder) }}

// Writer encodes raw bytes as blocks.
type Writer struct {
	ctx context.Context
	dst io.Writer
	*encoder
	used, skip, delay int
	full              bool
	head              [4]byte
}

func NewWriter(w io.Writer) *Writer {
	return &Writer{ctx: context.Background(), dst: w, encoder: encoders.Get().(*encoder), delay: 1}
}

func (w *Writer) Write(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		k := copy(w.raw[w.used:], p[n:])
		n += k
		if err := w.advance(k); err != nil {
			return n, err
		}
	}
	return n, nil
}

func (w *Writer) advance(n int) error {
	w.used += n
	if w.used < blockSize {
		return nil
	}
	w.full = true
	return w.flush()
}

func (w *Writer) flush() error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	data := w.raw[:w.used]
	header := uint32(w.used)
	if w.skip > 0 {
		w.skip--
	} else if w.full || w.used >= 1000 {
		w.buf.Reset()
		if w.z == nil {
			w.buf.Grow(blockSize + 64)
			w.z, _ = flate.NewWriter(&w.buf, flate.BestSpeed)
		} else {
			w.z.Reset(&w.buf)
		}
		w.z.Write(data)
		w.z.Close()
		if w.buf.Len()*16 <= w.used*15 {
			data = w.buf.Bytes()
			header = compressed | uint32(len(data))
			w.delay = 1
		} else {
			w.skip = w.delay
			w.delay = min(8, 2*w.delay)
		}
	}
	w.used = 0
	binary.BigEndian.PutUint32(w.head[:], header)
	if _, err := w.dst.Write(w.head[:]); err != nil {
		return err
	}
	_, err := w.dst.Write(data)
	return err
}

// Close writes the last block and the end block without closing the destination.
func (w *Writer) Close() error {
	defer encoders.Put(w.encoder)
	return w.finish()
}

func (w *Writer) finish() error {
	if w.used > 0 {
		if err := w.flush(); err != nil {
			return err
		}
	}
	if err := w.ctx.Err(); err != nil {
		return err
	}
	binary.BigEndian.PutUint32(w.head[:], 0)
	_, err := w.dst.Write(w.head[:])
	return err
}

type decoder struct {
	raw [blockSize + 1]byte
	buf [blockSize]byte
	src bytes.Reader
	z   io.ReadCloser
}

var decoders = sync.Pool{New: func() any { return new(decoder) }}

type reader struct {
	ctx  context.Context
	src  io.Reader
	d    *decoder
	data []byte
	err  error
}

// NewReader decodes blocks and checks that the end marker ends the stream.
func NewReader(r io.Reader) io.Reader {
	return newReader(context.Background(), r)
}

func newReader(ctx context.Context, r io.Reader) *reader {
	return &reader{ctx: ctx, src: r, d: decoders.Get().(*decoder)}
}

func (r *reader) Read(p []byte) (int, error) {
	data, err := r.take(int64(len(p)))
	return copy(p, data), err
}

// take returns a slice of the current block, valid until the next read.
func (r *reader) take(limit int64) ([]byte, error) {
	if len(r.data) == 0 && r.err == nil {
		r.err = r.ctx.Err()
		if r.err == nil {
			r.data, r.err = r.d.block(r.src)
		}
		if r.err != nil {
			decoders.Put(r.d)
		}
	}
	n := min(limit, int64(len(r.data)))
	data := r.data[:n]
	r.data = r.data[n:]
	return data, r.err
}

func readFull(r io.Reader, p []byte) error {
	_, err := io.ReadFull(r, p)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func checkEnd(r io.Reader) error {
	var b [1]byte
	_, err := io.ReadFull(r, b[:])
	if err == nil {
		return ErrFormat
	}
	return err
}

func (d *decoder) block(r io.Reader) ([]byte, error) {
	head := d.raw[:4]
	if err := readFull(r, head); err != nil {
		return nil, err
	}
	h := binary.BigEndian.Uint32(head)
	if h == 0 {
		return nil, checkEnd(r)
	}
	n := h &^ compressed
	if n == 0 || n > blockSize {
		return nil, ErrFormat
	}
	if h&compressed == 0 {
		if err := readFull(r, d.raw[:n]); err != nil {
			return nil, err
		}
		return d.raw[:n], nil
	}
	if err := readFull(r, d.buf[:n]); err != nil {
		return nil, err
	}
	d.src.Reset(d.buf[:n])
	if d.z == nil {
		d.z = flate.NewReader(&d.src)
	} else {
		d.z.(flate.Resetter).Reset(&d.src, nil)
	}
	size := 0
	for {
		k, err := d.z.Read(d.raw[size:])
		size += k
		if size > blockSize {
			return nil, ErrFormat
		}
		if err == io.EOF && size > 0 && d.src.Len() == 0 {
			return d.raw[:size], nil
		}
		if err != nil {
			return nil, ErrFormat
		}
	}
}

func EncodeText(text string) []byte {
	var b bytes.Buffer
	w := NewWriter(&b)
	for len(text) > 0 {
		n := copy(w.raw[:], text)
		w.advance(n)
		text = text[n:]
	}
	w.Close()
	return b.Bytes()
}

func DecodeText(payload []byte, limit int64) (string, error) {
	d := decoders.Get().(*decoder)
	defer decoders.Put(d)
	r := bytes.NewReader(payload)
	var text strings.Builder
	for {
		data, err := d.block(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		limit -= int64(len(data))
		if limit < 0 {
			return "", ErrTooLarge
		}
		text.Write(data)
	}
	if !utf8.ValidString(text.String()) {
		return "", ErrFormat
	}
	return text.String(), nil
}
