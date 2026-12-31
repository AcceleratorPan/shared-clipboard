package server

import (
	"crypto/tls"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"sclip/internal/proto"
)

var writeTimeout = 30 * time.Second

type frame struct {
	msg  proto.Message
	data []byte
}

type peer struct {
	conn    net.Conn
	device  Device
	ready   *sync.Cond
	answers []frame
	changed bool
	closed  bool
	paused  bool
	handled int64
	sent    int64
}

func (p *peer) stop() {
	if !p.closed {
		p.closed = true
		// A TLS close-notify could block behind a stalled write.
		p.conn.(*tls.Conn).NetConn().Close()
		p.ready.Broadcast()
	}
}

func (p *peer) answer(m proto.Message, data []byte) {
	p.answers = append(p.answers, frame{m, data})
	p.ready.Signal()
}

func (s *Server) changed() {
	for _, p := range s.peers {
		p.changed = true
		p.ready.Signal()
	}
}

func (s *Server) connect(w *response, r *http.Request, d Device) {
	handled, err := strconv.ParseInt(r.Header.Get(proto.HeaderHandled), 10, 64)
	paused := r.Header.Get(proto.HeaderPaused)
	if err != nil || handled < 0 || handled > 1<<62 || (paused != "0" && paused != "1") ||
		!strings.EqualFold(r.Header.Get("Upgrade"), "sclip") || !strings.EqualFold(r.Header.Get("Connection"), "Upgrade") {
		w.fail(400, "Invalid connection request.")
		return
	}
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		w.fail(500, "Could not upgrade the connection.")
		return
	}
	w.status = 101
	conn.SetDeadline(time.Time{})
	p := &peer{
		conn: conn, device: d, ready: sync.NewCond(&s.mu), changed: true,
		handled: handled, sent: handled, paused: paused == "1",
	}
	s.mu.Lock()
	if r.Context().Err() != nil || !s.present(d.ID) {
		p.stop()
		s.mu.Unlock()
		return
	}
	if old := s.peers[d.ID]; old != nil {
		old.stop()
	}
	s.peers[d.ID] = p
	s.base = max(s.base, handled+1-time.Since(s.start).Microseconds())
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.writeFrames(p)
		s.mu.Lock()
		p.stop()
		s.mu.Unlock()
		close(done)
	}()
	rd := proto.NewReader(conn, rw.Reader)
	for {
		s.mu.Lock()
		for len(p.answers) == 4 && !p.closed {
			p.ready.Wait()
		}
		closed := p.closed
		s.mu.Unlock()
		if closed {
			break
		}
		m, data, begun, err := rd.Next()
		if err != nil {
			break
		}
		if m.Type == proto.TypePut {
			s.put(d, m, begun, p, data, nil, nil)
			continue
		}
		s.mu.Lock()
		switch m.Type {
		case proto.TypeGet:
			reply := proto.Message{Type: proto.TypeItem, ID: m.ID}
			c := s.channels[m.Channel]
			if c == nil || c.current == nil {
				reply.Error = failure(404, "The item is no longer available.")
				p.answer(reply, nil)
			} else {
				reply.Item = c.current.item
				p.answer(reply, c.current.data)
			}
		case proto.TypePause:
			p.paused, p.handled = m.Paused, m.Order
			if !p.paused {
				p.changed = true
				p.ready.Signal()
			}
		case proto.TypePing:
			p.answer(proto.Message{Type: proto.TypePong}, nil)
		default:
			p.stop()
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	p.stop()
	if s.peers[d.ID] == p {
		delete(s.peers, d.ID)
	}
	s.mu.Unlock()
	<-done
}

func (s *Server) state(p *peer) frame {
	var state proto.State
	var latest *blob
	var name proto.Channel
	for ch, c := range s.channels {
		if b := c.current; b != nil {
			if ch == proto.Text {
				state.Text = b.item
			} else {
				state.Files = b.item
			}
			if latest == nil || b.item.Order > latest.item.Order {
				name, latest = ch, b
			}
		}
	}
	if u := s.channels[proto.Files].active; u != nil && u.visible {
		state.Incoming = u.item
	}
	f := frame{msg: proto.Message{Type: proto.TypeState, State: &state}}
	if !p.paused && latest != nil && latest.data != nil && latest.item.DeviceID != p.device.ID &&
		latest.item.Order > max(p.sent, p.handled) {
		f.msg.Channel, f.data = name, latest.data
		p.sent = latest.item.Order
	}
	return f
}

func (s *Server) writeFrames(p *peer) {
	w := proto.NewWriter(p.conn, writeTimeout)
	w.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sclip\r\n\r\n")
	for {
		s.mu.Lock()
		for !p.closed && !p.changed && len(p.answers) == 0 {
			p.ready.Wait()
		}
		if p.closed {
			s.mu.Unlock()
			return
		}
		batch := p.answers
		p.answers = nil
		p.ready.Signal()
		for _, f := range batch {
			if f.msg.Item != nil && f.data != nil {
				p.sent = max(p.sent, f.msg.Item.Order)
			}
		}
		if p.changed {
			batch = append(batch, s.state(p))
			p.changed = false
		}
		s.mu.Unlock()

		for _, f := range batch {
			if err := proto.WriteFrame(w, f.msg, f.data); err != nil {
				return
			}
		}
		if w.Flush() != nil {
			return
		}
	}
}
