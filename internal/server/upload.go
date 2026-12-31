package server

import (
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"time"

	"sclip/internal/proto"
)

const chunk = 128 << 10

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

type blob struct {
	item      *proto.Item
	offset    int64
	available int64
	committed bool
	data      []byte
}

type upload struct {
	*blob
	rc      *http.ResponseController
	done    chan struct{}
	problem *proto.Error
	visible bool
}

func failure(status int, msg string) *proto.Error {
	return &proto.Error{Status: status, Error: msg}
}

func unauthorized() *proto.Error {
	return failure(401, "Invalid or missing device token.")
}

func conflict(other *proto.Item) *proto.Error {
	return &proto.Error{
		Status: 409, Error: "A newer copy took its place.",
		DeviceID: other.DeviceID, DeviceName: other.DeviceName,
	}
}

func (s *Server) cancel(u *upload, problem *proto.Error) {
	u.problem = problem
	if u.rc != nil {
		u.rc.SetReadDeadline(time.Now())
	}
	if u.visible {
		u.visible = false
		s.abort(u.blob)
		s.changed()
	}
}

func (s *Server) order(id string, m proto.Message, begun time.Time) int64 {
	n := s.base + begun.Sub(s.start).Microseconds() - m.Age
	if last, ok := s.last[id]; ok {
		switch {
		case m.Seq < last.seq:
			return max(1, min(n, last.order-1))
		case m.Seq == last.seq:
			return last.order
		}
		n = max(n, last.order+1)
	}
	n = max(1, n)
	s.last[id] = sequence{m.Seq, n}
	return n
}

func (s *Server) validate(m proto.Message, size int64, inline bool) *proto.Error {
	if !validID.MatchString(m.ID) || m.Age < 0 || m.Seq < 0 {
		return failure(400, "Invalid copy id, age or sequence.")
	}
	switch m.Channel {
	case proto.Text:
	case proto.Files:
		meta := m.Meta
		b, _ := json.Marshal(meta)
		if meta == nil || len(meta.Names) < 1 || len(meta.Names) > 3 || len(b) > 8192 ||
			meta.Count < 0 || meta.RawSize < 0 {
			return failure(400, "Invalid files metadata.")
		}
		if size > s.Limits.MaxFiles || inline && meta.RawSize > proto.SmallFiles {
			return failure(413, "The item is too large.")
		}
	default:
		return failure(400, "Unknown channel.")
	}
	return nil
}

func (s *Server) put(d Device, m proto.Message, begun time.Time, p *peer, data []byte, w *response, r *http.Request) {
	size := int64(len(data))
	if r != nil {
		size = r.ContentLength
	}
	problem := s.validate(m, size, p != nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	var order int64
	var committed *blob
	c := s.channels[m.Channel]
	if problem == nil {
		order, committed, problem = s.store(c, d, m, begun, data, w, r)
	}
	if p != nil {
		p.answer(proto.Message{Type: proto.TypeDone, ID: m.ID, Order: order, Error: problem}, nil)
	} else if problem != nil {
		status := problem.Status
		reply := *problem
		reply.Status = 0
		w.json(status, reply)
	} else {
		w.json(200, proto.OrderResponse{Order: order})
	}
	if committed != nil {
		s.replace(c, committed)
		if s.Verbose {
			s.Log.Info("commit", "channel", m.Channel, "status", 200, "size", committed.item.Size,
				"ms", time.Since(begun).Milliseconds(), "device", d.ID[:8])
		}
	} else if problem != nil && problem.Status == 500 && p != nil {
		s.Log.Error(problem.Error)
	}
}

// Called with mu held. Reserve the channel before waiting for any older writer.
func (s *Server) store(c *channel, d Device, m proto.Message, begun time.Time, data []byte, w *response, r *http.Request) (int64, *blob, *proto.Error) {
	if !s.present(d.ID) {
		return 0, nil, unauthorized()
	}
	if b := c.current; b != nil && b.item.ID == m.ID && b.item.DeviceID == d.ID {
		if r != nil {
			w.Header().Set("Connection", "close")
			http.NewResponseController(w.ResponseWriter).SetReadDeadline(time.Now())
		}
		return b.item.Order, nil, nil
	}
	n := s.order(d.ID, m, begun)
	prev := c.active
	if prev != nil && prev.item.ID == m.ID && prev.item.DeviceID == d.ID {
		n = prev.item.Order
	} else if prev != nil && prev.item.Order >= n {
		return 0, nil, conflict(prev.item)
	}
	if old := c.current; old != nil && old.item.Order >= n {
		return 0, nil, conflict(old.item)
	}
	item := &proto.Item{ID: m.ID, Order: n, CreatedAt: time.Now().UTC(), DeviceID: d.ID, DeviceName: d.Name}
	if m.Channel == proto.Files {
		item.FilesMeta = m.Meta
	}
	header, _ := json.Marshal(item)
	header = append(header, '\n')
	u := &upload{blob: &blob{item: item, offset: int64(len(header))}, done: make(chan struct{})}
	if r != nil {
		u.rc = http.NewResponseController(w.ResponseWriter)
	}
	if prev != nil {
		s.cancel(prev, conflict(item))
	}
	c.active = u
	s.mu.Unlock()
	if prev != nil {
		<-prev.done
	}
	tmp := c.path + ".tmp"
	payload, problem := s.receive(c, u, header, data, w, r)
	s.mu.Lock()
	defer func() {
		if c.active == u {
			c.active = nil
		}
		close(u.done)
	}()
	if u.problem != nil {
		problem = u.problem
	}
	if problem == nil && !s.present(d.ID) {
		problem = unauthorized()
	}
	if problem == nil && os.Rename(tmp, c.path) != nil {
		problem = failure(500, "Could not publish the item.")
	}
	if problem != nil {
		if u.visible {
			u.visible = false
			s.abort(u.blob)
			s.changed()
		}
		if m.Channel == proto.Files {
			s.waitForReaders()
			if u.problem != nil {
				problem = u.problem
			}
		}
		if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
			s.Log.Error("Could not delete the temporary item.")
		}
		return 0, nil, problem
	}
	// Snapshots already queued for writers must keep the original incoming metadata.
	final := *item
	final.Size = u.available
	u.item, u.data, u.committed = &final, payload, true
	s.progress.Broadcast()
	return n, u.blob, nil
}

