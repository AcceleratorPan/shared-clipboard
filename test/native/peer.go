package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"sync/atomic"
	"time"

	"sclip/internal/client"
	"sclip/internal/proto"
	"sclip/internal/server"
)

type peer struct {
	addr    string
	cfg     client.Config
	conn    client.Connection
	frames  <-chan frame
	seq     int64
	commits counter
	cancel  context.CancelFunc
	done    chan error
	listen  *listener
}

type frame struct {
	proto.Message
	data []byte
	at   time.Time
}

type counter struct{ atomic.Int64 }

func (n *counter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(" msg=commit ")) {
		n.Add(1)
	}
	return len(p), nil
}

// Hold the next upload connection after a prefix. The control connection
// and the downloader stay free to announce and read the incoming item.
type listener struct {
	net.Listener
	gate atomic.Pointer[chan struct{}]
}

type held struct {
	net.Conn
	release chan struct{}
	read    int
}

func (l *listener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		if gate := l.gate.Swap(nil); gate != nil {
			conn = &held{Conn: conn, release: *gate}
		}
	}
	return conn, err
}

func (h *held) Read(buf []byte) (int, error) {
	if h.read >= 2_000_000 && h.release != nil {
		select {
		case <-h.release:
			h.release = nil
		case <-time.After(14 * time.Second):
			return 0, context.DeadlineExceeded
		}
	}
	n, err := h.Conn.Read(buf)
	h.read += n
	return n, err
}

func (c *check) hold() func() {
	gate := make(chan struct{})
	c.listen.gate.Store(&gate)
	return func() {
		c.listen.gate.CompareAndSwap(&gate, nil)
		close(gate)
	}
}

func (c *check) startServer() error {
	dir := filepath.Join(c.dir, "server")
	s, err := server.New(server.Config{
		Dir: dir, Expire: time.Hour, Verbose: true,
		Limits: server.Limits{FilesBudget: proto.FilesBudget, MaxFiles: proto.MaxFiles},
		Log:    slog.New(slog.NewTextHandler(&c.commits, nil)),
	})
	if err != nil {
		return errors.New("cannot prepare server storage or certificate")
	}
	l, err := net.Listen("tcp", c.addr)
	if err != nil {
		return errors.New("cannot listen on loopback")
	}
	c.addr = l.Addr().String()
	c.listen = &listener{Listener: l}
	ctx, cancel := context.WithCancel(c.ctx)
	done := make(chan error, 1)
	c.cancel, c.done = cancel, done
	go func() { done <- s.Serve(ctx, c.listen) }()

	if c.cfg.Token == "" {
		code, err := server.NewPairingCode(dir)
		if err != nil {
			return errors.New("cannot create peer pairing code")
		}
		pairCtx, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		c.cfg, err = client.Pair(pairCtx, c.addr, code, "peer")
		if err != nil {
			return errors.New("peer pairing failed")
		}
		code, err = server.NewPairingCode(dir)
		if err != nil {
			return errors.New("cannot create agent pairing code")
		}
		if err := c.cli("pair", c.addr, code, "local"); err != nil {
			return err
		}
	}

	conn, err := client.New(c.cfg).Connect(ctx, 0, false)
	if err != nil {
		return errors.New("peer connection failed")
	}
	frames := make(chan frame, 8)
	c.conn, c.frames = conn, frames
	go func() {
		defer close(frames)
		for {
			m, data, _, err := conn.Next()
			if err != nil {
				return
			}
			select {
			case frames <- frame{m, data, time.Now()}:
			case <-ctx.Done():
				return
			}
		}
	}()
	_, err = c.wait("initial state", func(f frame) bool { return f.State != nil })
	return err
}

func (c *check) shutdown() error {
	if c.cancel == nil {
		return nil
	}
	c.cancel()
	c.cancel = nil
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	select {
	case err := <-c.done:
		if err != nil {
			return errors.New("server failed")
		}
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("server shutdown timed out")
	}
}

func (c *check) wait(want string, match func(frame) bool) (frame, error) {
	timeout := time.After(12 * time.Second)
	for {
		select {
		case <-c.ctx.Done():
			return frame{}, c.ctx.Err()
		case <-timeout:
			return frame{}, errors.New("timed out waiting for " + want)
		case f, ok := <-c.frames:
			if !ok {
				return frame{}, errors.New("peer disconnected")
			}
			if match(f) {
				return f, nil
			}
		}
	}
}

func (c *check) putMessage(meta *proto.FilesMeta) proto.Message {
	c.seq++
	m := proto.Message{Type: proto.TypePut, ID: fmt.Sprintf("%032x", c.seq), Seq: c.seq, Channel: proto.Text}
	if meta != nil {
		m.Channel, m.Meta = proto.Files, meta
	}
	return m
}

func (c *check) put(meta *proto.FilesMeta, data []byte) error {
	m := c.putMessage(meta)
	if c.conn.Write(client.Frame{Message: m, Data: data}) != nil {
		return errors.New("peer write failed")
	}
	f, err := c.wait("peer commit", func(f frame) bool {
		return f.Type == proto.TypeDone && f.ID == m.ID
	})
	if err != nil {
		return err
	}
	if f.Error != nil {
		return fmt.Errorf("peer upload rejected (%d)", f.Error.Status)
	}
	return nil
}
