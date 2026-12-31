package clipboard

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jezek/xgb"
	x "github.com/jezek/xgb/xproto"
)

func (c *clipboard) WriteText(text string) error {
	data := []byte(text)
	return c.write(map[string][]byte{utf8String: data, plainUTF8: data, "text/plain": data})
}

func (c *clipboard) WriteFiles(paths []string) error {
	uris := make([]string, len(paths))
	escape := strings.NewReplacer("%2F", "/", "+", "%20")
	for i, path := range paths {
		uris[i] = "file://" + escape.Replace(url.QueryEscape(path))
	}
	return c.write(map[string][]byte{
		gnome:   []byte("copy\n" + strings.Join(uris, "\n")),
		uriList: []byte(strings.Join(uris, "\r\n") + "\r\n"),
		kdeCut:  []byte("0"),
	})
}

func (c *clipboard) write(values map[string][]byte) error {
	return c.do(context.Background(), func(d *display) error {
		d.requestTime()
		when, err := d.timestamp(context.Background())
		if err != nil {
			return err
		}
		selection := d.atoms["CLIPBOARD"]
		x.SetSelectionOwner(d.Conn, d.window, selection, when)
		reply, err := x.GetSelectionOwner(d.Conn, selection).Reply()
		if err != nil {
			return err
		}
		if reply.Owner != d.window {
			return errors.New("could not take X11 clipboard ownership")
		}
		d.since = when
		d.offer = make(map[x.Atom][]byte)
		for name, data := range values {
			d.offer[d.atoms[name]] = data
		}
		return nil
	})
}

type property struct {
	window x.Window
	atom   x.Atom
}

type transfer struct {
	target   x.Atom
	data     []byte
	deadline time.Time
}

func (d *display) scheduleExpiry() {
	if len(d.sends) == 0 {
		if d.expiry != nil {
			d.expiry.Stop()
			d.expiry = nil
		}
		return
	}
	var first time.Time
	for _, t := range d.sends {
		if first.IsZero() || t.deadline.Before(first) {
			first = t.deadline
		}
	}
	if d.expiry == nil {
		d.expiry = time.NewTimer(time.Until(first))
	} else {
		d.expiry.Reset(time.Until(first))
	}
}

func (d *display) put(key property, kind x.Atom, format byte, data []byte) error {
	return x.ChangePropertyChecked(d.Conn, x.PropModeReplace, key.window, key.atom, kind,
		format, uint32(len(data)/int(format/8)), data).Check()
}

func (d *display) serve(e x.SelectionRequestEvent) {
	prop := e.Property
	if prop == 0 {
		prop = e.Target
	}
	key := property{e.Requestor, prop}
	notify := x.SelectionNotifyEvent{
		Requestor: e.Requestor, Selection: e.Selection, Target: e.Target, Time: e.Time,
	}
	if e.Selection == d.atoms["CLIPBOARD"] && (e.Time == 0 || int32(e.Time-d.since) >= 0) &&
		d.send(key, e.Target) {
		notify.Property = prop
	}
	if err := x.SendEventChecked(d.Conn, false, e.Requestor, 0, string(notify.Bytes())).Check(); err != nil {
		d.finish(key)
	}
}

func (d *display) send(key property, target x.Atom) bool {
	switch target {
	case d.atoms["TARGETS"]:
		atoms := []x.Atom{target, d.atoms["TIMESTAMP"]}
		for atom := range d.offer {
			atoms = append(atoms, atom)
		}
		data := make([]byte, 4*len(atoms))
		for i, atom := range atoms {
			xgb.Put32(data[i*4:], uint32(atom))
		}
		return d.put(key, x.AtomAtom, 32, data) == nil
	case d.atoms["TIMESTAMP"]:
		data := make([]byte, 4)
		xgb.Put32(data, uint32(d.since))
		return d.put(key, x.AtomInteger, 32, data) == nil
	}
	data, ok := d.offer[target]
	if !ok {
		return false
	}
	if len(data) <= d.chunk {
		return d.put(key, target, 8, data) == nil
	}
	if key.window != d.window {
		mask := []uint32{x.EventMaskPropertyChange | x.EventMaskStructureNotify}
		if x.ChangeWindowAttributesChecked(d.Conn, key.window, x.CwEventMask, mask).Check() != nil {
			return false
		}
	}
	size := make([]byte, 4)
	xgb.Put32(size, uint32(len(data)))
	d.sends[key] = &transfer{target, data, time.Now().Add(30 * time.Second)}
	if d.put(key, d.atoms["INCR"], 32, size) != nil {
		d.finish(key)
		return false
	}
	d.scheduleExpiry()
	return true
}

func (d *display) advance(key property) {
	t := d.sends[key]
	if t == nil {
		return
	}
	n := min(d.chunk, len(t.data))
	if d.put(key, t.target, 8, t.data[:n]) != nil || n == 0 {
		d.finish(key)
		return
	}
	t.data = t.data[n:]
	t.deadline = time.Now().Add(30 * time.Second)
	d.scheduleExpiry()
}

func (d *display) finish(key property) {
	delete(d.sends, key)
	d.scheduleExpiry()
	if key.window == d.window {
		return
	}
	for other := range d.sends {
		if other.window == key.window {
			return
		}
	}
	x.ChangeWindowAttributes(d.Conn, key.window, x.CwEventMask, []uint32{0})
}
