package proto

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"
)

// Types of Message; see SPEC.md section 3, "Control connection".
const (
	TypePut   = "put"
	TypeGet   = "get"
	TypePause = "pause"
	TypePing  = "ping"
	TypeDone  = "done"
	TypeItem  = "item"
	TypeState = "state"
	TypePong  = "pong"
)

// Message is the head of a frame on the control connection.
type Message struct {
	Type    string     `json:"type"`
	ID      string     `json:"id,omitempty"`
	Channel Channel    `json:"channel,omitempty"`
	Age     int64      `json:"age,omitempty"` // microseconds since the copy
	Seq     int64      `json:"seq,omitempty"` // rises with every copy of the device
	Meta    *FilesMeta `json:"meta,omitempty"`
	Paused  bool       `json:"paused,omitempty"`
	Order   int64      `json:"order,omitempty"`
	Item    *Item      `json:"item,omitempty"`
	State   *State     `json:"state,omitempty"`
	Error   *Error     `json:"error,omitempty"`
}

const maxHead = 64 << 10

var errFrame = errors.New("invalid frame")

// NewWriter returns a writer for frames that fails when nothing moves for limit.
func NewWriter(conn net.Conn, limit time.Duration) *bufio.Writer {
	return bufio.NewWriterSize(steady{conn, limit}, 16<<10)
}

type steady struct {
	net.Conn
	limit time.Duration
}

// Pieces give a large frame on a slow line a new deadline each time.
func (c steady) Write(p []byte) (n int, err error) {
	for n < len(p) && err == nil {
		c.SetWriteDeadline(time.Now().Add(c.limit))
		var k int
		k, err = c.Conn.Write(p[n:min(len(p), n+64<<10)])
		n += k
	}
	c.SetWriteDeadline(time.Time{})
	return n, err
}

// WriteFrame writes a frame. The caller flushes w when nothing more is ready,
// so that small frames leave together in one TLS record.
func WriteFrame(w *bufio.Writer, m Message, data []byte) error {
	head, _ := json.Marshal(m)
	var size [8]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(head)))
	binary.BigEndian.PutUint32(size[4:], uint32(len(data)))
	w.Write(size[:])
	w.Write(head)
	_, err := w.Write(data) // earlier errors come again here
	return err
}

// FrameTimeout limits how long the rest of a frame may stand still.
const FrameTimeout = 30 * time.Second

// Reader reads the frames of a control connection.
type Reader struct {
	conn  net.Conn
	src   io.Reader
	start time.Time
	heard atomic.Int64
}

// NewReader reads from src, which may hold bytes of conn that were read before.
func NewReader(conn net.Conn, src io.Reader) *Reader {
	return &Reader{conn: conn, src: src, start: time.Now()}
}

// Heard returns when bytes arrived last, or when the Reader was made.
func (r *Reader) Heard() time.Time { return r.start.Add(time.Duration(r.heard.Load())) }

// Next reads one frame. It waits for its first bytes without a limit, and
// begun is when they arrived.
func (r *Reader) Next() (m Message, data []byte, begun time.Time, err error) {
	var size [8]byte
	r.conn.SetReadDeadline(time.Time{})
	n, err := r.read(size[:])
	begun = r.Heard()
	if err == nil {
		err = r.fill(size[n:])
	}
	if err != nil {
		return m, nil, begun, err
	}
	headLen, dataLen := binary.BigEndian.Uint32(size[:]), binary.BigEndian.Uint32(size[4:])
	if headLen > maxHead || dataLen > MaxInline {
		return m, nil, begun, errFrame
	}
	b := make([]byte, headLen+dataLen)
	if err := r.fill(b); err != nil {
		return m, nil, begun, err
	}
	return m, b[headLen:], begun, json.Unmarshal(b[:headLen], &m)
}

func (r *Reader) read(p []byte) (int, error) {
	n, err := r.src.Read(p)
	if n > 0 {
		r.heard.Store(int64(time.Since(r.start)))
		err = nil // comes again with the next read
	}
	return n, err
}

func (r *Reader) fill(p []byte) error {
	for len(p) > 0 {
		r.conn.SetReadDeadline(time.Now().Add(FrameTimeout))
		n, err := r.read(p)
		if err != nil {
			return err
		}
		p = p[n:]
	}
	return nil
}