func (s *Server) reserve(c *channel, u *upload, size int64) *proto.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.problem != nil || u.item.FilesMeta == nil {
		return u.problem
	}
	if size > s.Limits.FilesBudget {
		return failure(413, "The item is too large.")
	}
	if b := c.current; b != nil && b.offset+b.item.Size+4+size > s.Limits.FilesBudget {
		if !s.present(u.item.DeviceID) {
			return unauthorized()
		}
		if s.remove(c) != nil {
			return failure(500, "Could not remove the previous item.")
		}
	}
	s.waitForReaders()
	return u.problem
}

// Unlinked files still occupy space until their last reader closes.
func (s *Server) waitForReaders() {
	stopped := func() bool {
		for d := range s.downloads {
			if d.stopped {
				return true
			}
		}
		return false
	}
	for stopped() {
		s.progress.Wait()
	}
}

func (s *Server) receive(c *channel, u *upload, header, data []byte, w *response, r *http.Request) (payload []byte, problem *proto.Error) {
	f, err := os.OpenFile(c.path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return nil, failure(500, "Could not create the upload.")
	}
	defer func() {
		if err := f.Close(); err != nil && problem == nil {
			problem = failure(500, "Could not close the upload.")
		}
	}()
	var size int64
	var sum uint32
	write := func(b []byte) *proto.Error {
		size += int64(len(b))
		if problem := s.reserve(c, u, size); problem != nil {
			return problem
		}
		if _, err := f.Write(b); err != nil {
			return failure(500, "Could not write the upload.")
		}
		sum = crc32.Update(sum, castagnoli, b)
		return nil
	}
	if problem := write(header); problem != nil {
		return nil, problem
	}
	if r == nil {
		if problem := write(data); problem != nil {
			return nil, problem
		}
		u.available = int64(len(data))
	} else {
		s.mu.Lock()
		if u.problem == nil {
			u.visible = true
			u.rc.SetReadDeadline(time.Now().Add(stall))
			s.changed()
		}
		problem := u.problem
		s.mu.Unlock()
		if problem != nil {
			return nil, problem
		}
		buf := make([]byte, chunk)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				w.size += int64(n)
				if w.size > s.Limits.MaxFiles {
					return nil, failure(413, "The item is too large.")
				}
				if problem := write(buf[:n]); problem != nil {
					return nil, problem
				}
				s.mu.Lock()
				u.available = w.size
				if u.problem == nil {
					u.rc.SetReadDeadline(time.Now().Add(stall))
				}
				s.progress.Broadcast()
				s.mu.Unlock()
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, failure(400, "Incomplete upload.")
			}
		}
	}
	if problem := write(binary.BigEndian.AppendUint32(nil, sum)); problem != nil {
		return nil, problem
	}
	return data, nil
}
