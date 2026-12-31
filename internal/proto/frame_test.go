package proto

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

func TestFrames(t *testing.T) {
	here, there := net.Pipe()
	defer here.Close()
	text := bytes.Repeat([]byte("дані"), 1000)
	var wire bytes.Buffer
	w := bufio.NewWriter(&wire)
	WriteFrame(w, Message{Type: TypePut, ID: "a", Channel: Text}, text)
	WriteFrame(w, Message{Type: TypePing}, nil)
	w.Flush()
	go func() {
		defer there.Close()
		for b := range bytes.Lines(wire.Bytes()) { // pieces that ignore the frames
			there.Write(b[:1])
			there.Write(b[1:])
		}
	}()
	r := NewReader(here, here)
	before := time.Now()
	m, data, begun, err := r.Next()
	if err != nil || m.Type != TypePut || m.ID != "a" || !bytes.Equal(data, text) || begun.Before(before) || r.Heard().Before(begun) {
		t.Fatal(m, len(data), begun, err)
	}
	if m, data, _, err := r.Next(); err != nil || m.Type != TypePing || len(data) != 0 {
		t.Fatal(m, len(data), err)
	}
	if _, _, _, err := r.Next(); err != io.EOF {
		t.Fatal(err)
	}
}

func TestFrameTooLarge(t *testing.T) {
	here, there := net.Pipe()
	defer here.Close()
	go there.Write([]byte{0, 0, 0, 2, 0xff, 0, 0, 0})
	if _, _, _, err := NewReader(here, here).Next(); err != errFrame {
		t.Fatal(err)
	}
}

func TestSlowWriter(t *testing.T) {
	here, there := net.Pipe()
	defer there.Close()
	const limit = 200 * time.Millisecond
	var wire bytes.Buffer
	w := bufio.NewWriter(&wire)
	data := make([]byte, 1<<20)
	WriteFrame(w, Message{Type: TypePut}, data)
	w.Flush()

	result := make(chan error, 2)
	start := time.Now()
	go func() {
		w := NewWriter(here, limit)
		WriteFrame(w, Message{Type: TypePut}, data)
		result <- w.Flush()
		WriteFrame(w, Message{Type: TypePing}, nil)
		result <- w.Flush()
	}()
	// Slower than the limit in total, but never without progress.
	for left := wire.Len(); left > 0; {
		time.Sleep(limit / 10)
		n, err := io.ReadFull(there, make([]byte, min(left, 64<<10)))
		if err != nil {
			t.Fatal(err)
		}
		left -= n
	}
	if err := <-result; err != nil || time.Since(start) < limit {
		t.Fatal(err, time.Since(start))
	}
	if err := <-result; err == nil {
		t.Fatal("a frame nobody reads did not fail")
	}
}
