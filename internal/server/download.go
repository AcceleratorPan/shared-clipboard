package server

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"sclip/internal/proto"
)

func (s *Server) load(path string) (*blob, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	corrupt := func() (*blob, error) {
		s.Log.Error("Discarding a corrupt item.")
		return nil, os.Remove(path)
	}
	r := bufio.NewReaderSize(f, 16<<10)
	header, err := r.ReadSlice('\n')
	b := &blob{item: new(proto.Item), offset: int64(len(header)), committed: true}
	size := info.Size() - b.offset - 4
	if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
		return nil, err
	}
	if err != nil || size < 0 || json.Unmarshal(header, b.item) != nil || b.item.Order < 1 || !validID.MatchString(b.item.ID) {
		return corrupt()
	}
	crc := crc32.New(castagnoli)
	crc.Write(header)
	if size <= proto.MaxInline {
		b.data = make([]byte, size)
		if _, err := io.ReadFull(r, b.data); err != nil {
			return nil, err
		}
		crc.Write(b.data)
	} else if _, err := io.CopyN(crc, r, size); err != nil {
		return nil, err
	}
	var sum [4]byte
	if _, err := io.ReadFull(r, sum[:]); err != nil {
		return nil, err
	}
	if binary.BigEndian.Uint32(sum[:]) != crc.Sum32() {
		return corrupt()
	}
	b.item.Size, b.available = size, size
	return b, nil
}

type download struct {
	blob    *blob
	device  string
	rc      *http.ResponseController
	stopped bool
}

func (d *download) stop() {
	d.stopped = true
	d.rc.SetWriteDeadline(time.Now())
}

func (s *Server) abort(b *blob) {
	for d := range s.downloads {
		if d.blob == b {
			d.stop()
		}
	}
	s.progress.Broadcast()
}

func (s *Server) download(w *response, id string, order int64) {
	s.mu.Lock()
	c := s.channels[proto.Files]
	b, path := c.current, c.path
	if u := c.active; u != nil && u.visible && u.item.Order == order {
		b, path = u.blob, path+".tmp"
	}
	if b == nil || b.item.Order != order {
		s.mu.Unlock()
		w.fail(404, "The item is no longer available.")
		return
	}
	if !s.present(id) {
		s.mu.Unlock()
		w.fail(401, unauthorized().Error)
		return
	}
	var f *os.File
	data := b.data
	if data == nil {
		var err error
		f, err = openItem(path)
		if err != nil {
			s.mu.Unlock()
			w.fail(500, "Could not open the item.")
			return
		}
	}
	d := &download{blob: b, device: id, rc: http.NewResponseController(w.ResponseWriter)}
	s.downloads[d] = true
	live := !b.committed
	w.Header().Set("Content-Type", "application/octet-stream")
	if !live {
		w.Header().Set("Content-Length", strconv.FormatInt(b.item.Size, 10))
	}
	d.rc.SetWriteDeadline(time.Now().Add(stall))
	s.mu.Unlock()
	defer func() {
		if f != nil {
			f.Close()
		}
		s.mu.Lock()
		delete(s.downloads, d)
		s.progress.Broadcast()
		s.mu.Unlock()
	}()

	if live && d.rc.Flush() != nil {
		panic(http.ErrAbortHandler)
	}
	var buf []byte
	if f != nil {
		buf = make([]byte, chunk)
	}
	for {
		s.mu.Lock()
		for !d.stopped && w.size == b.available && !b.committed {
			s.progress.Wait()
		}
		if d.stopped {
			s.mu.Unlock()
			panic(http.ErrAbortHandler)
		}
		n := min(b.available-w.size, int64(chunk))
		if n == 0 {
			s.mu.Unlock()
			return
		}
		d.rc.SetWriteDeadline(time.Now().Add(stall))
		s.mu.Unlock()

		var part []byte
		if f == nil {
			part = data[w.size : w.size+n]
		} else {
			part = buf[:n]
			if _, err := f.ReadAt(part, b.offset+w.size); err != nil {
				s.Log.Error("Could not read the item.")
				panic(http.ErrAbortHandler)
			}
		}
		sent, err := w.Write(part)
		w.size += int64(sent)
		if err != nil || live && d.rc.Flush() != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
