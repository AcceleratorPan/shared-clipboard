package clipboard

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	x "github.com/jezek/xgb/xproto"
)

var disconnected = errors.New("X11 clipboard disconnected")

type clipboard struct {
	mu      sync.Mutex
	display *display
	watches map[chan struct{}]struct{}
	done    chan struct{}
}

type display struct {
	*xgb.Conn
	client *clipboard
	window x.Window
	atoms  map[string]x.Atom
	props  map[x.Atom]x.Atom
	events chan xgb.Event
	calls  chan func()
	closed chan struct{}
	expiry *time.Timer

	since   x.Timestamp
	offer   map[x.Atom][]byte
	chunk   int
	sends   map[property]*transfer
	aborted int
}

func New() (Clipboard, error) {
	if os.Getenv("DISPLAY") == "" {
		return nil, errors.New("X11 clipboard requires DISPLAY")
	}
	c := &clipboard{done: make(chan struct{}), watches: make(map[chan struct{}]struct{})}
	d, err := c.connect()
	if err != nil {
		return nil, err
	}
	c.display = d
	go c.run(d)
	return c, nil
}

func (c *clipboard) connect() (*display, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, err
	}
	d := &display{
		Conn: conn, client: c, atoms: make(map[string]x.Atom),
		events: make(chan xgb.Event, 64), calls: make(chan func()), closed: make(chan struct{}),
		sends: make(map[property]*transfer),
	}
	if err := d.setup(); err != nil {
		conn.Close()
		return nil, err
	}
	go d.pump()
	return d, nil
}

// xfixes.Init rewrites global event decoders that other connections are using.
var fixesMu sync.Mutex

func initFixes(conn *xgb.Conn) error {
	fixesMu.Lock()
	defer fixesMu.Unlock()
	ext, err := x.QueryExtension(conn, 6, "XFIXES").Reply()
	if err != nil {
		return err
	}
	if !ext.Present || xgb.NewEventFuncs[int(ext.FirstEvent)] == nil {
		return xfixes.Init(conn)
	}
	conn.Extensions["XFIXES"] = ext.MajorOpcode
	return nil
}

func (d *display) setup() error {
	if err := initFixes(d.Conn); err != nil {
		return err
	}
	if _, err := xfixes.QueryVersion(d.Conn, 5, 0).Reply(); err != nil {
		return err
	}
	for _, name := range []string{
		"CLIPBOARD", "TARGETS", "TIMESTAMP", "INCR", "_SCLIP_TIME",
		gnome, uriList, kdeCut, secret, utf8String, plainUTF8, "text/plain",
	} {
		atom, err := x.InternAtom(d.Conn, false, uint16(len(name)), name).Reply()
		if err != nil {
			return err
		}
		d.atoms[name] = atom.Atom
	}
	w, err := x.NewWindowId(d.Conn)
	if err != nil {
		return err
	}
	d.window = w
	setup := x.Setup(d.Conn)
	// xgb encodes the 24-byte ChangeProperty header and data in four-byte units.
	d.chunk = 4*int(setup.MaximumRequestLength) - 24
	err = x.CreateWindowChecked(d.Conn, 0, w, setup.DefaultScreen(d.Conn).Root, 0, 0, 1, 1, 0,
		x.WindowClassInputOutput, 0, x.CwEventMask, []uint32{x.EventMaskPropertyChange}).Check()
	if err != nil {
		return err
	}
	return xfixes.SelectSelectionInputChecked(d.Conn, w, d.atoms["CLIPBOARD"],
		xfixes.SelectionEventMaskSetSelectionOwner|xfixes.SelectionEventMaskSelectionWindowDestroy|
			xfixes.SelectionEventMaskSelectionClientClose).Check()
}

func (d *display) pump() {
	defer close(d.events)
	for {
		event, err := d.WaitForEvent()
		if err != nil {
			continue
		}
		if event == nil {
			return
		}
		select {
		case d.events <- event:
		case <-d.closed:
			return
		}
	}
}

func (c *clipboard) run(d *display) {
	for {
		d.wait(context.Background(), nil, nil)
		if d.expiry != nil {
			d.expiry.Stop()
		}
		close(d.closed)
		d.Conn.Close()
		c.mu.Lock()
		c.display = nil
		c.mu.Unlock()
		for delay := time.Second; ; delay = min(2*delay, 30*time.Second) {
			select {
			case <-c.done:
				return
			case <-time.After(delay):
			}
			var err error
			d, err = c.connect()
			if err == nil {
				c.mu.Lock()
				c.display = d
				c.mu.Unlock()
				c.signal()
				break
			}
		}
	}
}

func (c *clipboard) Close() error {
	close(c.done)
	return nil
}

func (c *clipboard) Watch(ctx context.Context) (<-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.display == nil {
		return nil, disconnected
	}
	ch := make(chan struct{}, 1)
	c.watches[ch] = struct{}{}
	context.AfterFunc(ctx, func() {
		c.mu.Lock()
		delete(c.watches, ch)
		close(ch)
		c.mu.Unlock()
	})
	return ch, nil
}

func (c *clipboard) signal() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for ch := range c.watches {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (c *clipboard) do(ctx context.Context, f func(*display) error) error {
	c.mu.Lock()
	d := c.display
	c.mu.Unlock()
	if d == nil {
		return disconnected
	}
	result := make(chan error, 1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.closed:
		return disconnected
	case <-c.done:
		return disconnected
	case d.calls <- func() { result <- f(d) }:
		return <-result
	}
}

// During a conversion keep serving pastes, but defer other local calls.
func (d *display) wait(ctx context.Context, timeout <-chan time.Time, match func(xgb.Event) bool) error {
	calls := d.calls
	if match != nil {
		calls = nil
	}
	for {
		var expiry <-chan time.Time
		if d.expiry != nil {
			expiry = d.expiry.C
		}
		select {
		case <-d.client.done:
			return disconnected
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return errors.New("X11 clipboard timed out")
		case call := <-calls:
			call()
		case now := <-expiry:
			for key, t := range d.sends {
				if !now.Before(t.deadline) {
					d.finish(key)
				}
			}
		case event, ok := <-d.events:
			if !ok {
				return disconnected
			}
			switch e := event.(type) {
			case xfixes.SelectionNotifyEvent:
				if e.Owner != 0 && e.Owner != d.window {
					d.client.signal()
				}
			case x.SelectionRequestEvent:
				d.serve(e)
			case x.PropertyNotifyEvent:
				if e.State == x.PropertyDelete {
					d.advance(property{e.Window, e.Atom})
				}
			case x.DestroyNotifyEvent:
				for key := range d.sends {
					if key.window == e.Window {
						delete(d.sends, key)
					}
				}
				d.scheduleExpiry()
			}
			if match != nil && match(event) {
				return nil
			}
		}
	}
}

func (d *display) requestTime() {
	x.ChangeProperty(d.Conn, x.PropModeAppend, d.window, d.atoms["_SCLIP_TIME"], x.AtomInteger, 8, 0, nil)
}

func (d *display) timestamp(ctx context.Context) (x.Timestamp, error) {
	atom := d.atoms["_SCLIP_TIME"]
	var when x.Timestamp
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	err := d.wait(ctx, timer.C, func(event xgb.Event) bool {
		e, ok := event.(x.PropertyNotifyEvent)
		if ok && e.Window == d.window && e.Atom == atom {
			when = e.Time
			return true
		}
		return false
	})
	return when, err
}
