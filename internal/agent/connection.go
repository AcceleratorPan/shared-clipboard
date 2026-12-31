package agent

import (
	"context"
	"time"

	"sclip/internal/client"
	"sclip/internal/proto"
)

type dial struct{ cancel context.CancelFunc }

func (a *agent) connect() {
	a.retry = nil
	if a.revoked || a.dial != nil {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	d := &dial{cancel}
	a.dial = d
	handled, paused := a.Handled, a.Paused
	go func() {
		conn, err := a.server.Connect(ctx, handled, paused)
		cancel()
		if !a.report(func() {
			if a.dial != d {
				if err == nil {
					conn.Close()
				}
				return
			}
			a.dial = nil
			if err != nil {
				if !a.unauthorized(err) {
					a.backOff()
				}
				return
			}
			a.conn, a.warned = conn, false
			a.since, a.lastSleep = a.now(), a.slept()
			if a.Paused != paused {
				a.sendPause()
			}
			go a.listen(conn)
		}) && conn != nil {
			conn.Close()
		}
	}()
}

// drop gives up an attempt that started on another network.
func (a *agent) drop() {
	if a.dial != nil {
		a.dial.cancel()
		a.dial = nil
	}
}

func (a *agent) backOff() {
	a.retry = time.After(a.delay)
	a.delay = min(2*a.delay, time.Minute)
}

func (a *agent) listen(conn client.Connection) {
	for {
		m, data, _, err := conn.Next()
		if !a.report(func() {
			if a.conn != conn {
				return
			}
			if err != nil {
				a.reconnect()
				return
			}
			a.lastSleep, a.ping = a.slept(), nil
			switch m.Type {
			case proto.TypeState:
				a.update(m, data)
			case proto.TypeDone:
				for _, u := range a.uploads {
					if u.ID == m.ID {
						a.done(u, m.Order, m.Error)
						break
					}
				}
			case proto.TypeItem:
				a.answer(m, data)
			}
		}) || err != nil {
			return
		}
	}
}

func (a *agent) update(m proto.Message, data []byte) {
	old := a.current
	a.current, a.fresh = *m.State, true
	for ch := range a.payloads {
		prev := old.Text
		if ch == proto.Files {
			prev = old.Files
		}
		if item := a.item(ch); item == nil || item.Order != prev.Order {
			delete(a.payloads, ch)
		}
	}
	if m.Channel != "" {
		a.payloads[m.Channel] = data
	}
	latest := a.latest()
	if a.synced.order != 0 {
		item := a.item(a.synced.ch)
		if item == nil || item.Order > a.synced.order || latest > a.syncedAt {
			a.synced = syncedItem{}
		}
	}
	if a.offlineChange {
		a.advance(latest)
		a.offlineChange = false
	}
	if i := a.current.Incoming; i != nil && i.DeviceID == a.cfg.DeviceID {
		if u := a.uploads[proto.Files]; u != nil && u.ID == i.ID {
			u.order = i.Order
			a.record(u.Seq, i.Order)
		}
	}
	if a.down != nil && a.down.exhausted {
		a.cancelDownload()
	}
}

func (a *agent) probe() {
	a.delay = time.Second
	if a.conn == nil {
		a.connect()
	} else if a.ping == nil {
		a.before = a.conn.Heard()
		a.ping = time.After(2 * time.Second)
		a.enqueue(proto.Message{Type: proto.TypePing})
	}
}

func (a *agent) reconnect() {
	a.conn.Close()
	a.conn, a.ping, a.queue = nil, nil, nil
	a.writing, a.fresh = false, false
	a.cancelDownload()
	for _, u := range a.uploads {
		u.reset()
		u.waitSince = a.now()
	}
	if a.now()-a.since < 10*time.Second {
		// Two agents with the same pairing would replace each other without end.
		a.backOff()
		return
	}
	a.delay = time.Second
	a.connect()
}

type outbound struct {
	message  proto.Message
	copy     *upload
	failures int
}

func (a *agent) enqueue(m proto.Message) {
	a.queue = append(a.queue, outbound{message: m})
}

func (a *agent) sendPause() {
	if a.conn != nil {
		a.enqueue(proto.Message{Type: proto.TypePause, Paused: a.Paused, Order: a.Handled})
	}
}

// Only one batch writes at a time. No writer goroutine waits on an idle link.
func (a *agent) flush() {
	if a.writing || len(a.queue) == 0 || a.conn == nil {
		return
	}
	conn, batch := a.conn, a.queue
	a.queue, a.writing = nil, true
	go func() {
		frames := make([]client.Frame, 0, len(batch))
		for _, b := range batch {
			f := client.Frame{Message: b.message}
			if u := b.copy; u != nil {
				if u.ctx.Err() != nil {
					continue
				}
				f.CopyAge = func() int64 { return (a.now() - u.at).Microseconds() }
				f.Data = u.data
			}
			frames = append(frames, f)
		}
		err := conn.Write(frames...)
		a.report(func() {
			if conn != a.conn {
				return
			}
			a.writing = false
			if err != nil {
				a.reconnect()
				return
			}
			for _, f := range frames {
				if f.Type == proto.TypeGet && a.down != nil && a.down.id == f.ID {
					a.watchGet(a.down, f.ID, proto.FrameTimeout)
				}
			}
			for _, b := range batch {
				if u := b.copy; u != nil && a.uploads[u.Channel] == u && u.failures == b.failures {
					a.watchAnswer(u)
				}
			}
		})
	}()
}
