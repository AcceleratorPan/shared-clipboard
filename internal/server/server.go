package server

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sclip/internal/proto"
)

type Limits struct{ FilesBudget, MaxFiles int64 }

type Config struct {
	Dir     string
	Expire  time.Duration
	Limits  Limits
	Log     *slog.Logger
	Verbose bool
}

type Server struct {
	Config
	cert tls.Certificate

	mu         sync.Mutex
	start      time.Time
	base       int64
	last       map[string]sequence
	channels   map[proto.Channel]*channel
	peers      map[string]*peer
	downloads  map[*download]bool
	progress   *sync.Cond
	reschedule chan struct{}
	conns      sync.WaitGroup
}

type sequence struct{ seq, order int64 }

type channel struct {
	path    string
	current *blob
	active  *upload
}

func New(cfg Config) (*Server, error) {
	cert, err := prepare(cfg.Dir)
	if err != nil {
		return nil, err
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	s := &Server{
		Config: cfg, cert: cert, start: time.Now(),
		channels: make(map[proto.Channel]*channel), last: make(map[string]sequence),
		peers: make(map[string]*peer), downloads: make(map[*download]bool),
		reschedule: make(chan struct{}, 1),
	}
	s.progress = sync.NewCond(&s.mu)
	s.base = s.start.UnixMicro()
	for _, sub := range []string{"", "devices", "pairings"} {
		dir := filepath.Join(cfg.Dir, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, name := range []proto.Channel{proto.Text, proto.Files} {
		c := &channel{path: filepath.Join(cfg.Dir, string(name)+".item")}
		s.channels[name] = c
		c.current, err = s.load(c.path)
		if err != nil {
			return nil, err
		}
		if b := c.current; b != nil {
			s.base = max(s.base, b.item.Order+1)
			if time.Since(b.item.CreatedAt) >= cfg.Expire {
				if err := os.Remove(c.path); err != nil {
					return nil, err
				}
				c.current = nil
			}
		}
	}
	return s, nil
}

func (s *Server) present(id string) bool {
	_, err := os.Stat(devicePath(s.Dir, id))
	return err == nil
}

func (s *Server) replace(c *channel, b *blob) {
	if c.current != nil {
		s.abort(c.current)
	}
	c.current = b
	s.changed()
	select {
	case s.reschedule <- struct{}{}:
	default:
	}
}

func (s *Server) remove(c *channel) error {
	if err := os.Remove(c.path); err != nil {
		return err
	}
	s.replace(c, nil)
	return nil
}

func (s *Server) expire(ctx context.Context) {
	var timer *time.Timer
	for {
		s.mu.Lock()
		var next time.Time
		for _, c := range s.channels {
			if c.current == nil {
				continue
			}
			when := c.current.item.CreatedAt.Add(s.Expire)
			if time.Until(when) <= 0 {
				if err := s.remove(c); err == nil {
					continue
				}
				s.Log.Error("Could not expire an item.")
				when = time.Now().Add(time.Second)
			}
			if next.IsZero() || when.Before(next) {
				next = when
			}
		}
		s.mu.Unlock()
		var tick <-chan time.Time
		if !next.IsZero() {
			if timer == nil {
				timer = time.NewTimer(time.Until(next))
			} else {
				timer.Reset(time.Until(next))
			}
			tick = timer.C
		} else if timer != nil {
			timer.Stop()
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-s.reschedule:
		case <-tick:
		}
	}
}

func (s *Server) watch(f io.Reader) {
	var buf [4096]byte
	for {
		if _, err := f.Read(buf[:]); err != nil {
			if !errors.Is(err, os.ErrClosed) {
				s.Log.Error("Device watch failed.")
			}
			return
		}
		// Recheck the files even for an overflow or a batch of events.
		s.mu.Lock()
		for id := range s.last {
			if !s.present(id) {
				delete(s.last, id)
			}
		}
		for id, p := range s.peers {
			if !p.closed && !s.present(id) {
				s.Log.Info("revoked", "device", id[:8])
				p.stop()
			}
		}
		for _, c := range s.channels {
			if u := c.active; u != nil && !s.present(u.item.DeviceID) {
				s.cancel(u, unauthorized())
			}
		}
		for d := range s.downloads {
			if !s.present(d.device) {
				d.stop()
			}
		}
		s.progress.Broadcast()
		s.mu.Unlock()
	}
}

func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	watch, err := openWatch(filepath.Join(s.Dir, "devices"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	h := &http.Server{
		Handler:           s,
		Protocols:         new(http.Protocols),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
		TLSConfig: &tls.Config{
			Certificates:                []tls.Certificate{s.cert},
			MinVersion:                  tls.VersionTLS13,
			MaxVersion:                  tls.VersionTLS13,
			NextProtos:                  []string{"http/1.1"},
			DynamicRecordSizingDisabled: true,
		},
		ErrorLog:    log.New(io.Discard, "", 0),
		BaseContext: func(net.Listener) context.Context { return ctx },
		ConnState: func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				s.conns.Add(1)
			case http.StateClosed:
				s.conns.Done()
			}
		},
	}
	h.Protocols.SetHTTP1(true)
	var workers sync.WaitGroup
	workers.Go(func() { s.watch(watch) })
	workers.Go(func() {
		s.expire(ctx)
		watch.Close()
		s.mu.Lock()
		for _, p := range s.peers {
			p.stop()
		}
		s.mu.Unlock()
		h.Close()
	})
	s.Log.Info("start")
	err = h.ServeTLS(l, "", "")
	cancel()
	workers.Wait()
	s.conns.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
